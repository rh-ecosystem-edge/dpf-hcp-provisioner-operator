package hostreboot

import (
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "open-cluster-management.io/api/cluster/v1"
)

func testSummary(nodes ...string) hostSummary {
	return hostSummary{Hosts: len(nodes), Nodes: nodes}
}

func TestSetRebootCondition(t *testing.T) {
	now := metav1.NewTime(time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC))

	t.Run("no hosts is false", func(t *testing.T) {
		mc := &clusterv1.ManagedCluster{ObjectMeta: metav1.ObjectMeta{Name: "tenant"}}
		if changed := SetRebootCondition(mc, hostSummary{}, now); !changed {
			t.Fatal("changed = false, want true")
		}
		condition := meta.FindStatusCondition(mc.Status.Conditions, ConditionHostRebootRequired)
		if condition == nil || condition.Status != metav1.ConditionFalse || condition.Reason != ReasonNoHostRebootRequired {
			t.Fatalf("condition = %#v, want False/NoHostRebootRequired", condition)
		}
	})

	t.Run("invalid sources are visible", func(t *testing.T) {
		mc := &clusterv1.ManagedCluster{ObjectMeta: metav1.ObjectMeta{Name: "tenant"}}
		if changed := SetRebootCondition(mc, hostSummary{Invalid: 1}, now); !changed {
			t.Fatal("changed = false, want true")
		}
		condition := meta.FindStatusCondition(mc.Status.Conditions, ConditionHostRebootRequired)
		if condition == nil || condition.Status != metav1.ConditionTrue || condition.Reason != ReasonHostMappingInvalid {
			t.Fatalf("condition = %#v, want True/HostMappingInvalid", condition)
		}
		if !strings.Contains(condition.Message, "1 DPUNode") {
			t.Fatalf("message = %q, want the invalid count", condition.Message)
		}
	})

	t.Run("pending hosts name at most five", func(t *testing.T) {
		mc := &clusterv1.ManagedCluster{ObjectMeta: metav1.ObjectMeta{Name: "tenant"}}
		summary := testSummary("h1", "h2", "h3", "h4", "h5", "h6", "h7")
		summary.Invalid = 1
		if changed := SetRebootCondition(mc, summary, now); !changed {
			t.Fatal("changed = false, want true")
		}
		condition := meta.FindStatusCondition(mc.Status.Conditions, ConditionHostRebootRequired)
		if condition == nil || condition.Status != metav1.ConditionTrue || condition.Reason != ReasonHostRebootPending {
			t.Fatalf("condition = %#v, want True/HostRebootPending", condition)
		}
		if !strings.Contains(condition.Message, "7 host(s)") {
			t.Fatalf("message = %q, want the host count", condition.Message)
		}
		if !strings.Contains(condition.Message, "1 DPUNode") {
			t.Fatalf("message = %q, want the invalid count", condition.Message)
		}
		if strings.Contains(condition.Message, "h6") || strings.Contains(condition.Message, "h7") {
			t.Fatalf("message = %q, want at most five names", condition.Message)
		}
		if !condition.LastTransitionTime.Equal(&now) {
			t.Fatalf("lastTransitionTime = %v, want %v", condition.LastTransitionTime, now)
		}
	})

	t.Run("hosts without a node still report a count", func(t *testing.T) {
		mc := &clusterv1.ManagedCluster{ObjectMeta: metav1.ObjectMeta{Name: "tenant"}}
		SetRebootCondition(mc, hostSummary{Hosts: 1}, now)
		condition := meta.FindStatusCondition(mc.Status.Conditions, ConditionHostRebootRequired)
		if condition == nil || !strings.HasSuffix(condition.Message, "require a reboot") {
			t.Fatalf("message = %q, want no trailing names", condition.Message)
		}
	})

	t.Run("foreign conditions survive and apply is idempotent", func(t *testing.T) {
		mc := &clusterv1.ManagedCluster{ObjectMeta: metav1.ObjectMeta{Name: "tenant"}}
		meta.SetStatusCondition(&mc.Status.Conditions, metav1.Condition{
			Type: "Foreign", Status: metav1.ConditionTrue, Reason: "Keep",
		})
		if changed := SetRebootCondition(mc, testSummary("h1"), now); !changed {
			t.Fatal("changed = false, want true")
		}
		if changed := SetRebootCondition(mc, testSummary("h1"), now); changed {
			t.Fatal("second apply changed = true, want false")
		}
		if condition := meta.FindStatusCondition(mc.Status.Conditions, "Foreign"); condition == nil {
			t.Fatal("foreign condition was removed")
		}
	})
}
