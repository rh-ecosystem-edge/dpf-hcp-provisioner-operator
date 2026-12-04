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
				if entry.Node != "e8-9e-49-91-b1-3e" {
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

func TestBuildHostMapSkipsOtherClusters(t *testing.T) {
	fixture := defaultFixture()
	fixture.agentCluster = "other"
	fixture.dpuCluster = "other"
	fixture.live = false
	if hostMap := buildMapFor(t, fixture); len(hostMap.DPUs) != 0 {
		t.Fatalf("entries = %#v, want none", hostMap.DPUs)
	}
}
