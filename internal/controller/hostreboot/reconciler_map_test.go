package hostreboot

import "testing"

func TestReconcilePublishesHostMap(t *testing.T) {
	fixture := defaultFixture()
	fixture.live = false
	fixture.dpuCluster = testClusterName
	r, c, _ := newReconciler(t, fixtureObjects(fixture)...)
	reconcileNamed(t, r, testClusterName)

	mc := getMC(t, c, testClusterName)
	raw, ok := mc.Annotations[HostMapAnnotation]
	if !ok {
		t.Fatalf("annotation %s missing", HostMapAnnotation)
	}
	hostMap, err := DecodeHostMap(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(hostMap.DPUs) != 1 {
		t.Fatalf("dpus = %#v, want one", hostMap.DPUs)
	}
	entry := hostMap.DPUs[0]
	if entry.Status != StatusSynced || entry.BMH == nil || entry.Agent == nil || entry.Machine == nil {
		t.Fatalf("entry = %#v, want a synced mapping", entry)
	}
	if _, ok := mc.Annotations[RebootRequiredAnnotation]; ok {
		t.Fatal("reboot annotation should be absent when nothing is pending")
	}
}
