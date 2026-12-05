package hostreboot

import (
	"context"
	"strings"
	"testing"
	"time"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	provisioningv1alpha1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/hostmapping"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	eventrecord "k8s.io/client-go/tools/record"
	clusterv1 "open-cluster-management.io/api/cluster/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

const (
	testAgentName = "agent-1"
	testBMHName   = "nvd-srv-23"
)

type hostFixture struct {
	bmhName       string
	nodeName      string
	serial        string
	agentName     string
	machineName   string
	mcName        string
	nodeRef       string
	agentCluster  string
	bmhSerial     string
	dpuCluster    string
	extraBMH      bool
	orphanDPU     bool
	live          bool
	omitMC        bool
	omitBMH       bool
	omitAgent     bool
	omitAgentMach bool
	omitNodeRef   bool

	// omitNodeCondition emulates the pinned DPF, which sets the annotation on
	// the DPUNode and the Rebooted condition on the DPU, not on the DPUNode.
	omitNodeCondition bool
	dpuSince          time.Time
	// shadowNode adds a same-named DPUNode in another namespace.
	shadowNode bool
	// agentBMC sets the Agent inventory BMC address for identity checks.
	agentBMC string
	// agentUnbound leaves the Agent without a cluster binding.
	agentUnbound bool
	// ownerUID overrides the Machine owner UID (default machine-uid).
	ownerUID string
	// omitDPU removes the DPU object while keeping the live DPUNode.
	omitDPU bool
	// agentBMHLabel overrides the Agent's agent-install.openshift.io/bmh label.
	agentBMHLabel string
	// agentClusterNamespace overrides the namespace in clusterDeploymentName.
	agentClusterNamespace string
}

func defaultFixture() hostFixture {
	return hostFixture{
		bmhName:     testBMHName,
		nodeName:    "dpu-node-worker-1",
		serial:      "MT2536600EMJ",
		agentName:   testAgentName,
		machineName: "tenant-workers-zjx7t-6xq4z",
		mcName:      testClusterName,
		nodeRef:     testNodeName,
		live:        true,
	}
}

func fixtureObjects(f hostFixture) []client.Object {
	if f.serial == "" {
		f.serial = "MT2536600EMJ"
	}
	device := strings.ToLower(f.serial)
	objs := make([]client.Object, 0, 8)

	if !f.omitMC {
		objs = append(objs, &clusterv1.ManagedCluster{
			ObjectMeta: metav1.ObjectMeta{
				Name: f.mcName,
				UID:  types.UID("mc-uid"),
			},
		})
	}

	if !f.omitBMH {
		serial := f.serial
		if f.bmhSerial != "" {
			serial = f.bmhSerial
		}
		objs = append(objs, &bmov1alpha1.BareMetalHost{
			ObjectMeta: metav1.ObjectMeta{
				Name:      f.bmhName,
				Namespace: "clusters-tenant",
				UID:       types.UID("bmh-uid"),
				Annotations: map[string]string{
					hostmapping.BMHSerialsAnnotation: serial,
				},
			},
			Spec: bmov1alpha1.BareMetalHostSpec{
				BMC: bmov1alpha1.BMCDetails{
					Address:                        "redfish-virtualmedia+https://10.6.136.2",
					CredentialsName:                f.bmhName + "-bmc-secret",
					DisableCertificateVerification: true,
				},
			},
		})
	}

	if f.extraBMH {
		objs = append(objs, &bmov1alpha1.BareMetalHost{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "nvd-srv-99",
				Namespace: "clusters-tenant",
				Annotations: map[string]string{
					hostmapping.BMHSerialsAnnotation: f.serial,
				},
			},
			Spec: bmov1alpha1.BareMetalHostSpec{
				BMC: bmov1alpha1.BMCDetails{
					Address:         "redfish-virtualmedia+https://10.6.136.9",
					CredentialsName: "nvd-srv-99-bmc-secret",
				},
			},
		})
	}

	objs = append(objs, &provisioningv1alpha1.DPUDevice{
		ObjectMeta: metav1.ObjectMeta{Name: device, Namespace: "dpf-operator-system"},
		Spec:       provisioningv1alpha1.DPUDeviceSpec{SerialNumber: f.serial},
	})
	nodeName := f.nodeName
	if f.orphanDPU {
		nodeName = ""
	}
	if !f.omitDPU {
		objs = append(objs, &provisioningv1alpha1.DPU{
			ObjectMeta: metav1.ObjectMeta{
				Name:      f.nodeName + "-" + device,
				Namespace: "dpf-operator-system",
				UID:       types.UID("dpu-uid"),
			},
			Spec: provisioningv1alpha1.DPUSpec{
				DPUNodeName:   nodeName,
				DPUDeviceName: device,
				SerialNumber:  f.serial,
				Cluster:       provisioningv1alpha1.K8sCluster{Name: f.dpuCluster},
			},
			Status: func() provisioningv1alpha1.DPUStatus {
				if f.dpuSince.IsZero() {
					return provisioningv1alpha1.DPUStatus{}
				}
				return provisioningv1alpha1.DPUStatus{Conditions: []metav1.Condition{{
					Type:               string(provisioningv1alpha1.DPUCondRebooted),
					Status:             metav1.ConditionFalse,
					Reason:             ReasonWaitingForManualPowerCycleOrReboot,
					LastTransitionTime: metav1.NewTime(f.dpuSince),
				}}}
			}(),
		})
	}

	node := &provisioningv1alpha1.DPUNode{
		ObjectMeta: metav1.ObjectMeta{
			Name:      f.nodeName,
			Namespace: "dpf-operator-system",
			UID:       types.UID("dpunode-uid"),
		},
		Spec: provisioningv1alpha1.DPUNodeSpec{
			DPUs: []provisioningv1alpha1.DPURef{{Name: device}},
		},
	}
	if f.live {
		node.Spec.NodeRebootMethod = &provisioningv1alpha1.NodeRebootMethod{External: &provisioningv1alpha1.External{}}
		node.Annotations = map[string]string{
			provisioningv1alpha1.DPUNodeExternalRebootRequiredAnnotation: "",
		}
		if !f.omitNodeCondition {
			since := metav1.NewTime(time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC))
			node.Status.Conditions = []metav1.Condition{{
				Type:               string(provisioningv1alpha1.DPUNodeConditionRebootInProgress),
				Status:             metav1.ConditionTrue,
				Reason:             ReasonWaitForExternalReboot,
				LastTransitionTime: since,
			}}
		}
	}
	objs = append(objs, node)

	if f.shadowNode {
		// Same name in another namespace, live: the map must not bind this DPU
		// to it.
		objs = append(objs, &provisioningv1alpha1.DPUNode{
			ObjectMeta: metav1.ObjectMeta{Name: f.nodeName, Namespace: "other"},
			Spec: provisioningv1alpha1.DPUNodeSpec{
				NodeRebootMethod: &provisioningv1alpha1.NodeRebootMethod{External: &provisioningv1alpha1.External{}},
			},
			Status: provisioningv1alpha1.DPUNodeStatus{Conditions: []metav1.Condition{{
				Type:   string(provisioningv1alpha1.DPUNodeConditionRebootInProgress),
				Status: metav1.ConditionTrue,
				Reason: ReasonWaitForExternalReboot,
			}}},
		})
		shadow := objs[len(objs)-1].(*provisioningv1alpha1.DPUNode)
		shadow.Annotations = map[string]string{
			provisioningv1alpha1.DPUNodeExternalRebootRequiredAnnotation: "",
		}
	}

	if !f.omitAgent {
		cluster := f.agentCluster
		if cluster == "" {
			cluster = f.mcName
		}
		if f.agentUnbound {
			cluster = ""
		}
		clusterNamespace := f.agentClusterNamespace
		if clusterNamespace == "" {
			clusterNamespace = "clusters-tenant"
		}
		bmhLabel := f.bmhName
		if f.agentBMHLabel != "" {
			bmhLabel = f.agentBMHLabel
		}
		metadata := map[string]any{
			"name":      f.agentName,
			"namespace": "clusters-tenant",
			"uid":       "agent-uid",
			"labels": map[string]any{
				agentBMHLabel:        bmhLabel,
				agentMachineRefLabel: f.machineName,
			},
			"annotations": map[string]any{
				agentMachineRefNamespaceAnnotation: "clusters-tenant",
			},
		}
		agent := map[string]any{
			"apiVersion": agentGVK.GroupVersion().String(),
			"kind":       agentGVK.Kind,
			"metadata":   metadata,
			"spec": map[string]any{
				"clusterDeploymentName": map[string]any{
					"name":      cluster,
					"namespace": clusterNamespace,
				},
			},
		}
		if f.agentBMC != "" {
			agent["status"] = map[string]any{
				"inventory": map[string]any{"bmcAddress": f.agentBMC},
			}
		}
		objs = append(objs, &unstructured.Unstructured{Object: agent})
	}

	if !f.omitAgentMach {
		ownerUID := f.ownerUID
		if ownerUID == "" {
			ownerUID = "machine-uid"
		}
		objs = append(objs, &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": defaultAgentMachineGVK.GroupVersion().String(),
			"kind":       defaultAgentMachineGVK.Kind,
			"metadata": map[string]any{
				"name":      f.machineName,
				"namespace": "clusters-tenant",
				"ownerReferences": []any{map[string]any{
					"apiVersion": "cluster.x-k8s.io/v1beta1",
					"kind":       "Machine",
					"name":       f.machineName,
					"uid":        ownerUID,
					"controller": true,
				}},
			},
			"status": map[string]any{
				"agentRef": map[string]any{
					"namespace": "clusters-tenant",
					"name":      f.agentName,
				},
			},
		}})

		status := map[string]any{}
		if !f.omitNodeRef {
			status["nodeRef"] = map[string]any{"name": f.nodeRef}
		}
		objs = append(objs, &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": defaultMachineGVK.GroupVersion().String(),
			"kind":       defaultMachineGVK.Kind,
			"metadata": map[string]any{
				"name":      f.machineName,
				"namespace": "clusters-tenant",
				"uid":       "machine-uid",
			},
			"status": status,
		}})
	}

	return objs
}

