package hostreboot

import (
	"context"
	"fmt"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	provisioningv1alpha1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/hostmapping"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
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

// buildHostMap resolves every DPU that belongs to clusterName.
func (r *Reconciler) buildHostMap(ctx context.Context, clusterName string) (HostMap, error) {
	var dpus provisioningv1alpha1.DPUList
	if err := r.List(ctx, &dpus); err != nil {
		return HostMap{}, err
	}
	var nodes provisioningv1alpha1.DPUNodeList
	if err := r.List(ctx, &nodes); err != nil {
		return HostMap{}, err
	}
	nodeByName := make(map[string]*provisioningv1alpha1.DPUNode, len(nodes.Items))
	for i := range nodes.Items {
		nodeByName[nodes.Items[i].Name] = &nodes.Items[i]
	}

	entries := make([]HostMapEntry, 0, len(dpus.Items))
	for i := range dpus.Items {
		dpu := &dpus.Items[i]
		entry, err := r.mapDPU(ctx, dpu, nodeByName[dpu.Spec.DPUNodeName])
		if err != nil {
			return HostMap{}, err
		}
		if entry.Cluster != clusterName {
			continue
		}
		entries = append(entries, entry)
	}
	return HostMap{Version: HostMapVersion, DPUs: entries}, nil
}

func (r *Reconciler) mapDPU(
	ctx context.Context,
	dpu *provisioningv1alpha1.DPU,
	node *provisioningv1alpha1.DPUNode,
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

	if entry.Serial == "" {
		setStatus(&entry, StatusUnmapped, "DPU has no serial number")
		return entry, nil
	}

	var bmhs bmov1alpha1.BareMetalHostList
	if err := r.List(ctx, &bmhs, client.MatchingFields{
		bmhSerialIndexField: hostmapping.NormalizeSerial(entry.Serial),
	}); err != nil {
		return HostMapEntry{}, err
	}
	switch len(bmhs.Items) {
	case 0:
		setStatus(&entry, StatusUnmapped, "no BareMetalHost carries this DPU serial")
		return entry, nil
	case 1:
		ref := objectRef(&bmhs.Items[0])
		entry.BMH = &ref
	default:
		setStatus(&entry, StatusAmbiguous, "the DPU serial is claimed by more than one BareMetalHost")
		return entry, nil
	}
	bmh := &bmhs.Items[0]

	agent, ambiguous, err := r.agentForBMH(ctx, bmh)
	if err != nil {
		return HostMapEntry{}, err
	}
	if ambiguous {
		setStatus(&entry, StatusAmbiguous, "more than one Agent is linked to the BareMetalHost")
		return entry, nil
	}
	if agent == nil {
		setStatus(&entry, StatusAgentMissing, "no Agent is linked to the BareMetalHost")
		return entry, nil
	}
	agentRef := objectRef(agent)
	entry.Agent = &agentRef

	if agentCluster := nestedString(agent.Object, "spec", "clusterDeploymentName", "name"); agentCluster != "" {
		// The Agent belongs to the tenant cluster the host was installed into; it
		// is authoritative over the DPU's own cluster field, which names the
		// management cluster the DPU joins.
		entry.Cluster = agentCluster
	}

	agentMachineName := agent.GetLabels()[agentMachineRefLabel]
	agentMachineNamespace := agent.GetAnnotations()[agentMachineRefNamespaceAnnotation]
	if agentMachineName == "" || agentMachineNamespace == "" {
		setStatus(&entry, StatusInvalid, "Agent has no agentMachineRef")
		return entry, nil
	}
	agentMachine := newUnstructured(r.agentMachineGVK())
	if err := r.Get(ctx, types.NamespacedName{Namespace: agentMachineNamespace, Name: agentMachineName}, agentMachine); err != nil {
		setStatus(&entry, StatusInvalid, fmt.Sprintf("AgentMachine %s/%s: %v", agentMachineNamespace, agentMachineName, err))
		return entry, nil
	}
	agentMachineRef := objectRef(agentMachine)
	entry.AgentMachine = &agentMachineRef
	if nestedString(agentMachine.Object, "status", "agentRef", "name") != agent.GetName() {
		setStatus(&entry, StatusInvalid, "AgentMachine does not point back to the Agent")
		return entry, nil
	}

	machineName := ""
	for _, owner := range agentMachine.GetOwnerReferences() {
		if owner.Kind == "Machine" {
			machineName = owner.Name
			break
		}
	}
	if machineName == "" {
		setStatus(&entry, StatusInvalid, "AgentMachine has no owning Machine")
		return entry, nil
	}
	machine := newUnstructured(r.machineGVK())
	if err := r.Get(ctx, types.NamespacedName{Namespace: agentMachineNamespace, Name: machineName}, machine); err != nil {
		setStatus(&entry, StatusInvalid, fmt.Sprintf("Machine %s/%s: %v", agentMachineNamespace, machineName, err))
		return entry, nil
	}
	machineRef := objectRef(machine)
	entry.Machine = &machineRef
	entry.Node = nestedString(machine.Object, "status", "nodeRef", "name")

	if node != nil && IsLiveRequest(node) {
		setStatus(&entry, StatusRebootRequired, "DPU asked for an external host reboot")
		if since, ok := liveSince(node); ok {
			entry.Since = &since
		}
	}
	if entry.Node == "" {
		setStatus(&entry, StatusNodeJoining, "the Machine has no node yet")
	}
	return entry, nil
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
		UID:       string(obj.GetUID()),
	}
}
