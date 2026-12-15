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

package dpuservicetemplate_test

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/google/go-containerregistry/pkg/authn"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	configv1 "github.com/openshift/api/config/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	dpuservicev1alpha1 "github.com/nvidia/doca-platform/api/dpuservice/v1alpha1"
	operatorv1alpha1 "github.com/nvidia/doca-platform/api/operator/v1alpha1"
	dpuprovisioningv1alpha1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	provisioningv1alpha1 "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/api/v1alpha1"
	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/common"
	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/controller/dpuservicetemplate"
	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/dpfdefaults"
)

const testOperatorNamespace = "dpf-hcp-provisioner-system"

type fakeReleaseImageReader struct {
	image     string
	err       error
	callCount int
}

func (f *fakeReleaseImageReader) GetComponentImage(_ context.Context, _ string, _ string, _ authn.Keychain) (string, error) {
	f.callCount++
	return f.image, f.err
}

func newDPFOperatorConfig(version string) *operatorv1alpha1.DPFOperatorConfig {
	return &operatorv1alpha1.DPFOperatorConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "dpfoperatorconfig",
			Namespace: "dpf-operator-system",
		},
		Status: operatorv1alpha1.DPFOperatorConfigStatus{
			Version: &version,
		},
	}
}

func newClusterVersion(image string) *configv1.ClusterVersion {
	return &configv1.ClusterVersion{
		ObjectMeta: metav1.ObjectMeta{
			Name: "version",
		},
		Spec: configv1.ClusterVersionSpec{
			ClusterID: "test-cluster",
		},
		Status: configv1.ClusterVersionStatus{
			Desired: configv1.Release{
				Image:   image,
				Version: "4.19.0-ec.5",
			},
		},
	}
}

func newPullSecret() *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "pull-secret",
			Namespace: "openshift-config",
		},
		Data: map[string][]byte{
			".dockerconfigjson": []byte(`{"auths":{}}`),
		},
		Type: corev1.SecretTypeDockerConfigJson,
	}
}

func newOVNDaemonSet(image string) *appsv1.DaemonSet {
	return &appsv1.DaemonSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "ovnkube-node-dpu-host",
			Namespace: "openshift-ovn-kubernetes",
		},
		Spec: appsv1.DaemonSetSpec{
			Selector: &metav1.LabelSelector{
				MatchLabels: map[string]string{"app": "ovnkube"},
			},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "ovnkube"}},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name:  "ovnkube-controller",
							Image: image,
						},
					},
				},
			},
		},
	}
}

func newTestScheme() *runtime.Scheme {
	scheme := runtime.NewScheme()
	Expect(provisioningv1alpha1.AddToScheme(scheme)).To(Succeed())
	Expect(dpuservicev1alpha1.AddToScheme(scheme)).To(Succeed())
	Expect(dpuprovisioningv1alpha1.AddToScheme(scheme)).To(Succeed())
	Expect(operatorv1alpha1.AddToScheme(scheme)).To(Succeed())
	Expect(configv1.Install(scheme)).To(Succeed())
	Expect(appsv1.AddToScheme(scheme)).To(Succeed())
	Expect(corev1.AddToScheme(scheme)).To(Succeed())
	return scheme
}

// allPrereqs returns the standard set of objects needed for EnsureTemplates
// with a single-arch release image (triggers aarch64 resolution from release payload).
func allPrereqs(ovnImage string) []client.Object {
	return allPrereqsWithRelease(ovnImage, "quay.io/openshift-release-dev/ocp-release:4.19.0-ec.5")
}

func allPrereqsWithRelease(ovnImage, releaseImage string) []client.Object {
	return []client.Object{
		newDPFOperatorConfig("26.4.0-f314aa17"),
		newClusterVersion(releaseImage),
		newPullSecret(),
		newOVNDaemonSet(ovnImage),
	}
}

func newOperatorConfigCR() *provisioningv1alpha1.DPFHCPProvisionerConfig {
	return &provisioningv1alpha1.DPFHCPProvisionerConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name: provisioningv1alpha1.DefaultConfigName,
		},
		Spec: provisioningv1alpha1.DPFHCPProvisionerConfigSpec{
			ManageDPUServiceTemplates: true,
		},
	}
}

func newTestProvisioner(name, dpuClusterNS string) *provisioningv1alpha1.DPFHCPProvisioner {
	return &provisioningv1alpha1.DPFHCPProvisioner{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: "default",
		},
		Spec: provisioningv1alpha1.DPFHCPProvisionerSpec{
			DPUClusterRef: provisioningv1alpha1.DPUClusterReference{
				Name:      "cluster",
				Namespace: dpuClusterNS,
			},
		},
	}
}

// newTestDPUCluster returns the DPUCluster test provisioners point at.
func newTestDPUCluster(namespace string) *dpuprovisioningv1alpha1.DPUCluster {
	return &dpuprovisioningv1alpha1.DPUCluster{
		ObjectMeta: metav1.ObjectMeta{Name: "cluster", Namespace: namespace, Labels: map[string]string{"env": "prod"}},
	}
}

func newTestDPUDeployment(name, namespace string) *dpuservicev1alpha1.DPUDeployment {
	return &dpuservicev1alpha1.DPUDeployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
		},
		Spec: dpuservicev1alpha1.DPUDeploymentSpec{
			DPUs: dpuservicev1alpha1.DPUs{
				BFB:    ptr.To("bfb"),
				Flavor: ptr.To("flavor"),
			},
		},
	}
}

func newDeletingDPUDeployment(name, namespace string) *dpuservicev1alpha1.DPUDeployment {
	now := metav1.Now()
	dd := newTestDPUDeployment(name, namespace)
	dd.DeletionTimestamp = &now
	dd.Finalizers = []string{dpuservicev1alpha1.DPUDeploymentFinalizer}
	return dd
}

