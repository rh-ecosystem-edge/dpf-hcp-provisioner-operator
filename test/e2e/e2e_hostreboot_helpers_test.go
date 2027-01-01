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
	"strconv"
	"time"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	dpuprovisioningv1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	provisioningv1alpha1 "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/api/v1alpha1"
)

const (
	// Namespaces. The tenant and DPF namespaces may be shared with other specs.
	hrTenantNS = "clusters-tenant"
	hrDPFNS    = dpfOperatorConfigNamespace

	hrSerial        = "MT2536600EMJ"
	hrSecondSerial  = "MT2536600EMK"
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

	hrSecondDPUDeviceName = "e2e-hr-dpudevice-2"
	hrSecondDPUNodeName   = "e2e-hr-dpunode-2"

	// The second host: a stale firmware claimant, or a duplicate explicit
	// claimant, depending on the spec.
	hrStaleBMHName = "e2e-hr-host-stale"

	// The mapping lives next to its DPUDevice under the device's name.
	hrMappingName = hrDPUDeviceName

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

func hrFixtureLabels() map[string]string {
	return map[string]string{lceSuiteLabel: lceSuiteValue}
}

// CAPA labels the Agent with the reference CAPI puts on the Machine.
// The mapping controller must work without the AgentMachine CRD.
func hrCreateMachineChain() {
	ctx := context.Background()
	machine := hrNewUnstructured(hrMachineGVK, hrTenantNS, hrMachineName)
	machine.SetLabels(hrFixtureLabels())
	machine.Object["spec"] = map[string]any{
		"clusterName": hrClusterName,
		"providerID":  "agent://" + hrAgentName,
		"infrastructureRef": map[string]any{
			"apiVersion": hrAgentMachineGVK.GroupVersion().String(),
			"kind":       hrAgentMachineGVK.Kind,
			"namespace":  hrTenantNS,
			"name":       hrAgentMachine,
		},
	}
	ExpectWithOffset(1, k8sClient.Create(ctx, machine)).To(Succeed())
	// The Machine stub enables the status subresource, so nodeRef is written
	// through the status endpoint after the object exists.
	machine.Object["status"] = map[string]any{"nodeRef": map[string]any{"name": hrNodeName}}
	ExpectWithOffset(1, k8sClient.Status().Update(ctx, machine)).To(Succeed())

	agent := hrNewUnstructured(hrAgentGVK, hrTenantNS, hrAgentName)
	agent.SetLabels(map[string]string{
		"agent-install.openshift.io/bmh": hrBMHName,
		"agentMachineRef":                hrAgentMachine,
		lceSuiteLabel:                    lceSuiteValue,
	})
	agent.SetAnnotations(map[string]string{"agentMachineRefNamespace": hrTenantNS})
	agent.Object["spec"] = map[string]any{
		"approved": true,
		"clusterDeploymentName": map[string]any{
			"name":      hrClusterName,
			"namespace": hrTenantNS,
		},
	}
	ExpectWithOffset(1, k8sClient.Create(ctx, agent)).To(Succeed())
}

// hrCreateHFC publishes Metal3 firmware inventory for a BMH. The stub CRD
// enables the status subresource, so components are written after the object.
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
			Labels:    hrFixtureLabels(),
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: bmov1alpha1.GroupVersion.String(),
				Kind:       "BareMetalHost",
				Name:       bmhName,
				UID:        bmh.UID,
			}},
		},
	}
	ExpectWithOffset(1, k8sClient.Create(context.Background(), hfc)).To(Succeed())
	hfc.Status = bmov1alpha1.HostFirmwareComponentsStatus{
		Components: []bmov1alpha1.FirmwareComponentStatus{
			{Component: "bmc"},
			{Component: "bios"},
			{Component: "nic:" + serial},
		},
	}
	ExpectWithOffset(1, k8sClient.Status().Update(context.Background(), hfc)).To(Succeed())
}

// hrCreateBMH creates an unannotated host and its firmware inventory.
func hrCreateBMH() {
	bmh := &bmov1alpha1.BareMetalHost{
		ObjectMeta: metav1.ObjectMeta{
			Name: hrBMHName, Namespace: hrTenantNS, Labels: hrFixtureLabels(),
		},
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
	patch := fmt.Sprintf(`{"metadata":{"annotations":{"host.dpu.hcp.io/dpu-node":%s}}}`, value)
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
		ObjectMeta: metav1.ObjectMeta{
			Name: hrStaleBMHName, Namespace: hrTenantNS, Labels: hrFixtureLabels(),
		},
	}
	ExpectWithOffset(1, k8sClient.Create(context.Background(), bmh)).To(Succeed())
	hrCreateHFC(hrStaleBMHName, hrSerial)
}

