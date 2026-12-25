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
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Host reboot E2E validates the whole mapping feature against the deployed
// operator with stub CRs only: explicit BMH association, Metal3 firmware
// inventory fallback, the DPUHostMapping projection and the feature flag.
// Kind only: it installs stub BMH/HFC/Agent/CAPI CRDs.
var _ = Describe("Host reboot E2E", Ordered, func() {
	BeforeAll(func() {
		if testingOnOCP {
			Skip("Host reboot tests require Kind — they install stub BMH, HFC, Agent and CAPI CRDs")
		}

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
		if testingOnOCP {
			return
		}
		By("restoring the host mapping feature flag")
		if err := hrSetHostMappingEnabled(true); err != nil {
			warnError("failed to re-enable host mapping: %v", err)
		}
		By("cleaning up host reboot test resources")
		hrCleanup()
	})

	It("projects the pending reboot through the firmware inventory", func() {
		By("creating the DPU and a DPUNode that requests an external reboot")
		hrCreateDPUAndNode()

		Eventually(hrExpectProjectionReboot, hrTimeout, hrInterval).Should(Succeed())
	})

	It("prefers the explicit BMH association and returns to firmware when it is removed", func() {
		By("associating the BMH with the DPUNode and removing firmware inventory")
		hrSetBMHDPUNode(hrDPUNodeName)
		hrDeleteHFC(hrBMHName)
		Eventually(hrExpectProjectionReboot, hrTimeout, hrInterval).Should(Succeed())

		By("removing the association and restoring firmware inventory")
		hrSetBMHDPUNode("")
		hrCreateHFC(hrBMHName, hrSerial)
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
	// never pick a host and name the wrong tenant Node to drain.
	It("refuses to attribute a serial that a second host also claims", func() {
		By("creating a second host whose firmware inventory lists the same serial")
		hrCreateStaleClaimant()

		Eventually(hrExpectProjectionAmbiguous, hrTimeout, hrInterval).Should(Succeed())
		Consistently(hrExpectProjectionAmbiguous, 10*time.Second, 2*time.Second).Should(Succeed())

		By("removing the second claimant")
		hrDeleteIgnoringNotFound(&bmov1alpha1.BareMetalHost{
			ObjectMeta: metav1.ObjectMeta{Name: hrStaleBMHName, Namespace: hrTenantNS},
		})

		Eventually(hrExpectProjectionReboot, hrTimeout, hrInterval).Should(Succeed())
	})
})