func newReconciler(t *testing.T, objs ...client.Object) (*Reconciler, client.Client, *eventrecord.FakeRecorder) {
	t.Helper()
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{
		corev1.AddToScheme,
		provisioningv1alpha1.AddToScheme,
		bmov1alpha1.AddToScheme,
		clusterv1.AddToScheme,
	} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	for _, gvk := range []schema.GroupVersionKind{agentGVK, defaultAgentMachineGVK, defaultMachineGVK} {
		scheme.AddKnownTypeWithName(gvk, &unstructured.Unstructured{})
		scheme.AddKnownTypeWithName(gvk.GroupVersion().WithKind(gvk.Kind+"List"), &unstructured.UnstructuredList{})
	}
	c := fake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(&clusterv1.ManagedCluster{}).
		WithObjects(objs...).
		WithIndex(&provisioningv1alpha1.DPU{}, dpuNodeIndexField, dpuNodeIndex).
		WithIndex(&bmov1alpha1.BareMetalHost{}, bmhSerialIndexField, bmhSerialIndex).
		Build()
	recorder := eventrecord.NewFakeRecorder(30)
	return &Reconciler{Client: c, APIReader: c, Recorder: recorder}, c, recorder
}

func drainEvents(recorder *eventrecord.FakeRecorder) string {
	var out strings.Builder
	for {
		select {
		case event := <-recorder.Events:
			out.WriteString(event)
			out.WriteString("\n")
		default:
			return out.String()
		}
	}
}

