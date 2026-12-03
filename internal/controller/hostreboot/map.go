package hostreboot

import (
	"encoding/json"
	"errors"
	"sort"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "open-cluster-management.io/api/cluster/v1"
)

const (
	// HostMapAnnotation carries the per-cluster DPU-to-host mapping snapshot.
	HostMapAnnotation = "host.dpu.hcp.io/dpu-map"

	HostMapVersion  = 1
	MaxHostMapBytes = 200 * 1024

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

// ErrHostMapTooLarge means the encoded map exceeds MaxHostMapBytes.
var ErrHostMapTooLarge = errors.New("host map exceeds maximum size")

// HostMapEntry is one DPU and the host objects it resolves to.
type HostMapEntry struct {
	DPU          SourceRef    `json:"dpu"`
	DPUNode      *SourceRef   `json:"dpuNode,omitempty"`
	Serial       string       `json:"serial,omitempty"`
	BMH          *SourceRef   `json:"bmh,omitempty"`
	Agent        *SourceRef   `json:"agent,omitempty"`
	AgentMachine *SourceRef   `json:"agentMachine,omitempty"`
	Machine      *SourceRef   `json:"machine,omitempty"`
	Node         string       `json:"node,omitempty"`
	Cluster      string       `json:"cluster"`
	Status       string       `json:"status"`
	Reason       string       `json:"reason,omitempty"`
	Since        *metav1.Time `json:"since,omitempty"`
}

// HostMap is the versioned mapping snapshot stored on the ManagedCluster.
type HostMap struct {
	Version    int            `json:"version"`
	ClusterUID string         `json:"clusterUID,omitempty"`
	DPUs       []HostMapEntry `json:"dpus"`
}

// EncodeHostMap serializes the map in stable DPU order and enforces the size cap.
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
	if len(raw) > MaxHostMapBytes {
		return "", ErrHostMapTooLarge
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

// SetHostMapAnnotation updates only the owned annotation. It returns whether the
// in-memory object changed; the caller is responsible for the patch.
func SetHostMapAnnotation(mc *clusterv1.ManagedCluster, hostMap HostMap) (bool, error) {
	raw, err := EncodeHostMap(hostMap)
	if err != nil {
		return false, err
	}

	if len(hostMap.DPUs) == 0 {
		if mc.Annotations == nil {
			return false, nil
		}
		if _, ok := mc.Annotations[HostMapAnnotation]; !ok {
			return false, nil
		}
		delete(mc.Annotations, HostMapAnnotation)
		return true, nil
	}

	if mc.Annotations == nil {
		mc.Annotations = map[string]string{}
	}
	if mc.Annotations[HostMapAnnotation] == raw {
		return false, nil
	}
	mc.Annotations[HostMapAnnotation] = raw
	return true, nil
}