// hrCreateDPUDevice creates the card and records what DPF would observe on
// it: Ready, the card serial and the mode. Automatic matching waits for both.
func hrCreateDPUDevice() {
	hrCreateDPUDeviceNamed(hrDPUDeviceName, hrSerial)
}

func hrCreateDPUDeviceNamed(name, serial string) {
	ctx := context.Background()
	device := &dpuprovisioningv1.DPUDevice{
		ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: hrDPFNS, Labels: hrFixtureLabels(),
		},
		Spec: dpuprovisioningv1.DPUDeviceSpec{SerialNumber: serial},
	}
	ExpectWithOffset(1, k8sClient.Create(ctx, device)).To(Succeed())
	device.Status.SerialNumber = ptr.To(serial)
	device.Status.DPUMode = dpuprovisioningv1.DpuMode
	device.Status.Conditions = []metav1.Condition{{
		Type:               string(dpuprovisioningv1.ConditionDpuDeviceReady),
		Status:             metav1.ConditionTrue,
		Reason:             "Ready",
		LastTransitionTime: metav1.Now(),
	}}
	ExpectWithOffset(1, k8sClient.Status().Update(ctx, device)).To(Succeed())
}

func hrCreateDPU() {
	dpu := &dpuprovisioningv1.DPU{
		ObjectMeta: metav1.ObjectMeta{
			Name: hrDPUName, Namespace: hrDPFNS, Labels: hrFixtureLabels(),
		},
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
	ExpectWithOffset(1, k8sClient.Create(context.Background(), dpu)).To(Succeed())
}

// hrCreateDPUNode creates a DPUNode that lists devices. requestReboot adds the
// live external-reboot request.
func hrCreateDPUNode(name string, requestReboot bool, deviceNames ...string) {
	node := &dpuprovisioningv1.DPUNode{
		ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: hrDPFNS, Labels: hrFixtureLabels(),
		},
		Spec: dpuprovisioningv1.DPUNodeSpec{
			DPUs: make([]dpuprovisioningv1.DPURef, 0, len(deviceNames)),
		},
	}
	for _, deviceName := range deviceNames {
		node.Spec.DPUs = append(node.Spec.DPUs, dpuprovisioningv1.DPURef{Name: deviceName})
	}
	if requestReboot {
		node.Annotations = map[string]string{
			dpuprovisioningv1.DPUNodeExternalRebootRequiredAnnotation: "",
		}
		node.Spec.NodeRebootMethod = &dpuprovisioningv1.NodeRebootMethod{External: &dpuprovisioningv1.External{}}
	}
	ExpectWithOffset(1, k8sClient.Create(context.Background(), node)).To(Succeed())
}

// hrCreateDPUAndNode creates a DPU and a DPUNode with the external reboot
// method and the live reboot-required annotation.
func hrCreateDPUAndNode() {
	hrCreateDPU()
	hrCreateDPUNode(hrDPUNodeName, true, hrDPUDeviceName)
}

func hrSetDPUNodeDevices(name string, deviceNames ...string) {
	ctx := context.Background()
	node := &dpuprovisioningv1.DPUNode{}
	ExpectWithOffset(1, k8sClient.Get(ctx, types.NamespacedName{Namespace: hrDPFNS, Name: name}, node)).To(Succeed())
	node.Spec.DPUs = make([]dpuprovisioningv1.DPURef, 0, len(deviceNames))
	for _, deviceName := range deviceNames {
		node.Spec.DPUs = append(node.Spec.DPUs, dpuprovisioningv1.DPURef{Name: deviceName})
	}
	ExpectWithOffset(1, k8sClient.Update(ctx, node)).To(Succeed())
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

// hrSaveState records the original feature flag so an interrupted Kind run
// can be restored by the explicit cleanup target.
func hrSaveState() {
	GinkgoHelper()
	ctx := context.Background()
	config := &provisioningv1alpha1.DPFHCPProvisionerConfig{}
	Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "default"}, config)).To(Succeed())
	original := lceOriginalState{wasSet: config.Spec.DPUHostMappingEnabled != nil}
	if original.wasSet {
		original.value = *config.Spec.DPUHostMappingEnabled
	}
	state := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      lceStateConfigMap,
			Namespace: hrDPFNS,
			Labels:    map[string]string{lceSuiteLabel: lceSuiteValue},
		},
		Data: map[string]string{
			"wasSet": strconv.FormatBool(original.wasSet),
			"value":  strconv.FormatBool(original.value),
		},
	}
	err := k8sClient.Create(ctx, state)
	if apierrors.IsAlreadyExists(err) {
		Fail("a host-mapping state snapshot already exists; run make test-e2e-live-cleanup")
	}
	Expect(err).NotTo(HaveOccurred(), "save host-mapping feature state")
}

