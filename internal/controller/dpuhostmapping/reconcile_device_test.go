package dpuhostmapping

import (
	"context"
	"slices"
	"strings"
	"testing"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	provisioningv1alpha1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	operatorv1alpha1 "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/api/v1alpha1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/event"
)

func TestRouteDeviceAndDependencies(t *testing.T) {
	objs := fixtureObjects(defaultFixture())
	r, c := newReconcilerWithInterceptor(t, interceptor.Funcs{
		List: func(ctx context.Context, cl client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			selector := (&client.ListOptions{}).ApplyOptions(opts).FieldSelector
			if selector == nil || selector.Empty() {
				t.Fatalf("unindexed list of %T", list)
			}
			return cl.List(ctx, list, opts...)
		},
	}, objs...)
	key := client.ObjectKey{Namespace: testDPFNamespace, Name: testDeviceName}
	// Start with no mapping, exactly as the device watch does.
	runEvent(t, r, testDevice(testDeviceName, defaultFixture()), key)
	m := findMapping(t, c, key.Name)
	if m == nil || m.Status.TenantNodeName != testNodeName {
		t.Fatal("initial device event did not resolve the worker")
	}
	for _, o := range append(objs, holdMaintenance(testDPUNodeName, "true"), m) {
		runEvent(t, r, o, key)
	}
}

