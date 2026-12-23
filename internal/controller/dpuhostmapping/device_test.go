package dpuhostmapping

import (
	"context"
	"testing"
	"time"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	provisioningv1alpha1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	operatorv1alpha1 "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/api/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const secondDPUNodeName = "dpu-node-worker-2"

// secondNodeListing is another live DPUNode that also lists the fixture device.
func secondNodeListing() *provisioningv1alpha1.DPUNode {
	node := testLiveNode(secondDPUNodeName, testDeviceName, testFixtureSince)
	return &node
}

func deleteObject(t *testing.T, c client.Client, obj client.Object) {
	t.Helper()
	if err := c.Delete(context.Background(), obj); err != nil {
		t.Fatal(err)
	}
}

// A card in NIC mode is visible with its mode before any DPU exists.
func TestProjectNICModeCardBeforeProvisioning(t *testing.T) {
	fixture := defaultFixture()
	fixture.dpuMode = testNICMode
	fixture.omitDPU = true
	r, c := newReconciler(t, fixtureObjects(fixture)...)
	reconcileProjection(t, r)

	obj := findProjection(t, c, testDeviceName)
	if obj == nil {
		t.Fatalf("projections = %#v, want the card row", managedProjections(t, c))
	}
	if obj.Status.DPUMode != testNICMode || obj.Status.DPUName != "" || obj.Status.DPUPhase != "" {
		t.Fatalf("status = %#v, want mode nic and no installation", obj.Status)
	}
	if obj.Status.TenantNodeName != testNodeName || obj.Status.DPUNodeName != testDPUNodeName {
		t.Fatalf("status = %#v, want the worker and the DPUNode", obj.Status)
	}
}

// A device listed by two DPUNodes has no single DPUNode. The membership is
// ambiguous, so the card is not attributed; each DPUNode's own signals stay
// visible on its temporary row instead of being merged or lost.
func TestProjectDeviceListedByTwoDPUNodes(t *testing.T) {
	r, c := newReconciler(t, append(fixtureObjects(defaultFixture()), secondNodeListing())...)
	reconcileProjection(t, r)

	obj := findProjection(t, c, testDeviceName)
	if obj == nil {
		t.Fatalf("projections = %#v, want the card row", managedProjections(t, c))
	}
	if mapped := condition(t, obj, operatorv1alpha1.DPUHostMappingConditionMapped); mapped.Reason != ReasonAmbiguous {
		t.Fatalf("Mapped = %s (%s), want Ambiguous", mapped.Reason, mapped.Message)
	}
	if obj.Status.DPUNodeName != "" || obj.Status.TenantNodeName != "" || obj.Status.BareMetalHostRef != nil {
		t.Fatalf("status = %#v, want no DPUNode, worker or host", obj.Status)
	}
	for _, name := range []string{testNodeRowName, nodeRowName(secondDPUNodeName)} {
		row := findProjection(t, c, name)
		if row == nil || condition(t, row, operatorv1alpha1.DPUHostMappingConditionRebootRequired).Status != metav1.ConditionTrue {
			t.Fatalf("row %s = %#v, want the DPUNode request visible", name, row)
		}
	}
}

// An explicit association on one of two DPUNodes that list the device cannot
// be applied to the card without guessing, and it never falls back to
// firmware inventory. The DPUNode with the claim still resolves its own
// temporary row.
func TestProjectExplicitAssociationOnADeviceListedByTwoDPUNodesIsAmbiguous(t *testing.T) {
	fixture := defaultFixture()
	fixture.bmhDPUNode = testDPUNodeName
	r, c := newReconciler(t, append(fixtureObjects(fixture), secondNodeListing())...)
	reconcileProjection(t, r)

	obj := findProjection(t, c, testDeviceName)
	mapped := condition(t, obj, operatorv1alpha1.DPUHostMappingConditionMapped)
	if mapped.Reason != ReasonAmbiguous || obj.Status.TenantNodeName != "" || obj.Status.BareMetalHostRef != nil {
		t.Fatalf("Mapped = %s, node %q, BMH %v; want Ambiguous with no drain target and no fallback",
			mapped.Reason, obj.Status.TenantNodeName, obj.Status.BareMetalHostRef)
	}
	row := findProjection(t, c, testNodeRowName)
	if row == nil || row.Status.TenantNodeName != testNodeName {
		t.Fatalf("node row = %#v, want the explicit association's worker", row)
	}
}

// A broken mapping clears the previous Node but keeps the references it still
// resolves.
func TestProjectClearsAStaleNode(t *testing.T) {
	fixture := defaultFixture()
	fixture.live = false
	r, c := newReconciler(t, fixtureObjects(fixture)...)
	reconcileProjection(t, r)
	if obj := findProjection(t, c, testDeviceName); obj.Status.TenantNodeName != testNodeName {
		t.Fatalf("node = %q, want %q", obj.Status.TenantNodeName, testNodeName)
	}

	// The Machine loses its Node: the chain resolves up to the Machine.
	machine := newUnstructured(testMachineGVK)
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: testTenantNamespace, Name: fixture.machineName}, machine); err != nil {
		t.Fatal(err)
	}
	delete(machine.Object, "status")
	if err := c.Update(context.Background(), machine); err != nil {
		t.Fatal(err)
	}
	reconcileProjection(t, r)
	obj := findProjection(t, c, testDeviceName)
	if obj.Status.TenantNodeName != "" || obj.Status.MachineRef == nil || obj.Status.Cluster != testClusterName {
		t.Fatalf("status = %#v, want no Node but the Machine and cluster kept", obj.Status)
	}

	// The serial leaves the firmware inventory: nothing after the device is kept.
	var hfc bmov1alpha1.HostFirmwareComponents
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: testTenantNamespace, Name: testBMHName}, &hfc); err != nil {
		t.Fatal(err)
	}
	hfc.Status.Components = []bmov1alpha1.FirmwareComponentStatus{{Component: "nic:" + unmappedTestSerial}}
	if err := c.Update(context.Background(), &hfc); err != nil {
		t.Fatal(err)
	}
	reconcileProjection(t, r)
	obj = findProjection(t, c, testDeviceName)
	if mapped := condition(t, obj, operatorv1alpha1.DPUHostMappingConditionMapped); mapped.Reason != ReasonUnmapped {
		t.Fatalf("Mapped = %s, want Unmapped", mapped.Reason)
	}
	if obj.Status.TenantNodeName != "" || obj.Status.Host != "" || obj.Status.MachineRef != nil || obj.Status.Cluster != "" {
		t.Fatalf("status = %#v, want every link cleared", obj.Status)
	}
}