func newManagedTemplate(name, namespace string) *dpuservicev1alpha1.DPUServiceTemplate {
	return &dpuservicev1alpha1.DPUServiceTemplate{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
			Labels:    map[string]string{common.LabelManagedBy: "true"},
		},
		Spec: dpuservicev1alpha1.DPUServiceTemplateSpec{
			DeploymentServiceName: name,
			HelmChart: dpuservicev1alpha1.HelmChart{
				Source: dpuservicev1alpha1.ApplicationSource{RepoURL: "https://example.com", Version: "1"},
			},
		},
	}
}

var _ = Describe("DPUServiceTemplate Manager", func() {
	var (
		ctx        context.Context
		fakeClient client.Client
		manager    *dpuservicetemplate.DPUServiceTemplateManager
		scheme     *runtime.Scheme
	)

	const (
		targetNamespace = "dpf-operator-system"
		x86OVNImage     = "quay.io/openshift-release-dev/ocp-v4.0-art-dev@sha256:aaa111"
		arm64OVNImage   = "quay.io/openshift-release-dev/ocp-v4.0-art-dev@sha256:bbb222"
	)

	BeforeEach(func() {
		ctx = context.TODO()
		scheme = newTestScheme()
	})

	Describe("EnsureTemplates", func() {
		Context("when all prerequisites are available", func() {
			It("should create all three DPUServiceTemplates with the source annotation", func() {
				prereqs := allPrereqs(x86OVNImage)

				fakeClient = fake.NewClientBuilder().
					WithScheme(scheme).
					WithObjects(prereqs...).
					WithStatusSubresource(prereqs[0]).
					Build()

				reader := &fakeReleaseImageReader{image: arm64OVNImage}
				manager = dpuservicetemplate.NewDPUServiceTemplateManager(fakeClient, fakeClient, reader, testOperatorNamespace)

				err := manager.EnsureTemplates(ctx, targetNamespace, &common.OperatorConfig{})
				Expect(err).NotTo(HaveOccurred())

				// Verify OVN template
				ovnTemplate := &dpuservicev1alpha1.DPUServiceTemplate{}
				err = fakeClient.Get(ctx, types.NamespacedName{
					Name:      "ovn",
					Namespace: targetNamespace,
				}, ovnTemplate)
				Expect(err).NotTo(HaveOccurred())
				Expect(ovnTemplate.Spec.DeploymentServiceName).To(Equal("ovn"))
				Expect(ovnTemplate.Spec.HelmChart.Source.Chart).To(Equal("ovn-kubernetes-chart"))

				// Verify the source annotation records the x86 DaemonSet image
				Expect(ovnTemplate.Annotations).To(HaveKeyWithValue(
					dpuservicetemplate.AnnotationSourceOVNImage, x86OVNImage,
				))

				// Verify OVN values contain the aarch64 image
				var ovnValues map[string]any
				Expect(json.Unmarshal(ovnTemplate.Spec.HelmChart.Values.Raw, &ovnValues)).To(Succeed())
				dpuManifests := ovnValues["dpuManifests"].(map[string]any)
				image := dpuManifests["image"].(map[string]any)
				Expect(image["repository"]).To(Equal("quay.io/openshift-release-dev/ocp-v4.0-art-dev@sha256"))
				Expect(image["tag"]).To(Equal("bbb222"))

				// Verify DTS template
				dtsTemplate := &dpuservicev1alpha1.DPUServiceTemplate{}
				err = fakeClient.Get(ctx, types.NamespacedName{
					Name:      "doca-telemetry-service",
					Namespace: targetNamespace,
				}, dtsTemplate)
				Expect(err).NotTo(HaveOccurred())
				Expect(dtsTemplate.Spec.DeploymentServiceName).To(Equal("doca-telemetry-service"))
				Expect(dtsTemplate.Spec.HelmChart.Source.Chart).To(Equal("doca-telemetry"))
				Expect(dtsTemplate.Spec.ResourceRequirements).NotTo(BeEmpty())

				// Verify HBN template
				hbnTemplate := &dpuservicev1alpha1.DPUServiceTemplate{}
				err = fakeClient.Get(ctx, types.NamespacedName{
					Name:      "hbn",
					Namespace: targetNamespace,
				}, hbnTemplate)
				Expect(err).NotTo(HaveOccurred())
				Expect(hbnTemplate.Spec.DeploymentServiceName).To(Equal("hbn"))
				Expect(hbnTemplate.Spec.HelmChart.Source.Chart).To(Equal("doca-hbn"))

				Expect(reader.callCount).To(Equal(1))
			})
		})

		Context("when OVN DaemonSet image has not changed", func() {
			It("should skip the release payload pull", func() {
				prereqs := allPrereqs(x86OVNImage)

				fakeClient = fake.NewClientBuilder().
					WithScheme(scheme).
					WithObjects(prereqs...).
					WithStatusSubresource(prereqs[0]).
					Build()

				reader := &fakeReleaseImageReader{image: arm64OVNImage}
				manager = dpuservicetemplate.NewDPUServiceTemplateManager(fakeClient, fakeClient, reader, testOperatorNamespace)

				// First call resolves from release payload
				err := manager.EnsureTemplates(ctx, targetNamespace, &common.OperatorConfig{})
				Expect(err).NotTo(HaveOccurred())
				Expect(reader.callCount).To(Equal(1))

				// Second call should skip the pull (annotation matches DaemonSet image)
				err = manager.EnsureTemplates(ctx, targetNamespace, &common.OperatorConfig{})
				Expect(err).NotTo(HaveOccurred())
				Expect(reader.callCount).To(Equal(1))
			})

			It("should not advance ovnDaemonsetVersion even when CVO desired version changes", func() {
				prereqs := allPrereqs(x86OVNImage)

				fakeClient = fake.NewClientBuilder().
					WithScheme(scheme).
					WithObjects(prereqs...).
					WithStatusSubresource(prereqs[0]).
					Build()

				reader := &fakeReleaseImageReader{image: arm64OVNImage}
				manager = dpuservicetemplate.NewDPUServiceTemplateManager(fakeClient, fakeClient, reader, testOperatorNamespace)

				// First call creates templates with OCP 4.19.0-ec.5 → daemonset version 1.3.0
				err := manager.EnsureTemplates(ctx, targetNamespace, &common.OperatorConfig{})
				Expect(err).NotTo(HaveOccurred())

				ovnTemplate := &dpuservicev1alpha1.DPUServiceTemplate{}
				err = fakeClient.Get(ctx, types.NamespacedName{Name: "ovn", Namespace: targetNamespace}, ovnTemplate)
				Expect(err).NotTo(HaveOccurred())
				var ovnValues map[string]any
				Expect(json.Unmarshal(ovnTemplate.Spec.HelmChart.Values.Raw, &ovnValues)).To(Succeed())
				Expect(ovnValues["ovnDaemonsetVersion"]).To(Equal("1.3.0"))

				// Simulate CVO desired version jumping to 4.22.1 (daemonset version 1.3.0),
				// but the DaemonSet image hasn't changed yet (CNO hasn't rolled out)
				cv := newClusterVersion("quay.io/openshift-release-dev/ocp-release:4.22.1")
				cv.Status.Desired.Version = "4.22.1"
				err = fakeClient.Delete(ctx, newClusterVersion("quay.io/openshift-release-dev/ocp-release:4.19.0-ec.5"))
				Expect(err).NotTo(HaveOccurred())
				err = fakeClient.Create(ctx, cv)
				Expect(err).NotTo(HaveOccurred())

				// Reconcile again — image unchanged, daemonset version should NOT advance
				err = manager.EnsureTemplates(ctx, targetNamespace, &common.OperatorConfig{})
				Expect(err).NotTo(HaveOccurred())

				err = fakeClient.Get(ctx, types.NamespacedName{Name: "ovn", Namespace: targetNamespace}, ovnTemplate)
				Expect(err).NotTo(HaveOccurred())
				Expect(json.Unmarshal(ovnTemplate.Spec.HelmChart.Values.Raw, &ovnValues)).To(Succeed())
				Expect(ovnValues["ovnDaemonsetVersion"]).To(Equal("1.3.0"))
			})
		})

		Context("on fresh install when DaemonSet pods are pending (bootstrap deadlock)", func() {
			It("should create the OVN template even though rollout is not complete", func() {
				// Simulate: DaemonSet exists (created by CNO) but pods are Pending because
				// SR-IOV VF resources aren't advertised yet (no DPU CRs exist yet).
				// With the old unconditional gate this would loop forever and never create
				// the template, blocking DPUDeployment prereq check → DPUSet → DPU CRs.
				ds := newOVNDaemonSet(x86OVNImage)
				ds.Generation = 1
				ds.Status.ObservedGeneration = 1
				ds.Status.DesiredNumberScheduled = 3
				ds.Status.UpdatedNumberScheduled = 0
				ds.Status.NumberAvailable = 0

				dpfConfig := newDPFOperatorConfig("26.4.0-f314aa17")
				fakeClient = fake.NewClientBuilder().
					WithScheme(scheme).
					WithObjects(dpfConfig, newClusterVersion("quay.io/openshift-release-dev/ocp-release:4.19.0-ec.5"), newPullSecret(), ds).
					WithStatusSubresource(dpfConfig).
					Build()

				reader := &fakeReleaseImageReader{image: arm64OVNImage}
				manager = dpuservicetemplate.NewDPUServiceTemplateManager(fakeClient, fakeClient, reader, testOperatorNamespace)

				err := manager.EnsureTemplates(ctx, targetNamespace, &common.OperatorConfig{})
				Expect(err).NotTo(HaveOccurred())

				ovnTemplate := &dpuservicev1alpha1.DPUServiceTemplate{}
				err = fakeClient.Get(ctx, types.NamespacedName{Name: "ovn", Namespace: targetNamespace}, ovnTemplate)
				Expect(err).NotTo(HaveOccurred())
				Expect(ovnTemplate.Spec.DeploymentServiceName).To(Equal("ovn"))
			})
		})

		Context("when OVN DaemonSet image changed but rollout is not complete", func() {
			It("should keep current template values and not pull release payload", func() {
				prereqs := allPrereqs(x86OVNImage)

				fakeClient = fake.NewClientBuilder().
					WithScheme(scheme).
					WithObjects(prereqs...).
					WithStatusSubresource(prereqs[0]).
					Build()

				reader := &fakeReleaseImageReader{image: arm64OVNImage}
				manager = dpuservicetemplate.NewDPUServiceTemplateManager(fakeClient, fakeClient, reader, testOperatorNamespace)

				// First call creates templates
				err := manager.EnsureTemplates(ctx, targetNamespace, &common.OperatorConfig{})
				Expect(err).NotTo(HaveOccurred())
				Expect(reader.callCount).To(Equal(1))

				// Simulate an OCP upgrade: DaemonSet spec changes to new image,
				// but rollout is not complete (UpdatedNumberScheduled < DesiredNumberScheduled)
				newX86Image := "quay.io/openshift-release-dev/ocp-v4.0-art-dev@sha256:ccc333"
				ds := newOVNDaemonSet(newX86Image)
				ds.Generation = 2
				ds.Status.ObservedGeneration = 2
				ds.Status.DesiredNumberScheduled = 3
				ds.Status.UpdatedNumberScheduled = 1
				ds.Status.NumberAvailable = 2
				err = fakeClient.Delete(ctx, newOVNDaemonSet(x86OVNImage))
				Expect(err).NotTo(HaveOccurred())
				err = fakeClient.Create(ctx, ds)
				Expect(err).NotTo(HaveOccurred())

				// Second call should detect image change but skip pull due to incomplete rollout
				err = manager.EnsureTemplates(ctx, targetNamespace, &common.OperatorConfig{})
				Expect(err).NotTo(HaveOccurred())
				Expect(reader.callCount).To(Equal(1))

				// Template should still have the original aarch64 image, annotation, and daemonset version
				ovnTemplate := &dpuservicev1alpha1.DPUServiceTemplate{}
				err = fakeClient.Get(ctx, types.NamespacedName{
					Name:      "ovn",
					Namespace: targetNamespace,
				}, ovnTemplate)
				Expect(err).NotTo(HaveOccurred())
				Expect(ovnTemplate.Annotations).To(HaveKeyWithValue(
					dpuservicetemplate.AnnotationSourceOVNImage, x86OVNImage,
				))

				var ovnValues map[string]any
				Expect(json.Unmarshal(ovnTemplate.Spec.HelmChart.Values.Raw, &ovnValues)).To(Succeed())
				Expect(ovnValues["ovnDaemonsetVersion"]).To(Equal("1.3.0"))
			})
		})

		Context("when OVN DaemonSet image changed and rollout is complete", func() {
			It("should resolve the new aarch64 image from release payload", func() {
				prereqs := allPrereqs(x86OVNImage)

				fakeClient = fake.NewClientBuilder().
					WithScheme(scheme).
					WithObjects(prereqs...).
					WithStatusSubresource(prereqs[0]).
					Build()

				newArm64Image := "quay.io/openshift-release-dev/ocp-v4.0-art-dev@sha256:ddd444"
				reader := &fakeReleaseImageReader{image: arm64OVNImage}
				manager = dpuservicetemplate.NewDPUServiceTemplateManager(fakeClient, fakeClient, reader, testOperatorNamespace)

				// First call creates templates
				err := manager.EnsureTemplates(ctx, targetNamespace, &common.OperatorConfig{})
				Expect(err).NotTo(HaveOccurred())
				Expect(reader.callCount).To(Equal(1))

				// Simulate completed OCP upgrade: DaemonSet has new image and rollout is done
				newX86Image := "quay.io/openshift-release-dev/ocp-v4.0-art-dev@sha256:ccc333"
				ds := newOVNDaemonSet(newX86Image)
				ds.Generation = 2
				ds.Status.ObservedGeneration = 2
				ds.Status.DesiredNumberScheduled = 3
				ds.Status.UpdatedNumberScheduled = 3
				ds.Status.NumberAvailable = 3
				err = fakeClient.Delete(ctx, newOVNDaemonSet(x86OVNImage))
				Expect(err).NotTo(HaveOccurred())
				err = fakeClient.Create(ctx, ds)
				Expect(err).NotTo(HaveOccurred())

				// Update reader to return new arm64 image
				reader.image = newArm64Image

				// Second call should resolve the new aarch64 image
				err = manager.EnsureTemplates(ctx, targetNamespace, &common.OperatorConfig{})
				Expect(err).NotTo(HaveOccurred())
				Expect(reader.callCount).To(Equal(2))

				// Template should have the new annotation
				ovnTemplate := &dpuservicev1alpha1.DPUServiceTemplate{}
				err = fakeClient.Get(ctx, types.NamespacedName{
					Name:      "ovn",
					Namespace: targetNamespace,
				}, ovnTemplate)
				Expect(err).NotTo(HaveOccurred())
				Expect(ovnTemplate.Annotations).To(HaveKeyWithValue(
					dpuservicetemplate.AnnotationSourceOVNImage, newX86Image,
				))

				// Verify the new aarch64 image is in the template values
				var ovnValues map[string]any
				Expect(json.Unmarshal(ovnTemplate.Spec.HelmChart.Values.Raw, &ovnValues)).To(Succeed())
				dpuManifests := ovnValues["dpuManifests"].(map[string]any)
				image := dpuManifests["image"].(map[string]any)
				Expect(image["repository"]).To(Equal("quay.io/openshift-release-dev/ocp-v4.0-art-dev@sha256"))
				Expect(image["tag"]).To(Equal("ddd444"))
			})
		})

		Context("when release image is multi-arch", func() {
			It("should use the management cluster OVN image directly and skip release payload resolution", func() {
				prereqs := allPrereqsWithRelease(x86OVNImage, "quay.io/openshift-release-dev/ocp-release:4.19.0-ec.5-multi")

				fakeClient = fake.NewClientBuilder().
					WithScheme(scheme).
					WithObjects(prereqs...).
					WithStatusSubresource(prereqs[0]).
					Build()

				reader := &fakeReleaseImageReader{image: arm64OVNImage}
				manager = dpuservicetemplate.NewDPUServiceTemplateManager(fakeClient, fakeClient, reader, testOperatorNamespace)

				err := manager.EnsureTemplates(ctx, targetNamespace, &common.OperatorConfig{})
				Expect(err).NotTo(HaveOccurred())

				// Release payload should never be consulted
				Expect(reader.callCount).To(Equal(0))

				// OVN template should use the x86 image directly (it's a manifest list)
				ovnTemplate := &dpuservicev1alpha1.DPUServiceTemplate{}
				err = fakeClient.Get(ctx, types.NamespacedName{
					Name:      "ovn",
					Namespace: targetNamespace,
				}, ovnTemplate)
				Expect(err).NotTo(HaveOccurred())

				var ovnValues map[string]any
				Expect(json.Unmarshal(ovnTemplate.Spec.HelmChart.Values.Raw, &ovnValues)).To(Succeed())
				dpuManifests := ovnValues["dpuManifests"].(map[string]any)
				image := dpuManifests["image"].(map[string]any)
				Expect(image["repository"]).To(Equal("quay.io/openshift-release-dev/ocp-v4.0-art-dev@sha256"))
				Expect(image["tag"]).To(Equal("aaa111"))
			})
		})

		Context("when DPFOperatorConfig is missing", func() {
			It("should return error", func() {
				fakeClient = fake.NewClientBuilder().
					WithScheme(scheme).
					WithObjects(
						newClusterVersion("quay.io/openshift-release-dev/ocp-release:4.19.0-ec.5-multi"),
						newPullSecret(),
						newOVNDaemonSet(x86OVNImage),
					).
					Build()

				reader := &fakeReleaseImageReader{image: arm64OVNImage}
				manager = dpuservicetemplate.NewDPUServiceTemplateManager(fakeClient, fakeClient, reader, testOperatorNamespace)

				err := manager.EnsureTemplates(ctx, targetNamespace, &common.OperatorConfig{})
				Expect(err).To(HaveOccurred())
			})
		})

		Context("when DPF version has no dedicated embedded row", func() {
			It("should use embedded default values", func() {
				dpfConfig := newDPFOperatorConfig("99.0.0-unknown")

				fakeClient = fake.NewClientBuilder().
					WithScheme(scheme).
					WithObjects(
						dpfConfig,
						newClusterVersion("quay.io/openshift-release-dev/ocp-release:4.19.0-ec.5-multi"),
						newPullSecret(),
						newOVNDaemonSet(x86OVNImage),
					).
					WithStatusSubresource(dpfConfig).
					Build()

				reader := &fakeReleaseImageReader{image: arm64OVNImage}
				manager = dpuservicetemplate.NewDPUServiceTemplateManager(fakeClient, fakeClient, reader, testOperatorNamespace)

				err := manager.EnsureTemplates(ctx, targetNamespace, &common.OperatorConfig{})
				Expect(err).NotTo(HaveOccurred())
			})
		})

		Context("when OVN DaemonSet is missing", func() {
			It("should return error", func() {
				dpfConfig := newDPFOperatorConfig("26.4.0-f314aa17")

				fakeClient = fake.NewClientBuilder().
					WithScheme(scheme).
					WithObjects(
						dpfConfig,
						newClusterVersion("quay.io/openshift-release-dev/ocp-release:4.19.0-ec.5-multi"),
						newPullSecret(),
					).
					WithStatusSubresource(dpfConfig).
					Build()

				reader := &fakeReleaseImageReader{image: arm64OVNImage}
				manager = dpuservicetemplate.NewDPUServiceTemplateManager(fakeClient, fakeClient, reader, testOperatorNamespace)

				err := manager.EnsureTemplates(ctx, targetNamespace, &common.OperatorConfig{})
				Expect(err).To(HaveOccurred())
			})
		})

		Context("when ReleaseImageReader returns an error", func() {
			It("should return error", func() {
				prereqs := allPrereqs(x86OVNImage)

				fakeClient = fake.NewClientBuilder().
					WithScheme(scheme).
					WithObjects(prereqs...).
					WithStatusSubresource(prereqs[0]).
					Build()

				reader := &fakeReleaseImageReader{
					err: fmt.Errorf("unable to pull release image"),
				}
				manager = dpuservicetemplate.NewDPUServiceTemplateManager(fakeClient, fakeClient, reader, testOperatorNamespace)

				err := manager.EnsureTemplates(ctx, targetNamespace, &common.OperatorConfig{})
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("resolving OVN kubernetes image"))
			})
		})

		Context("when a managed DPUServiceTemplate is being deleted", func() {
			It("should not recreate or update the terminating template", func() {
				now := metav1.Now()
				deletingTemplate := &dpuservicev1alpha1.DPUServiceTemplate{
					ObjectMeta: metav1.ObjectMeta{
						Name:              "ovn",
						Namespace:         targetNamespace,
						Labels:            map[string]string{"dpfhcpprovisioner.dpu.hcp.io/managed": "true"},
						DeletionTimestamp: &now,
						Finalizers:        []string{dpuservicev1alpha1.DPUServiceTemplateFinalizer},
					},
					Spec: dpuservicev1alpha1.DPUServiceTemplateSpec{
						DeploymentServiceName: "ovn",
						HelmChart: dpuservicev1alpha1.HelmChart{
							Source: dpuservicev1alpha1.ApplicationSource{RepoURL: "https://stale", Version: "stale"},
						},
					},
				}

				prereqs := allPrereqs(x86OVNImage)
				objects := append(prereqs, deletingTemplate)

				fakeClient = fake.NewClientBuilder().
					WithScheme(scheme).
					WithObjects(objects...).
					WithStatusSubresource(prereqs[0]).
					Build()

				reader := &fakeReleaseImageReader{image: arm64OVNImage}
				manager = dpuservicetemplate.NewDPUServiceTemplateManager(fakeClient, fakeClient, reader, testOperatorNamespace)

				err := manager.EnsureTemplates(ctx, targetNamespace, &common.OperatorConfig{})
				Expect(err).NotTo(HaveOccurred())

				ovnTemplate := &dpuservicev1alpha1.DPUServiceTemplate{}
				err = fakeClient.Get(ctx, types.NamespacedName{
					Name:      "ovn",
					Namespace: targetNamespace,
				}, ovnTemplate)
				Expect(err).NotTo(HaveOccurred())
				Expect(ovnTemplate.DeletionTimestamp).NotTo(BeNil())
				Expect(ovnTemplate.Spec.HelmChart.Source.Version).To(Equal("stale"))
			})
		})

		Context("when a managed DPUServiceTemplate is stuck on the DPUDeployment finalizer", func() {
			newStuckTemplate := func(finalizers ...string) *dpuservicev1alpha1.DPUServiceTemplate {
				now := metav1.Now()
				return &dpuservicev1alpha1.DPUServiceTemplate{
					ObjectMeta: metav1.ObjectMeta{
						Name:              "ovn",
						Namespace:         targetNamespace,
						Labels:            map[string]string{"dpfhcpprovisioner.dpu.hcp.io/managed": "true"},
						DeletionTimestamp: &now,
						Finalizers:        finalizers,
					},
					Spec: dpuservicev1alpha1.DPUServiceTemplateSpec{
						DeploymentServiceName: "ovn",
						HelmChart: dpuservicev1alpha1.HelmChart{
							Source: dpuservicev1alpha1.ApplicationSource{RepoURL: "https://stale", Version: "stale"},
						},
					},
				}
			}

			buildManager := func(tmpl *dpuservicev1alpha1.DPUServiceTemplate) {
				prereqs := allPrereqs(x86OVNImage)
				fakeClient = fake.NewClientBuilder().
					WithScheme(scheme).
					WithObjects(append(prereqs, tmpl)...).
					WithStatusSubresource(prereqs[0]).
					Build()
				reader := &fakeReleaseImageReader{image: arm64OVNImage}
				manager = dpuservicetemplate.NewDPUServiceTemplateManager(fakeClient, fakeClient, reader, testOperatorNamespace)
			}

			It("should drop the finalizer and recreate the template on the next reconcile", func() {
				buildManager(newStuckTemplate(dpuservicev1alpha1.DPUDeploymentFinalizer))
				key := types.NamespacedName{Name: "ovn", Namespace: targetNamespace}

				Expect(manager.EnsureTemplates(ctx, targetNamespace, &common.OperatorConfig{})).To(Succeed())
				err := fakeClient.Get(ctx, key, &dpuservicev1alpha1.DPUServiceTemplate{})
				Expect(apierrors.IsNotFound(err)).To(BeTrue(), "template should be gone once the finalizer is dropped")

				Expect(manager.EnsureTemplates(ctx, targetNamespace, &common.OperatorConfig{})).To(Succeed())
				ovnTemplate := &dpuservicev1alpha1.DPUServiceTemplate{}
				Expect(fakeClient.Get(ctx, key, ovnTemplate)).To(Succeed())
				Expect(ovnTemplate.DeletionTimestamp).To(BeNil())
				Expect(ovnTemplate.Spec.HelmChart.Source.Version).NotTo(Equal("stale"))
			})

			It("should leave other finalizers alone", func() {
				buildManager(newStuckTemplate(dpuservicev1alpha1.DPUDeploymentFinalizer, dpuservicev1alpha1.DPUServiceTemplateFinalizer))

				Expect(manager.EnsureTemplates(ctx, targetNamespace, &common.OperatorConfig{})).To(Succeed())
				ovnTemplate := &dpuservicev1alpha1.DPUServiceTemplate{}
				Expect(fakeClient.Get(ctx, types.NamespacedName{Name: "ovn", Namespace: targetNamespace}, ovnTemplate)).To(Succeed())
				Expect(ovnTemplate.Finalizers).To(ConsistOf(dpuservicev1alpha1.DPUServiceTemplateFinalizer))
				Expect(ovnTemplate.Spec.HelmChart.Source.Version).To(Equal("stale"))
			})

			It("should not touch an unmanaged template", func() {
				tmpl := newStuckTemplate(dpuservicev1alpha1.DPUDeploymentFinalizer)
				tmpl.Labels = nil
				buildManager(tmpl)

				Expect(manager.EnsureTemplates(ctx, targetNamespace, &common.OperatorConfig{})).To(Succeed())
				ovnTemplate := &dpuservicev1alpha1.DPUServiceTemplate{}
				Expect(fakeClient.Get(ctx, types.NamespacedName{Name: "ovn", Namespace: targetNamespace}, ovnTemplate)).To(Succeed())
				Expect(ovnTemplate.Finalizers).To(ConsistOf(dpuservicev1alpha1.DPUDeploymentFinalizer))
			})
		})

		Context("when a DPUServiceTemplate already exists with different spec", func() {
			It("should update it to the desired state", func() {
				existingTemplate := &dpuservicev1alpha1.DPUServiceTemplate{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "ovn",
						Namespace: targetNamespace,
						Labels:    map[string]string{"dpfhcpprovisioner.dpu.hcp.io/managed": "true"},
					},
					Spec: dpuservicev1alpha1.DPUServiceTemplateSpec{
						DeploymentServiceName: "ovn",
						HelmChart: dpuservicev1alpha1.HelmChart{
							Source: dpuservicev1alpha1.ApplicationSource{
								RepoURL: "oci://example.com",
								Version: "1.0.0",
							},
						},
					},
				}

				prereqs := allPrereqs(x86OVNImage)
				objects := append(prereqs, existingTemplate)

				fakeClient = fake.NewClientBuilder().
					WithScheme(scheme).
					WithObjects(objects...).
					WithStatusSubresource(prereqs[0]).
					Build()

				reader := &fakeReleaseImageReader{image: arm64OVNImage}
				manager = dpuservicetemplate.NewDPUServiceTemplateManager(fakeClient, fakeClient, reader, testOperatorNamespace)

				err := manager.EnsureTemplates(ctx, targetNamespace, &common.OperatorConfig{})
				Expect(err).NotTo(HaveOccurred())

				ovnTemplate := &dpuservicev1alpha1.DPUServiceTemplate{}
				err = fakeClient.Get(ctx, types.NamespacedName{
					Name:      "ovn",
					Namespace: targetNamespace,
				}, ovnTemplate)
				Expect(err).NotTo(HaveOccurred())
				Expect(ovnTemplate.Spec.HelmChart.Source.RepoURL).To(Equal("oci://ghcr.io/mellanox/charts"))
			})
		})
	})

	Describe("DeleteTemplates", func() {
		Context("when all three templates exist", func() {
			It("should delete all of them", func() {
				managedLabels := map[string]string{"dpfhcpprovisioner.dpu.hcp.io/managed": "true"}
				templates := []client.Object{
					&dpuservicev1alpha1.DPUServiceTemplate{
						ObjectMeta: metav1.ObjectMeta{
							Name:      "ovn",
							Namespace: targetNamespace,
							Labels:    managedLabels,
						},
						Spec: dpuservicev1alpha1.DPUServiceTemplateSpec{
							DeploymentServiceName: "ovn",
							HelmChart: dpuservicev1alpha1.HelmChart{
								Source: dpuservicev1alpha1.ApplicationSource{RepoURL: "oci://x", Version: "1"},
							},
						},
					},
					&dpuservicev1alpha1.DPUServiceTemplate{
						ObjectMeta: metav1.ObjectMeta{
							Name:      "doca-telemetry-service",
							Namespace: targetNamespace,
							Labels:    managedLabels,
						},
						Spec: dpuservicev1alpha1.DPUServiceTemplateSpec{
							DeploymentServiceName: "doca-telemetry-service",
							HelmChart: dpuservicev1alpha1.HelmChart{
								Source: dpuservicev1alpha1.ApplicationSource{RepoURL: "https://x", Version: "1"},
							},
						},
					},
					&dpuservicev1alpha1.DPUServiceTemplate{
						ObjectMeta: metav1.ObjectMeta{
							Name:      "hbn",
							Namespace: targetNamespace,
							Labels:    managedLabels,
						},
						Spec: dpuservicev1alpha1.DPUServiceTemplateSpec{
							DeploymentServiceName: "hbn",
							HelmChart: dpuservicev1alpha1.HelmChart{
								Source: dpuservicev1alpha1.ApplicationSource{RepoURL: "https://x", Version: "1"},
							},
						},
					},
				}

				fakeClient = fake.NewClientBuilder().
					WithScheme(scheme).
					WithObjects(templates...).
					Build()

				reader := &fakeReleaseImageReader{image: arm64OVNImage}
				manager = dpuservicetemplate.NewDPUServiceTemplateManager(fakeClient, fakeClient, reader, testOperatorNamespace)

				err := manager.DeleteTemplates(ctx, targetNamespace)
				Expect(err).NotTo(HaveOccurred())

				for _, name := range []string{"ovn", "doca-telemetry-service", "hbn"} {
					template := &dpuservicev1alpha1.DPUServiceTemplate{}
					err := fakeClient.Get(ctx, types.NamespacedName{
						Name:      name,
						Namespace: targetNamespace,
					}, template)
					Expect(apierrors.IsNotFound(err)).To(BeTrue(), "expected template %s to be deleted", name)
				}
			})
		})

		Context("when no templates exist", func() {
			It("should succeed immediately (idempotent)", func() {
				fakeClient = fake.NewClientBuilder().
					WithScheme(scheme).
					Build()

				reader := &fakeReleaseImageReader{image: arm64OVNImage}
				manager = dpuservicetemplate.NewDPUServiceTemplateManager(fakeClient, fakeClient, reader, testOperatorNamespace)

				err := manager.DeleteTemplates(ctx, targetNamespace)
				Expect(err).NotTo(HaveOccurred())
			})
		})
	})

	Describe("OVNDaemonsetVersionForOCP", func() {
		DescribeTable("should return the correct daemonset version",
			func(ocpVersion, expected string) {
				Expect(dpuservicetemplate.OVNKDaemonsetVersionForOCP(ocpVersion)).To(Equal(expected))
			},
			Entry("old OCP", "4.18.0", "1.3.0"),
			Entry("4.21.x", "4.21.15", "1.3.0"),
			Entry("just before 4.22.0", "4.21.99", "1.3.0"),
			Entry("4.22.0", "4.22.0", "1.2.0"),
			Entry("4.22.1 boundary", "4.22.1", "1.3.0"),
			Entry("4.22.z after", "4.22.5", "1.3.0"),
			Entry("future 4.23", "4.23.0", "1.3.0"),
			Entry("pre-release", "4.22.1-rc.1", "1.3.0"),
			Entry("garbage", "not-a-version", "1.3.0"),
		)
	})

	Describe("GetDefaultsForVersion", func() {
		It("should return defaults for supported version 26.4", func() {
			defaults, err := dpfdefaults.TemplateValues(context.Background(), "26.4")
			Expect(err).NotTo(HaveOccurred())
			Expect(defaults.OVN.ChartVersion).To(Equal("v26.4.1-ocp-release-v4.22"))
			Expect(defaults.DTS.ChartVersion).To(Equal("1.25.5"))
			Expect(defaults.HBN.ChartVersion).To(Equal("3.4.0"))
			Expect(defaults.HBN.ImageTag).To(Equal("3.4.0-doca3.4.0"))
		})

		It("should return embedded default for unknown DPF minors", func() {
			defaults264, err := dpfdefaults.TemplateValues(context.Background(), "26.4")
			Expect(err).NotTo(HaveOccurred())
			defaults, err := dpfdefaults.TemplateValues(context.Background(), "26.12")
			Expect(err).NotTo(HaveOccurred())
			Expect(*defaults).To(Equal(*defaults264))
		})
	})

})

