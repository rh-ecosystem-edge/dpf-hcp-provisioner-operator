package hostreboot

import (
	"encoding/json"
	"errors"
	"sort"

	provisioningv1alpha1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/hostmapping"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	// BMHSerialsAnnotation is written by the inventory resolver on the BMH.
	BMHSerialsAnnotation = hostmapping.BMHSerialsAnnotation

	// RebootRequiredAnnotation carries the per-host reboot snapshot.
	RebootRequiredAnnotation = "host.dpu.hcp.io/reboot-required"

	// ConditionHostRebootRequired is the ManagedCluster summary condition.
	ConditionHostRebootRequired = "HostRebootRequired"

	ReasonHostRebootPending    = "HostRebootPending"
	ReasonHostMappingInvalid   = "HostMappingInvalid"
	ReasonRecordTooLarge       = "HostRebootRecordTooLarge"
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
	EventRecordTooLarge         = "HostRebootRecordTooLarge"

	RecordVersion = 1

	// MaxRecordBytes bounds the reboot record annotation. The API server caps
	// all annotations on an object at 256 KiB; this leaves room for ACM.
	MaxRecordBytes = 200 * 1024

	dpuNodeIndexField   = "hostreboot-dpu-node"
	bmhSerialIndexField = "hostreboot-bmh-serial"
)

// ErrRecordTooLarge is kept for callers that still enforce a single snapshot
// cap. The reconciler budgets both snapshots together instead.
var ErrRecordTooLarge = errors.New("host reboot record exceeds maximum size")

// SourceRef identifies an object and, when known, its UID.
type SourceRef struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	UID       string `json:"uid,omitempty"`
}

// AgentRef is the Assisted Agent identity.
type AgentRef = SourceRef

// Entry is one host in the record.
type Entry struct {
	BMH        SourceRef   `json:"bmh"`
	Node       string      `json:"node"`
	Agent      AgentRef    `json:"agent"`
	DPUNodes   []SourceRef `json:"dpuNodes"`
	DPUDevices []string    `json:"dpuDevices"`
	Method     string      `json:"method,omitempty"`
	Since      metav1.Time `json:"since"`
}

// Record is the versioned snapshot stored on the ManagedCluster.
type Record struct {
	Version        int         `json:"version"`
	ClusterUID     string      `json:"clusterUID,omitempty"`
	Hosts          []Entry     `json:"hosts"`
	InvalidSources []SourceRef `json:"invalidSources"`
}

// HostSource is one resolved host handed to BuildRecord.
type HostSource struct {
	BMH      SourceRef
	Node     string
	Agent    AgentRef
	DPUNodes []provisioningv1alpha1.DPUNode
	// Since is the earliest time DPF asked for the external reboot, taken from
	// the owning DPU's Rebooted condition when the DPUNode has no condition.
	Since metav1.Time
}

// NormalizeSerial is shared with the inventory resolver.
func NormalizeSerial(s string) string { return hostmapping.NormalizeSerial(s) }

// ParseSerials is shared with the inventory resolver.
func ParseSerials(raw string) []string { return hostmapping.ParseSerials(raw) }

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

