package dpuhostmapping

import (
	"context"
	"slices"
	"time"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	provisioningv1alpha1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	operatorv1alpha1 "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/api/v1alpha1"
	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/common"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
)

const (
	agentBMHLabel                      = "agent-install.openshift.io/bmh"
	agentMachineRefLabel               = "agentMachineRef"
	agentMachineRefNamespaceAnnotation = "agentMachineRefNamespace"

	// bmhDPUNodeIndexField indexes BMHs by the DPUNode namespace/name in their
	// explicit host.dpu.hcp.io/dpu-node annotation. BMHs with an absent or
	// malformed annotation are not indexed.
	bmhDPUNodeIndexField = "dpuhostmapping-bmh-dpu-node"
	// hfcNICSerialIndexField indexes HostFirmwareComponents by every normalized
	// NIC serial in status.components.
	hfcNICSerialIndexField = "dpuhostmapping-hfc-nic-serial"
)

var (
	agentGVK = schema.GroupVersionKind{
		Group: "agent-install.openshift.io", Version: "v1beta1", Kind: "Agent",
	}
	// machineGVK is the 4.22 Cluster API version.
	machineGVK = schema.GroupVersionKind{
		Group: "cluster.x-k8s.io", Version: "v1beta1", Kind: "Machine",
	}
	agentMachineGK = schema.GroupKind{
		Group: "capi-provider.agent-install.openshift.io", Kind: "AgentMachine",
	}
	requiredGVKs = []schema.GroupVersionKind{
		bmov1alpha1.GroupVersion.WithKind("BareMetalHost"),
		bmov1alpha1.GroupVersion.WithKind("HostFirmwareComponents"),
		agentGVK,
		machineGVK,
		provisioningv1alpha1.GroupVersion.WithKind("DPUDevice"),
		provisioningv1alpha1.GroupVersion.WithKind("DPUNode"),
		provisioningv1alpha1.GroupVersion.WithKind("DPU"),
		provisioningv1alpha1.GroupVersion.WithKind("DPUNodeMaintenance"),
	}
	// A device key always has a namespace. Reserve this key for a full resync.
	syncAllKey = types.NamespacedName{Name: "dpuhostmapping"}
)

// Reconciler reconciles one DPUDevice into its DPUHostMapping object.
type Reconciler struct {
	client.Client
	// APIReader bypasses the cache for ownership checks that must not race
	// informer lag. Leave it nil to use Client.
	APIReader client.Reader
	// Now stamps condition transitions. Leave it nil to use the wall clock.
	Now func() time.Time
}

