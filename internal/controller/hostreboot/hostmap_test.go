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

func TestBuildHostMapStatuses(t *testing.T) {
	tests := []struct {
		name       string
		mutate     func(*hostFixture)
		wantStatus string
		check      func(*testing.T, HostMapEntry)
	}{
		{
			name:       "synced",
			mutate:     func(f *hostFixture) { f.live = false },
			wantStatus: StatusSynced,
			check: func(t *testing.T, entry HostMapEntry) {
				if entry.BMH == nil || entry.BMH.Name != "nvd-srv-23" {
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
				if entry.Cluster != testClusterName {
					t.Fatalf("cluster = %q", entry.Cluster)
				}
			},
		},
		{
			name:       "reboot required",
			mutate:     func(f *hostFixture) {},
			wantStatus: StatusRebootRequired,
			check: func(t *testing.T, entry HostMapEntry) {
				if entry.Since == nil {
					t.Fatal("since missing for a live reboot")
				}
			},
		},
		{
			name: "unmapped serial",
			mutate: func(f *hostFixture) {
				f.omitBMH = true
				f.omitAgent = true
				f.dpuCluster = testClusterName
				f.live = false
			},
			wantStatus: StatusUnmapped,
			check: func(t *testing.T, entry HostMapEntry) {
				if entry.BMH != nil || entry.Agent != nil {
					t.Fatalf("unexpected refs: %#v", entry)
				}
				if entry.Cluster != testClusterName {
					t.Fatalf("cluster = %q", entry.Cluster)
				}
			},
		},
		{
			name:       "ambiguous bmh",
			mutate:     func(f *hostFixture) { f.extraBMH = true; f.dpuCluster = testClusterName; f.live = false },
			wantStatus: StatusAmbiguous,
		},
		{
			name:       "agent missing",
			mutate:     func(f *hostFixture) { f.omitAgent = true; f.dpuCluster = testClusterName; f.live = false },
			wantStatus: StatusAgentMissing,
			check: func(t *testing.T, entry HostMapEntry) {
				if entry.BMH == nil || entry.Agent != nil {
					t.Fatalf("refs = %#v", entry)
				}
			},
		},
		{
			name:       "node joining",
			mutate:     func(f *hostFixture) { f.omitNodeRef = true; f.live = false },
			wantStatus: StatusNodeJoining,
			check: func(t *testing.T, entry HostMapEntry) {
				if entry.Machine == nil || entry.Node != "" {
					t.Fatalf("refs = %#v", entry)
				}
			},
		},
		{
			name:       "orphan dpu",
			mutate:     func(f *hostFixture) { f.orphanDPU = true; f.dpuCluster = testClusterName; f.live = false },
			wantStatus: StatusOrphan,
			check: func(t *testing.T, entry HostMapEntry) {
				if entry.DPUNode != nil {
					t.Fatalf("dpuNode = %#v", entry.DPUNode)
				}
			},
		},
		{
			name:       "agent machine missing",
			mutate:     func(f *hostFixture) { f.omitAgentMach = true; f.dpuCluster = testClusterName; f.live = false },
			wantStatus: StatusInvalid,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fixture := defaultFixture()
			test.mutate(&fixture)
			hostMap := buildMapFor(t, fixture)
			if len(hostMap.DPUs) != 1 {
				t.Fatalf("entries = %#v, want one", hostMap.DPUs)
			}
			entry := hostMap.DPUs[0]
			if entry.Status != test.wantStatus {
				t.Fatalf("status = %q, want %q (%s)", entry.Status, test.wantStatus, entry.Reason)
			}
			if entry.Cluster != testClusterName {
				t.Fatalf("cluster = %q, want tenant", entry.Cluster)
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
