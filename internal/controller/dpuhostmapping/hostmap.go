package dpuhostmapping

import (
	"context"
	"fmt"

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

func refKey(ref SourceRef) string { return ref.Namespace + "/" + ref.Name }

// resolveCache lists shared inputs once per run. Agents are indexed by their
// BMH label, BMH claims by DPUNode name, and firmware inventory by NIC serial.
type resolveCache struct {
	agents   *unstructured.UnstructuredList
	byBMH    map[string][]unstructured.Unstructured
	claims   map[string][]bmov1alpha1.BareMetalHost
	firmware map[string][]bmov1alpha1.HostFirmwareComponents
	// nodeNamespaces records every namespace a DPUNode name appears in. An
	// annotation names only the DPUNode, so a name that is not unique cannot
	// be resolved safely.
	nodeNamespaces map[string]map[string]struct{}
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
	if c.firmware == nil {
		c.firmware = make(map[string][]bmov1alpha1.HostFirmwareComponents)
	}
	if hfcs, ok := c.firmware[serial]; ok {
		return hfcs, nil
	}
	var hfcs bmov1alpha1.HostFirmwareComponentsList
	if err := r.List(ctx, &hfcs, client.MatchingFields{hfcNICSerialIndexField: serial}); err != nil {
		return nil, err
	}
	c.firmware[serial] = hfcs.Items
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
	cache.nodeNamespaces = make(map[string]map[string]struct{}, len(nodes.Items))
	for i := range nodes.Items {
		name := nodes.Items[i].Name
		if cache.nodeNamespaces[name] == nil {
			cache.nodeNamespaces[name] = make(map[string]struct{})
		}
		cache.nodeNamespaces[name][nodes.Items[i].Namespace] = struct{}{}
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
	deviceExists := make(map[string]struct{}, len(devices.Items))
	for i := range devices.Items {
		deviceExists[refKey(objectRef(&devices.Items[i]))] = struct{}{}
	}

	entries := make([]HostMapEntry, 0, len(devices.Items))
	// covered holds the DPUNodes whose signals a card row already shows.
	covered := make(map[string]struct{}, len(nodes.Items))
	for i := range devices.Items {
		device := &devices.Items[i]
		key := refKey(objectRef(device))
		listing := members[key]
		if len(listing) == 1 {
			covered[refKey(objectRef(listing[0]))] = struct{}{}
		}
		entry, err := r.mapDevice(ctx, device, installations[key], listing, cache)
		if err != nil {
			return nil, err
		}
		entries = append(entries, entry)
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
		unrepresented := unrepresentedDPUs(nodeDPUList, deviceExists, members, installations)
		if len(nodeDPUList) > 0 && len(unrepresented) == 0 {
			// Every DPU's state is on a card row, and that row also carries
			// the node's hold and reboot signals.
			continue
		}
		if len(nodeDPUList) == 0 {
			if _, ok := covered[key]; ok {
				continue
			}
		}
		dpu := mostSevereDPU(unrepresented, holds[key])
		var dpuCreated *metav1.Time
		if dpu != nil && !dpu.CreationTimestamp.IsZero() {
			dpuCreated = &dpu.CreationTimestamp
		}
		if len(unrepresented) == 0 && !IsLiveRequest(node) && !holdNeedsRow(HoldOf(holds[key], dpuCreated)) {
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
			entry.BMH, entry.Host = nil, ""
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

// dpuRepresentedOnCard reports whether a card row shows this DPU's state: the
// DPUDevice exists, only this DPUNode lists it, and the card row selected this
// DPU rather than another DPU for the same device.
func dpuRepresentedOnCard(
	dpu *provisioningv1alpha1.DPU,
	deviceExists map[string]struct{},
	members map[string][]*provisioningv1alpha1.DPUNode,
	installations map[string]*provisioningv1alpha1.DPU,
) bool {
	deviceKey := refKey(SourceRef{Namespace: dpu.Namespace, Name: dpu.Spec.DPUDeviceName})
	if _, ok := deviceExists[deviceKey]; !ok {
		return false
	}
	listing := members[deviceKey]
	if len(listing) != 1 {
		return false
	}
	nodeKey := refKey(SourceRef{Namespace: dpu.Namespace, Name: dpu.Spec.DPUNodeName})
	if refKey(objectRef(listing[0])) != nodeKey {
		return false
	}
	selected := installations[deviceKey]
	return selected != nil && refKey(objectRef(selected)) == refKey(objectRef(dpu))
}

// unrepresentedDPUs returns the DPUs of a node whose state no card row shows.
func unrepresentedDPUs(
	dpus []*provisioningv1alpha1.DPU,
	deviceExists map[string]struct{},
	members map[string][]*provisioningv1alpha1.DPUNode,
	installations map[string]*provisioningv1alpha1.DPU,
) []*provisioningv1alpha1.DPU {
	var out []*provisioningv1alpha1.DPU
	for _, dpu := range dpus {
		if !dpuRepresentedOnCard(dpu, deviceExists, members, installations) {
			out = append(out, dpu)
		}
	}
	return out
}

// dpuSeverity ranks the states a temporary row must not hide. A skipped hold
// means the host may not have been drained; a failed reboot and an outdated
// DPU follow. Ties use preferInstallation's order.
func dpuSeverity(dpu *provisioningv1alpha1.DPU, maintenance *provisioningv1alpha1.DPUNodeMaintenance) int {
	score := 0
	var created *metav1.Time
	if !dpu.CreationTimestamp.IsZero() {
		created = &dpu.CreationTimestamp
	}
	if HoldOf(maintenance, created) == HoldSkipped {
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
		for _, requestor := range maintenance.Spec.Requestor {
			if requestor != entry.DPU.Name {
				entry.HoldOutlivesDPU = true
				break
			}
		}
	}
}

// hostLink is the effective mapping for one card: the objects that were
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
	link, err := r.resolveDeviceLink(ctx, device, observed, listing, cache)
	if err != nil {
		return HostMapEntry{}, err
	}
	applyLink(&entry, link)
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
	link := hostLink{
		reason: ReasonUnmapped,
		detail: "no BareMetalHost explicitly names this DPUNode",
	}
	switch claim.state {
	case claimUnique:
		link, err = r.linkForBMH(ctx, claim.bmh, cache)
		if err != nil {
			return HostMapEntry{}, err
		}
	case claimAmbiguous:
		detail := claim.detail
		if detail == "" {
			detail = fmt.Sprintf("more than one BareMetalHost explicitly names DPUNode %s", node.Name)
		}
		link = hostLink{reason: ReasonAmbiguous, detail: detail}
	}
	applyLink(&entry, link)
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
	if len(cache.nodeNamespaces[node.Name]) > 1 {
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
	device *provisioningv1alpha1.DPUDevice,
	serial string,
	listing []*provisioningv1alpha1.DPUNode,
	cache *resolveCache,
) (hostLink, error) {
	if len(listing) > 1 {
		return hostLink{reason: ReasonAmbiguous, detail: fmt.Sprintf(
			"%d DPUNodes list this card", len(listing))}, nil
	}
	if len(listing) == 1 {
		claim, err := r.claimForNode(ctx, listing[0], cache)
		if err != nil {
			return hostLink{}, err
		}
		switch claim.state {
		case claimUnique:
			return r.linkForBMH(ctx, claim.bmh, cache)
		case claimAmbiguous:
			detail := claim.detail
			if detail == "" {
				detail = fmt.Sprintf("more than one BareMetalHost explicitly names DPUNode %s", listing[0].Name)
			}
			return hostLink{reason: ReasonAmbiguous, detail: detail}, nil
		}
	}
	if serial == "" || !meta.IsStatusConditionTrue(device.Status.Conditions, string(provisioningv1alpha1.ConditionDpuDeviceReady)) {
		return hostLink{reason: ReasonUnmapped, detail: "waiting for the DPUDevice to be Ready with an observed serial"}, nil
	}
	return r.lookupHost(ctx, serial, cache)
}

// linkForBMH resolves BMH -> Agent -> tenant -> AgentMachine -> Machine ->
// Node. It is the only path after an explicit association.
func (r *Reconciler) linkForBMH(ctx context.Context, bmh *bmov1alpha1.BareMetalHost, cache *resolveCache) (hostLink, error) {
	out := hostLink{bmh: bmh}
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

// lookupHost resolves an observed card serial through HostFirmwareComponents
// to a BMH, then the Agent chain. Only an exact normalized NIC serial match
// counts; HFC cannot distinguish a serial from an Ironic resource ID.
func (r *Reconciler) lookupHost(ctx context.Context, serial string, cache *resolveCache) (hostLink, error) {
	var out hostLink
	bmh, reason, detail, err := r.bmhForSerial(ctx, serial, cache)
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

// bmhForSerial matches the observed serial against HFC NIC components. Only a
// live, unannotated BMH with a matching owner UID is evidence. A serial on
// more than one host is never resolved by preference.
func (r *Reconciler) bmhForSerial(ctx context.Context, serial string, cache *resolveCache) (*bmov1alpha1.BareMetalHost, string, string, error) {
	if r.FirmwareGVK.Empty() {
		return nil, ReasonUnmapped, "the HostFirmwareComponents API is not installed", nil
	}
	hfcs, err := cache.firmwareForSerial(ctx, r, serial)
	if err != nil {
		return nil, "", "", err
	}
	var matches []*bmov1alpha1.BareMetalHost
	seen := make(map[types.UID]struct{}, len(hfcs))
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
			return nil, "", "", err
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
		if _, duplicate := seen[bmh.UID]; duplicate {
			continue
		}
		seen[bmh.UID] = struct{}{}
		matches = append(matches, bmh)
	}
	switch len(matches) {
	case 0:
		return nil, ReasonUnmapped, "no BareMetalHost firmware inventory lists this serial", nil
	case 1:
		return matches[0], "", "", nil
	default:
		return nil, ReasonAmbiguous, "more than one BareMetalHost firmware inventory lists this serial", nil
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
