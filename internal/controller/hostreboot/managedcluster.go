package hostreboot

import (
	"fmt"
	"sort"
	"strings"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "open-cluster-management.io/api/cluster/v1"
)

// SetRebootCondition updates only the owned condition. It returns whether the
// in-memory object changed; the caller is responsible for the status update.
func SetRebootCondition(mc *clusterv1.ManagedCluster, summary hostSummary, now metav1.Time) bool {
	condition := metav1.Condition{
		Type:               ConditionHostRebootRequired,
		ObservedGeneration: mc.Generation,
		LastTransitionTime: now,
	}

	switch {
	case summary.Hosts > 0:
		condition.Status = metav1.ConditionTrue
		condition.Reason = ReasonHostRebootPending
		condition.Message = fmt.Sprintf("%d host(s) require a reboot", summary.Hosts)
		if names := firstHostNames(summary.Nodes, 5); names != "" {
			condition.Message += ": " + names
		}
		if summary.Invalid > 0 {
			condition.Message += fmt.Sprintf("; %d DPUNode(s) with an invalid mapping", summary.Invalid)
		}
	case summary.Invalid > 0:
		condition.Status = metav1.ConditionTrue
		condition.Reason = ReasonHostMappingInvalid
		condition.Message = fmt.Sprintf("%d DPUNode(s) with an invalid mapping", summary.Invalid)
	default:
		condition.Status = metav1.ConditionFalse
		condition.Reason = ReasonNoHostRebootRequired
		condition.Message = "No host reboot required"
	}

	return meta.SetStatusCondition(&mc.Status.Conditions, condition)
}

func firstHostNames(nodes []string, limit int) string {
	names := append([]string(nil), nodes...)
	sort.Strings(names)
	if len(names) > limit {
		names = names[:limit]
	}
	return strings.Join(names, ", ")
}