// Deleting the installation keeps the card's mapping; deleting the device
// removes it.
func TestProjectMappingFollowsTheDeviceNotTheDPU(t *testing.T) {
	fixture := defaultFixture()
	fixture.live = false
	r, c := newReconciler(t, fixtureObjects(fixture)...)
	reconcileProjection(t, r)
	before := findProjection(t, c, testDeviceName)
	if before == nil || before.Status.DPUName != testDPUName {
		t.Fatalf("row = %#v, want the DPU named", before)
	}

	deleteObject(t, c, &provisioningv1alpha1.DPU{ObjectMeta: metav1.ObjectMeta{Namespace: testDPFNamespace, Name: testDPUName}})
	reconcileProjection(t, r)
	after := findProjection(t, c, testDeviceName)
	if after == nil || after.UID != before.UID {
		t.Fatalf("row = %#v, want the same object kept", after)
	}
	if after.Status.DPUName != "" || after.Status.TenantNodeName != testNodeName {
		t.Fatalf("status = %#v, want the DPU cleared and the worker kept", after.Status)
	}

	deleteObject(t, c, &provisioningv1alpha1.DPUDevice{ObjectMeta: metav1.ObjectMeta{Namespace: testDPFNamespace, Name: testDeviceName}})
	reconcileProjection(t, r)
	if rows := managedProjections(t, c); len(rows) != 0 {
		t.Fatalf("projections = %#v, want none once the device is gone and the DPUNode is idle", rows)
	}
}

// The temporary row exists only while the DPUNode has no device row, and the
// card's row then carries the DPUNode's request.
func TestProjectTemporaryRowGivesWayToTheDevice(t *testing.T) {
	fixture := defaultFixture()
	fixture.omitDevice = true
	r, c := newReconciler(t, fixtureObjects(fixture)...)
	reconcileProjection(t, r)
	if findProjection(t, c, testNodeRowName) == nil {
		t.Fatalf("projections = %#v, want the temporary row", managedProjections(t, c))
	}

	if err := c.Create(context.Background(), testDevice(testDeviceName, defaultFixture())); err != nil {
		t.Fatal(err)
	}
	reconcileProjection(t, r)
	if findProjection(t, c, testNodeRowName) != nil {
		t.Fatal("the temporary row survived once the device row exists")
	}
	obj := findProjection(t, c, testDeviceName)
	if obj == nil || condition(t, obj, operatorv1alpha1.DPUHostMappingConditionRebootRequired).Status != metav1.ConditionTrue {
		t.Fatalf("row = %#v, want the card row with the DPUNode request", obj)
	}
}

