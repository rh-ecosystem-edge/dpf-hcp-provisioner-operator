package bmhinventory

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/go-logr/logr"
	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	provisioningv1alpha1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/hostmapping"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
)

const (
	// EventDPUSerialNotFound means the BMC inventory yielded no serial that DPF
	// manages for this host.
	EventDPUSerialNotFound = "DPUSerialNotFound"
	// EventBMCRedfishError means the BMC could not be read.
	EventBMCRedfishError = "BMCRedfishError"
	// EventBMCSerialNotReady means the BMC answered but its inventory is not
	// populated yet; the resolver retries quickly for a bounded window.
	EventBMCSerialNotReady = "BMCSerialNotReady"
)

// Resolver discovers DPU serials from a host BMC and writes them onto the BMH.
type Resolver struct {
	client.Client
	Redfish  RedfishClient
	Recorder record.EventRecorder
	Resync   time.Duration
	// Now overrides the clock for tests; the retry window is time-based.
	Now func() time.Time

	// notReadyMu guards the bounded fast-retry windows used when a BMC answers
	// before it has populated its inventory.
	notReadyMu     sync.Mutex
	notReadyStates map[types.NamespacedName]*notReadyState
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
			// The object is gone; drop any retry window so a later same-name
			// object does not inherit it.
			r.clearNotReadyByName(req.NamespacedName)
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}
	if !bmh.DeletionTimestamp.IsZero() {
		r.clearNotReady(&bmh)
		return ctrl.Result{}, nil
	}
	logger := log.FromContext(ctx).WithValues("bmh", req.NamespacedName, "bmc", BMCAddressHost(bmh.Spec.BMC.Address))
	logger.V(1).Info("reconciling BMH inventory")

	requeue := ctrl.Result{}
	if r.Resync > 0 {
		requeue.RequeueAfter = r.Resync
	}

	if bmh.Spec.BMC.Address == "" || bmh.Spec.BMC.CredentialsName == "" {
		logger.Info("BMH has no BMC address or credentials")
		r.event(&bmh, EventBMCRedfishError, "BMH has no BMC address or credentials")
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
		if bmh.Annotations[hostmapping.BMHSerialsErrorAnnotation] != message {
			logger.Info("BMC inventory failed", "error", err, "state", message)
			r.event(&bmh, EventBMCRedfishError, message)
			if patchErr := r.patchAnnotations(ctx, &bmh, map[string]any{
				hostmapping.BMHSerialsErrorAnnotation: message,
			}); patchErr != nil {
				return ctrl.Result{}, patchErr
			}
		} else {
			logger.V(1).Info("BMC inventory still failing", "error", err)
		}
		switch {
		case errors.Is(err, ErrBMCAuth), errors.Is(err, ErrBMCUnsupported):
			// A retry cannot help until the BMH or its credentials change; the
			// periodic resync is the safety net. No error, no backoff loop.
			logger.Info("skipping BMC inventory until the configuration changes")
			return requeue, nil
		default:
			// A transient network or 5xx failure: retry sooner than the resync.
			requeue.RequeueAfter = time.Minute
			return requeue, nil
		}
	}

	// An empty scan cannot match any device, and the NotReady retry path runs
	// every 10 s; do not list every DPUDevice for it.
	var matched []string
	if len(serials) > 0 {
		known, err := r.knownDPUSerials(ctx)
		if err != nil {
			return ctrl.Result{}, err
		}
		matched = matchKnownSerials(serials, known)
	}
	if len(matched) == 0 {
		return r.reconcileUnmatched(ctx, &bmh, requeue, logger)
	}
	r.clearNotReady(&bmh)

	annotations := map[string]any{}
	if _, hadError := bmh.Annotations[hostmapping.BMHSerialsErrorAnnotation]; hadError {
		annotations[hostmapping.BMHSerialsErrorAnnotation] = nil
	}
	desired := strings.Join(matched, ",")
	if bmh.Annotations[hostmapping.BMHSerialsAnnotation] != desired {
		annotations[hostmapping.BMHSerialsAnnotation] = desired
	}
	if len(annotations) == 0 {
		return requeue, nil
	}

	if err := r.patchAnnotations(ctx, &bmh, annotations); err != nil {
		return ctrl.Result{}, err
	}
	logger.Info("wrote DPU serial mapping", "serials", matched)
	return requeue, nil
}

