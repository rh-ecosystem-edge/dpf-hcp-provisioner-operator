package dpuhostmapping

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	provisioningv1alpha1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	operatorv1alpha1 "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/api/v1alpha1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

const (
	testAgentName       = "agent-1"
	testBMHName         = "nvd-srv-23"
	testTenantNamespace = "clusters-tenant"
	testDPFNamespace    = "dpf-operator-system"
	testSerial          = "MT2536600EMJ"
	testSiblingSerial   = "MT2536600EMK"
	testNICMode         = string(provisioningv1alpha1.NicMode)
	testDeviceName      = "mt2536600emj"
	testOtherDevice     = "another-device"
	testDeviceUID       = types.UID("device-uid-" + testDeviceName)
	testDPUName         = "dpu-node-worker-1-mt2536600emj"
	testDPUNodeName     = "dpu-node-worker-1"
	testFixtureSince    = "2026-12-02T10:00:00Z"
	testMachineAPIVer   = "cluster.x-k8s.io/v1beta1"
)

type hostFixture struct {
	bmhName     string
	nodeName    string
	serial      string
	agentName   string
	machineName string
	mcName      string
	nodeRef     string
	extraBMH    bool
	// unlisted leaves the device out of the DPUNode's spec.dpus.
	unlisted bool
	// rebootRequested adds DPF's external-reboot request to the DPUNode.
	rebootRequested bool
	omitBMH         bool
	omitAgent       bool
	omitMachine     bool
	omitNodeRef     bool

	// omitNodeCondition leaves only the annotation on the DPUNode, without the
	// RebootInProgress=True/WaitForExternalReboot condition DPF sets with it.
	omitNodeCondition bool
	// dpuPhase sets the DPU phase.
	dpuPhase string
	// staleDPURebooted puts Rebooted=False/WaitingForManualPowerCycleOrReboot
	// on the DPU at this time. DPF leaves it there after the DPU is Ready and
	// does not move it when it asks again, so it is not a request time.
	staleDPURebooted time.Time
	// shadowNode adds a same-named DPUNode in another namespace.
	shadowNode bool
	// agentUnbound leaves the Agent without a cluster binding.
	agentUnbound bool
	// omitDPU removes the DPU object; the device and its mapping stay.
	omitDPU bool
	// omitDevice removes the DPUDevice (and its DPU) while the DPUNode still
	// lists it.
	omitDevice bool
	// deviceNotReady leaves the DPUDevice without Ready=True.
	deviceNotReady bool
	// omitObservedSerial leaves DPUDevice.status.serialNumber empty.
	omitObservedSerial bool
	// dpuMode sets DPUDevice.status.dpuMode (default dpu).
	dpuMode string
	// bmhDPUNode sets the explicit host.dpu.hcp.io/dpu-node annotation on the BMH.
	bmhDPUNode string
	// bmhAnnotationPresent forces the annotation to exist even when empty.
	bmhAnnotationPresent bool
	// omitHFC removes the HostFirmwareComponents object.
	omitHFC bool
	// hfcSerial overrides the serial in the HFC NIC components.
	hfcSerial string
	// hfcOwnerUID overrides the HFC owner UID (default bmh-uid).
	hfcOwnerUID string
	// hfcComponents overrides the HFC component list.
	hfcComponents []string
	// hostNamespace holds the BMH and the Agent (default clusters-tenant). On
	// HyperShift it is the shared hardware namespace.
	hostNamespace string
	// machineNamespace holds the AgentMachine and Machine and is the
	// namespace of the Agent's clusterDeploymentName (default
	// clusters-tenant). On HyperShift it is the hosted control-plane namespace.
	machineNamespace string
}

func defaultFixture() hostFixture {
	return hostFixture{
		bmhName:         testBMHName,
		nodeName:        "dpu-node-worker-1",
		serial:          testSerial,
		agentName:       testAgentName,
		machineName:     "tenant-workers-zjx7t-6xq4z",
		mcName:          testClusterName,
		nodeRef:         testNodeName,
		rebootRequested: true,
	}
}

