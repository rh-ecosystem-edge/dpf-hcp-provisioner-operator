package bmhinventory

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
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
	// EventBMCSerialNotReady means the BMC answered but its inventory is not
	// populated yet; the resolver keeps retrying on the short interval until a
	// serial matches or the host settles.
	EventBMCSerialNotReady = "BMCSerialNotReady"
)

// Resolver discovers DPU serials from a host BMC and writes them onto the BMH.
type Resolver struct {
	client.Client
	Redfish  RedfishClient
	Recorder record.EventRecorder
	Resync   time.Duration
}

// +kubebuilder:rbac:groups=metal3.io,resources=baremetalhosts,verbs=get;list;watch;patch
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get
// +kubebuilder:rbac:groups=provisioning.dpu.nvidia.com,resources=dpudevices,verbs=get;list;watch
// +kubebuilder:rbac:groups=provisioning.dpu.nvidia.com,resources=dpus,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=events,verbs=create;patch

// Reconcile reads the BMH BMC secret, queries the BMC inventory, matches the
// serials against DPF's DPUDevices, and patches only the owned annotation.
func (r *Resolver) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var bmh bmov1alpha1.BareMetalHost
	if err := r.Get(ctx, req.NamespacedName, &bmh); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}
	if !bmh.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil
	}
	logger := log.FromContext(ctx).WithValues("bmh", req.NamespacedName, "bmc", bmcAddressHost(bmh.Spec.BMC.Address))
	logger.V(1).Info("reconciling BMH inventory")

	requeue := ctrl.Result{}
	if r.Resync > 0 {
		requeue.RequeueAfter = r.Resync
	}

	enabled, err := common.HostRebootEnabled(ctx, r.Client)
	if err != nil {
		return ctrl.Result{}, err
	}
	if !enabled {
		logger.V(1).Info("host reboot feature disabled; skipping inventory scan")
		return requeue, nil
	}

	if bmh.Spec.BMC.Address == "" || bmh.Spec.BMC.CredentialsName == "" {
		logger.Info("BMH has no BMC address or credentials")
		r.event(&bmh, EventBMCRedfishError, "BMH has no BMC address or credentials")
		return requeue, nil
	}

	// BMO validates the BMC credentials before it registers a host, so a
	// non-empty goodCredentials reference is the hub's own evidence that this
	// BMC answered. Scanning a host whose BMC has never answered would hold a
	// worker on two timeouts per attempt for no information; BMO is already
	// retrying it, and its next status update wakes this controller.
	if bmh.Status.GoodCredentials.Reference == nil {
		logger.V(1).Info("BMC not validated by BMO yet; skipping inventory scan")
		return requeue, nil
	}

	var secret corev1.Secret
	secretKey := types.NamespacedName{Namespace: bmh.Namespace, Name: bmh.Spec.BMC.CredentialsName}
	if err := r.Get(ctx, secretKey, &secret); err != nil {
		logger.Info("BMC credentials secret not found", "secret", secretKey)
		r.event(&bmh, EventBMCRedfishError,
			fmt.Sprintf("read BMC credentials %s: %v", secretKey, err))
		return requeue, nil
	}
	creds := Credentials{
		Username: string(secret.Data["username"]),
		Password: string(secret.Data["password"]),
	}
	if creds.Username == "" || creds.Password == "" {
		logger.Info("BMC credentials secret lacks username or password", "secret", secretKey)
		r.event(&bmh, EventBMCRedfishError, "BMC credentials secret lacks username or password")
		return requeue, nil
	}

	serials, err := r.Redfish.SerialNumbers(ctx, bmh.Spec.BMC.Address, creds, bmh.Spec.BMC.DisableCertificateVerification)
	if err != nil {
		message := inventoryErrorMessage(err)
		logger.V(1).Info("BMC inventory failed", "error", err, "state", message)
		if patchErr := r.recordFailure(ctx, &bmh, EventBMCRedfishError, message); patchErr != nil {
			return ctrl.Result{}, patchErr
		}
		// Auth and unsupported errors cannot clear without a BMH change; the
		// 10-minute resync is the safety net. Network/5xx retry in 30 seconds.
		if !errors.Is(err, ErrBMCAuth) && !errors.Is(err, ErrBMCUnsupported) {
			requeue.RequeueAfter = retryDelay
		}
		return requeue, nil
	}

	// An empty scan cannot match any device; skip listing every DPUDevice.
	if len(serials) == 0 {
		return r.reconcileUnmatched(ctx, &bmh, requeue, logger)
	}
	known, err := r.knownDPUSerials(ctx)
	if err != nil {
		return ctrl.Result{}, err
	}
	matched := matchKnownSerials(serials, known)
	if len(matched) == 0 {
		return r.reconcileUnmatched(ctx, &bmh, requeue, logger)
	}

	desired := strings.Join(matched, ",")
	if err := r.patchAnnotations(ctx, &bmh,
		map[string]string{hostmapping.BMHSerialsAnnotation: desired},
		hostmapping.BMHSerialsErrorAnnotation); err != nil {
		return ctrl.Result{}, err
	}
	logger.Info("wrote DPU serial mapping", "serials", matched)
	return requeue, nil
}

