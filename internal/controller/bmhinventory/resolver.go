package bmhinventory

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/go-logr/logr"
	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	dpfhcpv1alpha1 "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/api/v1alpha1"
	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/common"
	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/hostmapping"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	"k8s.io/client-go/util/workqueue"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

const (
	// EventDPUSerialNotFound means an inspection-confirmed host reported no
	// DPU hardware, so its old serials are no longer used for matching.
	EventDPUSerialNotFound = "DPUSerialNotFound"
	// EventBMCRedfishError means the BMC could not be read.
	EventBMCRedfishError = "BMCRedfishError"
	// EventBMCSerialNotReady means the BMC answered with no serials, or with
	// an inventory that looks partial (see partialRead), while the host
	// reports or may still carry DPU hardware. The BMC may answer Redfish
	// before its PCIe inventory is populated after power-on, which is why the
	// host is rechecked quickly for a short window.
	EventBMCSerialNotReady = "BMCSerialNotReady"
)

// Resolver reads the serial inventory of a host BMC and stores it as evidence
// on the BareMetalHost: every reported serial in BMHHardwareSerialsAnnotation
// and the read's time and inputs in BMHHardwareScanAnnotation. Matching that
// evidence against DPUDevices is the mapping controller's job; this resolver
// never claims a serial for a device.
//
// A scan runs when the stored record does not cover the host's current inputs
// (registration, an administrator removing the record for a manual refresh,
// a BMC or credential change, or a finished Metal3 inspection, whose end time
// is one of the inputs), or while the host's own last attempt is inside its
// retry window. It never runs while Metal3 inspects the host. Nothing
// schedules a scan because a DPUDevice changed.
type Resolver struct {
	client.Client
	Redfish  RedfishClient
	Recorder record.EventRecorder
	// Now returns the current time; nil means time.Now. Tests inject a clock
	// to control the retry windows.
	Now func() time.Time

	// stateMu guards the per-host state below: watch events arrive from
	// informer goroutines while the reads run on worker goroutines.
	stateMu       sync.Mutex
	failureSince  map[types.NamespacedName]time.Time
	notReadySince map[types.NamespacedName]time.Time
	// partialFrom is the inventory a partial-looking read shrank from. It is
	// the comparison point for the rest of the NotReady window, so a second
	// identical partial read keeps the recheck going. It lives in memory only:
	// a restart loses the recheck, never the published evidence.
	partialFrom map[types.NamespacedName][]string
	// lastFailure is the last failure or NotReady message reported for a host.
	// It deduplicates events across retries; the message itself is not stored
	// on the BMH, so a restart reports the current episode once more.
	lastFailure map[types.NamespacedName]string
}

// +kubebuilder:rbac:groups=metal3.io,resources=baremetalhosts,verbs=get;list;watch;patch
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get
// +kubebuilder:rbac:groups="",resources=events,verbs=create;patch