func hrRestoreState() bool {
	GinkgoHelper()
	ctx := context.Background()
	state := &corev1.ConfigMap{}
	err := k8sClient.Get(ctx, types.NamespacedName{
		Name: lceStateConfigMap, Namespace: hrDPFNS,
	}, state)
	if apierrors.IsNotFound(err) {
		return true
	}
	if err != nil {
		GinkgoWriter.Printf("get host-mapping state snapshot: %v\n", err)
		return false
	}
	if state.Labels[lceSuiteLabel] != lceSuiteValue {
		GinkgoWriter.Printf("state ConfigMap %s is not owned by this suite\n", lceStateConfigMap)
		return false
	}
	wasSet, err := strconv.ParseBool(state.Data["wasSet"])
	if err != nil {
		GinkgoWriter.Printf("parse state wasSet: %v\n", err)
		return false
	}
	value, err := strconv.ParseBool(state.Data["value"])
	if err != nil {
		GinkgoWriter.Printf("parse state value: %v\n", err)
		return false
	}
	config := &provisioningv1alpha1.DPFHCPProvisionerConfig{}
	if err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		if err := k8sClient.Get(ctx, types.NamespacedName{Name: "default"}, config); err != nil {
			return err
		}
		if wasSet {
			config.Spec.DPUHostMappingEnabled = &value
		} else {
			config.Spec.DPUHostMappingEnabled = nil
		}
		return k8sClient.Update(ctx, config)
	}); err != nil {
		GinkgoWriter.Printf("restore host-mapping feature state: %v\n", err)
		return false
	}
	if err := k8sClient.Delete(ctx, state); err != nil && !apierrors.IsNotFound(err) {
		GinkgoWriter.Printf("delete host-mapping state snapshot: %v\n", err)
		return false
	}
	return true
}

// hrSetHostMappingEnabled patches only the mapping flag on the shared config.
func hrSetHostMappingEnabled(enabled bool) error {
	cfg := &provisioningv1alpha1.DPFHCPProvisionerConfig{
		ObjectMeta: metav1.ObjectMeta{Name: provisioningv1alpha1.DefaultConfigName},
	}
	patch := fmt.Sprintf(`{"spec":{"dpuHostMappingEnabled":%t}}`, enabled)
	return k8sClient.Patch(context.Background(), cfg, client.RawPatch(types.MergePatchType, []byte(patch)))
}

// hrGetMapping returns the DPUHostMapping object for the e2e DPUDevice.
func hrGetMapping(g Gomega) *provisioningv1alpha1.DPUHostMapping {
	return hrGetNamedMapping(g, hrMappingName)
}

func hrGetNamedMapping(g Gomega, name string) *provisioningv1alpha1.DPUHostMapping {
	var obj provisioningv1alpha1.DPUHostMapping
	key := types.NamespacedName{Namespace: hrDPFNS, Name: name}
	g.Expect(k8sClient.Get(context.Background(), key, &obj)).To(Succeed())
	return &obj
}

func hrMappedCondition(g Gomega, obj *provisioningv1alpha1.DPUHostMapping) *metav1.Condition {
	mapped := meta.FindStatusCondition(obj.Status.Conditions, provisioningv1alpha1.DPUHostMappingConditionMapped)
	g.Expect(mapped).NotTo(BeNil())
	return mapped
}

// hrSetMachineNode changes the tenant Node published by the Machine.
func hrSetMachineNode(node string) {
	ctx := context.Background()
	machine := hrNewUnstructured(hrMachineGVK, hrTenantNS, hrMachineName)
	ExpectWithOffset(1, k8sClient.Get(ctx, client.ObjectKeyFromObject(machine), machine)).To(Succeed())
	if node == "" {
		unstructured.RemoveNestedField(machine.Object, "status", "nodeRef")
	} else {
		ExpectWithOffset(1, unstructured.SetNestedField(machine.Object, node, "status", "nodeRef", "name")).To(Succeed())
	}
	ExpectWithOffset(1, k8sClient.Status().Update(ctx, machine)).To(Succeed())
}

