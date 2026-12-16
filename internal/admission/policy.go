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

// Package admission installs the operator's ValidatingAdmissionPolicy.
package admission

import (
	"context"
	"fmt"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	provisioningv1alpha1 "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/api/v1alpha1"
)

// PolicyName is the name of both the policy and its binding.
const PolicyName = "dpf-hcp-provisioner-dpucluster-access"

// The operator writes to the referenced DPUCluster on the requester's behalf,
// so the requester must already be allowed to update it. Metadata-only updates
// (finalizers, labels) are exempt.
const dpuClusterAccessExpression = `(request.operation == 'UPDATE' && object.spec == oldObject.spec) ||
authorizer.group('provisioning.dpu.nvidia.com').resource('dpuclusters')
  .namespace(object.spec.dpuClusterRef.namespace)
  .name(object.spec.dpuClusterRef.name)
  .check('update').allowed()`

const dpuClusterAccessMessage = `'creating or changing a DPFHCPProvisioner requires permission to update DPUCluster ' +
object.spec.dpuClusterRef.namespace + '/' + object.spec.dpuClusterRef.name`

// +kubebuilder:rbac:groups=admissionregistration.k8s.io,resources=validatingadmissionpolicies;validatingadmissionpolicybindings,verbs=get;create;update

// Ensure creates or updates the policy and its binding.
func Ensure(ctx context.Context, c client.Client) error {
	policy := &admissionregistrationv1.ValidatingAdmissionPolicy{ObjectMeta: metav1.ObjectMeta{Name: PolicyName}}
	if _, err := controllerutil.CreateOrUpdate(ctx, c, policy, func() error {
		policy.Spec = policySpec()
		return nil
	}); err != nil {
		return fmt.Errorf("ensuring ValidatingAdmissionPolicy %s: %w", PolicyName, err)
	}

	binding := &admissionregistrationv1.ValidatingAdmissionPolicyBinding{ObjectMeta: metav1.ObjectMeta{Name: PolicyName}}
	if _, err := controllerutil.CreateOrUpdate(ctx, c, binding, func() error {
		binding.Spec = admissionregistrationv1.ValidatingAdmissionPolicyBindingSpec{
			PolicyName:        PolicyName,
			ValidationActions: []admissionregistrationv1.ValidationAction{admissionregistrationv1.Deny},
		}
		return nil
	}); err != nil {
		return fmt.Errorf("ensuring ValidatingAdmissionPolicyBinding %s: %w", PolicyName, err)
	}
	return nil
}

func policySpec() admissionregistrationv1.ValidatingAdmissionPolicySpec {
	return admissionregistrationv1.ValidatingAdmissionPolicySpec{
		FailurePolicy: ptr.To(admissionregistrationv1.Fail),
		MatchConstraints: &admissionregistrationv1.MatchResources{
			ResourceRules: []admissionregistrationv1.NamedRuleWithOperations{{
				RuleWithOperations: admissionregistrationv1.RuleWithOperations{
					Operations: []admissionregistrationv1.OperationType{
						admissionregistrationv1.Create,
						admissionregistrationv1.Update,
					},
					Rule: admissionregistrationv1.Rule{
						APIGroups:   []string{provisioningv1alpha1.GroupVersion.Group},
						APIVersions: []string{"*"},
						Resources:   []string{"dpfhcpprovisioners"},
					},
				},
			}},
		},
		Validations: []admissionregistrationv1.Validation{{
			Expression:        dpuClusterAccessExpression,
			MessageExpression: dpuClusterAccessMessage,
			Reason:            ptr.To(metav1.StatusReasonForbidden),
		}},
	}
}