func reconcileNamed(t *testing.T, r *Reconciler, name string) {
	t.Helper()
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: name}}); err != nil {
		t.Fatal(err)
	}
}

func getMC(t *testing.T, c client.Client, name string) clusterv1.ManagedCluster {
	t.Helper()
	var mc clusterv1.ManagedCluster
	if err := c.Get(context.Background(), types.NamespacedName{Name: name}, &mc); err != nil {
		t.Fatal(err)
	}
	return mc
}

func decodeMC(t *testing.T, mc clusterv1.ManagedCluster) Record {
	t.Helper()
	raw, ok := mc.Annotations[RebootRequiredAnnotation]
	if !ok {
		t.Fatalf("annotation %s missing", RebootRequiredAnnotation)
	}
	record, err := DecodeRecord(raw)
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func TestReconcilePublishes(t *testing.T) {
	r, c, _ := newReconciler(t, fixtureObjects(defaultFixture())...)
	reconcileNamed(t, r, testClusterName)

	mc := getMC(t, c, testClusterName)
	record := decodeMC(t, mc)
	if record.ClusterUID != "mc-uid" {
		t.Fatalf("clusterUID = %q, want mc-uid", record.ClusterUID)
	}
	if len(record.Hosts) != 1 {
		t.Fatalf("hosts = %#v, want one", record.Hosts)
	}
	host := record.Hosts[0]
	if host.BMH.Name != testBMHName || host.Node != testNodeName || host.Agent.Name != testAgentName {
		t.Fatalf("host = %#v, want BMH/Node/Agent", host)
	}
	condition := meta.FindStatusCondition(mc.Status.Conditions, ConditionHostRebootRequired)
	if condition == nil || condition.Status != metav1.ConditionTrue || condition.Reason != ReasonHostRebootPending {
		t.Fatalf("condition = %#v, want True/HostRebootPending", condition)
	}
}

func TestReconcileSerialTrim(t *testing.T) {
	fixture := defaultFixture()
	fixture.bmhSerial = "  mt2536600emj "
	r, c, _ := newReconciler(t, fixtureObjects(fixture)...)
	reconcileNamed(t, r, testClusterName)
	if record := decodeMC(t, getMC(t, c, testClusterName)); len(record.Hosts) != 1 {
		t.Fatalf("hosts = %#v, want one after trimming", record.Hosts)
	}
}

func TestReconcileMissingBMHSerial(t *testing.T) {
	fixture := defaultFixture()
	fixture.omitBMH = true
	r, c, recorder := newReconciler(t, fixtureObjects(fixture)...)
	reconcileNamed(t, r, testClusterName)

	mc := getMC(t, c, testClusterName)
	if _, ok := mc.Annotations[RebootRequiredAnnotation]; ok {
		t.Fatal("annotation present, want none")
	}
	if events := drainEvents(recorder); !strings.Contains(events, EventHostNotBound) {
		t.Fatalf("events = %q, want %s", events, EventHostNotBound)
	}
}

func TestReconcileAmbiguousSerial(t *testing.T) {
	objs := fixtureObjects(defaultFixture())
	objs = append(objs, &bmov1alpha1.BareMetalHost{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "nvd-srv-24",
			Namespace: "clusters-tenant",
			Annotations: map[string]string{
				hostmapping.BMHSerialsAnnotation: "MT2536600EMJ",
			},
		},
	})
	r, c, recorder := newReconciler(t, objs...)
	reconcileNamed(t, r, testClusterName)

	mc := getMC(t, c, testClusterName)
	if _, ok := mc.Annotations[RebootRequiredAnnotation]; ok {
		t.Fatal("annotation present, want none")
	}
	if events := drainEvents(recorder); !strings.Contains(events, EventHostMappingInvalid) {
		t.Fatalf("events = %q, want %s", events, EventHostMappingInvalid)
	}
}

