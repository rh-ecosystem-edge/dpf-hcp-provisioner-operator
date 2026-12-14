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
	"time"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/hostmapping"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

// Host reboot E2E validates the whole feature against the deployed operator
// with stub CRs only: BMC serial discovery against an nginx Redfish stub, the
// DPUHostMapping projection and the feature flag. Kind only: it installs stub
// BMH/Agent/CAPI CRDs.
var _ = Describe("Host reboot E2E", Ordered, func() {
	BeforeAll(func() {
		if testingOnOCP {
			Skip("Host reboot tests require Kind — they install stub BMH, Agent and CAPI CRDs")
		}

		By("removing leftovers from a previous run")
		hrCleanup()

		By("making sure the host reboot feature is enabled")
		Expect(hrSetHostMappingEnabled(true)).To(Succeed())

		By("creating namespaces")
		for _, ns := range []string{hrTenantNS, hrDPFNS, hrBMCNS} {
			createNamespace(ns)
		}

		By("deploying the fake Redfish BMC")
		hrDeployFakeBMC()

		By("creating Machine, AgentMachine and Agent")
		hrCreateMachineChain()

		By("creating the DPUDevice and the BareMetalHost")
		hrCreateDPUDevice()
		hrCreateBMH()
	})

	AfterAll(func() {
		if testingOnOCP {
			return
		}
		By("restoring the host reboot feature flag")
		if err := hrSetHostMappingEnabled(true); err != nil {
			warnError("failed to re-enable host reboot: %v", err)
		}
		By("cleaning up host reboot test resources")
		hrCleanup()
	})

	It("discovers the DPU serial from the BMC and annotates the BareMetalHost", func() {
		Eventually(func(g Gomega) {
			bmh := &bmov1alpha1.BareMetalHost{}
			g.Expect(k8sClient.Get(context.Background(),
				types.NamespacedName{Name: hrBMHName, Namespace: hrTenantNS}, bmh)).To(Succeed())
			g.Expect(bmh.Annotations).To(HaveKeyWithValue(hostmapping.BMHHardwareSerialsAnnotation, hrSerial))
			g.Expect(bmh.Annotations).NotTo(HaveKey(hostmapping.BMHSerialsErrorAnnotation))
		}, hrTimeout, hrInterval).Should(Succeed())
	})

	It("projects the pending reboot into a DPUHostMapping object", func() {
		By("creating the DPU and a DPUNode that requests an external reboot")
		hrCreateDPUAndNode()

		Eventually(hrExpectProjectionReboot, hrTimeout, hrInterval).Should(Succeed())
	})

	It("removes the projection while the feature is off and rebuilds it when enabled", func() {
		By("disabling dpuHostMappingEnabled")
		Expect(hrSetHostMappingEnabled(false)).To(Succeed())
		Eventually(hrExpectNoProjections, hrTimeout, hrInterval).Should(Succeed())

		By("clearing the DPUNode reboot request while disabled")
		hrSetRebootAnnotation(false)
		Consistently(hrExpectNoProjections, 20*time.Second, 2*time.Second).Should(Succeed())

		By("re-enabling with no request")
		Expect(hrSetHostMappingEnabled(true)).To(Succeed())
		// Every card gets a row; without a request it is mapped and idle.
		Eventually(hrExpectProjectionNoReboot, hrTimeout, hrInterval).Should(Succeed())

		By("restoring the request")
		hrSetRebootAnnotation(true)
		Eventually(hrExpectProjectionReboot, hrTimeout, hrInterval).Should(Succeed())
	})

	// A serial on two hosts is a conflict, not a preference. The projector must
	// never pick the host whose claim a failed scan cannot disprove: that would
	// publish the wrong tenant and, on a held host, name the wrong Node to drain.
	It("refuses to attribute a serial that a second host also claims", func() {
		By("making the real host's BMC unreachable, as a transient outage does")
		hrSetBMCPort(8443)
		Eventually(hrExpectBMHScanFailed, hrTimeout, hrInterval).Should(Succeed())

		By("creating a stale claimant: the same serial, a ConnectX NIC, its own tenant")
		hrCreateStaleClaimant()

		Eventually(hrExpectProjectionAmbiguous, hrTimeout, hrInterval).Should(Succeed())
		Consistently(hrExpectProjectionAmbiguous, 10*time.Second, 2*time.Second).Should(Succeed())

		By("removing the stale claimant and restoring the BMC")
		hrDeleteIgnoringNotFound(&bmov1alpha1.BareMetalHost{
			ObjectMeta: metav1.ObjectMeta{Name: hrStaleBMHName, Namespace: hrTenantNS},
		})
		hrDeleteIgnoringNotFound(hrNewUnstructured(hrAgentGVK, hrTenantNS, hrStaleAgentName))
		hrDeleteIgnoringNotFound(hrNewUnstructured(hrAgentMachineGVK, hrTenantNS, hrStaleAgentMach))
		hrDeleteIgnoringNotFound(hrNewUnstructured(hrMachineGVK, hrTenantNS, hrStaleMachineName))
		hrSetBMCPort(443)

		Eventually(hrExpectProjectionReboot, hrTimeout, hrInterval).Should(Succeed())
	})
})
