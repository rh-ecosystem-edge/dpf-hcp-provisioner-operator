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

package admission_test

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	hyperv1 "github.com/openshift/hypershift/api/hypershift/v1beta1"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"

	provisioningv1alpha1 "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/api/v1alpha1"
	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/admission"
)

const (
	tenantNamespace     = "tenant"
	dpuClusterNamespace = "dpu-clusters"
	dpuClusterName      = "dpucluster"

	// Can manage DPFHCPProvisioners in the tenant namespace only.
	tenantUser = "tenant-user"
	// Can also update the referenced DPUCluster.
	platformUser = "platform-user"

	denialMessage = "requires permission to update DPUCluster"
)

var _ = Describe("DPUCluster access policy", Ordered, func() {
	var tenantClient, platformClient client.Client

	BeforeAll(func() {
		for _, ns := range []string{tenantNamespace, dpuClusterNamespace} {
			Expect(k8sClient.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}})).To(Succeed())
		}

		grant(tenantNamespace, "provisioner-editor", rbacv1.PolicyRule{
			APIGroups: []string{provisioningv1alpha1.GroupVersion.Group},
			Resources: []string{"dpfhcpprovisioners"},
			Verbs:     []string{"*"},
		}, tenantUser, platformUser)
		grant(dpuClusterNamespace, "dpucluster-updater", rbacv1.PolicyRule{
			APIGroups:     []string{"provisioning.dpu.nvidia.com"},
			Resources:     []string{"dpuclusters"},
			ResourceNames: []string{dpuClusterName},
			Verbs:         []string{"update"},
		}, platformUser)

		tenantClient = impersonate(tenantUser)
		platformClient = impersonate(platformUser)

		By("waiting for the policy to take effect")
		Eventually(func() error {
			return tenantClient.Create(ctx, newProvisioner("probe"), client.DryRunAll)
		}).Should(MatchError(ContainSubstring(denialMessage)))
	})

	It("rejects a create from a user who can't update the DPUCluster", func() {
		err := tenantClient.Create(ctx, newProvisioner("tenant-owned"))
		Expect(err).To(MatchError(ContainSubstring(denialMessage)))
	})

	It("allows a create from a user who can update the DPUCluster", func() {
		Expect(platformClient.Create(ctx, newProvisioner("platform-owned"))).To(Succeed())
	})

	It("rejects a spec change from a user who can't update the DPUCluster", func() {
		p := getProvisioner(tenantClient, "platform-owned")
		p.Spec.MachineOSURL = "https://attacker.example.com/os.img"
		Expect(tenantClient.Update(ctx, p)).To(MatchError(ContainSubstring(denialMessage)))
	})

	It("allows a metadata-only change from a user who can't update the DPUCluster", func() {
		p := getProvisioner(tenantClient, "platform-owned")
		p.Labels = map[string]string{"team": "tenant"}
		Expect(tenantClient.Update(ctx, p)).To(Succeed())
	})

	It("allows a spec change from a user who can update the DPUCluster", func() {
		p := getProvisioner(platformClient, "platform-owned")
		p.Spec.MachineOSURL = "https://mirror.example.com/os.img"
		Expect(platformClient.Update(ctx, p)).To(Succeed())
	})

	It("restores the policy if someone changes it", func() {
		policy := &admissionregistrationv1.ValidatingAdmissionPolicy{}
		Expect(k8sClient.Get(ctx, client.ObjectKey{Name: admission.PolicyName}, policy)).To(Succeed())
		want := policy.Spec.Validations
		policy.Spec.Validations = []admissionregistrationv1.Validation{{Expression: "true"}}
		Expect(k8sClient.Update(ctx, policy)).To(Succeed())

		Expect(admission.Ensure(ctx, k8sClient)).To(Succeed())

		Expect(k8sClient.Get(ctx, client.ObjectKey{Name: admission.PolicyName}, policy)).To(Succeed())
		Expect(policy.Spec.Validations).To(Equal(want))
	})
})

func grant(namespace, name string, rule rbacv1.PolicyRule, users ...string) {
	role := &rbacv1.Role{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		Rules:      []rbacv1.PolicyRule{rule},
	}
	Expect(k8sClient.Create(ctx, role)).To(Succeed())

	binding := &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "Role", Name: name},
	}
	for _, u := range users {
		binding.Subjects = append(binding.Subjects, rbacv1.Subject{APIGroup: rbacv1.GroupName, Kind: rbacv1.UserKind, Name: u})
	}
	Expect(k8sClient.Create(ctx, binding)).To(Succeed())
}

func impersonate(user string) client.Client {
	userCfg := rest.CopyConfig(cfg)
	userCfg.Impersonate = rest.ImpersonationConfig{UserName: user}
	c, err := client.New(userCfg, client.Options{Scheme: scheme})
	Expect(err).NotTo(HaveOccurred())
	return c
}

func getProvisioner(c client.Client, name string) *provisioningv1alpha1.DPFHCPProvisioner {
	p := &provisioningv1alpha1.DPFHCPProvisioner{}
	Expect(c.Get(ctx, client.ObjectKey{Namespace: tenantNamespace, Name: name}, p)).To(Succeed())
	return p
}

func newProvisioner(name string) *provisioningv1alpha1.DPFHCPProvisioner {
	return &provisioningv1alpha1.DPFHCPProvisioner{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: tenantNamespace},
		Spec: provisioningv1alpha1.DPFHCPProvisionerSpec{
			DPUClusterRef:                  provisioningv1alpha1.DPUClusterReference{Name: dpuClusterName, Namespace: dpuClusterNamespace},
			DPUDeploymentRef:               &provisioningv1alpha1.DPUDeploymentReference{Name: "dpudeployment", Namespace: dpuClusterNamespace},
			BaseDomain:                     "clusters.example.com",
			OCPReleaseImage:                "quay.io/openshift-release-dev/ocp-release:4.20.0-multi",
			PullSecretRef:                  corev1.LocalObjectReference{Name: "pull-secret"},
			SSHKeySecretRef:                corev1.LocalObjectReference{Name: "ssh-key"},
			ControlPlaneAvailabilityPolicy: hyperv1.SingleReplica,
		},
	}
}
