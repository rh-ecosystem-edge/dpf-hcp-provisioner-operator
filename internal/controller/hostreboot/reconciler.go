package hostreboot

import (
	"context"
	"fmt"
	"sort"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	provisioningv1alpha1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	dpfhcpv1alpha1 "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/api/v1alpha1"
	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/common"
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
	"k8s.io/client-go/util/workqueue"
	clusterv1 "open-cluster-management.io/api/cluster/v1"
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
// +kubebuilder:rbac:groups=cluster.open-cluster-management.io,resources=managedclusters,verbs=get;list;watch
// +kubebuilder:rbac:groups=cluster.open-cluster-management.io,resources=managedclusters/status,verbs=update
// +kubebuilder:rbac:groups="",resources=events,verbs=create;patch

// Reconcile resolves every live DPUNode, keeps the ones that belong to this
// ManagedCluster, and writes the summary condition.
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
	enabled, err := common.HostRebootEnabled(ctx, r.Client)
	if err != nil {
		return ctrl.Result{}, err
	}
	if !enabled {
		logger.V(1).Info("host reboot feature disabled")
		return ctrl.Result{}, nil
	}

	cache := &resolveCache{}
	nodes, err := r.liveNodes(ctx)
	if err != nil {
		return ctrl.Result{}, err
	}

	var hosts []HostSource
	var invalid []SourceRef
	participating := false
	for i := range nodes {
		node := &nodes[i]
		outcome, err := r.resolve(ctx, node, req.Name, cache)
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

	summary := summarizeHosts(hosts, invalid)
	logger.V(1).Info("host reboot state evaluated",
		"liveDPUNodes", len(nodes), "hosts", summary.Hosts, "invalidMappings", summary.Invalid, "participating", participating)

	if summary.Hosts == 0 && summary.Invalid == 0 && !hasCondition(&mc) {
		return ctrl.Result{}, nil
	}

	// Once the condition exists it keeps every reconcile going. Compute it from
	// the cache first so an unchanged cluster does not cost an uncached read and
	// a status update on every fan-out event.
	if !SetRebootCondition(mc.DeepCopy(), summary, metav1.Now()) {
		return ctrl.Result{}, nil
	}
	return ctrl.Result{}, r.updateCondition(ctx, req.NamespacedName, summary)
}

// managedClusterNames lists the tenants known to the cache. The host API
// resolves the candidates once, then asks the caller's RBAC about each one.
func (r *Reconciler) managedClusterNames(ctx context.Context) ([]string, error) {
	var list clusterv1.ManagedClusterList
	if err := r.List(ctx, &list); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(list.Items))
	for i := range list.Items {
		names = append(names, list.Items[i].Name)
	}
	sort.Strings(names)
	return names, nil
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

func (r *Reconciler) resolve(ctx context.Context, node *provisioningv1alpha1.DPUNode, clusterName string, cache *resolveCache) (resolution, error) {
	var dpus provisioningv1alpha1.DPUList
	if err := r.List(ctx, &dpus,
		client.InNamespace(node.Namespace),
		client.MatchingFields{dpuNodeIndexField: node.Name},
	); err != nil {
		return resolution{}, err
	}
	owned := make([]*provisioningv1alpha1.DPU, 0, len(dpus.Items))
	for i := range dpus.Items {
		owned = append(owned, &dpus.Items[i])
	}

	members, err := r.resolveMemberLinks(ctx, node, owned, cache)
	if err != nil {
		return resolution{}, err
	}
	links := members.links
	invalid := members.invalid
	lastReason, lastStatus := members.lastReason, members.lastStatus

	if len(links) == 0 {
		if invalid {
			// An invalid mapping with no resolved tenant cannot be attributed to
			// any cluster. Publishing it on every ManagedCluster would leak host
			// identity across tenants; the host API surfaces it as unattributed
			// when the caller may read the DPU or DPUNode.
			if lastReason == "" {
				lastReason = "the mapping is invalid and has no tenant"
			}
			r.nodeEvent(ctx, clusterName, node, EventHostMappingInvalid, lastReason)
			return resolution{}, nil
		}
		if lastReason != "" {
			eventReason := EventHostNotBound
			if lastStatus == StatusAmbiguous || lastStatus == StatusAgentUnbound {
				eventReason = EventHostMappingInvalid
			}
			r.nodeEvent(ctx, clusterName, node, eventReason, lastReason)
		} else {
			r.nodeEvent(ctx, clusterName, node, EventHostNotBound, "no host evidence for this DPUNode")
		}
		return resolution{}, nil
	}

	// All member DPUs must agree on the tenant and host identity. A conflicting
	// member serial must not let the first processed DPU win.
	byKey := make(map[string]hostLink, len(links))
	for _, link := range links {
		byKey[linkIdentity(link)] = link
	}
	if len(byKey) > 1 {
		r.nodeEvent(ctx, clusterName, node, EventHostMappingInvalid, "the DPUs on this node resolve to different hosts or Agents")
		return resolution{}, nil
	}
	var link hostLink
	for _, candidate := range byKey {
		link = candidate
	}
	if link.cluster != clusterName {
		return resolution{otherCluster: true}, nil
	}

	outcome := resolution{mapsToCluster: true}
	if link.status == StatusInvalid {
		ref := objectRef(node)
		outcome.invalid = &ref
		r.event(node, EventHostMappingInvalid, link.reason)
		return outcome, nil
	}

	// The BMH object may be gone while the Agent label retains the host name.
	bmhRef := SourceRef{}
	if link.bmh != nil {
		bmhRef = objectRef(link.bmh)
	} else if link.host != "" && link.agent != nil {
		bmhRef = SourceRef{Namespace: link.agent.GetNamespace(), Name: link.host}
	}
	outcome.host = &HostSource{
		BMH:   bmhRef,
		Node:  link.node,
		Agent: objectRef(link.agent),
	}
	return outcome, nil
}

// memberResolution is the aggregate of resolving every DPU on one node.
type memberResolution struct {
	links      []hostLink
	invalid    bool
	lastStatus string
	lastReason string
}

func (out *memberResolution) record(link hostLink) {
	if link.reason != "" {
		out.lastReason, out.lastStatus = link.reason, link.status
	}
	if link.status == StatusInvalid {
		out.invalid = true
	}
	if link.agent != nil && link.cluster != "" {
		out.links = append(out.links, link)
	}
}

// resolveMemberLinks resolves every DPU on the node. When no DPU has a serial
// (including no DPU object at all), it falls back to the DPUNode's manual Agent
// annotation so a live request is never silently dropped.
func (r *Reconciler) resolveMemberLinks(ctx context.Context, node *provisioningv1alpha1.DPUNode, owned []*provisioningv1alpha1.DPU, cache *resolveCache) (memberResolution, error) {
	out := memberResolution{links: make([]hostLink, 0, len(owned))}
	processed := 0
	for _, dpu := range owned {
		if dpu.Spec.SerialNumber == "" {
			continue
		}
		processed++
		link, err := r.resolveLink(ctx, node, dpu, cache)
		if err != nil {
			return memberResolution{}, err
		}
		out.record(link)
	}
	if processed == 0 {
		link, err := r.resolveLink(ctx, node, nil, cache)
		if err != nil {
			return memberResolution{}, err
		}
		out.record(link)
	}
	return out, nil
}

func linkIdentity(link hostLink) string {
	bmhKey, agentKey, agentNamespace := "", "", ""
	if link.bmh != nil {
		bmhKey = refKey(objectRef(link.bmh))
	}
	if link.agent != nil {
		agentKey = refKey(objectRef(link.agent))
		agentNamespace = link.agent.GetNamespace()
	}
	return identityOf(link.cluster, bmhKey, link.host, agentKey, agentNamespace)
}

func (r *Reconciler) updateCondition(ctx context.Context, key types.NamespacedName, summary hostSummary) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var latest clusterv1.ManagedCluster
		if err := r.APIReader.Get(ctx, key, &latest); err != nil {
			return client.IgnoreNotFound(err)
		}
		if !SetRebootCondition(&latest, summary, metav1.Now()) {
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
	cache := &resolveCache{}
	for i := range nodes {
		outcome, err := r.resolve(ctx, &nodes[i], name, cache)
		if err != nil || !outcome.mapsToCluster {
			continue
		}
		r.event(&nodes[i], EventManagedClusterNotFound, fmt.Sprintf("ManagedCluster %s not found", name))
	}
}

func hasCondition(mc *clusterv1.ManagedCluster) bool {
	return meta.FindStatusCondition(mc.Status.Conditions, ConditionHostRebootRequired) != nil
}

func (r *Reconciler) event(node *provisioningv1alpha1.DPUNode, reason, message string) {
	if r.Recorder != nil {
		r.Recorder.Event(node, corev1.EventTypeWarning, reason, message)
	}
}

// nodeEvent emits a cluster-independent DPUNode event from one reconcile only.
// The fan-out enqueues every ManagedCluster for the same node change, so
// emitting from each reconcile would produce one identical event per cluster.
func (r *Reconciler) nodeEvent(ctx context.Context, cluster string, node *provisioningv1alpha1.DPUNode, reason, message string) {
	names, err := r.managedClusterNames(ctx)
	if err == nil && (len(names) == 0 || names[0] != cluster) {
		return
	}
	r.event(node, reason, message)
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
	} {
		if err := mgr.GetFieldIndexer().IndexField(ctx, index.obj, index.field, index.fn); err != nil {
			return err
		}
	}

	// enqueueAll fans out to every ManagedCluster. The mapped handler would run
	// its mapper once for the old and once for the new object on updates, doing
	// two full cluster LISTs before the queue deduplicates; this handler runs
	// once per event.
	enqueueAllClusters := func(ctx context.Context, q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
		var list clusterv1.ManagedClusterList
		if err := r.List(ctx, &list); err != nil {
			log.FromContext(ctx).Error(err, "failed to list ManagedClusters for fan-out")
			return
		}
		for i := range list.Items {
			q.Add(reconcile.Request{NamespacedName: types.NamespacedName{Name: list.Items[i].Name}})
		}
	}
	enqueueAll := handler.Funcs{
		CreateFunc: func(ctx context.Context, _ event.CreateEvent, q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			enqueueAllClusters(ctx, q)
		},
		UpdateFunc: func(ctx context.Context, _ event.UpdateEvent, q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			enqueueAllClusters(ctx, q)
		},
		DeleteFunc: func(ctx context.Context, _ event.DeleteEvent, q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			enqueueAllClusters(ctx, q)
		},
		GenericFunc: func(ctx context.Context, _ event.GenericEvent, q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			enqueueAllClusters(ctx, q)
		},
	}

	// ManagedCluster updates are not relevant: the record is derived from
	// DPU/host objects. Create covers the initial list and new/recreated
	// clusters; Delete drives the missing-cluster events. Filtering updates
	// also prevents our own annotation/status patch from re-triggering.
	mcPredicate := predicate.Funcs{
		UpdateFunc:  func(event.UpdateEvent) bool { return false },
		GenericFunc: func(event.GenericEvent) bool { return false },
	}

	return ctrl.NewControllerManagedBy(mgr).
		For(&clusterv1.ManagedCluster{}, builder.WithPredicates(mcPredicate)).
		Watches(&provisioningv1alpha1.DPUNode{}, enqueueAll).
		Watches(&provisioningv1alpha1.DPU{}, enqueueAll).
		// DPUDevice changes reach this controller through the BMH annotation
		// the inventory resolver rewrites, so it is not watched directly.
		Watches(&bmov1alpha1.BareMetalHost{}, enqueueAll).
		// The feature flag lives on the operator config; re-run every cluster
		// so disabling takes effect without a restart.
		Watches(&dpfhcpv1alpha1.DPFHCPProvisionerConfig{}, enqueueAll).
		Watches(newUnstructured(agentGVK), enqueueAll).
		Watches(newUnstructured(r.agentMachineGVK()), enqueueAll).
		Watches(newUnstructured(r.machineGVK()), enqueueAll).
		Named("hostreboot").
		Complete(r)
}
