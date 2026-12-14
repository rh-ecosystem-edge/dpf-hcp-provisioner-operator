package dpuhostmapping

import (
	"context"
	"testing"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/hostmapping"
)

const testClusterName = "tenant"

func resolveFor(t *testing.T, fixture hostFixture) []HostMapEntry {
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
		check       func(*testing.T, HostMapEntry)
	}{
		{
			name:        "synced",
			mutate:      func(f *hostFixture) { f.live = false },
			wantStatus:  ReasonSynced,
			wantCluster: testClusterName,
			check: func(t *testing.T, entry HostMapEntry) {
				if entry.BMH == nil || entry.BMH.Name != testBMHName {
					t.Fatalf("bmh = %#v", entry.BMH)
				}
				if entry.Agent == nil || entry.Agent.Name != "agent-1" {
					t.Fatalf("agent = %#v", entry.Agent)
				}
				if entry.Machine == nil || entry.Machine.Name != "tenant-workers-zjx7t-6xq4z" {
					t.Fatalf("machine = %#v", entry.Machine)
				}
				if entry.Node != testNodeName {
					t.Fatalf("node = %q", entry.Node)
				}
				if entry.Host != testBMHName {
					t.Fatalf("host = %q", entry.Host)
				}
			},
		},
		{
			name:        "reboot required",
			mutate:      func(f *hostFixture) {},
			wantStatus:  ReasonSynced,
			wantCluster: testClusterName,
			check: func(t *testing.T, entry HostMapEntry) {
				if entry.Since == nil {
					t.Fatal("since missing for a live reboot")
				}
				if !entry.RebootRequired {
					t.Fatal("rebootRequired = false")
				}
			},
		},
		{
			name: "unmapped serial",
			mutate: func(f *hostFixture) {
				// The inventory lists other serials, not this card's.
				f.bmhSerial = unmappedTestSerial
				f.live = false
			},
			wantStatus:  ReasonUnmapped,
			wantCluster: "",
			check: func(t *testing.T, entry HostMapEntry) {
				if entry.BMH != nil || entry.Agent != nil || entry.Host != "" {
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
			check: func(t *testing.T, entry HostMapEntry) {
				if entry.BMH == nil || entry.Agent != nil {
					t.Fatalf("refs = %#v", entry)
				}
				if entry.Host != testBMHName {
					t.Fatalf("host = %q, want the BMH name", entry.Host)
				}
			},
		},
		{
			name:        "agent unbound",
			mutate:      func(f *hostFixture) { f.agentUnbound = true; f.live = false },
			wantStatus:  ReasonAgentUnbound,
			wantCluster: "",
			check: func(t *testing.T, entry HostMapEntry) {
				if entry.Agent == nil {
					t.Fatalf("agent = %#v", entry.Agent)
				}
				if entry.Host != testBMHName {
					t.Fatalf("host = %q, want the Agent's bmh label", entry.Host)
				}
				if entry.AgentMachine != nil || entry.Machine != nil {
					t.Fatalf("machine chain should not be traversed: %#v", entry)
				}
			},
		},
		{
			name:        "agent unbound and machine chain broken",
			mutate:      func(f *hostFixture) { f.agentUnbound = true; f.omitAgentMach = true; f.live = false },
			wantStatus:  ReasonAgentUnbound,
			wantCluster: "",
			check: func(t *testing.T, entry HostMapEntry) {
				// The tenant is resolved before the chain, so the missing
				// AgentMachine never competes with AgentUnbound.
				if entry.AgentMachine != nil || entry.Machine != nil {
					t.Fatalf("machine chain should not be traversed: %#v", entry)
				}
			},
		},
		{
			name:        "node joining",
			mutate:      func(f *hostFixture) { f.omitNodeRef = true; f.live = false },
			wantStatus:  ReasonNodeJoining,
			wantCluster: testClusterName,
			check: func(t *testing.T, entry HostMapEntry) {
				if entry.Machine == nil || entry.Node != "" {
					t.Fatalf("refs = %#v", entry)
				}
			},
		},
		{
			name:        "nic mode before provisioning",
			mutate:      func(f *hostFixture) { f.dpuMode = testNICMode; f.omitDPU = true; f.live = false },
			wantStatus:  ReasonSynced,
			wantCluster: testClusterName,
			check: func(t *testing.T, entry HostMapEntry) {
				if entry.DPUMode != testNICMode || entry.DPU != nil || entry.Node != testNodeName {
					t.Fatalf("entry = %#v, want a NIC-mode card mapped without a DPU", entry)
				}
			},
		},
		{
			name:        "device not ready",
			mutate:      func(f *hostFixture) { f.deviceNotReady = true; f.live = false },
			wantStatus:  ReasonUnmapped,
			wantCluster: "",
			check: func(t *testing.T, entry HostMapEntry) {
				if entry.BMH != nil || entry.Agent != nil || entry.Node != "" {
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
			check: func(t *testing.T, entry HostMapEntry) {
				if entry.BMH != nil || entry.Serial != testSerial {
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
			if entry.Reason != test.wantStatus {
				t.Fatalf("status = %q, want %q (%s)", entry.Reason, test.wantStatus, entry.Detail)
			}
			if entry.Cluster != test.wantCluster {
				t.Fatalf("cluster = %q, want %q", entry.Cluster, test.wantCluster)
			}
			if test.check != nil {
				test.check(t, entry)
			}
		})
	}
}

// Two hosts whose inventory lists the serial are never resolved by preference,
// whatever their DPU hardware: an unreported move looks exactly like this.
func TestResolveEntriesNeverPicksBetweenTwoInventories(t *testing.T) {
	fixture := defaultFixture()
	fixture.extraBMH = true
	fixture.live = false
	objs := fixtureObjects(fixture)
	for _, obj := range objs {
		if bmh, ok := obj.(*bmov1alpha1.BareMetalHost); ok && bmh.Name == testBMHName {
			bmh.Status.HardwareDetails = &bmov1alpha1.HardwareDetails{
				NIC: []bmov1alpha1.NIC{{Model: "0x15b3 0xa2dc"}},
			}
		}
	}
	r, _ := newReconciler(t, objs...)
	entries, err := r.resolveEntries(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("entries = %#v, want one", entries)
	}
	entry := entries[0]
	if entry.Reason != ReasonAmbiguous || entry.Cluster != "" || entry.Host != "" || entry.BMH != nil {
		t.Fatalf("status = %q cluster = %q host = %q, want Ambiguous/unattributed (%s)",
			entry.Reason, entry.Cluster, entry.Host, entry.Detail)
	}
}

// The projector matches against the hardware inventory only. A serial that
// appears only in another annotation is not evidence.
func TestResolveEntriesMatchesOnlyTheHardwareInventory(t *testing.T) {
	fixture := defaultFixture()
	fixture.live = false
	objs := fixtureObjects(fixture)
	for _, obj := range objs {
		if bmh, ok := obj.(*bmov1alpha1.BareMetalHost); ok {
			delete(bmh.Annotations, hostmapping.BMHHardwareSerialsAnnotation)
			bmh.Annotations["host.dpu.hcp.io/dpu-serials"] = fixture.serial
		}
	}
	r, _ := newReconciler(t, objs...)
	entries, err := r.resolveEntries(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Reason != ReasonUnmapped || entries[0].BMH != nil {
		t.Fatalf("entries = %#v, want Unmapped without hardware inventory", entries)
	}
}

func TestResolveEntriesKeepsALiveDPUNodeWithoutADevice(t *testing.T) {
	fixture := defaultFixture()
	fixture.omitDevice = true
	fixture.live = true
	r, c := newReconciler(t, fixtureObjects(fixture)...)
	setNodeAnnotation(t, c, AgentAnnotation, "clusters-tenant/agent-1")

	entries, err := r.resolveEntries(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("entries = %#v, want exactly one synthesized row", entries)
	}
	entry := entries[0]
	if entry.Device != nil || entry.DPU != nil || entry.Serial != "" {
		t.Fatalf("entry = %#v, want no device for a node without one", entry)
	}
	if entry.DPUNode == nil || entry.DPUNode.Name != "dpu-node-worker-1" {
		t.Fatalf("dpuNode = %#v, want the live DPUNode", entry.DPUNode)
	}
	if !entry.RebootRequired || entry.Reason != ReasonSynced {
		t.Fatalf("entry = %#v, want a live reboot resolved through the manual Agent", entry)
	}
	if entry.Cluster != testClusterName || entry.Host != testBMHName {
		t.Fatalf("cluster = %q host = %q, want the manually resolved tenant and host", entry.Cluster, entry.Host)
	}
}

func TestResolveEntriesDPUNodeOnlyIsUnattributedWithoutOverride(t *testing.T) {
	fixture := defaultFixture()
	fixture.omitDevice = true
	fixture.live = true
	entries := resolveFor(t, fixture)
	if len(entries) != 1 {
		t.Fatalf("entries = %#v, want one row", entries)
	}
	entry := entries[0]
	if entry.Device != nil || entry.DPUNode == nil || !entry.RebootRequired {
		t.Fatalf("entry = %#v, want a DPUNode-only live row", entry)
	}
	if entry.Reason != ReasonUnmapped || entry.Cluster != "" {
		t.Fatalf("status = %q cluster = %q, want Unmapped and unattributed", entry.Reason, entry.Cluster)
	}
}

func TestResolveEntriesIgnoresTheLegacyBMHAnnotation(t *testing.T) {
	fixture := defaultFixture()
	fixture.omitDevice = true
	fixture.live = true
	r, c := newReconciler(t, fixtureObjects(fixture)...)
	setNodeAnnotation(t, c, "host.dpu.hcp.io/bmh", "clusters-tenant/"+testBMHName)

	entries, err := r.resolveEntries(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Reason != ReasonUnmapped || entries[0].Cluster != "" {
		t.Fatalf("entries = %#v, want an unattributed row; stored host evidence must not resolve", entries)
	}
}

func TestResolveEntriesDoesNotDuplicateALiveNodeWithADevice(t *testing.T) {
	fixture := defaultFixture()
	fixture.live = true
	fixture.omitDPU = true
	entries := resolveFor(t, fixture)
	if len(entries) != 1 || entries[0].Device == nil {
		t.Fatalf("entries = %#v, want one device row for a node with a device", entries)
	}
}
