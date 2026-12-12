package dpuhostmapping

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
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func refKey(ref SourceRef) string { return ref.Namespace + "/" + ref.Name }

// resolveCache lists the Agents once for the whole run and indexes them by the
// BMH label, so resolving N DPUs does not scan the Agent list N times.
type resolveCache struct {
	agents *unstructured.UnstructuredList
	byBMH  map[string][]unstructured.Unstructured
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

// agentsForBMH returns the Agents whose BMH label names this host. BMHs are
// reused across re-provisioning, so the label is the only durable link.
func (c *resolveCache) agentsForBMH(ctx context.Context, r *Reconciler, bmh *bmov1alpha1.BareMetalHost) ([]unstructured.Unstructured, error) {
	if c.byBMH == nil {
		list, err := c.agentList(ctx, r)
		if err != nil {
			return nil, err
		}
		c.byBMH = make(map[string][]unstructured.Unstructured, len(list.Items))
		for i := range list.Items {
			agent := &list.Items[i]
			key := agent.GetNamespace() + "/" + agent.GetLabels()[agentBMHLabel]
			c.byBMH[key] = append(c.byBMH[key], *agent)
		}
	}
	return c.byBMH[bmh.Namespace+"/"+bmh.Name], nil
}

// resolveEntries resolves every DPU once. Entries with an empty Cluster have no
// tenant (unattributed) and are projected as unattributed rows.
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
	// The node-effect hold and the reboot request are read for every row, so a
	// broken mapping never hides them.
	var maintenances provisioningv1alpha1.DPUNodeMaintenanceList
	if err := r.List(ctx, &maintenances); err != nil {
		return nil, err
	}
	holds := holdIndex(maintenances.Items)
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
	// A live request or a hold that needs a person, whose DPU object is
	// missing, must stay visible. Without a serial it can only be attributed
	// through the manual Agent annotation.
	for i := range nodes.Items {
		node := &nodes.Items[i]
		key := refKey(SourceRef{Namespace: node.Namespace, Name: node.Name})
		if _, ok := covered[key]; ok {
			continue
		}
		if !IsLiveRequest(node) && !holdNeedsRow(HoldOf(holds[key], nil)) {
			continue
		}
		entry, err := r.mapDPU(ctx, nil, node, cache)
		if err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	markConflictingMemberEntries(entries)
	for i := range entries {
		applyHold(&entries[i], holds)
	}
	return entries, nil
}

// holdNeedsRow reports a hold state that needs a person even when the DPUNode
// has no DPU object, so the node-<dpunode> row must exist to show it.
func holdNeedsRow(state HoldState) bool {
	return state == HoldArmed || state == HoldDeleting || state == HoldError
}

// holdIndex maps a DPUNode to the DPUNodeMaintenance DPF uses for its hold.
// Only an object named exactly <spec.dpuNodeName>-hold counts: a custom action
// named "hold" is <node>-custom-action-hold, which also ends in -hold but is
// not the hold.
func holdIndex(maintenances []provisioningv1alpha1.DPUNodeMaintenance) map[string]*provisioningv1alpha1.DPUNodeMaintenance {
	holds := make(map[string]*provisioningv1alpha1.DPUNodeMaintenance, len(maintenances))
	for i := range maintenances {
		maintenance := &maintenances[i]
		node := maintenance.Spec.DPUNodeName
		if maintenance.Name != HoldMaintenanceName(node) {
			continue
		}
		holds[refKey(SourceRef{Namespace: maintenance.Namespace, Name: node})] = maintenance
	}
	return holds
}

// applyHold attaches the hold state to a row. The DPUNodeMaintenance is kept
// in every state, so the condition can tell "DPF has not armed it yet", "DPF
// released it" and "DPF skipped this DPU" from "there is no hold".
func applyHold(entry *HostMapEntry, holds map[string]*provisioningv1alpha1.DPUNodeMaintenance) {
	maintenance := holds[refKey(SourceRef{Namespace: entryNamespace(entry), Name: entry.DPUNodeName})]
	if maintenance == nil {
		return
	}
	ref := SourceRef{Namespace: maintenance.Namespace, Name: maintenance.Name}
	entry.HoldRef = &ref
	entry.HoldValue = maintenance.Annotations[NodeEffectHoldAnnotation]
	entry.Hold = HoldOf(maintenance, entry.DPUCreated)
	// The object outlives this DPU's delete only when another requestor keeps
	// it alive; otherwise the DPU's own requestor goes with the DPU.
	if _, applied := NodeEffectAppliedAt(maintenance); applied && entry.DPU != nil {
		for _, requestor := range maintenance.Spec.Requestor {
			if requestor != entry.DPU.Name {
				entry.HoldOutlivesDPU = true
				break
			}
		}
	}
}

// entryNamespace is the namespace the row's DPF objects live in. Every row has
// a DPU or a DPUNode.
func entryNamespace(entry *HostMapEntry) string {
	if entry.DPU != nil {
		return entry.DPU.Namespace
	}
	return entry.DPUNode.Namespace
}

// markConflictingMemberEntries: when two resolvable DPUs on one DPUNode point
// at different hosts or Agents, none of them is published under a tenant.
// Unresolved members do not participate.
func markConflictingMemberEntries(entries []HostMapEntry) {
	groups := make(map[string][]int, len(entries))
	for i := range entries {
		entry := &entries[i]
		if entry.DPUNode == nil || entry.Cluster == "" {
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
			setEntryReason(entry, ReasonAmbiguous, "the DPUs on this node resolve to different hosts or Agents")
		}
	}
}

// entryIdentity keys one resolved host, so two rows that share a host compare
// equal. The BMH object is authoritative; without it the Agent's BMH label
// names the host, qualified by the Agent's namespace so a row with the object
// and a row with only the label still match.
func entryIdentity(entry HostMapEntry) string {
	host := entry.Host
	switch {
	case entry.BMH != nil:
		host = refKey(*entry.BMH)
	case host != "" && entry.Agent != nil:
		host = entry.Agent.Namespace + "/" + host
	}
	agent := ""
	if entry.Agent != nil {
		agent = refKey(*entry.Agent)
	}
	return entry.Cluster + "|" + host + "|" + agent
}

// hostLink is the effective mapping for one DPU: the objects that were
// selected, the tenant, and the mapping health. A non-empty reason means the
// mapping is incomplete; whatever refs were resolved are still populated.
type hostLink struct {
	bmh          *bmov1alpha1.BareMetalHost
	agent        *unstructured.Unstructured
	agentMachine *unstructured.Unstructured
	machine      *unstructured.Unstructured
	node         string
	cluster      string
	reason       string
	detail       string
}

func (r *Reconciler) mapDPU(
	ctx context.Context,
	dpu *provisioningv1alpha1.DPU,
	node *provisioningv1alpha1.DPUNode,
	cache *resolveCache,
) (HostMapEntry, error) {
	entry := HostMapEntry{}
	if dpu != nil {
		ref := objectRef(dpu)
		entry.DPU, entry.DPUUID, entry.Serial = &ref, dpu.UID, dpu.Spec.SerialNumber
		entry.DPUNodeName = dpu.Spec.DPUNodeName
		entry.DPUPhase = string(dpu.Status.Phase)
		if !dpu.CreationTimestamp.IsZero() {
			created := dpu.CreationTimestamp
			entry.DPUCreated = &created
		}
		if outdated := dpu.Status.Outdated; outdated != nil {
			entry.Outdated = &OutdatedSignal{
				Reason:  outdated.Reason,
				Message: outdated.Message,
			}
			if !outdated.TimeStamp.IsZero() {
				since := outdated.TimeStamp
				entry.Outdated.Since = &since
			}
		}
	}
	if node != nil {
		ref := objectRef(node)
		entry.DPUNode, entry.DPUNodeUID, entry.DPUNodeName = &ref, node.UID, node.Name
	}
	link, err := r.resolveLink(ctx, node, dpu, cache)
	if err != nil {
		return HostMapEntry{}, err
	}
	applyLink(&entry, link)
	if node == nil {
		// The missing DPUNode is the root fact, even when the serial chain
		// resolved the host: without the node the host cannot be identified.
		setEntryReason(&entry, ReasonOrphan, "DPUNode not found")
	}
	finishEntry(&entry, node)
	return entry, nil
}

func applyLink(entry *HostMapEntry, link hostLink) {
	if link.bmh != nil {
		ref := objectRef(link.bmh)
		entry.BMH = &ref
		entry.Host = link.bmh.Name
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
	if entry.Host == "" && link.agent != nil {
		entry.Host = link.agent.GetLabels()[agentBMHLabel]
	}
	entry.Node = link.node
	entry.Cluster = link.cluster
	if link.reason != "" {
		setEntryReason(entry, link.reason, link.detail)
	}
}

func finishEntry(entry *HostMapEntry, node *provisioningv1alpha1.DPUNode) {
	if IsLiveRequest(node) {
		entry.RebootRequired = true
		// Without DPF's own time the projector stamps when it first observed
		// the request.
		if since, ok := liveSince(node); ok {
			entry.Since = &since
		}
	}
	if entry.Reason == "" {
		setEntryReason(entry, ReasonSynced, "")
	}
	if entry.Node == "" && entry.Reason == ReasonSynced {
		// Do not mask an incomplete mapping with NodeJoining.
		setEntryReason(entry, ReasonNodeJoining, "the Machine has no node yet")
	}
}

// liveSince returns DPF's own request time: the DPUNode condition
// RebootInProgress=True with reason WaitForExternalReboot, which the pinned
// DPF sets together with the annotation. Any other state of that condition
// (False/idle, another reason) is not a request time. The DPU's Rebooted=False
// condition is not used: it stays on a Ready DPU and its time does not move on
// a new request.
func liveSince(node *provisioningv1alpha1.DPUNode) (metav1.Time, bool) {
	condition := meta.FindStatusCondition(node.Status.Conditions, string(provisioningv1alpha1.DPUNodeConditionRebootInProgress))
	if condition == nil ||
		condition.Status != metav1.ConditionTrue ||
		condition.Reason != ReasonWaitForExternalReboot ||
		condition.LastTransitionTime.IsZero() {
		return metav1.Time{}, false
	}
	return condition.LastTransitionTime, true
}

// resolveLink starts at the provider-selected Agent when the annotation exists.
// Only its absence enables automatic discovery through the DPU serial.
func (r *Reconciler) resolveLink(ctx context.Context, node *provisioningv1alpha1.DPUNode, dpu *provisioningv1alpha1.DPU, cache *resolveCache) (hostLink, error) {
	if node != nil {
		if value, present := node.Annotations[AgentAnnotation]; present {
			return r.lookupManualAgent(ctx, value)
		}
	}
	if dpu == nil {
		return hostLink{reason: ReasonUnmapped, detail: "no DPU serial or manual Agent for this DPUNode"}, nil
	}
	return r.lookupHost(ctx, dpu.Spec.SerialNumber, cache)
}

func (r *Reconciler) lookupManualAgent(ctx context.Context, value string) (hostLink, error) {
	ns, name, ok := strings.Cut(strings.TrimSpace(value), "/")
	if !ok || len(validation.IsDNS1123Label(ns)) != 0 || len(validation.IsDNS1123Subdomain(name)) != 0 {
		return hostLink{reason: ReasonInvalid, detail: AgentAnnotation + " must name an Agent as <namespace>/<name>"}, nil
	}
	key := types.NamespacedName{Namespace: ns, Name: name}
	agent := newUnstructured(agentGVK)
	if err := r.Get(ctx, key, agent); err != nil {
		if apierrors.IsNotFound(err) {
			return hostLink{reason: ReasonAgentMissing, detail: fmt.Sprintf("referenced Agent %s not found", key)}, nil
		}
		return hostLink{}, err
	}
	var link hostLink
	err := r.bindAgent(ctx, &link, agent)
	return link, err
}

// bindAgent attributes a resolved Agent: tenant first, then the machine chain.
func (r *Reconciler) bindAgent(ctx context.Context, link *hostLink, agent *unstructured.Unstructured) error {
	link.agent, link.agentMachine, link.machine, link.node = agent, nil, nil, ""
	cluster, reason, detail := tenantForAgent(agent)
	link.cluster = cluster
	if reason != "" {
		setLinkReason(link, reason, detail)
		return nil
	}
	agentMachine, machine, node, reason, detail, err := r.machineChain(ctx, agent)
	if err != nil {
		return err
	}
	link.agentMachine, link.machine, link.node = agentMachine, machine, node
	if reason != "" {
		setLinkReason(link, reason, detail)
	}
	return nil
}

// setLinkReason records a resolution failure. Callers run only after the
// previous step succeeded, so this assignment is the final state.
func setLinkReason(link *hostLink, reason, detail string) {
	link.reason, link.detail = reason, detail
}

// setEntryReason records a row state. An empty reason means healthy until
// finishEntry turns it into Synced.
func setEntryReason(entry *HostMapEntry, reason, detail string) {
	entry.Reason, entry.Detail = reason, detail
}

// tenantForAgent reads the tenant from the Agent: the ClusterDeployment name.
// The namespace is not checked. On HyperShift the Agent lives in
// HostedCluster.spec.platform.agent.agentNamespace, often a shared hardware
// namespace, while cluster-api-provider-agent copies the ClusterDeployment
// reference from the AgentCluster in the hosted control-plane namespace.
func tenantForAgent(agent *unstructured.Unstructured) (cluster, reason, detail string) {
	name := nestedString(agent.Object, "spec", "clusterDeploymentName", "name")
	if name == "" {
		return "", ReasonAgentUnbound, "Agent is not bound to a cluster"
	}
	return name, "", ""
}

// lookupHost resolves DPU serial -> BMH -> Agent -> tenant -> AgentMachine ->
// Machine -> Node. Each step runs only when the previous one succeeded, so the
// first failure is the final state.
func (r *Reconciler) lookupHost(ctx context.Context, serial string, cache *resolveCache) (hostLink, error) {
	var out hostLink
	bmh, reason, detail, err := r.bmhForSerial(ctx, serial)
	if err != nil {
		return out, err
	}
	if bmh == nil {
		setLinkReason(&out, reason, detail)
		return out, nil
	}
	out.bmh = bmh

	agent, reason, detail, err := r.agentForBMH(ctx, bmh, cache)
	if err != nil {
		return out, err
	}
	if agent == nil {
		setLinkReason(&out, reason, detail)
		return out, nil
	}
	if err := r.bindAgent(ctx, &out, agent); err != nil {
		return out, err
	}
	return out, nil
}

func (r *Reconciler) bmhForSerial(ctx context.Context, serial string) (*bmov1alpha1.BareMetalHost, string, string, error) {
	var bmhs bmov1alpha1.BareMetalHostList
	if err := r.List(ctx, &bmhs, client.MatchingFields{
		bmhSerialIndexField: hostmapping.NormalizeSerial(serial),
	}); err != nil {
		return nil, "", "", err
	}
	// A serial claimed by more than one BMH is never resolved by preference.
	// A stale claim and a transient scan error on the real owner look the same
	// from the outside, and guessing can name the wrong tenant and the wrong
	// Node to drain. The conflict is reported; an administrator clears the
	// claim that does not belong.
	switch len(bmhs.Items) {
	case 0:
		return nil, ReasonUnmapped, "no BareMetalHost carries this DPU serial", nil
	case 1:
		return &bmhs.Items[0], "", "", nil
	default:
		return nil, ReasonAmbiguous, "the DPU serial is claimed by more than one BareMetalHost", nil
	}
}

func (r *Reconciler) agentForBMH(ctx context.Context, bmh *bmov1alpha1.BareMetalHost, cache *resolveCache) (*unstructured.Unstructured, string, string, error) {
	matches, err := cache.agentsForBMH(ctx, r, bmh)
	if err != nil {
		return nil, "", "", err
	}

	switch len(matches) {
	case 0:
		return nil, ReasonAgentMissing, "no Agent is linked to the BareMetalHost", nil
	case 1:
		return &matches[0], "", "", nil
	default:
		return nil, ReasonAmbiguous, "more than one Agent is linked to the BareMetalHost", nil
	}
}

// machineChain follows Agent -> AgentMachine -> Machine and verifies every
// back-reference, including the owner UID, before trusting the node name.
func (r *Reconciler) machineChain(ctx context.Context, agent *unstructured.Unstructured) (
	agentMachine, machine *unstructured.Unstructured, node, reason, detail string, err error,
) {
	agentMachineName := agent.GetLabels()[agentMachineRefLabel]
	agentMachineNamespace := agent.GetAnnotations()[agentMachineRefNamespaceAnnotation]
	if agentMachineName == "" || agentMachineNamespace == "" {
		return nil, nil, "", ReasonInvalid, "Agent has no agentMachineRef", nil
	}

	agentMachine = newUnstructured(r.AgentMachineGVK)
	err = r.Get(ctx, types.NamespacedName{Namespace: agentMachineNamespace, Name: agentMachineName}, agentMachine)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil, "", ReasonInvalid, fmt.Sprintf("AgentMachine %s/%s not found", agentMachineNamespace, agentMachineName), nil
		}
		return nil, nil, "", "", "", err
	}
	agentRefName := nestedString(agentMachine.Object, "status", "agentRef", "name")
	agentRefNamespace := nestedString(agentMachine.Object, "status", "agentRef", "namespace")
	if agentRefName != agent.GetName() || (agentRefNamespace != "" && agentRefNamespace != agent.GetNamespace()) {
		return nil, nil, "", ReasonInvalid, "AgentMachine does not point back to the Agent", nil
	}

	machineName, machineUID := "", types.UID("")
	for _, owner := range agentMachine.GetOwnerReferences() {
		if owner.Kind != "Machine" {
			continue
		}
		gv, parseErr := schema.ParseGroupVersion(owner.APIVersion)
		if parseErr != nil || gv.Group != r.MachineGVK.Group {
			continue
		}
		machineName = owner.Name
		machineUID = owner.UID
		break
	}
	if machineName == "" {
		return nil, nil, "", ReasonInvalid, "AgentMachine has no owning Machine", nil
	}

	machine = newUnstructured(r.MachineGVK)
	if err := r.Get(ctx, types.NamespacedName{Namespace: agentMachineNamespace, Name: machineName}, machine); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil, "", ReasonInvalid, fmt.Sprintf("Machine %s/%s not found", agentMachineNamespace, machineName), nil
		}
		return nil, nil, "", "", "", err
	}
	if machineUID != "" && machine.GetUID() != machineUID {
		return nil, nil, "", ReasonInvalid, "the Machine owner UID does not match", nil
	}
	return agentMachine, machine, nestedString(machine.Object, "status", "nodeRef", "name"), "", "", nil
}

func objectRef(obj metav1.Object) SourceRef {
	return SourceRef{Namespace: obj.GetNamespace(), Name: obj.GetName()}
}
