package dpuhostmapping

import (
	"context"
	"errors"
	"reflect"
	"testing"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	operatorv1alpha1 "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/api/v1alpha1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

const testClusterName = "tenant"

func mappedDetail(obj *operatorv1alpha1.DPUHostMapping) string {
	if condition := meta.FindStatusCondition(obj.Status.Conditions, operatorv1alpha1.DPUHostMappingConditionMapped); condition != nil {
		return condition.Message
	}
	return ""
}

func TestResolveMappingsStatuses(t *testing.T) {
	tests := []struct {
		name        string
		mutate      func(*hostFixture)
		wantStatus  string
		wantCluster string
		check       func(*testing.T, operatorv1alpha1.DPUHostMapping)
	}{
		{
			name:        "synced",
			mutate:      func(f *hostFixture) { f.rebootRequested = false },
			wantStatus:  ReasonSynced,
			wantCluster: testClusterName,
			check: func(t *testing.T, entry operatorv1alpha1.DPUHostMapping) {
				if entry.Status.BareMetalHostRef == nil || entry.Status.BareMetalHostRef.Name != testBMHName {
					t.Fatalf("bmh = %#v", entry.Status.BareMetalHostRef)
				}
				if entry.Status.AgentRef == nil || entry.Status.AgentRef.Name != "agent-1" {
					t.Fatalf("agent = %#v", entry.Status.AgentRef)
				}
				if entry.Status.MachineRef == nil || entry.Status.MachineRef.Name != "tenant-workers-zjx7t-6xq4z" {
					t.Fatalf("machine = %#v", entry.Status.MachineRef)
				}
				if entry.Status.TenantNodeName != testNodeName {
					t.Fatalf("node = %q", entry.Status.TenantNodeName)
				}
			},
		},
		{
			name:        "reboot required",
			mutate:      func(f *hostFixture) {},
			wantStatus:  ReasonSynced,
			wantCluster: testClusterName,
			check: func(t *testing.T, entry operatorv1alpha1.DPUHostMapping) {
				reboot := condition(t, &entry, operatorv1alpha1.DPUHostMappingConditionRebootRequired)
				if reboot.LastTransitionTime.IsZero() {
					t.Fatal("request time missing for an external reboot")
				}
				if reboot.Status != metav1.ConditionTrue {
					t.Fatalf("RebootRequired = %s, want True", reboot.Status)
				}
			},
		},
		{
			name: "unmapped serial",
			mutate: func(f *hostFixture) {
				// The firmware inventory lists other serials, not this card's.
				f.hfcSerial = unmappedTestSerial
				f.rebootRequested = false
			},
			wantStatus:  ReasonUnmapped,
			wantCluster: "",
			check: func(t *testing.T, entry operatorv1alpha1.DPUHostMapping) {
				if entry.Status.BareMetalHostRef != nil || entry.Status.AgentRef != nil {
					t.Fatalf("unexpected refs: %#v", entry)
				}
			},
		},
		{
			name:        "ambiguous bmh",
			mutate:      func(f *hostFixture) { f.extraBMH = true; f.rebootRequested = false },
			wantStatus:  ReasonAmbiguous,
			wantCluster: "",
		},
		{
			name:        "agent missing",
			mutate:      func(f *hostFixture) { f.omitAgent = true; f.rebootRequested = false },
			wantStatus:  ReasonAgentMissing,
			wantCluster: "",
			check: func(t *testing.T, entry operatorv1alpha1.DPUHostMapping) {
				if entry.Status.BareMetalHostRef == nil || entry.Status.AgentRef != nil {
					t.Fatalf("refs = %#v", entry)
				}
			},
		},
		{
			name:        "agent unbound",
			mutate:      func(f *hostFixture) { f.agentUnbound = true; f.rebootRequested = false },
			wantStatus:  ReasonAgentUnbound,
			wantCluster: "",
			check: func(t *testing.T, entry operatorv1alpha1.DPUHostMapping) {
				if entry.Status.AgentRef == nil {
					t.Fatalf("agent = %#v", entry.Status.AgentRef)
				}
				if entry.Status.BareMetalHostRef == nil || entry.Status.BareMetalHostRef.Name != testBMHName {
					t.Fatalf("bmh = %#v, want the Agent's bmh label", entry.Status.BareMetalHostRef)
				}
				if entry.Status.AgentMachineRef != nil || entry.Status.MachineRef != nil {
					t.Fatalf("machine chain should not be traversed: %#v", entry)
				}
			},
		},
		{
			name:        "agent unbound and machine chain broken",
			mutate:      func(f *hostFixture) { f.agentUnbound = true; f.omitMachine = true; f.rebootRequested = false },
			wantStatus:  ReasonAgentUnbound,
			wantCluster: "",
			check: func(t *testing.T, entry operatorv1alpha1.DPUHostMapping) {
				// The tenant is resolved before the chain, so the missing
				// Machine never competes with AgentUnbound.
				if entry.Status.AgentMachineRef != nil || entry.Status.MachineRef != nil {
					t.Fatalf("machine chain should not be traversed: %#v", entry)
				}
			},
		},
		{
			name:        "node joining",
			mutate:      func(f *hostFixture) { f.omitNodeRef = true; f.rebootRequested = false },
			wantStatus:  ReasonNodeJoining,
			wantCluster: testClusterName,
			check: func(t *testing.T, entry operatorv1alpha1.DPUHostMapping) {
				if entry.Status.MachineRef == nil || entry.Status.TenantNodeName != "" {
					t.Fatalf("refs = %#v", entry)
				}
			},
		},
		{
			name:        "nic mode before provisioning",
			mutate:      func(f *hostFixture) { f.dpuMode = testNICMode; f.omitDPU = true; f.rebootRequested = false },
			wantStatus:  ReasonSynced,
			wantCluster: testClusterName,
			check: func(t *testing.T, entry operatorv1alpha1.DPUHostMapping) {
				if entry.Status.DPUMode != testNICMode || entry.Status.DPUName != "" || entry.Status.TenantNodeName != testNodeName {
					t.Fatalf("entry = %#v, want a NIC-mode card mapped without a DPU", entry)
				}
			},
		},
		{
			name:        "device not ready",
			mutate:      func(f *hostFixture) { f.deviceNotReady = true; f.rebootRequested = false },
			wantStatus:  ReasonUnmapped,
			wantCluster: "",
			check: func(t *testing.T, entry operatorv1alpha1.DPUHostMapping) {
				if entry.Status.BareMetalHostRef != nil || entry.Status.AgentRef != nil || entry.Status.TenantNodeName != "" {
					t.Fatalf("entry = %#v, want no automatic match before Ready", entry)
				}
			},
		},
		{
			name: "no observed serial",
			// The spec serial alone is not an observed serial.
			mutate:      func(f *hostFixture) { f.omitObservedSerial = true; f.rebootRequested = false },
			wantStatus:  ReasonUnmapped,
			wantCluster: "",
			check: func(t *testing.T, entry operatorv1alpha1.DPUHostMapping) {
				if entry.Status.BareMetalHostRef != nil || entry.Status.Serial != testSerial {
					t.Fatalf("entry = %#v, want the card visible by its spec serial and unmatched", entry)
				}
			},
		},
		{
			name:        "machine missing",
			mutate:      func(f *hostFixture) { f.omitMachine = true; f.rebootRequested = false },
			wantStatus:  ReasonInvalid,
			wantCluster: testClusterName,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fixture := defaultFixture()
			test.mutate(&fixture)
			entries := resolveFor(t, fixture)
			if len(entries) != 1 {
				t.Fatalf("entries = %#v, want one", entries)
			}
			entry := entries[0]
			if mappedReason(&entry) != test.wantStatus {
				t.Fatalf("status = %q, want %q (%s)", mappedReason(&entry), test.wantStatus, mappedDetail(&entry))
			}
			if entry.Status.Cluster != test.wantCluster {
				t.Fatalf("cluster = %q, want %q", entry.Status.Cluster, test.wantCluster)
			}
			if test.check != nil {
				test.check(t, entry)
			}
		})
	}
}