func fixtureObjects(f hostFixture) []client.Object {
	if f.serial == "" {
		f.serial = testSerial
	}
	device := strings.ToLower(f.serial)
	if f.hostNamespace == "" {
		f.hostNamespace = testTenantNamespace
	}
	if f.machineNamespace == "" {
		f.machineNamespace = testTenantNamespace
	}
	objs := make([]client.Object, 0, 8)

	if !f.omitBMH {
		annotations := map[string]string{}
		if f.bmhDPUNode != "" {
			annotations[BMHDPUNodeAnnotation] = testDPFNamespace + "/" + f.bmhDPUNode
		} else if f.bmhAnnotationPresent {
			annotations[BMHDPUNodeAnnotation] = ""
		}
		bmh := &bmov1alpha1.BareMetalHost{
			ObjectMeta: metav1.ObjectMeta{
				Name:        f.bmhName,
				Namespace:   f.hostNamespace,
				UID:         types.UID("bmh-uid"),
				Annotations: annotations,
			},
			Spec: bmov1alpha1.BareMetalHostSpec{
				BMC: bmov1alpha1.BMCDetails{
					Address:                        "redfish-virtualmedia+https://10.6.136.2",
					CredentialsName:                f.bmhName + "-bmc-secret",
					DisableCertificateVerification: true,
				},
			},
		}
		objs = append(objs, bmh)
		if !f.omitHFC {
			hfcSerial := f.serial
			if f.hfcSerial != "" {
				hfcSerial = f.hfcSerial
			}
			componentNames := f.hfcComponents
			if componentNames == nil {
				componentNames = []string{"bmc", "bios", "nic:" + hfcSerial}
			}
			ownerUID := f.hfcOwnerUID
			if ownerUID == "" {
				ownerUID = "bmh-uid"
			}
			// BMO uses controllerutil.SetOwnerReference, which leaves the
			// controller flag unset.
			hfc := &bmov1alpha1.HostFirmwareComponents{
				ObjectMeta: metav1.ObjectMeta{
					Name:      f.bmhName,
					Namespace: f.hostNamespace,
					OwnerReferences: []metav1.OwnerReference{{
						APIVersion: bmov1alpha1.GroupVersion.String(),
						Kind:       "BareMetalHost",
						Name:       f.bmhName,
						UID:        types.UID(ownerUID),
					}},
				},
			}
			for _, name := range componentNames {
				hfc.Status.Components = append(hfc.Status.Components, bmov1alpha1.FirmwareComponentStatus{Component: name})
			}
			objs = append(objs, hfc)
		}
	}

	if f.extraBMH {
		extra := &bmov1alpha1.BareMetalHost{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "nvd-srv-99",
				Namespace: f.hostNamespace,
				UID:       types.UID("bmh-uid-extra"),
			},
			Spec: bmov1alpha1.BareMetalHostSpec{
				BMC: bmov1alpha1.BMCDetails{
					Address:         "redfish-virtualmedia+https://10.6.136.9",
					CredentialsName: "nvd-srv-99-bmc-secret",
				},
			},
		}
		objs = append(objs, extra)
		if !f.omitHFC {
			objs = append(objs, &bmov1alpha1.HostFirmwareComponents{
				ObjectMeta: metav1.ObjectMeta{
					Name:      extra.Name,
					Namespace: extra.Namespace,
					OwnerReferences: []metav1.OwnerReference{{
						APIVersion: bmov1alpha1.GroupVersion.String(),
						Kind:       "BareMetalHost",
						Name:       extra.Name,
						UID:        extra.UID,
					}},
				},
				Status: bmov1alpha1.HostFirmwareComponentsStatus{
					Components: []bmov1alpha1.FirmwareComponentStatus{{Component: "nic:" + f.serial}},
				},
			})
		}
	}

	if !f.omitDevice {
		objs = append(objs, testDevice(device, f))
	}
	if !f.omitDPU && !f.omitDevice {
		objs = append(objs, &provisioningv1alpha1.DPU{
			ObjectMeta: metav1.ObjectMeta{
				Name:      f.nodeName + "-" + device,
				Namespace: "dpf-operator-system",
				UID:       types.UID("dpu-uid"),
			},
			Spec: provisioningv1alpha1.DPUSpec{
				DPUNodeName:   f.nodeName,
				DPUDeviceName: device,
				SerialNumber:  f.serial,
			},
			Status: func() provisioningv1alpha1.DPUStatus {
				status := provisioningv1alpha1.DPUStatus{Phase: provisioningv1alpha1.DPUPhase(f.dpuPhase)}
				if f.staleDPURebooted.IsZero() {
					return status
				}
				status.Conditions = []metav1.Condition{{
					Type:               string(provisioningv1alpha1.DPUCondRebooted),
					Status:             metav1.ConditionFalse,
					Reason:             "WaitingForManualPowerCycleOrReboot",
					LastTransitionTime: metav1.NewTime(f.staleDPURebooted),
				}}
				return status
			}(),
		})
	}

	node := &provisioningv1alpha1.DPUNode{
		ObjectMeta: metav1.ObjectMeta{
			Name:      f.nodeName,
			Namespace: "dpf-operator-system",
			UID:       types.UID("dpunode-uid"),
		},
	}
	if !f.unlisted {
		node.Spec.DPUs = []provisioningv1alpha1.DPURef{{Name: device}}
	}
	if f.rebootRequested {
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
		// Same name in another namespace, also requesting a reboot: the map
		// must not bind this DPU to it.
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
		cluster := f.mcName
		if f.agentUnbound {
			cluster = ""
		}
		bmhLabel := f.bmhName
		metadata := map[string]any{
			"name":      f.agentName,
			"namespace": f.hostNamespace,
			"uid":       "agent-uid",
			"labels": map[string]any{
				agentBMHLabel:        bmhLabel,
				agentMachineRefLabel: f.machineName,
			},
			"annotations": map[string]any{
				agentMachineRefNamespaceAnnotation: f.machineNamespace,
			},
		}
		binding := map[string]any{"name": cluster, "namespace": f.machineNamespace}
		agent := map[string]any{
			"apiVersion": agentGVK.GroupVersion().String(),
			"kind":       agentGVK.Kind,
			"metadata":   metadata,
			"spec": map[string]any{
				"clusterDeploymentName": binding,
			},
		}
		objs = append(objs, &unstructured.Unstructured{Object: agent})
	}

	if !f.omitMachine {
		status := map[string]any{}
		if !f.omitNodeRef {
			status["nodeRef"] = map[string]any{"name": f.nodeRef}
		}
		objs = append(objs, &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": machineGVK.GroupVersion().String(),
			"kind":       machineGVK.Kind,
			"metadata": map[string]any{
				"name":      f.machineName,
				"namespace": f.machineNamespace,
				"uid":       "machine-uid",
			},
			// CAPI MachineSet creates one infrastructure object per Machine.
			// CAPA writes its name and namespace to the Agent metadata.
			"spec": map[string]any{
				"providerID": "agent://" + f.agentName,
				"infrastructureRef": map[string]any{
					"apiVersion": "capi-provider.agent-install.openshift.io/v1beta1",
					"kind":       "AgentMachine",
					"name":       f.machineName,
					"namespace":  f.machineNamespace,
					"uid":        "infra-uid",
				},
			},
			"status": status,
		}})
	}

	return objs
}

// testDevice is the DPUDevice DPF discovered for the fixture: Ready, with the
// serial it observed on the card.
func testDevice(name string, f hostFixture) *provisioningv1alpha1.DPUDevice {
	mode := provisioningv1alpha1.DpuMode
	if f.dpuMode != "" {
		mode = provisioningv1alpha1.DpuModeType(f.dpuMode)
	}
	device := &provisioningv1alpha1.DPUDevice{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "dpf-operator-system", UID: types.UID("device-uid-" + name)},
		Spec:       provisioningv1alpha1.DPUDeviceSpec{SerialNumber: f.serial},
		Status:     provisioningv1alpha1.DPUDeviceStatus{DPUMode: mode},
	}
	if !f.omitObservedSerial {
		device.Status.SerialNumber = ptr.To(f.serial)
	}
	if !f.deviceNotReady {
		device.Status.Conditions = []metav1.Condition{{
			Type:               string(provisioningv1alpha1.ConditionDpuDeviceReady),
			Status:             metav1.ConditionTrue,
			Reason:             "Ready",
			LastTransitionTime: metav1.NewTime(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)),
		}}
	}
	return device
}

func newReconciler(t *testing.T, objs ...client.Object) (*Reconciler, client.Client) {
	t.Helper()
	return newReconcilerWithInterceptor(t, interceptor.Funcs{}, objs...)
}

