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
// BMH label, so resolving N cards does not scan the Agent list N times.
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
	// The node-effect hold and the reboot request are read for every row, so a
	// broken mapping never hides them.
	var maintenances provisioningv1alpha1.DPUNodeMaintenanceList
	if err := r.List(ctx, &maintenances); err != nil {
		return nil, err
	}
	holds := holdIndex(maintenances.Items)
	members := membershipIndex(nodes.Items)
	installations := installationIndex(dpus.Items)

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
	// A request or a hold that needs a person must stay visible even when no
	// card row carries it: the DPUNode lists no existing device, or its device
	// is listed by another DPUNode too. Without a card serial it can only be
	// attributed through the manual Agent annotation.
	for i := range nodes.Items {
		node := &nodes.Items[i]
		key := refKey(objectRef(node))
		if _, ok := covered[key]; ok {
			continue
		}
		if !IsLiveRequest(node) && !holdNeedsRow(HoldOf(holds[key], nil)) {
			continue
		}
		entry, err := r.mapNode(ctx, node, cache)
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
// the override and the signals; its DPU, when one exists, gives the phase and
// the outdated state. Neither is needed to find the server from the serial.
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

// mapNode builds the temporary row of a DPUNode no card row covers. Only the
// manual Agent annotation can attribute it.
func (r *Reconciler) mapNode(ctx context.Context, node *provisioningv1alpha1.DPUNode, cache *resolveCache) (HostMapEntry, error) {
	entry := HostMapEntry{}
	applyNode(&entry, node)
	link := hostLink{
		reason: ReasonUnmapped,
		detail: "no card mapping exists for this DPUNode; only the " + AgentAnnotation + " override can identify the worker",
	}
	if value, present := node.Annotations[AgentAnnotation]; present {
		var err error
		if link, err = r.lookupManualAgent(ctx, value); err != nil {
			return HostMapEntry{}, err
		}
	}
	applyLink(&entry, link)
	finishEntry(&entry, node)
	return entry, nil
}

func applyInstallation(entry *HostMapEntry, dpu *provisioningv1alpha1.DPU) {
	ref := objectRef(dpu)
	entry.DPU = &ref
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

// resolveDeviceLink starts at the Agent named by the card's DPUNode when that
// DPUNode carries the override. Only its absence enables automatic discovery,
// which waits for the device to be Ready with an observed serial. An override
// on a card listed by more than one DPUNode is not applied and does not fall
// back to the serial.
func (r *Reconciler) resolveDeviceLink(
	ctx context.Context,
	device *provisioningv1alpha1.DPUDevice,
	serial string,
	listing []*provisioningv1alpha1.DPUNode,
	cache *resolveCache,
) (hostLink, error) {
	for _, node := range listing {
		value, present := node.Annotations[AgentAnnotation]
		if !present {
			continue
		}
		if len(listing) > 1 {
			return hostLink{reason: ReasonInvalid, detail: fmt.Sprintf(
				"%s on DPUNode %s cannot be applied: %d DPUNodes list this card", AgentAnnotation, node.Name, len(listing))}, nil
		}
		return r.lookupManualAgent(ctx, value)
	}
	if serial == "" || !meta.IsStatusConditionTrue(device.Status.Conditions, string(provisioningv1alpha1.ConditionDpuDeviceReady)) {
		return hostLink{reason: ReasonUnmapped, detail: "waiting for the DPUDevice to be Ready with an observed serial"}, nil
	}
	return r.lookupHost(ctx, serial, cache)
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

// lookupHost resolves card serial -> BMH -> Agent -> tenant -> AgentMachine ->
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
	if err := r.List(ctx, &bmhs, client.MatchingFields{bmhSerialIndexField: serial}); err != nil {
		return nil, "", "", err
	}
	// A serial in more than one host inventory is never resolved by
	// preference. An unreported card move and a stale inventory look the same
	// from the outside, and guessing can name the wrong tenant and the wrong
	// Node to drain. A refresh on both hosts clears it.
	switch len(bmhs.Items) {
	case 0:
		return nil, ReasonUnmapped, "no BareMetalHost hardware inventory lists this serial", nil
	case 1:
		return &bmhs.Items[0], "", "", nil
	default:
		return nil, ReasonAmbiguous, "more than one BareMetalHost hardware inventory lists this serial", nil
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
