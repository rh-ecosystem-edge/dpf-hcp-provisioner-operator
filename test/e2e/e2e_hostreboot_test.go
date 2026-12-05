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
	"net/http"
	"time"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"k8s.io/apimachinery/pkg/types"
)

// Host reboot E2E validates the whole host-reboot feature against the deployed
// operator with stub CRs only: BMC serial discovery against an nginx Redfish
// stub, the ManagedCluster notifier, the live host API, and the feature flag.
// Kind only: it installs stub BMH/ManagedCluster/Agent/CAPI CRDs and a
// self-signed host API certificate that OpenShift would provide.
var _ = Describe("Host reboot E2E", Ordered, func() {
	var (
		api            *hrHostAPI
		createdAPICert bool
	)

	BeforeAll(func() {
		if testingOnOCP {
			Skip("Host reboot tests require Kind — they install stub BMH, ManagedCluster, Agent and CAPI CRDs")
		}

		By("removing leftovers from a previous run")
		hrCleanup(false)

		By("making sure the host reboot feature is enabled")
		Expect(hrSetHostRebootEnabled(true)).To(Succeed())

		By("creating namespaces")
		for _, ns := range []string{hrTenantNS, hrDPFNS, hrBMCNS} {
			createNamespace(ns)
		}

		By("deploying the fake Redfish BMC")
		hrDeployFakeBMC()

		By("creating ManagedCluster, Machine, AgentMachine and Agent")
		hrCreateMachineChain()

		By("creating the DPUDevice and the BareMetalHost")
		hrCreateDPUDevice()
		hrCreateBMH()

		By("providing the host API serving certificate")
		createdAPICert = hrEnsureHostAPICert()
		api = newHRHostAPI(hrCreateAPIReader())
		hrWaitForHostAPI(api)
	})

	AfterAll(func() {
		if testingOnOCP {
			return
		}
		By("restoring the host reboot feature flag")
		if err := hrSetHostRebootEnabled(true); err != nil {
			warnError("failed to re-enable host reboot: %v", err)
		}
		if api != nil {
			api.Stop()
		}
		By("cleaning up host reboot test resources")
		hrCleanup(createdAPICert)
	})

	It("discovers the DPU serial from the BMC and annotates the BareMetalHost", func() {
		Eventually(func(g Gomega) {
			bmh := &bmov1alpha1.BareMetalHost{}
			g.Expect(k8sClient.Get(context.Background(),
				types.NamespacedName{Name: hrBMHName, Namespace: hrTenantNS}, bmh)).To(Succeed())
			g.Expect(bmh.Annotations).To(HaveKeyWithValue(hrSerialsAnnotation, hrSerial))
			g.Expect(bmh.Annotations).NotTo(HaveKey(hrSerialsErrorAnnotation))
		}, hrTimeout, hrInterval).Should(Succeed())
	})

	It("publishes the pending reboot on the tenant ManagedCluster", func() {
		By("creating the DPU and a DPUNode that requests an external reboot")
		hrCreateDPUAndNode()

		Eventually(hrExpectHostPublished, hrTimeout, hrInterval).Should(Succeed())
	})

	It("serves the host on the live host API", func() {
		Eventually(func(g Gomega) {
			code, body, err := api.Get("/v1/hosts")
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(code).To(Equal(http.StatusOK), "body: %s", string(body))
			row := hrFindHostRow(g, body)
			g.Expect(row).To(HaveKeyWithValue("status", "Ready"))
			g.Expect(row).To(HaveKeyWithValue("reason", "Synced"))
			g.Expect(row).To(HaveKeyWithValue("rebootRequired", true))
			g.Expect(row).To(HaveKeyWithValue("serial", hrSerial))
			g.Expect(row).To(HaveKeyWithValue("host", hrBMHName))
			g.Expect(row).To(HaveKeyWithValue("node", hrNodeName))
		}, hrTimeout, hrInterval).Should(Succeed())
	})

	It("stops the API and condition updates while the feature flag is off", func() {
		By("disabling hostRebootEnabled")
		Expect(hrSetHostRebootEnabled(false)).To(Succeed())

		By("waiting for the host API to return 503")
		Eventually(func(g Gomega) {
			code, body, err := api.Get("/v1/hosts")
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(code).To(Equal(http.StatusServiceUnavailable), "body: %s", string(body))
		}, hrTimeout, hrInterval).Should(Succeed())

		By("clearing the DPUNode reboot request while disabled")
		hrSetRebootAnnotation(false)

		By("verifying the ManagedCluster condition is not updated")
		Consistently(hrExpectHostPublished, 20*time.Second, 2*time.Second).Should(Succeed())

		By("re-enabling hostRebootEnabled")
		Expect(hrSetHostRebootEnabled(true)).To(Succeed())

		By("waiting for the host API to return 200")
		Eventually(func(g Gomega) {
			code, body, err := api.Get("/v1/hosts")
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(code).To(Equal(http.StatusOK), "body: %s", string(body))
		}, hrTimeout, hrInterval).Should(Succeed())

		By("waiting for the condition to clear")
		Eventually(hrExpectNothingPublished, hrTimeout, hrInterval).Should(Succeed())

		By("restoring the DPUNode reboot request")
		hrSetRebootAnnotation(true)
		Eventually(hrExpectHostPublished, hrTimeout, hrInterval).Should(Succeed())
	})
})