func newReconcilerWithInterceptor(t *testing.T, funcs interceptor.Funcs, objs ...client.Object) (*Reconciler, client.Client) {
	t.Helper()
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{
		provisioningv1alpha1.AddToScheme,
		bmov1alpha1.AddToScheme,
		operatorv1alpha1.AddToScheme,
	} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	for _, gvk := range []schema.GroupVersionKind{agentGVK, machineGVK} {
		scheme.AddKnownTypeWithName(gvk, &unstructured.Unstructured{})
		scheme.AddKnownTypeWithName(gvk.GroupVersion().WithKind(gvk.Kind+"List"), &unstructured.UnstructuredList{})
	}
	builder := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(objs...).
		// The real CRD has a status subresource: Update ignores status and
		// Status().Update ignores everything else.
		WithStatusSubresource(&operatorv1alpha1.DPUHostMapping{})
	for _, index := range mappingIndexes {
		builder.WithIndex(index.obj, index.field, index.fn)
	}
	c := builder.WithInterceptorFuncs(funcs).Build()
	return &Reconciler{
		Client:    c,
		APIReader: c,
	}, c
}

func disabledDPUHostMappingConfig() *operatorv1alpha1.DPFHCPProvisionerConfig {
	return &operatorv1alpha1.DPFHCPProvisionerConfig{
		ObjectMeta: metav1.ObjectMeta{Name: operatorv1alpha1.DefaultConfigName},
		Spec:       operatorv1alpha1.DPFHCPProvisionerConfigSpec{DPUHostMappingEnabled: ptr.To(false)},
	}
}

func reconcileMapping(t *testing.T, r *Reconciler) {
	t.Helper()
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: syncAllKey}); err != nil {
		t.Fatal(err)
	}
}

func reconcileKey(t *testing.T, r *Reconciler, name string) {
	t.Helper()
	key := types.NamespacedName{Namespace: testDPFNamespace, Name: name}
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: key}); err != nil {
		t.Fatal(err)
	}
}

func findMapping(t *testing.T, c client.Client, name string) *operatorv1alpha1.DPUHostMapping {
	t.Helper()
	var obj operatorv1alpha1.DPUHostMapping
	err := c.Get(context.Background(), types.NamespacedName{Namespace: testDPFNamespace, Name: name}, &obj)
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return &obj
}

func managedMappings(t *testing.T, c client.Client) []operatorv1alpha1.DPUHostMapping {
	t.Helper()
	var list operatorv1alpha1.DPUHostMappingList
	if err := c.List(context.Background(), &list); err != nil {
		t.Fatal(err)
	}
	return list.Items
}

func condition(t *testing.T, obj *operatorv1alpha1.DPUHostMapping, conditionType string) metav1.Condition {
	t.Helper()
	found := meta.FindStatusCondition(obj.Status.Conditions, conditionType)
	if found == nil {
		t.Fatalf("condition %s missing: %#v", conditionType, obj.Status.Conditions)
	}
	return *found
}

func staleMapping(namespace, name string) *operatorv1alpha1.DPUHostMapping {
	return &operatorv1alpha1.DPUHostMapping{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name},
		Spec:       operatorv1alpha1.DPUHostMappingSpec{DPUDeviceName: name},
	}
}

func TestMappingCreatesARowForItsDevice(t *testing.T) {
	r, c := newReconciler(t, fixtureObjects(defaultFixture())...)
	reconcileMapping(t, r)

	obj := findMapping(t, c, testDeviceName)
	if obj == nil {
		t.Fatalf("mappings = %#v", managedMappings(t, c))
	}
	if obj.Spec != (operatorv1alpha1.DPUHostMappingSpec{DPUDeviceName: testDeviceName}) {
		t.Fatalf("spec = %#v, want only the DPUDevice", obj.Spec)
	}
	wantOwner := metav1.OwnerReference{
		APIVersion: provisioningv1alpha1.GroupVersion.String(),
		Kind:       provisioningv1alpha1.DPUDeviceKind,
		Name:       testDeviceName,
		UID:        testDeviceUID,
	}
	if len(obj.OwnerReferences) != 1 || obj.OwnerReferences[0] != wantOwner {
		t.Fatalf("ownerReferences = %#v, want %#v without blockOwnerDeletion", obj.OwnerReferences, wantOwner)
	}
	if obj.Status.Cluster != testClusterName || obj.Status.TenantNodeName != testNodeName {
		t.Fatalf("status = %#v, want the resolved host", obj.Status)
	}
	if obj.Status.Serial != testSerial || obj.Status.DPUMode != "dpu" ||
		obj.Status.DPUNodeName != testDPUNodeName || obj.Status.DPUName != testDPUName {
		t.Fatalf("status = %#v, want the serial, mode, DPUNode and DPU", obj.Status)
	}
	if ref := obj.Status.MachineRef; ref == nil || ref.APIVersion != testMachineAPIVer || ref.Kind != "Machine" {
		t.Fatalf("machineRef = %#v, want a typed reference", ref)
	}
	if ref := obj.Status.BareMetalHostRef; ref == nil || ref.Kind != "BareMetalHost" || ref.Name != testBMHName {
		t.Fatalf("bareMetalHostRef = %#v", ref)
	}

	mapped := condition(t, obj, operatorv1alpha1.DPUHostMappingConditionMapped)
	if mapped.Status != metav1.ConditionTrue || mapped.Reason != ReasonSynced || mapped.Message == "" {
		t.Fatalf("Mapped = %#v, want True/Synced with a message", mapped)
	}
	reboot := condition(t, obj, operatorv1alpha1.DPUHostMappingConditionRebootRequired)
	if reboot.Status != metav1.ConditionTrue || reboot.Reason != operatorv1alpha1.DPUHostMappingReasonExternalRebootRequested {
		t.Fatalf("RebootRequired = %#v, want True", reboot)
	}
	if got := reboot.LastTransitionTime.UTC().Format(time.RFC3339); got != testFixtureSince {
		t.Fatalf("RebootRequired lastTransitionTime = %s, want DPF's request time %s", got, testFixtureSince)
	}
}

