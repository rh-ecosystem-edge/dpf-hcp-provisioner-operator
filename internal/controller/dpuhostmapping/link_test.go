package dpuhostmapping

import (
	"context"
	"testing"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	provisioningv1alpha1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	operatorv1alpha1 "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/api/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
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
	r, _ := newReconciler(t, fixtureObjects(fixture)...)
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
	r, c := newReconciler(t, fixtureObjects(fixture)...)
	setNodeAnnotation(t, c, AgentAnnotation, "clusters-tenant/agent-1")

	entries, err := r.resolveEntries(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	entry := entries[0]
	if entry.Reason != ReasonSynced || entry.Cluster != testClusterName {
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
	r, c := newReconciler(t, fixtureObjects(fixture)...)
	setNodeAnnotation(t, c, AgentAnnotation, "clusters-tenant/missing")

	entries, err := r.resolveEntries(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	entry := entries[0]
	if entry.Reason != ReasonAgentMissing || entry.Cluster != "" || entry.BMH != nil || entry.Host != "" {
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
	r, _ := newReconciler(t, objs...)

	entries, err := r.resolveEntries(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	entry := entries[0]
	if entry.Reason != ReasonAmbiguous || entry.Cluster != "" {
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
	if entry.Reason != ReasonAgentUnbound || entry.Cluster != "" {
		t.Fatalf("entry = %#v, want AgentUnbound and no tenant", entry)
	}
	if entry.Host != testBMHName || entry.AgentMachine != nil {
		t.Fatalf("entry = %#v, want host from the Agent label and no machine chain", entry)
	}
}

func TestResolveLinkManualAgentBypassesBMH(t *testing.T) {
	fixture := defaultFixture()
	fixture.live = false
	fixture.agentBMHLabel = "other-bmh"
	r, c := newReconcilerWithInterceptor(t, interceptor.Funcs{
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			if _, ok := list.(*bmov1alpha1.BareMetalHostList); ok {
				t.Fatal("an Agent override must not look up BMH serial claims")
			}
			return c.List(ctx, list, opts...)
		},
	}, fixtureObjects(fixture)...)
	setNodeAnnotation(t, c, AgentAnnotation, "clusters-tenant/agent-1")

	entries, err := r.resolveEntries(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	entry := entries[0]
	if entry.Reason != ReasonSynced || entry.Cluster != testClusterName || entry.Node != testNodeName || entry.Host != "other-bmh" || entry.BMH != nil {
		t.Fatalf("entry = %#v, want the manual Agent's host label and tenant Node, without a BMH ref", entry)
	}
}

func TestResolveLinkMalformedOverrideDoesNotFallBack(t *testing.T) {
	for _, value := range []string{"", "agent-1", "clusters-tenant/agent-1/extra"} {
		t.Run(value, func(t *testing.T) {
			r, c := newReconciler(t, fixtureObjects(defaultFixture())...)
			setNodeAnnotation(t, c, AgentAnnotation, value)
			entries, err := r.resolveEntries(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if entry := entries[0]; entry.Reason != ReasonInvalid || entry.Cluster != "" || entry.BMH != nil || entry.Node != "" {
				t.Fatalf("entry = %#v, want Invalid without a fallback mapping", entry)
			}
		})
	}
}

// On HyperShift the Agents live in HostedCluster.spec.platform.agent.agentNamespace,
// often a shared hardware namespace, while cluster-api-provider-agent copies the
// ClusterDeployment reference from the AgentCluster in the hosted control-plane
// namespace. The tenant is the ClusterDeployment name; its namespace is not
// checked.
func TestProjectAttributesAnAgentBoundFromAnotherNamespace(t *testing.T) {
	const (
		hardwareNamespace = "hardware"
		hcpNamespace      = "clusters-foo"
		tenant            = "foo"
	)
	tests := []struct {
		name string
		// dropBindingNamespace leaves the namespace out of clusterDeploymentName.
		dropBindingNamespace bool
	}{
		{name: "binding in the hosted control-plane namespace"},
		{name: "binding without a namespace", dropBindingNamespace: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fixture := defaultFixture()
			fixture.hostNamespace = hardwareNamespace
			fixture.machineNamespace = hcpNamespace
			fixture.mcName = tenant
			objs := fixtureObjects(fixture)
			if test.dropBindingNamespace {
				for _, obj := range objs {
					if agent, ok := obj.(*unstructured.Unstructured); ok && agent.GetKind() == agentGVK.Kind {
						unstructured.RemoveNestedField(agent.Object, "spec", "clusterDeploymentName", "namespace")
					}
				}
			}
			r, c := newReconciler(t, objs...)
			reconcileProjection(t, r)

			obj := findProjection(t, c, testDPUName)
			if obj == nil {
				t.Fatalf("projections = %#v, want the DPU row", managedProjections(t, c))
			}
			mapped := condition(t, obj, operatorv1alpha1.DPUHostMappingConditionMapped)
			if mapped.Status != metav1.ConditionTrue || mapped.Reason != ReasonSynced {
				t.Fatalf("Mapped = %s/%s (%s), want True/Synced", mapped.Status, mapped.Reason, mapped.Message)
			}
			if obj.Status.Cluster != tenant || obj.Labels[clusterLabel] != tenant {
				t.Fatalf("cluster = %q label = %q, want %q", obj.Status.Cluster, obj.Labels[clusterLabel], tenant)
			}
			if ref := obj.Status.AgentRef; ref == nil || ref.Namespace != hardwareNamespace {
				t.Fatalf("agentRef = %#v, want the Agent in %s", ref, hardwareNamespace)
			}
			if ref := obj.Status.MachineRef; ref == nil || ref.Namespace != hcpNamespace {
				t.Fatalf("machineRef = %#v, want the Machine in %s", ref, hcpNamespace)
			}
			if obj.Status.Node != testNodeName {
				t.Fatalf("node = %q, want %q", obj.Status.Node, testNodeName)
			}
		})
	}
}

// Two DPUs on one DPUNode are one host: one may still have the BMH object while
// the other only has the Agent label naming it. Both must produce the same
// identity, or the member-agreement guard reports a false conflict.
func TestHostIdentityMatchesWithAndWithoutTheBMHObject(t *testing.T) {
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