// A hold belongs to the DPUNode and shows on its card even without a DPU.
func TestProjectHoldOnACardWithoutADPU(t *testing.T) {
	fixture := defaultFixture()
	fixture.omitDPU = true
	r, c := newReconciler(t, append(fixtureObjects(fixture), holdMaintenance(testDPUNodeName, "true"))...)
	reconcileProjection(t, r)

	obj := findProjection(t, c, testDeviceName)
	hold := condition(t, obj, operatorv1alpha1.DPUHostMappingConditionProvisioningOnHold)
	if hold.Status != metav1.ConditionTrue || hold.Reason != operatorv1alpha1.DPUHostMappingReasonNodeEffectHold {
		t.Fatalf("ProvisioningOnHold = %s/%s, want True/NodeEffectHold", hold.Status, hold.Reason)
	}
	if findProjection(t, c, testNodeRowName) != nil {
		t.Fatal("a temporary row duplicates the card row")
	}
}

// installationDPU is a DPU that installs the fixture device.
func installationDPU(name string, created time.Time, deleting bool) provisioningv1alpha1.DPU {
	dpu := provisioningv1alpha1.DPU{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:         testDPFNamespace,
			Name:              name,
			UID:               types.UID("uid-" + name),
			CreationTimestamp: metav1.NewTime(created),
		},
		Spec:   provisioningv1alpha1.DPUSpec{DPUNodeName: testDPUNodeName, DPUDeviceName: testDeviceName},
		Status: provisioningv1alpha1.DPUStatus{Phase: provisioningv1alpha1.DPUPhase("phase-" + name)},
	}
	if deleting {
		now := metav1.NewTime(created.Add(time.Hour))
		dpu.DeletionTimestamp = &now
		dpu.Finalizers = []string{"provisioning.dpu.nvidia.com/dpu-protection"}
	}
	return dpu
}

// The installation a card shows never depends on list order: a DPU not being
// deleted wins, then the newest, then the name.
func TestInstallationIndexIgnoresListOrder(t *testing.T) {
	older := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	newer := older.Add(time.Hour)
	for _, tc := range []struct {
		name string
		dpus []provisioningv1alpha1.DPU
		want string
	}{{
		name: "replacement wins over the deleting DPU",
		dpus: []provisioningv1alpha1.DPU{installationDPU("a-old", older, true), installationDPU("b-new", newer, false)},
		want: "b-new",
	}, {
		name: "a live DPU wins even when the deleting one is newer",
		dpus: []provisioningv1alpha1.DPU{installationDPU("a-live", older, false), installationDPU("b-deleting", newer, true)},
		want: "a-live",
	}, {
		name: "the newest of two live DPUs",
		dpus: []provisioningv1alpha1.DPU{installationDPU("a-old", older, false), installationDPU("b-new", newer, false)},
		want: "b-new",
	}, {
		name: "the newest of two deleting DPUs",
		dpus: []provisioningv1alpha1.DPU{installationDPU("a-old", older, true), installationDPU("b-new", newer, true)},
		want: "b-new",
	}, {
		name: "the name breaks a tie",
		dpus: []provisioningv1alpha1.DPU{installationDPU("a", older, false), installationDPU("b", older, false)},
		want: "a",
	}} {
		t.Run(tc.name, func(t *testing.T) {
			forward := tc.dpus
			reverse := []provisioningv1alpha1.DPU{tc.dpus[1], tc.dpus[0]}
			for _, order := range [][]provisioningv1alpha1.DPU{forward, reverse} {
				got := installationIndex(order)[testDPFNamespace+"/"+testDeviceName]
				if got == nil || got.Name != tc.want {
					t.Fatalf("order %s, %s: installation = %v, want %s", order[0].Name, order[1].Name, got, tc.want)
				}
			}
		})
	}
}

