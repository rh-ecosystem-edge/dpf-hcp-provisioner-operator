package hostreboot

import (
	"context"
	"fmt"
	"strings"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	provisioningv1alpha1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/hostmapping"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// ClusterHostMap is one cluster's live DPU-to-host mapping. It is computed on
// demand from the manager cache and served by the host API; it is not stored.
type ClusterHostMap struct {
	Cluster                string         `json:"cluster"`
	MachineAPIVersion      string         `json:"machineApiVersion,omitempty"`
	AgentMachineAPIVersion string         `json:"agentMachineApiVersion,omitempty"`
	DPUs                   []HostMapEntry `json:"dpus"`
}

// SourceRef identifies an object.
type SourceRef struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

func refKey(ref SourceRef) string { return ref.Namespace + "/" + ref.Name }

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

	// The notifier attributes a node through the DPUs that report a serial. A
	// sibling without one must not use the manual annotation to claim a
	// different tenant, or the API and the notifier would disagree.
	serialNodes := make(map[string]bool, len(nodes.Items))
	for i := range dpus.Items {
		dpu := &dpus.Items[i]
		if dpu.Spec.SerialNumber != "" {
			serialNodes[refKey(SourceRef{Namespace: dpu.Namespace, Name: dpu.Spec.DPUNodeName})] = true
		}
	}

	entries := make([]HostMapEntry, 0, len(dpus.Items))
	covered := make(map[string]struct{}, len(dpus.Items))
	for i := range dpus.Items {
		dpu := &dpus.Items[i]
		nodeKey := refKey(SourceRef{Namespace: dpu.Namespace, Name: dpu.Spec.DPUNodeName})
		node := nodeByKey[nodeKey]
		if node != nil {
			covered[refKey(SourceRef{Namespace: node.Namespace, Name: node.Name})] = struct{}{}
		}
		entry, err := r.mapDPU(ctx, dpu, node, serialNodes[nodeKey], cache)
		if err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	// A live request whose DPU object is missing must stay visible. Without a
	// serial it can only be attributed through the manual Agent annotation.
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
			setEntryStatus(entry, StatusAmbiguous, "the DPUs on this node resolve to different hosts or Agents")
		}
	}
}

func entryIdentity(entry HostMapEntry) string {
	bmhKey, agentKey, agentNamespace := "", "", ""
	if entry.BMH != nil {
		bmhKey = refKey(*entry.BMH)
	}
	if entry.Agent != nil {
		agentKey, agentNamespace = refKey(*entry.Agent), entry.Agent.Namespace
	}
	return identityOf(entry.Cluster, bmhKey, entry.Host, agentKey, agentNamespace)
}

// identityOf keys one resolved host. Both the record and the live map use it,
// so the notifier and the API cannot disagree about which rows share a host.
func identityOf(cluster, bmhKey, host, agentKey, agentNamespace string) string {
	return cluster + "|" + hostIdentityKey(bmhKey, host, agentNamespace) + "|" + agentKey
}

// hostIdentityKey spells one host the same way everywhere. The BMH object is
// authoritative; without it the name comes from the Agent's BMH label, which
// lives in the same namespace as the BMH, so qualifying it with the Agent's
// namespace keeps a DPU that has a BMH object comparable to a sibling that only
// has the label.
func hostIdentityKey(bmhKey, host, agentNamespace string) string {
	if bmhKey != "" {
		return bmhKey
	}
	if host == "" || agentNamespace == "" {
		return host
	}
	return agentNamespace + "/" + host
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
	nodeHasSerial bool,
	cache *resolveCache,
) (HostMapEntry, error) {
	dpuRef := objectRef(dpu)
	entry := HostMapEntry{
		DPU:    &dpuRef,
		Serial: dpu.Spec.SerialNumber,
	}
	if node != nil {
		ref := objectRef(node)
		entry.DPUNode = &ref
	}
	if nodeHasSerial && dpu.Spec.SerialNumber == "" {
		setEntryStatus(&entry, StatusUnmapped, "the node is attributed through a sibling DPU's serial")
		finishEntry(&entry, node, dpu)
		return entry, nil
	}

	link, err := r.resolveLink(ctx, node, dpu, cache)
	if err != nil {
		return HostMapEntry{}, err
	}
	applyLink(&entry, link)
	if node == nil {
		// The missing DPUNode is the root fact, even when the serial chain
		// resolved the host: without the node the host cannot be identified.
		setEntryStatus(&entry, StatusOrphan, "DPUNode not found")
	}
	finishEntry(&entry, node, dpu)
	return entry, nil
}

