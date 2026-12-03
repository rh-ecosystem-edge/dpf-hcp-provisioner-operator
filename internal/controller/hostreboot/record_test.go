package hostreboot

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	provisioningv1alpha1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

func testLiveNode(name, device, since string) provisioningv1alpha1.DPUNode {
	ts, err := time.Parse(time.RFC3339, since)
	if err != nil {
		panic(err)
	}
	return provisioningv1alpha1.DPUNode{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: "dpf-operator-system",
			UID:       types.UID("uid-" + name),
			Annotations: map[string]string{
				provisioningv1alpha1.DPUNodeExternalRebootRequiredAnnotation: "",
			},
		},
		Spec: provisioningv1alpha1.DPUNodeSpec{
			NodeRebootMethod: &provisioningv1alpha1.NodeRebootMethod{
				External: &provisioningv1alpha1.External{},
			},
			DPUs: []provisioningv1alpha1.DPURef{{Name: device}},
		},
		Status: provisioningv1alpha1.DPUNodeStatus{
			Conditions: []metav1.Condition{{
				Type:               string(provisioningv1alpha1.DPUNodeConditionRebootInProgress),
				Status:             metav1.ConditionTrue,
				Reason:             ReasonWaitForExternalReboot,
				LastTransitionTime: metav1.NewTime(ts),
			}},
		},
	}
}

func TestNormalizeSerial(t *testing.T) {
	if got := NormalizeSerial("  mt2536600emj "); got != "MT2536600EMJ" {
		t.Fatalf("NormalizeSerial() = %q, want MT2536600EMJ", got)
	}
}

func TestParseSerials(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want []string
	}{
		{name: "trims, dedupes, sorts", raw: " MT1, mt2 ,,MT1 ", want: []string{"MT1", "MT2"}},
		{name: "empty", raw: "", want: nil},
		{name: "commas only", raw: " , , ", want: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ParseSerials(tt.raw)
			if len(got) == 0 && len(tt.want) == 0 {
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("ParseSerials(%q) = %#v, want %#v", tt.raw, got, tt.want)
			}
		})
	}
}