// While a deleted DPU and its replacement coexist, the card row shows the
// replacement whatever order the API lists them in, and keeps it on the next
// run.
func TestProjectShowsTheReplacementDPU(t *testing.T) {
	older := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct{ deleting, replacement string }{
		{deleting: "a-deleting", replacement: "b-replacement"},
		{deleting: "b-deleting", replacement: "a-replacement"},
	} {
		t.Run(tc.deleting, func(t *testing.T) {
			fixture := defaultFixture()
			fixture.live = false
			fixture.omitDPU = true
			old := installationDPU(tc.deleting, older, true)
			replacement := installationDPU(tc.replacement, older.Add(time.Hour), false)
			r, c := newReconciler(t, append(fixtureObjects(fixture), &old, &replacement)...)
			for range 2 {
				reconcileProjection(t, r)
				obj := findProjection(t, c, testDeviceName)
				if obj == nil || obj.Status.DPUName != tc.replacement || obj.Status.DPUPhase != "phase-"+tc.replacement {
					t.Fatalf("row = %#v, want the replacement DPU", obj)
				}
			}
		})
	}
}

// Every automatic match needs a Ready device. A device that stops being Ready
// loses the drain target with the explicit waiting message; an explicit BMH
// association is not affected.
func TestProjectDeviceNotReadyClearsTheAutomaticTarget(t *testing.T) {
	for _, explicit := range []bool{false, true} {
		t.Run(map[bool]string{false: "automatic", true: "explicit"}[explicit], func(t *testing.T) {
			fixture := defaultFixture()
			fixture.live = false
			if explicit {
				fixture.bmhDPUNode = testDPUNodeName
			}
			r, c := newReconciler(t, fixtureObjects(fixture)...)
			reconcileProjection(t, r)
			if obj := findProjection(t, c, testDeviceName); obj.Status.TenantNodeName != testNodeName {
				t.Fatalf("status = %#v, want Synced to the worker first", obj.Status)
			}

			var device provisioningv1alpha1.DPUDevice
			if err := c.Get(context.Background(), types.NamespacedName{Namespace: testDPFNamespace, Name: testDeviceName}, &device); err != nil {
				t.Fatal(err)
			}
			device.Status.Conditions[0].Status = metav1.ConditionFalse
			if err := c.Update(context.Background(), &device); err != nil {
				t.Fatal(err)
			}
			reconcileProjection(t, r)

			obj := findProjection(t, c, testDeviceName)
			mapped := condition(t, obj, operatorv1alpha1.DPUHostMappingConditionMapped)
			if explicit {
				if mapped.Reason != ReasonSynced || obj.Status.TenantNodeName != testNodeName {
					t.Fatalf("Mapped = %s, node %q; want the explicit association unaffected", mapped.Reason, obj.Status.TenantNodeName)
				}
				return
			}
			if mapped.Status != metav1.ConditionFalse || mapped.Reason != ReasonUnmapped ||
				mapped.Message != "waiting for the DPUDevice to be Ready with an observed serial" {
				t.Fatalf("Mapped = %s/%s %q, want the waiting message", mapped.Status, mapped.Reason, mapped.Message)
			}
			if obj.Status.TenantNodeName != "" || obj.Status.Cluster != "" || obj.Status.BareMetalHostRef != nil {
				t.Fatalf("status = %#v, want no drain target", obj.Status)
			}
		})
	}
}

// A DPUDevice may carry the name a temporary DPUNode row would take. The card
// keeps its own name and the DPUNode's request moves to a stable alternate
// name instead of being dropped.
func TestProjectNodeRowNameCollidesWithADevice(t *testing.T) {
	fixture := defaultFixture()
	fixture.omitDevice = true
	clash := testDevice(testNodeRowName, fixture)
	r, c := newReconciler(t, append(fixtureObjects(fixture), clash)...)
	reconcileProjection(t, r)

	card := findProjection(t, c, testNodeRowName)
	if card == nil || card.Spec.DPUDeviceName != testNodeRowName {
		t.Fatalf("row %s = %#v, want the card row", testNodeRowName, card)
	}
	alternate := nodeRowAlternateNameForAttempt(testDPUNodeName, 1)
	if alternate == testNodeRowName || len(validation.IsDNS1123Subdomain(alternate)) != 0 {
		t.Fatalf("alternate = %q, want a distinct valid name", alternate)
	}
	row := findProjection(t, c, alternate)
	if row == nil || row.Spec.DPUNodeName != testDPUNodeName ||
		condition(t, row, operatorv1alpha1.DPUHostMappingConditionRebootRequired).Status != metav1.ConditionTrue {
		t.Fatalf("row %s = %#v, want the DPUNode request visible", alternate, row)
	}
	if rows := managedProjections(t, c); len(rows) != 2 {
		t.Fatalf("projections = %d, want the card and the DPUNode row", len(rows))
	}

	// Idempotent: nothing is rewritten while the collision stays.
	versions := map[string]string{card.Name: card.ResourceVersion, row.Name: row.ResourceVersion}
	reconcileProjection(t, r)
	for name, version := range versions {
		if got := findProjection(t, c, name); got == nil || got.ResourceVersion != version {
			t.Fatalf("row %s rewritten or lost on an unchanged run: %#v", name, got)
		}
	}
}

