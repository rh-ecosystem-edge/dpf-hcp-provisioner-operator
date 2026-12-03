package hostreboot

import (
	"encoding/json"
	"errors"
	"sort"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	// HostMapAnnotation carries the per-cluster DPU-to-host mapping snapshot.
	HostMapAnnotation = "host.dpu.hcp.io/dpu-map"

	HostMapVersion = 1

	StatusSynced         = "Synced"
	StatusRebootRequired = "RebootRequired"
	StatusUnmapped       = "Unmapped"
	StatusAmbiguous      = "Ambiguous"
	StatusAgentMissing   = "AgentMissing"
	StatusInvalid        = "Invalid"
	StatusNodeJoining    = "NodeJoining"
	StatusOrphan         = "Orphan"

	EventHostMapTooLarge = "HostMapTooLarge"
)

// ErrHostMapTooLarge is kept for callers that still enforce a single snapshot
// cap. The reconciler budgets both snapshots together instead.
var ErrHostMapTooLarge = errors.New("host map exceeds maximum size")

// HostMapEntry is one DPU and the host objects it resolves to.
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
	// not serialized: every entry in one annotation belongs to that cluster.
	Cluster string       `json:"-"`
	Status  string       `json:"status"`
	Reason  string       `json:"reason,omitempty"`
	Since   *metav1.Time `json:"since,omitempty"`
}

// HostMap is the versioned mapping snapshot stored on the ManagedCluster.
// Cluster is per annotation, so entries do not repeat it.
type HostMap struct {
	Version int `json:"version"`
	// ClusterUID guards against a snapshot left on a recreated cluster.
	ClusterUID string `json:"clusterUID,omitempty"`
	// MachineAPIVersion and AgentMachineAPIVersion are the served API versions
	// the operator resolved, so links work on v1beta1 and v1beta2 hubs.
	MachineAPIVersion      string         `json:"machineApiVersion,omitempty"`
	AgentMachineAPIVersion string         `json:"agentMachineApiVersion,omitempty"`
	Truncated              bool           `json:"truncated,omitempty"`
	DPUs                   []HostMapEntry `json:"dpus"`
}

// EncodeHostMap serializes the map in stable DPU order. Size is enforced by
// SetHostSnapshots.
func EncodeHostMap(hostMap HostMap) (string, error) {
	entries := append([]HostMapEntry(nil), hostMap.DPUs...)
	if entries == nil {
		entries = []HostMapEntry{}
	}
	sort.Slice(entries, func(i, j int) bool {
		return refKey(entries[i].DPU) < refKey(entries[j].DPU)
	})
	hostMap.DPUs = entries

	raw, err := json.Marshal(hostMap)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// DecodeHostMap parses a mapping snapshot.
func DecodeHostMap(raw string) (HostMap, error) {
	var hostMap HostMap
	if err := json.Unmarshal([]byte(raw), &hostMap); err != nil {
		return HostMap{}, err
	}
	if hostMap.DPUs == nil {
		hostMap.DPUs = []HostMapEntry{}
	}
	return hostMap, nil
}
