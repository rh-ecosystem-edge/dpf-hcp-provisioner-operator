package bmhinventory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	provisioningv1alpha1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/hostmapping"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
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

	// notReadyMu guards the bounded fast-retry counters used when a BMC
	// answers before it has populated its inventory.
	notReadyMu       sync.Mutex
	notReadyAttempts map[types.UID]int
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
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !bmh.DeletionTimestamp.IsZero() {
		r.clearNotReady(&bmh)
		return ctrl.Result{}, nil
	}
	logger := log.FromContext(ctx).WithValues("bmh", req.NamespacedName, "bmc", BMCAddressHost(bmh.Spec.BMC.Address))
	logger.Info("reconciling BMH inventory")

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

	known, err := r.knownDPUSerials(ctx)
	if err != nil {
		return ctrl.Result{}, err
	}
	matched := matchKnownSerials(serials, known)
	if len(matched) == 0 {
		if len(serials) == 0 {
			if retry, why := shouldFastRetry(&bmh, time.Now()); retry {
				attempt := r.nextNotReadyAttempt(&bmh)
				if attempt <= maxNotReadyAttempts {
					message := fmt.Sprintf("NotReady: %s (attempt %d/%d)", why, attempt, maxNotReadyAttempts)
					if bmh.Annotations[hostmapping.BMHSerialsErrorAnnotation] != message {
						if attempt == 1 {
							logger.Info("BMC inventory not ready, retrying", "reason", why)
							r.event(&bmh, EventBMCSerialNotReady, message)
						}
						if err := r.patchAnnotations(ctx, &bmh, map[string]any{
							hostmapping.BMHSerialsErrorAnnotation: message,
						}); err != nil {
							return ctrl.Result{}, err
						}
					}
					logger.V(1).Info("BMC inventory still not ready", "attempt", attempt, "reason", why)
					requeue.RequeueAfter = notReadyRetryDelay
					return requeue, nil
				}
				message := fmt.Sprintf("NotReady: %s (gave up after %d attempts)", why, maxNotReadyAttempts)
				if bmh.Annotations[hostmapping.BMHSerialsErrorAnnotation] != message {
					logger.Info("BMC inventory still not ready after the fast window", "reason", why)
					r.event(&bmh, EventDPUSerialNotFound, message)
					if err := r.patchAnnotations(ctx, &bmh, map[string]any{
						hostmapping.BMHSerialsErrorAnnotation: message,
					}); err != nil {
						return ctrl.Result{}, err
					}
				}
				return requeue, nil
			}
		}
		r.clearNotReady(&bmh)
		logger.Info("no DPU serial matched the BMC inventory")
		r.event(&bmh, EventDPUSerialNotFound,
			"no NVIDIA/Mellanox serial from the BMC matches a DPUDevice")
		if _, hadError := bmh.Annotations[hostmapping.BMHSerialsErrorAnnotation]; hadError {
			if err := r.patchAnnotations(ctx, &bmh, map[string]any{
				hostmapping.BMHSerialsErrorAnnotation: nil,
			}); err != nil {
				return ctrl.Result{}, err
			}
		}
		return requeue, nil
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

// patchAnnotations applies only the given annotation keys; a nil value deletes
// the key.
func (r *Resolver) patchAnnotations(ctx context.Context, bmh *bmov1alpha1.BareMetalHost, annotations map[string]any) error {
	patch, err := json.Marshal(map[string]any{
		"metadata": map[string]any{"annotations": annotations},
	})
	if err != nil {
		return err
	}
	return r.Patch(ctx, bmh, client.RawPatch(types.MergePatchType, patch))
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

// SetupWithManager registers the resolver for BMHs.
func (r *Resolver) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&bmov1alpha1.BareMetalHost{}).
		Named("bmhinventory").
		Complete(r)
}

func (r *Resolver) event(obj runtime.Object, reason, message string) {
	if r.Recorder != nil {
		r.Recorder.Event(obj, corev1.EventTypeWarning, reason, message)
	}
}
