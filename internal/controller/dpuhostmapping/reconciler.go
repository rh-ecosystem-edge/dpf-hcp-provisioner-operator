package dpuhostmapping

import (
	"context"
	"time"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	provisioningv1alpha1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	operatorv1alpha1 "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/api/v1alpha1"
	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/common"
	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/hostmapping"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

const (
	agentBMHLabel                      = "agent-install.openshift.io/bmh"
	agentMachineRefLabel               = "agentMachineRef"
	agentMachineRefNamespaceAnnotation = "agentMachineRefNamespace"
)

var (
	agentGVK = schema.GroupVersionKind{
		Group: "agent-install.openshift.io", Version: "v1beta1", Kind: "Agent",
	}
	// machineGVK and agentMachineGVK are the 4.22 baseline APIs.
	machineGVK = schema.GroupVersionKind{
		Group: "cluster.x-k8s.io", Version: "v1beta1", Kind: "Machine",
	}
	agentMachineGVK = schema.GroupVersionKind{
		Group: "capi-provider.agent-install.openshift.io", Version: "v1beta1", Kind: "AgentMachine",
	}
)

// projectorKey is the single queue key every watched event maps to. The
// projector recomputes the whole row set from the cache; the queue coalesces.
var projectorKey = types.NamespacedName{Name: "dpuhostmapping"}

// Reconciler projects every card-to-host row into a DPUHostMapping object.
type Reconciler struct {
	client.Client
	// FirmwareGVK is the served HostFirmwareComponents version. It is empty
	// when the optional API is not installed, which disables the serial
	// fallback. Explicit BMH associations work without it.
	FirmwareGVK schema.GroupVersionKind
	// Now stamps condition transitions. Leave it nil to use the wall clock.
	Now func() time.Time
}

func (r *Reconciler) now() metav1.Time {
	if r.Now != nil {
		return metav1.NewTime(r.Now()).Rfc3339Copy()
	}
	return metav1.Now().Rfc3339Copy()
}

// +kubebuilder:rbac:groups=provisioning.dpu.hcp.io,resources=dpuhostmappings,verbs=get;list;watch;create;update;delete
// +kubebuilder:rbac:groups=provisioning.dpu.hcp.io,resources=dpuhostmappings/status,verbs=get;update
// +kubebuilder:rbac:groups=provisioning.dpu.nvidia.com,resources=dpudevices,verbs=get;list;watch
// +kubebuilder:rbac:groups=provisioning.dpu.nvidia.com,resources=dpunodes,verbs=get;list;watch
// +kubebuilder:rbac:groups=provisioning.dpu.nvidia.com,resources=dpus,verbs=get;list;watch
// +kubebuilder:rbac:groups=provisioning.dpu.nvidia.com,resources=dpunodemaintenances,verbs=get;list;watch
// +kubebuilder:rbac:groups=metal3.io,resources=baremetalhosts,verbs=get;list;watch
// +kubebuilder:rbac:groups=metal3.io,resources=hostfirmwarecomponents,verbs=get;list;watch
// +kubebuilder:rbac:groups=agent-install.openshift.io,resources=agents,verbs=get;list;watch
// +kubebuilder:rbac:groups=capi-provider.agent-install.openshift.io,resources=agentmachines,verbs=get;list;watch
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=agentmachines,verbs=get;list;watch
// +kubebuilder:rbac:groups=cluster.x-k8s.io,resources=machines,verbs=get;list;watch

// Reconcile rebuilds the projection from the informer cache. Every watched
// change enqueues the same key; there is no per-cluster fan-out.
func (r *Reconciler) Reconcile(ctx context.Context, _ ctrl.Request) (ctrl.Result, error) {
	enabled, err := common.DPUHostMappingEnabled(ctx, r.Client)
	if err != nil {
		return ctrl.Result{}, err
	}
	if !enabled {
		// Nothing desired: the full-set diff deletes every projection.
		return ctrl.Result{}, r.project(ctx, nil)
	}

	entries, err := r.resolveEntries(ctx)
	if err != nil {
		return ctrl.Result{}, err
	}
	if err := r.project(ctx, entries); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{}, nil
}

func newUnstructured(gvk schema.GroupVersionKind) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{Object: map[string]any{}}
	obj.SetGroupVersionKind(gvk)
	return obj
}

func newUnstructuredList(gvk schema.GroupVersionKind) *unstructured.UnstructuredList {
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(gvk.GroupVersion().WithKind(gvk.Kind + "List"))
	return list
}

func nestedString(obj map[string]any, fields ...string) string {
	value, found, err := unstructured.NestedString(obj, fields...)
	if err != nil || !found {
		return ""
	}
	return value
}

const (
	// bmhDPUNodeIndexField indexes BMHs by the DPUNode name in their explicit
	// host.dpu.hcp.io/dpu-node annotation. BMHs with an absent or empty
	// annotation are not indexed.
	bmhDPUNodeIndexField = "dpuhostmapping-bmh-dpu-node"
	// hfcNICSerialIndexField indexes HostFirmwareComponents by every
	// normalized NIC serial in status.components.
	hfcNICSerialIndexField = "dpuhostmapping-hfc-nic-serial"
)

