package hostreboot

import (
	"context"
	"strings"
	"testing"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	provisioningv1alpha1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const testDPUNodeNamespace = "dpf-operator-system"

func setNodeAnnotation(t *testing.T, c client.Client, key, value string) {
	t.Helper()
	var node provisioningv1alpha1.DPUNode
	keyObj := types.NamespacedName{Namespace: testDPUNodeNamespace, Name: "dpu-node-worker-1"}
	if err := c.Get(context.Background(), keyObj, &node); err != nil {
		t.Fatal(err)
	}
	if node.Annotations == nil {
		node.Annotations = map[string]string{}
	}
	node.Annotations[key] = value
	if err := c.Update(context.Background(), &node); err != nil {
		t.Fatal(err)
	}
}

func resolveOne(t *testing.T, fixture hostFixture) HostMapEntry {
	t.Helper()
	r, _, _ := newReconciler(t, fixtureObjects(fixture)...)
	entries, err := r.resolveEntries(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("entries = %#v, want one", entries)
	}
	return entries[0]
}

func TestResolveLinkManualAgentWithoutBMH(t *testing.T) {
	fixture := defaultFixture()
	fixture.live = false
	fixture.omitBMH = true
	r, c, _ := newReconciler(t, fixtureObjects(fixture)...)
	setNodeAnnotation(t, c, AgentAnnotation, "clusters-tenant/agent-1")

	entries, err := r.resolveEntries(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	entry := entries[0]
	if entry.Status != StatusSynced || entry.Cluster != testClusterName {
		t.Fatalf("entry = %#v, want Synced in tenant", entry)
	}
	if entry.Agent == nil || entry.Agent.Name != "agent-1" {
		t.Fatalf("agent = %#v", entry.Agent)
	}
	if entry.BMH != nil {
		t.Fatalf("bmh = %#v, want nil without a BMH object", entry.BMH)
	}
	if entry.Host != testBMHName {
		t.Fatalf("host = %q, want the Agent's bmh label", entry.Host)
	}
}

func TestResolveLinkManualAgentMissing(t *testing.T) {
	fixture := defaultFixture()
	fixture.live = false
	r, c, _ := newReconciler(t, fixtureObjects(fixture)...)
	setNodeAnnotation(t, c, AgentAnnotation, "clusters-tenant/missing")

	entries, err := r.resolveEntries(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	entry := entries[0]
	if entry.Status != StatusAgentMissing || entry.Cluster != "" {
		t.Fatalf("entry = %#v, want AgentMissing and no tenant", entry)
	}
}

func TestResolveLinkManualAgentConflictsWithDiscovery(t *testing.T) {
	fixture := defaultFixture()
	fixture.live = false
	objs := fixtureObjects(fixture)
	objs = append(objs, &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": agentGVK.GroupVersion().String(),
		"kind":       agentGVK.Kind,
		"metadata": map[string]any{
			"name":      "agent-2",
			"namespace": "clusters-tenant",
		},
		"spec": map[string]any{
			"clusterDeploymentName": map[string]any{"name": "other"},
		},
	}})
	r, c, _ := newReconciler(t, objs...)
	setNodeAnnotation(t, c, AgentAnnotation, "clusters-tenant/agent-2")

	entries, err := r.resolveEntries(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	entry := entries[0]
	if entry.Status != StatusAmbiguous || entry.Cluster != "" {
		t.Fatalf("entry = %#v, want Ambiguous and no tenant", entry)
	}
	if !strings.Contains(entry.Reason, "agent-2") || !strings.Contains(entry.Reason, "agent-1") {
		t.Fatalf("reason = %q, want both Agents", entry.Reason)
	}
}

func TestResolveLinkManualBMHAlias(t *testing.T) {
	fixture := defaultFixture()
	fixture.live = false
	fixture.bmhSerial = "OTHER" // discovery cannot map the serial
	r, c, _ := newReconciler(t, fixtureObjects(fixture)...)
	setNodeAnnotation(t, c, BMHAnnotation, "clusters-tenant/nvd-srv-23")

	entries, err := r.resolveEntries(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	entry := entries[0]
	if entry.Status != StatusSynced || entry.Cluster != testClusterName {
		t.Fatalf("entry = %#v, want the manual BMH to resolve the Agent", entry)
	}
	if entry.BMH == nil || entry.BMH.Name != testBMHName {
		t.Fatalf("bmh = %#v", entry.BMH)
	}
}

func TestResolveLinkManualBMHWithoutAgent(t *testing.T) {
	fixture := defaultFixture()
	fixture.live = false
	fixture.omitAgent = true
	r, c, _ := newReconciler(t, fixtureObjects(fixture)...)
	setNodeAnnotation(t, c, BMHAnnotation, "clusters-tenant/nvd-srv-23")

	entries, err := r.resolveEntries(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	entry := entries[0]
	if entry.Status != StatusAgentMissing || entry.Cluster != "" {
		t.Fatalf("entry = %#v, want AgentMissing and no tenant", entry)
	}
	if entry.Host != testBMHName {
		t.Fatalf("host = %q, want the manual BMH name", entry.Host)
	}
}

func TestResolveLinkAgentUnbound(t *testing.T) {
	fixture := defaultFixture()
	fixture.live = false
	fixture.agentUnbound = true
	entry := resolveOne(t, fixture)
	if entry.Status != StatusAgentUnbound || entry.Cluster != "" {
		t.Fatalf("entry = %#v, want AgentUnbound and no tenant", entry)
	}
	if entry.Host != testBMHName || entry.AgentMachine != nil {
		t.Fatalf("entry = %#v, want host from the Agent label and no machine chain", entry)
	}
}

func TestResolveLinkTreatsUnspecifiedAgentBMCAsUnknown(t *testing.T) {
	fixture := defaultFixture()
	fixture.live = false
	fixture.agentBMC = "0.0.0.0"
	entry := resolveOne(t, fixture)
	if entry.Status != StatusSynced {
		t.Fatalf("status = %q, want Synced; 0.0.0.0 is unknown, not contradictory", entry.Status)
	}
}

func TestLinkWriterRecordsTheDiscoveredBMH(t *testing.T) {
	fixture := defaultFixture()
	fixture.live = false
	r, c, _ := newReconciler(t, fixtureObjects(fixture)...)
	writer := &LinkWriter{Reconciler: r}

	if _, err := writer.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{
		Namespace: testDPUNodeNamespace,
		Name:      "dpu-node-worker-1",
	}}); err != nil {
		t.Fatal(err)
	}

	var node provisioningv1alpha1.DPUNode
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: testDPUNodeNamespace, Name: "dpu-node-worker-1"}, &node); err != nil {
		t.Fatal(err)
	}
	if got := node.Annotations[BMHAnnotation]; got != "clusters-tenant/nvd-srv-23" {
		t.Fatalf("annotation = %q, want clusters-tenant/nvd-srv-23", got)
	}
}

func TestLinkWriterKeepsLiveEvidence(t *testing.T) {
	fixture := defaultFixture()
	fixture.live = false
	objs := fixtureObjects(fixture)
	objs = append(objs, &bmov1alpha1.BareMetalHost{
		ObjectMeta: metav1.ObjectMeta{Name: "other-bmh", Namespace: "clusters-tenant"},
	})
	r, c, _ := newReconciler(t, objs...)
	setNodeAnnotation(t, c, BMHAnnotation, "clusters-tenant/other-bmh")
	writer := &LinkWriter{Reconciler: r}

	if _, err := writer.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{
		Namespace: testDPUNodeNamespace,
		Name:      "dpu-node-worker-1",
	}}); err != nil {
		t.Fatal(err)
	}

	var node provisioningv1alpha1.DPUNode
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: testDPUNodeNamespace, Name: "dpu-node-worker-1"}, &node); err != nil {
		t.Fatal(err)
	}
	if got := node.Annotations[BMHAnnotation]; got != "clusters-tenant/other-bmh" {
		t.Fatalf("annotation = %q, want the existing live evidence", got)
	}
}