// The Mapped status follows from the reason alone; the console derives its own
// grouping from status and reason.
func TestMappedConditionStatusFollowsTheReason(t *testing.T) {
	tests := []struct {
		reason string
		want   metav1.ConditionStatus
	}{
		{ReasonSynced, metav1.ConditionTrue},
		{ReasonNodeJoining, metav1.ConditionUnknown},
		{ReasonAgentUnbound, metav1.ConditionUnknown},
		{ReasonAmbiguous, metav1.ConditionFalse},
		{ReasonInvalid, metav1.ConditionFalse},
		{ReasonAgentMissing, metav1.ConditionFalse},
		{ReasonUnmapped, metav1.ConditionFalse},
	}
	for _, test := range tests {
		t.Run(test.reason, func(t *testing.T) {
			obj := mappingFor(test.reason, "", "")
			status := (&Reconciler{}).mappingStatus(obj.Status, nil, 3)
			got := meta.FindStatusCondition(status.Conditions, operatorv1alpha1.DPUHostMappingConditionMapped)
			if got == nil || got.Status != test.want || got.Reason != test.reason || got.ObservedGeneration != 3 {
				t.Fatalf("Mapped = %#v, want %s/%s gen 3", got, test.want, test.reason)
			}
		})
	}
}

// Only a Synced mapping publishes a drain target, whatever the resolver kept.
func TestMappingStatusPublishesNodeOnlyWhenSynced(t *testing.T) {
	r := &Reconciler{}
	for _, reason := range []string{ReasonSynced, ReasonInvalid, ReasonAmbiguous, ReasonNodeJoining} {
		t.Run(reason, func(t *testing.T) {
			obj := mappingFor(reason, "", testNodeName)
			status := r.mappingStatus(obj.Status, nil, 1)
			if want := map[bool]string{true: testNodeName}[reason == ReasonSynced]; status.TenantNodeName != want {
				t.Fatalf("node = %q, want %q", status.TenantNodeName, want)
			}
		})
	}
}

func TestMappingMappedConditionFollowsTheReason(t *testing.T) {
	for _, test := range []struct {
		name       string
		mutate     func(*hostFixture)
		wantStatus metav1.ConditionStatus
		wantReason string
	}{
		{"NodeJoining is Unknown", func(f *hostFixture) { f.omitNodeRef = true }, metav1.ConditionUnknown, ReasonNodeJoining},
		{"AgentUnbound is Unknown", func(f *hostFixture) { f.agentUnbound = true }, metav1.ConditionUnknown, ReasonAgentUnbound},
		{"Ambiguous is False", func(f *hostFixture) { f.extraBMH = true }, metav1.ConditionFalse, ReasonAmbiguous},
		{"AgentMissing is False", func(f *hostFixture) { f.omitAgent = true }, metav1.ConditionFalse, ReasonAgentMissing},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := defaultFixture()
			test.mutate(&fixture)
			r, c := newReconciler(t, fixtureObjects(fixture)...)
			reconcileMapping(t, r)

			obj := findMapping(t, c, testDeviceName)
			if obj == nil {
				t.Fatal("mapping missing")
			}
			mapped := condition(t, obj, operatorv1alpha1.DPUHostMappingConditionMapped)
			if mapped.Status != test.wantStatus || mapped.Reason != test.wantReason {
				t.Fatalf("Mapped = %s/%s, want %s/%s", mapped.Status, mapped.Reason, test.wantStatus, test.wantReason)
			}
			// Reboot state stays independent of mapping health.
			if reboot := condition(t, obj, operatorv1alpha1.DPUHostMappingConditionRebootRequired); reboot.Status != metav1.ConditionTrue {
				t.Fatalf("RebootRequired = %s, want True while the mapping is %s", reboot.Status, mapped.Reason)
			}
		})
	}
}

func TestExternalRebootGuidance(t *testing.T) {
	node := &provisioningv1alpha1.DPUNode{}
	node.Spec.NodeRebootMethod = &provisioningv1alpha1.NodeRebootMethod{External: &provisioningv1alpha1.External{}}
	node.Annotations = map[string]string{provisioningv1alpha1.DPUNodeExternalRebootRequiredAnnotation: "true"}
	for _, method := range []*provisioningv1alpha1.RebootMethodType{
		nil, ptr.To(provisioningv1alpha1.RebootMethodSystemLevelReset), ptr.To(provisioningv1alpha1.RebootMethodPowerCycle),
	} {
		node.Status.RebootMethod = method
		message := rebootCondition(node).Message
		if !strings.Contains(message, "DPUNode.status.rebootMethod") || strings.Contains(message, "power-cycle") {
			t.Errorf("unexpected guidance for %q: %s", ptr.Deref(method, ""), message)
		}
	}
}

// RebootRequired's lastTransitionTime is DPF's request time only when the
// DPUNode carries RebootInProgress=True/WaitForExternalReboot, as DPF sets it.
// Otherwise it is when the operator first observed the request. The DPU's
// Rebooted=False/WaitingForManualPowerCycleOrReboot condition is never used:
// it survives on a Ready DPU and its time does not move on a new request.
func TestMappingRebootTransitionTime(t *testing.T) {
	observed := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		name   string
		mutate func(*hostFixture)
		want   time.Time
	}{
		{
			name: "no DPUNode condition and a stale DPU condition uses the observed time",
			mutate: func(f *hostFixture) {
				f.omitNodeCondition = true
				f.staleDPURebooted = time.Date(2026, 12, 4, 7, 0, 0, 0, time.UTC)
			},
			want: observed,
		},
		{
			name: "the DPUNode condition wins over an older DPU condition",
			mutate: func(f *hostFixture) {
				f.staleDPURebooted = time.Date(2026, 11, 30, 7, 0, 0, 0, time.UTC)
			},
			want: mustParse(t, testFixtureSince),
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := defaultFixture()
			test.mutate(&fixture)
			clock := observed
			r, c := newReconciler(t, fixtureObjects(fixture)...)
			r.Now = func() time.Time { return clock }
			reconcileMapping(t, r)

			reboot := condition(t, findMapping(t, c, testDeviceName), operatorv1alpha1.DPUHostMappingConditionRebootRequired)
			if reboot.Status != metav1.ConditionTrue || !reboot.LastTransitionTime.Time.Equal(test.want) {
				t.Fatalf("RebootRequired = %s at %s, want True at %s", reboot.Status, reboot.LastTransitionTime.UTC(), test.want)
			}

			// A later run keeps the first time while the request stands.
			clock = clock.Add(time.Hour)
			reconcileMapping(t, r)
			reboot = condition(t, findMapping(t, c, testDeviceName), operatorv1alpha1.DPUHostMappingConditionRebootRequired)
			if !reboot.LastTransitionTime.Time.Equal(test.want) {
				t.Fatalf("RebootRequired lastTransitionTime moved to %s, want %s", reboot.LastTransitionTime.UTC(), test.want)
			}
		})
	}
}

