package bmhinventory

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/go-logr/logr"
	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	provisioningv1alpha1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	dpfhcpv1alpha1 "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/api/v1alpha1"
	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/common"
	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/hostmapping"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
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
	// EventDPUSerialNotFound means the BMC inventory yielded no serial that DPF
	// manages for this host.
	EventDPUSerialNotFound = "DPUSerialNotFound"
	// EventBMCRedfishError means the BMC could not be read.
	EventBMCRedfishError = "BMCRedfishError"
	// EventBMCSerialNotReady means the BMC answered without a serial this host
	// claims, or without any serial while the host reports DPU hardware. The
	// BMC may answer Redfish before its PCIe inventory is populated after
	// power-on, which is why the host is retried quickly for a short window.
	EventBMCSerialNotReady = "BMCSerialNotReady"
)

// Cache index names: one serial value per host, for the two annotations that
// link a serial to a host. They let a DPUDevice event find its hosts without
// listing the fleet.
const (
	bmhHardwareSerialIndex = "host.dpu.hcp.io/hardware-serial-index"
	bmhClaimSerialIndex    = "host.dpu.hcp.io/claim-serial-index"
)

// Resolver discovers DPU serials from a host BMC and writes them onto the BMH.
//
// The complete serial inventory read from the BMC is kept as evidence
// (BMHHardwareSerialsAnnotation). The claim (BMHSerialsAnnotation) is derived
// from that evidence and the existing DPUDevices. A scan runs only when its
// inputs changed, when this host's sweep is due, or while the host's own last
// attempt is inside its fast-retry window. Nothing schedules a scan because a
// different host's DPUDevice is unclaimed.
type Resolver struct {
	client.Client
	Redfish  RedfishClient
	Recorder record.EventRecorder
	// SyncInterval is the sweep period. Each host is read every SyncInterval
	// plus a per-host jitter of up to SyncInterval, so no host is read more
	// often than once per interval. Zero means one hour.
	SyncInterval time.Duration
	// Now returns the current time; nil means time.Now. Tests inject a clock
	// to control the sweep and retry windows.
	Now func() time.Time

	// stateMu guards the per-host windows below: device events arrive from
	// informer goroutines while the reads run on worker goroutines.
	stateMu       sync.Mutex
	failureSince  map[types.NamespacedName]time.Time
	notReadySince map[types.NamespacedName]time.Time
	verifyPending map[types.NamespacedName]struct{}
}

// +kubebuilder:rbac:groups=metal3.io,resources=baremetalhosts,verbs=get;list;watch;patch
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get
// +kubebuilder:rbac:groups=provisioning.dpu.nvidia.com,resources=dpudevices,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=events,verbs=create;patch

// Reconcile keeps this host's inventory evidence and DPU claim in sync. It
// scans the BMC only when the evidence can be stale, the sweep is due, or this
// host's own last attempt needs a quick retry; otherwise it re-derives the
// claim from the stored inventory without touching the BMC.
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
		r.event(&bmh, EventBMCRedfishError, "BMH has no BMC address or credentials")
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

	devices, err := r.listDPUDevices(ctx)
	if err != nil {
		return ctrl.Result{}, err
	}

	scanRecord, hasRecord := hostmapping.ParseScanRecord(
		bmh.Annotations[hostmapping.BMHHardwareScanAnnotation])
	inputs := scanInputs(&bmh)

	// The record is usable only when it was taken with the same inputs. A
	// missing or malformed record always scans.
	recordFresh := hasRecord && scanRecord.Inputs == inputs
	needScan := !recordFresh ||
		!r.now().Before(r.scanDueAt(&bmh, scanRecord.At)) ||
		r.failurePending(key) || r.notReadyActive(key) || r.verifyActive(key)
	if !needScan {
		return r.reconcileFromInventory(ctx, &bmh, devices, scanRecord, logger)
	}

	creds, err := r.credentials(ctx, &bmh)
	if err != nil {
		logger.Info("BMC credentials unusable", "error", err)
		r.event(&bmh, EventBMCRedfishError, err.Error())
		return ctrl.Result{RequeueAfter: r.failureDelay(key)}, nil
	}

	serials, err := r.Redfish.SerialNumbers(ctx, bmh.Spec.BMC.Address, creds, bmh.Spec.BMC.DisableCertificateVerification)
	if err != nil {
		message := inventoryErrorMessage(err)
		logger.V(1).Info("BMC inventory failed", "error", err, "state", message)
		if patchErr := r.recordFailure(ctx, &bmh, EventBMCRedfishError, message, devices); patchErr != nil {
			return ctrl.Result{}, patchErr
		}
		// Auth and unsupported errors cannot clear without a BMH or Secret
		// change, which BMO reports as a BMH update; they wait for the sweep.
		// Network/5xx failures get a short fast-retry window.
		if errors.Is(err, ErrBMCAuth) || errors.Is(err, ErrBMCUnsupported) {
			r.clearRetries(key)
			return ctrl.Result{RequeueAfter: r.nextScanDelay(&bmh, scanRecord.At)}, nil
		}
		return ctrl.Result{RequeueAfter: r.failureDelay(key)}, nil
	}

	return r.applyScan(ctx, &bmh, devices, serials, inputs, logger)
}

