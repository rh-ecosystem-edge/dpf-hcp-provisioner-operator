package hostreboot

import (
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "open-cluster-management.io/api/cluster/v1"
)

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
		ClusterUID: "mc-uid",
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
	if decoded.ClusterUID != "mc-uid" {
		t.Fatalf("clusterUID = %q", decoded.ClusterUID)
	}
}

func TestEncodeHostMapTooLarge(t *testing.T) {
	big := make([]HostMapEntry, 0, 5000)
	for i := 0; i < 5000; i++ {
		big = append(big, HostMapEntry{
			DPU:     SourceRef{Namespace: "dpf-operator-system", Name: strings.Repeat("d", 40)},
			Cluster: "tenant",
			Status:  StatusSynced,
			Reason:  strings.Repeat("r", 200),
		})
	}
	if _, err := EncodeHostMap(HostMap{Version: HostMapVersion, DPUs: big}); err == nil {
		t.Fatal("expected ErrHostMapTooLarge")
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