func TestMappingClearsRebootWithoutTouchingMapped(t *testing.T) {
	r, c := newReconciler(t, fixtureObjects(defaultFixture())...)
	reconcileMapping(t, r)
	before := condition(t, findMapping(t, c, testDeviceName), operatorv1alpha1.DPUHostMappingConditionMapped)

	var node provisioningv1alpha1.DPUNode
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: testDPFNamespace, Name: testDPUNodeName}, &node); err != nil {
		t.Fatal(err)
	}
	delete(node.Annotations, provisioningv1alpha1.DPUNodeExternalRebootRequiredAnnotation)
	if err := c.Update(context.Background(), &node); err != nil {
		t.Fatal(err)
	}
	reconcileMapping(t, r)

	obj := findMapping(t, c, testDeviceName)
	reboot := condition(t, obj, operatorv1alpha1.DPUHostMappingConditionRebootRequired)
	if reboot.Status != metav1.ConditionFalse || reboot.Reason != operatorv1alpha1.DPUHostMappingReasonNoRebootRequested {
		t.Fatalf("RebootRequired = %#v, want False", reboot)
	}
	after := condition(t, obj, operatorv1alpha1.DPUHostMappingConditionMapped)
	if !after.LastTransitionTime.Equal(&before.LastTransitionTime) {
		t.Fatalf("Mapped lastTransitionTime moved from %s to %s with no mapping change",
			before.LastTransitionTime, after.LastTransitionTime)
	}
}

func holdMaintenance(node, value string) *provisioningv1alpha1.DPUNodeMaintenance {
	annotations := map[string]string{}
	if value != "" {
		annotations[NodeEffectHoldAnnotation] = value
	}
	return &provisioningv1alpha1.DPUNodeMaintenance{
		ObjectMeta: metav1.ObjectMeta{
			Name:        HoldMaintenanceName(node),
			Namespace:   testDPFNamespace,
			UID:         types.UID("maintenance-uid"),
			Annotations: annotations,
		},
		Spec: provisioningv1alpha1.DPUNodeMaintenanceSpec{DPUNodeName: node},
	}
}

func TestMappingProvisioningOnHoldIndependentOfTheMapping(t *testing.T) {
	// An unattributed held DPU still reports the hold, and names no node.
	fixture := defaultFixture()
	fixture.agentUnbound = true
	r, c := newReconciler(t, append(fixtureObjects(fixture), holdMaintenance(testDPUNodeName, "true"))...)
	reconcileMapping(t, r)

	obj := findMapping(t, c, testDeviceName)
	drain := condition(t, obj, operatorv1alpha1.DPUHostMappingConditionProvisioningOnHold)
	if drain.Status != metav1.ConditionTrue {
		t.Fatalf("ProvisioningOnHold = %s, want True for an unattributed hold", drain.Status)
	}
	if !strings.Contains(drain.Message, "No tenant Node was identified") || strings.Contains(drain.Message, "Confirm that node") {
		t.Fatalf("message = %q, want no drain target", drain.Message)
	}
	if condition(t, obj, operatorv1alpha1.DPUHostMappingConditionMapped).Status != metav1.ConditionUnknown {
		t.Fatal("the hold must not change the mapping health")
	}
}

func TestMappingRebootFailureClearsOnRetry(t *testing.T) {
	fixture := defaultFixture()
	fixture.rebootRequested = false
	r, c := newReconciler(t, fixtureObjects(fixture)...)
	var dpu provisioningv1alpha1.DPU
	if err := c.Get(t.Context(), types.NamespacedName{Namespace: testDPFNamespace, Name: testDPUName}, &dpu); err != nil {
		t.Fatal(err)
	}
	dpu.Status.Phase = provisioningv1alpha1.DPURebooting
	for _, tc := range []struct {
		phase  provisioningv1alpha1.RebootStatusPhase
		status metav1.ConditionStatus
		reason string
	}{
		{provisioningv1alpha1.RebootStatusFailed, metav1.ConditionTrue, "RebootScriptFailed"},
		{provisioningv1alpha1.RebootStatusPending, metav1.ConditionFalse, "NoRebootFailure"},
	} {
		dpu.Status.RebootStatus = &provisioningv1alpha1.RebootStatus{Phase: tc.phase, Reason: "RebootScriptFailed"}
		if err := c.Update(t.Context(), &dpu); err != nil {
			t.Fatal(err)
		}
		reconcileMapping(t, r)
		obj := findMapping(t, c, testDeviceName)
		got := condition(t, obj, operatorv1alpha1.DPUHostMappingConditionRebootFailed)
		if got.Status != tc.status || got.Reason != tc.reason || obj.Status.TenantNodeName != testNodeName {
			t.Fatalf("%s: unexpected mapping: %#v", tc.phase, obj.Status)
		}
	}
}