// reconcileUnmatched handles a scan that matched no DPF-managed serial: a
// short retry while a DPU is expected, or a settled no-DPU result at the
// resync. It gates on the matched set, not on an empty scan, because a non-DPU
// Mellanox serial can appear before the BlueField serial does.
func (r *Resolver) reconcileUnmatched(ctx context.Context, bmh *bmov1alpha1.BareMetalHost, requeue ctrl.Result, logger logr.Logger) (ctrl.Result, error) {
	if hostmapping.HasDPUHardware(bmh) {
		logger.V(1).Info("BMC inventory not ready", "reason", notReadyReason)
		if err := r.recordFailure(ctx, bmh, EventBMCSerialNotReady, "NotReady: "+notReadyReason); err != nil {
			return ctrl.Result{}, err
		}
		requeue.RequeueAfter = retryDelay
		return requeue, nil
	}

	logger.V(1).Info("no DPU serial matched the BMC inventory")
	r.event(bmh, EventDPUSerialNotFound,
		"no NVIDIA/Mellanox serial from the BMC matches a DPUDevice")
	remove := []string{hostmapping.BMHSerialsErrorAnnotation}
	// A confident scan (inspected, no DPU at all) must drop a stale serial so a
	// reused or moved BMH cannot keep claiming a host.
	if hardwareKnown(bmh) && !hostmapping.HasDPUHardware(bmh) {
		remove = append(remove, hostmapping.BMHSerialsAnnotation)
	}
	return requeue, r.patchAnnotations(ctx, bmh, nil, remove...)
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

// recordFailure writes a stable failure message: the event and the owned
// annotation only when the text changed, so the 30-second retry neither spams
// events nor re-patches the same value.
func (r *Resolver) recordFailure(ctx context.Context, bmh *bmov1alpha1.BareMetalHost, reason, message string) error {
	if bmh.Annotations[hostmapping.BMHSerialsErrorAnnotation] == message {
		return nil
	}
	r.event(bmh, reason, message)
	return r.patchAnnotations(ctx, bmh, map[string]string{
		hostmapping.BMHSerialsErrorAnnotation: message,
	})
}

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
	return reason + ": " + err.Error()
}

func (r *Resolver) knownDPUSerials(ctx context.Context) (map[string]string, error) {
	var devices provisioningv1alpha1.DPUDeviceList
	if err := r.List(ctx, &devices); err != nil {
		return nil, err
	}
	known := make(map[string]string, len(devices.Items))
	for i := range devices.Items {
		dev := &devices.Items[i]
		serial := dev.Spec.SerialNumber
		if serial == "" {
			continue
		}
		known[hostmapping.NormalizeSerial(serial)] = strings.TrimSpace(serial)
	}
	return known, nil
}

