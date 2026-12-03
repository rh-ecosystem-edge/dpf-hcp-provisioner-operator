package hostreboot

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	provisioningv1alpha1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/hostmapping"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	"k8s.io/client-go/util/retry"
	clusterv1 "open-cluster-management.io/api/cluster/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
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
	defaultAgentMachineGVK = schema.GroupVersionKind{
		Group: "capi-provider.agent-install.openshift.io", Version: "v1beta1", Kind: "AgentMachine",
	}
	defaultMachineGVK = schema.GroupVersionKind{
		Group: "cluster.x-k8s.io", Version: "v1beta2", Kind: "Machine",
	}
)

// Reconciler publishes live external reboots on the tenant ManagedCluster.
type Reconciler struct {
	client.Client
	APIReader client.Reader
	Recorder  record.EventRecorder
	// MachineGVK and AgentMachineGVK are selected at startup from the served
	// APIs. Leave them empty to use the defaults.
	MachineGVK      schema.GroupVersionKind
	AgentMachineGVK schema.GroupVersionKind
}

func (r *Reconciler) machineGVK() schema.GroupVersionKind {
	if r.MachineGVK.Kind != "" {
		return r.MachineGVK
	}
	return defaultMachineGVK
}

func (r *Reconciler) agentMachineGVK() schema.GroupVersionKind {
	if r.AgentMachineGVK.Kind != "" {
		return r.AgentMachineGVK
	}
	return defaultAgentMachineGVK
}

type resolution struct {
	host          *HostSource
	invalid       *SourceRef
	mapsToCluster bool
	otherCluster  bool
}

// +kubebuilder:rbac:groups=provisioning.dpu.nvidia.com,resources=dpunodes,verbs=get;list;watch
// +kubebuilder:rbac:groups=provisioning.dpu.nvidia.com,resources=dpus,verbs=get;list;watch
// +kubebuilder:rbac:groups=provisioning.dpu.nvidia.com,resources=dpudevices,verbs=get;list;watch
// +kubebuilder:rbac:groups=metal3.io,resources=baremetalhosts,verbs=get;list;watch
// +kubebuilder:rbac:groups=agent-install.openshift.io,resources=agents,verbs=get;list;watch
// +kubebuilder:rbac:groups=capi-provider.agent-install.openshift.io,resources=agentmachines,verbs=get;list;watch
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=agentmachines,verbs=get;list;watch
// +kubebuilder:rbac:groups=cluster.x-k8s.io,resources=machines,verbs=get;list;watch
// +kubebuilder:rbac:groups=cluster.open-cluster-management.io,resources=managedclusters,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups=cluster.open-cluster-management.io,resources=managedclusters/status,verbs=get;update;patch
// +kubebuilder:rbac:groups="",resources=events,verbs=create;patch

// Reconcile resolves every live DPUNode, keeps the ones that belong to this
// ManagedCluster, and writes the per-host snapshot and summary condition.
func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx).WithValues("managedCluster", req.Name)
	var mc clusterv1.ManagedCluster
	if err := r.Get(ctx, req.NamespacedName, &mc); err != nil {
		if apierrors.IsNotFound(err) {
			r.reportMissingCluster(ctx, req.Name)
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}
	if !mc.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil
	}

	nodes, err := r.liveNodes(ctx)
	if err != nil {
		return ctrl.Result{}, err
	}

	var hosts []HostSource
	var invalid []SourceRef
	participating := false
	for i := range nodes {
		node := &nodes[i]
		outcome, err := r.resolve(ctx, node, req.Name)
		if err != nil {
			return ctrl.Result{}, err
		}
		if outcome.otherCluster {
			continue
		}
		if outcome.mapsToCluster {
			participating = true
		}
		switch {
		case outcome.host != nil:
			hosts = append(hosts, *outcome.host)
		case outcome.invalid != nil:
			invalid = append(invalid, *outcome.invalid)
		}
	}

	logger.Info("host reboot state evaluated",
		"liveDPUNodes", len(nodes), "hosts", len(hosts), "invalidSources", len(invalid), "participating", participating)

	record := BuildRecord(hosts, invalid)
	record.ClusterUID = string(mc.UID)

	hostMap, err := r.buildHostMap(ctx, req.Name)
	if err != nil {
		return ctrl.Result{}, err
	}
	hostMap.ClusterUID = string(mc.UID)

	if len(record.Hosts) == 0 && len(record.InvalidSources) == 0 && len(hostMap.DPUs) == 0 &&
		!previouslyMarked(&mc) && !previouslyMapped(&mc) {
		return ctrl.Result{}, nil
	}

	base := mc.DeepCopy()
	changed, err := SetRebootAnnotation(&mc, record)
	overflow := false
	switch {
	case err == nil:
	case errors.Is(err, ErrRecordTooLarge):
		overflow = true
	default:
		return ctrl.Result{}, err
	}

	mapChanged := false
	mapOverflow := false
	if mapChanged, err = SetHostMapAnnotation(&mc, hostMap); err != nil {
		if !errors.Is(err, ErrHostMapTooLarge) {
			return ctrl.Result{}, err
		}
		mapOverflow = true
		mapChanged = false
	}

	if (changed && !overflow) || (mapChanged && !mapOverflow) {
		if err := r.Patch(ctx, &mc, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})); err != nil {
			return ctrl.Result{}, err
		}
		if changed && !overflow {
			logger.Info("published host reboot record",
				"hosts", len(record.Hosts), "invalidSources", len(record.InvalidSources), "clusterUID", record.ClusterUID)
		}
		if mapChanged && !mapOverflow {
			logger.Info("published host map",
				"dpus", len(hostMap.DPUs), "clusterUID", hostMap.ClusterUID)
		}
	}
	if overflow {
		logger.Info("host reboot record too large; keeping the previous snapshot")
	}
	if mapOverflow {
		logger.Info("host map too large; keeping the previous snapshot")
	}

	return ctrl.Result{}, r.updateCondition(ctx, req.NamespacedName, record, overflow)
}