// Without a collision the DPUNode row keeps its plain name.
func TestProjectNodeRowKeepsItsNameWithoutACollision(t *testing.T) {
	fixture := defaultFixture()
	fixture.omitDevice = true
	r, c := newReconciler(t, fixtureObjects(fixture)...)
	reconcileProjection(t, r)
	if findProjection(t, c, testNodeRowName) == nil || findProjection(t, c, nodeRowAlternateNameForAttempt(testDPUNodeName, 1)) != nil {
		t.Fatalf("projections = %#v, want only %s", managedProjections(t, c), testNodeRowName)
	}
}

// A DPUNode that lists one device twice is still that device's only DPUNode:
// the card carries the request once, and no temporary row repeats it.
func TestProjectDeviceListedTwiceBySameDPUNode(t *testing.T) {
	objs := fixtureObjects(defaultFixture())
	for _, obj := range objs {
		if node, ok := obj.(*provisioningv1alpha1.DPUNode); ok {
			node.Spec.DPUs = append(node.Spec.DPUs, provisioningv1alpha1.DPURef{Name: testDeviceName})
		}
	}
	r, c := newReconciler(t, append(objs, holdMaintenance(testDPUNodeName, "true"))...)
	reconcileProjection(t, r)

	rows := managedProjections(t, c)
	if len(rows) != 1 || rows[0].Name != testDeviceName {
		t.Fatalf("projections = %#v, want only the card row", rows)
	}
	obj := &rows[0]
	if obj.Status.DPUNodeName != testDPUNodeName || obj.Status.TenantNodeName != testNodeName {
		t.Fatalf("status = %#v, want the DPUNode and the worker", obj.Status)
	}
	if condition(t, obj, operatorv1alpha1.DPUHostMappingConditionRebootRequired).Status != metav1.ConditionTrue ||
		condition(t, obj, operatorv1alpha1.DPUHostMappingConditionProvisioningOnHold).Status != metav1.ConditionTrue {
		t.Fatalf("conditions = %#v, want the request and the hold on the card", obj.Status.Conditions)
	}
}

// DPUDevices can occupy both the plain temporary-row name and the first
// alternate. The row must keep deriving names until one is free.
func TestProjectNodeRowNameDoubleCollision(t *testing.T) {
	fixture := defaultFixture()
	fixture.omitDevice = true
	first := testDevice(testNodeRowName, fixture)
	second := testDevice(nodeRowAlternateNameForAttempt(testDPUNodeName, 1), fixture)
	r, c := newReconciler(t, append(fixtureObjects(fixture), first, second)...)
	reconcileProjection(t, r)

	third := nodeRowAlternateNameForAttempt(testDPUNodeName, 2)
	if third == testNodeRowName || third == nodeRowAlternateNameForAttempt(testDPUNodeName, 1) {
		t.Fatalf("third name = %q, want a distinct name", third)
	}
	row := findProjection(t, c, third)
	if row == nil || row.Spec.DPUNodeName != testDPUNodeName {
		t.Fatalf("row %s = %#v, want the DPUNode request", third, row)
	}
	if condition(t, row, operatorv1alpha1.DPUHostMappingConditionRebootRequired).Status != metav1.ConditionTrue {
		t.Fatalf("row = %#v, want the reboot request visible", row)
	}
	if rows := managedProjections(t, c); len(rows) != 3 {
		t.Fatalf("projections = %d, want two cards and the DPUNode row", len(rows))
	}
}
