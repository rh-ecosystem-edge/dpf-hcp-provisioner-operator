package hostreboot

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	// AgentAnnotation is the user-owned override on a DPUNode. Value is
	// "<namespace>/<name>" of the Assisted Agent. It is accepted only when the
	// Agent's agent-install.openshift.io/bmh label matches the discovered host.
	AgentAnnotation = "host.dpu.hcp.io/agent"

	// Specific mapping states. They are exposed as `reason`; users act on the
	// coarse bucket they roll up into.
	StatusSynced       = "Synced"
	StatusUnmapped     = "Unmapped"
	StatusAmbiguous    = "Ambiguous"
	StatusAgentMissing = "AgentMissing"
	StatusAgentUnbound = "AgentUnbound"
	StatusInvalid      = "Invalid"
	StatusNodeJoining  = "NodeJoining"
	StatusOrphan       = "Orphan"

	// Buckets are the mapping health users act on.
	BucketReady      = "Ready"
	BucketPending    = "Pending"
	BucketConflict   = "Conflict"
	BucketUnresolved = "Unresolved"
)

// bucketFor rolls a specific mapping state up into the bucket shown to users.
func bucketFor(status string) string {
	switch status {
	case StatusSynced:
		return BucketReady
	case StatusNodeJoining, StatusAgentUnbound:
		return BucketPending
	case StatusAmbiguous:
		return BucketConflict
	default:
		return BucketUnresolved
	}
}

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
	// Status is the specific mapping state, exposed as `reason`; reboot state
	// is independent of it.
	Status string `json:"reason"`
	// Bucket is the coarse mapping health users act on (Ready, Pending,
	// Conflict, Unresolved), exposed as `status`.
	Bucket string `json:"status"`
	// Detail explains Status in words.
	Detail         string       `json:"detail,omitempty"`
	RebootRequired bool         `json:"rebootRequired,omitempty"`
	Since          *metav1.Time `json:"since,omitempty"`
	// Cluster is used to filter entries into the right ManagedCluster. It is
	// not serialized: every entry in one response belongs to that cluster.
	Cluster string `json:"-"`
}
