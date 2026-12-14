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
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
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
// is one of the inputs), or while an in-memory recheck is due. It never runs
// while Metal3 inspects the host. Nothing schedules a scan because a
// DPUDevice changed.
type Resolver struct {
	client.Client
	Redfish RedfishClient
	// Now returns the current time; nil means time.Now. Tests inject a clock
	// to control the retry windows.
	Now func() time.Time

	// stateMu guards state: watch events arrive from informer goroutines while
	// the reads run on worker goroutines. Rechecks are in-memory only; the
	// published evidence and scan record are the durable state.
	stateMu sync.Mutex
	state   map[types.NamespacedName]*hostState
}

// +kubebuilder:rbac:groups=metal3.io,resources=baremetalhosts,verbs=get;list;watch;patch
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get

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
	now := r.now()

	// A record is usable only with the inputs it was taken with. A missing,
	// malformed or stale record always scans: that is registration, a manual
	// refresh, or a BMC/credential/inspection change. A fresh record scans
	// only for a pending in-memory recheck or an unresolved read failure.
	recordFresh := hasRecord && scanRecord.Inputs == inputs
	if recordFresh && !r.failurePending(key) {
		due, requeue := r.retryDue(key, now)
		if !due {
			return ctrl.Result{RequeueAfter: requeue}, nil
		}
	}

	// One BMC read must not hold the controller's single worker forever: each
	// request has its own timeout, the scan as a whole gets a bound too.
	scanCtx, cancel := context.WithTimeout(ctx, scanTimeout)
	defer cancel()
	serials, err := r.readInventory(scanCtx, &bmh)
	if err != nil {
		message := inventoryErrorMessage(err)
		logger.Info("BMC inventory failed", "error", err, "state", message)
		// Auth and unsupported errors cannot clear without a BMH or Secret
		// change, which BMO reports as a BMH update; the resolver does not
		// poll for them.
		if errors.Is(err, ErrBMCAuth) || errors.Is(err, ErrBMCUnsupported) {
			r.clearFailure(key)
			r.clearRetry(key)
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

// sameSerials compares two serial lists as normalized sets.
func sameSerials(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	set := make(map[string]struct{}, len(left))
	for _, serial := range left {
		set[hostmapping.NormalizeSerial(serial)] = struct{}{}
	}
	for _, serial := range right {
		if _, ok := set[hostmapping.NormalizeSerial(serial)]; !ok {
			return false
		}
	}
	return true
}

// strictSubset reports whether every element of sub is in set and set has
// more. Both lists are normalized and deduplicated first.
func strictSubset(sub, set []string) bool {
	normalizedSub := make([]string, 0, len(sub))
	seen := make(map[string]struct{}, len(sub))
	for _, serial := range sub {
		normalized := hostmapping.NormalizeSerial(serial)
		if _, ok := seen[normalized]; ok {
			continue
		}
		seen[normalized] = struct{}{}
		normalizedSub = append(normalizedSub, normalized)
	}
	normalizedSet := make([]string, 0, len(set))
	seen = make(map[string]struct{}, len(set))
	for _, serial := range set {
		normalized := hostmapping.NormalizeSerial(serial)
		if _, ok := seen[normalized]; ok {
			continue
		}
		seen[normalized] = struct{}{}
		normalizedSet = append(normalizedSet, normalized)
	}
	if len(normalizedSub) >= len(normalizedSet) {
		return false
	}
	members := make(map[string]struct{}, len(normalizedSet))
	for _, serial := range normalizedSet {
		members[serial] = struct{}{}
	}
	for _, serial := range normalizedSub {
		if _, ok := members[serial]; !ok {
			return false
		}
	}
	return true
}

// applyScan stores the evidence and the scan record. A nonempty read replaces
// the evidence with exactly what it found. An empty read keeps the last known
// serials, and a shrinking read is published but rechecked. Rechecks are
// bounded and in-memory; the first evidence is confirmed once.
func (r *Resolver) applyScan(
	ctx context.Context,
	bmh *bmov1alpha1.BareMetalHost,
	serials []string,
	inputs string,
	logger logr.Logger,
) (ctrl.Result, error) {
	key := types.NamespacedName{Namespace: bmh.Namespace, Name: bmh.Name}
	now := r.now()
	stored := hostmapping.SanitizeHardwareSerials(serials)
	previous := hostmapping.ParseSerials(bmh.Annotations[hostmapping.BMHHardwareSerialsAnnotation])

	// Carry the in-memory recheck only when the record covers the same inputs.
	retryAt, retryUntil := r.retryState(key)
	if scanRecord, ok := hostmapping.ParseScanRecord(bmh.Annotations[hostmapping.BMHHardwareScanAnnotation]); !ok || scanRecord.Inputs != inputs {
		retryAt, retryUntil = time.Time{}, time.Time{}
	}
	if !retryUntil.IsZero() && !now.Before(retryUntil) {
		// The bounded window elapsed; classify this read as a new episode.
		retryAt, retryUntil = time.Time{}, time.Time{}
	}
	confirm := !retryAt.IsZero() && retryUntil.IsZero()

	nextRetryAt, nextRetryUntil := time.Time{}, time.Time{}
	openingPartial := false
	set := make(map[string]string, 2)

	switch {
	case len(stored) == 0:
		// An empty read is never a confirmed removal. Keep the last known
		// serials and retry until the bounded deadline.
		nextRetryAt = now.Add(retryDelay)
		if retryUntil.IsZero() {
			nextRetryUntil = now.Add(fastRetryWindow)
		} else {
			nextRetryUntil = retryUntil
		}
		if retryUntil.IsZero() {
			logger.Info("BMC inventory is empty; keeping the last known serials", "reason", notReadyReason)
		}
	case len(previous) == 0:
		// First evidence for this host: confirm it once before settling.
		set[hostmapping.BMHHardwareSerialsAnnotation] = strings.Join(stored, ",")
		nextRetryAt = now.Add(retryDelay)
	case confirm:
		set[hostmapping.BMHHardwareSerialsAnnotation] = strings.Join(stored, ",")
		switch {
		case sameSerials(stored, previous):
			// The confirmation matched.
		case strictSubset(stored, previous):
			nextRetryAt, nextRetryUntil, openingPartial = now.Add(retryDelay), now.Add(fastRetryWindow), true
		default:
			// A replacement or a larger inventory is complete enough.
		}
	case !retryUntil.IsZero():
		set[hostmapping.BMHHardwareSerialsAnnotation] = strings.Join(stored, ",")
		if strictSubset(stored, previous) || sameSerials(stored, previous) {
			// Still shrinking or unchanged: keep the original deadline.
			nextRetryAt, nextRetryUntil = now.Add(retryDelay), retryUntil
		}
	default:
		set[hostmapping.BMHHardwareSerialsAnnotation] = strings.Join(stored, ",")
		if strictSubset(stored, previous) {
			nextRetryAt, nextRetryUntil, openingPartial = now.Add(retryDelay), now.Add(fastRetryWindow), true
		}
	}

	if openingPartial {
		logger.Info("BMC inventory shrank; rechecking", "reason", partialReason)
	}

	if nextRetryAt.IsZero() {
		r.clearRetry(key)
	} else {
		r.setRetry(key, nextRetryAt, nextRetryUntil)
	}
	set[hostmapping.BMHHardwareScanAnnotation] = hostmapping.FormatScanRecord(now, inputs)
	if err := r.patchAnnotations(ctx, bmh, set); err != nil {
		return ctrl.Result{}, err
	}
	r.clearFailure(key)
	logger.Info("stored the hardware inventory", "serials", stored, "retry", !nextRetryAt.IsZero())

	if nextRetryAt.IsZero() {
		return ctrl.Result{}, nil
	}
	if nextRetryUntil.IsZero() {
		return ctrl.Result{RequeueAfter: retryDelay}, nil
	}
	remaining := nextRetryUntil.Sub(now)
	if remaining <= 0 {
		return ctrl.Result{}, nil
	}
	if remaining < retryDelay {
		return ctrl.Result{RequeueAfter: remaining}, nil
	}
	return ctrl.Result{RequeueAfter: retryDelay}, nil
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

// maxInventoryErrorRunes bounds the BMC-influenced error text that is written
// to a log line. The response body is not trusted.
const maxInventoryErrorRunes = 512

// inventoryErrorMessage is stable for a given failure, so the log text does
// not vary between retries.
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
		Watches(&bmov1alpha1.BareMetalHost{}, &handler.EnqueueRequestForObject{}, builder.WithPredicates(bmhPredicate())).
		// The feature flag lives on the operator config; a change re-runs
		// every host so disabling stops scans without a restart.
		Watches(&dpfhcpv1alpha1.DPFHCPProvisionerConfig{}, handler.EnqueueRequestsFromMapFunc(r.allHosts),
			builder.WithPredicates(configWatchPredicate())).
		Named("bmhinventory").
		Complete(r)
}

// configWatchPredicate passes a config create or delete, and an update only
// when the effective host mapping flag changes: the flag is the only config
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

// bmhPredicate is the BMH wake-up filter. Creates and deletes always enqueue
// (a create scans a registered host, a delete forgets its state). An update
// enqueues the host only when a reconcile could act differently: the scan
// inputs changed (which includes a finished inspection), BMO validated the
// BMC, deletion started, or an administrator removed the scan record (the
// documented manual refresh). BMO's status churn and the resolver's own
// annotation writes match none of these.
func bmhPredicate() predicate.Funcs {
	return predicate.Funcs{
		UpdateFunc: func(e event.UpdateEvent) bool {
			oldBMH, oldOK := e.ObjectOld.(*bmov1alpha1.BareMetalHost)
			newBMH, newOK := e.ObjectNew.(*bmov1alpha1.BareMetalHost)
			if !oldOK || !newOK {
				return false
			}
			return scanInputs(oldBMH) != scanInputs(newBMH) ||
				(oldBMH.Status.GoodCredentials.Reference == nil) != (newBMH.Status.GoodCredentials.Reference == nil) ||
				!oldBMH.DeletionTimestamp.Equal(newBMH.DeletionTimestamp) ||
				scanRecordRemoved(oldBMH, newBMH)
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