func (r *Reconciler) liveNodes(ctx context.Context) ([]provisioningv1alpha1.DPUNode, error) {
	var list provisioningv1alpha1.DPUNodeList
	if err := r.List(ctx, &list); err != nil {
		return nil, err
	}
	out := make([]provisioningv1alpha1.DPUNode, 0, len(list.Items))
	for i := range list.Items {
		if IsLiveRequest(&list.Items[i]) {
			out = append(out, list.Items[i])
		}
	}
	return out, nil
}

func (r *Reconciler) resolve(ctx context.Context, node *provisioningv1alpha1.DPUNode, clusterName string) (resolution, error) {
	var dpus provisioningv1alpha1.DPUList
	if err := r.List(ctx, &dpus, client.MatchingFields{dpuNodeIndexField: node.Name}); err != nil {
		return resolution{}, err
	}
	if len(dpus.Items) == 0 {
		r.event(node, corev1.EventTypeWarning, EventHostNotBound, "DPUNode has no DPU with a serial")
		return resolution{}, nil
	}

	bmhs := make(map[string]bmov1alpha1.BareMetalHost)
	for i := range dpus.Items {
		serial := dpus.Items[i].Spec.SerialNumber
		if serial == "" {
			continue
		}
		var candidates bmov1alpha1.BareMetalHostList
		key := hostmapping.NormalizeSerial(serial)
		if err := r.List(ctx, &candidates, client.MatchingFields{bmhSerialIndexField: key}); err != nil {
			return resolution{}, err
		}
		for j := range candidates.Items {
			bmh := candidates.Items[j]
			bmhs[bmh.Namespace+"/"+bmh.Name] = bmh
		}
	}
	if len(bmhs) == 0 {
		r.event(node, corev1.EventTypeWarning, EventHostNotBound, "no BareMetalHost carries this DPU serial")
		return resolution{}, nil
	}
	if len(bmhs) > 1 {
		r.event(node, corev1.EventTypeWarning, EventHostMappingInvalid, "the DPU serial is claimed by more than one BareMetalHost")
		return resolution{}, nil
	}
	var bmh bmov1alpha1.BareMetalHost
	for _, candidate := range bmhs {
		bmh = candidate
		break
	}

	agent, ambiguous, err := r.agentForBMH(ctx, &bmh)
	if err != nil {
		return resolution{}, err
	}
	if ambiguous {
		r.event(node, corev1.EventTypeWarning, EventHostMappingInvalid, "more than one Agent is linked to the BareMetalHost")
		return resolution{}, nil
	}
	if agent == nil {
		r.event(node, corev1.EventTypeWarning, EventHostNotBound, "no Agent is linked to the BareMetalHost")
		return resolution{}, nil
	}
	agentCluster := nestedString(agent.Object, "spec", "clusterDeploymentName", "name")
	if agentCluster == "" {
		r.event(node, corev1.EventTypeWarning, EventHostMappingInvalid, "Agent has no clusterDeploymentName")
		return resolution{}, nil
	}
	if agentCluster != clusterName {
		return resolution{otherCluster: true}, nil
	}

	outcome := resolution{mapsToCluster: true}
	agentMachineName := agent.GetLabels()[agentMachineRefLabel]
	agentMachineNamespace := agent.GetAnnotations()[agentMachineRefNamespaceAnnotation]
	if agentMachineName == "" || agentMachineNamespace == "" {
		ref := nodeSourceRef(node)
		outcome.invalid = &ref
		r.event(node, corev1.EventTypeWarning, EventHostMappingInvalid, "Agent has no agentMachineRef")
		return outcome, nil
	}

	agentMachine := newUnstructured(r.agentMachineGVK())
	if err := r.Get(ctx, types.NamespacedName{Namespace: agentMachineNamespace, Name: agentMachineName}, agentMachine); err != nil {
		ref := nodeSourceRef(node)
		outcome.invalid = &ref
		r.event(node, corev1.EventTypeWarning, EventHostMappingInvalid, fmt.Sprintf("AgentMachine %s/%s: %v", agentMachineNamespace, agentMachineName, err))
		return outcome, nil
	}
	agentRefName := nestedString(agentMachine.Object, "status", "agentRef", "name")
	if agentRefName != agent.GetName() {
		ref := nodeSourceRef(node)
		outcome.invalid = &ref
		r.event(node, corev1.EventTypeWarning, EventHostMappingInvalid, "AgentMachine does not point back to the Agent")
		return outcome, nil
	}

	machineName := ""
	for _, owner := range agentMachine.GetOwnerReferences() {
		if owner.Kind == "Machine" {
			machineName = owner.Name
			break
		}
	}
	if machineName == "" {
		ref := nodeSourceRef(node)
		outcome.invalid = &ref
		r.event(node, corev1.EventTypeWarning, EventHostMappingInvalid, "AgentMachine has no owning Machine")
		return outcome, nil
	}

	machine := newUnstructured(r.machineGVK())
	if err := r.Get(ctx, types.NamespacedName{Namespace: agentMachineNamespace, Name: machineName}, machine); err != nil {
		ref := nodeSourceRef(node)
		outcome.invalid = &ref
		r.event(node, corev1.EventTypeWarning, EventHostMappingInvalid, fmt.Sprintf("Machine %s/%s: %v", agentMachineNamespace, machineName, err))
		return outcome, nil
	}
	nodeName := nestedString(machine.Object, "status", "nodeRef", "name")
	if nodeName == "" {
		// The host is still joining; it is a member of this cluster but not a Node yet.
		return outcome, nil
	}

	outcome.host = &HostSource{
		BMH:  SourceRef{Namespace: bmh.Namespace, Name: bmh.Name, UID: string(bmh.UID)},
		Node: nodeName,
		Agent: AgentRef{
			Namespace: agent.GetNamespace(),
			Name:      agent.GetName(),
			UID:       string(agent.GetUID()),
		},
		DPUNodes: []provisioningv1alpha1.DPUNode{*node},
	}
	return outcome, nil
}

