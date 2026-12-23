package dpuhostmapping

import (
	"context"
	"testing"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	provisioningv1alpha1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/hostmapping"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
)

// firmwareFor mirrors BMO, which creates HostFirmwareComponents with
// controllerutil.SetOwnerReference. That sets the owner reference but leaves
// the controller flag unset.
func firmwareFor(bmh *bmov1alpha1.BareMetalHost, ownerUID types.UID, components ...string) *bmov1alpha1.HostFirmwareComponents {
	hfc := &bmov1alpha1.HostFirmwareComponents{
		ObjectMeta: metav1.ObjectMeta{
			Name:      bmh.Name,
			Namespace: bmh.Namespace,
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: bmov1alpha1.GroupVersion.String(),
				Kind:       "BareMetalHost",
				Name:       bmh.Name,
				UID:        ownerUID,
			}},
		},
	}
	for _, component := range components {
		hfc.Status.Components = append(hfc.Status.Components, bmov1alpha1.FirmwareComponentStatus{Component: component})
	}
	return hfc
}

func claimingBMH(name, namespace, node string, uid types.UID) *bmov1alpha1.BareMetalHost {
	return &bmov1alpha1.BareMetalHost{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
			UID:       uid,
			Annotations: map[string]string{
				hostmapping.BMHDPUNodeAnnotation: node,
			},
		},
	}
}

func TestResolveEntriesDuplicateExplicitClaimsAreAmbiguous(t *testing.T) {
	fixture := defaultFixture()
	fixture.live = false
	fixture.bmhDPUNode = testDPUNodeName
	extra := claimingBMH("other-host", fixture.hostNamespace, testDPUNodeName, types.UID("other-uid"))
	r, _ := newReconciler(t, append(fixtureObjects(fixture), extra)...)
	entries, err := r.resolveEntries(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("entries = %#v, want one", entries)
	}
	entry := entries[0]
	if entry.Reason != ReasonAmbiguous || entry.BMH != nil || entryHostName(&entry) != "" || entry.Cluster != "" {
		t.Fatalf("entry = %#v, want Ambiguous with no host", entry)
	}
}

func TestResolveEntriesAnnotatedBMHIsNotUsedForFirmwareFallback(t *testing.T) {
	fixture := defaultFixture()
	fixture.live = false
	// The BMH's firmware inventory matches the card, but its annotation names
	// another node. Neither the claim nor the inventory may resolve this card.
	fixture.bmhDPUNode = "another-node"
	entry := resolveOne(t, fixture)
	if entry.Reason != ReasonUnmapped || entry.BMH != nil || entryHostName(&entry) != "" {
		t.Fatalf("entry = %#v, want Unmapped", entry)
	}
}

func TestResolveEntriesHFCRequiresTheCurrentBMHOwner(t *testing.T) {
	fixture := defaultFixture()
	fixture.live = false
	fixture.hfcOwnerUID = "previous-bmh-uid"
	entry := resolveOne(t, fixture)
	if entry.Reason != ReasonUnmapped || entry.BMH != nil {
		t.Fatalf("entry = %#v, want Unmapped for a stale owner", entry)
	}
}

