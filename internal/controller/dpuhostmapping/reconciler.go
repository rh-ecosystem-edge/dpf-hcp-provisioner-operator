package dpuhostmapping

import (
	"context"
	"errors"
	"time"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	provisioningv1alpha1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	operatorv1alpha1 "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/api/v1alpha1"
	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/common"
	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/hostmapping"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

const (
	agentBMHLabel                      = "agent-install.openshift.io/bmh"
	agentMachineRefLabel               = "agentMachineRef"
	agentMachineRefNamespaceAnnotation = "agentMachineRefNamespace"
)

var agentGVK = schema.GroupVersionKind{
	Group: "agent-install.openshift.io", Version: "v1beta1", Kind: "Agent",
}

// projectorKey is the single queue key every watched event maps to. The
// projector recomputes the whole row set from the cache; the queue coalesces.
var projectorKey = types.NamespacedName{Name: "dpuhostmapping"}

// Reconciler projects every card-to-host row into a DPUHostMapping object.
type Reconciler struct {
	client.Client
	// MachineGVK and AgentMachineGVK are the served versions DiscoverAPIs
	// selected at startup. Both are required.
	MachineGVK      schema.GroupVersionKind
	AgentMachineGVK schema.GroupVersionKind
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

// bmhSerialIndexField indexes BareMetalHosts by every normalized serial in
// their hardware inventory annotation. The inventory is evidence: a card is
// matched by looking its observed serial up here.
const bmhSerialIndexField = "dpuhostmapping-bmh-hardware-serial"

func bmhSerialIndex(o client.Object) []string {
	bmh, ok := o.(*bmov1alpha1.BareMetalHost)
	if !ok {
		return nil
	}
	return hostmapping.ParseSerials(bmh.Annotations[hostmapping.BMHHardwareSerialsAnnotation])
}

// SetupWithManager registers the indexes and the projector. Every relevant
// change maps to one queue key, including our own CRs so a deleted or edited
// projection is rebuilt.
func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	if r.MachineGVK.Empty() || r.AgentMachineGVK.Empty() {
		return errors.New("dpuhostmapping: MachineGVK and AgentMachineGVK must be set from DiscoverAPIs")
	}
	if err := mgr.GetFieldIndexer().IndexField(
		context.Background(), &bmov1alpha1.BareMetalHost{}, bmhSerialIndexField, bmhSerialIndex,
	); err != nil {
		return err
	}

	enqueue := handler.EnqueueRequestsFromMapFunc(func(context.Context, client.Object) []reconcile.Request {
		return []reconcile.Request{{NamespacedName: projectorKey}}
	})

	return ctrl.NewControllerManagedBy(mgr).
		// Readiness, the observed serial and the mode live in the device status.
		Watches(&provisioningv1alpha1.DPUDevice{}, enqueue).
		Watches(&provisioningv1alpha1.DPU{}, enqueue).
		Watches(&provisioningv1alpha1.DPUNode{}, enqueue).
		// The node-effect hold is released by a person, outside this operator;
		// the row must follow that annotation without waiting for another event.
		Watches(&provisioningv1alpha1.DPUNodeMaintenance{}, enqueue).
		Watches(&bmov1alpha1.BareMetalHost{}, enqueue).
		Watches(newUnstructured(agentGVK), enqueue).
		Watches(newUnstructured(r.AgentMachineGVK), enqueue).
		Watches(newUnstructured(r.MachineGVK), enqueue).
		// Our own rows are watched so a deleted or edited projection is rebuilt.
		// The spec is immutable, so only a create, delete or generation change
		// needs a pass; the projector's own status writes would otherwise queue
		// one redundant full projection each.
		Watches(&operatorv1alpha1.DPUHostMapping{}, enqueue,
			builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		// The feature flag lives on the operator config; re-run so disabling
		// removes the projections without a restart.
		Watches(&operatorv1alpha1.DPFHCPProvisionerConfig{}, enqueue).
		Named("dpuhostmapping").
		Complete(r)
}
