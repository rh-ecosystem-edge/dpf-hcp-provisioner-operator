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
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	dpuservicev1alpha1 "github.com/nvidia/doca-platform/api/dpuservice/v1alpha1"
	dpuprovisioningv1alpha1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	provisioningv1alpha1 "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/api/v1alpha1"
)

func dpuDeployment(name string, flavor, flavorTemplate *string, selectors ...map[string]string) *dpuservicev1alpha1.DPUDeployment {
	d := &dpuservicev1alpha1.DPUDeployment{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "dpf"},
		Spec: dpuservicev1alpha1.DPUDeploymentSpec{
			DPUs: dpuservicev1alpha1.DPUs{Flavor: flavor, FlavorTemplate: flavorTemplate},
		},
	}
	for _, s := range selectors {
		d.Spec.DPUs.DPUSets = append(d.Spec.DPUs.DPUSets, dpuservicev1alpha1.DPUSet{NameSuffix: name, DPUClusterSelector: s})
	}
	return d
}

func TestDPUDeploymentTargetsCluster(t *testing.T) {
	prod := map[string]string{"env": "prod", "zone": "a"}
	tests := []struct {
		name      string
		selectors []map[string]string
		want      bool
	}{
		{name: "no dpuSets", want: true},
		{name: "dpuSet without selector", selectors: []map[string]string{nil}, want: true},
		{name: "matching selector", selectors: []map[string]string{{"env": "prod"}}, want: true},
		{name: "non-matching selector", selectors: []map[string]string{{"env": "dev"}}, want: false},
		{name: "one of several dpuSets matches", selectors: []map[string]string{{"env": "dev"}, {"zone": "a"}}, want: true},
		{name: "only the aggregated selector matches", selectors: []map[string]string{{"env": "prod", "zone": "b"}, {"env": "dev", "zone": "a"}}, want: true},
		{name: "aggregated selector misses a value", selectors: []map[string]string{{"env": "prod", "zone": "b"}, {"env": "dev", "zone": "c"}}, want: false},
		{name: "aggregated selector misses a key", selectors: []map[string]string{{"env": "prod", "region": "west"}, {"env": "dev", "zone": "a"}}, want: false},
		{name: "selector needs every label", selectors: []map[string]string{{"env": "prod", "zone": "b"}}, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := dpuDeployment("d", ptr.To("f"), nil, tt.selectors...)
			if got := DPUDeploymentTargetsCluster(d, prod); got != tt.want {
				t.Errorf("DPUDeploymentTargetsCluster() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestDiscoverDPUDeployments(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = dpuservicev1alpha1.AddToScheme(scheme)
	_ = dpuprovisioningv1alpha1.AddToScheme(scheme)

	cluster := &dpuprovisioningv1alpha1.DPUCluster{ObjectMeta: metav1.ObjectMeta{
		Name: "doca", Namespace: "dpf", Labels: map[string]string{"env": "prod"},
	}}
	otherNamespace := dpuDeployment("other-namespace", ptr.To("f"), nil)
	otherNamespace.Namespace = "other"
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		cluster,
		dpuDeployment("no-selector", ptr.To("f"), nil),
		dpuDeployment("match", ptr.To("f"), nil, map[string]string{"env": "prod"}),
		dpuDeployment("no-match", ptr.To("f"), nil, map[string]string{"env": "dev"}),
		dpuDeployment("flavor-template", nil, ptr.To("tpl")),
		otherNamespace,
	).Build()
	cr := &provisioningv1alpha1.DPFHCPProvisioner{Spec: provisioningv1alpha1.DPFHCPProvisionerSpec{
		DPUClusterRef: provisioningv1alpha1.DPUClusterReference{Name: "doca", Namespace: "dpf"},
	}}

	got, err := DiscoverDPUDeployments(context.Background(), c, cr)
	if err != nil {
		t.Fatalf("DiscoverDPUDeployments() error = %v", err)
	}
	names := map[string]bool{}
	for _, d := range got {
		names[d.Name] = true
	}
	if len(names) != 3 || !names["no-selector"] || !names["match"] || !names["flavor-template"] {
		t.Errorf("DiscoverDPUDeployments() = %v, want no-selector, match and flavor-template", names)
	}
}