func bmhDPUNodeIndex(o client.Object) []string {
	bmh, ok := o.(*bmov1alpha1.BareMetalHost)
	if !ok {
		return nil
	}
	name, present := hostmapping.DPUNodeClaim(bmh.Annotations)
	if !present || name == "" {
		return nil
	}
	return []string{name}
}

func hfcNICSerialIndex(o client.Object) []string {
	hfc, ok := o.(*bmov1alpha1.HostFirmwareComponents)
	if !ok {
		return nil
	}
	return hostmapping.NICSerials(hfc.Status.Components)
}

// projectionWatchPredicate re-runs the projector for spec and metadata
// changes, including the labels and owner references it repairs, but not for
// its own status writes. GenerationChangedPredicate alone would drop the
// metadata edits.
func projectionWatchPredicate() predicate.Funcs {
	return predicate.Funcs{
		UpdateFunc: func(e event.UpdateEvent) bool {
			if e.ObjectOld.GetGeneration() != e.ObjectNew.GetGeneration() {
				return true
			}
			return !equality.Semantic.DeepEqual(e.ObjectOld.GetLabels(), e.ObjectNew.GetLabels()) ||
				!equality.Semantic.DeepEqual(e.ObjectOld.GetAnnotations(), e.ObjectNew.GetAnnotations()) ||
				!equality.Semantic.DeepEqual(e.ObjectOld.GetOwnerReferences(), e.ObjectNew.GetOwnerReferences())
		},
	}
}

// SetupWithManager registers the indexes and the projector. Every relevant
// change maps to one queue key, including our own CRs so a deleted or edited
// projection is rebuilt.
func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	if err := mgr.GetFieldIndexer().IndexField(
		context.Background(), &bmov1alpha1.BareMetalHost{}, bmhDPUNodeIndexField, bmhDPUNodeIndex,
	); err != nil {
		return err
	}
	if !r.FirmwareGVK.Empty() {
		if err := mgr.GetFieldIndexer().IndexField(
			context.Background(), &bmov1alpha1.HostFirmwareComponents{}, hfcNICSerialIndexField, hfcNICSerialIndex,
		); err != nil {
			return err
		}
	}

	enqueue := handler.EnqueueRequestsFromMapFunc(func(context.Context, client.Object) []reconcile.Request {
		return []reconcile.Request{{NamespacedName: projectorKey}}
	})

	controller := ctrl.NewControllerManagedBy(mgr).
		// Readiness, the observed serial and the mode live in the device status.
		Watches(&provisioningv1alpha1.DPUDevice{}, enqueue).
		Watches(&provisioningv1alpha1.DPU{}, enqueue).
		Watches(&provisioningv1alpha1.DPUNode{}, enqueue).
		// The node-effect hold is released by a person, outside this operator;
		// the row must follow that annotation without waiting for another event.
		Watches(&provisioningv1alpha1.DPUNodeMaintenance{}, enqueue).
		Watches(&bmov1alpha1.BareMetalHost{}, enqueue).
		Watches(newUnstructured(agentGVK), enqueue).
		Watches(newUnstructured(agentMachineGVK), enqueue).
		Watches(newUnstructured(machineGVK), enqueue).
		// Our own rows are watched so a deleted or edited projection is rebuilt.
		// The predicate ignores status-only writes, which the projector itself
		// makes, but keeps metadata edits so labels and owner references heal.
		Watches(&operatorv1alpha1.DPUHostMapping{}, enqueue,
			builder.WithPredicates(projectionWatchPredicate())).
		// The feature flag lives on the operator config; re-run so disabling
		// removes the projections without a restart.
		Watches(&operatorv1alpha1.DPFHCPProvisionerConfig{}, enqueue)

	if !r.FirmwareGVK.Empty() {
		controller = controller.Watches(&bmov1alpha1.HostFirmwareComponents{}, enqueue)
	}
	return controller.Named("dpuhostmapping").Complete(r)
}

var (
	// firmwareComponentsGVK is optional. The explicit BMH association works
	// without it; it only enables the serial fallback.
	firmwareComponentsGVK = bmov1alpha1.GroupVersion.WithKind("HostFirmwareComponents")
	requiredGVKs          = []schema.GroupVersionKind{bmhGVK, agentGVK, machineGVK, agentMachineGVK}
)

// RequiredAPIsServed reports whether the 4.22 baseline APIs are installed.
func RequiredAPIsServed(mapper meta.RESTMapper) (bool, error) {
	for _, gvk := range requiredGVKs {
		served, err := hostmapping.IsServed(mapper, gvk)
		if err != nil || !served {
			return false, err
		}
	}
	return true, nil
}

// DiscoverFirmwareAPI reports whether the optional HostFirmwareComponents
// API is served. A missing API is not an error: the mapping controller then
// runs with explicit associations only.
func DiscoverFirmwareAPI(mapper meta.RESTMapper) (schema.GroupVersionKind, bool, error) {
	return firstServed(mapper, []schema.GroupVersionKind{firmwareComponentsGVK})
}

func firstServed(mapper meta.RESTMapper, candidates []schema.GroupVersionKind) (schema.GroupVersionKind, bool, error) {
	for _, gvk := range candidates {
		served, err := hostmapping.IsServed(mapper, gvk)
		if err != nil {
			return schema.GroupVersionKind{}, false, err
		}
		if served {
			return gvk, true, nil
		}
	}
	return schema.GroupVersionKind{}, false, nil
}
