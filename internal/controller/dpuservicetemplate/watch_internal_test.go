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

package dpuservicetemplate

import (
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/event"

	dpuservicev1alpha1 "github.com/nvidia/doca-platform/api/dpuservice/v1alpha1"
	dpuprovisioningv1alpha1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	provisioningv1alpha1 "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/api/v1alpha1"
)

func dpuClusterWithLabels(l map[string]string) *dpuprovisioningv1alpha1.DPUCluster {
	return &dpuprovisioningv1alpha1.DPUCluster{
		ObjectMeta: metav1.ObjectMeta{Name: "c", Namespace: "ns", Labels: l},
	}
}

func TestDPUClusterPredicate(t *testing.T) {
	p := dpuClusterPredicate()
	c := dpuClusterWithLabels(map[string]string{"a": "1"})

	if !p.Create(event.CreateEvent{Object: c}) {
		t.Error("create should pass")
	}
	if !p.Delete(event.DeleteEvent{Object: c}) {
		t.Error("delete should pass")
	}
	if p.Generic(event.GenericEvent{Object: c}) {
		t.Error("generic should not pass")
	}

	updates := []struct {
		name     string
		old, new map[string]string
		want     bool
	}{
		{"same labels", map[string]string{"a": "1"}, map[string]string{"a": "1"}, false},
		{"nil vs empty", nil, map[string]string{}, false},
		{"value changed", map[string]string{"a": "1"}, map[string]string{"a": "2"}, true},
		{"label added", map[string]string{"a": "1"}, map[string]string{"a": "1", "b": "2"}, true},
		{"label removed", map[string]string{"a": "1"}, nil, true},
	}
	for _, tc := range updates {
		got := p.Update(event.UpdateEvent{ObjectOld: dpuClusterWithLabels(tc.old), ObjectNew: dpuClusterWithLabels(tc.new)})
		if got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

// Without a provisioner left, only the DPUDeployment's own events can trigger
// cleanup of the templates it referenced.
func TestDPUDeploymentToNamespaceWithoutProvisioner(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := provisioningv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	r := &DPUServiceTemplateReconciler{Client: fake.NewClientBuilder().WithScheme(scheme).Build()}
	dd := &dpuservicev1alpha1.DPUDeployment{ObjectMeta: metav1.ObjectMeta{Name: "dd", Namespace: "ns"}}

	if got := r.dpuDeploymentToNamespace(context.Background(), dd); len(got) != 0 {
		t.Errorf("no references: got %v, want none", got)
	}

	dd.Spec.Services = map[string]dpuservicev1alpha1.DPUDeploymentServiceConfiguration{"ovn": {ServiceTemplate: "ovn"}}
	got := r.dpuDeploymentToNamespace(context.Background(), dd)
	if len(got) != 1 || got[0].Name != "ns" {
		t.Errorf("with references: got %v, want ns", got)
	}
}
