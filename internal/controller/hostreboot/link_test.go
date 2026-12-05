package hostreboot

import (
	"context"
	"testing"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	provisioningv1alpha1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	testDPUNodeNamespace = "dpf-operator-system"
	unmappedTestSerial   = "OTHER"
)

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

func TestResolveLinkAmbiguousAgentsStayUnattributed(t *testing.T) {
	fixture := defaultFixture()
	fixture.live = false
	objs := fixtureObjects(fixture)
	objs = append(objs, &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": agentGVK.GroupVersion().String(),
		"kind":       agentGVK.Kind,
		"metadata": map[string]any{
			"name":      "agent-2",
			"namespace": "clusters-tenant",
			"labels":    map[string]any{agentBMHLabel: testBMHName},
		},
		"spec": map[string]any{
			"clusterDeploymentName": map[string]any{
				"name":      "other",
				"namespace": "clusters-tenant",
			},
		},
	}})
	r, _, _ := newReconciler(t, objs...)

	entries, err := r.resolveEntries(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	entry := entries[0]
	if entry.Status != StatusAmbiguous || entry.Cluster != "" {
		t.Fatalf("entry = %#v, want Ambiguous and no tenant when two Agents claim the BMH", entry)
	}
	if entry.BMH == nil || entry.BMH.Name != testBMHName {
		t.Fatalf("bmh = %#v, want the discovered host to stay visible", entry.BMH)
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

func TestResolveLinkManualAgentMustMatchTheDiscoveredHost(t *testing.T) {
	fixture := defaultFixture()
	fixture.live = false
	fixture.agentBMHLabel = "other-bmh"
	r, c, _ := newReconciler(t, fixtureObjects(fixture)...)
	setNodeAnnotation(t, c, AgentAnnotation, "clusters-tenant/agent-1")

	entries, err := r.resolveEntries(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	entry := entries[0]
	if entry.Status != StatusAmbiguous || entry.Cluster != "" {
		t.Fatalf("entry = %#v, want Ambiguous and no tenant when the manual Agent belongs to another host", entry)
	}
}

func TestResolveLinkRejectsClusterBindingOutsideTheAgentNamespace(t *testing.T) {
	fixture := defaultFixture()
	fixture.live = false
	fixture.agentClusterNamespace = "another-namespace"
	entry := resolveOne(t, fixture)
	if entry.Status != StatusInvalid || entry.Cluster != "" {
		t.Fatalf("entry = %#v, want Invalid and no tenant", entry)
	}
}

func TestResolveLinkRequiresTheClusterBindingNamespace(t *testing.T) {
	fixture := defaultFixture()
	fixture.live = false
	fixture.omitClusterNamespace = true
	entry := resolveOne(t, fixture)
	if entry.Status != StatusInvalid || entry.Cluster != "" {
		t.Fatalf("entry = %#v, want Invalid and no tenant when the binding has no namespace", entry)
	}
}

// Two DPUs on one DPUNode are one host: one may still have the BMH object while
// the other only has the Agent label naming it. Both must produce the same
// identity, or the member-agreement guard reports a false conflict.
func TestHostIdentityMatchesWithAndWithoutTheBMHObject(t *testing.T) {
	bmh := &bmov1alpha1.BareMetalHost{
		ObjectMeta: metav1.ObjectMeta{Namespace: "clusters-tenant", Name: testBMHName},
	}
	agent := newUnstructured(agentGVK)
	agent.SetNamespace("clusters-tenant")
	agent.SetName("agent-1")

	withObject := hostLink{bmh: bmh, agent: agent, host: testBMHName, cluster: "tenant"}
	labelOnly := hostLink{agent: agent, host: testBMHName, cluster: "tenant"}
	if linkIdentity(withObject) != linkIdentity(labelOnly) {
		t.Fatalf("identities differ: %q vs %q", linkIdentity(withObject), linkIdentity(labelOnly))
	}

	entryWithObject := HostMapEntry{
		Cluster: "tenant",
		Host:    testBMHName,
		BMH:     &SourceRef{Namespace: "clusters-tenant", Name: testBMHName},
		Agent:   &SourceRef{Namespace: "clusters-tenant", Name: "agent-1"},
	}
	entryLabelOnly := HostMapEntry{
		Cluster: "tenant",
		Host:    testBMHName,
		Agent:   &SourceRef{Namespace: "clusters-tenant", Name: "agent-1"},
	}
	if entryIdentity(entryWithObject) != entryIdentity(entryLabelOnly) {
		t.Fatalf("entry identities differ: %q vs %q",
			entryIdentity(entryWithObject), entryIdentity(entryLabelOnly))
	}
}
