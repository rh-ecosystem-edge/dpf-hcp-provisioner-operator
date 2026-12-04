package hostreboot

import (
	"context"
	"fmt"
	"net"
	"strings"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	provisioningv1alpha1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

var statusRank = map[string]int{
	StatusSynced:         0,
	StatusRebootRequired: 10,
	StatusNodeJoining:    20,
	StatusInvalid:        30,
	StatusAgentMissing:   40,
	StatusAmbiguous:      50,
	StatusUnmapped:       60,
	StatusOrphan:         70,
}

// ClusterHostMap is one cluster's live DPU-to-host mapping. It is computed on
// demand from the manager cache and served by the host API; it is not stored.
type ClusterHostMap struct {
	Cluster                string         `json:"cluster"`
	MachineAPIVersion      string         `json:"machineApiVersion,omitempty"`
	AgentMachineAPIVersion string         `json:"agentMachineApiVersion,omitempty"`
	DPUs                   []HostMapEntry `json:"dpus"`
}

// hostLookup is the resolved identity chain for one DPU serial. A non-empty
// Status means the chain stopped early; whatever refs were resolved are still
// populated so the page can link to them.
type hostLookup struct {
	bmh          *bmov1alpha1.BareMetalHost
	agent        *unstructured.Unstructured
	agentMachine *unstructured.Unstructured
	machine      *unstructured.Unstructured
	node         string
	status       string
	reason       string
}

// resolveCache avoids listing every Agent once per DPU in a single reconcile.
type resolveCache struct {
	agents *unstructured.UnstructuredList
}

func (c *resolveCache) agentList(ctx context.Context, r *Reconciler) (*unstructured.UnstructuredList, error) {
	if c.agents != nil {
		return c.agents, nil
	}
	list := newUnstructuredList(agentGVK)
	if err := r.List(ctx, list); err != nil {
		return nil, err
	}
	c.agents = list
	return list, nil
}

// buildHostMap resolves every DPU that belongs to clusterName.
func (r *Reconciler) buildHostMap(ctx context.Context, clusterName string) (ClusterHostMap, error) {
	cache := &resolveCache{}
	var dpus provisioningv1alpha1.DPUList
	if err := r.List(ctx, &dpus); err != nil {
		return ClusterHostMap{}, err
	}
	var nodes provisioningv1alpha1.DPUNodeList
	if err := r.List(ctx, &nodes); err != nil {
		return ClusterHostMap{}, err
	}
	// DPU and DPUNode are namespaced; join on namespace and name so two
	// namespaces can hold the same DPUNode name.
	nodeByKey := make(map[string]*provisioningv1alpha1.DPUNode, len(nodes.Items))
	for i := range nodes.Items {
		node := &nodes.Items[i]
		nodeByKey[refKey(SourceRef{Namespace: node.Namespace, Name: node.Name})] = node
	}

	entries := make([]HostMapEntry, 0, len(dpus.Items))
	for i := range dpus.Items {
		dpu := &dpus.Items[i]
		node := nodeByKey[refKey(SourceRef{Namespace: dpu.Namespace, Name: dpu.Spec.DPUNodeName})]
		entry, err := r.mapDPU(ctx, dpu, node, cache)
		if err != nil {
			return ClusterHostMap{}, err
		}
		if entry.Cluster != clusterName {
			// A DPU with no assigned cluster belongs to no ManagedCluster and
			// cannot be published anywhere; the operator has no synthetic home
			// for it.
			continue
		}
		entries = append(entries, entry)
	}
	return ClusterHostMap{
		Cluster:                clusterName,
		MachineAPIVersion:      r.machineGVK().GroupVersion().String(),
		AgentMachineAPIVersion: r.agentMachineGVK().GroupVersion().String(),
		DPUs:                   entries,
	}, nil
}

func (r *Reconciler) mapDPU(
	ctx context.Context,
	dpu *provisioningv1alpha1.DPU,
	node *provisioningv1alpha1.DPUNode,
	cache *resolveCache,
) (HostMapEntry, error) {
	entry := HostMapEntry{
		DPU:     objectRef(dpu),
		Serial:  dpu.Spec.SerialNumber,
		Cluster: dpu.Spec.Cluster.Name,
		Status:  StatusSynced,
	}
	if node == nil {
		setStatus(&entry, StatusOrphan, "DPUNode not found")
	} else {
		ref := objectRef(node)
		entry.DPUNode = &ref
	}

	lookup, err := r.lookupHost(ctx, dpu.Spec.SerialNumber, cache)
	if err != nil {
		return HostMapEntry{}, err
	}
	if lookup.bmh != nil {
		ref := objectRef(lookup.bmh)
		entry.BMH = &ref
	}
	if lookup.agent != nil {
		ref := objectRef(lookup.agent)
		entry.Agent = &ref
		if agentCluster := nestedString(lookup.agent.Object, "spec", "clusterDeploymentName", "name"); agentCluster != "" {
			// The Agent belongs to the tenant cluster the host was installed into;
			// it is authoritative over the DPU's own cluster field.
			entry.Cluster = agentCluster
		}
	}
	if lookup.agentMachine != nil {
		ref := objectRef(lookup.agentMachine)
		entry.AgentMachine = &ref
	}
	if lookup.machine != nil {
		ref := objectRef(lookup.machine)
		entry.Machine = &ref
	}
	entry.Node = lookup.node
	if lookup.status != "" {
		setStatus(&entry, lookup.status, lookup.reason)
	}

	if node != nil && IsLiveRequest(node) {
		setStatus(&entry, StatusRebootRequired, "DPU asked for an external host reboot")
		var since metav1.Time
		if value, ok := liveSince(node); ok {
			since = value
		}
		if value, ok := rebootedSince(dpu); ok && (since.IsZero() || value.Before(&since)) {
			since = value
		}
		if !since.IsZero() {
			entry.Since = &since
		}
	}
	if entry.Node == "" && entry.Status == StatusSynced {
		// Do not mask a live reboot (or a mapping error) with NodeJoining.
		setStatus(&entry, StatusNodeJoining, "the Machine has no node yet")
	}
	return entry, nil
}

// lookupHost resolves DPU serial -> BMH -> Agent -> AgentMachine -> Machine ->
// Node. Both the reboot record and the host map use it so they cannot disagree.
func (r *Reconciler) lookupHost(ctx context.Context, serial string, cache *resolveCache) (hostLookup, error) {
	if cache == nil {
		cache = &resolveCache{}
	}
	var out hostLookup
	bmh, status, reason, err := r.bmhForSerial(ctx, serial)
	if err != nil {
		return out, err
	}
	if bmh == nil {
		out.status, out.reason = status, reason
		return out, nil
	}
	out.bmh = bmh

	agent, status, reason, err := r.agentForBMH(ctx, bmh, cache)
	if err != nil {
		return out, err
	}
	if agent == nil {
		out.status, out.reason = status, reason
		return out, nil
	}
	out.agent = agent

	agentMachine, machine, node, status, reason, err := r.machineChain(ctx, agent)
	if err != nil {
		return out, err
	}
	out.agentMachine, out.machine, out.node = agentMachine, machine, node
	out.status, out.reason = status, reason
	return out, nil
}

func (r *Reconciler) bmhForSerial(ctx context.Context, serial string) (*bmov1alpha1.BareMetalHost, string, string, error) {
	if NormalizeSerial(serial) == "" {
		return nil, StatusUnmapped, "DPU has no serial number", nil
	}
	var bmhs bmov1alpha1.BareMetalHostList
	if err := r.List(ctx, &bmhs, client.MatchingFields{
		bmhSerialIndexField: NormalizeSerial(serial),
	}); err != nil {
		return nil, "", "", err
	}
	switch len(bmhs.Items) {
	case 0:
		return nil, StatusUnmapped, "no BareMetalHost carries this DPU serial", nil
	case 1:
		return &bmhs.Items[0], "", "", nil
	default:
		return nil, StatusAmbiguous, "the DPU serial is claimed by more than one BareMetalHost", nil
	}
}

// agentForBMH finds the Agent that installed this BMH. The BMH label is the
// primary link; the BMC address must not contradict it, because BMHs are
// reused across re-provisioning and a stale label would bind the wrong host.
func (r *Reconciler) agentForBMH(ctx context.Context, bmh *bmov1alpha1.BareMetalHost, cache *resolveCache) (*unstructured.Unstructured, string, string, error) {
	if cache == nil {
		cache = &resolveCache{}
	}
	all, err := cache.agentList(ctx, r)
	if err != nil {
		return nil, "", "", err
	}

	bmc := bmcHost(bmh.Spec.BMC.Address)
	matches := make([]unstructured.Unstructured, 0, 1)
	for i := range all.Items {
		agent := &all.Items[i]
		if agent.GetNamespace() != bmh.Namespace || agent.GetLabels()[agentBMHLabel] != bmh.Name {
			continue
		}
		if !sameBMC(agentBMCAddress(agent), bmc) {
			continue
		}
		matches = append(matches, *agent)
	}
	if len(matches) == 0 && bmc != "" {
		for i := range all.Items {
			if sameBMC(agentBMCAddress(&all.Items[i]), bmc) && bmcHost(agentBMCAddress(&all.Items[i])) != "" {
				matches = append(matches, all.Items[i])
			}
		}
	}

	switch len(matches) {
	case 0:
		return nil, StatusAgentMissing, "no Agent is linked to the BareMetalHost", nil
	case 1:
		return &matches[0], "", "", nil
	default:
		return nil, StatusAmbiguous, "more than one Agent is linked to the BareMetalHost", nil
	}
}

// machineChain follows Agent -> AgentMachine -> Machine and verifies every
// back-reference, including the owner UID, before trusting the node name.
func (r *Reconciler) machineChain(ctx context.Context, agent *unstructured.Unstructured) (
	agentMachine, machine *unstructured.Unstructured, node, status, reason string, err error,
) {
	agentMachineName := agent.GetLabels()[agentMachineRefLabel]
	agentMachineNamespace := agent.GetAnnotations()[agentMachineRefNamespaceAnnotation]
	if agentMachineName == "" || agentMachineNamespace == "" {
		return nil, nil, "", StatusInvalid, "Agent has no agentMachineRef", nil
	}

	agentMachine = newUnstructured(r.agentMachineGVK())
	err = r.Get(ctx, types.NamespacedName{Namespace: agentMachineNamespace, Name: agentMachineName}, agentMachine)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil, "", StatusInvalid, fmt.Sprintf("AgentMachine %s/%s not found", agentMachineNamespace, agentMachineName), nil
		}
		return nil, nil, "", "", "", err
	}
	agentRefName := nestedString(agentMachine.Object, "status", "agentRef", "name")
	agentRefNamespace := nestedString(agentMachine.Object, "status", "agentRef", "namespace")
	if agentRefName != agent.GetName() || (agentRefNamespace != "" && agentRefNamespace != agent.GetNamespace()) {
		return nil, nil, "", StatusInvalid, "AgentMachine does not point back to the Agent", nil
	}

	machineName, machineUID := "", types.UID("")
	for _, owner := range agentMachine.GetOwnerReferences() {
		if owner.Kind != "Machine" {
			continue
		}
		gv, parseErr := schema.ParseGroupVersion(owner.APIVersion)
		if parseErr != nil || gv.Group != r.machineGVK().Group {
			continue
		}
		machineName = owner.Name
		machineUID = owner.UID
		break
	}
	if machineName == "" {
		return nil, nil, "", StatusInvalid, "AgentMachine has no owning Machine", nil
	}

	machine = newUnstructured(r.machineGVK())
	if err := r.Get(ctx, types.NamespacedName{Namespace: agentMachineNamespace, Name: machineName}, machine); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil, "", StatusInvalid, fmt.Sprintf("Machine %s/%s not found", agentMachineNamespace, machineName), nil
		}
		return nil, nil, "", "", "", err
	}
	if machineUID != "" && machine.GetUID() != machineUID {
		return nil, nil, "", StatusInvalid, "the Machine owner UID does not match", nil
	}
	return agentMachine, machine, nestedString(machine.Object, "status", "nodeRef", "name"), "", "", nil
}