func TestReconcilePublishesALiveDPUNodeWithoutADPU(t *testing.T) {
	fixture := defaultFixture()
	fixture.omitDPU = true
	r, c, _ := newReconciler(t, fixtureObjects(fixture)...)
	setNodeAnnotation(t, c, BMHAnnotation, "clusters-tenant/nvd-srv-23")
	reconcileNamed(t, r, testClusterName)

	record := decodeMC(t, getMC(t, c, testClusterName))
	if len(record.Hosts) != 1 {
		t.Fatalf("hosts = %#v, want the live request even without a DPU object", record.Hosts)
	}
	host := record.Hosts[0]
	if host.BMH.Name != testBMHName || host.Node != testNodeName {
		t.Fatalf("host = %#v, want the evidence-resolved BMH and node", host)
	}
}

func TestReconcileDoesNotPublishAnUnattributableInvalidSource(t *testing.T) {
	fixture := defaultFixture()
	// The Agent's cluster binding is outside its namespace: Invalid, no tenant.
	fixture.agentClusterNamespace = "another-namespace"
	objs := fixtureObjects(fixture)
	objs = append(objs, &clusterv1.ManagedCluster{ObjectMeta: metav1.ObjectMeta{Name: "other"}})
	r, c, recorder := newReconciler(t, objs...)

	reconcileNamed(t, r, testClusterName)
	reconcileNamed(t, r, "other")

	for _, name := range []string{testClusterName, "other"} {
		mc := getMC(t, c, name)
		if _, ok := mc.Annotations[RebootRequiredAnnotation]; ok {
			t.Fatalf("cluster %s received an unattributable invalid source", name)
		}
		if condition := meta.FindStatusCondition(mc.Status.Conditions, ConditionHostRebootRequired); condition != nil {
			t.Fatalf("cluster %s received condition %#v for an unattributable source", name, condition)
		}
	}
	if events := drainEvents(recorder); !strings.Contains(events, EventHostMappingInvalid) {
		t.Fatalf("events = %q, want %s on the DPUNode", events, EventHostMappingInvalid)
	}
}

