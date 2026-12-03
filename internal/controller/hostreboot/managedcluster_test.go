package hostreboot

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "open-cluster-management.io/api/cluster/v1"
)

const keepValue = "keep"

func testRecord(nodes ...string) Record {
	record := Record{Version: RecordVersion, Hosts: []Entry{}, InvalidSources: []SourceRef{}}
	for _, node := range nodes {
		record.Hosts = append(record.Hosts, Entry{
			Node:       node,
			DPUNodes:   []SourceRef{},
			DPUDevices: []string{},
		})
	}
	return record
}

func TestSetRebootAnnotation(t *testing.T) {
	t.Run("empty record with no key makes no change", func(t *testing.T) {
		mc := &clusterv1.ManagedCluster{ObjectMeta: metav1.ObjectMeta{Name: "tenant"}}
		changed, err := SetRebootAnnotation(mc, Record{Version: RecordVersion})
		if err != nil {
			t.Fatal(err)
		}
		if changed {
			t.Fatal("changed = true, want false")
		}
		if len(mc.Annotations) != 0 {
			t.Fatalf("annotations = %#v, want none", mc.Annotations)
		}
	})

	t.Run("non-empty record is encoded", func(t *testing.T) {
		mc := &clusterv1.ManagedCluster{ObjectMeta: metav1.ObjectMeta{Name: "tenant"}}
		want := testRecord("worker-07")
		changed, err := SetRebootAnnotation(mc, want)
		if err != nil {
			t.Fatal(err)
		}
		if !changed {
			t.Fatal("changed = false, want true")
		}
		got, err := DecodeRecord(mc.Annotations[RebootRequiredAnnotation])
		if err != nil {
			t.Fatal(err)
		}
		if len(got.Hosts) != 1 || got.Hosts[0].Node != "worker-07" {
			t.Fatalf("record = %#v, want worker-07", got)
		}
	})

	t.Run("invalid sources alone are published", func(t *testing.T) {
		mc := &clusterv1.ManagedCluster{ObjectMeta: metav1.ObjectMeta{Name: "tenant"}}
		record := Record{
			Version:        RecordVersion,
			Hosts:          []Entry{},
			InvalidSources: []SourceRef{{Namespace: "dpf-operator-system", Name: "missing"}},
		}
		changed, err := SetRebootAnnotation(mc, record)
		if err != nil {
			t.Fatal(err)
		}
		if !changed {
			t.Fatal("changed = false, want true")
		}
		if _, ok := mc.Annotations[RebootRequiredAnnotation]; !ok {
			t.Fatal("annotation missing")
		}
	})

	t.Run("foreign annotations survive and apply is idempotent", func(t *testing.T) {
		mc := &clusterv1.ManagedCluster{ObjectMeta: metav1.ObjectMeta{
			Name:        "tenant",
			Annotations: map[string]string{"foreign": keepValue},
		}}
		record := testRecord("worker-07")
		first, err := SetRebootAnnotation(mc, record)
		if err != nil || !first {
			t.Fatalf("first apply = %v, %v; want true, nil", first, err)
		}
		second, err := SetRebootAnnotation(mc, record)
		if err != nil || second {
			t.Fatalf("second apply = %v, %v; want false, nil", second, err)
		}
		if mc.Annotations["foreign"] != keepValue {
			t.Fatalf("foreign annotation = %q, want keep", mc.Annotations["foreign"])
		}
	})

	t.Run("empty record removes the owned key only", func(t *testing.T) {
		mc := &clusterv1.ManagedCluster{ObjectMeta: metav1.ObjectMeta{
			Name: "tenant",
			Annotations: map[string]string{
				"foreign":                keepValue,
				RebootRequiredAnnotation: `{"version":1,"hosts":[],"invalidSources":[]}`,
			},
		}}
		changed, err := SetRebootAnnotation(mc, Record{Version: RecordVersion})
		if err != nil {
			t.Fatal(err)
		}
		if !changed {
			t.Fatal("changed = false, want true")
		}
		if _, ok := mc.Annotations[RebootRequiredAnnotation]; ok {
			t.Fatal("owned annotation still present")
		}
		if mc.Annotations["foreign"] != keepValue {
			t.Fatal("foreign annotation was removed")
		}
	})
}

