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
	"testing"

	dpfv1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func TestAllDPUsReady(t *testing.T) {
	node := testNode()
	first, second := testDPU("dpu-a", "card-a"), testDPU("dpu-b", "card-b")
	missingCondition := *second.DeepCopy()
	missingCondition.Status.Phase = dpfv1.DPUReady
	missingCondition.Status.Conditions = nil
	falseCondition := *second.DeepCopy()
	falseCondition.Status.Phase = dpfv1.DPUReady
	falseCondition.Status.Conditions = readyCondition(metav1.ConditionFalse)
	unknownCondition := *second.DeepCopy()
	unknownCondition.Status.Conditions = readyCondition(metav1.ConditionUnknown)
	otherNode := *second.DeepCopy()
	otherNode.Spec.DPUNodeName = "other"
	otherNamespace := *second.DeepCopy()
	otherNamespace.Namespace = "other"
	deleting := *second.DeepCopy()
	deleting.DeletionTimestamp = ptr.To(metav1.Now())
	duplicate := *second.DeepCopy()
	duplicate.Name = "duplicate"

	for _, tc := range []struct {
		name string
		dpus []dpfv1.DPU
		want bool
	}{
		{name: "all expected cards ready", dpus: []dpfv1.DPU{*first, *second}, want: true},
		{name: "card missing", dpus: []dpfv1.DPU{*first}},
		{name: "Ready phase without condition", dpus: []dpfv1.DPU{*first, missingCondition}},
		{name: "Ready phase with false condition", dpus: []dpfv1.DPU{*first, falseCondition}},
		{name: "unknown condition", dpus: []dpfv1.DPU{*first, unknownCondition}},
		{name: "other node", dpus: []dpfv1.DPU{*first, otherNode}},
		{name: "other namespace", dpus: []dpfv1.DPU{*first, otherNamespace}},
		{name: "deleting", dpus: []dpfv1.DPU{*first, deleting}},
		{name: "ambiguous", dpus: []dpfv1.DPU{*first, *second, duplicate}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ready, message := allDPUsReady(node, tc.dpus)
			if ready != tc.want {
				t.Fatalf("ready = %v, want %v: %s", ready, tc.want, message)
			}
		})
	}
}

func TestReconcileRetriesAfterConcurrentTargetChange(t *testing.T) {
	const newInfraEnv = "new-infraenv"
	ctx := t.Context()
	node := testNode()
	node.Spec.DPUs = node.Spec.DPUs[:1]
	host := enrolledHost("host")
	scheme := runtime.NewScheme()
	if err := dpfv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(host, node, testDPU("dpu-a", "card-a")).Build()
	key := client.ObjectKeyFromObject(host)

	changed := false
	writer := interceptor.NewClient(c, interceptor.Funcs{
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			if !changed {
				changed = true
				live := newBareMetalHost()
				if err := c.Get(ctx, key, live); err != nil {
					return err
				}
				annotations := live.GetAnnotations()
				annotations[infraEnvAnnotation] = newInfraEnv
				live.SetAnnotations(annotations)
				if err := c.Update(ctx, live); err != nil {
					return err
				}
			}
			return c.Patch(ctx, obj, patch, opts...)
		},
	})

	r := &Reconciler{Client: writer, APIReader: c, Recorder: record.NewFakeRecorder(10)}
	req := ctrl.Request{NamespacedName: key}
	if _, err := r.Reconcile(ctx, req); !apierrors.IsConflict(err) {
		t.Fatalf("expected a conflict for the superseded request, got %v", err)
	}
	if err := c.Get(ctx, key, host); err != nil {
		t.Fatal(err)
	}
	if _, exists := host.GetLabels()[infraEnvLabel]; exists {
		t.Fatal("conflicting patch wrote an InfraEnv label")
	}
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(ctx, key, host); err != nil {
		t.Fatal(err)
	}
	if host.GetLabels()[infraEnvLabel] != newInfraEnv || host.GetAnnotations()[releasedAnnotation] != newInfraEnv {
		t.Fatalf("label and marker do not reflect the current request: %v", host.Object)
	}

	// If an administrator removes the label during recovery with the admission
	// policy absent, the existing marker still prevents a second handoff.
	host.SetLabels(nil)
	if err := c.Update(ctx, host); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(ctx, key, host); err != nil {
		t.Fatal(err)
	}
	if _, exists := host.GetLabels()[infraEnvLabel]; exists {
		t.Fatal("controller re-released a host with an existing marker")
	}
}

func testNode() *dpfv1.DPUNode {
	return &dpfv1.DPUNode{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "server"},
		Spec:       dpfv1.DPUNodeSpec{DPUs: []dpfv1.DPURef{{Name: "card-a"}, {Name: "card-b"}}},
	}
}

func testDPU(name, device string) *dpfv1.DPU {
	return &dpfv1.DPU{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: name},
		Spec: dpfv1.DPUSpec{
			DPUNodeName: "server", DPUDeviceName: device,
			BFB: ptr.To("bfb"), SerialNumber: device, DPUFlavor: "flavor",
			NodeEffect: dpfv1.NodeEffect{Action: dpfv1.Action{NoEffect: ptr.To(true)}},
		},
		Status: dpfv1.DPUStatus{
			Phase: dpfv1.DPUInitializing, Conditions: readyCondition(metav1.ConditionTrue),
		},
	}
}

func readyCondition(status metav1.ConditionStatus) []metav1.Condition {
	return []metav1.Condition{{
		Type: string(dpfv1.DPUCondReady), Status: status, Reason: "Fixture", Message: "Fixture",
		LastTransitionTime: metav1.Now(),
	}}
}
