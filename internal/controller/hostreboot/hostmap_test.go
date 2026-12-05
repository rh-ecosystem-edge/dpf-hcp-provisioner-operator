package hostreboot

import (
	"context"
	"testing"
)

const testClusterName = "tenant"

func buildMapFor(t *testing.T, fixture hostFixture) ClusterHostMap {
	t.Helper()
	r, _, _ := newReconciler(t, fixtureObjects(fixture)...)
	hostMap, err := r.buildHostMap(context.Background(), testClusterName)
	if err != nil {
		t.Fatal(err)
	}
	return hostMap
}

func resolveFor(t *testing.T, fixture hostFixture) []HostMapEntry {
	t.Helper()
	r, _, _ := newReconciler(t, fixtureObjects(fixture)...)
	entries, err := r.resolveEntries(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

func TestBuildHostMapStatuses(t *testing.T) {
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
			wantStatus:  StatusSynced,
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
			wantStatus:  StatusRebootRequired,
			wantCluster: testClusterName,
			check: func(t *testing.T, entry HostMapEntry) {
				if entry.Since == nil {
					t.Fatal("since missing for a live reboot")
				}
				if !entry.RebootRequired {
					t.Fatal("rebootRequired = false")
				}
				if entry.MappingStatus != StatusSynced {
					t.Fatalf("mappingStatus = %q, want Synced", entry.MappingStatus)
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
			wantStatus:  StatusUnmapped,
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
			wantStatus:  StatusAmbiguous,
			wantCluster: "",
		},
		{
			name:        "agent missing",
			mutate:      func(f *hostFixture) { f.omitAgent = true; f.live = false },
			wantStatus:  StatusAgentMissing,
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
			wantStatus:  StatusAgentUnbound,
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
			name:        "node joining",
			mutate:      func(f *hostFixture) { f.omitNodeRef = true; f.live = false },
			wantStatus:  StatusNodeJoining,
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
			wantStatus:  StatusOrphan,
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
			wantStatus:  StatusInvalid,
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
			if entry.Status != test.wantStatus {
				t.Fatalf("status = %q, want %q (%s)", entry.Status, test.wantStatus, entry.Reason)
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

func TestResolveEntriesPopulatesUIDs(t *testing.T) {
	fixture := defaultFixture()
	fixture.live = false
	entry := resolveOne(t, fixture)
	if entry.DPU == nil || entry.DPU.UID != "dpu-uid" {
		t.Fatalf("dpu = %#v, want its UID populated", entry.DPU)
	}
	if entry.DPUNode == nil || entry.DPUNode.UID != "dpunode-uid" {
		t.Fatalf("dpuNode = %#v, want its UID populated", entry.DPUNode)
	}
}

func TestResolveEntriesKeepsALiveDPUNodeWithoutADPU(t *testing.T) {
	fixture := defaultFixture()
	fixture.omitDPU = true
	fixture.live = true
	r, c, _ := newReconciler(t, fixtureObjects(fixture)...)
	setNodeAnnotation(t, c, BMHAnnotation, "clusters-tenant/nvd-srv-23")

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
	if !entry.RebootRequired || entry.Status != StatusRebootRequired || entry.MappingStatus != StatusSynced {
		t.Fatalf("entry = %#v, want a live reboot resolved through the evidence", entry)
	}
	if entry.Cluster != testClusterName || entry.Host != testBMHName {
		t.Fatalf("cluster = %q host = %q, want the evidence-resolved tenant and host", entry.Cluster, entry.Host)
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
			MappingStatus: StatusSynced, Status: StatusSynced,
		},
		{
			DPUNode: nodeA, Serial: "s2", Cluster: "other",
			BMH: ref("clusters-other", "bmh-2"), Agent: ref("clusters-other", "agent-2"),
			MappingStatus: StatusSynced, Status: StatusSynced, RebootRequired: true,
		},
		{
			DPUNode: nodeB, Serial: "s3", Cluster: "tenant",
			BMH: ref("clusters-tenant", "bmh-3"), Agent: ref("clusters-tenant", "agent-3"),
			MappingStatus: StatusSynced, Status: StatusSynced,
		},
	}

	markConflictingMemberEntries(entries)

	for i := 0; i < 2; i++ {
		if entries[i].Cluster != "" {
			t.Fatalf("entry %d kept cluster %q, want no tenant", i, entries[i].Cluster)
		}
		if entries[i].MappingStatus != StatusAmbiguous {
			t.Fatalf("entry %d mappingStatus = %q, want Ambiguous", i, entries[i].MappingStatus)
		}
	}
	if entries[1].Status != StatusRebootRequired {
		t.Fatalf("legacy status = %q, want the RebootRequired projection kept", entries[1].Status)
	}
	if entries[2].Cluster != "tenant" || entries[2].MappingStatus != StatusSynced {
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

func TestBuildHostMapSkipsOtherClusters(t *testing.T) {
	fixture := defaultFixture()
	fixture.agentCluster = "other"
	fixture.dpuCluster = "other"
	fixture.live = false
	if hostMap := buildMapFor(t, fixture); len(hostMap.DPUs) != 0 {
		t.Fatalf("entries = %#v, want none", hostMap.DPUs)
	}
}