// The reconciler matches against firmware inventory only. A serial that
// appears only in another annotation is not evidence.
func TestResolveMappingsMatchesOnlyFirmwareInventory(t *testing.T) {
	fixture := defaultFixture()
	fixture.rebootRequested = false
	fixture.omitHFC = true
	objs := fixtureObjects(fixture)
	for _, obj := range objs {
		if bmh, ok := obj.(*bmov1alpha1.BareMetalHost); ok {
			bmh.Annotations["host.dpu.hcp.io/dpu-serials"] = fixture.serial
		}
	}
	r, _ := newReconciler(t, objs...)
	entries, err := r.resolveMappings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || mappedReason(&entries[0]) != ReasonUnmapped || entries[0].Status.BareMetalHostRef != nil {
		t.Fatalf("entries = %#v, want Unmapped without firmware inventory", entries)
	}
}

func TestIsServed(t *testing.T) {
	bmhGVK := bmov1alpha1.GroupVersion.WithKind("BareMetalHost")
	served := meta.NewDefaultRESTMapper([]schema.GroupVersion{bmov1alpha1.GroupVersion})
	served.Add(bmhGVK, meta.RESTScopeNamespace)

	tests := []struct {
		name    string
		mapper  meta.RESTMapper
		want    bool
		wantErr error
	}{
		{name: "served", mapper: served, want: true},
		{name: "not installed", mapper: meta.NewDefaultRESTMapper([]schema.GroupVersion{bmov1alpha1.GroupVersion})},
		{name: "discovery failure", mapper: failingRESTMapper{}, wantErr: errTestDiscovery},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := IsServed(test.mapper, bmhGVK)
			if !errors.Is(err, test.wantErr) {
				t.Fatalf("err = %v, want %v", err, test.wantErr)
			}
			if got != test.want {
				t.Fatalf("IsServed = %v, want %v", got, test.want)
			}
		})
	}
}