// credentials reads the BMC username and password from the BMH secret.
func (r *Resolver) credentials(ctx context.Context, bmh *bmov1alpha1.BareMetalHost) (Credentials, error) {
	var secret corev1.Secret
	secretKey := types.NamespacedName{Namespace: bmh.Namespace, Name: bmh.Spec.BMC.CredentialsName}
	if err := r.Get(ctx, secretKey, &secret); err != nil {
		return Credentials{}, fmt.Errorf("read BMC credentials %s: %w", secretKey, err)
	}
	creds := Credentials{
		Username: string(secret.Data["username"]),
		Password: string(secret.Data["password"]),
	}
	if creds.Username == "" || creds.Password == "" {
		return Credentials{}, errors.New("BMC credentials secret lacks username or password")
	}
	return creds, nil
}

// applyScan stores the evidence, derives the claim and schedules the next
// sweep. The scan result and the claim are written in one optimistic-locked
// patch so a reader never sees evidence without its claim.
func (r *Resolver) applyScan(
	ctx context.Context,
	bmh *bmov1alpha1.BareMetalHost,
	devices dpuDevices,
	serials []string,
	inputs string,
	logger logr.Logger,
) (ctrl.Result, error) {
	key := types.NamespacedName{Namespace: bmh.Namespace, Name: bmh.Name}
	// The read succeeded, so any failure episode is over regardless of what
	// the claim does next.
	r.clearFailure(key)
	stored := hostmapping.SanitizeHardwareSerials(serials)
	matched := matchKnownSerials(stored, devices)
	scanRecord := hostmapping.ScanRecord{At: r.now(), Inputs: inputs}

	set := map[string]string{
		hostmapping.BMHHardwareScanAnnotation: hostmapping.FormatScanRecord(scanRecord.At, scanRecord.Inputs),
	}
	var remove []string
	if len(stored) == 0 {
		remove = append(remove, hostmapping.BMHHardwareSerialsAnnotation)
	} else {
		set[hostmapping.BMHHardwareSerialsAnnotation] = strings.Join(stored, ",")
	}

	switch {
	case len(matched) > 0:
		set[hostmapping.BMHSerialsAnnotation] = strings.Join(matched, ",")
		remove = append(remove, hostmapping.BMHSerialsErrorAnnotation)
		r.clearRetries(key)
		logger.Info("wrote DPU serial mapping", "serials", matched)
	case !couldCarryDPU(bmh):
		// A confident scan (inspected, no DPU hardware) must drop every serial
		// so a reused or moved BMH cannot keep claiming a host.
		remove = append(remove, hostmapping.BMHSerialsErrorAnnotation, hostmapping.BMHSerialsAnnotation)
		r.clearRetries(key)
		logger.V(1).Info("no DPU serial matched the BMC inventory of a host without DPU hardware")
		r.event(bmh, EventDPUSerialNotFound, "no serial from the BMC matches a DPUDevice")
	default:
		kept := liveSerials(bmh, devices)
		// The BMC either does not report the claimed serial, or answered
		// without any serial while the hardware inventory says a DPU is
		// present. Both can be a BMC that has not finished enumerating.
		if len(kept) > 0 || len(stored) == 0 {
			message := "NotReady: " + notReadyReason
			if bmh.Annotations[hostmapping.BMHSerialsErrorAnnotation] != message {
				r.event(bmh, EventBMCSerialNotReady, message)
			}
			set[hostmapping.BMHSerialsErrorAnnotation] = message
			if len(kept) > 0 {
				set[hostmapping.BMHSerialsAnnotation] = strings.Join(kept, ",")
			}
			// The verification this host was asked for has run; the remaining
			// retries are the NotReady window's.
			r.clearVerify(key)
			if err := r.patchAnnotations(ctx, bmh, set, remove...); err != nil {
				return ctrl.Result{}, err
			}
			if r.noteNotReady(key) {
				return ctrl.Result{RequeueAfter: retryDelay}, nil
			}
			return ctrl.Result{RequeueAfter: r.nextScanDelay(bmh, scanRecord.At)}, nil
		}
		// The scan settled: DPU hardware is present, but none of the reported
		// serials belongs to a DPUDevice, and nothing was claimed.
		remove = append(remove, hostmapping.BMHSerialsErrorAnnotation, hostmapping.BMHSerialsAnnotation)
		r.clearRetries(key)
		logger.V(1).Info("no DPU serial matched the BMC inventory")
		r.event(bmh, EventDPUSerialNotFound, "no serial from the BMC matches a DPUDevice")
	}

	if err := r.patchAnnotations(ctx, bmh, set, remove...); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: r.nextScanDelay(bmh, scanRecord.At)}, nil
}