func TestIsLiveRequest(t *testing.T) {
	live := testLiveNode("dpu-node-worker-1", "mt2536600emj", "2026-12-02T10:00:00Z")

	script := live.DeepCopy()
	script.Spec.NodeRebootMethod = &provisioningv1alpha1.NodeRebootMethod{
		Script: &provisioningv1alpha1.Script{Name: "custom-reboot-script"},
	}
	noAnnotation := live.DeepCopy()
	noAnnotation.Annotations = nil
	falseCondition := live.DeepCopy()
	falseCondition.Status.Conditions[0].Status = metav1.ConditionFalse
	wrongReason := live.DeepCopy()
	wrongReason.Status.Conditions[0].Reason = "SomethingElse"
	noCondition := live.DeepCopy()
	noCondition.Status.Conditions = nil
	deleting := live.DeepCopy()
	now := metav1.Now()
	deleting.DeletionTimestamp = &now

	tests := []struct {
		name string
		node *provisioningv1alpha1.DPUNode
		want bool
	}{
		{name: "nil", node: nil, want: false},
		{name: "live external hold", node: &live, want: true},
		{name: "script method", node: script, want: false},
		{name: "missing DPF annotation", node: noAnnotation, want: false},
		{name: "condition false", node: falseCondition, want: false},
		{name: "different reason", node: wrongReason, want: false},
		{name: "no condition", node: noCondition, want: false},
		{name: "deleting", node: deleting, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := IsLiveRequest(tt.node); got != tt.want {
				t.Fatalf("IsLiveRequest() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestBuildRecord(t *testing.T) {
	host1 := HostSource{
		BMH:   SourceRef{Namespace: "clusters-tenant", Name: "nvd-srv-23", UID: "bmh-23"},
		Node:  "e8-9e-49-91-b1-3e",
		Agent: AgentRef{Namespace: "clusters-tenant", Name: "agent-1", UID: "agent-uid-1"},
		DPUNodes: []provisioningv1alpha1.DPUNode{
			testLiveNode("dpu-node-worker-1b", "mt2536600emj", "2026-12-02T10:00:00Z"),
			testLiveNode("dpu-node-worker-1", "mt2536600emj", "2026-12-02T10:05:00Z"),
		},
	}
	host2 := HostSource{
		BMH:      SourceRef{Namespace: "clusters-tenant", Name: "nvd-srv-24", UID: "bmh-24"},
		Node:     "worker-a",
		Agent:    AgentRef{Namespace: "clusters-tenant", Name: "agent-2", UID: "agent-uid-2"},
		DPUNodes: []provisioningv1alpha1.DPUNode{testLiveNode("dpu-node-worker-2", "mt2", "2026-12-02T11:00:00Z")},
	}
	host3 := HostSource{
		BMH:      SourceRef{Namespace: "clusters-tenant", Name: "nvd-srv-25"},
		Node:     "worker-b",
		DPUNodes: []provisioningv1alpha1.DPUNode{},
	}

	record := BuildRecord(
		[]HostSource{host1, host2, host3},
		[]SourceRef{
			{Namespace: "dpf-operator-system", Name: "z"},
			{Namespace: "dpf-operator-system", Name: "a"},
		},
	)

	if record.Version != RecordVersion {
		t.Fatalf("version = %d, want %d", record.Version, RecordVersion)
	}
	if record.ClusterUID != "" {
		t.Fatalf("BuildRecord set ClusterUID = %q; the reconciler owns it", record.ClusterUID)
	}
	if len(record.Hosts) != 2 {
		t.Fatalf("hosts = %#v, want 2 entries (the host with no live nodes is dropped)", record.Hosts)
	}

	first := record.Hosts[0]
	if first.Node != "e8-9e-49-91-b1-3e" {
		t.Fatalf("first host = %q, want e8-9e-49-91-b1-3e (sorted by node)", first.Node)
	}
	if first.BMH != host1.BMH {
		t.Fatalf("BMH = %#v, want %#v", first.BMH, host1.BMH)
	}
	if first.Agent != host1.Agent {
		t.Fatalf("Agent = %#v, want %#v", first.Agent, host1.Agent)
	}
	if first.Method != "" {
		t.Fatalf("Method = %q, want empty in the pinned DPF API", first.Method)
	}
	if !first.Since.Equal(&metav1.Time{Time: mustParse(t, "2026-12-02T10:00:00Z")}) {
		t.Fatalf("Since = %v, want the earliest transition", first.Since)
	}
	if len(first.DPUNodes) != 2 ||
		first.DPUNodes[0].Name != "dpu-node-worker-1" ||
		first.DPUNodes[1].Name != "dpu-node-worker-1b" {
		t.Fatalf("DPUNodes = %#v, want sorted worker-1, worker-1b", first.DPUNodes)
	}
	if !reflect.DeepEqual(first.DPUDevices, []string{"mt2536600emj"}) {
		t.Fatalf("DPUDevices = %#v, want deduped mt2536600emj", first.DPUDevices)
	}

	if record.Hosts[1].Node != "worker-a" {
		t.Fatalf("second host = %q, want worker-a", record.Hosts[1].Node)
	}
	if len(record.InvalidSources) != 2 ||
		record.InvalidSources[0].Name != "a" ||
		record.InvalidSources[1].Name != "z" {
		t.Fatalf("InvalidSources = %#v, want sorted a, z", record.InvalidSources)
	}
}

func mustParse(t *testing.T, value string) time.Time {
	t.Helper()
	ts, err := time.Parse(time.RFC3339, value)
	if err != nil {
		t.Fatal(err)
	}
	return ts
}

func TestEncodeDecodeRecord(t *testing.T) {
	t.Run("empty record uses arrays", func(t *testing.T) {
		raw, err := EncodeRecord(Record{Version: RecordVersion})
		if err != nil {
			t.Fatal(err)
		}
		var decoded map[string]any
		if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
			t.Fatal(err)
		}
		if hosts, ok := decoded["hosts"].([]any); !ok || len(hosts) != 0 {
			t.Fatalf("hosts = %#v, want []", decoded["hosts"])
		}
		if invalid, ok := decoded["invalidSources"].([]any); !ok || len(invalid) != 0 {
			t.Fatalf("invalidSources = %#v, want []", decoded["invalidSources"])
		}
	})

	t.Run("round trip", func(t *testing.T) {
		want := Record{
			Version:    RecordVersion,
			ClusterUID: "c3137fec",
			Hosts: []Entry{{
				BMH:        SourceRef{Namespace: "clusters-tenant", Name: "nvd-srv-23", UID: "bmh-uid"},
				Node:       "e8-9e-49-91-b1-3e",
				Agent:      AgentRef{Namespace: "clusters-tenant", Name: "agent-1", UID: "agent-uid"},
				DPUNodes:   []SourceRef{{Namespace: "dpf-operator-system", Name: "dpu-node-worker-1", UID: "node-uid"}},
				DPUDevices: []string{"mt2536600emj"},
				Since:      metav1.NewTime(mustParse(t, "2026-12-02T10:00:00Z")),
			}},
			InvalidSources: []SourceRef{{Namespace: "dpf-operator-system", Name: "bad"}},
		}
		raw, err := EncodeRecord(want)
		if err != nil {
			t.Fatal(err)
		}
		got, err := DecodeRecord(raw)
		if err != nil {
			t.Fatal(err)
		}
		// JSON preserves the instant but not the time.Location; compare in UTC.
		got.Hosts[0].Since = metav1.NewTime(got.Hosts[0].Since.UTC())
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("DecodeRecord() = %#v, want %#v", got, want)
		}
	})

	t.Run("over cap", func(t *testing.T) {
		big := Record{Version: RecordVersion}
		for i := 0; i < 4000; i++ {
			big.Hosts = append(big.Hosts, Entry{
				Node: strings.Repeat("n", 100),
				BMH:  SourceRef{Name: strings.Repeat("b", 100)},
			})
		}
		raw, err := EncodeRecord(big)
		if !errors.Is(err, ErrRecordTooLarge) {
			t.Fatalf("EncodeRecord() error = %v, want ErrRecordTooLarge", err)
		}
		if raw != "" {
			t.Fatalf("EncodeRecord() returned %d bytes on overflow, want empty", len(raw))
		}
	})
}
