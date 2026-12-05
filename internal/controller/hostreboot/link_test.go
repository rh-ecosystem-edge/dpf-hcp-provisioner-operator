package hostreboot

import (
	"context"
	"strings"
	"testing"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	provisioningv1alpha1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/hostmapping"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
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

func TestResolveLinkManualAgentContradictoryBMC(t *testing.T) {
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
			"clusterDeploymentName": map[string]any{"name": "other"},
		},
		// The BMH BMC is 10.6.136.2; this Agent says another host.
		"status": map[string]any{
			"inventory": map[string]any{"bmcAddress": "10.6.136.99"},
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
	if !strings.Contains(entry.Reason, "agent-2") || !strings.Contains(entry.Reason, testBMHName) {
		t.Fatalf("reason = %q, want the manual Agent and the discovered host", entry.Reason)
	}
}

func TestResolveLinkManualBMHAlias(t *testing.T) {
	fixture := defaultFixture()
	fixture.live = false
	fixture.bmhSerial = unmappedTestSerial // discovery cannot map the serial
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
	if got := node.Annotations[BMHUIDAnnotation]; got != "bmh-uid" {
		t.Fatalf("uid annotation = %q, want bmh-uid", got)
	}
}

func TestResolveLinkRejectsEvidenceForARecreatedBMH(t *testing.T) {
	fixture := defaultFixture()
	fixture.live = false
	fixture.bmhSerial = unmappedTestSerial // the serial chain no longer finds the BMH
	r, c, _ := newReconciler(t, fixtureObjects(fixture)...)
	setNodeAnnotation(t, c, BMHAnnotation, "clusters-tenant/nvd-srv-23")
	setNodeAnnotation(t, c, BMHUIDAnnotation, "old-bmh-uid")

	entries, err := r.resolveEntries(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	entry := entries[0]
	if entry.Status != StatusUnmapped || entry.Cluster != "" {
		t.Fatalf("entry = %#v, want Unmapped and no tenant; the evidence UID no longer matches", entry)
	}
}

func TestResolveLinkAcceptsEvidenceWithMatchingUID(t *testing.T) {
	fixture := defaultFixture()
	fixture.live = false
	fixture.bmhSerial = unmappedTestSerial
	r, c, _ := newReconciler(t, fixtureObjects(fixture)...)
	setNodeAnnotation(t, c, BMHAnnotation, "clusters-tenant/nvd-srv-23")
	setNodeAnnotation(t, c, BMHUIDAnnotation, "bmh-uid")

	entries, err := r.resolveEntries(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	entry := entries[0]
	if entry.Status != StatusSynced || entry.Cluster != testClusterName {
		t.Fatalf("entry = %#v, want the last-known host attributed through matching evidence", entry)
	}
}

func TestResolveLinkAcceptsEvidenceWithoutAUID(t *testing.T) {
	fixture := defaultFixture()
	fixture.live = false
	fixture.bmhSerial = unmappedTestSerial
	r, c, _ := newReconciler(t, fixtureObjects(fixture)...)
	// Evidence written before the UID annotation existed is still trusted.
	setNodeAnnotation(t, c, BMHAnnotation, "clusters-tenant/nvd-srv-23")

	entries, err := r.resolveEntries(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if entry := entries[0]; entry.Status != StatusSynced || entry.Cluster != testClusterName {
		t.Fatalf("entry = %#v, want legacy evidence trusted", entry)
	}
}

func TestClaimsAnySerial(t *testing.T) {
	bmh := &bmov1alpha1.BareMetalHost{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{
		hostmapping.BMHSerialsAnnotation: "MT1, mt2",
	}}}
	if !claimsAnySerial(bmh, []string{"MT2"}) {
		t.Fatal("a claimed serial was not recognised")
	}
	if claimsAnySerial(bmh, []string{"MT3"}) {
		t.Fatal("an unclaimed serial was not rejected")
	}
	if claimsAnySerial(&bmov1alpha1.BareMetalHost{}, []string{"MT1"}) {
		t.Fatal("an unannotated host no longer claims the serial and must be refreshed")
	}
	if !claimsAnySerial(bmh, nil) {
		t.Fatal("with no serials to compare, the existing evidence must be kept")
	}
}

func TestLinkWriterRefreshesStaleEvidence(t *testing.T) {
	fixture := defaultFixture()
	fixture.live = false
	objs := fixtureObjects(fixture)
	// The recalled host is still live but no longer claims the node's serial.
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
	if got := node.Annotations[BMHAnnotation]; got != "clusters-tenant/nvd-srv-23" {
		t.Fatalf("annotation = %q, want the live discovery to replace stale evidence", got)
	}
}

func TestLinkWriterKeepsEvidenceWhenBothClaimTheSerial(t *testing.T) {
	fixture := defaultFixture()
	fixture.live = false
	objs := fixtureObjects(fixture)
	objs = append(objs, &bmov1alpha1.BareMetalHost{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "other-bmh",
			Namespace: "clusters-tenant",
			Annotations: map[string]string{
				hostmapping.BMHSerialsAnnotation: fixture.serial,
			},
		},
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
		t.Fatalf("annotation = %q, want the existing evidence kept while both hosts claim the serial", got)
	}
}

func TestResolveLinkPrefersLiveDiscoveryOverStaleEvidence(t *testing.T) {
	fixture := defaultFixture()
	fixture.live = false
	objs := fixtureObjects(fixture)
	objs = append(objs, &bmov1alpha1.BareMetalHost{
		ObjectMeta: metav1.ObjectMeta{Name: "other-bmh", Namespace: "clusters-tenant"},
	})
	r, c, _ := newReconciler(t, objs...)
	setNodeAnnotation(t, c, BMHAnnotation, "clusters-tenant/other-bmh")

	entries, err := r.resolveEntries(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	entry := entries[0]
	if entry.Status != StatusSynced || entry.Cluster != testClusterName {
		t.Fatalf("entry = %#v, want Synced in the tenant from live discovery", entry)
	}
	if entry.BMH == nil || entry.BMH.Name != testBMHName {
		t.Fatalf("bmh = %#v, want the discovered BareMetalHost, not the stale evidence", entry.BMH)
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