func TestMappingRebootFailureReasonSanitization(t *testing.T) {
	validLongReason := strings.Repeat("a", 1024)
	for _, test := range []struct {
		name         string
		omitDPU      bool
		rebootStatus *provisioningv1alpha1.RebootStatus
		wantStatus   metav1.ConditionStatus
		wantReason   string
	}{
		{
			name:       "nil DPU",
			omitDPU:    true,
			wantStatus: metav1.ConditionFalse,
			wantReason: "NoRebootFailure",
		},
		{
			name:       "nil reboot status",
			wantStatus: metav1.ConditionFalse,
			wantReason: "NoRebootFailure",
		},
		{
			name:         "pending",
			rebootStatus: &provisioningv1alpha1.RebootStatus{Phase: provisioningv1alpha1.RebootStatusPending},
			wantStatus:   metav1.ConditionFalse,
			wantReason:   "NoRebootFailure",
		},
		{
			name: "failed with a valid reason",
			rebootStatus: &provisioningv1alpha1.RebootStatus{
				Phase:  provisioningv1alpha1.RebootStatusFailed,
				Reason: "RebootScriptFailed",
			},
			wantStatus: metav1.ConditionTrue,
			wantReason: "RebootScriptFailed",
		},
		{
			name:         "failed with an empty reason",
			rebootStatus: &provisioningv1alpha1.RebootStatus{Phase: provisioningv1alpha1.RebootStatusFailed},
			wantStatus:   metav1.ConditionTrue,
			wantReason:   "RebootFailed",
		},
		{
			name: "failed with an invalid reason",
			rebootStatus: &provisioningv1alpha1.RebootStatus{
				Phase:  provisioningv1alpha1.RebootStatusFailed,
				Reason: "bad reason!",
			},
			wantStatus: metav1.ConditionTrue,
			wantReason: "RebootFailed",
		},
		{
			name: "failed with a 1024-character reason",
			rebootStatus: &provisioningv1alpha1.RebootStatus{
				Phase:  provisioningv1alpha1.RebootStatusFailed,
				Reason: validLongReason,
			},
			wantStatus: metav1.ConditionTrue,
			wantReason: validLongReason,
		},
		{
			name: "failed with a 1025-character reason",
			rebootStatus: &provisioningv1alpha1.RebootStatus{
				Phase:  provisioningv1alpha1.RebootStatusFailed,
				Reason: validLongReason + "a",
			},
			wantStatus: metav1.ConditionTrue,
			wantReason: "RebootFailed",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := defaultFixture()
			fixture.omitDPU = test.omitDPU
			objs := fixtureObjects(fixture)
			if test.rebootStatus != nil {
				for _, obj := range objs {
					if dpu, ok := obj.(*provisioningv1alpha1.DPU); ok {
						dpu.Status.RebootStatus = test.rebootStatus.DeepCopy()
					}
				}
			}
			r, c := newReconciler(t, objs...)
			reconcileMapping(t, r)

			obj := findMapping(t, c, testDeviceName)
			if obj == nil {
				t.Fatalf("mappings = %#v, want the device row", managedMappings(t, c))
			}
			got := condition(t, obj, operatorv1alpha1.DPUHostMappingConditionRebootFailed)
			if got.Status != test.wantStatus || got.Reason != test.wantReason {
				t.Fatalf("RebootFailed = %s/%s, want %s/%s", got.Status, got.Reason, test.wantStatus, test.wantReason)
			}
		})
	}
}

func TestMappingReprovisionPending(t *testing.T) {
	drift := time.Date(2026, 12, 3, 8, 0, 0, 0, time.UTC)
	fixture := defaultFixture()
	objs := fixtureObjects(fixture)
	for _, obj := range objs {
		if dpu, ok := obj.(*provisioningv1alpha1.DPU); ok {
			dpu.Status.Outdated = &provisioningv1alpha1.DPUOutdated{
				TimeStamp: metav1.NewTime(drift),
				Reason:    provisioningv1alpha1.DPUOutdatedReasonBFB,
				Message:   "DPU template has changed (BFB: bf-bundle -> bf-bundle-v2).",
			}
		}
	}
	r, c := newReconciler(t, objs...)
	reconcileMapping(t, r)

	reprovision := condition(t, findMapping(t, c, testDeviceName), operatorv1alpha1.DPUHostMappingConditionReprovisionPending)
	if reprovision.Status != metav1.ConditionTrue ||
		reprovision.Reason != provisioningv1alpha1.DPUOutdatedReasonBFB {
		t.Fatalf("ReprovisionPending = %s/%s, want True/%s",
			reprovision.Status, reprovision.Reason, provisioningv1alpha1.DPUOutdatedReasonBFB)
	}
	if !reprovision.LastTransitionTime.Time.Equal(drift) {
		t.Fatalf("ReprovisionPending time = %s, want DPF's %s", reprovision.LastTransitionTime.UTC(), drift)
	}
}

func TestMappingPublishesTheDPUPhase(t *testing.T) {
	fixture := defaultFixture()
	fixture.dpuPhase = string(provisioningv1alpha1.DPUOSInstalling)
	r, c := newReconciler(t, fixtureObjects(fixture)...)
	reconcileMapping(t, r)

	obj := findMapping(t, c, testDeviceName)
	if obj.Status.DPUPhase != string(provisioningv1alpha1.DPUOSInstalling) {
		t.Fatalf("DPUPhase = %q, want %q", obj.Status.DPUPhase, provisioningv1alpha1.DPUOSInstalling)
	}
}

func TestMappingReprovisionPendingFalseWhenUpToDate(t *testing.T) {
	r, c := newReconciler(t, fixtureObjects(defaultFixture())...)
	reconcileMapping(t, r)

	reprovision := condition(t, findMapping(t, c, testDeviceName), operatorv1alpha1.DPUHostMappingConditionReprovisionPending)
	if reprovision.Status != metav1.ConditionFalse ||
		reprovision.Reason != operatorv1alpha1.DPUHostMappingReasonUpToDate {
		t.Fatalf("ReprovisionPending = %s/%s, want False/%s",
			reprovision.Status, reprovision.Reason, operatorv1alpha1.DPUHostMappingReasonUpToDate)
	}
}

func TestMappingDeletesEverythingNotDesired(t *testing.T) {
	// The whole type is the reconciler's output: any DPUHostMapping that is not
	// a current row goes away, whoever created it.
	stale := staleMapping(testDPFNamespace, "dpu-node-worker-9-old")
	foreign := staleMapping("other", "user-owned")
	objs := append(fixtureObjects(defaultFixture()), stale, foreign)
	r, c := newReconciler(t, objs...)
	reconcileMapping(t, r)

	got := managedMappings(t, c)
	if len(got) != 1 || got[0].Name != testDeviceName {
		t.Fatalf("mappings = %#v, want only the current row", got)
	}
}

