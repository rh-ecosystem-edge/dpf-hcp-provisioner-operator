package dpuhostmapping

import (
	"errors"
	"strings"
	"testing"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	provisioningv1alpha1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	operatorv1alpha1 "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/api/v1alpha1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
)

func testRESTMapper(gvks ...schema.GroupVersionKind) meta.RESTMapper {
	mapper := meta.NewDefaultRESTMapper(nil)
	for _, gvk := range gvks {
		mapper.Add(gvk, meta.RESTScopeNamespace)
	}
	return mapper
}

func TestRequiredAPIsServed(t *testing.T) {
	required := []schema.GroupVersionKind{
		bmov1alpha1.GroupVersion.WithKind("BareMetalHost"),
		bmov1alpha1.GroupVersion.WithKind("HostFirmwareComponents"),
		agentGVK,
		machineGVK,
		provisioningv1alpha1.GroupVersion.WithKind("DPUDevice"),
		provisioningv1alpha1.GroupVersion.WithKind("DPUNode"),
		provisioningv1alpha1.GroupVersion.WithKind("DPU"),
		provisioningv1alpha1.GroupVersion.WithKind("DPUNodeMaintenance"),
	}
	tests := []struct {
		name      string
		mapper    meta.RESTMapper
		supported bool
		wantErr   bool
	}{
		{name: "all APIs served", mapper: testRESTMapper(required...), supported: true},
		{name: "Agent API missing", mapper: testRESTMapper(required[0], required[1], required[3])},
		{name: "BareMetalHost API missing", mapper: testRESTMapper(required[1], required[2], required[3])},
		{name: "HostFirmwareComponents API missing", mapper: testRESTMapper(required[0], required[2], required[3])},
		{name: "Machine API missing", mapper: testRESTMapper(required[:3]...)},
		{name: "discovery error", mapper: failingRESTMapper{}, wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			supported, err := RequiredAPIsServed(test.mapper)
			if (err != nil) != test.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, test.wantErr)
			}
			if supported != test.supported {
				t.Fatalf("supported = %v, want %v", supported, test.supported)
			}
		})
	}
}

type failingRESTMapper struct {
	meta.RESTMapper
}

func (failingRESTMapper) RESTMapping(schema.GroupKind, ...string) (*meta.RESTMapping, error) {
	return nil, errors.New("discovery unavailable")
}

// The controller repairs metadata, so a metadata-only edit must enqueue it.
// Its own status writes must not, or the watch would loop.
func TestMappingObjectPredicate(t *testing.T) {
	const other = "other"
	base := &operatorv1alpha1.DPUHostMapping{
		ObjectMeta: metav1.ObjectMeta{
			Generation:      2,
			Labels:          map[string]string{"example.com/keep": "true"},
			Annotations:     map[string]string{"example.com/keep": "true"},
			OwnerReferences: []metav1.OwnerReference{{Name: "owner"}},
		},
	}
	predicate := mappingObjectPredicate()
	update := func(mutate func(*operatorv1alpha1.DPUHostMapping)) bool {
		next := base.DeepCopy()
		mutate(next)
		return predicate.Update(event.UpdateEvent{ObjectOld: base, ObjectNew: next})
	}

	if update(func(obj *operatorv1alpha1.DPUHostMapping) { obj.Status.Cluster = other }) {
		t.Fatal("a status-only write must not enqueue the controller")
	}
	if update(func(obj *operatorv1alpha1.DPUHostMapping) { obj.Labels["example.com/keep"] = other }) {
		t.Fatal("a label edit must not enqueue the controller")
	}
	if !update(func(obj *operatorv1alpha1.DPUHostMapping) { obj.OwnerReferences = nil }) {
		t.Fatal("an owner-reference edit must enqueue the controller")
	}
	if !update(func(obj *operatorv1alpha1.DPUHostMapping) { obj.Generation = 3 }) {
		t.Fatal("a spec change must enqueue the controller")
	}
}

