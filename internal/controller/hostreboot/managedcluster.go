package hostreboot

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "open-cluster-management.io/api/cluster/v1"
)

// SnapshotResult reports what SetHostSnapshots wrote.
type SnapshotResult struct {
	Changed        bool
	RecordChanged  bool
	MapChanged     bool
	RecordOverflow bool
	MapTruncated   bool
}

// SetHostSnapshots writes the reboot record and the host map under one shared
// budget. The API server limits all annotations on an object to 256 KiB, so
// encoding each snapshot against its own 200 KiB cap could still make the
// patch fail and lose both. The record wins: when the two do not fit, the map
// is truncated to the highest-severity entries and marked Truncated.
func SetHostSnapshots(mc *clusterv1.ManagedCluster, record Record, hostMap HostMap) (SnapshotResult, error) {
	var result SnapshotResult
	if mc.Annotations == nil {
		mc.Annotations = map[string]string{}
	}

	recordRaw, err := EncodeRecord(record)
	if err != nil {
		return result, err
	}
	recordEmpty := len(record.Hosts) == 0 && len(record.InvalidSources) == 0
	overhead := len(RebootRequiredAnnotation) + len(HostMapAnnotation) + 8

	recordValue := ""
	switch {
	case recordEmpty:
		if _, ok := mc.Annotations[RebootRequiredAnnotation]; ok {
			delete(mc.Annotations, RebootRequiredAnnotation)
			result.RecordChanged = true
		}
	case len(recordRaw)+overhead > MaxOwnedAnnotationsBytes:
		// Keep the previous snapshot rather than dropping the safety-critical
		// data; it still occupies the object budget.
		result.RecordOverflow = true
		recordValue = mc.Annotations[RebootRequiredAnnotation]
	default:
		recordValue = recordRaw
		if mc.Annotations[RebootRequiredAnnotation] != recordRaw {
			mc.Annotations[RebootRequiredAnnotation] = recordRaw
			result.RecordChanged = true
		}
	}

	available := MaxOwnedAnnotationsBytes - overhead - len(recordValue)
	if available < 0 {
		available = 0
	}

	mapRaw, err := EncodeHostMap(hostMap)
	if err != nil {
		return result, err
	}
	switch {
	case len(hostMap.DPUs) == 0:
		if _, ok := mc.Annotations[HostMapAnnotation]; ok {
			delete(mc.Annotations, HostMapAnnotation)
			result.MapChanged = true
		}
	case len(mapRaw) > available:
		hostMap = truncateHostMap(hostMap, available)
		result.MapTruncated = true
		mapRaw, err = EncodeHostMap(hostMap)
		if err != nil {
			return result, err
		}
		if mc.Annotations[HostMapAnnotation] != mapRaw {
			mc.Annotations[HostMapAnnotation] = mapRaw
			result.MapChanged = true
		}
	default:
		if mc.Annotations[HostMapAnnotation] != mapRaw {
			mc.Annotations[HostMapAnnotation] = mapRaw
			result.MapChanged = true
		}
	}

	result.Changed = result.RecordChanged || result.MapChanged
	return result, nil
}

// truncateHostMap keeps the entries that need attention first (highest status
// severity), then fills with Synced entries while the budget allows.
func truncateHostMap(hostMap HostMap, budget int) HostMap {
	trimmed := HostMap{
		Version:                hostMap.Version,
		ClusterUID:             hostMap.ClusterUID,
		MachineAPIVersion:      hostMap.MachineAPIVersion,
		AgentMachineAPIVersion: hostMap.AgentMachineAPIVersion,
		Truncated:              true,
		DPUs:                   []HostMapEntry{},
	}
	if budget <= 0 {
		return trimmed
	}
	entries := append([]HostMapEntry(nil), hostMap.DPUs...)
	sort.SliceStable(entries, func(i, j int) bool {
		left, right := statusRank[entries[i].Status], statusRank[entries[j].Status]
		if left != right {
			return left > right
		}
		return refKey(entries[i].DPU) < refKey(entries[j].DPU)
	})

	base, err := json.Marshal(trimmed)
	if err != nil {
		return trimmed
	}
	used := len(base)
	for _, entry := range entries {
		raw, err := json.Marshal(entry)
		if err != nil {
			continue
		}
		if used+len(raw)+1 > budget {
			continue
		}
		used += len(raw) + 1
		trimmed.DPUs = append(trimmed.DPUs, entry)
	}
	return trimmed
}