func TestReconcileMissingAgent(t *testing.T) {
	fixture := defaultFixture()
	fixture.omitAgent = true
	r, c, recorder := newReconciler(t, fixtureObjects(fixture)...)
	reconcileNamed(t, r, testClusterName)

	mc := getMC(t, c, testClusterName)
	if _, ok := mc.Annotations[RebootRequiredAnnotation]; ok {
		t.Fatal("annotation present, want none")
	}
	if events := drainEvents(recorder); !strings.Contains(events, EventHostNotBound) {
		t.Fatalf("events = %q, want %s", events, EventHostNotBound)
	}
}

func TestReconcileMissingAgentMachine(t *testing.T) {
	fixture := defaultFixture()
	fixture.omitAgentMach = true
	r, c, _ := newReconciler(t, fixtureObjects(fixture)...)
	reconcileNamed(t, r, testClusterName)

	mc := getMC(t, c, testClusterName)
	record := decodeMC(t, mc)
	if len(record.Hosts) != 0 || len(record.InvalidSources) != 1 {
		t.Fatalf("record = %#v, want one invalid source and no hosts", record)
	}
	condition := meta.FindStatusCondition(mc.Status.Conditions, ConditionHostRebootRequired)
	if condition == nil || condition.Reason != ReasonHostMappingInvalid {
		t.Fatalf("condition = %#v, want HostMappingInvalid", condition)
	}
}

func TestReconcileMissingNodeRef(t *testing.T) {
	fixture := defaultFixture()
	fixture.omitNodeRef = true
	r, c, _ := newReconciler(t, fixtureObjects(fixture)...)
	reconcileNamed(t, r, testClusterName)

	mc := getMC(t, c, testClusterName)
	record := decodeMC(t, mc)
	if len(record.Hosts) != 1 {
		t.Fatalf("hosts = %#v, want the live reboot even without a node", record.Hosts)
	}
	if record.Hosts[0].Node != "" {
		t.Fatalf("node = %q, want empty while the host is joining", record.Hosts[0].Node)
	}
	condition := meta.FindStatusCondition(mc.Status.Conditions, ConditionHostRebootRequired)
	if condition == nil || condition.Status != metav1.ConditionTrue || condition.Reason != ReasonHostRebootPending {
		t.Fatalf("condition = %#v, want True/HostRebootPending", condition)
	}
}

func TestReconcileClears(t *testing.T) {
	r, c, _ := newReconciler(t, fixtureObjects(defaultFixture())...)
	reconcileNamed(t, r, testClusterName)
	if _, ok := getMC(t, c, testClusterName).Annotations[RebootRequiredAnnotation]; !ok {
		t.Fatal("annotation missing after publish")
	}

	var node provisioningv1alpha1.DPUNode
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: "dpf-operator-system", Name: "dpu-node-worker-1"}, &node); err != nil {
		t.Fatal(err)
	}
	delete(node.Annotations, provisioningv1alpha1.DPUNodeExternalRebootRequiredAnnotation)
	node.Status.Conditions[0].Status = metav1.ConditionFalse
	if err := c.Update(context.Background(), &node); err != nil {
		t.Fatal(err)
	}

	reconcileNamed(t, r, testClusterName)
	mc := getMC(t, c, testClusterName)
	if _, ok := mc.Annotations[RebootRequiredAnnotation]; ok {
		t.Fatal("annotation still present after clear")
	}
	if condition := meta.FindStatusCondition(mc.Status.Conditions, ConditionHostRebootRequired); condition == nil || condition.Status != metav1.ConditionFalse {
		t.Fatalf("condition = %#v, want False", condition)
	}
}