// reconcileFromInventory updates the claim when no scan is due. A claim is
// only ever created by a scan: the stored evidence may predate a device, and
// an administrator who removed a stale claim must not have it resurrected from
// that same evidence. What this path does is drop the serials of DPUDevices
// that no longer exist. Only a successful scan clears a scan error; a local
// pass says nothing about whether the BMC answered.
func (r *Resolver) reconcileFromInventory(
	ctx context.Context,
	bmh *bmov1alpha1.BareMetalHost,
	devices dpuDevices,
	scanRecord hostmapping.ScanRecord,
	logger logr.Logger,
) (ctrl.Result, error) {
	key := types.NamespacedName{Namespace: bmh.Namespace, Name: bmh.Name}
	set := map[string]string{}
	var remove []string
	kept := liveSerials(bmh, devices)

	switch {
	case !couldCarryDPU(bmh):
		remove = append(remove, hostmapping.BMHSerialsErrorAnnotation, hostmapping.BMHSerialsAnnotation)
		r.clearRetries(key)
	case len(kept) == 0:
		remove = append(remove, hostmapping.BMHSerialsAnnotation)
		if strings.HasPrefix(bmh.Annotations[hostmapping.BMHSerialsErrorAnnotation], "NotReady: ") {
			remove = append(remove, hostmapping.BMHSerialsErrorAnnotation)
		}
		r.clearRetries(key)
	default:
		set[hostmapping.BMHSerialsAnnotation] = strings.Join(kept, ",")
		logger.V(1).Info("dropped serials of DPUDevices that no longer exist", "serials", kept)
	}

	if err := r.patchAnnotations(ctx, bmh, set, remove...); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: r.nextScanDelay(bmh, scanRecord.At)}, nil
}

// patchAnnotations applies one optimistic-locked patch: keys in set are
// written, keys in remove are deleted. It is a no-op when nothing changes. The
// lock keeps a BMH recreated under the same name from receiving a scan result
// computed against the old object.
func (r *Resolver) patchAnnotations(ctx context.Context, bmh *bmov1alpha1.BareMetalHost, set map[string]string, remove ...string) error {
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
	return r.Patch(ctx, bmh, patch)
}

// recordFailure writes a stable failure message and, in the same patch, keeps
// only the last-good serials whose DPUDevice still exists. The event fires
// only when the text changed, so a retry neither spams events nor re-patches
// the same value. The stored inventory and its record are left untouched: a
// failed read is not evidence.
func (r *Resolver) recordFailure(ctx context.Context, bmh *bmov1alpha1.BareMetalHost, reason, message string, devices dpuDevices) error {
	set, remove := serialsChange(liveSerials(bmh, devices))
	if bmh.Annotations[hostmapping.BMHSerialsErrorAnnotation] != message {
		r.event(bmh, reason, message)
	}
	set[hostmapping.BMHSerialsErrorAnnotation] = message
	return r.patchAnnotations(ctx, bmh, set, remove...)
}

// maxInventoryErrorRunes bounds the BMC-influenced error text that is written
// to an annotation and an event. The response body is not trusted.
const maxInventoryErrorRunes = 512

