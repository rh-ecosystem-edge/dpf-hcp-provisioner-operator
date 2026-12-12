package dpuhostmapping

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
	// The annotation alone decides; the condition DPF sets with it is
	// descriptive and must not gate the signal.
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
		{name: "annotation without a condition", node: &live, want: true},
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
		t.Fatal("liveSince() = false for the DPF wait condition")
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

func mustParse(t *testing.T, value string) time.Time {
	t.Helper()
	ts, err := time.Parse(time.RFC3339, value)
	if err != nil {
		t.Fatal(err)
	}
	return ts
}
