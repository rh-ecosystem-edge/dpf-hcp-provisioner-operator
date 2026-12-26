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

// The DPUHostMapping reconciler relies on these API server guarantees: the
// spec is immutable, a row names its DPUDevice, and status is written only
// through the status subresource.
var _ = Describe("DPUHostMapping CRD Schema Validation", func() {
	ctx := context.Background()

	testMapping := func(name string, spec provisioningv1alpha1.DPUHostMappingSpec) *provisioningv1alpha1.DPUHostMapping {
		return &provisioningv1alpha1.DPUHostMapping{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"},
			Spec:       spec,
		}
	}

	AfterEach(func() {
		Expect(k8sClient.DeleteAllOf(ctx, &provisioningv1alpha1.DPUHostMapping{}, client.InNamespace("default"))).To(Succeed())
	})

	It("rejects an empty DPUDevice name", func() {
		err := k8sClient.Create(ctx, testMapping("empty-device", provisioningv1alpha1.DPUHostMappingSpec{}))
		Expect(apierrors.IsInvalid(err)).To(BeTrue(), "got %v", err)
		Expect(err.Error()).To(ContainSubstring("spec.dpuDeviceName"))
	})

	It("rejects a spec change", func() {
		obj := testMapping("mt25066004c7", provisioningv1alpha1.DPUHostMappingSpec{DPUDeviceName: "mt25066004c7"})
		Expect(k8sClient.Create(ctx, obj)).To(Succeed())

		obj.Spec.DPUDeviceName = "mt25066004c8"
		err := k8sClient.Update(ctx, obj)
		Expect(apierrors.IsInvalid(err)).To(BeTrue(), "got %v", err)
		Expect(err.Error()).To(ContainSubstring("spec is immutable"))
	})

	It("ignores status on create and accepts it through the status subresource", func() {
		obj := testMapping("mt25066004c9", provisioningv1alpha1.DPUHostMappingSpec{DPUDeviceName: "mt25066004c9"})
		obj.Status.Cluster = "tenant"
		Expect(k8sClient.Create(ctx, obj)).To(Succeed())
		Expect(obj.Status.Cluster).To(BeEmpty())

		obj.Status = provisioningv1alpha1.DPUHostMappingStatus{
			Cluster:     "tenant",
			DPUMode:     "nic",
			DPUNodeName: "dpu-node-7",
			DPUName:     "dpu-node-7-mt25066004c9",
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
		Expect(got.Status.DPUMode).To(Equal("nic"))
		Expect(got.Status.DPUNodeName).To(Equal("dpu-node-7"))
		Expect(got.Status.DPUName).To(Equal("dpu-node-7-mt25066004c9"))
		Expect(got.Status.Conditions).To(HaveLen(1))
	})
})
