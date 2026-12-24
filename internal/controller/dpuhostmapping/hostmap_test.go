package dpuhostmapping

import (
	"context"
	"testing"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	operatorv1alpha1 "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/api/v1alpha1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const testClusterName = "tenant"

func mappedDetail(obj *operatorv1alpha1.DPUHostMapping) string {
	if condition := meta.FindStatusCondition(obj.Status.Conditions, operatorv1alpha1.DPUHostMappingConditionMapped); condition != nil {
		return condition.Message
	}
	return ""
}

func resolveFor(t *testing.T, fixture hostFixture) []operatorv1alpha1.DPUHostMapping {
	t.Helper()
	r, _ := newReconciler(t, fixtureObjects(fixture)...)
	entries, err := r.resolveEntries(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

func TestResolveEntriesStatuses(t *testing.T) {
	tests := []struct {
		name        string
		mutate      func(*hostFixture)
		wantStatus  string
		wantCluster string
		check       func(*testing.T, operatorv1alpha1.DPUHostMapping)
	}{
		{
			name:        "synced",
			mutate:      func(f *hostFixture) { f.live = false },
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
				if entry.Status.Host != testBMHName {
					t.Fatalf("host = %q", entry.Status.Host)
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
					t.Fatal("request time missing for a live reboot")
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
				f.live = false
			},
			wantStatus:  ReasonUnmapped,
			wantCluster: "",
			check: func(t *testing.T, entry operatorv1alpha1.DPUHostMapping) {
				if entry.Status.BareMetalHostRef != nil || entry.Status.AgentRef != nil || entry.Status.Host != "" {
					t.Fatalf("unexpected refs: %#v", entry)
				}
			},
		},
		{
			name:        "ambiguous bmh",
			mutate:      func(f *hostFixture) { f.extraBMH = true; f.live = false },
			wantStatus:  ReasonAmbiguous,
			wantCluster: "",
		},
		{
			name:        "agent missing",
			mutate:      func(f *hostFixture) { f.omitAgent = true; f.live = false },
			wantStatus:  ReasonAgentMissing,
			wantCluster: "",
			check: func(t *testing.T, entry operatorv1alpha1.DPUHostMapping) {
				if entry.Status.BareMetalHostRef == nil || entry.Status.AgentRef != nil {
					t.Fatalf("refs = %#v", entry)
				}
				if entry.Status.Host != testBMHName {
					t.Fatalf("host = %q, want the BMH name", entry.Status.Host)
				}
			},
		},
		{
			name:        "agent unbound",
			mutate:      func(f *hostFixture) { f.agentUnbound = true; f.live = false },
			wantStatus:  ReasonAgentUnbound,
			wantCluster: "",
			check: func(t *testing.T, entry operatorv1alpha1.DPUHostMapping) {
				if entry.Status.AgentRef == nil {
					t.Fatalf("agent = %#v", entry.Status.AgentRef)
				}
				if entry.Status.Host != testBMHName {
					t.Fatalf("host = %q, want the Agent's bmh label", entry.Status.Host)
				}
				if entry.Status.AgentMachineRef != nil || entry.Status.MachineRef != nil {
					t.Fatalf("machine chain should not be traversed: %#v", entry)
				}
			},
		},
		{
			name:        "agent unbound and machine chain broken",
			mutate:      func(f *hostFixture) { f.agentUnbound = true; f.omitAgentMach = true; f.live = false },
			wantStatus:  ReasonAgentUnbound,
			wantCluster: "",
			check: func(t *testing.T, entry operatorv1alpha1.DPUHostMapping) {
				// The tenant is resolved before the chain, so the missing
				// AgentMachine never competes with AgentUnbound.
				if entry.Status.AgentMachineRef != nil || entry.Status.MachineRef != nil {
					t.Fatalf("machine chain should not be traversed: %#v", entry)
				}
			},
		},
		{
			name:        "node joining",
			mutate:      func(f *hostFixture) { f.omitNodeRef = true; f.live = false },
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
			mutate:      func(f *hostFixture) { f.dpuMode = testNICMode; f.omitDPU = true; f.live = false },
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
			mutate:      func(f *hostFixture) { f.deviceNotReady = true; f.live = false },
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
			mutate:      func(f *hostFixture) { f.omitObservedSerial = true; f.live = false },
			wantStatus:  ReasonUnmapped,
			wantCluster: "",
			check: func(t *testing.T, entry operatorv1alpha1.DPUHostMapping) {
				if entry.Status.BareMetalHostRef != nil || entry.Status.Serial != testSerial {
					t.Fatalf("entry = %#v, want the card visible by its spec serial and unmatched", entry)
				}
			},
		},
		{
			name:        "agent machine missing",
			mutate:      func(f *hostFixture) { f.omitAgentMach = true; f.live = false },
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

// The projector matches against firmware inventory only. A serial that
// appears only in another annotation is not evidence.
func TestResolveEntriesMatchesOnlyFirmwareInventory(t *testing.T) {
	fixture := defaultFixture()
	fixture.live = false
	fixture.omitHFC = true
	objs := fixtureObjects(fixture)
	for _, obj := range objs {
		if bmh, ok := obj.(*bmov1alpha1.BareMetalHost); ok {
			bmh.Annotations["host.dpu.hcp.io/dpu-serials"] = fixture.serial
		}
	}
	r, _ := newReconciler(t, objs...)
	entries, err := r.resolveEntries(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || mappedReason(&entries[0]) != ReasonUnmapped || entries[0].Status.BareMetalHostRef != nil {
		t.Fatalf("entries = %#v, want Unmapped without firmware inventory", entries)
	}
}
