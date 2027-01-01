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
	"time"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	dpuprovisioningv1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	configv1 "github.com/openshift/api/config/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	provisioningv1alpha1 "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/api/v1alpha1"
)

// Host reboot E2E validates the whole mapping feature against the deployed
// operator with stub CRs only: the per-device mapping lifecycle, explicit BMH
// association, Metal3 firmware inventory fallback, dependency updates and the
// feature flag. Kind only: it installs stub BMH/HFC/Agent/CAPI CRDs.
func hrRequireKind() {
	GinkgoHelper()
	_, err := k8sClient.RESTMapper().RESTMapping(
		configv1.GroupVersion.WithKind("ClusterVersion").GroupKind())
	if err == nil {
		Fail("host reboot fixtures require a Kind cluster, but the target serves OpenShift APIs")
	}
	Expect(meta.IsNoMatchError(err)).To(BeTrue(),
		"could not determine whether the target is Kind: %v", err)
}

var _ = Describe("Host reboot E2E", Ordered, func() {
	var active bool

	BeforeAll(func() {
		if testingOnOCP {
			Skip("Host reboot tests require Kind — they install stub BMH, HFC, Agent and CAPI CRDs")
		}

		By("verifying the target is a Kind cluster")
		hrRequireKind()

		By("verifying host-mapping CRDs are test-owned and compatible")
		verifyHostMappingCRDsOwned()
		hrSaveState()
		active = true

		By("removing leftovers from a previous run")
		hrCleanup()

		By("making sure the host mapping feature is enabled")
		Expect(hrSetHostMappingEnabled(true)).To(Succeed())

		By("creating namespaces")
		for _, ns := range []string{hrTenantNS, hrDPFNS} {
			createNamespace(ns)
		}

		By("creating Machine and Agent with a shared infrastructure reference")
		hrCreateMachineChain()

		By("creating the DPUDevice, BareMetalHost and firmware inventory")
		hrCreateDPUDevice()
		hrCreateBMH()
	})

	AfterAll(func() {
		if testingOnOCP || !active {
			return
		}
		By("restoring the host mapping feature flag")
		restored := hrRestoreState()
		if !restored {
			e2eReleaseHubLock = false
		}
		By("cleaning up host reboot test resources")
		hrCleanup()
		if !restored {
			Fail("failed to restore the host mapping feature flag; the hub lock is retained for cleanup")
		}
	})

	It("creates the mapping from the DPUDevice, then adds the DPU and DPUNode", func() {
		var uid string
		By("mapping the device through firmware inventory before a DPU or DPUNode exists")
		Eventually(func(g Gomega) {
			obj := hrGetMapping(g)
			uid = string(obj.UID)
			g.Expect(obj.Spec.DPUDeviceName).To(Equal(hrDPUDeviceName))
			g.Expect(obj.Status.DPUNodeName).To(BeEmpty())
			g.Expect(obj.Status.DPUName).To(BeEmpty())
			g.Expect(obj.Status.TenantNodeName).To(Equal(hrNodeName))
			g.Expect(obj.Status.BareMetalHostRef).NotTo(BeNil())
			g.Expect(obj.Status.BareMetalHostRef.Name).To(Equal(hrBMHName))

			mapped := hrMappedCondition(g, obj)
			g.Expect(mapped.Status).To(Equal(metav1.ConditionTrue))
			g.Expect(mapped.Reason).To(Equal("Synced"))
			reboot := meta.FindStatusCondition(obj.Status.Conditions, provisioningv1alpha1.DPUHostMappingConditionRebootRequired)
			g.Expect(reboot).NotTo(BeNil())
			g.Expect(reboot.Status).To(Equal(metav1.ConditionFalse))
			g.Expect(reboot.Reason).To(Equal(provisioningv1alpha1.DPUHostMappingReasonNoRebootRequested))
		}, hrTimeout, hrInterval).Should(Succeed())

		By("creating the DPU and a DPUNode that requests an external reboot")
		hrCreateDPUAndNode()
		Eventually(func(g Gomega) {
			hrExpectMappingReboot(g)
			obj := hrGetMapping(g)
			g.Expect(string(obj.UID)).To(Equal(uid), "the DPUDevice must keep the same mapping object")
		}, hrTimeout, hrInterval).Should(Succeed())
	})

	It("prefers the explicit BMH association and returns to firmware when it is removed", func() {
		expectUnmapped := func(g Gomega) {
			hrExpectUnattributed(g, hrGetMapping(g), "Unmapped")
		}
		By("removing the only firmware match")
		hrDeleteHFC(hrBMHName)
		Eventually(expectUnmapped, hrTimeout, hrInterval).Should(Succeed())

		By("associating the host without firmware inventory")
		hrSetBMHDPUNode(hrDPUNodeName)
		Eventually(hrExpectMappingReboot, hrTimeout, hrInterval).Should(Succeed())

		By("removing the explicit association")
		hrSetBMHDPUNode("")
		Eventually(expectUnmapped, hrTimeout, hrInterval).Should(Succeed())

		By("restoring the firmware match")
		hrCreateHFC(hrBMHName, hrSerial)
		Eventually(hrExpectMappingReboot, hrTimeout, hrInterval).Should(Succeed())
	})

	It("removes the mapping while the feature is off and rebuilds it when enabled", func() {
		By("disabling dpuHostMappingEnabled")
		Expect(hrSetHostMappingEnabled(false)).To(Succeed())
		Eventually(hrExpectNoMappings, hrTimeout, hrInterval).Should(Succeed())

		By("clearing the DPUNode reboot request while disabled")
		hrSetRebootAnnotation(false)
		Consistently(hrExpectNoMappings, 20*time.Second, 2*time.Second).Should(Succeed())

		By("re-enabling with no request")
		Expect(hrSetHostMappingEnabled(true)).To(Succeed())
		// Every card gets a row; without a request it is mapped and idle.
		Eventually(hrExpectMappingNoReboot, hrTimeout, hrInterval).Should(Succeed())

		By("restoring the request")
		hrSetRebootAnnotation(true)
		Eventually(hrExpectMappingReboot, hrTimeout, hrInterval).Should(Succeed())
	})

	// A serial on two hosts is a conflict, not a preference. The reconciler must
	// never pick a host and name the wrong tenant Node to drain.
	It("refuses to attribute a serial that a second host also claims", func() {
		By("creating a second host whose firmware inventory lists the same serial")
		hrCreateStaleClaimant()

		Eventually(hrExpectMappingAmbiguous, hrTimeout, hrInterval).Should(Succeed())
		Consistently(hrExpectMappingAmbiguous, 10*time.Second, 2*time.Second).Should(Succeed())

		By("overriding conflicting firmware with an explicit association")
		hrSetBMHDPUNode(hrDPUNodeName)
		Eventually(hrExpectMappingReboot, hrTimeout, hrInterval).Should(Succeed())

		By("removing the override while the conflict remains")
		hrSetBMHDPUNode("")
		Eventually(hrExpectMappingAmbiguous, hrTimeout, hrInterval).Should(Succeed())

		By("removing the second claimant")
		hrDeleteIgnoringNotFound(&bmov1alpha1.BareMetalHost{
			ObjectMeta: metav1.ObjectMeta{Name: hrStaleBMHName, Namespace: hrTenantNS},
		})

		Eventually(hrExpectMappingReboot, hrTimeout, hrInterval).Should(Succeed())
	})

	It("keeps the device mapping when the DPU is deleted", func() {
		uid := hrGetMapping(Default).UID
		By("deleting only the DPU")
		hrDeleteIgnoringNotFound(&dpuprovisioningv1.DPU{
			ObjectMeta: metav1.ObjectMeta{Name: hrDPUName, Namespace: hrDPFNS},
		})
		Eventually(func(g Gomega) {
			obj := hrGetMapping(g)
			g.Expect(obj.UID).To(Equal(uid))
			g.Expect(obj.Status.DPUName).To(BeEmpty())
			g.Expect(obj.Status.DPUNodeName).To(Equal(hrDPUNodeName))
			g.Expect(obj.Status.TenantNodeName).To(Equal(hrNodeName))
		}, hrTimeout, hrInterval).Should(Succeed())

		By("restoring the DPU")
		hrCreateDPU()
		Eventually(func(g Gomega) {
			obj := hrGetMapping(g)
			g.Expect(obj.UID).To(Equal(uid))
			g.Expect(obj.Status.DPUName).To(Equal(hrDPUName))
		}, hrTimeout, hrInterval).Should(Succeed())
	})

	It("marks the device ambiguous while two DPUNodes list it", func() {
		By("adding the device to a second DPUNode")
		hrCreateDPUNode(hrSecondDPUNodeName, false, hrDPUDeviceName)
		Eventually(func(g Gomega) {
			hrExpectMappingAmbiguous(g)
			obj := hrGetMapping(g)
			g.Expect(obj.Status.DPUNodeName).To(BeEmpty())
		}, hrTimeout, hrInterval).Should(Succeed())

		By("removing the extra DPUNode")
		hrDeleteIgnoringNotFound(&dpuprovisioningv1.DPUNode{
			ObjectMeta: metav1.ObjectMeta{Name: hrSecondDPUNodeName, Namespace: hrDPFNS},
		})
		Eventually(hrExpectMappingReboot, hrTimeout, hrInterval).Should(Succeed())
	})

	It("follows the Machine's node reference", func() {
		By("removing the Machine's node reference")
		hrSetMachineNode("")
		Eventually(func(g Gomega) {
			obj := hrGetMapping(g)
			mapped := hrMappedCondition(g, obj)
			g.Expect(mapped.Status).To(Equal(metav1.ConditionUnknown))
			g.Expect(mapped.Reason).To(Equal("NodeJoining"))
			g.Expect(obj.Status.TenantNodeName).To(BeEmpty())
			g.Expect(obj.Status.MachineRef).NotTo(BeNil())
		}, hrTimeout, hrInterval).Should(Succeed())

		By("restoring the Machine's node reference")
		hrSetMachineNode(hrNodeName)
		Eventually(hrExpectMappingReboot, hrTimeout, hrInterval).Should(Succeed())
	})

	It("rechecks the worker when the Agent's BMH link changes", func() {
		By("removing the Agent's BMH label")
		hrSetAgentBMH("")
		Eventually(func(g Gomega) {
			obj := hrGetMapping(g)
			mapped := hrMappedCondition(g, obj)
			g.Expect(mapped.Status).To(Equal(metav1.ConditionFalse))
			g.Expect(mapped.Reason).To(Equal("AgentMissing"))
			g.Expect(obj.Status.TenantNodeName).To(BeEmpty())
		}, hrTimeout, hrInterval).Should(Succeed())

		By("restoring the Agent's BMH label")
		hrSetAgentBMH(hrBMHName)
		Eventually(hrExpectMappingReboot, hrTimeout, hrInterval).Should(Succeed())
	})

	It("keeps one mapping per DPUDevice on the same DPUNode", func() {
		By("adding a second DPUDevice to the DPUNode")
		hrCreateDPUDeviceNamed(hrSecondDPUDeviceName, hrSecondSerial)
		hrSetDPUNodeDevices(hrDPUNodeName, hrDPUDeviceName, hrSecondDPUDeviceName)
		Eventually(func(g Gomega) {
			hrExpectMappingReboot(g)
			second := hrGetNamedMapping(g, hrSecondDPUDeviceName)
			g.Expect(second.Spec.DPUDeviceName).To(Equal(hrSecondDPUDeviceName))
			g.Expect(second.Status.DPUNodeName).To(Equal(hrDPUNodeName))
			hrExpectUnattributed(g, second, "Unmapped")
		}, hrTimeout, hrInterval).Should(Succeed())

		By("deleting the second DPUDevice")
		hrDeleteIgnoringNotFound(&dpuprovisioningv1.DPUDevice{
			ObjectMeta: metav1.ObjectMeta{Name: hrSecondDPUDeviceName, Namespace: hrDPFNS},
		})
		Eventually(func(g Gomega) {
			hrExpectMappingDeleted(g, hrSecondDPUDeviceName)
		}, hrTimeout, hrInterval).Should(Succeed())
		Eventually(hrExpectMappingReboot, hrTimeout, hrInterval).Should(Succeed())

		By("removing the second DPUDevice from the DPUNode")
		hrSetDPUNodeDevices(hrDPUNodeName, hrDPUDeviceName)
	})
})
