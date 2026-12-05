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
	StatusSynced:       0,
	StatusNodeJoining:  20,
	StatusAgentUnbound: 25,
	StatusInvalid:      30,
	StatusAgentMissing: 40,
	StatusAmbiguous:    50,
	StatusUnmapped:     60,
	StatusOrphan:       70,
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

// resolveCache avoids listing every Agent once per DPU in a single response.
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
	all, err := r.resolveEntries(ctx)
	if err != nil {
		return ClusterHostMap{}, err
	}
	entries := make([]HostMapEntry, 0, len(all))
	for _, entry := range all {
		if entry.Cluster != clusterName {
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

// resolveEntries resolves every DPU once. Entries with an empty Cluster have no
// tenant (unattributed) and must not be published under any ManagedCluster.
func (r *Reconciler) resolveEntries(ctx context.Context) ([]HostMapEntry, error) {
	cache := &resolveCache{}
	var dpus provisioningv1alpha1.DPUList
	if err := r.List(ctx, &dpus); err != nil {
		return nil, err
	}
	var nodes provisioningv1alpha1.DPUNodeList
	if err := r.List(ctx, &nodes); err != nil {
		return nil, err
	}
	// DPU and DPUNode are namespaced; join on namespace and name so two
	// namespaces can hold the same DPUNode name.
	nodeByKey := make(map[string]*provisioningv1alpha1.DPUNode, len(nodes.Items))
	for i := range nodes.Items {
		node := &nodes.Items[i]
		nodeByKey[refKey(SourceRef{Namespace: node.Namespace, Name: node.Name})] = node
	}

	entries := make([]HostMapEntry, 0, len(dpus.Items))
	covered := make(map[string]struct{}, len(dpus.Items))
	for i := range dpus.Items {
		dpu := &dpus.Items[i]
		node := nodeByKey[refKey(SourceRef{Namespace: dpu.Namespace, Name: dpu.Spec.DPUNodeName})]
		if node != nil {
			covered[refKey(SourceRef{Namespace: node.Namespace, Name: node.Name})] = struct{}{}
		}
		entry, err := r.mapDPU(ctx, dpu, node, cache)
		if err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	// A live request whose DPU object is missing must stay visible. Resolve the
	// host from the DPUNode's evidence/manual annotations instead of the serial.
	for i := range nodes.Items {
		node := &nodes.Items[i]
		if !IsLiveRequest(node) {
			continue
		}
		if _, ok := covered[refKey(SourceRef{Namespace: node.Namespace, Name: node.Name})]; ok {
			continue
		}
		entry, err := r.mapDPUNodeOnly(ctx, node, cache)
		if err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	markConflictingMemberEntries(entries)
	return entries, nil
}

// markConflictingMemberEntries makes the live API agree with the notifier: when
// two resolvable DPUs on one DPUNode point at different hosts or Agents, none
// of them is published under a tenant. Unresolved members do not participate.
func markConflictingMemberEntries(entries []HostMapEntry) {
	groups := make(map[string][]int, len(entries))
	for i := range entries {
		entry := &entries[i]
		if entry.DPUNode == nil || entry.Cluster == "" || entry.Serial == "" {
			continue
		}
		key := refKey(*entry.DPUNode)
		groups[key] = append(groups[key], i)
	}
	for _, indexes := range groups {
		if len(indexes) < 2 {
			continue
		}
		identity := entryIdentity(entries[indexes[0]])
		conflict := false
		for _, index := range indexes[1:] {
			if entryIdentity(entries[index]) != identity {
				conflict = true
				break
			}
		}
		if !conflict {
			continue
		}
		for _, index := range indexes {
			entry := &entries[index]
			entry.Cluster = ""
			setMappingStatus(entry, StatusAmbiguous, "the DPUs on this node resolve to different hosts or Agents")
			entry.Status = entry.MappingStatus
			if entry.RebootRequired {
				entry.Status = StatusRebootRequired
			}
		}
	}
}

func entryIdentity(entry HostMapEntry) string {
	host := entry.Host
	if entry.BMH != nil {
		host = refKey(*entry.BMH)
	}
	agent := ""
	if entry.Agent != nil {
		agent = refKey(*entry.Agent)
	}
	return entry.Cluster + "|" + host + "|" + agent
}

// hostLink is the effective mapping for one DPU: the objects that were
// selected, the tenant, and the mapping health. A non-empty status means the
// mapping is incomplete; whatever refs were resolved are still populated.
type hostLink struct {
	bmh          *bmov1alpha1.BareMetalHost
	agent        *unstructured.Unstructured
	agentMachine *unstructured.Unstructured
	machine      *unstructured.Unstructured
	node         string
	host         string
	cluster      string
	status       string
	reason       string
}

func (r *Reconciler) mapDPU(
	ctx context.Context,
	dpu *provisioningv1alpha1.DPU,
	node *provisioningv1alpha1.DPUNode,
	cache *resolveCache,
) (HostMapEntry, error) {
	dpuRef := objectRef(dpu)
	entry := HostMapEntry{
		DPU:           &dpuRef,
		Serial:        dpu.Spec.SerialNumber,
		MappingStatus: StatusSynced,
	}
	if node == nil {
		setMappingStatus(&entry, StatusOrphan, "DPUNode not found")
	} else {
		ref := objectRef(node)
		entry.DPUNode = &ref
	}

	link, err := r.resolveLink(ctx, node, dpu, cache)
	if err != nil {
		return HostMapEntry{}, err
	}
	applyLink(&entry, link)
	finishEntry(&entry, node, dpu)
	return entry, nil
}

// mapDPUNodeOnly renders a live DPUNode that has no DPU object. The serial
// chain cannot run, so the host and tenant come only from the evidence/manual
// annotations; the reboot flag comes straight from the DPUNode.
func (r *Reconciler) mapDPUNodeOnly(
	ctx context.Context,
	node *provisioningv1alpha1.DPUNode,
	cache *resolveCache,
) (HostMapEntry, error) {
	ref := objectRef(node)
	entry := HostMapEntry{
		DPUNode:       &ref,
		MappingStatus: StatusSynced,
	}
	link, err := r.resolveLink(ctx, node, nil, cache)
	if err != nil {
		return HostMapEntry{}, err
	}
	applyLink(&entry, link)
	finishEntry(&entry, node, nil)
	return entry, nil
}

func applyLink(entry *HostMapEntry, link hostLink) {
	if link.bmh != nil {
		ref := objectRef(link.bmh)
		entry.BMH = &ref
	}
	if link.agent != nil {
		ref := objectRef(link.agent)
		entry.Agent = &ref
	}
	if link.agentMachine != nil {
		ref := objectRef(link.agentMachine)
		entry.AgentMachine = &ref
	}
	if link.machine != nil {
		ref := objectRef(link.machine)
		entry.Machine = &ref
	}
	entry.Host = link.host
	entry.Node = link.node
	entry.Cluster = link.cluster
	if link.status != "" {
		setMappingStatus(entry, link.status, link.reason)
	}
}

func finishEntry(entry *HostMapEntry, node *provisioningv1alpha1.DPUNode, dpu *provisioningv1alpha1.DPU) {
	if node != nil && IsLiveRequest(node) {
		entry.RebootRequired = true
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
	if entry.Node == "" && entry.MappingStatus == StatusSynced {
		// Do not mask an incomplete mapping with NodeJoining.
		setMappingStatus(entry, StatusNodeJoining, "the Machine has no node yet")
	}

	// Legacy projection for old console plugins: a live request keeps the old
	// RebootRequired status, while MappingStatus carries the real health.
	entry.Status = entry.MappingStatus
	if entry.RebootRequired {
		entry.Status = StatusRebootRequired
	}
}

// resolveLink applies the binding precedence:
//
//	manual agent > operator BMH evidence > serial -> BMH -> Agent
//
// The user owns the agent annotation; the operator owns the bmh annotation.
// Live discovery wins over stale evidence, and a contradiction never picks a
// tenant: the link becomes Ambiguous and the entry is published as
// unattributed. A nil DPU means the node has no DPU object; the serial chain
// is skipped and only the annotations can resolve the host.
func (r *Reconciler) resolveLink(ctx context.Context, node *provisioningv1alpha1.DPUNode, dpu *provisioningv1alpha1.DPU, cache *resolveCache) (hostLink, error) {
	serial := ""
	if dpu != nil {
		serial = dpu.Spec.SerialNumber
	}
	discovered, err := r.lookupHost(ctx, serial, cache)
	if err != nil {
		return hostLink{}, err
	}
	link := hostLink{
		bmh:          discovered.bmh,
		agent:        discovered.agent,
		agentMachine: discovered.agentMachine,
		machine:      discovered.machine,
		node:         discovered.node,
		status:       discovered.status,
		reason:       discovered.reason,
	}
	if discovered.bmh != nil {
		link.host = discovered.bmh.Name
	}
	if discovered.agent != nil {
		cluster, status, reason := tenantForAgent(discovered.agent)
		link.cluster = cluster
		if status != "" {
			setLinkStatus(&link, status, reason)
		}
	}

	if node == nil {
		finalizeLink(&link)
		return link, nil
	}
	manualAgentRef, hasAgentRef := parseAnnotationRef(node.Annotations[AgentAnnotation])
	manualBMHRef, hasBMHRef := parseAnnotationRef(node.Annotations[BMHAnnotation])

	// The evidence annotation is last-known: use it only when the live serial
	// chain found no BMH (and did not report ambiguity), or when it names the
	// BMH that discovery just found. A discovered different BMH is authoritative.
	evidenceMatchesDiscovery := hasBMHRef && discovered.bmh != nil &&
		refString(manualBMHRef) == refKey(objectRef(discovered.bmh))
	useEvidence := hasBMHRef && (evidenceMatchesDiscovery ||
		(discovered.bmh == nil && discovered.status != StatusAmbiguous))
	// Read the evidenced BMH once and use that same object for both the UID
	// check and resolution. Two reads could validate the original and then
	// resolve a same-name replacement.
	var evidenceBMH *bmov1alpha1.BareMetalHost
	if useEvidence {
		var live bmov1alpha1.BareMetalHost
		err := r.Get(ctx, types.NamespacedName{Namespace: manualBMHRef.Namespace, Name: manualBMHRef.Name}, &live)
		switch {
		case err == nil:
			evidenceBMH = &live
			if !evidenceMatchesDiscovery {
				// A live BMH under the remembered name may be a different
				// object: the host was deleted and recreated (and its serials
				// possibly reassigned). Without a recorded UID, trust last-known.
				if recorded := node.Annotations[BMHUIDAnnotation]; recorded != "" && recorded != string(live.UID) {
					useEvidence = false
					evidenceBMH = nil
				}
			}
		case apierrors.IsNotFound(err):
			// Last-known evidence for a deleted BMH: resolve its Agent by label.
		default:
			return hostLink{}, err
		}
	}

	switch {
	case hasAgentRef:
		if err := r.applyManualAgent(ctx, &link, discovered, manualAgentRef); err != nil {
			return hostLink{}, err
		}
	case useEvidence:
		if err := r.applyHostEvidence(ctx, &link, discovered, manualBMHRef, evidenceBMH, cache); err != nil {
			return hostLink{}, err
		}
	default:
		if link.agent == nil {
			// discovered already carries Unmapped/Ambiguous/AgentMissing.
			if link.status == "" {
				setLinkStatus(&link, StatusUnmapped, "no host evidence for this DPU")
			}
		} else if link.cluster == "" {
			link.agentMachine, link.machine, link.node = nil, nil, ""
			if link.status == "" {
				setLinkStatus(&link, StatusAgentUnbound, "Agent is not bound to a cluster")
			}
		}
	}
	finalizeLink(&link)
	return link, nil
}

// applyManualAgent resolves the user-owned Agent override. It is only trusted
// when it describes the same physical host the serial chain found.
func (r *Reconciler) applyManualAgent(ctx context.Context, link *hostLink, discovered hostLookup, ref SourceRef) error {
	// The user's binding replaces the discovered failure status: the effective
	// mapping is whatever the manual reference resolves to.
	link.status, link.reason = "", ""
	manual := newUnstructured(agentGVK)
	err := r.Get(ctx, types.NamespacedName{Namespace: ref.Namespace, Name: ref.Name}, manual)
	if err != nil {
		if !apierrors.IsNotFound(err) {
			return err
		}
		// The user's override is dead. Do not silently publish another tenant;
		// keep the host evidence but mark the mapping incomplete.
		link.agent, link.agentMachine, link.machine, link.node = nil, nil, nil, ""
		link.cluster = ""
		setLinkStatus(link, StatusAgentMissing, fmt.Sprintf("referenced Agent %s not found", refString(ref)))
		return nil
	}
	if discovered.bmh != nil && !agentLinkedToBMH(manual, discovered.bmh) {
		// A manual override must not bind an Agent installed on a different
		// physical host than the serial chain found.
		link.agent, link.agentMachine, link.machine, link.node = manual, nil, nil, ""
		link.cluster = ""
		setLinkStatus(link, StatusAmbiguous, fmt.Sprintf(
			"configured Agent %s is not linked to the discovered BareMetalHost %s",
			refString(ref), refKey(objectRef(discovered.bmh)),
		))
		return nil
	}
	if discovered.agent != nil && !sameObject(discovered.agent, manual) {
		link.agent, link.agentMachine, link.machine, link.node = manual, nil, nil, ""
		link.cluster = ""
		setLinkStatus(link, StatusAmbiguous, fmt.Sprintf(
			"configured Agent %s differs from discovered Agent %s",
			refString(ref), refString(objectRef(discovered.agent)),
		))
		return nil
	}
	link.agent, link.agentMachine, link.machine, link.node = manual, nil, nil, ""
	cluster, status, reason := tenantForAgent(manual)
	link.cluster = cluster
	if status != "" {
		setLinkStatus(link, status, reason)
		return nil
	}
	return r.followMachineChain(ctx, link)
}

// applyHostEvidence resolves the operator-owned BMH evidence through the Agent
// that carries the BMH label. bmhObj is the exact object validated by the
// caller (nil when the BMH no longer exists).
func (r *Reconciler) applyHostEvidence(ctx context.Context, link *hostLink, discovered hostLookup, ref SourceRef, bmhObj *bmov1alpha1.BareMetalHost, cache *resolveCache) error {
	link.status, link.reason = "", ""
	if bmhObj != nil {
		link.bmh = bmhObj
	}
	link.host = ref.Name
	agent, status, reason, err := r.agentForBMHRef(ctx, ref, bmhObj, cache)
	if err != nil {
		return err
	}
	if agent == nil {
		link.agent, link.agentMachine, link.machine, link.node = nil, nil, nil, ""
		link.cluster = ""
		setLinkStatus(link, status, reason)
		return nil
	}
	if discovered.agent != nil && !sameObject(discovered.agent, agent) {
		link.agent, link.agentMachine, link.machine, link.node = agent, nil, nil, ""
		link.cluster = ""
		setLinkStatus(link, StatusAmbiguous, fmt.Sprintf(
			"BMH evidence resolves to Agent %s, but the serial chain resolves to %s",
			refString(objectRef(agent)), refString(objectRef(discovered.agent)),
		))
		return nil
	}
	link.agent, link.agentMachine, link.machine, link.node = agent, nil, nil, ""
	cluster, status, reason := tenantForAgent(agent)
	link.cluster = cluster
	if status != "" {
		setLinkStatus(link, status, reason)
		return nil
	}
	return r.followMachineChain(ctx, link)
}

func (r *Reconciler) followMachineChain(ctx context.Context, link *hostLink) error {
	agentMachine, machine, node, status, reason, err := r.machineChain(ctx, link.agent)
	if err != nil {
		return err
	}
	link.agentMachine, link.machine, link.node = agentMachine, machine, node
	if status != "" {
		setLinkStatus(link, status, reason)
	}
	return nil
}

// finalizeLink fills the host fallback and defaults the status. The tenant
// association is name-based (namespace-guarded); a ManagedCluster recreated
// under the same name cannot be distinguished from the original until the
// deferred ClusterDeployment/ManagedCluster UID linkage exists.
func finalizeLink(link *hostLink) {
	if link.host == "" && link.agent != nil {
		if name := link.agent.GetLabels()[agentBMHLabel]; name != "" {
			link.host = name
		}
	}
	if link.status == "" {
		link.status = StatusSynced
	}
}

func setLinkStatus(link *hostLink, status, reason string) {
	current := link.status
	if current == "" {
		current = StatusSynced
	}
	if statusRank[status] >= statusRank[current] {
		link.status, link.reason = status, reason
	}
}

func setMappingStatus(entry *HostMapEntry, status, reason string) {
	current := entry.MappingStatus
	if current == "" {
		current = StatusSynced
	}
	if statusRank[status] >= statusRank[current] {
		entry.MappingStatus, entry.Reason = status, reason
	}
}

// tenantForAgent reads the tenant from the Agent. The binding must stay inside
// the Agent's own namespace; anything else is a malformed association, not a
// cross-namespace grant.
func tenantForAgent(agent *unstructured.Unstructured) (cluster, status, reason string) {
	name := nestedString(agent.Object, "spec", "clusterDeploymentName", "name")
	namespace := nestedString(agent.Object, "spec", "clusterDeploymentName", "namespace")
	if name == "" {
		return "", StatusAgentUnbound, "Agent is not bound to a cluster"
	}
	if namespace != "" && namespace != agent.GetNamespace() {
		return "", StatusInvalid, fmt.Sprintf(
			"Agent cluster binding %s/%s is outside the Agent's namespace %s",
			namespace, name, agent.GetNamespace(),
		)
	}
	return name, "", ""
}

func sameObject(left, right metav1.Object) bool {
	return left.GetNamespace() == right.GetNamespace() && left.GetName() == right.GetName()
}

func refString(ref SourceRef) string {
	return ref.Namespace + "/" + ref.Name
}

func parseAnnotationRef(value string) (SourceRef, bool) {
	parts := strings.SplitN(strings.TrimSpace(value), "/", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return SourceRef{}, false
	}
	return SourceRef{Namespace: parts[0], Name: parts[1]}, true
}

// agentForBMHRef resolves the Agent for a BMH reference using only the Agent's
// BMH label (and, when the BMH object exists, a non-contradictory BMC address).
// It never falls back across namespaces: a manual/operator host reference must
// not silently bind an unrelated Agent.
func (r *Reconciler) agentForBMHRef(ctx context.Context, ref SourceRef, bmh *bmov1alpha1.BareMetalHost, cache *resolveCache) (*unstructured.Unstructured, string, string, error) {
	all, err := cache.agentList(ctx, r)
	if err != nil {
		return nil, "", "", err
	}
	bmc := ""
	if bmh != nil {
		bmc = bmcHost(bmh.Spec.BMC.Address)
	}
	matches := make([]unstructured.Unstructured, 0, 1)
	for i := range all.Items {
		agent := &all.Items[i]
		if agent.GetNamespace() != ref.Namespace || agent.GetLabels()[agentBMHLabel] != ref.Name {
			continue
		}
		if bmc != "" && !sameBMC(agentBMCAddress(agent), bmc) {
			continue
		}
		matches = append(matches, *agent)
	}
	switch len(matches) {
	case 0:
		return nil, StatusAgentMissing, fmt.Sprintf("no Agent is linked to BareMetalHost %s", refString(ref)), nil
	case 1:
		return &matches[0], "", "", nil
	default:
		return nil, StatusAmbiguous, fmt.Sprintf("more than one Agent is linked to BareMetalHost %s", refString(ref)), nil
	}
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
	if len(matches) == 0 {
		return nil, StatusAgentMissing, "no Agent is linked to the BareMetalHost", nil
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

func objectRef(obj metav1.Object) SourceRef {
	return SourceRef{
		Namespace: obj.GetNamespace(),
		Name:      obj.GetName(),
		UID:       string(obj.GetUID()),
	}
}

// agentLinkedToBMH reports whether a manual Agent override describes the same
// physical host the serial chain found. The BMH name label is the durable link;
// a contradictory BMC address (both addresses known and different) rejects it.
func agentLinkedToBMH(agent *unstructured.Unstructured, bmh *bmov1alpha1.BareMetalHost) bool {
	if agent.GetNamespace() != bmh.Namespace {
		return false
	}
	if agent.GetLabels()[agentBMHLabel] != bmh.Name {
		return false
	}
	return sameBMC(agentBMCAddress(agent), bmcHost(bmh.Spec.BMC.Address))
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
	// Assisted reports 0.0.0.0 / :: when it cannot read the BMC address; that
	// is "unknown", not a contradiction.
	if ip := net.ParseIP(leftHost); ip != nil && ip.IsUnspecified() {
		return true
	}
	if ip := net.ParseIP(rightHost); ip != nil && ip.IsUnspecified() {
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