func (r *Reconciler) reader() client.Reader {
	if r.APIReader != nil {
		return r.APIReader
	}
	return r.Client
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
// +kubebuilder:rbac:groups=cluster.x-k8s.io,resources=machines,verbs=get;list;watch

// Reconcile reconciles one DPUDevice. The special syncAllKey is the rare
// full fan-out path used by the feature-flag watch and tests.
func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	enabled, err := common.DPUHostMappingEnabled(ctx, r.Client)
	if err != nil {
		return ctrl.Result{}, err
	}
	if req.NamespacedName == syncAllKey {
		return ctrl.Result{}, r.syncAll(ctx, enabled)
	}
	if !enabled {
		return ctrl.Result{}, r.deleteMappingUnconditionally(ctx, req.NamespacedName)
	}
	return ctrl.Result{}, r.syncDevice(ctx, req.NamespacedName)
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

func bmhDPUNodeIndex(o client.Object) []string {
	bmh, ok := o.(*bmov1alpha1.BareMetalHost)
	if !ok {
		return nil
	}
	namespace, name, present := DPUNodeClaim(bmh.Annotations)
	if !present || namespace == "" || name == "" {
		return nil
	}
	return []string{namespace + "/" + name}
}

func hfcNICSerialIndex(o client.Object) []string {
	hfc, ok := o.(*bmov1alpha1.HostFirmwareComponents)
	if !ok {
		return nil
	}
	return NICSerials(hfc.Status.Components)
}

// mappingSourceChanged skips updates that cannot change a DPUHostMapping.
func mappingSourceChanged(e event.UpdateEvent) bool {
	old, next := e.ObjectOld, e.ObjectNew
	// A replacement BMH can have the same name but a new UID, invalidating
	// inventory owned by the old BMH. A terminating Agent stops matching
	// as soon as deletion starts, even if finalizers delay the delete event.
	if old.GetUID() != next.GetUID() || old.GetDeletionTimestamp().IsZero() != next.GetDeletionTimestamp().IsZero() {
		return true
	}
	switch prev := old.(type) {
	case *provisioningv1alpha1.DPUDevice:
		curr := next.(*provisioningv1alpha1.DPUDevice)
		ready := string(provisioningv1alpha1.ConditionDpuDeviceReady)
		return prev.Spec.SerialNumber != curr.Spec.SerialNumber || observedSerial(prev) != observedSerial(curr) ||
			prev.Status.DPUMode != curr.Status.DPUMode ||
			meta.IsStatusConditionTrue(prev.Status.Conditions, ready) != meta.IsStatusConditionTrue(curr.Status.Conditions, ready)
	case *bmov1alpha1.BareMetalHost:
		// Even an empty claim suppresses firmware matching.
		oldClaim, oldPresent := prev.Annotations[BMHDPUNodeAnnotation]
		newClaim, newPresent := next.GetAnnotations()[BMHDPUNodeAnnotation]
		return oldPresent != newPresent || oldClaim != newClaim
	case *bmov1alpha1.HostFirmwareComponents:
		return !equality.Semantic.DeepEqual(prev.OwnerReferences, next.GetOwnerReferences()) ||
			!slices.Equal(hfcNICSerialIndex(prev), hfcNICSerialIndex(next))
	case *unstructured.Unstructured:
		curr := next.(*unstructured.Unstructured)
		changed := func(path ...string) bool {
			return nestedString(prev.Object, path...) != nestedString(curr.Object, path...)
		}
		switch prev.GroupVersionKind() {
		case agentGVK:
			before, after := prev.GetLabels(), curr.GetLabels()
			return before[agentBMHLabel] != after[agentBMHLabel] ||
				before[agentMachineRefLabel] != after[agentMachineRefLabel] ||
				prev.GetAnnotations()[agentMachineRefNamespaceAnnotation] != curr.GetAnnotations()[agentMachineRefNamespaceAnnotation] ||
				changed("spec", "clusterDeploymentName", "name")
		case machineGVK:
			return changed("status", "nodeRef", "name") || changed("spec", "providerID") ||
				changed("spec", "infrastructureRef", "name") || changed("spec", "infrastructureRef", "namespace") ||
				changed("spec", "infrastructureRef", "kind") || changed("spec", "infrastructureRef", "apiVersion")
		}
	}
	return true
}

// Recheck new index entries once to catch dependency events delivered before
// the mapping informer observed our write. Ignore other status updates.
func mappingObjectPredicate() predicate.Funcs {
	return predicate.Funcs{
		UpdateFunc: func(e event.UpdateEvent) bool {
			if e.ObjectOld.GetGeneration() != e.ObjectNew.GetGeneration() {
				return true
			}
			return !slices.Equal(mappingRoutingKeys(e.ObjectOld), mappingRoutingKeys(e.ObjectNew)) ||
				!equality.Semantic.DeepEqual(e.ObjectOld.GetAnnotations(), e.ObjectNew.GetAnnotations()) ||
				!equality.Semantic.DeepEqual(e.ObjectOld.GetOwnerReferences(), e.ObjectNew.GetOwnerReferences())
		},
	}
}

var mappingIndexes = []struct {
	obj   client.Object
	field string
	fn    func(client.Object) []string
}{
	{&bmov1alpha1.BareMetalHost{}, bmhDPUNodeIndexField, bmhDPUNodeIndex},
	{&bmov1alpha1.HostFirmwareComponents{}, hfcNICSerialIndexField, hfcNICSerialIndex},
	{&provisioningv1alpha1.DPUNode{}, dpuNodeByDeviceIndexField, dpuNodeByDeviceIndex},
	{&provisioningv1alpha1.DPU{}, dpuByDeviceIndexField, dpuByDeviceIndex},
	{&operatorv1alpha1.DPUHostMapping{}, mappingRoutingIndexField, mappingRoutingKeys},
	{&operatorv1alpha1.DPUHostMapping{}, mappingDeviceIndexField, mappingDeviceIndex},
	{newUnstructured(agentGVK), agentBMHIndexField, agentBMHIndex},
	{newUnstructured(agentGVK), agentMachineIndexField, agentMachineIndex},
	{newUnstructured(machineGVK), agentMachineIndexField, agentMachineIndex},
}

// SetupWithManager registers the cache indexes and per-device watches.
func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	for _, index := range mappingIndexes {
		if err := mgr.GetFieldIndexer().IndexField(context.Background(), index.obj, index.field, index.fn); err != nil {
			return err
		}
	}

	requests := handler.EnqueueRequestsFromMapFunc(r.requestsForObject)
	enabled := func(o client.Object) bool {
		return ptr.Deref(o.(*operatorv1alpha1.DPFHCPProvisionerConfig).Spec.DPUHostMappingEnabled, true)
	}
	toggle := builder.WithPredicates(predicate.Funcs{
		CreateFunc: func(e event.CreateEvent) bool { return !enabled(e.Object) },
		DeleteFunc: func(e event.DeleteEvent) bool { return !enabled(e.Object) },
		UpdateFunc: func(e event.UpdateEvent) bool { return enabled(e.ObjectOld) != enabled(e.ObjectNew) },
	})
	sourceUpdates := builder.WithPredicates(predicate.Funcs{UpdateFunc: mappingSourceChanged})
	controller := ctrl.NewControllerManagedBy(mgr).
		// Readiness, the observed serial and the mode live in the device status.
		Watches(&provisioningv1alpha1.DPUDevice{}, requests, sourceUpdates).
		Watches(&provisioningv1alpha1.DPU{}, requests).
		Watches(&provisioningv1alpha1.DPUNode{}, requests).
		// The node-effect hold is released by a person, outside this operator;
		// the mapping must follow that annotation without waiting for another event.
		Watches(&provisioningv1alpha1.DPUNodeMaintenance{}, requests).
		Watches(&bmov1alpha1.BareMetalHost{}, requests, sourceUpdates).
		Watches(&bmov1alpha1.HostFirmwareComponents{}, requests, sourceUpdates).
		Watches(newUnstructured(agentGVK), requests, sourceUpdates).
		Watches(newUnstructured(machineGVK), requests, sourceUpdates).
		// Repair deleted mappings and recheck changed routing keys.
		Watches(&operatorv1alpha1.DPUHostMapping{}, requests,
			builder.WithPredicates(mappingObjectPredicate())).
		// The feature flag lives on the operator config; fan out to every device
		// so disabling removes the mappings without a restart.
		Watches(&operatorv1alpha1.DPFHCPProvisionerConfig{}, requests, toggle)

	return controller.Named("dpuhostmapping").Complete(r)
}

// RequiredAPIsServed reports whether the optional mapping controller can
// register all of its external API watches. A missing API disables mapping;
// discovery errors are returned so transient or authorization failures remain
// visible during operator startup.
func RequiredAPIsServed(mapper meta.RESTMapper) (bool, error) {
	for _, gvk := range requiredGVKs {
		_, err := mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
		if meta.IsNoMatchError(err) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
	}
	return true, nil
}
