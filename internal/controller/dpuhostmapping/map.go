package dpuhostmapping

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

const (
	// AgentAnnotation is the user-owned override on a DPUNode. Value is
	// "<namespace>/<name>" of the Assisted Agent. When set, it replaces
	// serial-to-BMH discovery for every mapping on that DPUNode.
	AgentAnnotation = "host.dpu.hcp.io/agent"

	// Mapping states, exposed as the Mapped condition reason. mappedCondition
	// derives the condition status from the reason.
	ReasonSynced       = "Synced"
	ReasonUnmapped     = "Unmapped"
	ReasonAmbiguous    = "Ambiguous"
	ReasonAgentMissing = "AgentMissing"
	ReasonAgentUnbound = "AgentUnbound"
	ReasonInvalid      = "Invalid"
	ReasonNodeJoining  = "NodeJoining"
	ReasonOrphan       = "Orphan"
)

// SourceRef names a namespaced object the resolver selected.
type SourceRef struct {
	Namespace string
	Name      string
}

// HostMapEntry is one resolved row. The projector turns it into a
// DPUHostMapping: Reason becomes the Mapped condition reason (and decides its
// status), and RebootRequired/Since the RebootRequired condition.
type HostMapEntry struct {
	// DPU is nil for a live DPUNode that has no DPU object.
	DPU        *SourceRef
	DPUUID     types.UID
	DPUNode    *SourceRef
	DPUNodeUID types.UID
	// DPUNodeName is the DPUNode the row belongs to: the DPU's spec value,
	// kept even when the DPUNode object is missing.
	DPUNodeName string
	Serial      string
	BMH         *SourceRef
	// Host is the BMH name, kept from the Agent's BMH label when the BMH
	// object is gone.
	Host         string
	Agent        *SourceRef
	AgentMachine *SourceRef
	Machine      *SourceRef
	Node         string
	// DPUPhase is DPF's phase for the DPU; empty when the row has no DPU.
	DPUPhase string
	// DPUCreated is the DPU's creation time; nil when the row has no DPU. It
	// tells a DPU that DPF held from one created after the node effect was
	// already applied.
	DPUCreated *metav1.Time
	// Cluster is the tenant; empty for an unattributed row.
	Cluster string
	// Reason is the mapping state.
	Reason string
	// Detail explains Reason in words.
	Detail         string
	RebootRequired bool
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
	Outdated *OutdatedSignal
}

// OutdatedSignal is DPF's report that the DPU drifted from its DPUSet
// template. The DPU is reprovisioned only when its DPU object is deleted.
type OutdatedSignal struct {
	// Reason is DPF's drift code, for example OutdatedBFB.
	Reason string
	// Message lists every drifted field.
	Message string
	// Since is DPF's drift time.
	Since *metav1.Time
}