func TestMappingSourceChanged(t *testing.T) {
	check := func(name string, old, next client.Object, want bool) {
		t.Helper()
		if got := mappingSourceChanged(event.UpdateEvent{ObjectOld: old, ObjectNew: next}); got != want {
			t.Errorf("%s: enqueue = %t, want %t", name, got, want)
		}
	}

	device := testDevice(testDeviceName, defaultFixture())
	nextDevice := device.DeepCopy()
	nextDevice.Annotations = map[string]string{"unrelated": "true"}
	check("device metadata", device, nextDevice, false)
	nextDevice.Status.Conditions[0].Status = metav1.ConditionFalse
	check("device readiness", device, nextDevice, true)
	nextDevice = device.DeepCopy()
	nextDevice.Status.SerialNumber = nil
	check("observed serial removed", device, nextDevice, true)
	nextDevice = device.DeepCopy()
	nextDevice.Spec.SerialNumber = ""
	check("expected serial", device, nextDevice, true)
	nextDevice = device.DeepCopy()
	nextDevice.Status.DPUMode = provisioningv1alpha1.NicMode
	check("device mode", device, nextDevice, true)

	bmh := &bmov1alpha1.BareMetalHost{ObjectMeta: metav1.ObjectMeta{Name: testBMHName, UID: "host-uid"}}
	host := bmh.DeepCopy()
	host.Status.PoweredOn = true
	check("power state", bmh, host, false)
	host.Annotations = map[string]string{BMHDPUNodeAnnotation: ""}
	check("empty claim blocks fallback", bmh, host, true)
	claimed := host.DeepCopy()
	claimed.Annotations[BMHDPUNodeAnnotation] = testDPFNamespace + "/" + testDPUNodeName
	check("claim corrected", host, claimed, true)

	hfc := firmwareFor(bmh, bmh.UID, "bios", "nic:"+testSerial)
	inventory := hfc.DeepCopy()
	now := metav1.Now()
	inventory.Status.LastUpdated = &now
	inventory.Status.Components[0].CurrentVersion = "2"
	check("firmware refresh", hfc, inventory, false)
	inventory.Status.Components = inventory.Status.Components[:1]
	check("NIC removed", hfc, inventory, true)
	check("stale owner", hfc, firmwareFor(bmh, "previous-host", "nic:"+testSerial), true)
	deleting := hfc.DeepCopy()
	deleting.DeletionTimestamp = &now
	check("inventory deleting", hfc, deleting, true)

	for _, tc := range []struct {
		gvk  schema.GroupVersionKind
		path []string
		want bool
	}{
		{agentGVK, []string{"metadata", "labels", agentBMHLabel}, true},
		{agentGVK, []string{"metadata", "labels", agentMachineRefLabel}, true},
		{agentGVK, []string{"metadata", "annotations", agentMachineRefNamespaceAnnotation}, true},
		{agentGVK, []string{"spec", "clusterDeploymentName", "name"}, true},
		{agentGVK, []string{"status", "debugInfo", "state"}, false},
		{machineGVK, []string{"spec", "infrastructureRef", "name"}, true},
		{machineGVK, []string{"spec", "infrastructureRef", "namespace"}, true},
		{machineGVK, []string{"spec", "infrastructureRef", "apiVersion"}, true},
		{machineGVK, []string{"spec", "infrastructureRef", "kind"}, true},
		{machineGVK, []string{"status", "nodeRef", "name"}, true},
		{machineGVK, []string{"spec", "providerID"}, true},
		{machineGVK, []string{"metadata", "uid"}, true},
		{machineGVK, []string{"status", "phase"}, false},
	} {
		old := newUnstructured(tc.gvk)
		next := old.DeepCopy()
		if err := unstructured.SetNestedField(next.Object, "value", tc.path...); err != nil {
			t.Fatal(err)
		}
		check(tc.gvk.Kind+" "+strings.Join(tc.path, "."), old, next, tc.want)
	}
}