// Reconcile keeps this host's inventory evidence fresh. It scans the BMC only
// when a trigger the stored record cannot cover is due; otherwise it does
// nothing: the resolver is event driven and schedules nothing for a settled
// host.
func (r *Resolver) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	key := req.NamespacedName
	var bmh bmov1alpha1.BareMetalHost
	if err := r.Get(ctx, key, &bmh); err != nil {
		if apierrors.IsNotFound(err) {
			r.forget(key)
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}
	if !bmh.DeletionTimestamp.IsZero() {
		r.forget(key)
		return ctrl.Result{}, nil
	}
	logger := log.FromContext(ctx).WithValues("bmh", key, "bmc", bmcAddressHost(bmh.Spec.BMC.Address))
	logger.V(1).Info("reconciling BMH inventory")

	// Until a scan can run, the host is not requeued: re-enabling the feature
	// is a config event, and BMC or credential changes are BMH updates.
	enabled, err := common.DPUHostMappingEnabled(ctx, r.Client)
	if err != nil {
		return ctrl.Result{}, err
	}
	if !enabled {
		logger.V(1).Info("DPU host mapping disabled; skipping inventory scan")
		return ctrl.Result{}, nil
	}

	if bmh.Spec.BMC.Address == "" || bmh.Spec.BMC.CredentialsName == "" {
		logger.Info("BMH has no BMC address or credentials")
		r.recordFailure(&bmh, "BMH has no BMC address or credentials")
		return ctrl.Result{}, nil
	}

	// BMO validates the BMC credentials before it registers a host, so a
	// non-empty goodCredentials reference is the hub's own evidence that this
	// BMC answered. Scanning a host whose BMC has never answered would hold a
	// worker on two timeouts per attempt for no information; BMO is already
	// retrying it, and its next status update wakes this controller.
	if bmh.Status.GoodCredentials.Reference == nil {
		logger.V(1).Info("BMC not validated by BMO yet; skipping inventory scan")
		return ctrl.Result{}, nil
	}

	// The hardware view and the BMC inventory are both in flux while Metal3
	// inspects the host. Its end time is a scan input, so the update that
	// finishes the inspection wakes the host again.
	if bmh.Status.Provisioning.State == bmov1alpha1.StateInspecting {
		logger.V(1).Info("host is being inspected; waiting for the inspection to finish")
		return ctrl.Result{}, nil
	}

	scanRecord, hasRecord := hostmapping.ParseScanRecord(
		bmh.Annotations[hostmapping.BMHHardwareScanAnnotation])
	inputs := scanInputs(&bmh)

	// The record is usable only when it was taken with the same inputs. A
	// missing or malformed record always scans: that is registration and the
	// documented manual refresh. A record that does not cover the inputs also
	// starts a new refresh episode with its own NotReady window. The trigger
	// is persisted on the BMH, so a restart or a failed patch cannot lose it.
	recordFresh := hasRecord && scanRecord.Inputs == inputs
	if !recordFresh {
		r.startRefresh(key)
	}
	if recordFresh && !r.failurePending(key) && !r.notReadyActive(key) {
		return ctrl.Result{}, nil
	}

	// One BMC read must not hold the controller's single worker forever: each
	// request has its own timeout, the scan as a whole gets a bound too.
	scanCtx, cancel := context.WithTimeout(ctx, scanTimeout)
	defer cancel()
	serials, err := r.readInventory(scanCtx, &bmh)
	if err != nil {
		message := inventoryErrorMessage(err)
		logger.V(1).Info("BMC inventory failed", "error", err, "state", message)
		r.recordFailure(&bmh, message)
		// Auth and unsupported errors cannot clear without a BMH or Secret
		// change, which BMO reports as a BMH update; the resolver does not
		// poll for them.
		if errors.Is(err, ErrBMCAuth) || errors.Is(err, ErrBMCUnsupported) {
			r.clearRetries(key)
			return ctrl.Result{}, nil
		}
		return ctrl.Result{RequeueAfter: r.failureDelay(key)}, nil
	}

	return r.applyScan(ctx, &bmh, serials, inputs, logger)
}

// errBMCCredentials marks a BMC credentials Secret that is missing or
// unusable. Its messages name the Secret, never its data.
var errBMCCredentials = errors.New("BMC credentials")

// readInventory reads the BMC serial inventory with the credentials in the BMH
// secret.
func (r *Resolver) readInventory(ctx context.Context, bmh *bmov1alpha1.BareMetalHost) ([]string, error) {
	var secret corev1.Secret
	secretKey := types.NamespacedName{Namespace: bmh.Namespace, Name: bmh.Spec.BMC.CredentialsName}
	if err := r.Get(ctx, secretKey, &secret); err != nil {
		return nil, fmt.Errorf("%w: read %s: %w", errBMCCredentials, secretKey, err)
	}
	creds := Credentials{
		Username: string(secret.Data["username"]),
		Password: string(secret.Data["password"]),
	}
	if creds.Username == "" || creds.Password == "" {
		return nil, fmt.Errorf("%w: %s lacks username or password", errBMCCredentials, secretKey)
	}
	return r.Redfish.SerialNumbers(ctx, bmh.Spec.BMC.Address, creds, bmh.Spec.BMC.DisableCertificateVerification)
}

