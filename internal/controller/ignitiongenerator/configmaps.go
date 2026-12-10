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

package ignitiongenerator

import (
	"context"
	"fmt"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"

	provisioningv1alpha1 "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/api/v1alpha1"
	operatorcommon "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/common"
)

// bfcfgPair is a BFB + DPUFlavor pair. Both live in the DPUDeployment namespace.
type bfcfgPair struct {
	BFB       string
	Flavor    string
	Namespace string
}

// ConfigMapName returns the ConfigMap name for a DPUCluster, DPUFlavor and BFB:
// bfcfg.<dpuCluster>.<dpuFlavor>.<bfb>. Empty parts are dropped and long names
// are trimmed (see trimParts).
func ConfigMapName(dpuClusterName, flavorName, bfbName string) string {
	parts := make([]string, 0, 3)
	for _, p := range []string{dpuClusterName, flavorName, bfbName} {
		if p != "" {
			parts = append(parts, p)
		}
	}
	budget := validation.DNS1123SubdomainMaxLength - len(configMapNamePrefix) - len(parts)
	return configMapNamePrefix + "." + strings.Join(trimParts(parts, budget), ".")
}

// trimParts shortens parts to fit budget using max-min fair share: short parts
// keep their full length, long parts split what is left and are cut from the end.
func trimParts(parts []string, budget int) []string {
	total := 0
	for _, p := range parts {
		total += len(p)
	}
	if total <= budget {
		return parts
	}

	order := make([]int, len(parts))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool { return len(parts[order[a]]) < len(parts[order[b]]) })

	out := make([]string, len(parts))
	remaining := budget
	for n, idx := range order {
		share := remaining / (len(parts) - n)
		p := parts[idx]
		if len(p) > share {
			p = strings.TrimRight(p[:share], "-.")
		}
		out[idx] = p
		remaining -= len(p)
	}
	return out
}

// OwnershipLabels returns the labels that mark a ConfigMap as made by this CR.
func OwnershipLabels(cr *provisioningv1alpha1.DPFHCPProvisioner) map[string]string {
	return map[string]string{
		BfcfgTemplateLabel:                             "true",
		operatorcommon.LabelDPFHCPProvisionerName:      cr.Name,
		operatorcommon.LabelDPFHCPProvisionerNamespace: cr.Namespace,
	}
}

// ListOwnedConfigMaps returns the ignition ConfigMaps this CR made in namespace
// (metav1.NamespaceAll for every namespace).
func ListOwnedConfigMaps(ctx context.Context, c client.Client, cr *provisioningv1alpha1.DPFHCPProvisioner, namespace string) ([]corev1.ConfigMap, error) {
	list := &corev1.ConfigMapList{}
	if err := c.List(ctx, list, client.InNamespace(namespace), client.MatchingLabels(OwnershipLabels(cr))); err != nil {
		return nil, fmt.Errorf("failed to list ignition ConfigMaps in %s: %w", namespace, err)
	}
	return list.Items, nil
}

// DeleteOwnedConfigMaps deletes every ignition ConfigMap this CR made, in any
// namespace, so it works without a DPFOperatorConfig. Returns how many were deleted.
func DeleteOwnedConfigMaps(ctx context.Context, c client.Client, cr *provisioningv1alpha1.DPFHCPProvisioner) (int, error) {
	cms, err := ListOwnedConfigMaps(ctx, c, cr, metav1.NamespaceAll)
	if err != nil {
		return 0, err
	}
	deleted := 0
	for i := range cms {
		if err := c.Delete(ctx, &cms[i]); client.IgnoreNotFound(err) != nil {
			return deleted, fmt.Errorf("failed to delete ignition ConfigMap %s/%s: %w", cms[i].Namespace, cms[i].Name, err)
		}
		deleted++
	}
	return deleted, nil
}

// templateAnnotations returns the six annotations DPF matches on for a pair.
func templateAnnotations(cr *provisioningv1alpha1.DPFHCPProvisioner, pair bfcfgPair) map[string]string {
	return map[string]string{
		BfcfgTemplateClusterNameAnnotation:        cr.Spec.DPUClusterRef.Name,
		BfcfgTemplateClusterNamespaceAnnotation:   cr.Spec.DPUClusterRef.Namespace,
		BfcfgTemplateBFBNameAnnotation:            pair.BFB,
		BfcfgTemplateBFBNamespaceAnnotation:       pair.Namespace,
		BfcfgTemplateDPUFlavorNameAnnotation:      pair.Flavor,
		BfcfgTemplateDPUFlavorNamespaceAnnotation: pair.Namespace,
	}
}

// checkCollision returns an error if existing can't be overwritten for pair:
// it belongs to someone else, or it was made for a different pair.
func checkCollision(cr *provisioningv1alpha1.DPFHCPProvisioner, existing *corev1.ConfigMap, pair bfcfgPair) error {
	if !operatorcommon.IsOwnedByProvisioner(existing.Labels, cr.Name, cr.Namespace) {
		return fmt.Errorf("ConfigMap %s/%s already exists and is not owned by this DPFHCPProvisioner", existing.Namespace, existing.Name)
	}
	for k, v := range templateAnnotations(cr, pair) {
		if existing.Annotations[k] != v {
			return fmt.Errorf("ConfigMap %s/%s already exists for a different BFB/DPUFlavor pair (%s=%q)", existing.Namespace, existing.Name, k, existing.Annotations[k])
		}
	}
	return nil
}