// mapDPUNodeOnly renders a live DPUNode that has no DPU object. The serial
// chain cannot run, so the host and tenant come only from the manual Agent
// annotation; the reboot flag comes straight from the DPUNode.
func (r *Reconciler) mapDPUNodeOnly(
	ctx context.Context,
	node *provisioningv1alpha1.DPUNode,
	cache *resolveCache,
) (HostMapEntry, error) {
	ref := objectRef(node)
	entry := HostMapEntry{DPUNode: &ref}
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
		setEntryStatus(entry, link.status, link.reason)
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
	if entry.Status == "" {
		setEntryStatus(entry, StatusSynced, "")
	}
	if entry.Node == "" && entry.Status == StatusSynced {
		// Do not mask an incomplete mapping with NodeJoining.
		setEntryStatus(entry, StatusNodeJoining, "the Machine has no node yet")
	}
}

func liveSince(node *provisioningv1alpha1.DPUNode) (metav1.Time, bool) {
	condition := meta.FindStatusCondition(node.Status.Conditions, string(provisioningv1alpha1.DPUNodeConditionRebootInProgress))
	// Only a newer DPF that sets the external-wait condition carries a useful
	// timestamp. The pinned DPF leaves this condition False/idle, which must
	// not be mistaken for the request time.
	if condition == nil ||
		condition.Status != metav1.ConditionTrue ||
		condition.Reason != ReasonWaitForExternalReboot ||
		condition.LastTransitionTime.IsZero() {
		return metav1.Time{}, false
	}
	return condition.LastTransitionTime, true
}

// rebootedSince returns when the pinned DPF asked for the manual power cycle.
// DPF records it on the DPU as Rebooted=False with
// reason WaitingForManualPowerCycleOrReboot; the DPUNode gets only the
// annotation, which carries no timestamp.
func rebootedSince(dpu *provisioningv1alpha1.DPU) (metav1.Time, bool) {
	if dpu == nil {
		return metav1.Time{}, false
	}
	for i := range dpu.Status.Conditions {
		condition := &dpu.Status.Conditions[i]
		if condition.Type != string(provisioningv1alpha1.DPUCondRebooted) {
			continue
		}
		if condition.Reason != ReasonWaitingForManualPowerCycleOrReboot {
			continue
		}
		if condition.LastTransitionTime.IsZero() {
			continue
		}
		return condition.LastTransitionTime, true
	}
	return metav1.Time{}, false
}

// resolveLink applies the binding precedence:
//
//	manual agent > serial -> BMH -> Agent
//
// A contradiction never picks a tenant: the link becomes Ambiguous and the
// entry is published as unattributed. A nil DPU means the node has no DPU
// object; the serial chain is skipped and only the manual annotation can
// resolve the host.
func (r *Reconciler) resolveLink(ctx context.Context, node *provisioningv1alpha1.DPUNode, dpu *provisioningv1alpha1.DPU, cache *resolveCache) (hostLink, error) {
	var link hostLink
	if dpu != nil {
		discovered, err := r.lookupHost(ctx, dpu.Spec.SerialNumber, cache)
		if err != nil {
			return hostLink{}, err
		}
		link = discovered
		if link.bmh != nil {
			link.host = link.bmh.Name
		}
	}

	if node == nil {
		finalizeLink(&link)
		return link, nil
	}
	if ref, ok := parseAnnotationRef(node.Annotations[AgentAnnotation]); ok {
		if err := r.applyManualAgent(ctx, &link, ref); err != nil {
			return hostLink{}, err
		}
	} else if dpu == nil {
		setLinkStatus(&link, StatusUnmapped, "no DPU serial or manual Agent for this DPUNode")
	}
	// With a DPU, lookupHost has already recorded any failure: each stage
	// short-circuits, so there is nothing left to decide here.
	finalizeLink(&link)
	return link, nil
}

