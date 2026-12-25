/*
Copyright 2025.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package e2e

import (
	"context"
	"fmt"
	"time"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	dpuprovisioningv1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	. "github.com/onsi/gomega"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	provisioningv1alpha1 "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/api/v1alpha1"
	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/hostmapping"
)

const (
	// Namespaces. The tenant and DPF namespaces may be shared with other specs.
	hrTenantNS = "clusters-tenant"
	hrDPFNS    = dpfOperatorConfigNamespace

	hrSerial        = "MT2536600EMJ"
	hrClusterName   = "e2e-hr-tenant"
	hrBMHName       = "e2e-hr-host"
	hrAgentName     = "e2e-hr-agent"
	hrAgentMachine  = "e2e-hr-agentmachine"
	hrMachineName   = "e2e-hr-machine"
	hrNodeName      = "e2e-hr-worker-0"
	hrDPUDeviceName = "e2e-hr-dpudevice"
	hrDPUName       = "e2e-hr-dpu"
	hrDPUNodeName   = "e2e-hr-dpunode"
	hrDPUFlavorName = "e2e-hr-dpuflavor"

	// The second host: a stale firmware claimant, or a duplicate explicit
	// claimant, depending on the spec.
	hrStaleBMHName = "e2e-hr-host-stale"

	// The mapping lives next to its DPUDevice under the device's name.
	hrProjectionName = hrDPUDeviceName

	hrTimeout  = 2 * time.Minute
	hrInterval = 3 * time.Second
)

var (
	hrAgentGVK        = schema.GroupVersionKind{Group: "agent-install.openshift.io", Version: "v1beta1", Kind: "Agent"}
	hrAgentMachineGVK = schema.GroupVersionKind{
		Group: "capi-provider.agent-install.openshift.io", Version: "v1beta1", Kind: "AgentMachine",
	}
	hrMachineGVK = schema.GroupVersionKind{Group: "cluster.x-k8s.io", Version: "v1beta1", Kind: "Machine"}
)

func hrNewUnstructured(gvk schema.GroupVersionKind, ns, name string) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{Object: map[string]any{}}
	obj.SetGroupVersionKind(gvk)
	obj.SetNamespace(ns)
	obj.SetName(name)
	return obj
}

// hrHostChain names the four objects that bind a BareMetalHost to a tenant and
// a Node.
type hrHostChain struct {
	bmh, machine, agentMachine, agent, cluster, node string
}

// hrCreateHostChain creates the Machine, AgentMachine and Agent for one host,
// with every back-reference the projector verifies.
func hrCreateHostChain(c hrHostChain) {
	ctx := context.Background()

	machine := hrNewUnstructured(hrMachineGVK, hrTenantNS, c.machine)
	machine.Object["spec"] = map[string]any{"clusterName": c.cluster}
	machine.Object["status"] = map[string]any{"nodeRef": map[string]any{"name": c.node}}
	ExpectWithOffset(1, k8sClient.Create(ctx, machine)).To(Succeed())
	ExpectWithOffset(1, machine.GetUID()).NotTo(BeEmpty())

	agentMachine := hrNewUnstructured(hrAgentMachineGVK, hrTenantNS, c.agentMachine)
	agentMachine.SetOwnerReferences([]metav1.OwnerReference{{
		APIVersion: hrMachineGVK.GroupVersion().String(),
		Kind:       "Machine",
		Name:       c.machine,
		UID:        machine.GetUID(),
	}})
	agentMachine.Object["spec"] = map[string]any{}
	agentMachine.Object["status"] = map[string]any{
		"agentRef": map[string]any{"name": c.agent, "namespace": hrTenantNS},
	}
	ExpectWithOffset(1, k8sClient.Create(ctx, agentMachine)).To(Succeed())

	agent := hrNewUnstructured(hrAgentGVK, hrTenantNS, c.agent)
	agent.SetLabels(map[string]string{
		"agent-install.openshift.io/bmh": c.bmh,
		"agentMachineRef":                c.agentMachine,
	})
	agent.SetAnnotations(map[string]string{"agentMachineRefNamespace": hrTenantNS})
	agent.Object["spec"] = map[string]any{
		"approved": true,
		"clusterDeploymentName": map[string]any{
			"name":      c.cluster,
			"namespace": hrTenantNS,
		},
	}
	ExpectWithOffset(1, k8sClient.Create(ctx, agent)).To(Succeed())
}

func hrCreateMachineChain() {
	hrCreateHostChain(hrHostChain{
		bmh:          hrBMHName,
		machine:      hrMachineName,
		agentMachine: hrAgentMachine,
		agent:        hrAgentName,
		cluster:      hrClusterName,
		node:         hrNodeName,
	})
}

// hrCreateHFC publishes Metal3 firmware inventory for a BMH. The stub CRD has
// no status subresource, so status is written with the object.
func hrCreateHFC(bmhName, serial string) {
	bmh := &bmov1alpha1.BareMetalHost{}
	ExpectWithOffset(1, k8sClient.Get(context.Background(),
		types.NamespacedName{Name: bmhName, Namespace: hrTenantNS}, bmh)).To(Succeed())
	// BMO uses controllerutil.SetOwnerReference, which leaves the controller
	// flag unset.
	hfc := &bmov1alpha1.HostFirmwareComponents{
		ObjectMeta: metav1.ObjectMeta{
			Name:      bmhName,
			Namespace: hrTenantNS,
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: bmov1alpha1.GroupVersion.String(),
				Kind:       "BareMetalHost",
				Name:       bmhName,
				UID:        bmh.UID,
			}},
		},
		Status: bmov1alpha1.HostFirmwareComponentsStatus{
			Components: []bmov1alpha1.FirmwareComponentStatus{
				{Component: "bmc"},
				{Component: "bios"},
				{Component: "nic:" + serial},
			},
		},
	}
	ExpectWithOffset(1, k8sClient.Create(context.Background(), hfc)).To(Succeed())
}

// hrCreateBMH creates an unannotated host and its firmware inventory.
func hrCreateBMH() {
	bmh := &bmov1alpha1.BareMetalHost{
		ObjectMeta: metav1.ObjectMeta{Name: hrBMHName, Namespace: hrTenantNS},
	}
	ExpectWithOffset(1, k8sClient.Create(context.Background(), bmh)).To(Succeed())
	hrCreateHFC(hrBMHName, hrSerial)
}

// hrSetBMHDPUNode sets or removes the explicit BMH association.
func hrSetBMHDPUNode(node string) {
	value := "null"
	if node != "" {
		value = fmt.Sprintf("%q", hrDPFNS+"/"+node)
	}
	patch := fmt.Sprintf(`{"metadata":{"annotations":{%q:%s}}}`, hostmapping.BMHDPUNodeAnnotation, value)
	bmh := &bmov1alpha1.BareMetalHost{ObjectMeta: metav1.ObjectMeta{Name: hrBMHName, Namespace: hrTenantNS}}
	ExpectWithOffset(1, k8sClient.Patch(context.Background(), bmh,
		client.RawPatch(types.MergePatchType, []byte(patch)))).To(Succeed())
}

func hrDeleteHFC(name string) {
	hfc := &bmov1alpha1.HostFirmwareComponents{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: hrTenantNS}}
	hrDeleteIgnoringNotFound(hfc)
}

// hrCreateStaleClaimant creates a second host whose firmware inventory also
// lists the DPU serial. Two hosts for one serial are a conflict.
func hrCreateStaleClaimant() {
	bmh := &bmov1alpha1.BareMetalHost{
		ObjectMeta: metav1.ObjectMeta{Name: hrStaleBMHName, Namespace: hrTenantNS},
	}
	ExpectWithOffset(1, k8sClient.Create(context.Background(), bmh)).To(Succeed())
	hrCreateHFC(hrStaleBMHName, hrSerial)
}

// hrCreateDPUDevice creates the card and records what DPF would observe on
// it: Ready, the card serial and the mode. Automatic matching waits for both.
func hrCreateDPUDevice() {
	ctx := context.Background()
	device := &dpuprovisioningv1.DPUDevice{
		ObjectMeta: metav1.ObjectMeta{Name: hrDPUDeviceName, Namespace: hrDPFNS},
		Spec:       dpuprovisioningv1.DPUDeviceSpec{SerialNumber: hrSerial},
	}
	ExpectWithOffset(1, k8sClient.Create(ctx, device)).To(Succeed())
	device.Status.SerialNumber = ptr.To(hrSerial)
	device.Status.DPUMode = dpuprovisioningv1.DpuMode
	device.Status.Conditions = []metav1.Condition{{
		Type:               string(dpuprovisioningv1.ConditionDpuDeviceReady),
		Status:             metav1.ConditionTrue,
		Reason:             "Ready",
		LastTransitionTime: metav1.Now(),
	}}
	ExpectWithOffset(1, k8sClient.Status().Update(ctx, device)).To(Succeed())
}

// hrCreateDPUAndNode creates a DPU and a DPUNode with the external reboot
// method and the live reboot-required annotation.
func hrCreateDPUAndNode() {
	ctx := context.Background()
	dpu := &dpuprovisioningv1.DPU{
		ObjectMeta: metav1.ObjectMeta{Name: hrDPUName, Namespace: hrDPFNS},
		Spec: dpuprovisioningv1.DPUSpec{
			DPUNodeName:   hrDPUNodeName,
			DPUDeviceName: hrDPUDeviceName,
			BFB:           ptr.To("e2e-bfb"),
			SerialNumber:  hrSerial,
			DPUFlavor:     hrDPUFlavorName,
			NodeEffect: dpuprovisioningv1.NodeEffect{
				Action: dpuprovisioningv1.Action{NoEffect: ptr.To(true)},
			},
		},
	}
	ExpectWithOffset(1, k8sClient.Create(ctx, dpu)).To(Succeed())

	node := &dpuprovisioningv1.DPUNode{
		ObjectMeta: metav1.ObjectMeta{
			Name:      hrDPUNodeName,
			Namespace: hrDPFNS,
			Annotations: map[string]string{
				dpuprovisioningv1.DPUNodeExternalRebootRequiredAnnotation: "",
			},
		},
		Spec: dpuprovisioningv1.DPUNodeSpec{
			NodeRebootMethod: &dpuprovisioningv1.NodeRebootMethod{External: &dpuprovisioningv1.External{}},
			DPUs:             []dpuprovisioningv1.DPURef{{Name: hrDPUDeviceName}},
		},
	}
	ExpectWithOffset(1, k8sClient.Create(ctx, node)).To(Succeed())
}

// hrSetRebootAnnotation adds or removes the live external-reboot annotation
// on the DPUNode with a raw merge patch.
func hrSetRebootAnnotation(present bool) {
	value := `null`
	if present {
		value = `""`
	}
	patch := fmt.Sprintf(`{"metadata":{"annotations":{%q:%s}}}`,
		dpuprovisioningv1.DPUNodeExternalRebootRequiredAnnotation, value)
	node := &dpuprovisioningv1.DPUNode{ObjectMeta: metav1.ObjectMeta{Name: hrDPUNodeName, Namespace: hrDPFNS}}
	ExpectWithOffset(1, k8sClient.Patch(context.Background(), node,
		client.RawPatch(types.MergePatchType, []byte(patch)))).To(Succeed())
}

// hrSetHostMappingEnabled flips the operator mapping feature flag. It must be a raw
// merge patch: a typed MergeFrom drops a false bool (omitempty) as null and
// the CRD default puts it back to true.
func hrSetHostMappingEnabled(enabled bool) error {
	cfg := &provisioningv1alpha1.DPFHCPProvisionerConfig{
		ObjectMeta: metav1.ObjectMeta{Name: provisioningv1alpha1.DefaultConfigName},
	}
	patch := fmt.Sprintf(`{"spec":{"dpuHostMappingEnabled":%t}}`, enabled)
	return k8sClient.Patch(context.Background(), cfg, client.RawPatch(types.MergePatchType, []byte(patch)))
}

// hrGetProjection returns the DPUHostMapping object for the e2e DPU.
func hrGetProjection(g Gomega) *provisioningv1alpha1.DPUHostMapping {
	var obj provisioningv1alpha1.DPUHostMapping
	key := types.NamespacedName{Namespace: hrDPFNS, Name: hrProjectionName}
	g.Expect(k8sClient.Get(context.Background(), key, &obj)).To(Succeed())
	return &obj
}

// hrExpectProjectionMapped asserts the card row exists, is attributed to the
// tenant and is Mapped=True/Synced, and returns its RebootRequired condition.
func hrExpectProjectionMapped(g Gomega) *metav1.Condition {
	obj := hrGetProjection(g)
	g.Expect(obj.Status.Cluster).To(Equal(hrClusterName))
	g.Expect(obj.Status.BareMetalHostRef).NotTo(BeNil())
	g.Expect(obj.Status.BareMetalHostRef.Name).To(Equal(hrBMHName))
	g.Expect(obj.Status.TenantNodeName).To(Equal(hrNodeName))
	g.Expect(obj.Spec).To(Equal(provisioningv1alpha1.DPUHostMappingSpec{DPUDeviceName: hrDPUDeviceName}))
	g.Expect(obj.Status.DPUNodeName).To(Equal(hrDPUNodeName))
	g.Expect(obj.Status.DPUName).To(Equal(hrDPUName))
	g.Expect(obj.Status.DPUMode).To(Equal("dpu"))
	g.Expect(obj.OwnerReferences).To(HaveLen(1))
	g.Expect(obj.OwnerReferences[0].Kind).To(Equal(dpuprovisioningv1.DPUDeviceKind))

	mapped := meta.FindStatusCondition(obj.Status.Conditions, provisioningv1alpha1.DPUHostMappingConditionMapped)
	g.Expect(mapped).NotTo(BeNil())
	g.Expect(mapped.Status).To(Equal(metav1.ConditionTrue))
	g.Expect(mapped.Reason).To(Equal("Synced"))
	reboot := meta.FindStatusCondition(obj.Status.Conditions, provisioningv1alpha1.DPUHostMappingConditionRebootRequired)
	g.Expect(reboot).NotTo(BeNil())
	return reboot
}

// hrExpectProjectionReboot asserts the row is attributed and asks for a reboot.
func hrExpectProjectionReboot(g Gomega) {
	reboot := hrExpectProjectionMapped(g)
	g.Expect(reboot.Status).To(Equal(metav1.ConditionTrue))
	g.Expect(reboot.Reason).To(Equal(provisioningv1alpha1.DPUHostMappingReasonExternalRebootRequested))
}

// hrExpectProjectionNoReboot asserts the row is attributed and asks for no
// reboot. The projector keeps a row for every card, requested or not.
func hrExpectProjectionNoReboot(g Gomega) {
	reboot := hrExpectProjectionMapped(g)
	g.Expect(reboot.Status).To(Equal(metav1.ConditionFalse))
	g.Expect(reboot.Reason).To(Equal(provisioningv1alpha1.DPUHostMappingReasonNoRebootRequested))
}

// hrExpectNoProjections asserts the operator removed every managed object.
func hrExpectNoProjections(g Gomega) {
	var list provisioningv1alpha1.DPUHostMappingList
	g.Expect(k8sClient.List(context.Background(), &list)).To(Succeed())
	g.Expect(list.Items).To(BeEmpty())
}

// hrExpectProjectionAmbiguous asserts the projector refuses to choose between
// two hosts whose firmware inventory lists the same serial: no tenant and no
// host is published.
func hrExpectProjectionAmbiguous(g Gomega) {
	obj := hrGetProjection(g)
	g.Expect(obj.Status.Cluster).To(BeEmpty(), "a contested serial must not be attributed to a tenant")
	g.Expect(obj.Status.BareMetalHostRef).To(BeNil(), "a contested serial must not pick a host")
	mapped := meta.FindStatusCondition(obj.Status.Conditions, provisioningv1alpha1.DPUHostMappingConditionMapped)
	g.Expect(mapped).NotTo(BeNil())
	g.Expect(mapped.Status).To(Equal(metav1.ConditionFalse))
	g.Expect(mapped.Reason).To(Equal("Ambiguous"))
}

// hrDeleteIgnoringNotFound deletes obj and waits until it is gone.
func hrDeleteIgnoringNotFound(obj client.Object) {
	ctx := context.Background()
	if err := k8sClient.Delete(ctx, obj); err != nil && !apierrors.IsNotFound(err) && !meta.IsNoMatchError(err) {
		warnError("failed to delete %T %s/%s: %v", obj, obj.GetNamespace(), obj.GetName(), err)
		return
	}
	Eventually(func() bool {
		err := k8sClient.Get(ctx, client.ObjectKeyFromObject(obj), obj)
		return apierrors.IsNotFound(err) || meta.IsNoMatchError(err)
	}, time.Minute, time.Second).Should(BeTrue(), "%T %s/%s was not deleted", obj, obj.GetNamespace(), obj.GetName())
}

// hrCleanup deletes only the objects this spec creates. The tenant and DPF
// namespaces are left in place.
func hrCleanup() {
	objs := []client.Object{
		&dpuprovisioningv1.DPUNode{ObjectMeta: metav1.ObjectMeta{Name: hrDPUNodeName, Namespace: hrDPFNS}},
		&dpuprovisioningv1.DPU{ObjectMeta: metav1.ObjectMeta{Name: hrDPUName, Namespace: hrDPFNS}},
		&dpuprovisioningv1.DPUDevice{ObjectMeta: metav1.ObjectMeta{Name: hrDPUDeviceName, Namespace: hrDPFNS}},
		hrNewUnstructured(hrAgentGVK, hrTenantNS, hrAgentName),
		hrNewUnstructured(hrAgentMachineGVK, hrTenantNS, hrAgentMachine),
		hrNewUnstructured(hrMachineGVK, hrTenantNS, hrMachineName),
		&bmov1alpha1.BareMetalHost{ObjectMeta: metav1.ObjectMeta{Name: hrBMHName, Namespace: hrTenantNS}},
		&bmov1alpha1.BareMetalHost{ObjectMeta: metav1.ObjectMeta{Name: hrStaleBMHName, Namespace: hrTenantNS}},
		&bmov1alpha1.HostFirmwareComponents{ObjectMeta: metav1.ObjectMeta{Name: hrBMHName, Namespace: hrTenantNS}},
		&bmov1alpha1.HostFirmwareComponents{ObjectMeta: metav1.ObjectMeta{Name: hrStaleBMHName, Namespace: hrTenantNS}},
	}
	for _, obj := range objs {
		hrDeleteIgnoringNotFound(obj)
	}

	// Safety net: the projector removes these when the sources go away.
	var list provisioningv1alpha1.DPUHostMappingList
	if err := k8sClient.List(context.Background(), &list); err == nil {
		for i := range list.Items {
			hrDeleteIgnoringNotFound(&list.Items[i])
		}
	}
}
