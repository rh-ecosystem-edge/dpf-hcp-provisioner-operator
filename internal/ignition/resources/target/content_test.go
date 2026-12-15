/*
Copyright 2026.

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

package target

import (
	"strings"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestTarget(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Target Suite")
}

var _ = Describe("RenderDPUAgentServiceUnit", func() {
	It("should return the dpu-agent.service unit name", func() {
		name, contents, err := RenderDPUAgentServiceUnit(false, false, false, false)
		Expect(err).NotTo(HaveOccurred())
		Expect(name).To(Equal("dpu-agent.service"))
		Expect(contents).NotTo(BeEmpty())
	})

	It("should keep the static unit sections", func() {
		_, contents, err := RenderDPUAgentServiceUnit(false, false, false, false)
		Expect(err).NotTo(HaveOccurred())
		Expect(contents).To(ContainSubstring("[Unit]"))
		Expect(contents).To(ContainSubstring("[Service]"))
		Expect(contents).To(ContainSubstring("[Install]"))
		Expect(contents).To(ContainSubstring("ExecStart=/usr/local/bin/dpu-agent"))
		Expect(contents).To(ContainSubstring("Restart=on-failure"))
		Expect(contents).To(ContainSubstring("WantedBy=multi-user.target"))
	})

	It("renders the local flavor flag alongside the stock 26.8 bootstrap options", func() {
		_, contents, err := RenderDPUAgentServiceUnit(false, true, true, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(contents).To(ContainSubstring("--dpuflavor=/etc/dpf/dpuflavor.yaml"))
		Expect(contents).To(ContainSubstring("--bootstrap-kubeconfig="))
		Expect(contents).To(ContainSubstring("--skip-node-labeling"))
	})

	DescribeTable("should render each flag only when set",
		func(zeroTrust, bootstrap, skipNodeLabeling, wantZeroTrust, wantBootstrap, wantSkipNodeLabeling bool) {
			_, contents, err := RenderDPUAgentServiceUnit(zeroTrust, bootstrap, skipNodeLabeling, false)
			Expect(err).NotTo(HaveOccurred())
			Expect(contents).ToNot(ContainSubstring("{{"))
			Expect(contents).ToNot(ContainSubstring("}}"))
			Expect(contents).ToNot(ContainSubstring("--dpuflavor"))
			Expect(strings.Contains(contents, "--zero-trust-mode")).To(Equal(wantZeroTrust))
			Expect(strings.Contains(contents, "--bootstrap-kubeconfig=/var/lib/dpf/dpuagent/bootstrap-kubeconfig")).To(Equal(wantBootstrap))
			Expect(strings.Contains(contents, "--skip-node-labeling")).To(Equal(wantSkipNodeLabeling))
		},
		Entry("none", false, false, false, false, false, false),
		Entry("zero-trust only", true, false, false, true, false, false),
		Entry("bootstrap only", false, true, false, false, true, false),
		Entry("skip-node-labeling only", false, false, true, false, false, true),
		Entry("all", true, true, true, true, true, true),
	)
})