var _ = Describe("DPUServiceTemplate Reconciler", func() {
	var (
		ctx        context.Context
		fakeClient client.Client
		scheme     *runtime.Scheme
		reconciler *dpuservicetemplate.DPUServiceTemplateReconciler
	)

	const (
		targetNamespace = "dpf-operator-system"
		x86OVNImage     = "quay.io/openshift-release-dev/ocp-v4.0-art-dev@sha256:aaa111"
		arm64OVNImage   = "quay.io/openshift-release-dev/ocp-v4.0-art-dev@sha256:bbb222"
		deploymentName  = "hcp-dpu-deployment"
	)

	BeforeEach(func() {
		ctx = context.TODO()
		scheme = newTestScheme()
	})

	setupReconciler := func(objects ...client.Object) {
		fakeClient = fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(objects...).
			Build()
		reconciler = &dpuservicetemplate.DPUServiceTemplateReconciler{
			Client: fakeClient,
			Scheme: scheme,
			Manager: dpuservicetemplate.NewDPUServiceTemplateManager(
				fakeClient, fakeClient, &fakeReleaseImageReader{image: arm64OVNImage}, testOperatorNamespace,
			),
		}
	}

	It("should delete DPUServiceTemplates when the targeting DPUDeployment is being deleted", func() {
		setupReconciler(
			newOperatorConfigCR(),
			newTestDPUCluster(targetNamespace),
			newTestProvisioner("test-provisioner", targetNamespace),
			newDeletingDPUDeployment(deploymentName, targetNamespace),
			newManagedTemplate("ovn", targetNamespace),
		)

		_, err := reconciler.Reconcile(ctx, ctrl.Request{
			NamespacedName: types.NamespacedName{Name: targetNamespace},
		})
		Expect(err).NotTo(HaveOccurred())

		ovnTemplate := &dpuservicev1alpha1.DPUServiceTemplate{}
		err = fakeClient.Get(ctx, types.NamespacedName{
			Name:      "ovn",
			Namespace: targetNamespace,
		}, ovnTemplate)
		Expect(apierrors.IsNotFound(err)).To(BeTrue())
	})

	It("should create DPUServiceTemplates when the a DPUDeployment targets the DPUCluster", func() {
		prereqs := allPrereqs(x86OVNImage)
		objects := append(prereqs,
			newOperatorConfigCR(),
			newTestDPUCluster(targetNamespace),
			newTestProvisioner("test-provisioner", targetNamespace),
			newTestDPUDeployment(deploymentName, targetNamespace),
		)
		fakeClient = fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(objects...).
			WithStatusSubresource(prereqs[0]).
			Build()
		reconciler = &dpuservicetemplate.DPUServiceTemplateReconciler{
			Client: fakeClient,
			Scheme: scheme,
			Manager: dpuservicetemplate.NewDPUServiceTemplateManager(
				fakeClient, fakeClient, &fakeReleaseImageReader{image: arm64OVNImage}, testOperatorNamespace,
			),
		}

		_, err := reconciler.Reconcile(ctx, ctrl.Request{
			NamespacedName: types.NamespacedName{Name: targetNamespace},
		})
		Expect(err).NotTo(HaveOccurred())

		ovnTemplate := &dpuservicev1alpha1.DPUServiceTemplate{}
		err = fakeClient.Get(ctx, types.NamespacedName{
			Name:      "ovn",
			Namespace: targetNamespace,
		}, ovnTemplate)
		Expect(err).NotTo(HaveOccurred())
	})

	It("should delete DPUServiceTemplates when the no DPUDeployment exists", func() {
		setupReconciler(
			newOperatorConfigCR(),
			newTestDPUCluster(targetNamespace),
			newTestProvisioner("test-provisioner", targetNamespace),
			newManagedTemplate("ovn", targetNamespace),
		)

		_, err := reconciler.Reconcile(ctx, ctrl.Request{
			NamespacedName: types.NamespacedName{Name: targetNamespace},
		})
		Expect(err).NotTo(HaveOccurred())

		ovnTemplate := &dpuservicev1alpha1.DPUServiceTemplate{}
		err = fakeClient.Get(ctx, types.NamespacedName{
			Name:      "ovn",
			Namespace: targetNamespace,
		}, ovnTemplate)
		Expect(apierrors.IsNotFound(err)).To(BeTrue())
	})

	It("should delete DPUServiceTemplates when no provisioner remains", func() {
		setupReconciler(
			newOperatorConfigCR(),
			newTestDPUCluster(targetNamespace),
			newManagedTemplate("ovn", targetNamespace),
		)

		_, err := reconciler.Reconcile(ctx, ctrl.Request{
			NamespacedName: types.NamespacedName{Name: targetNamespace},
		})
		Expect(err).NotTo(HaveOccurred())

		ovnTemplate := &dpuservicev1alpha1.DPUServiceTemplate{}
		err = fakeClient.Get(ctx, types.NamespacedName{
			Name:      "ovn",
			Namespace: targetNamespace,
		}, ovnTemplate)
		Expect(apierrors.IsNotFound(err)).To(BeTrue())
	})

	It("should still create DPUServiceTemplates when another DPUDeployment remains active", func() {
		prereqs := allPrereqs(x86OVNImage)
		objects := append(prereqs,
			newOperatorConfigCR(),
			newTestDPUCluster(targetNamespace),
			newTestProvisioner("deleting-provisioner", targetNamespace),
			newDeletingDPUDeployment("deleting-dd", targetNamespace),
			newTestProvisioner("active-provisioner", targetNamespace),
			newTestDPUDeployment("active-dd", targetNamespace),
		)
		fakeClient = fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(objects...).
			WithStatusSubresource(prereqs[0]).
			Build()
		reconciler = &dpuservicetemplate.DPUServiceTemplateReconciler{
			Client: fakeClient,
			Scheme: scheme,
			Manager: dpuservicetemplate.NewDPUServiceTemplateManager(
				fakeClient, fakeClient, &fakeReleaseImageReader{image: arm64OVNImage}, testOperatorNamespace,
			),
		}

		_, err := reconciler.Reconcile(ctx, ctrl.Request{
			NamespacedName: types.NamespacedName{Name: targetNamespace},
		})
		Expect(err).NotTo(HaveOccurred())

		ovnTemplate := &dpuservicev1alpha1.DPUServiceTemplate{}
		err = fakeClient.Get(ctx, types.NamespacedName{
			Name:      "ovn",
			Namespace: targetNamespace,
		}, ovnTemplate)
		Expect(err).NotTo(HaveOccurred())
	})

	It("should delete DPUServiceTemplates when no DPUDeployment targets the DPUCluster", func() {
		dd := newTestDPUDeployment(deploymentName, targetNamespace)
		dd.Spec.DPUs.DPUSets = []dpuservicev1alpha1.DPUSet{{NameSuffix: "a", DPUClusterSelector: map[string]string{"env": "dev"}}}
		setupReconciler(
			newOperatorConfigCR(),
			newTestDPUCluster(targetNamespace),
			newTestProvisioner("test-provisioner", targetNamespace),
			dd,
			newManagedTemplate("ovn", targetNamespace),
		)

		_, err := reconciler.Reconcile(ctx, ctrl.Request{
			NamespacedName: types.NamespacedName{Name: targetNamespace},
		})
		Expect(err).NotTo(HaveOccurred())

		err = fakeClient.Get(ctx, types.NamespacedName{Name: "ovn", Namespace: targetNamespace}, &dpuservicev1alpha1.DPUServiceTemplate{})
		Expect(apierrors.IsNotFound(err)).To(BeTrue())
	})
})