func TestReconcileSkipsUnrelatedCluster(t *testing.T) {
	objs := fixtureObjects(defaultFixture())
	objs = append(objs, &clusterv1.ManagedCluster{ObjectMeta: metav1.ObjectMeta{Name: "other"}})
	r, c, _ := newReconciler(t, objs...)
	reconcileNamed(t, r, "other")

	mc := getMC(t, c, "other")
	if len(mc.Annotations) != 0 {
		t.Fatalf("annotations = %#v, want none", mc.Annotations)
	}
	if condition := meta.FindStatusCondition(mc.Status.Conditions, ConditionHostRebootRequired); condition != nil {
		t.Fatalf("condition = %#v, want none", condition)
	}
}

func TestReconcileSinceFromDPUCondition(t *testing.T) {
	fixture := defaultFixture()
	fixture.omitNodeCondition = true
	fixture.dpuSince = time.Date(2026, 12, 2, 9, 30, 0, 0, time.UTC)
	r, c, _ := newReconciler(t, fixtureObjects(fixture)...)
	reconcileNamed(t, r, testClusterName)

	record := decodeMC(t, getMC(t, c, testClusterName))
	if len(record.Hosts) != 1 {
		t.Fatalf("hosts = %#v, want one on the pinned DPF signal", record.Hosts)
	}
	if !record.Hosts[0].Since.Equal(&metav1.Time{Time: fixture.dpuSince}) {
		t.Fatalf("since = %v, want %v", record.Hosts[0].Since, fixture.dpuSince)
	}
}

func TestBuildHostMapIgnoresSameNamedDPUNodeInAnotherNamespace(t *testing.T) {
	fixture := defaultFixture()
	fixture.dpuCluster = testClusterName
	fixture.live = false      // the owned DPUNode is not rebooting
	fixture.shadowNode = true // a same-named DPUNode in another namespace is
	r, _, _ := newReconciler(t, fixtureObjects(fixture)...)

	hostMap, err := r.buildHostMap(context.Background(), testClusterName)
	if err != nil {
		t.Fatal(err)
	}
	if len(hostMap.DPUs) != 1 {
		t.Fatalf("dpus = %#v, want one", hostMap.DPUs)
	}
	if got := hostMap.DPUs[0].Status; got != StatusSynced {
		t.Fatalf("status = %q, want Synced; the map bound a DPUNode from another namespace", got)
	}
}

func TestBuildHostMapRejectsStaleAgentLabel(t *testing.T) {
	fixture := defaultFixture()
	fixture.dpuCluster = testClusterName
	fixture.live = false
	// The BMH BMC is 10.6.136.2; the Agent's inventory says another host.
	fixture.agentBMC = "10.6.136.99"
	r, _, _ := newReconciler(t, fixtureObjects(fixture)...)

	entries, err := r.resolveEntries(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("entries = %#v, want one", entries)
	}
	if got := entries[0].Status; got != StatusAgentMissing {
		t.Fatalf("status = %q, want AgentMissing for a contradictory BMC address", got)
	}
	if entries[0].Cluster != "" {
		t.Fatalf("cluster = %q, want empty for an AgentMissing mapping", entries[0].Cluster)
	}
}

func TestBuildHostMapRejectsMachineOwnerUIDMismatch(t *testing.T) {
	fixture := defaultFixture()
	fixture.dpuCluster = testClusterName
	fixture.live = false
	fixture.ownerUID = "some-other-machine"
	r, _, _ := newReconciler(t, fixtureObjects(fixture)...)

	hostMap, err := r.buildHostMap(context.Background(), testClusterName)
	if err != nil {
		t.Fatal(err)
	}
	if got := hostMap.DPUs[0].Status; got != StatusInvalid {
		t.Fatalf("status = %q, want Invalid for a mismatched owner UID", got)
	}
}

func TestReconcileMissingCluster(t *testing.T) {
	fixture := defaultFixture()
	fixture.omitMC = true
	r, _, recorder := newReconciler(t, fixtureObjects(fixture)...)
	reconcileNamed(t, r, testClusterName)

	if events := drainEvents(recorder); !strings.Contains(events, EventManagedClusterNotFound) {
		t.Fatalf("events = %q, want %s", events, EventManagedClusterNotFound)
	}
}

