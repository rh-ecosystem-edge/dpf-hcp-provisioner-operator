package hostreboot

import (
	"reflect"
	"testing"
	"time"

	provisioningv1alpha1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/hostmapping"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

const testNodeName = "e8-9e-49-91-b1-3e"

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
	if got := hostmapping.NormalizeSerial("  mt2536600emj "); got != "MT2536600EMJ" {
		t.Fatalf("hostmapping.NormalizeSerial() = %q, want MT2536600EMJ", got)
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
			got := hostmapping.ParseSerials(tt.raw)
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
	// The pinned DPF sets only the annotation on the DPUNode; the condition,
	// when present, is descriptive and must not gate the signal.
	live.Status.Conditions = nil

	script := live.DeepCopy()
	script.Spec.NodeRebootMethod = &provisioningv1alpha1.NodeRebootMethod{
		Script: &provisioningv1alpha1.Script{Name: "custom-reboot-script"},
	}
	noAnnotation := live.DeepCopy()
	noAnnotation.Annotations = nil
	falseCondition := live.DeepCopy()
	falseCondition.Status.Conditions = []metav1.Condition{{
		Type:   string(provisioningv1alpha1.DPUNodeConditionRebootInProgress),
		Status: metav1.ConditionFalse,
		Reason: ReasonWaitForExternalReboot,
	}}
	deleting := live.DeepCopy()
	now := metav1.Now()
	deleting.DeletionTimestamp = &now

	tests := []struct {
		name string
		node *provisioningv1alpha1.DPUNode
		want bool
	}{
		{name: "nil", node: nil, want: false},
		{name: "pinned DPF annotation without a condition", node: &live, want: true},
		{name: "descriptive condition does not gate", node: falseCondition, want: true},
		{name: "script method", node: script, want: false},
		{name: "missing DPF annotation", node: noAnnotation, want: false},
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

func TestLiveSince(t *testing.T) {
	live := testLiveNode("dpu-node-worker-1", "mt2536600emj", "2026-12-02T10:00:00Z")
	if _, ok := liveSince(&live); !ok {
		t.Fatal("liveSince() = false for the newer-DPF wait condition")
	}

	idle := live.DeepCopy()
	idle.Status.Conditions[0].Status = metav1.ConditionFalse
	if _, ok := liveSince(idle); ok {
		t.Fatal("liveSince() used the idle DPUNode condition")
	}

	wrongReason := live.DeepCopy()
	wrongReason.Status.Conditions[0].Reason = "DPUNodeRebootInProgress"
	if _, ok := liveSince(wrongReason); ok {
		t.Fatal("liveSince() used an unrelated condition reason")
	}
}

func TestRebootedSince(t *testing.T) {
	since := mustParse(t, "2026-12-02T10:00:00Z")
	dpu := &provisioningv1alpha1.DPU{
		Status: provisioningv1alpha1.DPUStatus{Conditions: []metav1.Condition{{
			Type:               string(provisioningv1alpha1.DPUCondRebooted),
			Status:             metav1.ConditionFalse,
			Reason:             ReasonWaitingForManualPowerCycleOrReboot,
			LastTransitionTime: metav1.NewTime(since),
		}}},
	}
	got, ok := rebootedSince(dpu)
	if !ok || !got.Equal(&metav1.Time{Time: since}) {
		t.Fatalf("rebootedSince() = %v, %v; want %v", got, ok, since)
	}

	ready := dpu.DeepCopy()
	ready.Status.Conditions[0].Reason = "Rebooted"
	if _, ok := rebootedSince(ready); ok {
		t.Fatal("rebootedSince() used a completed reboot condition")
	}
}

func TestSummarizeHosts(t *testing.T) {
	hosts := []HostSource{
		{BMH: SourceRef{Namespace: "clusters-tenant", Name: "nvd-srv-23"}, Node: testNodeName, Agent: SourceRef{Namespace: "clusters-tenant", Name: "agent-1"}},
		// A second DPU on the same host must not add a row.
		{BMH: SourceRef{Namespace: "clusters-tenant", Name: "nvd-srv-23"}, Node: testNodeName, Agent: SourceRef{Namespace: "clusters-tenant", Name: "agent-1"}},
		{BMH: SourceRef{Namespace: "clusters-tenant", Name: "nvd-srv-24"}, Node: "worker-a"},
		// A BMH-less host grouped by its Agent.
		{Agent: SourceRef{Namespace: "clusters-tenant", Name: "agent-2"}, Node: "worker-b"},
		{Agent: SourceRef{Namespace: "clusters-tenant", Name: "agent-2"}, Node: "worker-b"},
	}

	summary := summarizeHosts(hosts, []SourceRef{{Name: "z"}, {Name: "a"}})
	if summary.Hosts != 3 {
		t.Fatalf("hosts = %d, want 3", summary.Hosts)
	}
	if summary.Invalid != 2 {
		t.Fatalf("invalid = %d, want 2", summary.Invalid)
	}
	want := []string{testNodeName, "worker-a", "worker-b"}
	if !reflect.DeepEqual(summary.Nodes, want) {
		t.Fatalf("nodes = %#v, want %#v", summary.Nodes, want)
	}
}

func TestSummarizeHostsKeepsBMHLessHostsApart(t *testing.T) {
	summary := summarizeHosts([]HostSource{
		{Agent: SourceRef{Namespace: "clusters-tenant", Name: "agent-a"}, Node: "worker-a"},
		{Agent: SourceRef{Namespace: "clusters-tenant", Name: "agent-b"}, Node: "worker-b"},
	}, nil)
	if summary.Hosts != 2 {
		t.Fatalf("hosts = %d, want two; hosts without a BMH must not merge", summary.Hosts)
	}

	// Without a BMH or Agent, the node is the identity.
	nodeOnly := summarizeHosts([]HostSource{
		{Node: "worker-c"},
		{Node: "worker-c"},
	}, nil)
	if nodeOnly.Hosts != 1 {
		t.Fatalf("hosts = %d, want one for the same node", nodeOnly.Hosts)
	}

	// An identity-free source still gets its own row.
	anonymous := summarizeHosts([]HostSource{{}, {}}, nil)
	if anonymous.Hosts != 2 {
		t.Fatalf("hosts = %d, want two identity-free rows", anonymous.Hosts)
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
