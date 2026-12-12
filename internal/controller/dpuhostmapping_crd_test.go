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

package controller

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	provisioningv1alpha1 "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/api/v1alpha1"
)

// The DPUHostMapping projector relies on these API server guarantees: the
// spec is immutable, a row names its source, and status is written only
// through the status subresource.
var _ = Describe("DPUHostMapping CRD Schema Validation", func() {
	ctx := context.Background()

	newMapping := func(name string, spec provisioningv1alpha1.DPUHostMappingSpec) *provisioningv1alpha1.DPUHostMapping {
		return &provisioningv1alpha1.DPUHostMapping{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"},
			Spec:       spec,
		}
	}

	AfterEach(func() {
		Expect(k8sClient.DeleteAllOf(ctx, &provisioningv1alpha1.DPUHostMapping{}, client.InNamespace("default"))).To(Succeed())
	})

	It("rejects a mapping that names neither a DPU nor a DPUNode", func() {
		err := k8sClient.Create(ctx, newMapping("no-source", provisioningv1alpha1.DPUHostMappingSpec{}))
		Expect(apierrors.IsInvalid(err)).To(BeTrue(), "got %v", err)
		Expect(err.Error()).To(ContainSubstring("dpuName or dpuNodeName is required"))
	})

	It("accepts a DPUNode-only mapping", func() {
		Expect(k8sClient.Create(ctx, newMapping("node-dpu-node-1", provisioningv1alpha1.DPUHostMappingSpec{
			DPUNodeName: "dpu-node-1",
		}))).To(Succeed())
	})

	It("rejects a spec change", func() {
		obj := newMapping("dpu-1", provisioningv1alpha1.DPUHostMappingSpec{DPUName: "dpu-1", DPUNodeName: "dpu-node-1"})
		Expect(k8sClient.Create(ctx, obj)).To(Succeed())

		obj.Spec.DPUNodeName = "dpu-node-2"
		err := k8sClient.Update(ctx, obj)
		Expect(apierrors.IsInvalid(err)).To(BeTrue(), "got %v", err)
		Expect(err.Error()).To(ContainSubstring("spec is immutable"))
	})

	It("ignores status on create and accepts it through the status subresource", func() {
		obj := newMapping("dpu-2", provisioningv1alpha1.DPUHostMappingSpec{DPUName: "dpu-2"})
		obj.Status.Cluster = "tenant"
		Expect(k8sClient.Create(ctx, obj)).To(Succeed())
		Expect(obj.Status.Cluster).To(BeEmpty())

		obj.Status = provisioningv1alpha1.DPUHostMappingStatus{
			Cluster: "tenant",
			Conditions: []metav1.Condition{{
				Type:               provisioningv1alpha1.DPUHostMappingConditionMapped,
				Status:             metav1.ConditionTrue,
				Reason:             "Synced",
				LastTransitionTime: metav1.Now(),
			}},
		}
		Expect(k8sClient.Status().Update(ctx, obj)).To(Succeed())

		var got provisioningv1alpha1.DPUHostMapping
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(obj), &got)).To(Succeed())
		Expect(got.Status.Cluster).To(Equal("tenant"))
		Expect(got.Status.Conditions).To(HaveLen(1))
	})
})