func TestResolveEntriesHFCArrivesLateAndDisappears(t *testing.T) {
	fixture := defaultFixture()
	fixture.live = false
	fixture.omitHFC = true
	r, c := newReconciler(t, fixtureObjects(fixture)...)
	entries, err := r.resolveEntries(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Reason != ReasonUnmapped {
		t.Fatalf("entries = %#v, want Unmapped before HFC exists", entries)
	}

	bmh := &bmov1alpha1.BareMetalHost{}
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: testTenantNamespace, Name: fixture.bmhName}, bmh); err != nil {
		t.Fatal(err)
	}
	hfc := firmwareFor(bmh, bmh.UID, "nic:"+fixture.serial)
	if err := c.Create(context.Background(), hfc); err != nil {
		t.Fatal(err)
	}
	entries, err = r.resolveEntries(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Reason != ReasonSynced || entries[0].BMH == nil {
		t.Fatalf("entries = %#v, want Synced once HFC exists", entries)
	}

	if err := c.Delete(context.Background(), hfc); err != nil {
		t.Fatal(err)
	}
	entries, err = r.resolveEntries(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Reason != ReasonUnmapped || entries[0].BMH != nil || entryHostName(&entries[0]) != "" {
		t.Fatalf("entries = %#v, want the stale host cleared after HFC deletion", entries)
	}
}

func TestResolveEntriesWithoutTheFirmwareAPI(t *testing.T) {
	fixture := defaultFixture()
	fixture.live = false
	r, _ := newReconciler(t, fixtureObjects(fixture)...)
	r.FirmwareGVK = schema.GroupVersionKind{}
	entries, err := r.resolveEntries(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Reason != ReasonUnmapped || entries[0].BMH != nil {
		t.Fatalf("entries = %#v, want Unmapped without the optional API", entries)
	}
	if entries[0].Detail != "the HostFirmwareComponents API is not installed" {
		t.Fatalf("detail = %q, want the missing API reason", entries[0].Detail)
	}
}

func TestResolveEntriesSkipsDeletedBMHs(t *testing.T) {
	fixture := defaultFixture()
	fixture.live = false
	fixture.omitBMH = true
	fixture.omitHFC = true
	now := metav1.Now()
	bmh := &bmov1alpha1.BareMetalHost{
		ObjectMeta: metav1.ObjectMeta{
			Name:              fixture.bmhName,
			Namespace:         fixture.hostNamespace,
			UID:               types.UID("bmh-uid"),
			DeletionTimestamp: &now,
			Finalizers:        []string{"test"},
		},
	}
	hfc := firmwareFor(bmh, bmh.UID, "nic:"+fixture.serial)
	r, _ := newReconciler(t, append(fixtureObjects(fixture), bmh, hfc)...)
	entries, err := r.resolveEntries(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Reason != ReasonUnmapped || entries[0].BMH != nil {
		t.Fatalf("entries = %#v, want a deleted BMH ignored", entries)
	}
}

func TestResolveEntriesOneCardsMatchDoesNotAttributeItsSibling(t *testing.T) {
	fixture := defaultFixture()
	fixture.live = false
	r, c := newReconciler(t, fixtureObjects(fixture)...)

	sibling := defaultFixture()
	sibling.serial = "MT2536600EMK"
	sibling.bmhName = "other-host"
	sibling.agentName = "other-agent"
	sibling.machineName = "other-machine"
	sibling.nodeRef = "other-worker"
	sibling.omitDPU = true
	sibling.hfcSerial = unmappedTestSerial
	for _, obj := range fixtureObjects(sibling) {
		if _, shared := obj.(*provisioningv1alpha1.DPUNode); shared {
			continue
		}
		if err := c.Create(context.Background(), obj); err != nil {
			t.Fatal(err)
		}
	}
	var node provisioningv1alpha1.DPUNode
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: testDPFNamespace, Name: testDPUNodeName}, &node); err != nil {
		t.Fatal(err)
	}
	node.Spec.DPUs = append(node.Spec.DPUs, provisioningv1alpha1.DPURef{Name: "mt2536600emk"})
	if err := c.Update(context.Background(), &node); err != nil {
		t.Fatal(err)
	}

	entries, err := r.resolveEntries(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	byDevice := make(map[string]HostMapEntry, len(entries))
	for _, entry := range entries {
		if entry.Device != nil {
			byDevice[entry.Device.Name] = entry
		}
	}
	first, second := byDevice[testDeviceName], byDevice["mt2536600emk"]
	if first.Reason != ReasonSynced || first.Node != testNodeName {
		t.Fatalf("first = %#v, want its own Synced match", first)
	}
	if second.Reason != ReasonUnmapped || second.BMH != nil || second.Node != "" {
		t.Fatalf("second = %#v, want Unmapped, not its sibling's host", second)
	}
}

func TestResolveEntriesExplicitTakeoverAndRemoval(t *testing.T) {
	fixture := defaultFixture()
	fixture.live = false
	takeover := claimingBMH("takeover-host", fixture.hostNamespace, testDPUNodeName, types.UID("takeover-uid"))
	r, c := newReconciler(t, append(fixtureObjects(fixture), takeover)...)

	entries, err := r.resolveEntries(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].BMH == nil || entries[0].BMH.Name != "takeover-host" {
		t.Fatalf("entries = %#v, want the explicit BMH to take over", entries)
	}
	if entries[0].Reason != ReasonAgentMissing {
		t.Fatalf("reason = %s, want AgentMissing for the takeover host", entries[0].Reason)
	}

	// Removing the explicit association returns the card to its firmware match.
	delete(takeover.Annotations, hostmapping.BMHDPUNodeAnnotation)
	if err := c.Update(context.Background(), takeover); err != nil {
		t.Fatal(err)
	}
	entries, err = r.resolveEntries(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].BMH == nil || entries[0].BMH.Name != testBMHName || entries[0].Reason != ReasonSynced {
		t.Fatalf("entries = %#v, want the firmware match after the claim is removed", entries)
	}
}

func TestResolveEntriesResourceIDsAndPartialSerialsDoNotMatch(t *testing.T) {
	for _, components := range [][]string{
		{"nic:NIC.Integrated.1-1-1"},
		{"nic:MT2536600EM"},
		{"nic:MT2536600EMJX"},
		{"bmc", "bios"},
	} {
		fixture := defaultFixture()
		fixture.live = false
		fixture.hfcComponents = components
		entry := resolveOne(t, fixture)
		if entry.Reason != ReasonUnmapped || entry.BMH != nil {
			t.Fatalf("components %q: entry = %#v, want Unmapped", components, entry)
		}
	}
}

func TestResolveEntriesAgentChurnClearsTheWorker(t *testing.T) {
	fixture := defaultFixture()
	fixture.live = false
	r, c := newReconciler(t, fixtureObjects(fixture)...)
	agent := newUnstructured(agentGVK)
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: testTenantNamespace, Name: fixture.agentName}, agent); err != nil {
		t.Fatal(err)
	}
	if err := c.Delete(context.Background(), agent); err != nil {
		t.Fatal(err)
	}
	entries, err := r.resolveEntries(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Reason != ReasonAgentMissing || entries[0].Node != "" || entries[0].Cluster != "" {
		t.Fatalf("entries = %#v, want AgentMissing and a cleared worker", entries)
	}
	if entries[0].BMH == nil || entryHostName(&entries[0]) != testBMHName {
		t.Fatalf("entries = %#v, want the known host retained", entries)
	}
}

func TestBMHDPUNodeIndex(t *testing.T) {
	bmh := &bmov1alpha1.BareMetalHost{}
	if got := bmhDPUNodeIndex(bmh); got != nil {
		t.Fatalf("absent annotation indexed as %q", got)
	}
	bmh.Annotations = map[string]string{hostmapping.BMHDPUNodeAnnotation: ""}
	if got := bmhDPUNodeIndex(bmh); got != nil {
		t.Fatalf("empty annotation indexed as %q", got)
	}
	bmh.Annotations[hostmapping.BMHDPUNodeAnnotation] = "dpu-node-7"
	if got := bmhDPUNodeIndex(bmh); len(got) != 1 || got[0] != "dpu-node-7" {
		t.Fatalf("index = %q, want the node name", got)
	}
}

func TestHFCNICSerialIndex(t *testing.T) {
	hfc := &bmov1alpha1.HostFirmwareComponents{
		Status: bmov1alpha1.HostFirmwareComponentsStatus{
			Components: []bmov1alpha1.FirmwareComponentStatus{
				{Component: "bmc"},
				{Component: "nic: mt2536600emj "},
				{Component: "nic:MT2536600EMJ"},
			},
		},
	}
	got := hfcNICSerialIndex(hfc)
	if len(got) != 1 || got[0] != "MT2536600EMJ" {
		t.Fatalf("index = %q, want one normalized serial", got)
	}
}

// A BMH annotation names only a DPUNode, not a namespace. A same-named
// DPUNode in another namespace makes the claim ambiguous for both the card
// and the temporary maintenance row instead of mapping both to one worker.
func TestResolveEntriesShadowDPUNodeMakesExplicitClaimAmbiguous(t *testing.T) {
	fixture := defaultFixture()
	fixture.bmhDPUNode = testDPUNodeName
	fixture.shadowNode = true
	r, _ := newReconciler(t, fixtureObjects(fixture)...)
	entries, err := r.resolveEntries(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var card, shadow *HostMapEntry
	for i := range entries {
		entry := &entries[i]
		switch {
		case entry.Device != nil:
			card = entry
		case entry.DPUNode != nil && entry.DPUNode.Namespace == "other":
			shadow = entry
		}
	}
	if card == nil || card.Reason != ReasonAmbiguous || card.BMH != nil || card.Node != "" {
		t.Fatalf("card = %#v, want Ambiguous with no host or worker", card)
	}
	if shadow == nil || shadow.Reason != ReasonAmbiguous || shadow.BMH != nil || shadow.Node != "" {
		t.Fatalf("shadow row = %#v, want Ambiguous with no host or worker", shadow)
	}
}
