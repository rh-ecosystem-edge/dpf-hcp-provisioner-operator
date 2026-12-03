package bmhinventory

import (
	"context"
	"fmt"
	"sort"
	"strings"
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
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !bmh.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil
	}
	logger := log.FromContext(ctx).WithValues("bmh", req.NamespacedName, "bmc", bmh.Spec.BMC.Address)
	logger.Info("reconciling BMH inventory")

	requeue := ctrl.Result{}
	if r.Resync > 0 {
		requeue.RequeueAfter = r.Resync
	}

	if bmh.Spec.BMC.Address == "" || bmh.Spec.BMC.CredentialsName == "" {
		logger.Info("BMH has no BMC address or credentials")
		r.event(&bmh, corev1.EventTypeWarning, EventBMCRedfishError, "BMH has no BMC address or credentials")
		return requeue, nil
	}

	var secret corev1.Secret
	secretKey := types.NamespacedName{Namespace: bmh.Namespace, Name: bmh.Spec.BMC.CredentialsName}
	if err := r.Get(ctx, secretKey, &secret); err != nil {
		logger.Info("BMC credentials secret not found", "secret", secretKey)
		r.event(&bmh, corev1.EventTypeWarning, EventBMCRedfishError,
			fmt.Sprintf("read BMC credentials %s: %v", secretKey, err))
		return requeue, nil
	}
	creds := Credentials{
		Username: string(secret.Data["username"]),
		Password: string(secret.Data["password"]),
	}
	if creds.Username == "" || creds.Password == "" {
		logger.Info("BMC credentials secret lacks username or password", "secret", secretKey)
		r.event(&bmh, corev1.EventTypeWarning, EventBMCRedfishError, "BMC credentials secret lacks username or password")
		return requeue, nil
	}

	serials, err := r.Redfish.SerialNumbers(ctx, bmh.Spec.BMC.Address, creds, bmh.Spec.BMC.DisableCertificateVerification)
	if err != nil {
		logger.Error(err, "failed to read BMC inventory")
		r.event(&bmh, corev1.EventTypeWarning, EventBMCRedfishError, fmt.Sprintf("read BMC inventory: %v", err))
		return ctrl.Result{}, err
	}

	known, err := r.knownDPUSerials(ctx)
	if err != nil {
		return ctrl.Result{}, err
	}
	matched := matchKnownSerials(serials, known)
	if len(matched) == 0 {
		logger.Info("no DPU serial matched the BMC inventory")
		r.event(&bmh, corev1.EventTypeWarning, EventDPUSerialNotFound,
			"no NVIDIA/Mellanox serial from the BMC matches a DPUDevice")
		return requeue, nil
	}

	desired := strings.Join(matched, ",")
	if bmh.Annotations[hostmapping.BMHSerialsAnnotation] == desired {
		return requeue, nil
	}

	patch := fmt.Sprintf(`{"metadata":{"annotations":{%q:%q}}}`, hostmapping.BMHSerialsAnnotation, desired)
	if err := r.Patch(ctx, &bmh, client.RawPatch(types.MergePatchType, []byte(patch))); err != nil {
		return ctrl.Result{}, err
	}
	logger.Info("wrote DPU serial mapping", "serials", matched)
	return requeue, nil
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

func (r *Resolver) event(obj runtime.Object, eventType, reason, message string) {
	if r.Recorder != nil {
		r.Recorder.Event(obj, eventType, reason, message)
	}
}
