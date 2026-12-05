package hostreboot

import (
	"sort"
	"strconv"

	provisioningv1alpha1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
)

const (
	// ConditionHostRebootRequired is the ManagedCluster summary condition.
	ConditionHostRebootRequired = "HostRebootRequired"

	ReasonHostRebootPending    = "HostRebootPending"
	ReasonHostMappingInvalid   = "HostMappingInvalid"
	ReasonNoHostRebootRequired = "NoHostRebootRequired"

	// ReasonWaitForExternalReboot is the DPUNode condition reason a newer DPF
	// may set while it waits for an external reboot. The pinned DPF API does
	// not set it; the DPUNode annotation is the authoritative signal.
	ReasonWaitForExternalReboot = "WaitForExternalReboot"

	// ReasonWaitingForManualPowerCycleOrReboot is the DPU condition reason the
	// pinned DPF sets when it wants the host power-cycled. Its
	// LastTransitionTime is the best available "since" timestamp.
	ReasonWaitingForManualPowerCycleOrReboot = "WaitingForManualPowerCycleOrReboot"

	EventHostNotBound           = "HostNotBound"
	EventHostMappingInvalid     = "HostMappingInvalid"
	EventManagedClusterNotFound = "ManagedClusterNotFound"

	dpuNodeIndexField   = "hostreboot-dpu-node"
	bmhSerialIndexField = "hostreboot-bmh-serial"
)

// HostSource is one resolved host handed to summarizeHosts.
type HostSource struct {
	BMH   SourceRef
	Node  string
	Agent SourceRef
}

// hostSummary is the condition-sized view of a cluster's live requests.
type hostSummary struct {
	Hosts   int
	Nodes   []string
	Invalid int
}

// summarizeHosts groups rows by BMH, then Agent, then Node, so two DPUs on one
// host count once, and keeps the node names for the condition message.
func summarizeHosts(hosts []HostSource, invalid []SourceRef) hostSummary {
	groupNode := make(map[string]string, len(hosts))
	for i, host := range hosts {
		key := refKey(host.BMH)
		if host.BMH.Name == "" {
			// There is no BMH object to group by (the manual Agent path).
			// Falling back to refKey's "/" would merge every such host in the
			// cluster into one row, so use the Agent, then the node, and give an
			// identity-free source a row of its own.
			switch {
			case host.Agent.Name != "":
				key = "agent|" + refKey(host.Agent)
			case host.Node != "":
				key = "node|" + host.Node
			default:
				key = "source|" + strconv.Itoa(i)
			}
		}
		if node, ok := groupNode[key]; !ok || node == "" {
			groupNode[key] = host.Node
		}
	}

	nodes := make([]string, 0, len(groupNode))
	for _, node := range groupNode {
		if node != "" {
			nodes = append(nodes, node)
		}
	}
	sort.Strings(nodes)
	return hostSummary{Hosts: len(groupNode), Nodes: nodes, Invalid: len(invalid)}
}

// IsLiveRequest reports whether a DPUNode currently asks for an external host
// reboot. DPF signals this with the external method plus the annotation on the
// DPUNode; the documented recovery flow is a manual power cycle followed by
// removing that annotation. Some DPF versions also set a DPUNode condition,
// but the pinned version does not, so the annotation alone is authoritative.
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