func TestDPUNodeClaim(t *testing.T) {
	tests := []struct {
		name          string
		annotations   map[string]string
		wantNamespace string
		wantName      string
		wantPresent   bool
	}{
		{name: "no annotations", annotations: nil},
		{name: "unrelated annotation", annotations: map[string]string{"example.com/other": "dpu-node-7"}},
		{
			name:        "present but empty",
			annotations: map[string]string{BMHDPUNodeAnnotation: ""},
			wantPresent: true,
		},
		{
			name:        "present but blank",
			annotations: map[string]string{BMHDPUNodeAnnotation: "   "},
			wantPresent: true,
		},
		{
			name:        "name without namespace is invalid",
			annotations: map[string]string{BMHDPUNodeAnnotation: "dpu-node-7"},
			wantPresent: true,
		},
		{
			name:          "explicit claim",
			annotations:   map[string]string{BMHDPUNodeAnnotation: "dpf-operator-system/dpu-node-7"},
			wantNamespace: "dpf-operator-system",
			wantName:      "dpu-node-7",
			wantPresent:   true,
		},
		{
			name:          "surrounding whitespace is not part of the name",
			annotations:   map[string]string{BMHDPUNodeAnnotation: "  dpf-operator-system/dpu-node-7\t"},
			wantNamespace: "dpf-operator-system",
			wantName:      "dpu-node-7",
			wantPresent:   true,
		},
		{
			name:        "an extra path element is invalid",
			annotations: map[string]string{BMHDPUNodeAnnotation: "dpf-operator-system/dpu-node-7/extra"},
			wantPresent: true,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			namespace, name, present := DPUNodeClaim(test.annotations)
			if namespace != test.wantNamespace || name != test.wantName || present != test.wantPresent {
				t.Fatalf("DPUNodeClaim() = %q, %q, %v, want %q, %q, %v",
					namespace, name, present, test.wantNamespace, test.wantName, test.wantPresent)
			}
		})
	}
}

func components(names ...string) []bmov1alpha1.FirmwareComponentStatus {
	out := make([]bmov1alpha1.FirmwareComponentStatus, 0, len(names))
	for _, name := range names {
		out = append(out, bmov1alpha1.FirmwareComponentStatus{Component: name})
	}
	return out
}

func TestNICSerials(t *testing.T) {
	tests := []struct {
		name       string
		components []bmov1alpha1.FirmwareComponentStatus
		want       []string
	}{
		{
			name:       "exact serial",
			components: components("nic:MT2536600EMJ"),
			want:       []string{"MT2536600EMJ"},
		},
		{
			name:       "padding and case are normalized",
			components: components("  nic: mt2536600emj\t"),
			want:       []string{"MT2536600EMJ"},
		},
		{
			name: "duplicates collapse",
			components: components(
				"nic:MT2536600EMJ",
				"nic: mt2536600emj ",
				"nic:MT2536600EMJ",
			),
			want: []string{"MT2536600EMJ"},
		},
		{
			name: "blank serials are dropped",
			components: components(
				"nic:",
				"nic:   ",
				"nic:\t",
			),
			want: nil,
		},
		{
			name: "non-NIC components are ignored",
			components: components(
				"bmc",
				"bios",
				"NIC:MT2536600EMJ",
				"nic",
				"nicMT2536600EMJ",
				"nic:MT2536600EMJ",
			),
			want: []string{"MT2536600EMJ"},
		},
		{
			name: "a resource ID is a literal string, not a serial to parse",
			components: components(
				"nic:NIC.Integrated.1-1-1",
				"nic:MT2536600EMJ",
			),
			want: []string{"MT2536600EMJ", "NIC.INTEGRATED.1-1-1"},
		},
		{
			name:       "no components",
			components: nil,
			want:       nil,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := NICSerials(test.components); !reflect.DeepEqual(got, test.want) {
				t.Fatalf("NICSerials() = %#v, want %#v", got, test.want)
			}
		})
	}
}
