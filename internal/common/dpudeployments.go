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

package common

import (
	"context"
	"fmt"

	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	dpuservicev1alpha1 "github.com/nvidia/doca-platform/api/dpuservice/v1alpha1"
	dpuprovisioningv1alpha1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	provisioningv1alpha1 "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/api/v1alpha1"
)

// DPUDeploymentTargetsCluster reports whether a DPUDeployment's DPUs or
// DPUService* objects can land on a DPUCluster with these labels. Like DPF, no
// dpuSets or a dpuSet without dpuClusterSelector means any cluster.
//
// DPF uses each dpuSet's selector for DPUs and one aggregated selector for
// DPUService* objects. Either can match without the other, so we check both.
func DPUDeploymentTargetsCluster(d *dpuservicev1alpha1.DPUDeployment, clusterLabels map[string]string) bool {
	if len(d.Spec.DPUs.DPUSets) == 0 {
		return true
	}
	for _, s := range d.Spec.DPUs.DPUSets {
		if labels.SelectorFromSet(s.DPUClusterSelector).Matches(labels.Set(clusterLabels)) {
			return true
		}
	}
	return aggregatedSelectorMatches(d.Spec.DPUs.DPUSets, clusterLabels)
}

// aggregatedSelectorMatches mirrors DPF's getAggregatedDPUClusterSelector: the
// cluster needs every key used by any dpuSet, with a value from any of them.
// Every dpuSet must have a non-empty selector.
func aggregatedSelectorMatches(dpuSets []dpuservicev1alpha1.DPUSet, clusterLabels map[string]string) bool {
	matched := map[string]bool{}
	for _, s := range dpuSets {
		for key, want := range s.DPUClusterSelector {
			got, ok := clusterLabels[key]
			matched[key] = matched[key] || (ok && got == want)
		}
	}
	for _, ok := range matched {
		if !ok {
			return false
		}
	}
	return true
}

// DiscoverDPUDeployments returns the DPUDeployments that target the CR's
// DPUCluster, skipping deleting ones. Only the DPUCluster's namespace is
// searched: we create the DPUServiceTemplates there, and DPF looks them up in
// the DPUDeployment's own namespace.
func DiscoverDPUDeployments(ctx context.Context, c client.Client, cr *provisioningv1alpha1.DPFHCPProvisioner) ([]dpuservicev1alpha1.DPUDeployment, error) {
	dpuCluster := &dpuprovisioningv1alpha1.DPUCluster{}
	key := types.NamespacedName{Name: cr.Spec.DPUClusterRef.Name, Namespace: cr.Spec.DPUClusterRef.Namespace}
	if err := c.Get(ctx, key, dpuCluster); err != nil {
		return nil, fmt.Errorf("failed to get DPUCluster %s: %w", key, err)
	}

	list := &dpuservicev1alpha1.DPUDeploymentList{}
	if err := c.List(ctx, list, client.InNamespace(key.Namespace)); err != nil {
		return nil, fmt.Errorf("failed to list DPUDeployments: %w", err)
	}

	var out []dpuservicev1alpha1.DPUDeployment
	for i := range list.Items {
		d := &list.Items[i]
		if !d.DeletionTimestamp.IsZero() {
			continue
		}
		if DPUDeploymentTargetsCluster(d, dpuCluster.Labels) {
			out = append(out, *d)
		}
	}
	return out, nil
}