func (r *Reconciler) agentForBMH(ctx context.Context, bmh *bmov1alpha1.BareMetalHost) (*unstructured.Unstructured, bool, error) {
	agents := newUnstructuredList(agentGVK)
	if err := r.List(ctx, agents, client.MatchingFields{agentBMHIndexField: bmh.Namespace + "/" + bmh.Name}); err != nil {
		return nil, false, err
	}
	if len(agents.Items) == 1 {
		return &agents.Items[0], false, nil
	}
	if len(agents.Items) > 1 {
		return nil, true, nil
	}

	all := newUnstructuredList(agentGVK)
	if err := r.List(ctx, all); err != nil {
		return nil, false, err
	}
	bmcIP := hostIP(bmh.Spec.BMC.Address)
	var matches []unstructured.Unstructured
	for i := range all.Items {
		if bmcIP != "" && hostIP(nestedString(all.Items[i].Object, "status", "inventory", "bmcAddress")) == bmcIP {
			matches = append(matches, all.Items[i])
		}
	}
	if len(matches) == 1 {
		return &matches[0], false, nil
	}
	if len(matches) > 1 {
		return nil, true, nil
	}
	return nil, false, nil
}

func (r *Reconciler) updateCondition(ctx context.Context, key types.NamespacedName, record Record, overflow bool) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var latest clusterv1.ManagedCluster
		if err := r.APIReader.Get(ctx, key, &latest); err != nil {
			return client.IgnoreNotFound(err)
		}
		if !SetRebootCondition(&latest, record, overflow, metav1.Now()) {
			return nil
		}
		return r.Status().Update(ctx, &latest)
	})
}