// applyScan stores the evidence and the scan record. A scan that reports
// serials replaces the evidence with exactly what it found; when that read
// looks partial on a host that could carry a DPU (see partialRead), it is
// still published, and the host is also rechecked inside its bounded fast
// window. An empty scan is only a confirmed absence on a host whose
// inspection reports no DPU hardware; there the old serials are dropped.
// Otherwise the empty scan is temporary: the last known serials are kept, the
// host reports NotReady, and it retries inside its bounded fast window.
func (r *Resolver) applyScan(
	ctx context.Context,
	bmh *bmov1alpha1.BareMetalHost,
	serials []string,
	inputs string,
	logger logr.Logger,
) (ctrl.Result, error) {
	key := types.NamespacedName{Namespace: bmh.Namespace, Name: bmh.Name}
	// The read succeeded, but its failure episode only ends once the result is
	// stored: a failed patch is retried with the episode's schedule.
	stored := hostmapping.SanitizeHardwareSerials(serials)
	scanRecord := hostmapping.ScanRecord{At: r.now(), Inputs: inputs}

	set := map[string]string{
		hostmapping.BMHHardwareScanAnnotation: hostmapping.FormatScanRecord(scanRecord.At, scanRecord.Inputs),
	}
	var remove []string

	switch {
	case len(stored) > 0:
		// Compare against the evidence before this patch replaces it.
		partial := couldCarryDPU(bmh) && r.partialRead(key, bmh, stored)
		set[hostmapping.BMHHardwareSerialsAnnotation] = strings.Join(stored, ",")
		r.clearFailureMessage(key)
		logger.Info("stored the hardware inventory", "serials", stored, "partial", partial)
		if !partial {
			break
		}
		// The evidence is current, so no NotReady report is made: a card that
		// really moved must leave this host's evidence now, not after the
		// window. Only the recheck is extra.
		opening := !r.notReadyActive(key)
		if err := r.patchAnnotations(ctx, bmh, set, remove...); err != nil {
			return ctrl.Result{}, err
		}
		if opening {
			r.event(bmh, EventBMCSerialNotReady, "NotReady: "+partialReason)
		}
		r.clearFailure(key)
		if r.noteNotReady(key) {
			return ctrl.Result{RequeueAfter: retryDelay}, nil
		}
		return ctrl.Result{}, nil
	case couldCarryDPU(bmh):
		// The BMC answered without serials while the host reports DPU
		// hardware or is not inspected yet: the read may precede the BMC's
		// PCIe enumeration. Keep the last known serials and report NotReady;
		// the retry window below bounds the rescans.
		message := "NotReady: " + notReadyReason
		if r.recordFailureMessage(key, message) {
			r.event(bmh, EventBMCSerialNotReady, message)
		}
		if err := r.patchAnnotations(ctx, bmh, set); err != nil {
			return ctrl.Result{}, err
		}
		r.clearFailure(key)
		if r.noteNotReady(key) {
			return ctrl.Result{RequeueAfter: retryDelay}, nil
		}
		return ctrl.Result{}, nil
	default:
		// An inspected host without DPU-class hardware confirms the absence:
		// the old serials stop being used for matching, so a reused or moved
		// BMH cannot keep an inventory from its previous life.
		remove = append(remove, hostmapping.BMHHardwareSerialsAnnotation)
		r.clearFailureMessage(key)
		logger.V(1).Info("inspection confirms no DPU hardware; dropping the stored serials")
		r.event(bmh, EventDPUSerialNotFound, "inspection reports no DPU hardware")
	}

	if err := r.patchAnnotations(ctx, bmh, set, remove...); err != nil {
		return ctrl.Result{}, err
	}
	r.clearRetries(key)
	return ctrl.Result{}, nil
}

// patchAnnotations applies one optimistic-locked patch: keys in set are
// written, keys in remove are deleted. It is a no-op when nothing changes. The
// lock keeps a BMH recreated under the same name from receiving a scan result
// computed against the old object.
func (r *Resolver) patchAnnotations(ctx context.Context, bmh *bmov1alpha1.BareMetalHost, set map[string]string, remove ...string) error {
	uid, inputs := bmh.UID, scanInputs(bmh)
	for attempt := 0; ; attempt++ {
		changed := false
		for key, value := range set {
			if bmh.Annotations[key] != value {
				changed = true
			}
		}
		for _, key := range remove {
			if _, ok := bmh.Annotations[key]; ok {
				changed = true
			}
		}
		if !changed {
			return nil
		}
		base := bmh.DeepCopy()
		patch := client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})
		if bmh.Annotations == nil {
			bmh.Annotations = map[string]string{}
		}
		for key, value := range set {
			bmh.Annotations[key] = value
		}
		for _, key := range remove {
			delete(bmh.Annotations, key)
		}
		err := r.Patch(ctx, bmh, patch)
		if err == nil {
			return nil
		}
		if !apierrors.IsConflict(err) || attempt > 0 {
			return err
		}
		// The host changed under the read, most often a status write from BMO
		// right after registration or inspection. The evidence is still valid
		// when it is the same host with the same inputs, so re-read the BMH and
		// write the same annotations again instead of scanning the BMC twice.
		if getErr := r.Get(ctx, keyOf(bmh), bmh); getErr != nil {
			return getErr
		}
		if bmh.UID != uid || scanInputs(bmh) != inputs {
			return err
		}
	}
}