// hrSetAgentBMH changes the host link on the Agent. Passing an empty name
// removes the label, which must clear the worker through the old side of the
// update event.
func hrSetAgentBMH(bmh string) {
	ctx := context.Background()
	agent := hrNewUnstructured(hrAgentGVK, hrTenantNS, hrAgentName)
	ExpectWithOffset(1, k8sClient.Get(ctx, client.ObjectKeyFromObject(agent), agent)).To(Succeed())
	labels := agent.GetLabels()
	if labels == nil {
		labels = map[string]string{}
	}
	if bmh == "" {
		delete(labels, "agent-install.openshift.io/bmh")
	} else {
		labels["agent-install.openshift.io/bmh"] = bmh
	}
	agent.SetLabels(labels)
	ExpectWithOffset(1, k8sClient.Update(ctx, agent)).To(Succeed())
}

// hrExpectMappingMapped asserts the card row exists, is attributed to the
// tenant and is Mapped=True/Synced, and returns its RebootRequired condition.
func hrExpectMappingMapped(g Gomega) *metav1.Condition {
	obj := hrGetMapping(g)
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

// hrExpectMappingReboot asserts the row is attributed and asks for a reboot.
func hrExpectMappingReboot(g Gomega) {
	reboot := hrExpectMappingMapped(g)
	g.Expect(reboot.Status).To(Equal(metav1.ConditionTrue))
	g.Expect(reboot.Reason).To(Equal(provisioningv1alpha1.DPUHostMappingReasonExternalRebootRequested))
}

// hrExpectMappingNoReboot asserts the row is attributed and asks for no
// reboot. The reconciler keeps a row for every card, requested or not.
func hrExpectMappingNoReboot(g Gomega) {
	reboot := hrExpectMappingMapped(g)
	g.Expect(reboot.Status).To(Equal(metav1.ConditionFalse))
	g.Expect(reboot.Reason).To(Equal(provisioningv1alpha1.DPUHostMappingReasonNoRebootRequested))
}

// hrExpectNoMappings asserts the operator removed every managed object.
func hrExpectNoMappings(g Gomega) {
	var list provisioningv1alpha1.DPUHostMappingList
	g.Expect(k8sClient.List(context.Background(), &list)).To(Succeed())
	g.Expect(list.Items).To(BeEmpty())
}

func hrExpectMappingDeleted(g Gomega, name string) {
	var obj provisioningv1alpha1.DPUHostMapping
	key := types.NamespacedName{Namespace: hrDPFNS, Name: name}
	err := k8sClient.Get(context.Background(), key, &obj)
	g.Expect(apierrors.IsNotFound(err)).To(BeTrue(), "mapping %s still exists: %v", name, err)
}

func hrExpectMappingAmbiguous(g Gomega) {
	hrExpectUnattributed(g, hrGetMapping(g), "Ambiguous")
}

func hrExpectUnattributed(g Gomega, obj *provisioningv1alpha1.DPUHostMapping, reason string) {
	mapped := hrMappedCondition(g, obj)
	g.Expect(mapped.Status).To(Equal(metav1.ConditionFalse))
	g.Expect(mapped.Reason).To(Equal(reason))
	g.Expect(obj.Status.Cluster).To(BeEmpty())
	g.Expect(obj.Status.BareMetalHostRef).To(BeNil())
	g.Expect(obj.Status.TenantNodeName).To(BeEmpty())
}

// hrDeleteObserved deletes the exact object version the caller observed and
// waits until it is gone. UID and resourceVersion preconditions prevent
// deleting a replacement created after the caller's read.
func hrDeleteObserved(obj client.Object) {
	ctx := context.Background()
	uid := obj.GetUID()
	resourceVersion := obj.GetResourceVersion()
	if err := k8sClient.Delete(ctx, obj, client.Preconditions{
		UID: &uid, ResourceVersion: &resourceVersion,
	}); err != nil && !apierrors.IsNotFound(err) && !meta.IsNoMatchError(err) {
		warnError("failed to delete %T %s/%s: %v", obj, obj.GetNamespace(), obj.GetName(), err)
		return
	}
	Eventually(func() bool {
		latest := obj.DeepCopyObject().(client.Object)
		err := k8sClient.Get(ctx, client.ObjectKeyFromObject(obj), latest)
		if apierrors.IsNotFound(err) || meta.IsNoMatchError(err) {
			return true
		}
		if err != nil {
			return false
		}
		return latest.GetUID() != uid
	}, time.Minute, time.Second).Should(BeTrue(), "%T %s/%s was not deleted", obj, obj.GetNamespace(), obj.GetName())
}

// hrDeleteIgnoringNotFound fetches obj, then deletes that exact version.
func hrDeleteIgnoringNotFound(obj client.Object) {
	ctx := context.Background()
	if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(obj), obj); err != nil {
		if apierrors.IsNotFound(err) || meta.IsNoMatchError(err) {
			return
		}
		warnError("failed to get %T %s/%s: %v", obj, obj.GetNamespace(), obj.GetName(), err)
		return
	}
	hrDeleteObserved(obj)
}