func TestSetHostSnapshotsBudget(t *testing.T) {
	mc := &clusterv1.ManagedCluster{ObjectMeta: metav1.ObjectMeta{Name: "tenant"}}
	record := Record{Version: RecordVersion}
	for i := 0; i < 150; i++ {
		record.Hosts = append(record.Hosts, Entry{
			Node: strings.Repeat("n", 100),
			BMH:  SourceRef{Namespace: "clusters-tenant", Name: fmt.Sprintf("bmh-%03d", i)},
		})
	}
	entries := make([]HostMapEntry, 0, 3000)
	for i := 0; i < 3000; i++ {
		entries = append(entries, HostMapEntry{
			DPU:    SourceRef{Namespace: "dpf-operator-system", Name: fmt.Sprintf("dpu-%04d-very-long-name", i)},
			Serial: strings.Repeat("s", 20),
			Status: StatusSynced,
		})
	}
	entries[len(entries)-1].Status = StatusRebootRequired

	result, err := SetHostSnapshots(mc, record, HostMap{Version: HostMapVersion, DPUs: entries})
	if err != nil {
		t.Fatal(err)
	}
	if !result.MapTruncated {
		t.Fatal("MapTruncated = false, want true")
	}
	if result.RecordOverflow {
		t.Fatal("RecordOverflow = true; the record should win the budget")
	}

	overhead := len(RebootRequiredAnnotation) + len(HostMapAnnotation) + 8
	total := len(mc.Annotations[RebootRequiredAnnotation]) + len(mc.Annotations[HostMapAnnotation]) + overhead
	if total > MaxOwnedAnnotationsBytes {
		t.Fatalf("combined annotations = %d bytes, want <= %d", total, MaxOwnedAnnotationsBytes)
	}

	hostMap, err := DecodeHostMap(mc.Annotations[HostMapAnnotation])
	if err != nil {
		t.Fatal(err)
	}
	if !hostMap.Truncated {
		t.Fatal("host map not marked truncated")
	}
	found := false
	for _, entry := range hostMap.DPUs {
		if entry.Status == StatusRebootRequired {
			found = true
		}
	}
	if !found {
		t.Fatal("truncation dropped the RebootRequired entry")
	}
}

func TestSetHostSnapshotsRecordOverflow(t *testing.T) {
	mc := &clusterv1.ManagedCluster{ObjectMeta: metav1.ObjectMeta{
		Name:        "tenant",
		Annotations: map[string]string{RebootRequiredAnnotation: "previous"},
	}}
	record := Record{Version: RecordVersion}
	for i := 0; i < 4000; i++ {
		record.Hosts = append(record.Hosts, Entry{Node: strings.Repeat("n", 100)})
	}
	result, err := SetHostSnapshots(mc, record, HostMap{Version: HostMapVersion, DPUs: []HostMapEntry{mapEntry("dpu-a", StatusSynced)}})
	if err != nil {
		t.Fatal(err)
	}
	if !result.RecordOverflow {
		t.Fatal("RecordOverflow = false, want true")
	}
	if got := mc.Annotations[RebootRequiredAnnotation]; got != "previous" {
		t.Fatalf("record annotation = %q, want the previous snapshot", got)
	}
}

func TestSetRebootCondition(t *testing.T) {
	now := metav1.NewTime(time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC))

	t.Run("empty record is false", func(t *testing.T) {
		mc := &clusterv1.ManagedCluster{ObjectMeta: metav1.ObjectMeta{Name: "tenant"}}
		if changed := SetRebootCondition(mc, Record{Version: RecordVersion}, false, now); !changed {
			t.Fatal("changed = false, want true")
		}
		condition := meta.FindStatusCondition(mc.Status.Conditions, ConditionHostRebootRequired)
		if condition == nil || condition.Status != metav1.ConditionFalse || condition.Reason != ReasonNoHostRebootRequired {
			t.Fatalf("condition = %#v, want False/NoHostRebootRequired", condition)
		}
	})

	t.Run("invalid sources are visible", func(t *testing.T) {
		mc := &clusterv1.ManagedCluster{ObjectMeta: metav1.ObjectMeta{Name: "tenant"}}
		record := Record{
			Version:        RecordVersion,
			Hosts:          []Entry{},
			InvalidSources: []SourceRef{{Name: "missing"}},
		}
		if changed := SetRebootCondition(mc, record, false, now); !changed {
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
		record := testRecord("h1", "h2", "h3", "h4", "h5", "h6", "h7")
		record.InvalidSources = []SourceRef{{Name: "bad"}}
		if changed := SetRebootCondition(mc, record, false, now); !changed {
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

	t.Run("overflow wins", func(t *testing.T) {
		mc := &clusterv1.ManagedCluster{ObjectMeta: metav1.ObjectMeta{Name: "tenant"}}
		if changed := SetRebootCondition(mc, testRecord("h1"), true, now); !changed {
			t.Fatal("changed = false, want true")
		}
		condition := meta.FindStatusCondition(mc.Status.Conditions, ConditionHostRebootRequired)
		if condition == nil || condition.Status != metav1.ConditionTrue || condition.Reason != ReasonRecordTooLarge {
			t.Fatalf("condition = %#v, want True/HostRebootRecordTooLarge", condition)
		}
	})

	t.Run("foreign conditions survive and apply is idempotent", func(t *testing.T) {
		mc := &clusterv1.ManagedCluster{ObjectMeta: metav1.ObjectMeta{Name: "tenant"}}
		meta.SetStatusCondition(&mc.Status.Conditions, metav1.Condition{
			Type: "Foreign", Status: metav1.ConditionTrue, Reason: "Keep",
		})
		if changed := SetRebootCondition(mc, testRecord("h1"), false, now); !changed {
			t.Fatal("changed = false, want true")
		}
		if changed := SetRebootCondition(mc, testRecord("h1"), false, now); changed {
			t.Fatal("second apply changed = true, want false")
		}
		if condition := meta.FindStatusCondition(mc.Status.Conditions, "Foreign"); condition == nil {
			t.Fatal("foreign condition was removed")
		}
	})
}