// recordFailure reports a stable failure message as an event. The event fires
// only when the text changed, so a retry does not spam events. Nothing is
// written to the BMH: the stored inventory and its record are left untouched,
// because a failed read is not evidence.
func (r *Resolver) recordFailure(bmh *bmov1alpha1.BareMetalHost, message string) {
	if r.recordFailureMessage(types.NamespacedName{Namespace: bmh.Namespace, Name: bmh.Name}, message) {
		r.event(bmh, EventBMCRedfishError, message)
	}
}

// recordFailureMessage records the message reported for this host and reports
// whether it differs from the previous one. A success clears it, so the same
// failure after a recovery is reported again.
func (r *Resolver) recordFailureMessage(key types.NamespacedName, message string) bool {
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	if r.lastFailure == nil {
		r.lastFailure = make(map[types.NamespacedName]string)
	}
	if r.lastFailure[key] == message {
		return false
	}
	r.lastFailure[key] = message
	return true
}

// clearFailureMessage forgets the last reported message once a read settles.
func (r *Resolver) clearFailureMessage(key types.NamespacedName) {
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	delete(r.lastFailure, key)
}

// maxInventoryErrorRunes bounds the BMC-influenced error text that is written
// to an event. The response body is not trusted.
const maxInventoryErrorRunes = 512

// inventoryErrorMessage is stable for a given failure, so the resolver only
// emits an event when the reason changes.
func inventoryErrorMessage(err error) string {
	reason := "Failed"
	switch {
	case errors.Is(err, errBMCCredentials):
		reason = "CredentialsUnavailable"
	case errors.Is(err, ErrBMCAuth):
		reason = "AuthenticationFailed"
	case errors.Is(err, ErrBMCUnsupported):
		reason = "Unsupported"
	case errors.Is(err, ErrBMCUnavailable):
		reason = "Unavailable"
	}
	message := reason + ": " + err.Error()
	if runes := []rune(message); len(runes) > maxInventoryErrorRunes {
		message = string(runes[:maxInventoryErrorRunes]) + "..."
	}
	return message
}

// scanInputs fingerprints every value that shapes a scan. A change means the
// stored evidence may no longer describe this host, so the next reconcile
// reads the BMC. GoodCredentials.Version is the secret revision BMO last
// validated, so a credential rotation wakes the scan without the resolver
// reading the Secret on every pass. The end time of the last finished Metal3
// inspection makes every inspection a new input, even one that reports an
// identical NIC list; BMO clears it while an inspection runs.
func scanInputs(bmh *bmov1alpha1.BareMetalHost) string {
	hash := sha256.New()
	_, _ = io.WriteString(hash, "v1|")
	_, _ = io.WriteString(hash, bmh.Spec.BMC.Address)
	_, _ = io.WriteString(hash, "|"+bmh.Spec.BMC.CredentialsName)
	_, _ = io.WriteString(hash, fmt.Sprintf("|%t", bmh.Spec.BMC.DisableCertificateVerification))
	_, _ = io.WriteString(hash, "|"+bmh.Status.GoodCredentials.Version)
	if end := bmh.Status.OperationHistory.Inspect.End; !end.IsZero() {
		_, _ = io.WriteString(hash, "|inspected="+end.UTC().Format(time.RFC3339))
	}
	for _, nic := range hardwareNICs(bmh) {
		_, _ = io.WriteString(hash, "|"+nic.Name+"/"+nic.Model+"/"+nic.MAC)
	}
	return hex.EncodeToString(hash.Sum(nil))[:12]
}

// SetupWithManager registers the resolver for BMHs. Updates enqueue a host
// only when a reconcile could act differently, so the controller's own
// annotation writes never re-trigger the reconcile loop.
func (r *Resolver) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		Watches(&bmov1alpha1.BareMetalHost{}, r.bmhHandler()).
		// The feature flag lives on the operator config; a change re-runs
		// every host so disabling stops scans without a restart.
		Watches(&dpfhcpv1alpha1.DPFHCPProvisionerConfig{}, handler.EnqueueRequestsFromMapFunc(r.allHosts),
			builder.WithPredicates(configWatchPredicate())).
		Named("bmhinventory").
		Complete(r)
}

