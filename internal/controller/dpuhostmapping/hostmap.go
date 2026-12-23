package dpuhostmapping

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"time"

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

func refKey(ref SourceRef) string { return ref.String() }

// resolveCache lists shared inputs once per run. Agents are indexed by their
// BMH label, BMH claims by DPUNode name, and firmware inventory by NIC serial.
type resolveCache struct {
	agents *unstructured.UnstructuredList
	byBMH  map[string][]unstructured.Unstructured
	claims map[string][]bmov1alpha1.BareMetalHost
	// nodeNamespaces maps a DPUNode name to its namespace, or to
	// ambiguousNamespace when the name appears in more than one namespace. An
	// annotation names only the DPUNode, so a name that is not unique cannot be
	// resolved safely.
	nodeNamespaces map[string]string
}

const ambiguousNamespace = "\x00"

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
			key := refKey(SourceRef{Namespace: agent.GetNamespace(), Name: agent.GetLabels()[agentBMHLabel]})
			c.byBMH[key] = append(c.byBMH[key], *agent)
		}
	}
	return c.byBMH[refKey(objectRef(bmh))], nil
}

// claimsForNode returns the BMHs whose explicit annotation names this
// DPUNode. The index only contains present, non-empty annotations.
func (c *resolveCache) claimsForNode(ctx context.Context, r *Reconciler, node string) ([]bmov1alpha1.BareMetalHost, error) {
	if c.claims == nil {
		c.claims = make(map[string][]bmov1alpha1.BareMetalHost)
	}
	if bmhs, ok := c.claims[node]; ok {
		return bmhs, nil
	}
	var bmhs bmov1alpha1.BareMetalHostList
	if err := r.List(ctx, &bmhs, client.MatchingFields{bmhDPUNodeIndexField: node}); err != nil {
		return nil, err
	}
	c.claims[node] = bmhs.Items
	return bmhs.Items, nil
}

// firmwareForSerial returns the HostFirmwareComponents whose NIC components
// include the observed serial.
func (c *resolveCache) firmwareForSerial(ctx context.Context, r *Reconciler, serial string) ([]bmov1alpha1.HostFirmwareComponents, error) {
	var hfcs bmov1alpha1.HostFirmwareComponentsList
	if err := r.List(ctx, &hfcs, client.MatchingFields{hfcNICSerialIndexField: serial}); err != nil {
		return nil, err
	}
	return hfcs.Items, nil
}