func hrDeleteIfLabeled(obj client.Object) {
	ctx := context.Background()
	if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(obj), obj); err != nil {
		if apierrors.IsNotFound(err) || meta.IsNoMatchError(err) {
			return
		}
		warnError("failed to get %T %s/%s: %v", obj, obj.GetNamespace(), obj.GetName(), err)
		return
	}
	if obj.GetLabels()[lceSuiteLabel] != lceSuiteValue {
		return
	}
	hrDeleteObserved(obj)
}

// hrCleanup deletes only objects labeled by this suite. Mappings are removed
// before their devices so the device UID can prove ownership. The tenant and
// DPF namespaces are left in place.
func hrCleanup() {
	for _, name := range []string{hrDPUDeviceName, hrSecondDPUDeviceName} {
		device := &dpuprovisioningv1.DPUDevice{}
		err := k8sClient.Get(context.Background(), types.NamespacedName{
			Name: name, Namespace: hrDPFNS,
		}, device)
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			warnError("failed to get DPUDevice %s/%s: %v", hrDPFNS, name, err)
			continue
		}
		if device.Labels[lceSuiteLabel] != lceSuiteValue {
			continue
		}
		mapping := &provisioningv1alpha1.DPUHostMapping{}
		err = k8sClient.Get(context.Background(), types.NamespacedName{
			Name: name, Namespace: hrDPFNS,
		}, mapping)
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			warnError("failed to get DPUHostMapping %s/%s: %v", hrDPFNS, name, err)
			continue
		}
		if mapping.Spec.DPUDeviceName != name {
			continue
		}
		owned := false
		for _, ref := range mapping.OwnerReferences {
			if ref.UID == device.UID {
				owned = true
				break
			}
		}
		if owned {
			hrDeleteObserved(mapping)
		}
	}

	objs := []client.Object{
		&dpuprovisioningv1.DPUNode{ObjectMeta: metav1.ObjectMeta{Name: hrDPUNodeName, Namespace: hrDPFNS}},
		&dpuprovisioningv1.DPUNode{ObjectMeta: metav1.ObjectMeta{Name: hrSecondDPUNodeName, Namespace: hrDPFNS}},
		&dpuprovisioningv1.DPU{ObjectMeta: metav1.ObjectMeta{Name: hrDPUName, Namespace: hrDPFNS}},
		&dpuprovisioningv1.DPUDevice{ObjectMeta: metav1.ObjectMeta{Name: hrDPUDeviceName, Namespace: hrDPFNS}},
		&dpuprovisioningv1.DPUDevice{ObjectMeta: metav1.ObjectMeta{Name: hrSecondDPUDeviceName, Namespace: hrDPFNS}},
		hrNewUnstructured(hrAgentGVK, hrTenantNS, hrAgentName),
		hrNewUnstructured(hrMachineGVK, hrTenantNS, hrMachineName),
		&bmov1alpha1.BareMetalHost{ObjectMeta: metav1.ObjectMeta{Name: hrBMHName, Namespace: hrTenantNS}},
		&bmov1alpha1.BareMetalHost{ObjectMeta: metav1.ObjectMeta{Name: hrStaleBMHName, Namespace: hrTenantNS}},
		&bmov1alpha1.HostFirmwareComponents{ObjectMeta: metav1.ObjectMeta{Name: hrBMHName, Namespace: hrTenantNS}},
		&bmov1alpha1.HostFirmwareComponents{ObjectMeta: metav1.ObjectMeta{Name: hrStaleBMHName, Namespace: hrTenantNS}},
	}
	for _, obj := range objs {
		hrDeleteIfLabeled(obj)
	}
}