// configWatchPredicate passes a config create or delete, and an update only
// when the effective DPU host-mapping flag changes: the flag is the only config
// field this controller reads, and every pass re-runs every host.
func configWatchPredicate() predicate.Funcs {
	return predicate.Funcs{
		UpdateFunc: func(e event.UpdateEvent) bool {
			oldConfig, ok := e.ObjectOld.(*dpfhcpv1alpha1.DPFHCPProvisionerConfig)
			if !ok {
				return true
			}
			newConfig, ok := e.ObjectNew.(*dpfhcpv1alpha1.DPFHCPProvisionerConfig)
			if !ok {
				return true
			}
			return common.DPUHostMappingEnabledInSpec(&oldConfig.Spec) != common.DPUHostMappingEnabledInSpec(&newConfig.Spec)
		},
	}
}

// allHosts enqueues every BareMetalHost, so a config change applies at once.
func (r *Resolver) allHosts(ctx context.Context, _ client.Object) []reconcile.Request {
	var hosts bmov1alpha1.BareMetalHostList
	if err := r.List(ctx, &hosts); err != nil {
		log.FromContext(ctx).Error(err, "failed to list BareMetalHosts for a config change")
		return nil
	}
	out := make([]reconcile.Request, 0, len(hosts.Items))
	for i := range hosts.Items {
		out = append(out, reconcile.Request{NamespacedName: types.NamespacedName{
			Namespace: hosts.Items[i].Namespace,
			Name:      hosts.Items[i].Name,
		}})
	}
	return out
}

// bmhHandler is the BMH wake-up. Creates and deletes always enqueue (a
// create scans a registered host, a delete forgets its state). An update
// enqueues the host only when a reconcile could act differently: the scan
// inputs changed (which includes a finished inspection), BMO validated the
// BMC, deletion started, or an administrator removed the scan record (the
// documented manual refresh). BMO's status churn and the resolver's own
// annotation writes match none of these.
func (r *Resolver) bmhHandler() handler.EventHandler {
	enqueue := func(obj client.Object, q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
		if bmh, ok := obj.(*bmov1alpha1.BareMetalHost); ok {
			q.Add(reconcile.Request{NamespacedName: keyOf(bmh)})
		}
	}
	return handler.Funcs{
		CreateFunc: func(_ context.Context, e event.TypedCreateEvent[client.Object], q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			enqueue(e.Object, q)
		},
		DeleteFunc: func(_ context.Context, e event.TypedDeleteEvent[client.Object], q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			enqueue(e.Object, q)
		},
		UpdateFunc: func(_ context.Context, e event.UpdateEvent, q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			oldBMH, oldOK := e.ObjectOld.(*bmov1alpha1.BareMetalHost)
			newBMH, newOK := e.ObjectNew.(*bmov1alpha1.BareMetalHost)
			if !oldOK || !newOK {
				return
			}
			if scanInputs(oldBMH) != scanInputs(newBMH) ||
				(oldBMH.Status.GoodCredentials.Reference == nil) != (newBMH.Status.GoodCredentials.Reference == nil) ||
				!oldBMH.DeletionTimestamp.Equal(newBMH.DeletionTimestamp) ||
				scanRecordRemoved(oldBMH, newBMH) {
				enqueue(newBMH, q)
			}
		},
	}
}

// scanRecordRemoved reports whether the update dropped the scan record. Only
// an administrator does that: the resolver always writes a record back with
// every successful scan, so its own writes cannot re-enqueue the host.
func scanRecordRemoved(oldBMH, newBMH *bmov1alpha1.BareMetalHost) bool {
	return oldBMH.Annotations[hostmapping.BMHHardwareScanAnnotation] != "" &&
		newBMH.Annotations[hostmapping.BMHHardwareScanAnnotation] == ""
}

func hardwareNICs(bmh *bmov1alpha1.BareMetalHost) []bmov1alpha1.NIC {
	if bmh.Status.HardwareDetails == nil {
		return nil
	}
	return bmh.Status.HardwareDetails.NIC
}

// keyOf is the queue identity of a host.
func keyOf(bmh *bmov1alpha1.BareMetalHost) types.NamespacedName {
	return types.NamespacedName{Namespace: bmh.Namespace, Name: bmh.Name}
}

func (r *Resolver) event(obj runtime.Object, reason, message string) {
	if r.Recorder != nil {
		r.Recorder.Event(obj, corev1.EventTypeWarning, reason, message)
	}
}