func TestReconcileClusterUIDChanges(t *testing.T) {
	r, c, _ := newReconciler(t, fixtureObjects(defaultFixture())...)
	reconcileNamed(t, r, testClusterName)
	if record := decodeMC(t, getMC(t, c, testClusterName)); record.ClusterUID != "mc-uid" {
		t.Fatalf("clusterUID = %q, want mc-uid", record.ClusterUID)
	}

	old := getMC(t, c, testClusterName)
	if err := c.Delete(context.Background(), &old); err != nil {
		t.Fatal(err)
	}
	recreated := &clusterv1.ManagedCluster{ObjectMeta: metav1.ObjectMeta{Name: testClusterName, UID: types.UID("mc-uid-2")}}
	if err := c.Create(context.Background(), recreated); err != nil {
		t.Fatal(err)
	}

	reconcileNamed(t, r, testClusterName)
	if record := decodeMC(t, getMC(t, c, testClusterName)); record.ClusterUID != "mc-uid-2" {
		t.Fatalf("clusterUID = %q, want mc-uid-2", record.ClusterUID)
	}
}

func TestReconcilePreservesForeignFields(t *testing.T) {
	fixture := defaultFixture()
	objs := fixtureObjects(fixture)
	mc := objs[0].(*clusterv1.ManagedCluster)
	mc.Annotations = map[string]string{"foreign": "keep"}
	meta.SetStatusCondition(&mc.Status.Conditions, metav1.Condition{
		Type: "Foreign", Status: metav1.ConditionTrue, Reason: "Keep",
	})
	r, c, _ := newReconciler(t, objs...)
	reconcileNamed(t, r, testClusterName)

	got := getMC(t, c, testClusterName)
	if got.Annotations["foreign"] != "keep" {
		t.Fatal("foreign annotation was removed")
	}
	if condition := meta.FindStatusCondition(got.Status.Conditions, "Foreign"); condition == nil {
		t.Fatal("foreign condition was removed")
	}
}

func TestReconcileClearsStaleMarker(t *testing.T) {
	raw, err := EncodeRecord(testRecord("old-worker"))
	if err != nil {
		t.Fatal(err)
	}
	mc := &clusterv1.ManagedCluster{ObjectMeta: metav1.ObjectMeta{
		Name:        testClusterName,
		Annotations: map[string]string{RebootRequiredAnnotation: raw},
	}}
	meta.SetStatusCondition(&mc.Status.Conditions, metav1.Condition{
		Type:   ConditionHostRebootRequired,
		Status: metav1.ConditionTrue,
		Reason: ReasonHostRebootPending,
	})

	r, c, _ := newReconciler(t, mc)
	reconcileNamed(t, r, testClusterName)

	got := getMC(t, c, testClusterName)
	if _, ok := got.Annotations[RebootRequiredAnnotation]; ok {
		t.Fatal("stale annotation still present")
	}
	condition := meta.FindStatusCondition(got.Status.Conditions, ConditionHostRebootRequired)
	if condition == nil || condition.Status != metav1.ConditionFalse {
		t.Fatalf("condition = %#v, want False", condition)
	}
}

func TestReconcileAgentDeleted(t *testing.T) {
	r, c, _ := newReconciler(t, fixtureObjects(defaultFixture())...)
	reconcileNamed(t, r, testClusterName)
	if _, ok := getMC(t, c, testClusterName).Annotations[RebootRequiredAnnotation]; !ok {
		t.Fatal("annotation missing after publish")
	}

	agent := newUnstructured(agentGVK)
	agent.SetNamespace("clusters-tenant")
	agent.SetName(testAgentName)
	if err := c.Delete(context.Background(), agent); err != nil {
		t.Fatal(err)
	}

	reconcileNamed(t, r, testClusterName)
	mc := getMC(t, c, testClusterName)
	if _, ok := mc.Annotations[RebootRequiredAnnotation]; ok {
		t.Fatal("annotation still present after the Agent was deleted")
	}
	condition := meta.FindStatusCondition(mc.Status.Conditions, ConditionHostRebootRequired)
	if condition == nil || condition.Status != metav1.ConditionFalse {
		t.Fatalf("condition = %#v, want False", condition)
	}
}
