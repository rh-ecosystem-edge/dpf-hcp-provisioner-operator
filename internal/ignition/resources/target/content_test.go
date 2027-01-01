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
		name, contents, err := RenderDPUAgentServiceUnit(false)
		Expect(err).NotTo(HaveOccurred())
		Expect(name).To(Equal("dpu-agent.service"))
		Expect(contents).NotTo(BeEmpty())
	})

	It("should keep the static unit sections", func() {
		_, contents, err := RenderDPUAgentServiceUnit(false)
		Expect(err).NotTo(HaveOccurred())
		Expect(contents).To(ContainSubstring("[Unit]"))
		Expect(contents).To(ContainSubstring("[Service]"))
		Expect(contents).To(ContainSubstring("[Install]"))
		Expect(contents).To(ContainSubstring("ExecStart=/usr/local/bin/dpu-agent"))
		Expect(contents).To(ContainSubstring("Restart=on-failure"))
		Expect(contents).To(ContainSubstring("WantedBy=multi-user.target"))
	})

	DescribeTable("should always render the required dpu-agent flags",
		func(zeroTrust bool) {
			_, contents, err := RenderDPUAgentServiceUnit(zeroTrust)
			Expect(err).NotTo(HaveOccurred())
			Expect(contents).ToNot(ContainSubstring("{{"))
			Expect(contents).ToNot(ContainSubstring("}}"))
			Expect(contents).ToNot(ContainSubstring("--dpuflavor"))
			Expect(strings.Contains(contents, "--zero-trust-mode")).To(Equal(zeroTrust))
			Expect(contents).To(ContainSubstring("--bootstrap-kubeconfig=/var/lib/dpf/dpuagent/bootstrap-kubeconfig"))
			Expect(contents).To(ContainSubstring("--skip-node-labeling"))
		},
		Entry("trusted", false),
		Entry("zero-trust", true),
	)
})
