package dpuhostmapping

import (
	"context"
	"testing"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/hostmapping"
)

const (
	testClusterName  = "tenant"
	otherClusterName = "other"
)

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
				f.omitBMH = true
				f.omitAgent = true
				f.live = false
			},
			wantStatus:  ReasonUnmapped,
			wantCluster: "",
			check: func(t *testing.T, entry HostMapEntry) {
				if entry.BMH != nil || entry.Agent != nil {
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
			name:        "orphan dpu",
			mutate:      func(f *hostFixture) { f.orphanDPU = true; f.live = false },
			wantStatus:  ReasonOrphan,
			wantCluster: testClusterName,
			check: func(t *testing.T, entry HostMapEntry) {
				if entry.DPUNode != nil {
					t.Fatalf("dpuNode = %#v", entry.DPUNode)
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

// A clean scan and DPU hardware on one claimant do not make it the owner. A
// stale claim on a host that kept another DPU looks exactly the same from the
// outside, and during a transient error on the real owner the preference would
// pick the stale host.
func TestResolveEntriesNeverPicksBetweenTwoClaims(t *testing.T) {
	fixture := defaultFixture()
	fixture.extraBMH = true
	fixture.live = false
	objs := fixtureObjects(fixture)
	for _, obj := range objs {
		bmh, ok := obj.(*bmov1alpha1.BareMetalHost)
		if !ok {
			continue
		}
		switch bmh.Name {
		case testBMHName:
			// The claimant with evidence: clean scan and DPU hardware.
			bmh.Status.HardwareDetails = &bmov1alpha1.HardwareDetails{
				NIC: []bmov1alpha1.NIC{{Model: "0x15b3 0xa2dc"}},
			}
		case "nvd-srv-99":
			// A failing scan leaves an unverified claim, for example after the
			// DPU moved to the other host.
			bmh.Annotations[hostmapping.BMHSerialsErrorAnnotation] = "NotReady: BareMetalHost hardware reports a BlueField"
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
	if entry.Reason != ReasonAmbiguous || entry.Cluster != "" || entry.Host != "" {
		t.Fatalf("status = %q cluster = %q host = %q, want Ambiguous/unattributed (%s)",
			entry.Reason, entry.Cluster, entry.Host, entry.Detail)
	}
}

func TestResolveEntriesDoesNotGuessDuringATransientScanError(t *testing.T) {
	fixture := defaultFixture()
	fixture.extraBMH = true
	fixture.live = false
	objs := fixtureObjects(fixture)
	for _, obj := range objs {
		bmh, ok := obj.(*bmov1alpha1.BareMetalHost)
		if !ok {
			continue
		}
		switch bmh.Name {
		case testBMHName:
			// The real owner has DPU hardware but its BMC just returned 503.
			bmh.Status.HardwareDetails = &bmov1alpha1.HardwareDetails{
				NIC: []bmov1alpha1.NIC{{Model: "0x15b3 0xa2dc"}},
			}
			bmh.Annotations[hostmapping.BMHSerialsErrorAnnotation] = "Unavailable: BMC inventory endpoint is unavailable"
		case "nvd-srv-99":
			// A clean claim with no hardware evidence: inspection disabled.
			// It must not win over the ambiguous pair.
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
	if entries[0].Reason != ReasonAmbiguous || entries[0].Cluster != "" {
		t.Fatalf("status = %q cluster = %q, want Ambiguous/unattributed; a transient error must not pick a claimant",
			entries[0].Reason, entries[0].Cluster)
	}
}

func TestResolveEntriesKeepsALiveDPUNodeWithoutADPU(t *testing.T) {
	fixture := defaultFixture()
	fixture.omitDPU = true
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
	if entry.DPU != nil || entry.Serial != "" {
		t.Fatalf("dpu = %#v serial = %q, want no DPU for a node without one", entry.DPU, entry.Serial)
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
	fixture.omitDPU = true
	fixture.live = true
	entries := resolveFor(t, fixture)
	if len(entries) != 1 {
		t.Fatalf("entries = %#v, want one row", entries)
	}
	entry := entries[0]
	if entry.DPU != nil || entry.DPUNode == nil || !entry.RebootRequired {
		t.Fatalf("entry = %#v, want a DPUNode-only live row", entry)
	}
	if entry.Reason != ReasonUnmapped || entry.Cluster != "" {
		t.Fatalf("status = %q cluster = %q, want Unmapped and unattributed", entry.Reason, entry.Cluster)
	}
}

func TestResolveEntriesIgnoresTheLegacyBMHAnnotation(t *testing.T) {
	fixture := defaultFixture()
	fixture.omitDPU = true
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

func TestMarkConflictingMemberEntries(t *testing.T) {
	ref := func(namespace, name string) *SourceRef {
		return &SourceRef{Namespace: namespace, Name: name}
	}
	nodeA := ref("dpf-operator-system", "node-a")
	nodeB := ref("dpf-operator-system", "node-b")
	entries := []HostMapEntry{
		{
			DPUNode: nodeA, Serial: "s1", Cluster: "tenant",
			BMH: ref("clusters-tenant", "bmh-1"), Agent: ref("clusters-tenant", "agent-1"),
			Reason: ReasonSynced,
		},
		{
			DPUNode: nodeA, Serial: "s2", Cluster: otherClusterName,
			BMH: ref("clusters-other", "bmh-2"), Agent: ref("clusters-other", "agent-2"),
			Reason: ReasonSynced, RebootRequired: true,
		},
		{
			DPUNode: nodeB, Serial: "s3", Cluster: "tenant",
			BMH: ref("clusters-tenant", "bmh-3"), Agent: ref("clusters-tenant", "agent-3"),
			Reason: ReasonSynced,
		},
	}

	markConflictingMemberEntries(entries)

	for i := 0; i < 2; i++ {
		if entries[i].Cluster != "" {
			t.Fatalf("entry %d kept cluster %q, want no tenant", i, entries[i].Cluster)
		}
		if entries[i].Reason != ReasonAmbiguous {
			t.Fatalf("entry %d status = %q, want Ambiguous", i, entries[i].Reason)
		}
	}
	if !entries[1].RebootRequired {
		t.Fatal("the conflict cleared the reboot flag")
	}
	if entries[2].Cluster != "tenant" || entries[2].Reason != ReasonSynced {
		t.Fatalf("single-member node changed: %#v", entries[2])
	}
}

func TestResolveEntriesDoesNotDuplicateALiveNodeWithADPU(t *testing.T) {
	fixture := defaultFixture()
	fixture.live = true
	entries := resolveFor(t, fixture)
	if len(entries) != 1 {
		t.Fatalf("entries = %#v, want one row for a node with a DPU", entries)
	}
}