// applyManualAgent resolves the user-owned Agent override. It is only trusted
// when its BMH label matches the host the serial chain found and it is not a
// different Agent claiming the same host.
func (r *Reconciler) applyManualAgent(ctx context.Context, link *hostLink, ref SourceRef) error {
	discoveredBMH := link.bmh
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
		// keep the host but mark the mapping incomplete.
		link.agent, link.agentMachine, link.machine, link.node = nil, nil, nil, ""
		link.cluster = ""
		setLinkStatus(link, StatusAgentMissing, fmt.Sprintf("referenced Agent %s not found", refString(ref)))
		return nil
	}
	if discoveredBMH != nil && !agentLinkedToBMH(manual, discoveredBMH) {
		// A manual override must not bind an Agent installed on a different
		// physical host than the serial chain found.
		link.agent, link.agentMachine, link.machine, link.node = manual, nil, nil, ""
		link.cluster = ""
		setLinkStatus(link, StatusAmbiguous, fmt.Sprintf(
			"configured Agent %s is not linked to the discovered BareMetalHost %s",
			refString(ref), refKey(objectRef(discoveredBMH)),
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

// finalizeLink fills the host fallback. An empty status means the mapping is
// healthy. The tenant association is name-based (namespace-guarded); a
// ManagedCluster recreated under the same name cannot be distinguished from the
// original until the deferred ClusterDeployment/ManagedCluster UID linkage
// exists.
func finalizeLink(link *hostLink) {
	if link.host == "" && link.agent != nil {
		if name := link.agent.GetLabels()[agentBMHLabel]; name != "" {
			link.host = name
		}
	}
}

// setLinkStatus records a resolution failure. Callers run only after the
// previous step succeeded, so this assignment is the final state.
func setLinkStatus(link *hostLink, status, reason string) {
	link.status, link.reason = status, reason
}

// setEntryStatus records a row state and its bucket. An empty status means
// healthy until finishEntry turns it into Synced.
func setEntryStatus(entry *HostMapEntry, status, detail string) {
	entry.Status, entry.Detail = status, detail
	entry.Bucket = bucketFor(status)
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
	// The binding is a same-namespace grant. An empty namespace is not "any
	// namespace": without it the name alone would attribute the Agent to a
	// ManagedCluster it does not belong to.
	if namespace == "" {
		return "", StatusInvalid, fmt.Sprintf(
			"Agent cluster binding %s has no namespace; it must be the Agent's namespace %s",
			name, agent.GetNamespace(),
		)
	}
	if namespace != agent.GetNamespace() {
		return "", StatusInvalid, fmt.Sprintf(
			"Agent cluster binding %s/%s is outside the Agent's namespace %s",
			namespace, name, agent.GetNamespace(),
		)
	}
	return name, "", ""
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

// lookupHost resolves DPU serial -> BMH -> Agent -> tenant -> AgentMachine ->
// Machine -> Node. Each step runs only when the previous one succeeded, so the
// first failure is the final state. Both the reboot record and the host map use
// it so they cannot disagree.
func (r *Reconciler) lookupHost(ctx context.Context, serial string, cache *resolveCache) (hostLink, error) {
	var out hostLink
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

	// The tenant is a property of the Agent, so resolve it before the machine
	// chain. An unbound Agent has no tenant to attribute, and a chain error
	// must not compete with that finding for the same row.
	cluster, status, reason := tenantForAgent(agent)
	out.cluster = cluster
	if status != "" {
		out.status, out.reason = status, reason
		return out, nil
	}

	agentMachine, machine, node, status, reason, err := r.machineChain(ctx, agent)
	if err != nil {
		return out, err
	}
	out.agentMachine, out.machine, out.node = agentMachine, machine, node
	out.status, out.reason = status, reason
	return out, nil
}

func (r *Reconciler) bmhForSerial(ctx context.Context, serial string) (*bmov1alpha1.BareMetalHost, string, string, error) {
	if hostmapping.NormalizeSerial(serial) == "" {
		return nil, StatusUnmapped, "DPU has no serial number", nil
	}
	var bmhs bmov1alpha1.BareMetalHostList
	if err := r.List(ctx, &bmhs, client.MatchingFields{
		bmhSerialIndexField: hostmapping.NormalizeSerial(serial),
	}); err != nil {
		return nil, "", "", err
	}
	// A serial claimed by more than one BMH is ambiguous unless one claim is
	// clearly stronger: its scan succeeded (no error annotation) and its
	// hardware inventory reports a DPU. The hardware evidence keeps a host
	// with inspection disabled—whose stale claim can never be disproved—from
	// winning, and a transient error on the real owner leaves the pair
	// ambiguous instead of handing the DPU to a stale claim.
	if len(bmhs.Items) > 1 {
		preferred := make([]bmov1alpha1.BareMetalHost, 0, len(bmhs.Items))
		for _, bmh := range bmhs.Items {
			if bmh.Annotations[hostmapping.BMHSerialsErrorAnnotation] == "" &&
				hostmapping.HasDPUHardware(&bmh) {
				preferred = append(preferred, bmh)
			}
		}
		if len(preferred) == 1 {
			bmhs.Items = preferred
		}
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

// agentForBMH finds the Agent that installed this BMH by its BMH label. BMHs
// are reused across re-provisioning, so the label is the only durable link.
func (r *Reconciler) agentForBMH(ctx context.Context, bmh *bmov1alpha1.BareMetalHost, cache *resolveCache) (*unstructured.Unstructured, string, string, error) {
	all, err := cache.agentList(ctx, r)
	if err != nil {
		return nil, "", "", err
	}

	matches := make([]unstructured.Unstructured, 0, 1)
	for i := range all.Items {
		agent := &all.Items[i]
		if agent.GetNamespace() != bmh.Namespace || agent.GetLabels()[agentBMHLabel] != bmh.Name {
			continue
		}
		matches = append(matches, *agent)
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
	return SourceRef{Namespace: obj.GetNamespace(), Name: obj.GetName()}
}

// agentLinkedToBMH reports whether a manual Agent override describes the same
// physical host the serial chain found. The BMH name label is the durable link.
func agentLinkedToBMH(agent *unstructured.Unstructured, bmh *bmov1alpha1.BareMetalHost) bool {
	return agent.GetNamespace() == bmh.Namespace &&
		agent.GetLabels()[agentBMHLabel] == bmh.Name
}
