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

package assisteddiscovery

import (
	"context"
	"fmt"
	"strings"

	admissionv1 "k8s.io/api/admissionregistration/v1"
	authv1 "k8s.io/api/authentication/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

const policyName = "dpf-hcp-provisioner-assisted-discovery"

// EnsureLabelOwnership installs the policy before the controller can release discovery.
func EnsureLabelOwnership(ctx context.Context, c client.Client) error {
	review := &authv1.SelfSubjectReview{}
	if err := c.Create(ctx, review); err != nil {
		return fmt.Errorf("discover the operator service account: %w", err)
	}
	username := review.Status.UserInfo.Username
	if !strings.HasPrefix(username, "system:serviceaccount:") {
		return fmt.Errorf("operator identity %q is not a service account", username)
	}
	spec := labelOwnershipPolicy(username)
	policy := &admissionv1.ValidatingAdmissionPolicy{ObjectMeta: metav1.ObjectMeta{Name: policyName}}
	if _, err := controllerutil.CreateOrUpdate(ctx, c, policy, func() error {
		policy.Spec = spec
		return nil
	}); err != nil {
		return fmt.Errorf("ensure Assisted discovery admission policy: %w", err)
	}

	binding := &admissionv1.ValidatingAdmissionPolicyBinding{ObjectMeta: metav1.ObjectMeta{Name: policyName}}
	if _, err := controllerutil.CreateOrUpdate(ctx, c, binding, func() error {
		binding.Spec = admissionv1.ValidatingAdmissionPolicyBindingSpec{
			PolicyName:        policyName,
			ValidationActions: []admissionv1.ValidationAction{admissionv1.Deny},
		}
		return nil
	}); err != nil {
		return fmt.Errorf("ensure Assisted discovery admission policy binding: %w", err)
	}
	return nil
}

func labelOwnershipPolicy(username string) admissionv1.ValidatingAdmissionPolicySpec {
	return admissionv1.ValidatingAdmissionPolicySpec{
		FailurePolicy: ptr.To(admissionv1.Fail),
		MatchConstraints: &admissionv1.MatchResources{
			ResourceRules: []admissionv1.NamedRuleWithOperations{{
				RuleWithOperations: admissionv1.RuleWithOperations{
					Operations: []admissionv1.OperationType{admissionv1.Create, admissionv1.Update},
					Rule: admissionv1.Rule{
						APIGroups:   []string{bmhGVK.Group},
						APIVersions: []string{bmhGVK.Version},
						Resources:   []string{"baremetalhosts"},
					},
				},
			}},
		},
		Variables: []admissionv1.Variable{
			{Name: "target", Expression: metadataValue("object", "annotations", infraEnvAnnotation)},
			{Name: "oldTarget", Expression: metadataValue("oldObject", "annotations", infraEnvAnnotation)},
			{Name: "node", Expression: metadataValue("object", "annotations", dpuNodeAnnotation)},
			{Name: "oldNode", Expression: metadataValue("oldObject", "annotations", dpuNodeAnnotation)},
			{Name: "label", Expression: metadataValue("object", "labels", infraEnvLabel)},
			{Name: "oldLabel", Expression: metadataValue("oldObject", "labels", infraEnvLabel)},
			{Name: "released", Expression: metadataValue("object", "annotations", releasedAnnotation)},
			{Name: "oldReleased", Expression: metadataValue("oldObject", "annotations", releasedAnnotation)},
			{Name: "managed", Expression: "variables.target != null || variables.oldTarget != null || variables.released != null || variables.oldReleased != null"},
			{Name: "isController", Expression: fmt.Sprintf("request.userInfo.username == %q", username)},
		},
		Validations: []admissionv1.Validation{
			{
				Expression: "variables.oldTarget != null || variables.target == null || variables.label == null",
				Message:    "enroll an unlabeled BareMetalHost so the operator can release Assisted discovery",
			},
			{
				Expression: `!variables.managed ||
					(variables.label == variables.oldLabel && variables.released == variables.oldReleased) ||
					(variables.isController && variables.oldLabel == null && variables.oldReleased == null &&
						variables.target != null && variables.oldTarget == variables.target &&
						variables.node == variables.oldNode && variables.label == variables.target && variables.released == variables.target)`,
				Message: "the provisioner owns the InfraEnv label and release marker for enrolled BareMetalHosts",
			},
			{
				Expression: "variables.oldReleased == null || (variables.target == variables.oldTarget && variables.node == variables.oldNode)",
				Message:    "the InfraEnv and DPUNode annotations are fixed after Assisted discovery has been released",
			},
		},
	}
}

func metadataValue(object, field, key string) string {
	values := object + ".metadata." + field
	return fmt.Sprintf("%s != null && has(%s) && %q in %s ? %s[%q] : null", object, values, key, values, values, key)
}