// inventoryErrorMessage is stable for a given failure, so the resolver only
// patches and emits an event when the reason changes.
func inventoryErrorMessage(err error) string {
	reason := "Failed"
	switch {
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
// reads the BMC even if the sweep is not due. GoodCredentials.Version is the
// secret revision BMO last validated, so a credential rotation wakes the scan
// without the resolver reading the Secret on every pass.
func scanInputs(bmh *bmov1alpha1.BareMetalHost) string {
	hash := sha256.New()
	_, _ = io.WriteString(hash, "v1|")
	_, _ = io.WriteString(hash, bmh.Spec.BMC.Address)
	_, _ = io.WriteString(hash, "|"+bmh.Spec.BMC.CredentialsName)
	_, _ = io.WriteString(hash, fmt.Sprintf("|%t", bmh.Spec.BMC.DisableCertificateVerification))
	_, _ = io.WriteString(hash, "|"+bmh.Status.GoodCredentials.Version)
	for _, nic := range hardwareNICs(bmh) {
		_, _ = io.WriteString(hash, "|"+nic.Name+"/"+nic.Model+"/"+nic.MAC)
	}
	return hex.EncodeToString(hash.Sum(nil))[:12]
}

// dpuDevices indexes the cached DPUDevices by normalized serial. Devices
// without a serial are left out: they can never be matched or claimed.
type dpuDevices map[string]string

func (r *Resolver) listDPUDevices(ctx context.Context) (dpuDevices, error) {
	var list provisioningv1alpha1.DPUDeviceList
	if err := r.List(ctx, &list); err != nil {
		return nil, err
	}
	devices := make(dpuDevices, len(list.Items))
	for i := range list.Items {
		dev := &list.Items[i]
		normalized := hostmapping.NormalizeSerial(dev.Spec.SerialNumber)
		if normalized == "" {
			continue
		}
		devices[normalized] = strings.TrimSpace(dev.Spec.SerialNumber)
	}
	return devices, nil
}

// liveSerials returns the serials in the claim annotation whose DPUDevice
// still exists, in DPF's spelling and sorted like a scan result. A serial of a
// deleted device is never valid, whatever the scan says.
func liveSerials(bmh *bmov1alpha1.BareMetalHost, devices dpuDevices) []string {
	var out []string
	for _, serial := range hostmapping.ParseSerials(bmh.Annotations[hostmapping.BMHSerialsAnnotation]) {
		if original, ok := devices[serial]; ok {
			out = append(out, original)
		}
	}
	return out
}

// serialsChange is the annotation change that stores serials, removing the
// annotation when none are left.
func serialsChange(serials []string) (map[string]string, []string) {
	if len(serials) == 0 {
		return map[string]string{}, []string{hostmapping.BMHSerialsAnnotation}
	}
	return map[string]string{hostmapping.BMHSerialsAnnotation: strings.Join(serials, ",")}, nil
}

func matchKnownSerials(bmcSerials []string, known dpuDevices) []string {
	matched := make(map[string]string)
	for _, serial := range bmcSerials {
		normalized := hostmapping.NormalizeSerial(serial)
		if original, ok := known[normalized]; ok {
			matched[normalized] = original
		}
	}
	keys := make([]string, 0, len(matched))
	for key := range matched {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, key := range keys {
		out = append(out, matched[key])
	}
	return out
}

// SetupWithManager registers the resolver for BMHs and for DPUDevices. Updates
// that only touch the annotations this controller owns are ignored so its own
// patch cannot re-trigger the reconcile loop (the sweep uses RequeueAfter).
// DPUDevice events find their hosts through the serial indexes, so a device
// change never lists the fleet and never scans a BMC.
func (r *Resolver) SetupWithManager(mgr ctrl.Manager) error {
	if err := mgr.GetFieldIndexer().IndexField(context.Background(),
		&bmov1alpha1.BareMetalHost{}, bmhHardwareSerialIndex, hardwareSerialsOf); err != nil {
		return err
	}
	if err := mgr.GetFieldIndexer().IndexField(context.Background(),
		&bmov1alpha1.BareMetalHost{}, bmhClaimSerialIndex, claimSerialsOf); err != nil {
		return err
	}
	return ctrl.NewControllerManagedBy(mgr).
		For(&bmov1alpha1.BareMetalHost{}, builder.WithPredicates(predicate.Funcs{
			UpdateFunc: bmhUpdateNeedsReconcile,
		})).
		Watches(&provisioningv1alpha1.DPUDevice{}, r.dpuDeviceHandler()).
		// The feature flag lives on the operator config; a change re-runs
		// every host so disabling stops scans without a restart.
		Watches(&dpfhcpv1alpha1.DPFHCPProvisionerConfig{}, handler.EnqueueRequestsFromMapFunc(r.allHosts),
			builder.WithPredicates(configWatchPredicate())).
		Named("bmhinventory").
		Complete(r)
}

func hardwareSerialsOf(obj client.Object) []string {
	bmh, ok := obj.(*bmov1alpha1.BareMetalHost)
	if !ok {
		return nil
	}
	return hostmapping.ParseSerials(bmh.Annotations[hostmapping.BMHHardwareSerialsAnnotation])
}

func claimSerialsOf(obj client.Object) []string {
	bmh, ok := obj.(*bmov1alpha1.BareMetalHost)
	if !ok {
		return nil
	}
	return hostmapping.ParseSerials(bmh.Annotations[hostmapping.BMHSerialsAnnotation])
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

// dpuDeviceHandler fans a device change out to the hosts it can affect. There
// is no owner reference between a DPUDevice and a BMH; the serial is the only
// link, so the affected set comes from the serial indexes.
func (r *Resolver) dpuDeviceHandler() handler.EventHandler {
	return handler.Funcs{
		CreateFunc: func(ctx context.Context, e event.CreateEvent, q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			if device, ok := e.Object.(*provisioningv1alpha1.DPUDevice); ok {
				r.enqueueHostsWithSerial(ctx, q, device.Spec.SerialNumber, bmhHardwareSerialIndex, true)
			}
		},
		UpdateFunc: func(ctx context.Context, e event.UpdateEvent, q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			oldDevice, oldOK := e.ObjectOld.(*provisioningv1alpha1.DPUDevice)
			newDevice, newOK := e.ObjectNew.(*provisioningv1alpha1.DPUDevice)
			if !oldOK || !newOK {
				return
			}
			// Status-only updates are frequent and cannot change the link.
			if hostmapping.NormalizeSerial(oldDevice.Spec.SerialNumber) == hostmapping.NormalizeSerial(newDevice.Spec.SerialNumber) {
				return
			}
			r.enqueueHostsWithSerial(ctx, q, oldDevice.Spec.SerialNumber, bmhClaimSerialIndex, false)
			r.enqueueHostsWithSerial(ctx, q, newDevice.Spec.SerialNumber, bmhHardwareSerialIndex, true)
		},
		DeleteFunc: func(ctx context.Context, e event.DeleteEvent, q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			if device, ok := e.Object.(*provisioningv1alpha1.DPUDevice); ok {
				r.enqueueHostsWithSerial(ctx, q, device.Spec.SerialNumber, bmhClaimSerialIndex, false)
			}
		},
	}
}

// enqueueHostsWithSerial enqueues only the hosts the serial index points at.
// verify schedules one fresh read: a host whose stored evidence already lists
// a new device still has to confirm that the device is there now, and a claim
// is only ever created by a scan. A device whose serial no host has seen waits
// for the sweep; it never triggers a fleet-wide scan.
func (r *Resolver) enqueueHostsWithSerial(
	ctx context.Context,
	q workqueue.TypedRateLimitingInterface[reconcile.Request],
	serial, field string,
	verify bool,
) {
	normalized := hostmapping.NormalizeSerial(serial)
	if normalized == "" {
		return
	}
	var hosts bmov1alpha1.BareMetalHostList
	if err := r.List(ctx, &hosts, client.MatchingFields{field: normalized}); err != nil {
		log.FromContext(ctx).Error(err, "failed to look up BareMetalHosts by serial")
		return
	}
	for i := range hosts.Items {
		key := types.NamespacedName{Namespace: hosts.Items[i].Namespace, Name: hosts.Items[i].Name}
		if verify {
			r.markVerify(key)
		}
		q.Add(reconcile.Request{NamespacedName: key})
	}
}

// bmhUpdateNeedsReconcile compares only the BMH fields the scan reads, so
// BMO's frequent status writes during provisioning do not start a Redfish
// scan and the operator-owned annotations never trigger one.
func bmhUpdateNeedsReconcile(e event.UpdateEvent) bool {
	oldBMH, ok := e.ObjectOld.(*bmov1alpha1.BareMetalHost)
	if !ok {
		return true
	}
	newBMH, ok := e.ObjectNew.(*bmov1alpha1.BareMetalHost)
	if !ok {
		return true
	}
	return !oldBMH.DeletionTimestamp.Equal(newBMH.DeletionTimestamp) ||
		!equality.Semantic.DeepEqual(oldBMH.Spec.BMC, newBMH.Spec.BMC) ||
		!equality.Semantic.DeepEqual(oldBMH.Status.GoodCredentials, newBMH.Status.GoodCredentials) ||
		!equality.Semantic.DeepEqual(hardwareNICs(oldBMH), hardwareNICs(newBMH))
}

func hardwareNICs(bmh *bmov1alpha1.BareMetalHost) []bmov1alpha1.NIC {
	if bmh.Status.HardwareDetails == nil {
		return nil
	}
	return bmh.Status.HardwareDetails.NIC
}

func (r *Resolver) event(obj runtime.Object, reason, message string) {
	if r.Recorder != nil {
		r.Recorder.Event(obj, corev1.EventTypeWarning, reason, message)
	}
}