// resolveEntries resolves every card (DPUDevice) once, then adds a temporary
// row for each DPUNode whose hold or reboot request no card row shows. Entries
// with an empty Cluster have no tenant and are projected as unattributed rows.
func (r *Reconciler) resolveEntries(ctx context.Context) ([]HostMapEntry, error) {
	cache := &resolveCache{}
	var devices provisioningv1alpha1.DPUDeviceList
	if err := r.List(ctx, &devices); err != nil {
		return nil, err
	}
	var dpus provisioningv1alpha1.DPUList
	if err := r.List(ctx, &dpus); err != nil {
		return nil, err
	}
	var nodes provisioningv1alpha1.DPUNodeList
	if err := r.List(ctx, &nodes); err != nil {
		return nil, err
	}
	cache.nodeNamespaces = make(map[string]string, len(nodes.Items))
	for i := range nodes.Items {
		node := &nodes.Items[i]
		if namespace, seen := cache.nodeNamespaces[node.Name]; seen && namespace != node.Namespace {
			cache.nodeNamespaces[node.Name] = ambiguousNamespace
		} else if !seen {
			cache.nodeNamespaces[node.Name] = node.Namespace
		}
	}
	// The node-effect hold and the reboot request are read for every row, so a
	// broken mapping never hides them.
	var maintenances provisioningv1alpha1.DPUNodeMaintenanceList
	if err := r.List(ctx, &maintenances); err != nil {
		return nil, err
	}
	holds := holdIndex(maintenances.Items)
	members := membershipIndex(nodes.Items)
	installations := installationIndex(dpus.Items)
	dpusByNode := dpusByNodeIndex(dpus.Items)

	entries := make([]HostMapEntry, 0, len(devices.Items))
	for i := range devices.Items {
		device := &devices.Items[i]
		key := refKey(objectRef(device))
		entry, err := r.mapDevice(ctx, device, installations[key], members[key], cache)
		if err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	// A card row represents its DPUNode and the DPU selected for that card.
	// Temporary rows cover the DPUNodes and DPUs no card row shows.
	coveredNodes := make(map[string]struct{}, len(nodes.Items))
	representedDPUs := make(map[string]struct{}, len(entries))
	for i := range entries {
		if entries[i].DPUNode == nil {
			continue
		}
		coveredNodes[refKey(*entries[i].DPUNode)] = struct{}{}
		if entries[i].DPU != nil {
			representedDPUs[refKey(*entries[i].DPU)] = struct{}{}
		}
	}
	// HFC is per-card evidence. If cards that share a DPUNode resolve to
	// different servers, none of those matches is trustworthy.
	rejectInconsistentHosts(entries)
	// A request or a hold that needs a person must stay visible even when no
	// card row carries it: the DPUNode lists no existing device, or its device
	// is listed by another DPUNode too. Without a card serial it can only be
	// attributed through the explicit BMH association.
	for i := range nodes.Items {
		node := &nodes.Items[i]
		key := refKey(objectRef(node))
		nodeDPUList := dpusByNode[key]
		unrepresented := make([]*provisioningv1alpha1.DPU, 0, len(nodeDPUList))
		for _, dpu := range nodeDPUList {
			if _, ok := representedDPUs[refKey(objectRef(dpu))]; !ok {
				unrepresented = append(unrepresented, dpu)
			}
		}
		if len(nodeDPUList) > 0 && len(unrepresented) == 0 {
			// Every DPU's state is on a card row, and that row also carries
			// the node's hold and reboot signals.
			continue
		}
		if len(nodeDPUList) == 0 {
			if _, ok := coveredNodes[key]; ok {
				continue
			}
		}
		dpu := mostSevereDPU(unrepresented, holds[key])
		if len(unrepresented) == 0 && !IsLiveRequest(node) && !holdNeedsRow(HoldOf(holds[key], dpuCreationTime(dpu))) {
			continue
		}
		entry, err := r.mapNode(ctx, node, dpu, cache)
		if err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	for i := range entries {
		applyHold(&entries[i], holds)
	}
	return entries, nil
}

// rejectInconsistentHosts clears the attribution of cards that share one
// DPUNode but resolve to different BMHs through firmware inventory. A single
// matching card never establishes the identity of its siblings.
func rejectInconsistentHosts(entries []HostMapEntry) {
	type group struct {
		bmhs  map[string]struct{}
		index []int
	}
	groups := make(map[string]*group)
	for i := range entries {
		entry := &entries[i]
		if entry.DPUNode == nil {
			continue
		}
		key := refKey(*entry.DPUNode)
		g := groups[key]
		if g == nil {
			g = &group{bmhs: make(map[string]struct{})}
			groups[key] = g
		}
		g.index = append(g.index, i)
		if entry.BMH != nil {
			g.bmhs[refKey(*entry.BMH)] = struct{}{}
		}
	}
	for key, g := range groups {
		if len(g.bmhs) < 2 {
			continue
		}
		for _, i := range g.index {
			entry := &entries[i]
			if entry.BMH == nil {
				continue
			}
			entry.BMH = nil
			entry.Agent, entry.AgentMachine, entry.Machine = nil, nil, nil
			entry.Node, entry.Cluster = "", ""
			setEntryReason(entry, ReasonAmbiguous, fmt.Sprintf(
				"cards on DPUNode %s resolve to different BareMetalHosts", key))
		}
	}
}

// membershipIndex maps each card to the DPUNodes that list it in spec.dpus.
// A DPUNode and the devices it lists share a namespace.
func membershipIndex(nodes []provisioningv1alpha1.DPUNode) map[string][]*provisioningv1alpha1.DPUNode {
	members := make(map[string][]*provisioningv1alpha1.DPUNode, len(nodes))
	for i := range nodes {
		node := &nodes[i]
		listed := make(map[string]struct{}, len(node.Spec.DPUs))
		for _, device := range node.Spec.DPUs {
			key := refKey(SourceRef{Namespace: node.Namespace, Name: device.Name})
			if _, duplicate := listed[key]; duplicate {
				continue
			}
			listed[key] = struct{}{}
			members[key] = append(members[key], node)
		}
	}
	return members
}

// installationIndex maps each card to the DPU that references it through
// spec.dpuDeviceName. While more than one DPU references a card, for example a
// deleted DPU and its replacement, preferInstallation picks one independently
// of list order, so the phase, outdated state and hold timing do not flip
// between runs.
func installationIndex(dpus []provisioningv1alpha1.DPU) map[string]*provisioningv1alpha1.DPU {
	installations := make(map[string]*provisioningv1alpha1.DPU, len(dpus))
	for i := range dpus {
		dpu := &dpus[i]
		if dpu.Spec.DPUDeviceName == "" {
			continue
		}
		key := refKey(SourceRef{Namespace: dpu.Namespace, Name: dpu.Spec.DPUDeviceName})
		if current, ok := installations[key]; ok && !preferInstallation(dpu, current) {
			continue
		}
		installations[key] = dpu
	}
	return installations
}

// dpusByNodeIndex groups DPUs by namespace and spec.dpuNodeName.
func dpusByNodeIndex(dpus []provisioningv1alpha1.DPU) map[string][]*provisioningv1alpha1.DPU {
	byNode := make(map[string][]*provisioningv1alpha1.DPU, len(dpus))
	for i := range dpus {
		dpu := &dpus[i]
		if dpu.Spec.DPUNodeName == "" {
			continue
		}
		key := refKey(SourceRef{Namespace: dpu.Namespace, Name: dpu.Spec.DPUNodeName})
		byNode[key] = append(byNode[key], dpu)
	}
	return byNode
}

// dpuSeverity ranks the states a temporary row must not hide. A skipped hold
// means the host may not have been drained; a failed reboot and an outdated
// DPU follow. Ties use preferInstallation's order.
func dpuSeverity(dpu *provisioningv1alpha1.DPU, maintenance *provisioningv1alpha1.DPUNodeMaintenance) int {
	score := 0
	if HoldOf(maintenance, dpuCreationTime(dpu)) == HoldSkipped {
		score += 8
	}
	if dpu.Status.RebootStatus != nil && dpu.Status.RebootStatus.Phase == provisioningv1alpha1.RebootStatusFailed {
		score += 4
	}
	if dpu.Status.Outdated != nil {
		score += 2
	}
	if dpu.Status.Phase == provisioningv1alpha1.DPUError {
		score++
	}
	return score
}

func mostSevereDPU(dpus []*provisioningv1alpha1.DPU, maintenance *provisioningv1alpha1.DPUNodeMaintenance) *provisioningv1alpha1.DPU {
	var picked *provisioningv1alpha1.DPU
	best := -1
	for _, dpu := range dpus {
		score := dpuSeverity(dpu, maintenance)
		if picked == nil || score > best || (score == best && preferInstallation(dpu, picked)) {
			picked, best = dpu, score
		}
	}
	return picked
}

// preferInstallation reports whether candidate should replace current: a DPU
// not being deleted wins, then the newer creation time, then the smaller name.
func preferInstallation(candidate, current *provisioningv1alpha1.DPU) bool {
	if candidateLive, currentLive := candidate.DeletionTimestamp.IsZero(), current.DeletionTimestamp.IsZero(); candidateLive != currentLive {
		return candidateLive
	}
	if !candidate.CreationTimestamp.Equal(&current.CreationTimestamp) {
		return current.CreationTimestamp.Before(&candidate.CreationTimestamp)
	}
	return candidate.Name < current.Name
}

// holdNeedsRow reports a hold state that needs a person even when the DPUNode
// has no DPU object, so the node-<dpunode> row must exist to show it.
func holdNeedsRow(state HoldState) bool {
	return state == HoldArmed || state == HoldDeleting || state == HoldError || state == HoldSkipped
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
	if entry.DPUNode == nil {
		return
	}
	maintenance := holds[refKey(*entry.DPUNode)]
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
		entry.HoldOutlivesDPU = slices.ContainsFunc(
			maintenance.Spec.Requestor, func(requestor string) bool { return requestor != entry.DPU.Name })
	}
}

// mapDevice resolves one card. Its DPUNode, when exactly one lists it, gives
// the explicit association and the signals; its DPU, when one exists, gives
// the phase and the outdated state. Neither is needed to find the server from
// firmware inventory.
func (r *Reconciler) mapDevice(
	ctx context.Context,
	device *provisioningv1alpha1.DPUDevice,
	dpu *provisioningv1alpha1.DPU,
	listing []*provisioningv1alpha1.DPUNode,
	cache *resolveCache,
) (HostMapEntry, error) {
	ref := objectRef(device)
	entry := HostMapEntry{
		Device:    &ref,
		DeviceUID: device.UID,
		DPUMode:   string(device.Status.DPUMode),
		Serial:    device.Spec.SerialNumber,
	}
	observed := observedSerial(device)
	if observed != "" {
		entry.Serial = observed
	}
	if dpu != nil {
		applyInstallation(&entry, dpu)
	}
	var node *provisioningv1alpha1.DPUNode
	if len(listing) == 1 {
		node = listing[0]
		applyNode(&entry, node)
	}
	if err := r.resolveDeviceLink(ctx, &entry, device, observed, listing, cache); err != nil {
		return HostMapEntry{}, err
	}
	finishEntry(&entry, node)
	return entry, nil
}

// mapNode builds the temporary row of a DPUNode no card row covers. Only a
// unique explicit BMH association can attribute it; firmware inventory is
// never used for a row without a card.
func (r *Reconciler) mapNode(ctx context.Context, node *provisioningv1alpha1.DPUNode, dpu *provisioningv1alpha1.DPU, cache *resolveCache) (HostMapEntry, error) {
	entry := HostMapEntry{}
	applyNode(&entry, node)
	if dpu != nil {
		applyInstallation(&entry, dpu)
	}
	claim, err := r.claimForNode(ctx, node, cache)
	if err != nil {
		return HostMapEntry{}, err
	}
	switch claim.state {
	case claimNone:
		setEntryReason(&entry, ReasonUnmapped, "no BareMetalHost explicitly names this DPUNode")
	case claimUnique:
		if err := r.linkForBMH(ctx, &entry, claim.bmh, cache); err != nil {
			return HostMapEntry{}, err
		}
	case claimAmbiguous:
		setEntryReason(&entry, ReasonAmbiguous, claim.detail)
	}
	finishEntry(&entry, node)
	return entry, nil
}

func applyInstallation(entry *HostMapEntry, dpu *provisioningv1alpha1.DPU) {
	ref := objectRef(dpu)
	entry.DPU = &ref
	entry.DPUPhase = string(dpu.Status.Phase)
	if reboot := dpu.Status.RebootStatus; reboot != nil && reboot.Phase == provisioningv1alpha1.RebootStatusFailed {
		entry.RebootFailureReason = reboot.Reason
		if entry.RebootFailureReason == "" {
			entry.RebootFailureReason = "RebootFailed"
		}
	}
	entry.DPUCreated = dpuCreationTime(dpu)
	entry.Outdated = dpu.Status.Outdated
}

func dpuCreationTime(dpu *provisioningv1alpha1.DPU) *metav1.Time {
	if dpu == nil || dpu.CreationTimestamp.IsZero() {
		return nil
	}
	return &dpu.CreationTimestamp
}

func applyNode(entry *HostMapEntry, node *provisioningv1alpha1.DPUNode) {
	ref := objectRef(node)
	entry.DPUNode, entry.DPUNodeUID = &ref, node.UID
}

// observedSerial is the serial DPF read from the card, normalized. The spec
// serial is what someone expected, not evidence.
func observedSerial(device *provisioningv1alpha1.DPUDevice) string {
	if device.Status.SerialNumber == nil {
		return ""
	}
	return hostmapping.NormalizeSerial(*device.Status.SerialNumber)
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

type claimState int

const (
	claimNone claimState = iota
	claimUnique
	claimAmbiguous
)

type nodeClaim struct {
	state  claimState
	bmh    *bmov1alpha1.BareMetalHost
	detail string
}

// claimForNode resolves the explicit BMH association for one DPUNode. A
// deleted BMH is not a claim; a present annotation on a live BMH is, and a
// second live claimant makes the node ambiguous. A DPUNode name that exists
// in more than one namespace is also ambiguous: the annotation carries no
// namespace, so it cannot identify which node was meant.
func (r *Reconciler) claimForNode(ctx context.Context, node *provisioningv1alpha1.DPUNode, cache *resolveCache) (nodeClaim, error) {
	if namespace, seen := cache.nodeNamespaces[node.Name]; seen && namespace == ambiguousNamespace {
		return nodeClaim{
			state:  claimAmbiguous,
			detail: fmt.Sprintf("DPUNode name %s exists in more than one namespace", node.Name),
		}, nil
	}
	bmhs, err := cache.claimsForNode(ctx, r, node.Name)
	if err != nil {
		return nodeClaim{}, err
	}
	var matches []*bmov1alpha1.BareMetalHost
	for i := range bmhs {
		bmh := &bmhs[i]
		if !bmh.DeletionTimestamp.IsZero() {
			continue
		}
		name, present := hostmapping.DPUNodeClaim(bmh.Annotations)
		if !present || name != node.Name {
			continue
		}
		matches = append(matches, bmh)
	}
	switch len(matches) {
	case 0:
		return nodeClaim{state: claimNone}, nil
	case 1:
		return nodeClaim{state: claimUnique, bmh: matches[0]}, nil
	default:
		return nodeClaim{
			state:  claimAmbiguous,
			detail: fmt.Sprintf("more than one BareMetalHost explicitly names DPUNode %s", node.Name),
		}, nil
	}
}

// resolveDeviceLink starts with the explicit BMH association of the card's
// DPUNode. A unique claim covers every card the node lists, even before DPF
// observes a serial. A missing claim falls back to exact firmware serial
// matching. Multi-node membership and duplicate claims are ambiguous and
// never fall back to firmware.
func (r *Reconciler) resolveDeviceLink(
	ctx context.Context,
	entry *HostMapEntry,
	device *provisioningv1alpha1.DPUDevice,
	serial string,
	listing []*provisioningv1alpha1.DPUNode,
	cache *resolveCache,
) error {
	if len(listing) > 1 {
		setEntryReason(entry, ReasonAmbiguous, fmt.Sprintf("%d DPUNodes list this card", len(listing)))
		return nil
	}
	if len(listing) == 1 {
		claim, err := r.claimForNode(ctx, listing[0], cache)
		if err != nil {
			return err
		}
		switch claim.state {
		case claimUnique:
			return r.linkForBMH(ctx, entry, claim.bmh, cache)
		case claimAmbiguous:
			setEntryReason(entry, ReasonAmbiguous, claim.detail)
			return nil
		}
	}
	if serial == "" || !meta.IsStatusConditionTrue(device.Status.Conditions, string(provisioningv1alpha1.ConditionDpuDeviceReady)) {
		setEntryReason(entry, ReasonUnmapped, "waiting for the DPUDevice to be Ready with an observed serial")
		return nil
	}
	return r.lookupHost(ctx, entry, serial, cache)
}

// linkForBMH resolves BMH -> Agent -> tenant -> AgentMachine -> Machine ->
// Node into entry. It is the only path after an explicit association and the
// final step of the firmware fallback.
func (r *Reconciler) linkForBMH(ctx context.Context, entry *HostMapEntry, bmh *bmov1alpha1.BareMetalHost, cache *resolveCache) error {
	ref := objectRef(bmh)
	entry.BMH = &ref
	matches, err := cache.agentsForBMH(ctx, r, bmh)
	if err != nil {
		return err
	}
	switch len(matches) {
	case 0:
		setEntryReason(entry, ReasonAgentMissing, "no Agent is linked to the BareMetalHost")
		return nil
	case 1:
		return r.bindAgent(ctx, entry, &matches[0])
	default:
		setEntryReason(entry, ReasonAmbiguous, "more than one Agent is linked to the BareMetalHost")
		return nil
	}
}

// bindAgent attributes a resolved Agent: tenant first, then the machine chain.
func (r *Reconciler) bindAgent(ctx context.Context, entry *HostMapEntry, agent *unstructured.Unstructured) error {
	agentRef := objectRef(agent)
	entry.Agent, entry.AgentMachine, entry.Machine = &agentRef, nil, nil
	entry.Node = ""
	// The namespace is not checked. On HyperShift the Agent lives in
	// HostedCluster.spec.platform.agent.agentNamespace, often a shared hardware
	// namespace, while cluster-api-provider-agent copies the ClusterDeployment
	// reference from the AgentCluster in the hosted control-plane namespace.
	entry.Cluster = nestedString(agent.Object, "spec", "clusterDeploymentName", "name")
	if entry.Cluster == "" {
		setEntryReason(entry, ReasonAgentUnbound, "Agent is not bound to a cluster")
		return nil
	}
	return r.bindMachine(ctx, entry, agent)
}

// bindMachine follows Agent -> AgentMachine -> Machine and verifies every
// back-reference, including the owner UID, before trusting the node name.
func (r *Reconciler) bindMachine(ctx context.Context, entry *HostMapEntry, agent *unstructured.Unstructured) error {
	name := agent.GetLabels()[agentMachineRefLabel]
	namespace := agent.GetAnnotations()[agentMachineRefNamespaceAnnotation]
	if name == "" || namespace == "" {
		setEntryReason(entry, ReasonInvalid, "Agent has no agentMachineRef")
		return nil
	}

	agentMachine := newUnstructured(r.AgentMachineGVK)
	if err := r.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, agentMachine); err != nil {
		if apierrors.IsNotFound(err) {
			setEntryReason(entry, ReasonInvalid, fmt.Sprintf("AgentMachine %s/%s not found", namespace, name))
			return nil
		}
		return err
	}
	agentRefName := nestedString(agentMachine.Object, "status", "agentRef", "name")
	agentRefNamespace := nestedString(agentMachine.Object, "status", "agentRef", "namespace")
	if agentRefName != agent.GetName() || (agentRefNamespace != "" && agentRefNamespace != agent.GetNamespace()) {
		setEntryReason(entry, ReasonInvalid, "AgentMachine does not point back to the Agent")
		return nil
	}

	machineName, machineUID := "", types.UID("")
	for _, owner := range agentMachine.GetOwnerReferences() {
		if owner.Kind != "Machine" {
			continue
		}
		gv, err := schema.ParseGroupVersion(owner.APIVersion)
		if err != nil || gv.Group != r.MachineGVK.Group {
			continue
		}
		machineName, machineUID = owner.Name, owner.UID
		break
	}
	if machineName == "" {
		setEntryReason(entry, ReasonInvalid, "AgentMachine has no owning Machine")
		return nil
	}

	machine := newUnstructured(r.MachineGVK)
	if err := r.Get(ctx, types.NamespacedName{Namespace: namespace, Name: machineName}, machine); err != nil {
		if apierrors.IsNotFound(err) {
			setEntryReason(entry, ReasonInvalid, fmt.Sprintf("Machine %s/%s not found", namespace, machineName))
			return nil
		}
		return err
	}
	if machineUID != "" && machine.GetUID() != machineUID {
		setEntryReason(entry, ReasonInvalid, "the Machine owner UID does not match")
		return nil
	}
	agentMachineRef, machineRef := objectRef(agentMachine), objectRef(machine)
	entry.AgentMachine, entry.Machine = &agentMachineRef, &machineRef
	entry.Node = nestedString(machine.Object, "status", "nodeRef", "name")
	return nil
}

// setEntryReason records a row state. An empty reason means healthy until
// finishEntry turns it into Synced.
func setEntryReason(entry *HostMapEntry, reason, detail string) {
	entry.Reason, entry.Detail = reason, detail
}

// lookupHost resolves an observed card serial through HostFirmwareComponents
// to a BMH, then the Agent chain. Only an exact normalized NIC serial match
// counts; HFC cannot distinguish a serial from an Ironic resource ID.
func (r *Reconciler) lookupHost(ctx context.Context, entry *HostMapEntry, serial string, cache *resolveCache) error {
	if r.FirmwareGVK.Empty() {
		setEntryReason(entry, ReasonUnmapped, "the HostFirmwareComponents API is not installed")
		return nil
	}
	hfcs, err := cache.firmwareForSerial(ctx, r, serial)
	if err != nil {
		return err
	}
	var matches []*bmov1alpha1.BareMetalHost
	for i := range hfcs {
		hfc := &hfcs[i]
		if !hfc.DeletionTimestamp.IsZero() {
			continue
		}
		bmh := &bmov1alpha1.BareMetalHost{}
		if err := r.Get(ctx, types.NamespacedName{Namespace: hfc.Namespace, Name: hfc.Name}, bmh); err != nil {
			if apierrors.IsNotFound(err) {
				continue
			}
			return err
		}
		if !bmh.DeletionTimestamp.IsZero() {
			continue
		}
		if _, present := hostmapping.DPUNodeClaim(bmh.Annotations); present {
			// An explicit association, valid or not, is never bypassed by
			// firmware inventory.
			continue
		}
		if !hfcOwnedByBMH(hfc, bmh) {
			// The inventory belongs to a previous BMH with the same name.
			continue
		}
		if !hostmapping.HasNICSerial(hfc.Status.Components, serial) {
			// The index can be stale; verify the exact match.
			continue
		}
		matches = append(matches, bmh)
	}
	switch len(matches) {
	case 0:
		setEntryReason(entry, ReasonUnmapped, "no BareMetalHost firmware inventory lists this serial")
		return nil
	case 1:
		return r.linkForBMH(ctx, entry, matches[0], cache)
	default:
		setEntryReason(entry, ReasonAmbiguous, "more than one BareMetalHost firmware inventory lists this serial")
		return nil
	}
}

// hfcOwnedByBMH reports whether hfc names this BMH as an owner. BMO creates
// HostFirmwareComponents with controllerutil.SetOwnerReference, which leaves
// ownerReferences[].controller unset, so metav1.IsControlledBy rejects every
// real object. Match the BMH group, kind, name and current UID instead; a
// stale UID belongs to a previous BMH with the same name.
func hfcOwnedByBMH(hfc *bmov1alpha1.HostFirmwareComponents, bmh *bmov1alpha1.BareMetalHost) bool {
	for _, ref := range hfc.OwnerReferences {
		if ref.Name != bmh.Name || ref.UID != bmh.UID || ref.Kind != bmhGVK.Kind {
			continue
		}
		gv, err := schema.ParseGroupVersion(ref.APIVersion)
		if err != nil || gv.Group != bmhGVK.Group {
			continue
		}
		return true
	}
	return false
}

func objectRef(obj client.Object) SourceRef {
	return client.ObjectKeyFromObject(obj)
}

const (
	// Mapping states, exposed as the Mapped condition reason. mappedCondition
	// derives the condition status from the reason.
	ReasonSynced       = "Synced"
	ReasonUnmapped     = "Unmapped"
	ReasonAmbiguous    = "Ambiguous"
	ReasonAgentMissing = "AgentMissing"
	ReasonAgentUnbound = "AgentUnbound"
	ReasonInvalid      = "Invalid"
	ReasonNodeJoining  = "NodeJoining"
)

// SourceRef names a namespaced object the resolver selected.
type SourceRef = types.NamespacedName

// HostMapEntry is one resolved row. The projector turns it into a
// DPUHostMapping: Reason becomes the Mapped condition reason (and decides its
// status), and RebootRequired/Since the RebootRequired condition.
type HostMapEntry struct {
	// Device is the card. It is nil only on a temporary DPUNode row.
	Device    *SourceRef
	DeviceUID types.UID
	// DPUMode is the card mode DPF reports.
	DPUMode string
	// DPU is the installation that references the card; nil when there is
	// none.
	DPU *SourceRef
	// DPUNode is the one DPUNode whose holds and requests apply to the row;
	// nil when no DPUNode, or more than one, lists the card.
	DPUNode    *SourceRef
	DPUNodeUID types.UID
	Serial     string
	BMH        *SourceRef
	Agent      *SourceRef
	// AgentMachine and Machine are the tenant-side provisioning objects.
	AgentMachine *SourceRef
	Machine      *SourceRef
	Node         string
	// DPUPhase is DPF's phase for the DPU; empty when the card has no DPU.
	DPUPhase string
	// DPUCreated is the DPU's creation time; nil when the card has no DPU. It
	// tells a DPU that DPF held from one created after the node effect was
	// already applied.
	DPUCreated *metav1.Time
	// Cluster is the tenant; empty for an unattributed row.
	Cluster string
	// Reason is the mapping state.
	Reason string
	// Detail explains Reason in words.
	Detail string
	// RebootFailureReason is empty unless DPF reports a failed reboot.
	RebootFailureReason string
	RebootRequired      bool
	// Since is DPF's own request time, when DPF records one.
	Since *metav1.Time
	// Hold is the node-effect hold state on the row's DPUNode. It is
	// independent of the mapping: a held DPU with a broken mapping still
	// reports the hold.
	Hold HoldState
	// HoldRef names the DPUNodeMaintenance the hold was read from.
	HoldRef *SourceRef
	// HoldValue is the raw hold annotation, kept for the HoldError message.
	HoldValue string
	// HoldOutlivesDPU reports that the hold object outlives this DPU: its node
	// effect is already applied and another requestor keeps it. Deleting the
	// DPU then lets its replacement skip the hold.
	HoldOutlivesDPU bool
	// Outdated reports that the DPU is overdue for reprovisioning.
	Outdated *provisioningv1alpha1.DPUOutdated
}

func entryHostName(entry *HostMapEntry) string {
	if entry.BMH == nil {
		return ""
	}
	return entry.BMH.Name
}

const (
	// NodeEffectHoldAnnotation arms and releases the node-effect hold on a
	// DPUNodeMaintenance. DPF writes "true" when the annotation is absent and
	// then waits until strconv.ParseBool reads false. A value that is already
	// false when DPF first looks is never overwritten, so a pre-set false
	// bypasses the hold; an unparsable value stops DPF with an error.
	NodeEffectHoldAnnotation = "provisioning.dpu.nvidia.com/wait-for-external-nodeeffect"
	// HoldSuffix names the DPUNodeMaintenance DPF creates for the node-effect
	// hold: <dpuNode>-hold.
	HoldSuffix = "-hold"

	// conditionNodeEffectApplied is the DPUNodeMaintenance condition DPF sets
	// once the node effect is applied. From then on DPF returns before reading
	// the hold annotation.
	conditionNodeEffectApplied = string(provisioningv1alpha1.ConditionNodeEffectApplied)

	// skipSlack absorbs clock skew and second-granularity timestamps when the
	// DPU creation time is compared with the applied time.
	skipSlack = 5 * time.Second
)

// HoldState is the node-effect hold DPF has on one DPUNode, as DPF itself
// evaluates it.
type HoldState string

const (
	// HoldNone: no DPUNodeMaintenance for the hold exists.
	HoldNone HoldState = ""
	// HoldPending: DPF created the object but has not armed the hold yet.
	HoldPending HoldState = "Pending"
	// HoldArmed: the DPU is stopped before any disruptive step.
	HoldArmed HoldState = "Armed"
	// HoldReleased: the hold is released or the node effect is already applied;
	// DPF may still be working.
	HoldReleased HoldState = "Released"
	// HoldDeleting: the object is being deleted. That does not release the
	// hold: while requestors remain DPF parks the DPU.
	HoldDeleting HoldState = "Deleting"
	// HoldSkipped: the node effect was applied before this DPU existed, so DPF
	// never held it.
	HoldSkipped HoldState = "Skipped"
	// HoldError: the annotation value cannot be parsed and DPF stops with an
	// error.
	HoldError HoldState = "Error"
)

// HoldOf evaluates the hold the way DPF does. dpuCreated is the creation time
// of the row's DPU, or nil when the row has no DPU object.
func HoldOf(maintenance *provisioningv1alpha1.DPUNodeMaintenance, dpuCreated *metav1.Time) HoldState {
	if maintenance == nil {
		return HoldNone
	}
	// The applied condition wins: from then on DPF ignores the hold, so a
	// deletion started afterwards finishes on its own at Node Effect Removal
	// and is not a stuck object.
	if applied, ok := NodeEffectAppliedAt(maintenance); ok {
		if dpuCreated != nil && !applied.IsZero() && dpuCreated.After(applied.Add(skipSlack)) {
			return HoldSkipped
		}
		return HoldReleased
	}
	if !maintenance.DeletionTimestamp.IsZero() {
		return HoldDeleting
	}
	value, ok := maintenance.Annotations[NodeEffectHoldAnnotation]
	if !ok {
		return HoldPending
	}
	hold, err := strconv.ParseBool(value)
	switch {
	case err != nil:
		return HoldError
	case hold:
		return HoldArmed
	default:
		return HoldReleased
	}
}

// NodeEffectAppliedAt reports whether DPF has applied the node effect of this
// DPUNodeMaintenance and when the condition last changed.
func NodeEffectAppliedAt(maintenance *provisioningv1alpha1.DPUNodeMaintenance) (metav1.Time, bool) {
	if maintenance == nil {
		return metav1.Time{}, false
	}
	condition := meta.FindStatusCondition(maintenance.Status.Conditions, conditionNodeEffectApplied)
	if condition == nil || condition.Status != metav1.ConditionTrue {
		return metav1.Time{}, false
	}
	return condition.LastTransitionTime, true
}

// HoldMaintenanceName is the DPUNodeMaintenance DPF creates for the hold.
func HoldMaintenanceName(dpuNode string) string {
	return dpuNode + HoldSuffix
}

// ReasonWaitForExternalReboot is the DPUNode RebootInProgress=True reason DPF
// sets while it waits for an external reboot. The pinned DPF sets it together
// with the DPUNode annotation; its LastTransitionTime is DPF's request time.
const ReasonWaitForExternalReboot = "WaitForExternalReboot"

// IsLiveRequest reports whether a DPUNode currently asks for an external host
// reboot. DPF signals this with the external method plus the annotation on the
// DPUNode; the documented recovery flow is a manual power cycle followed by
// removing that annotation. DPF also sets RebootInProgress=True with reason
// WaitForExternalReboot, but the annotation is what the recovery flow removes,
// so it alone decides.
func IsLiveRequest(node *provisioningv1alpha1.DPUNode) bool {
	if node == nil || !node.DeletionTimestamp.IsZero() {
		return false
	}
	if node.Spec.NodeRebootMethod == nil || node.Spec.NodeRebootMethod.External == nil {
		return false
	}
	_, ok := node.Annotations[provisioningv1alpha1.DPUNodeExternalRebootRequiredAnnotation]
	return ok
}
