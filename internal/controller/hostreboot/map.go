package hostreboot

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	// AgentAnnotation is the user-owned override on a DPUNode. Value is
	// "<namespace>/<name>" of the Assisted Agent.
	AgentAnnotation = "host.dpu.hcp.io/agent"

	// BMHAnnotation is the operator-owned host evidence on a DPUNode. Value is
	// "<namespace>/<name>" of the BareMetalHost. It is written when the serial
	// resolves to exactly one BMH and is kept as last-known evidence.
	BMHAnnotation = "host.dpu.hcp.io/bmh"

	// BMHUIDAnnotation records the UID of the evidenced BareMetalHost. A BMH
	// deleted and recreated under the same name gets a new UID, so stale
	// evidence can be detected instead of attributing the node to the host's
	// next tenant. Operator-owned, like BMHAnnotation.
	BMHUIDAnnotation = "host.dpu.hcp.io/bmh-uid"

	StatusSynced         = "Synced"
	StatusRebootRequired = "RebootRequired" // legacy status projection only
	StatusUnmapped       = "Unmapped"
	StatusAmbiguous      = "Ambiguous"
	StatusAgentMissing   = "AgentMissing"
	StatusAgentUnbound   = "AgentUnbound"
	StatusInvalid        = "Invalid"
	StatusNodeJoining    = "NodeJoining"
	StatusOrphan         = "Orphan"
)

// HostMapEntry is one DPU and the host objects it resolves to. It is served by
// the host API; nothing is stored on the cluster.
type HostMapEntry struct {
	// DPU is nil for a live DPUNode that has no DPU object yet.
	DPU     *SourceRef `json:"dpu,omitempty"`
	DPUNode *SourceRef `json:"dpuNode,omitempty"`
	Serial  string     `json:"serial,omitempty"`
	BMH     *SourceRef `json:"bmh,omitempty"`
	// Host is the BMH name, retained even when the BMH object is gone (for
	// example from the Agent's agent-install.openshift.io/bmh label).
	Host         string     `json:"host,omitempty"`
	Agent        *SourceRef `json:"agent,omitempty"`
	AgentMachine *SourceRef `json:"agentMachine,omitempty"`
	Machine      *SourceRef `json:"machine,omitempty"`
	Node         string     `json:"node,omitempty"`
	// Status is the legacy projection: RebootRequired when a request is live,
	// otherwise MappingStatus. Old console plugins read this field.
	Status string `json:"status"`
	// MappingStatus is the real mapping health, independent of reboot state.
	MappingStatus string `json:"mappingStatus,omitempty"`
	// RebootRequired is orthogonal to MappingStatus.
	RebootRequired bool         `json:"rebootRequired,omitempty"`
	Reason         string       `json:"reason,omitempty"`
	Since          *metav1.Time `json:"since,omitempty"`
	// Cluster is used to filter entries into the right ManagedCluster. It is
	// not serialized: every entry in one response belongs to that cluster.
	Cluster string `json:"-"`
}