func setStatus(entry *HostMapEntry, status, reason string) {
	if statusRank[status] >= statusRank[entry.Status] {
		entry.Status = status
		entry.Reason = reason
	}
}

func objectRef(obj metav1.Object) SourceRef {
	return SourceRef{
		Namespace: obj.GetNamespace(),
		Name:      obj.GetName(),
	}
}

func agentBMCAddress(agent *unstructured.Unstructured) string {
	return nestedString(agent.Object, "status", "inventory", "bmcAddress")
}

// bmcHost extracts the host from the addresses Metal3 and Assisted accept:
// redfish://, redfish-virtualmedia+https://, https://, a bare host, or
// host:port. It returns "" when the value has no host.
func bmcHost(raw string) string {
	value := strings.TrimSpace(raw)
	if value == "" {
		return ""
	}
	lower := strings.ToLower(value)
	for _, prefix := range []string{
		"redfish-virtualmedia+https://",
		"redfish-virtualmedia+http://",
		"redfish-virtualmedia://",
		"redfish+https://",
		"redfish://",
		"https://",
		"http://",
	} {
		if strings.HasPrefix(lower, prefix) {
			value = value[len(prefix):]
			break
		}
	}
	if i := strings.IndexAny(value, "/?#"); i >= 0 {
		value = value[:i]
	}
	if host, _, err := net.SplitHostPort(value); err == nil {
		value = host
	}
	return strings.Trim(strings.TrimSpace(value), "[]")
}

// sameBMC reports whether two BMC addresses can refer to the same host. When
// either address is missing the check is inconclusive and returns true, so a
// missing inventory address never hides a real Agent. A difference is only
// trusted when both sides are IP addresses; comparing a name to an address
// would need DNS.
func sameBMC(left, right string) bool {
	leftHost, rightHost := bmcHost(left), bmcHost(right)
	if leftHost == "" || rightHost == "" {
		return true
	}
	if strings.EqualFold(leftHost, rightHost) {
		return true
	}
	if net.ParseIP(leftHost) != nil && net.ParseIP(rightHost) != nil {
		return false
	}
	return true
}
