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
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	dpuservicev1alpha1 "github.com/nvidia/doca-platform/api/dpuservice/v1alpha1"
	operatorv1alpha1 "github.com/nvidia/doca-platform/api/operator/v1alpha1"
	dpuprovisioningv1alpha1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	provisioningv1alpha1 "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/api/v1alpha1"
	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/controller/ignitiongenerator"
)

var _ = Describe("Dependency changes", func() {
	var scheme *runtime.Scheme

	BeforeEach(func() {
		scheme = runtime.NewScheme()
		Expect(provisioningv1alpha1.AddToScheme(scheme)).To(Succeed())
		Expect(corev1.AddToScheme(scheme)).To(Succeed())
		Expect(operatorv1alpha1.AddToScheme(scheme)).To(Succeed())
		Expect(dpuservicev1alpha1.AddToScheme(scheme)).To(Succeed())
		Expect(dpuprovisioningv1alpha1.AddToScheme(scheme)).To(Succeed())
	})

	Describe("handleDependencyChanges with discovered DPUDeployments", func() {
		dpuCluster := func() *dpuprovisioningv1alpha1.DPUCluster {
			return &dpuprovisioningv1alpha1.DPUCluster{ObjectMeta: metav1.ObjectMeta{
				Name: "cluster", Namespace: "dpu-system", Labels: map[string]string{"env": "prod"},
			}}
		}

		deployment := func(name, bfb string, selector map[string]string) *dpuservicev1alpha1.DPUDeployment {
			d := &dpuservicev1alpha1.DPUDeployment{
				ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: dpfOperatorNamespace},
				Spec: dpuservicev1alpha1.DPUDeploymentSpec{
					DPUs: dpuservicev1alpha1.DPUs{BFB: ptr.To(bfb), Flavor: ptr.To("my-flavor")},
				},
			}
			if selector != nil {
				d.Spec.DPUs.DPUSets = []dpuservicev1alpha1.DPUSet{{NameSuffix: "a", DPUClusterSelector: selector}}
			}
			return d
		}

		provisioner := func(entries ...provisioningv1alpha1.IgnitionStatus) *provisioningv1alpha1.DPFHCPProvisioner {
			return &provisioningv1alpha1.DPFHCPProvisioner{
				ObjectMeta: metav1.ObjectMeta{Name: "test", Namespace: "default"},
				Spec: provisioningv1alpha1.DPFHCPProvisionerSpec{
					DPUClusterRef: provisioningv1alpha1.DPUClusterReference{Name: "cluster", Namespace: "dpu-system"},
				},
				Status: provisioningv1alpha1.DPFHCPProvisionerStatus{
					Conditions: []metav1.Condition{{
						Type:               provisioningv1alpha1.IgnitionConfigured,
						Status:             metav1.ConditionTrue,
						Reason:             provisioningv1alpha1.ReasonIgnitionGenerated,
						LastTransitionTime: metav1.Now(),
					}},
					Ignitions: entries,
				},
			}
		}

		entry := func(name, bfb string) provisioningv1alpha1.IgnitionStatus {
			return provisioningv1alpha1.IgnitionStatus{
				DPUDeploymentRef: provisioningv1alpha1.DPUDeploymentReference{Name: name, Namespace: dpfOperatorNamespace},
				ConfigMapName:    ignitiongenerator.ConfigMapName("cluster", "my-flavor", bfb),
				Ready:            true,
			}
		}

		run := func(cr *provisioningv1alpha1.DPFHCPProvisioner, objs ...client.Object) bool {
			fakeClient := fake.NewClientBuilder().
				WithScheme(scheme).
				WithObjects(testDPFOperatorConfig(), dpuCluster(), cr).
				WithObjects(objs...).
				WithStatusSubresource(cr).
				Build()
			r := &DPFHCPProvisionerReconciler{Client: fakeClient, Recorder: record.NewFakeRecorder(10)}
			changed, _, err := r.handleDependencyChanges(context.TODO(), cr)
			Expect(err).NotTo(HaveOccurred())
			return changed
		}

		expectChanged := func(cr *provisioningv1alpha1.DPFHCPProvisioner) {
			cond := meta.FindStatusCondition(cr.Status.Conditions, provisioningv1alpha1.IgnitionConfigured)
			Expect(cond.Status).To(Equal(metav1.ConditionFalse))
			Expect(cond.Reason).To(Equal(provisioningv1alpha1.ReasonDPUDeploymentChanged))
		}

		It("should do nothing when status matches the discovered DPUDeployments", func() {
			cr := provisioner(entry("a", "bfb"), entry("b", "bfb"))
			Expect(run(cr, deployment("a", "bfb", nil), deployment("b", "bfb", map[string]string{"env": "prod"}))).To(BeFalse())
		})

		It("should regenerate when a new DPUDeployment targets the DPUCluster", func() {
			cr := provisioner(entry("a", "bfb"))
			Expect(run(cr, deployment("a", "bfb", nil), deployment("b", "bfb", nil))).To(BeTrue())
			expectChanged(cr)
		})

		It("should regenerate when a DPUDeployment is gone", func() {
			cr := provisioner(entry("a", "bfb"), entry("b", "bfb"))
			Expect(run(cr, deployment("a", "bfb", nil))).To(BeTrue())
			expectChanged(cr)
		})

		It("should regenerate when a DPUDeployment's BFB changes", func() {
			cr := provisioner(entry("a", "old-bfb"))
			Expect(run(cr, deployment("a", "new-bfb", nil))).To(BeTrue())
			expectChanged(cr)
		})

		It("should ignore DPUDeployments whose selector doesn't match", func() {
			cr := provisioner(entry("a", "bfb"))
			Expect(run(cr, deployment("a", "bfb", nil), deployment("b", "bfb", map[string]string{"env": "dev"}))).To(BeFalse())
		})

		It("should do nothing when IgnitionConfigured is not True", func() {
			cr := provisioner()
			cr.Status.Conditions = nil
			Expect(run(cr, deployment("a", "bfb", nil))).To(BeFalse())
		})
	})

	Describe("Phase computation with NoDPUDeployments", func() {
		It("should transition to IgnitionGenerating (not Failed) when reason is NoDPUDeployments", func() {
			provisioner := &provisioningv1alpha1.DPFHCPProvisioner{
				ObjectMeta: metav1.ObjectMeta{Name: "test", Namespace: "default", Generation: 1},
				Spec: provisioningv1alpha1.DPFHCPProvisionerSpec{
					DPUClusterRef: provisioningv1alpha1.DPUClusterReference{Name: "cluster", Namespace: "dpu-system"},
				},
				Status: provisioningv1alpha1.DPFHCPProvisionerStatus{
					HostedClusterRef: &corev1.ObjectReference{Name: "test", Namespace: "default"},
					Conditions: []metav1.Condition{
						{Type: provisioningv1alpha1.HostedClusterAvailable, Status: metav1.ConditionTrue, Reason: "AsExpected", LastTransitionTime: metav1.Now()},
						{Type: provisioningv1alpha1.KubeConfigInjected, Status: metav1.ConditionTrue, Reason: provisioningv1alpha1.ReasonKubeConfigInjected, LastTransitionTime: metav1.Now()},
						{Type: provisioningv1alpha1.IgnitionConfigured, Status: metav1.ConditionFalse, Reason: provisioningv1alpha1.ReasonNoDPUDeployments, LastTransitionTime: metav1.Now()},
					},
				},
			}

			r := &DPFHCPProvisionerReconciler{Recorder: record.NewFakeRecorder(10)}
			r.updatePhaseFromConditions(context.Background(), provisioner)

			Expect(provisioner.Status.Phase).To(Equal(provisioningv1alpha1.PhaseGeneratingIgnition))
		})
	})
})
