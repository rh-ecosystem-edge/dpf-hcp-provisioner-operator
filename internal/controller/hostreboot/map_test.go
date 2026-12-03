package hostreboot

import (
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "open-cluster-management.io/api/cluster/v1"
)

const testClusterUID = "mc-uid"

func mapEntry(name string, status string) HostMapEntry {
	return HostMapEntry{
		DPU:     SourceRef{Namespace: "dpf-operator-system", Name: name},
		Cluster: "tenant",
		Status:  status,
	}
}

func TestEncodeHostMap(t *testing.T) {
	raw, err := EncodeHostMap(HostMap{
		Version:    HostMapVersion,
		ClusterUID: testClusterUID,
		DPUs:       []HostMapEntry{mapEntry("dpu-b", StatusRebootRequired), mapEntry("dpu-a", StatusSynced)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(raw, `"dpu-a"`) || !strings.Contains(raw, `"Synced"`) {
		t.Fatalf("encoded map missing entries: %s", raw)
	}

	decoded, err := DecodeHostMap(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(decoded.DPUs) != 2 || decoded.DPUs[0].DPU.Name != "dpu-a" {
		t.Fatalf("decoded = %#v, want sorted entries", decoded)
	}
	if decoded.ClusterUID != testClusterUID {
		t.Fatalf("clusterUID = %q", decoded.ClusterUID)
	}
}

func TestEncodeHostMapOmitsRedundantFields(t *testing.T) {
	raw, err := EncodeHostMap(HostMap{
		Version:                HostMapVersion,
		ClusterUID:             testClusterUID,
		MachineAPIVersion:      "cluster.x-k8s.io/v1beta2",
		AgentMachineAPIVersion: "capi-provider.agent-install.openshift.io/v1beta1",
		Truncated:              true,
		DPUs:                   []HostMapEntry{mapEntry("dpu-a", StatusSynced)},
	})
	if err != nil {
		t.Fatal(err)
	}
	// The annotation is already per cluster, so entries must not repeat it.
	if strings.Contains(raw, `"cluster"`) {
		t.Fatalf("encoded map repeats the cluster: %s", raw)
	}
	if strings.Contains(raw, `"uid"`) {
		t.Fatalf("encoded map carries unused UIDs: %s", raw)
	}
	if !strings.Contains(raw, `"truncated":true`) {
		t.Fatalf("encoded map missing truncated: %s", raw)
	}
	if !strings.Contains(raw, `"machineApiVersion":"cluster.x-k8s.io/v1beta2"`) {
		t.Fatalf("encoded map missing the machine API version: %s", raw)
	}
}

func TestSetHostMapAnnotation(t *testing.T) {
	mc := &clusterv1.ManagedCluster{}
	if changed, err := SetHostMapAnnotation(mc, HostMap{Version: HostMapVersion}); err != nil || changed {
		t.Fatalf("empty map on clean cluster: changed=%v err=%v", changed, err)
	}

	changed, err := SetHostMapAnnotation(mc, HostMap{
		Version: HostMapVersion,
		DPUs:    []HostMapEntry{mapEntry("dpu-a", StatusSynced)},
	})
	if err != nil || !changed {
		t.Fatalf("write: changed=%v err=%v", changed, err)
	}
	if _, ok := mc.Annotations[HostMapAnnotation]; !ok {
		t.Fatal("annotation missing")
	}

	changed, err = SetHostMapAnnotation(mc, HostMap{Version: HostMapVersion})
	if err != nil || !changed {
		t.Fatalf("clear: changed=%v err=%v", changed, err)
	}
	if _, ok := mc.Annotations[HostMapAnnotation]; ok {
		t.Fatal("annotation not removed")
	}
}

func TestHostMapEntryTime(t *testing.T) {
	since := metav1.NewTime(metav1.Now().Time)
	entry := HostMapEntry{Since: &since}
	raw, err := EncodeHostMap(HostMap{Version: HostMapVersion, DPUs: []HostMapEntry{entry}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(raw, `"since"`) {
		t.Fatalf("since missing: %s", raw)
	}
}