// SetRebootAnnotation updates only the owned annotation. It returns whether the
// in-memory object changed; the caller is responsible for the patch.
func SetRebootAnnotation(mc *clusterv1.ManagedCluster, record Record) (bool, error) {
	raw, err := EncodeRecord(record)
	if err != nil {
		return false, err
	}
	empty := len(record.Hosts) == 0 && len(record.InvalidSources) == 0
	return setOwnedAnnotation(mc, RebootRequiredAnnotation, raw, empty), nil
}

// SetHostMapAnnotation updates only the owned annotation. It returns whether the
// in-memory object changed; the caller is responsible for the patch.
func SetHostMapAnnotation(mc *clusterv1.ManagedCluster, hostMap HostMap) (bool, error) {
	raw, err := EncodeHostMap(hostMap)
	if err != nil {
		return false, err
	}
	return setOwnedAnnotation(mc, HostMapAnnotation, raw, len(hostMap.DPUs) == 0), nil
}

func setOwnedAnnotation(mc *clusterv1.ManagedCluster, key, raw string, empty bool) bool {
	if empty {
		if mc.Annotations == nil {
			return false
		}
		if _, ok := mc.Annotations[key]; !ok {
			return false
		}
		delete(mc.Annotations, key)
		return true
	}
	if mc.Annotations == nil {
		mc.Annotations = map[string]string{}
	}
	if mc.Annotations[key] == raw {
		return false
	}
	mc.Annotations[key] = raw
	return true
}

// SetRebootCondition updates only the owned condition. The annotation is the
// machine snapshot; the condition is its human-readable summary.
func SetRebootCondition(mc *clusterv1.ManagedCluster, record Record, overflow bool, now metav1.Time) bool {
	condition := metav1.Condition{
		Type:               ConditionHostRebootRequired,
		ObservedGeneration: mc.Generation,
		LastTransitionTime: now,
	}

	switch {
	case overflow:
		condition.Status = metav1.ConditionTrue
		condition.Reason = ReasonRecordTooLarge
		condition.Message = fmt.Sprintf("host reboot record exceeds the %d byte annotation budget", MaxOwnedAnnotationsBytes)
	case len(record.Hosts) > 0:
		condition.Status = metav1.ConditionTrue
		condition.Reason = ReasonHostRebootPending
		condition.Message = fmt.Sprintf("%d host(s) require a reboot: %s", len(record.Hosts), firstHostNames(record.Hosts, 5))
		if len(record.InvalidSources) > 0 {
			condition.Message += fmt.Sprintf("; %d DPUNode(s) with an invalid mapping", len(record.InvalidSources))
		}
	case len(record.InvalidSources) > 0:
		condition.Status = metav1.ConditionTrue
		condition.Reason = ReasonHostMappingInvalid
		condition.Message = fmt.Sprintf("%d DPUNode(s) with an invalid mapping", len(record.InvalidSources))
	default:
		condition.Status = metav1.ConditionFalse
		condition.Reason = ReasonNoHostRebootRequired
		condition.Message = "No host reboot required"
	}

	return meta.SetStatusCondition(&mc.Status.Conditions, condition)
}

func firstHostNames(hosts []Entry, limit int) string {
	names := make([]string, 0, len(hosts))
	for _, host := range hosts {
		names = append(names, host.Node)
	}
	sort.Strings(names)
	if len(names) > limit {
		names = names[:limit]
	}
	return strings.Join(names, ", ")
}