func (r *Reconciler) reportMissingCluster(ctx context.Context, name string) {
	nodes, err := r.liveNodes(ctx)
	if err != nil {
		return
	}
	for i := range nodes {
		outcome, err := r.resolve(ctx, &nodes[i], name)
		if err != nil || !outcome.mapsToCluster {
			continue
		}
		r.event(&nodes[i], corev1.EventTypeWarning, EventManagedClusterNotFound, fmt.Sprintf("ManagedCluster %s not found", name))
	}
}

func previouslyMarked(mc *clusterv1.ManagedCluster) bool {
	if _, ok := mc.Annotations[RebootRequiredAnnotation]; ok {
		return true
	}
	return meta.FindStatusCondition(mc.Status.Conditions, ConditionHostRebootRequired) != nil
}

func previouslyMapped(mc *clusterv1.ManagedCluster) bool {
	_, ok := mc.Annotations[HostMapAnnotation]
	return ok
}

func nodeSourceRef(node *provisioningv1alpha1.DPUNode) SourceRef {
	return SourceRef{Namespace: node.Namespace, Name: node.Name, UID: string(node.UID)}
}

func hostIP(raw string) string {
	value := strings.TrimPrefix(strings.TrimSpace(raw), "redfish-virtualmedia+")
	parsed, err := url.Parse(value)
	if err == nil && parsed.Hostname() != "" {
		return parsed.Hostname()
	}
	return strings.TrimSpace(raw)
}

func (r *Reconciler) event(node *provisioningv1alpha1.DPUNode, eventType, reason, message string) {
	if r.Recorder != nil {
		r.Recorder.Event(node, eventType, reason, message)
	}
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

func dpuNodeIndex(o client.Object) []string {
	dpu, ok := o.(*provisioningv1alpha1.DPU)
	if !ok || dpu.Spec.DPUNodeName == "" {
		return nil
	}
	return []string{dpu.Spec.DPUNodeName}
}

func bmhSerialIndex(o client.Object) []string {
	bmh, ok := o.(*bmov1alpha1.BareMetalHost)
	if !ok {
		return nil
	}
	return hostmapping.ParseSerials(bmh.Annotations[hostmapping.BMHSerialsAnnotation])
}

func agentBMHIndex(o client.Object) []string {
	agent, ok := o.(*unstructured.Unstructured)
	if !ok {
		return nil
	}
	name := agent.GetLabels()[agentBMHLabel]
	if name == "" {
		return nil
	}
	return []string{agent.GetNamespace() + "/" + name}
}

// SetupWithManager registers the notifier and its indexes. Any watched change
// enqueues every ManagedCluster; the reconciler filters live sources by the
// Agent's cluster name. This is O(clusters × live DPUs) and deliberately simple.
func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	ctx := context.Background()
	for _, index := range []struct {
		obj   client.Object
		field string
		fn    func(client.Object) []string
	}{
		{&provisioningv1alpha1.DPU{}, dpuNodeIndexField, dpuNodeIndex},
		{&bmov1alpha1.BareMetalHost{}, bmhSerialIndexField, bmhSerialIndex},
		{newUnstructured(agentGVK), agentBMHIndexField, agentBMHIndex},
	} {
		if err := mgr.GetFieldIndexer().IndexField(ctx, index.obj, index.field, index.fn); err != nil {
			return err
		}
	}

	enqueueAll := handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, _ client.Object) []reconcile.Request {
		var list clusterv1.ManagedClusterList
		if err := r.List(ctx, &list); err != nil {
			return nil
		}
		requests := make([]reconcile.Request, 0, len(list.Items))
		for _, mc := range list.Items {
			requests = append(requests, reconcile.Request{NamespacedName: types.NamespacedName{Name: mc.Name}})
		}
		return requests
	})

	return ctrl.NewControllerManagedBy(mgr).
		For(&clusterv1.ManagedCluster{}).
		Watches(&provisioningv1alpha1.DPUNode{}, enqueueAll).
		Watches(&provisioningv1alpha1.DPU{}, enqueueAll).
		Watches(&provisioningv1alpha1.DPUDevice{}, enqueueAll).
		Watches(&bmov1alpha1.BareMetalHost{}, enqueueAll).
		Watches(newUnstructured(agentGVK), enqueueAll).
		Watches(newUnstructured(r.agentMachineGVK()), enqueueAll).
		Watches(newUnstructured(r.machineGVK()), enqueueAll).
		Named("hostreboot").
		Complete(r)
}