func matchKnownSerials(bmcSerials []string, known map[string]string) []string {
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
// that only touch the two annotations this controller owns are ignored so its
// own patch cannot re-trigger the reconcile loop (the short retry uses
// RequeueAfter instead). The BMH annotation is a link to DPF devices, so a
// DPUDevice created, deleted or re-serialized before or after the BMH is
// scanned must re-run the affected hosts immediately, not at the resync.
func (r *Resolver) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&bmov1alpha1.BareMetalHost{}, builder.WithPredicates(predicate.Funcs{
			UpdateFunc: bmhUpdateNeedsReconcile,
		})).
		Watches(&provisioningv1alpha1.DPUDevice{}, r.dpuDeviceHandler()).
		// The feature flag lives on the operator config; a change re-runs
		// every host so disabling stops scans without a restart.
		Watches(&dpfhcpv1alpha1.DPFHCPProvisionerConfig{}, handler.EnqueueRequestsFromMapFunc(r.allHosts)).
		Named("bmhinventory").
		Complete(r)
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
// link, so the affected set is computed from the annotation and from the
// inspected NIC inventory.
func (r *Resolver) dpuDeviceHandler() handler.EventHandler {
	return handler.Funcs{
		CreateFunc: func(ctx context.Context, e event.CreateEvent, q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			if device, ok := e.Object.(*provisioningv1alpha1.DPUDevice); ok {
				r.enqueueHostsWithSerial(ctx, q, device.Spec.SerialNumber, false)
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
			r.enqueueHostsWithSerial(ctx, q, oldDevice.Spec.SerialNumber, true)
			r.enqueueHostsWithSerial(ctx, q, newDevice.Spec.SerialNumber, false)
		},
		DeleteFunc: func(ctx context.Context, e event.DeleteEvent, q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			if device, ok := e.Object.(*provisioningv1alpha1.DPUDevice); ok {
				r.enqueueHostsWithSerial(ctx, q, device.Spec.SerialNumber, true)
			}
		},
	}
}

// enqueueHostsWithSerial enqueues the hosts whose annotation may need to change.
// annotated selects hosts that already claim the serial (the device is gone or
// was renamed); otherwise it selects hosts that could now match it: an
// inspected host reporting a DPU, or one whose inspection has not populated yet.
// A settled host with no DPU in its NIC inventory cannot match a new device.
func (r *Resolver) enqueueHostsWithSerial(ctx context.Context, q workqueue.TypedRateLimitingInterface[reconcile.Request], serial string, annotated bool) {
	normalized := hostmapping.NormalizeSerial(serial)
	if normalized == "" {
		return
	}
	var hosts bmov1alpha1.BareMetalHostList
	if err := r.List(ctx, &hosts); err != nil {
		log.FromContext(ctx).Error(err, "failed to list BareMetalHosts for DPUDevice fan-out")
		return
	}
	for _, key := range hostsToRescan(hosts.Items, normalized, annotated) {
		q.Add(reconcile.Request{NamespacedName: key})
	}
}

// hostsToRescan selects the hosts a serial change can affect, in the spelling
// the work queue uses.
func hostsToRescan(hosts []bmov1alpha1.BareMetalHost, normalized string, annotated bool) []types.NamespacedName {
	out := make([]types.NamespacedName, 0, len(hosts))
	for i := range hosts {
		bmh := &hosts[i]
		claims := slices.Contains(
			hostmapping.ParseSerials(bmh.Annotations[hostmapping.BMHSerialsAnnotation]), normalized)
		if annotated != claims {
			continue
		}
		if !annotated && hardwareKnown(bmh) && !hostmapping.HasDPUHardware(bmh) {
			continue
		}
		out = append(out, types.NamespacedName{Namespace: bmh.Namespace, Name: bmh.Name})
	}
	return out
}

// bmhUpdateNeedsReconcile compares only the BMH fields the scan reads, so
// BMO's frequent status writes during provisioning do not start a Redfish
// scan and the two operator-owned annotations never trigger one.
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
