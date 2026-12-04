package hostreboot

import (
	"fmt"
	"sort"
	"strings"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "open-cluster-management.io/api/cluster/v1"
)

// SetRebootAnnotation updates only the owned annotation. It returns whether the
// in-memory object changed; the caller is responsible for the patch.
func SetRebootAnnotation(mc *clusterv1.ManagedCluster, record Record) (bool, error) {
	raw, err := EncodeRecord(record)
	if err != nil {
		return false, err
	}

	empty := len(record.Hosts) == 0 && len(record.InvalidSources) == 0
	if empty {
		if mc.Annotations == nil {
			return false, nil
		}
		if _, ok := mc.Annotations[RebootRequiredAnnotation]; !ok {
			return false, nil
		}
		delete(mc.Annotations, RebootRequiredAnnotation)
		return true, nil
	}

	if mc.Annotations == nil {
		mc.Annotations = map[string]string{}
	}
	if mc.Annotations[RebootRequiredAnnotation] == raw {
		return false, nil
	}
	mc.Annotations[RebootRequiredAnnotation] = raw
	return true, nil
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
		condition.Message = fmt.Sprintf("host reboot record exceeds %d bytes", MaxRecordBytes)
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