// reconcileUnmatched handles a scan that matched no DPF-managed serial: a
// bounded NotReady retry while a DPU is expected, or a settled no-DPU result.
// It gates on the matched set, not on an empty scan, because a non-DPU Mellanox
// serial can appear before the BlueField serial does.
func (r *Resolver) reconcileUnmatched(ctx context.Context, bmh *bmov1alpha1.BareMetalHost, requeue ctrl.Result, logger logr.Logger) (ctrl.Result, error) {
	if retry, why := shouldFastRetry(bmh, r.now()); retry {
		elapsed, gaveUp, first := r.noteNotReady(bmh, why)
		message := fmt.Sprintf("NotReady: %s", why)
		if gaveUp {
			message = fmt.Sprintf("NotReady: %s (gave up after %s)", why, notReadyWindow)
		} else {
			requeue.RequeueAfter = notReadyRetryDelay
		}
		if bmh.Annotations[hostmapping.BMHSerialsErrorAnnotation] != message {
			if first || gaveUp {
				eventReason := EventBMCSerialNotReady
				if gaveUp {
					eventReason = EventDPUSerialNotFound
				}
				logger.Info("BMC inventory not ready", "reason", why, "gaveUp", gaveUp)
				r.event(bmh, eventReason, message)
			}
			// Keep the message stable for a given reason so re-patching the
			// owned annotation cannot self-trigger the reconcile loop.
			if err := r.patchAnnotations(ctx, bmh, map[string]any{
				hostmapping.BMHSerialsErrorAnnotation: message,
			}); err != nil {
				return ctrl.Result{}, err
			}
		}
		logger.V(1).Info("BMC inventory still not ready", "reason", why, "elapsed", elapsed, "gaveUp", gaveUp)
		return requeue, nil
	}

	r.clearNotReady(bmh)
	logger.V(1).Info("no DPU serial matched the BMC inventory")
	r.event(bmh, EventDPUSerialNotFound,
		"no NVIDIA/Mellanox serial from the BMC matches a DPUDevice")
	annotations := map[string]any{}
	if _, hadError := bmh.Annotations[hostmapping.BMHSerialsErrorAnnotation]; hadError {
		annotations[hostmapping.BMHSerialsErrorAnnotation] = nil
	}
	// A confident scan (inspected, no DPU at all) must drop a stale serial so a
	// reused or moved BMH cannot keep claiming a host.
	if hardwareKnown(bmh) && !hasDPUHardware(bmh) {
		if _, hadSerials := bmh.Annotations[hostmapping.BMHSerialsAnnotation]; hadSerials {
			annotations[hostmapping.BMHSerialsAnnotation] = nil
		}
	}
	if len(annotations) > 0 {
		if err := r.patchAnnotations(ctx, bmh, annotations); err != nil {
			return ctrl.Result{}, err
		}
	}
	return requeue, nil
}

// patchAnnotations applies only the given annotation keys; a nil value deletes
// the key. The patch is optimistic-locked so a BMH recreated under the same
// name cannot receive a scan result computed against the old object.
func (r *Resolver) patchAnnotations(ctx context.Context, bmh *bmov1alpha1.BareMetalHost, annotations map[string]any) error {
	base := bmh.DeepCopy()
	patch := client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})
	if bmh.Annotations == nil && len(annotations) > 0 {
		bmh.Annotations = map[string]string{}
	}
	for key, value := range annotations {
		if value == nil {
			delete(bmh.Annotations, key)
			continue
		}
		text, ok := value.(string)
		if !ok {
			return fmt.Errorf("annotation %s: unsupported value type %T", key, value)
		}
		bmh.Annotations[key] = text
	}
	return r.Patch(ctx, bmh, patch)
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

// SetupWithManager registers the resolver for BMHs. Updates that only touch the
// two annotations this controller owns are ignored so its own patch cannot
// re-trigger the reconcile loop (the bounded retry uses RequeueAfter instead).
func (r *Resolver) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&bmov1alpha1.BareMetalHost{}, builder.WithPredicates(predicate.Funcs{
			UpdateFunc: bmhUpdateNeedsReconcile,
		})).
		Named("bmhinventory").
		Complete(r)
}

// bmhUpdateNeedsReconcile reports whether a BMH update carries information the
// inventory scan depends on. Spec, status, labels, annotations, finalizers,
// generation and deletion all matter; only the operator-owned serial/error
// annotations are ignored.
func bmhUpdateNeedsReconcile(e event.UpdateEvent) bool {
	oldBMH, ok := e.ObjectOld.(*bmov1alpha1.BareMetalHost)
	if !ok {
		return true
	}
	newBMH, ok := e.ObjectNew.(*bmov1alpha1.BareMetalHost)
	if !ok {
		return true
	}
	return oldBMH.Generation != newBMH.Generation ||
		!oldBMH.DeletionTimestamp.Equal(newBMH.DeletionTimestamp) ||
		!equality.Semantic.DeepEqual(oldBMH.Spec, newBMH.Spec) ||
		!equality.Semantic.DeepEqual(oldBMH.Status, newBMH.Status) ||
		!equality.Semantic.DeepEqual(oldBMH.Labels, newBMH.Labels) ||
		!equality.Semantic.DeepEqual(oldBMH.Finalizers, newBMH.Finalizers) ||
		!equality.Semantic.DeepEqual(annotationsWithoutOwned(oldBMH), annotationsWithoutOwned(newBMH))
}

func annotationsWithoutOwned(bmh *bmov1alpha1.BareMetalHost) map[string]string {
	out := make(map[string]string, len(bmh.Annotations))
	for key, value := range bmh.Annotations {
		switch key {
		case hostmapping.BMHSerialsAnnotation, hostmapping.BMHSerialsErrorAnnotation:
			continue
		}
		out[key] = value
	}
	return out
}

func (r *Resolver) event(obj runtime.Object, reason, message string) {
	if r.Recorder != nil {
		r.Recorder.Event(obj, corev1.EventTypeWarning, reason, message)
	}
}