func TestMappingRemovesEverythingWhenDisabled(t *testing.T) {
	stale := staleMapping(testDPFNamespace, testDeviceName)
	otherDevice := &provisioningv1alpha1.DPUDevice{ObjectMeta: metav1.ObjectMeta{
		Name: testOtherDevice, Namespace: testDPFNamespace,
	}}
	objs := append(fixtureObjects(defaultFixture()), stale, otherDevice, disabledDPUHostMappingConfig())
	r, c := newReconciler(t, objs...)
	reconcileMapping(t, r)

	if got := managedMappings(t, c); len(got) != 0 {
		t.Fatalf("mappings = %#v, want none while disabled", got)
	}

	// A conflicting mapping that appears after the disable sweep must also be
	// removed by the per-key path, even though its spec names a live device.
	conflict := staleMapping(testDPFNamespace, testDeviceName)
	conflict.Spec.DPUDeviceName = testOtherDevice
	if err := c.Create(context.Background(), conflict); err != nil {
		t.Fatal(err)
	}
	reconcileKey(t, r, testDeviceName)
	if got := managedMappings(t, c); len(got) != 0 {
		t.Fatalf("mappings = %#v, want the conflicting row removed while disabled", got)
	}
}

func TestMappingDisabledDoesNotReadMappingAPIs(t *testing.T) {
	stale := staleMapping(testDPFNamespace, testDeviceName)
	r, c := newReconcilerWithInterceptor(t, interceptor.Funcs{
		List: func(ctx context.Context, cl client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			if _, ok := list.(*operatorv1alpha1.DPUHostMappingList); !ok {
				return errors.New("mapping API read while disabled")
			}
			return cl.List(ctx, list, opts...)
		},
	}, stale, disabledDPUHostMappingConfig())
	reconcileMapping(t, r)

	if got := managedMappings(t, c); len(got) != 0 {
		t.Fatalf("mappings = %#v, want none while disabled", got)
	}
}

func TestMappingConfigDeletionRestoresTheDefault(t *testing.T) {
	config := disabledDPUHostMappingConfig()
	r, c := newReconciler(t, append(fixtureObjects(defaultFixture()), config)...)
	reconcileMapping(t, r)

	if got := managedMappings(t, c); len(got) != 0 {
		t.Fatalf("mappings = %#v, want none while disabled", got)
	}

	deleteObject(t, c, config)
	reconcileMapping(t, r)

	obj := findMapping(t, c, testDeviceName)
	if obj == nil {
		t.Fatalf("mappings = %#v, want the device row after the config is deleted", managedMappings(t, c))
	}
	mapped := condition(t, obj, operatorv1alpha1.DPUHostMappingConditionMapped)
	if mapped.Status != metav1.ConditionTrue || mapped.Reason != ReasonSynced {
		t.Fatalf("Mapped = %s/%s, want True/%s", mapped.Status, mapped.Reason, ReasonSynced)
	}
}

func TestMappingUnattributedRow(t *testing.T) {
	fixture := defaultFixture()
	fixture.agentUnbound = true
	r, c := newReconciler(t, fixtureObjects(fixture)...)
	reconcileMapping(t, r)

	obj := findMapping(t, c, testDeviceName)
	if obj == nil {
		t.Fatal("mapping missing")
	}
	if obj.Status.Cluster != "" {
		t.Fatalf("cluster = %q, want unattributed", obj.Status.Cluster)
	}
}

// Automatic matching needs only the device's observed serial. A device no
// DPUNode lists still names its server and worker; it just carries no DPUNode
// signals.
func TestMappingDeviceWithoutADPUNode(t *testing.T) {
	fixture := defaultFixture()
	fixture.unlisted = true
	r, c := newReconciler(t, fixtureObjects(fixture)...)
	reconcileMapping(t, r)

	obj := findMapping(t, c, testDeviceName)
	if obj == nil {
		t.Fatalf("mappings = %#v, want the device row", managedMappings(t, c))
	}
	if mapped := condition(t, obj, operatorv1alpha1.DPUHostMappingConditionMapped); mapped.Reason != ReasonSynced {
		t.Fatalf("Mapped = %s (%s), want Synced from the serial alone", mapped.Reason, mapped.Message)
	}
	if obj.Status.TenantNodeName != testNodeName || obj.Status.DPUNodeName != "" {
		t.Fatalf("status = %#v, want the worker and no DPUNode", obj.Status)
	}
	if reboot := condition(t, obj, operatorv1alpha1.DPUHostMappingConditionRebootRequired); reboot.Status != metav1.ConditionFalse {
		t.Fatalf("RebootRequired = %s, want False: no DPUNode lists this device", reboot.Status)
	}
}

func TestMappingNoRowWithoutADevice(t *testing.T) {
	fixture := defaultFixture()
	fixture.omitDevice = true
	r, c := newReconciler(t, fixtureObjects(fixture)...)
	reconcileMapping(t, r)

	if rows := managedMappings(t, c); len(rows) != 0 {
		t.Fatalf("mappings = %#v, want none without a DPUDevice", rows)
	}
}

// Sharing a DPUNode is not evidence that two cards share a server: each card
// resolves through its own serial and keeps its own drain target.
func TestMappingResolvesCardsOnOneDPUNodeIndependently(t *testing.T) {
	r, c := newReconciler(t, fixtureObjects(defaultFixture())...)
	reconcileMapping(t, r)
	if obj := findMapping(t, c, testDeviceName); obj == nil || obj.Status.TenantNodeName != testNodeName {
		t.Fatalf("expected the original drain target, got %#v", obj)
	}

	// A second card on the same DPUNode claims another host and worker.
	sibling := defaultFixture()
	sibling.serial = testSiblingSerial
	sibling.bmhName = "other-host"
	sibling.agentName = "other-agent"
	sibling.machineName = "other-machine"
	sibling.nodeRef = "other-worker"
	sibling.omitDPU = true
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
	reconcileMapping(t, r)

	rows := managedMappings(t, c)
	if len(rows) != 2 {
		t.Fatalf("got %d rows, want one per card", len(rows))
	}
	for _, obj := range rows {
		mapped := condition(t, &obj, operatorv1alpha1.DPUHostMappingConditionMapped)
		if mapped.Reason != ReasonAmbiguous || obj.Status.TenantNodeName != "" || obj.Status.BareMetalHostRef != nil {
			t.Fatalf("%s: got %s, node %q, BMH %v; want Ambiguous with no drain target",
				obj.Name, mapped.Reason, obj.Status.TenantNodeName, obj.Status.BareMetalHostRef)
		}
		if obj.Status.DPUNodeName != testDPUNodeName {
			t.Fatalf("%s: DPUNode = %q, want %q", obj.Name, obj.Status.DPUNodeName, testDPUNodeName)
		}
		// Both cards carry their DPUNode's request.
		if condition(t, &obj, operatorv1alpha1.DPUHostMappingConditionRebootRequired).Status != metav1.ConditionTrue {
			t.Fatalf("%s: RebootRequired not True", obj.Name)
		}
	}
}

