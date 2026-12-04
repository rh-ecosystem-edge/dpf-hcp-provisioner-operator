package hostreboot

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	StatusSynced         = "Synced"
	StatusRebootRequired = "RebootRequired"
	StatusUnmapped       = "Unmapped"
	StatusAmbiguous      = "Ambiguous"
	StatusAgentMissing   = "AgentMissing"
	StatusInvalid        = "Invalid"
	StatusNodeJoining    = "NodeJoining"
	StatusOrphan         = "Orphan"
)

// HostMapEntry is one DPU and the host objects it resolves to. It is served by
// the host API; nothing is stored on the cluster.
type HostMapEntry struct {
	DPU          SourceRef  `json:"dpu"`
	DPUNode      *SourceRef `json:"dpuNode,omitempty"`
	Serial       string     `json:"serial,omitempty"`
	BMH          *SourceRef `json:"bmh,omitempty"`
	Agent        *SourceRef `json:"agent,omitempty"`
	AgentMachine *SourceRef `json:"agentMachine,omitempty"`
	Machine      *SourceRef `json:"machine,omitempty"`
	Node         string     `json:"node,omitempty"`
	// Cluster is used to filter entries into the right ManagedCluster. It is
	// not serialized: every entry in one response belongs to that cluster.
	Cluster string       `json:"-"`
	Status  string       `json:"status"`
	Reason  string       `json:"reason,omitempty"`
	Since   *metav1.Time `json:"since,omitempty"`
}
