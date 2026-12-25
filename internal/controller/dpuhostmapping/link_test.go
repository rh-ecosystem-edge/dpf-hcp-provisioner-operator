package dpuhostmapping

import (
	"context"
	"strings"
	"testing"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	operatorv1alpha1 "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/api/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

const unmappedTestSerial = "OTHER"

func resolveOne(t *testing.T, fixture hostFixture) operatorv1alpha1.DPUHostMapping {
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

func TestResolveLinkExplicitAssociationDoesNotNeedDiscovery(t *testing.T) {
	fixture := defaultFixture()
	fixture.live = false
	fixture.deviceNotReady = true
	fixture.omitObservedSerial = true
	fixture.bmhDPUNode = testDPUNodeName
	entry := resolveOne(t, fixture)
	if mappedReason(&entry) != ReasonSynced || entry.Status.Cluster != testClusterName {
		t.Fatalf("entry = %#v, want Synced in tenant", entry)
	}
	if entry.Status.AgentRef == nil || entry.Status.AgentRef.Name != "agent-1" {
		t.Fatalf("agent = %#v", entry.Status.AgentRef)
	}
	if entry.Status.BareMetalHostRef == nil || entry.Status.BareMetalHostRef.Name != testBMHName {
		t.Fatalf("bmh = %#v, want the explicitly associated BMH", entry.Status.BareMetalHostRef)
	}
}

func TestResolveLinkExplicitAssociationWithMissingAgent(t *testing.T) {
	fixture := defaultFixture()
	fixture.live = false
	fixture.omitAgent = true
	fixture.bmhDPUNode = testDPUNodeName
	entry := resolveOne(t, fixture)
	if mappedReason(&entry) != ReasonAgentMissing || entry.Status.Cluster != "" || entry.Status.BareMetalHostRef == nil || entry.Status.BareMetalHostRef.Name != testBMHName {
		t.Fatalf("entry = %#v, want AgentMissing with the explicit BMH and no tenant", entry)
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
	if mappedReason(&entry) != ReasonAmbiguous || entry.Status.Cluster != "" {
		t.Fatalf("entry = %#v, want Ambiguous and no tenant when two Agents claim the BMH", entry)
	}
	if entry.Status.BareMetalHostRef == nil || entry.Status.BareMetalHostRef.Name != testBMHName {
		t.Fatalf("bmh = %#v, want the discovered host to stay visible", entry.Status.BareMetalHostRef)
	}
}

func TestResolveLinkAgentUnbound(t *testing.T) {
	fixture := defaultFixture()
	fixture.live = false
	fixture.agentUnbound = true
	entry := resolveOne(t, fixture)
	if mappedReason(&entry) != ReasonAgentUnbound || entry.Status.Cluster != "" {
		t.Fatalf("entry = %#v, want AgentUnbound and no tenant", entry)
	}
	if entry.Status.BareMetalHostRef == nil || entry.Status.BareMetalHostRef.Name != testBMHName || entry.Status.AgentMachineRef != nil {
		t.Fatalf("entry = %#v, want host from the Agent label and no machine chain", entry)
	}
}

func TestResolveLinkExplicitAssociationBypassesFirmware(t *testing.T) {
	fixture := defaultFixture()
	fixture.live = false
	fixture.bmhDPUNode = testDPUNodeName
	fixture.hfcSerial = unmappedTestSerial
	r, _ := newReconcilerWithInterceptor(t, interceptor.Funcs{
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			if _, ok := list.(*bmov1alpha1.HostFirmwareComponentsList); ok {
				t.Fatal("an explicit association must not read firmware inventory")
			}
			return c.List(ctx, list, opts...)
		},
	}, fixtureObjects(fixture)...)

	entries, err := r.resolveEntries(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	entry := entries[0]
	if mappedReason(&entry) != ReasonSynced || entry.Status.Cluster != testClusterName || entry.Status.TenantNodeName != testNodeName || entry.Status.BareMetalHostRef == nil {
		t.Fatalf("entry = %#v, want the explicit BMH and tenant Node", entry)
	}
}

// An explicit association does not wait for the device to be Ready or for an
// observed serial.
func TestResolveLinkExplicitAssociationDoesNotWaitForTheDevice(t *testing.T) {
	fixture := defaultFixture()
	fixture.live = false
	fixture.deviceNotReady = true
	fixture.omitObservedSerial = true
	fixture.bmhDPUNode = testDPUNodeName
	entry := resolveOne(t, fixture)
	if mappedReason(&entry) != ReasonSynced || entry.Status.TenantNodeName != testNodeName || entry.Status.BareMetalHostRef == nil {
		t.Fatalf("entry = %#v, want Synced through the explicit association", entry)
	}
}

// A present but empty annotation and a claim for a node that does not exist
// are invalid. They never use firmware inventory to bypass the BMH.
func TestResolveLinkMalformedOrDanglingClaimDoesNotFallBack(t *testing.T) {
	for _, value := range []string{"", "   ", "missing-node"} {
		t.Run(value, func(t *testing.T) {
			fixture := defaultFixture()
			fixture.bmhAnnotationPresent = true
			fixture.bmhDPUNode = value
			entry := resolveOne(t, fixture)
			if mappedReason(&entry) != ReasonUnmapped || entry.Status.Cluster != "" || entry.Status.BareMetalHostRef != nil || entry.Status.TenantNodeName != "" {
				t.Fatalf("entry = %#v, want Unmapped without a firmware fallback", entry)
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

			obj := findProjection(t, c, testDeviceName)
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
			if obj.Status.TenantNodeName != testNodeName {
				t.Fatalf("node = %q, want %q", obj.Status.TenantNodeName, testNodeName)
			}
		})
	}
}

func TestMachineInfrastructureIdentity(t *testing.T) {
	for _, tc := range []struct {
		field, value, want string
	}{
		{"spec.infrastructureRef.namespace", "", ReasonSynced},
		{"spec.infrastructureRef.namespace", "another-hcp", ReasonInvalid},
		{"spec.infrastructureRef.kind", "OtherMachine", ReasonInvalid},
		{"spec.infrastructureRef.apiVersion", "other.example.com/v1beta1", ReasonInvalid},
		{"spec.infrastructureRef.apiVersion", "capi-provider.agent-install.openshift.io/v1beta2", ReasonSynced},
		{"spec.providerID", "agent://old-agent", ReasonInvalid},
		{"spec.providerID", "", ReasonSynced},
	} {
		t.Run(tc.field+"="+tc.value, func(t *testing.T) {
			objs := fixtureObjects(defaultFixture())
			for _, o := range objs {
				if o.GetObjectKind().GroupVersionKind() != machineGVK {
					continue
				}
				data := o.(*unstructured.Unstructured).Object
				path := strings.Split(tc.field, ".")
				if tc.value == "" {
					unstructured.RemoveNestedField(data, path...)
				} else if err := unstructured.SetNestedField(data, tc.value, path...); err != nil {
					t.Fatal(err)
				}
			}
			r, c := newReconciler(t, objs...)
			reconcileProjection(t, r)
			m := findProjection(t, c, testDeviceName)
			if mappedReason(m) != tc.want || (tc.want == ReasonInvalid && m.Status.TenantNodeName != "") {
				t.Fatalf("want %s, got %#v", tc.want, m.Status)
			}
			if tc.field == "spec.infrastructureRef.apiVersion" && tc.want == ReasonSynced && (m.Status.AgentMachineRef == nil || m.Status.AgentMachineRef.APIVersion != tc.value) {
				t.Fatalf("unexpected reference: %#v", m.Status.AgentMachineRef)
			}
		})
	}
}