func runEvent(t *testing.T, r *Reconciler, o client.Object, want ...client.ObjectKey) {
	t.Helper()
	requests := r.requestsForObject(t.Context(), o)
	if len(requests) != len(want) {
		t.Fatalf("%T %s queued %v, want %v", o, o.GetName(), requests, want)
	}
	for _, req := range requests {
		if !slices.Contains(want, req.NamespacedName) {
			t.Fatalf("%T %s unexpectedly queued %s", o, o.GetName(), req)
		}
		if _, err := r.Reconcile(t.Context(), req); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLateWorkerDependencies(t *testing.T) {
	f := defaultFixture()
	f.hostNamespace = "hardware"
	f.machineNamespace = "hcp"
	var hardware []client.Object
	links := map[string]*unstructured.Unstructured{}
	for _, o := range fixtureObjects(f) {
		if u, ok := o.(*unstructured.Unstructured); ok {
			links[u.GetKind()] = u
		} else {
			hardware = append(hardware, o)
		}
	}
	r, c := newReconciler(t, hardware...)
	key := client.ObjectKey{Namespace: testDPFNamespace, Name: testDeviceName}
	runEvent(t, r, testDevice(testDeviceName, f), key)
	check := func(want string) {
		t.Helper()
		m := findMapping(t, c, key.Name)
		if mappedReason(m) != want || (m.Status.TenantNodeName == testNodeName) != (want == ReasonSynced) {
			t.Fatalf("want %s, got %#v", want, m.Status)
		}
	}
	check(ReasonAgentMissing)
	for _, kind := range []string{agentGVK.Kind, machineGVK.Kind} {
		o := links[kind]
		if err := c.Create(t.Context(), o); err != nil {
			t.Fatal(err)
		}
		runEvent(t, r, o, key)
		if kind != machineGVK.Kind {
			check(ReasonInvalid)
		}
	}
	check(ReasonSynced)
	machine := links[machineGVK.Kind]
	deleteObject(t, c, machine)
	runEvent(t, r, machine, key)
	check(ReasonInvalid)
	machine.SetUID("new-machine")
	machine.SetResourceVersion("")
	if err := c.Create(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	runEvent(t, r, machine, key)
	check(ReasonSynced)
}

func TestNewRoutingLinksTriggerOneRecheck(t *testing.T) {
	f := defaultFixture()
	f.omitAgent = true
	r, c := newReconciler(t, fixtureObjects(f)...)
	key := client.ObjectKey{Namespace: testDPFNamespace, Name: testDeviceName}
	runEvent(t, r, testDevice(testDeviceName, f), key)
	row := findMapping(t, c, key.Name)
	before := row.DeepCopy()
	before.Status = operatorv1alpha1.DPUHostMappingStatus{}
	// The Agent can arrive while our status write is in flight.
	for _, obj := range fixtureObjects(defaultFixture()) {
		if obj.GetObjectKind().GroupVersionKind() == agentGVK {
			if err := c.Create(t.Context(), obj); err != nil {
				t.Fatal(err)
			}
		}
	}
	if !mappingObjectPredicate().Update(event.UpdateEvent{ObjectOld: before, ObjectNew: row}) {
		t.Fatal("new links did not trigger recheck")
	}
	runEvent(t, r, row, key)
	if findMapping(t, c, key.Name).Status.TenantNodeName != testNodeName {
		t.Fatal("missed Agent")
	}
}

func TestFirmwareEventRechecksSiblings(t *testing.T) {
	f := defaultFixture()
	objs := fixtureObjects(f)
	sibling := testDevice(strings.ToLower(testSiblingSerial), hostFixture{serial: testSiblingSerial})
	for _, obj := range objs {
		if node, ok := obj.(*provisioningv1alpha1.DPUNode); ok {
			node.Spec.DPUs = append(node.Spec.DPUs, provisioningv1alpha1.DPURef{Name: sibling.Name})
		}
	}
	secondHost := claimingBMH("second-host", testTenantNamespace, "", "second-uid")
	thirdHost := claimingBMH("third-host", testTenantNamespace, "", "third-uid")
	secondHost.Annotations, thirdHost.Annotations = nil, nil
	r, c := newReconciler(t, append(objs, sibling, secondHost, thirdHost)...)
	first := client.ObjectKey{Namespace: testDPFNamespace, Name: testDeviceName}
	second := objectKey(sibling)
	runEvent(t, r, sibling, first, second)
	checkConflict := func(inventory *bmov1alpha1.HostFirmwareComponents) {
		t.Helper()
		runEvent(t, r, inventory, first, second)
		for _, k := range []client.ObjectKey{first, second} {
			got := findMapping(t, c, k.Name)
			if mappedReason(got) != ReasonAmbiguous || got.Status.BareMetalHostRef != nil || got.Status.TenantNodeName != "" {
				t.Fatalf("%s retained a conflicting association: %#v", k, got.Status)
			}
		}
	}
	// A duplicate claim for the sibling cannot resolve the original conflict.
	inventory := firmwareFor(secondHost, secondHost.UID, "nic:"+testSiblingSerial)
	duplicate := firmwareFor(thirdHost, thirdHost.UID, "nic:"+testSiblingSerial)
	for _, hfc := range []*bmov1alpha1.HostFirmwareComponents{inventory, duplicate} {
		if err := c.Create(t.Context(), hfc); err != nil {
			t.Fatal(err)
		}
		checkConflict(hfc)
	}
	deleteObject(t, c, duplicate)
	checkConflict(duplicate)
	deleteObject(t, c, inventory)
	runEvent(t, r, inventory, first, second)
	if mappedReason(findMapping(t, c, first.Name)) != ReasonSynced || mappedReason(findMapping(t, c, second.Name)) != ReasonUnmapped {
		t.Fatal("removing the conflicting inventory did not recover both cards")
	}
}

func TestExplicitClaimMovesBetweenNodes(t *testing.T) {
	f := defaultFixture()
	f.bmhDPUNode = f.nodeName
	f.omitHFC = true
	other := f
	other.nodeName = "other-node"
	other.serial = testSiblingSerial
	other.omitBMH, other.omitAgent, other.omitMachine = true, true, true
	r, c := newReconciler(t, append(fixtureObjects(f), fixtureObjects(other)...)...)
	first := client.ObjectKey{Namespace: testDPFNamespace, Name: testDeviceName}
	second := client.ObjectKey{Namespace: testDPFNamespace, Name: strings.ToLower(other.serial)}
	runEvent(t, r, testDevice(first.Name, f), first)
	runEvent(t, r, testDevice(second.Name, other), second)
	var old bmov1alpha1.BareMetalHost
	if err := c.Get(t.Context(), client.ObjectKey{Namespace: testTenantNamespace, Name: f.bmhName}, &old); err != nil {
		t.Fatal(err)
	}
	next := old.DeepCopy()
	next.Annotations = claimingBMH(old.Name, old.Namespace, other.nodeName, old.UID).Annotations
	if err := c.Update(t.Context(), next); err != nil {
		t.Fatal(err)
	}
	// EnqueueRequestsFromMapFunc delivers both sides of the update.
	runEvent(t, r, &old, first)
	runEvent(t, r, next, second)
	if mappedReason(findMapping(t, c, first.Name)) != ReasonUnmapped || mappedReason(findMapping(t, c, second.Name)) != ReasonSynced {
		t.Fatal("claim change did not move the worker")
	}
}

// Two hardware namespaces can contain same-named Agents. Only the full
// infrastructure reference identifies the Machines whose mappings may change.
func TestSharedAgentReferenceRechecksBothHosts(t *testing.T) {
	first, second := defaultFixture(), defaultFixture()
	first.hostNamespace, second.hostNamespace = "rack-a", "rack-b"
	second.serial, second.nodeName, second.nodeRef = testSiblingSerial, secondDPUNodeName, "worker-rack-b"
	second.machineNamespace = "other-hcp"
	r, c := newReconciler(t, append(fixtureObjects(first), fixtureObjects(second)...)...)
	a := client.ObjectKey{Namespace: testDPFNamespace, Name: strings.ToLower(first.serial)}
	b := client.ObjectKey{Namespace: testDPFNamespace, Name: strings.ToLower(second.serial)}
	reconcileMapping(t, r)
	check := func(reason string) {
		t.Helper()
		for _, f := range []hostFixture{first, second} {
			m := findMapping(t, c, strings.ToLower(f.serial))
			want := ""
			if reason == ReasonSynced {
				want = f.nodeRef
			}
			if mappedReason(m) != reason || m.Status.TenantNodeName != want {
				t.Fatalf("%s: want %s worker %q, got %#v", f.serial, reason, want, m.Status)
			}
		}
	}
	check(ReasonSynced)
	machine := newUnstructured(machineGVK)
	if err := c.Get(t.Context(), client.ObjectKey{Namespace: testTenantNamespace, Name: first.machineName}, machine); err != nil {
		t.Fatal(err)
	}
	runEvent(t, r, machine, a)
	agent := newUnstructured(agentGVK)
	if err := c.Get(t.Context(), client.ObjectKey{Namespace: second.hostNamespace, Name: second.agentName}, agent); err != nil {
		t.Fatal(err)
	}
	change := func(ns string) {
		t.Helper()
		agent.SetAnnotations(map[string]string{agentMachineRefNamespaceAnnotation: ns})
		if err := c.Update(t.Context(), agent); err != nil {
			t.Fatal(err)
		}
	}
	change("")
	runEvent(t, r, agent, b)
	if m := findMapping(t, c, b.Name); mappedReason(m) != ReasonInvalid || m.Status.TenantNodeName != "" {
		t.Fatalf("missing Agent reference namespace must clear the worker: %#v", m.Status)
	}
	change(testTenantNamespace)
	runEvent(t, r, agent, a, b)
	check(ReasonAmbiguous)
	// The old side of the update must recover the other host.
	old := agent.DeepCopy()
	change(second.machineNamespace)
	runEvent(t, r, old, a, b)
	runEvent(t, r, agent, b)
	check(ReasonSynced)
}

func TestMachineReferenceChanges(t *testing.T) {
	f := defaultFixture()
	r, c := newReconciler(t, fixtureObjects(f)...)
	key := client.ObjectKey{Namespace: testDPFNamespace, Name: testDeviceName}
	machine := newUnstructured(machineGVK)
	if err := c.Get(t.Context(), client.ObjectKey{Namespace: testTenantNamespace, Name: f.machineName}, machine); err != nil {
		t.Fatal(err)
	}
	check := func(reason string) {
		t.Helper()
		m := findMapping(t, c, key.Name)
		if mappedReason(m) != reason || (reason == ReasonSynced && m.Status.TenantNodeName != testNodeName) ||
			(reason != ReasonSynced && (m.Status.TenantNodeName != "" || m.Status.MachineRef != nil || m.Status.AgentMachineRef != nil)) {
			t.Fatalf("want %s, got %#v", reason, m.Status)
		}
	}
	// A Machine event can arrive before the device creates its mapping.
	runEvent(t, r, machine)
	runEvent(t, r, testDevice(testDeviceName, f), key)
	check(ReasonSynced)
	other := machine.DeepCopy()
	other.SetName("replacement-machine")
	other.SetUID("replacement")
	other.SetResourceVersion("")
	if err := c.Create(t.Context(), other); err != nil {
		t.Fatal(err)
	}
	runEvent(t, r, other, key)
	check(ReasonAmbiguous)
	deleteObject(t, c, machine)
	runEvent(t, r, machine, key)
	check(ReasonSynced)
	m := findMapping(t, c, key.Name)
	if m.Status.MachineRef == nil || m.Status.AgentMachineRef == nil || m.Status.MachineRef.Name != other.GetName() || m.Status.AgentMachineRef.Name != f.machineName {
		t.Fatalf("resolved by Machine name instead of infrastructureRef: %#v", m.Status)
	}
	// Relinking alone invalidates the old worker, even if nodeRef is unchanged.
	old := other.DeepCopy()
	if err := unstructured.SetNestedField(other.Object, "new-infra", "spec", "infrastructureRef", "name"); err != nil {
		t.Fatal(err)
	}
	if err := c.Update(t.Context(), other); err != nil {
		t.Fatal(err)
	}
	runEvent(t, r, other)
	runEvent(t, r, old, key)
	check(ReasonInvalid)
}