// BuildRecord groups live DPUNodes by BMH and produces the per-host snapshot.
// ClusterUID is left empty; the reconciler sets it from the ManagedCluster.
func BuildRecord(hosts []HostSource, invalid []SourceRef) Record {
	record := Record{
		Version:        RecordVersion,
		Hosts:          []Entry{},
		InvalidSources: append([]SourceRef(nil), invalid...),
	}
	if record.InvalidSources == nil {
		record.InvalidSources = []SourceRef{}
	}
	sort.Slice(record.InvalidSources, func(i, j int) bool {
		return refKey(record.InvalidSources[i]) < refKey(record.InvalidSources[j])
	})

	type hostGroup struct {
		bmh   SourceRef
		node  string
		agent AgentRef
		nodes []provisioningv1alpha1.DPUNode
		since metav1.Time
	}
	groups := make(map[string]*hostGroup)
	order := make([]string, 0, len(hosts))
	for _, host := range hosts {
		key := refKey(host.BMH)
		group, ok := groups[key]
		if !ok {
			group = &hostGroup{bmh: host.BMH, node: host.Node, agent: host.Agent}
			groups[key] = group
			order = append(order, key)
		}
		if group.node == "" {
			group.node = host.Node
		}
		if group.agent.Name == "" {
			group.agent = host.Agent
		}
		if !host.Since.IsZero() && (group.since.IsZero() || host.Since.Before(&group.since)) {
			group.since = host.Since
		}
		group.nodes = append(group.nodes, host.DPUNodes...)
	}

	for _, key := range order {
		group := groups[key]
		entry := Entry{
			BMH:        group.bmh,
			Node:       group.node,
			Agent:      group.agent,
			DPUNodes:   []SourceRef{},
			DPUDevices: []string{},
		}
		devices := make(map[string]struct{})
		since := group.since
		for i := range group.nodes {
			node := &group.nodes[i]
			if !IsLiveRequest(node) {
				continue
			}
			entry.DPUNodes = append(entry.DPUNodes, SourceRef{
				Namespace: node.Namespace,
				Name:      node.Name,
				UID:       string(node.UID),
			})
			for _, dpu := range node.Spec.DPUs {
				if dpu.Name == "" {
					continue
				}
				devices[dpu.Name] = struct{}{}
			}
			if nodeSince, ok := liveSince(node); ok {
				if since.IsZero() || nodeSince.Before(&since) {
					since = nodeSince
				}
			}
		}
		if len(entry.DPUNodes) == 0 {
			continue
		}
		sort.Slice(entry.DPUNodes, func(i, j int) bool {
			return refKey(entry.DPUNodes[i]) < refKey(entry.DPUNodes[j])
		})
		for device := range devices {
			entry.DPUDevices = append(entry.DPUDevices, device)
		}
		sort.Strings(entry.DPUDevices)
		entry.Since = since
		record.Hosts = append(record.Hosts, entry)
	}

	sort.Slice(record.Hosts, func(i, j int) bool {
		if record.Hosts[i].Node != record.Hosts[j].Node {
			return record.Hosts[i].Node < record.Hosts[j].Node
		}
		return refKey(record.Hosts[i].BMH) < refKey(record.Hosts[j].BMH)
	})
	return record
}

func liveSince(node *provisioningv1alpha1.DPUNode) (metav1.Time, bool) {
	condition := meta.FindStatusCondition(node.Status.Conditions, string(provisioningv1alpha1.DPUNodeConditionRebootInProgress))
	// Only a newer DPF that sets the external-wait condition carries a useful
	// timestamp. The pinned DPF leaves this condition False/idle, which must
	// not be mistaken for the request time.
	if condition == nil ||
		condition.Status != metav1.ConditionTrue ||
		condition.Reason != ReasonWaitForExternalReboot ||
		condition.LastTransitionTime.IsZero() {
		return metav1.Time{}, false
	}
	return condition.LastTransitionTime, true
}

// rebootedSince returns when the pinned DPF asked for the manual power cycle.
// DPF records it on the DPU as Rebooted=False with
// reason WaitingForManualPowerCycleOrReboot; the DPUNode gets only the
// annotation, which carries no timestamp.
func rebootedSince(dpu *provisioningv1alpha1.DPU) (metav1.Time, bool) {
	if dpu == nil {
		return metav1.Time{}, false
	}
	for i := range dpu.Status.Conditions {
		condition := &dpu.Status.Conditions[i]
		if condition.Type != string(provisioningv1alpha1.DPUCondRebooted) {
			continue
		}
		if condition.Reason != ReasonWaitingForManualPowerCycleOrReboot {
			continue
		}
		if condition.LastTransitionTime.IsZero() {
			continue
		}
		return condition.LastTransitionTime, true
	}
	return metav1.Time{}, false
}

func refKey(ref SourceRef) string {
	return ref.Namespace + "/" + ref.Name
}

// EncodeRecord serializes the record and enforces MaxRecordBytes. It never
// returns a truncated payload.
func EncodeRecord(record Record) (string, error) {
	if record.Hosts == nil {
		record.Hosts = []Entry{}
	}
	if record.InvalidSources == nil {
		record.InvalidSources = []SourceRef{}
	}
	raw, err := json.Marshal(record)
	if err != nil {
		return "", err
	}
	if len(raw) > MaxRecordBytes {
		return "", ErrRecordTooLarge
	}
	return string(raw), nil
}

// DecodeRecord parses a record snapshot.
func DecodeRecord(raw string) (Record, error) {
	var record Record
	if err := json.Unmarshal([]byte(raw), &record); err != nil {
		return Record{}, err
	}
	if record.Hosts == nil {
		record.Hosts = []Entry{}
	}
	if record.InvalidSources == nil {
		record.InvalidSources = []SourceRef{}
	}
	return record, nil
}