func TestMappingIsIdempotent(t *testing.T) {
	// A later run must not rewrite an unchanged row: conditions keep their
	// transition time instead of taking the new clock.
	clock := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	r, c := newReconciler(t, fixtureObjects(defaultFixture())...)
	r.Now = func() time.Time { return clock }
	reconcileMapping(t, r)
	before := findMapping(t, c, testDeviceName)

	clock = clock.Add(time.Hour)
	reconcileMapping(t, r)
	after := findMapping(t, c, testDeviceName)
	if before.ResourceVersion != after.ResourceVersion {
		t.Fatalf("second reconcile rewrote the object (%s -> %s)", before.ResourceVersion, after.ResourceVersion)
	}
	mapped := condition(t, after, operatorv1alpha1.DPUHostMappingConditionMapped)
	if !mapped.LastTransitionTime.Time.Equal(clock.Add(-time.Hour)) {
		t.Fatalf("Mapped lastTransitionTime = %s, want the first run's time", mapped.LastTransitionTime)
	}
}

func TestMappingLeavesAConflictingRowAlone(t *testing.T) {
	wrong := staleMapping(testDPFNamespace, testDeviceName)
	wrong.Spec = operatorv1alpha1.DPUHostMappingSpec{DPUDeviceName: testOtherDevice}
	otherDevice := &provisioningv1alpha1.DPUDevice{ObjectMeta: metav1.ObjectMeta{
		Name: testOtherDevice, Namespace: testDPFNamespace,
	}}
	r, c := newReconciler(t, append(fixtureObjects(defaultFixture()), wrong, otherDevice)...)

	reconcileMapping(t, r)
	obj := findMapping(t, c, testDeviceName)
	if obj == nil || obj.Spec.DPUDeviceName != testOtherDevice {
		t.Fatalf("row = %#v, want the conflicting object left untouched", obj)
	}
	if len(obj.OwnerReferences) != 0 || len(obj.Status.Conditions) != 0 {
		t.Fatalf("the controller adopted the conflicting object: %#v", obj)
	}

	// Deleting the device whose name the conflicting mapping occupies must not
	// delete it while the device named by its immutable spec still exists.
	deleteObject(t, c, &provisioningv1alpha1.DPUDevice{ObjectMeta: metav1.ObjectMeta{
		Name: testDeviceName, Namespace: testDPFNamespace,
	}})
	reconcileKey(t, r, testDeviceName)
	obj = findMapping(t, c, testDeviceName)
	if obj == nil || obj.Spec.DPUDeviceName != testOtherDevice {
		t.Fatalf("row = %#v, want the conflicting object preserved", obj)
	}

	deleteObject(t, c, otherDevice)
	reconcileKey(t, r, testOtherDevice)
	if obj := findMapping(t, c, testDeviceName); obj != nil {
		t.Fatalf("row = %#v, want the conflict removed after its device is gone", obj)
	}

	// Recreate the device and verify the controller writes the correct row.
	recreated := &provisioningv1alpha1.DPUDevice{ObjectMeta: metav1.ObjectMeta{
		Name: testDeviceName, Namespace: testDPFNamespace,
	}}
	if err := c.Create(context.Background(), recreated); err != nil {
		t.Fatal(err)
	}
	reconcileKey(t, r, testDeviceName)
	obj = findMapping(t, c, testDeviceName)
	if obj == nil || obj.Spec.DPUDeviceName != testDeviceName {
		t.Fatalf("row = %#v, want the correct row after the conflict is removed", obj)
	}

	// A full sync must also queue the absent device named by a conflicting
	// mapping's spec, which is the recovery path after a controller restart.
	deleteObject(t, c, obj)
	conflict := staleMapping(testDPFNamespace, testDeviceName)
	conflict.Spec.DPUDeviceName = "missing-device"
	if err := c.Create(context.Background(), conflict); err != nil {
		t.Fatal(err)
	}
	reconcileMapping(t, r)
	if obj := findMapping(t, c, testDeviceName); obj != nil && obj.Spec.DPUDeviceName == "missing-device" {
		t.Fatalf("row = %#v, want the orphaned conflict removed by full sync", obj)
	}
}

func TestMappingRepairsOwner(t *testing.T) {
	r, c := newReconciler(t, fixtureObjects(defaultFixture())...)
	reconcileMapping(t, r)
	obj := findMapping(t, c, testDeviceName)
	obj.OwnerReferences = nil
	if err := c.Update(context.Background(), obj); err != nil {
		t.Fatal(err)
	}

	reconcileMapping(t, r)
	obj = findMapping(t, c, testDeviceName)
	if len(obj.OwnerReferences) != 1 {
		t.Fatalf("ownerReferences = %#v, want the owner repaired", obj.OwnerReferences)
	}
}

func TestMappingWritesStatusAfterAMetadataRepair(t *testing.T) {
	bare := staleMapping(testDPFNamespace, testDeviceName)
	objs := append(fixtureObjects(defaultFixture()), bare)
	r, c := newReconciler(t, objs...)
	reconcileMapping(t, r)

	if mapped := condition(t, findMapping(t, c, testDeviceName), operatorv1alpha1.DPUHostMappingConditionMapped); mapped.Status != metav1.ConditionTrue {
		t.Fatalf("Mapped = %#v, want the status written after the metadata update", mapped)
	}
}

func TestMappingKeepsGoingPastAFailedRow(t *testing.T) {
	failCreate := interceptor.Funcs{
		Create: func(context.Context, client.WithWatch, client.Object, ...client.CreateOption) error {
			return errors.New("injected create failure")
		},
	}
	stale := staleMapping(testDPFNamespace, "dpu-node-worker-9-old")
	objs := append(fixtureObjects(defaultFixture()), stale)
	r, c := newReconcilerWithInterceptor(t, failCreate, objs...)

	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: syncAllKey}); err == nil {
		t.Fatal("Reconcile succeeded, want the create failure returned")
	}
	if findMapping(t, c, "dpu-node-worker-9-old") != nil {
		t.Fatal("a failed create stopped the stale row from being deleted")
	}
}
