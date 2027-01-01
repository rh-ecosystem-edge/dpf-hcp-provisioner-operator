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
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	operatorv1alpha1 "github.com/nvidia/doca-platform/api/operator/v1alpha1"
	dpuprovisioningv1alpha1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	provisioningv1alpha1 "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/api/v1alpha1"
	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/controller/dpucluster"
	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/controller/secrets"
)

func dpfOperatorScheme(t *testing.T) *runtime.Scheme {
	t.Helper()

	scheme := runtime.NewScheme()
	if err := operatorv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatalf("adding DPF operator types to scheme: %v", err)
	}
	return scheme
}

func dpfVersionClient(t *testing.T, version *string) client.Client {
	t.Helper()

	return fake.NewClientBuilder().WithScheme(dpfOperatorScheme(t)).WithObjects(&operatorv1alpha1.DPFOperatorConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "dpfoperatorconfig",
			Namespace: "dpf-operator-system",
		},
		Status: operatorv1alpha1.DPFOperatorConfigStatus{Version: version},
	}).Build()
}

func dpfVersionGateClient(t *testing.T, version string, objects ...client.Object) client.Client {
	t.Helper()

	scheme := runtime.NewScheme()
	if err := provisioningv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatalf("adding provisioner types to scheme: %v", err)
	}
	if err := operatorv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatalf("adding DPF operator types to scheme: %v", err)
	}
	if err := dpuprovisioningv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatalf("adding DPF provisioning types to scheme: %v", err)
	}

	objects = append(objects, &operatorv1alpha1.DPFOperatorConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "dpfoperatorconfig",
			Namespace: "dpf-operator-system",
		},
		Status: operatorv1alpha1.DPFOperatorConfigStatus{Version: &version},
	})

	return fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(objects...).
		WithStatusSubresource(&provisioningv1alpha1.DPFHCPProvisioner{}).
		Build()
}

func testProvisionerConfig() *provisioningv1alpha1.DPFHCPProvisionerConfig {
	return &provisioningv1alpha1.DPFHCPProvisionerConfig{
		ObjectMeta: metav1.ObjectMeta{Name: provisioningv1alpha1.DefaultConfigName},
	}
}

func TestEnforceMinimumDPFVersion(t *testing.T) {
	for _, tc := range []struct {
		name              string
		version           string
		wantUnsupported   bool
		wantConditionStat metav1.ConditionStatus
		wantReason        string
	}{
		{
			name:              "29.12 is below the floor",
			version:           "v29.12.0",
			wantUnsupported:   true,
			wantConditionStat: metav1.ConditionFalse,
			wantReason:        provisioningv1alpha1.ReasonUnsupportedDPFVersion,
		},
		{
			name:              "30.0.0 meets the floor",
			version:           "v30.0.0",
			wantUnsupported:   false,
			wantConditionStat: metav1.ConditionTrue,
			wantReason:        provisioningv1alpha1.ReasonDPFVersionSupported,
		},
		{
			name:              "30.0 dev build meets the floor",
			version:           "v30.0.0-main.81164ef.hostname-jsonfix.2",
			wantUnsupported:   false,
			wantConditionStat: metav1.ConditionTrue,
			wantReason:        provisioningv1alpha1.ReasonDPFVersionSupported,
		},
		{
			name:              "30.1 meets the floor",
			version:           "v30.1.0",
			wantUnsupported:   false,
			wantConditionStat: metav1.ConditionTrue,
			wantReason:        provisioningv1alpha1.ReasonDPFVersionSupported,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &DPFHCPProvisionerReconciler{Client: dpfVersionClient(t, &tc.version)}
			cr := &provisioningv1alpha1.DPFHCPProvisioner{}
			cr.Generation = 3

			gotVersion, unsupported, err := r.enforceMinimumDPFVersion(context.Background(), cr)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if gotVersion != tc.version {
				t.Fatalf("version = %q, want %q", gotVersion, tc.version)
			}
			if unsupported != tc.wantUnsupported {
				t.Fatalf("unsupported = %t, want %t", unsupported, tc.wantUnsupported)
			}

			cond := meta.FindStatusCondition(cr.Status.Conditions, provisioningv1alpha1.DPFVersionSupported)
			if cond == nil {
				t.Fatal("DPFVersionSupported condition was not set")
			}
			if cond.Status != tc.wantConditionStat {
				t.Fatalf("condition status = %q, want %q", cond.Status, tc.wantConditionStat)
			}
			if cond.Reason != tc.wantReason {
				t.Fatalf("condition reason = %q, want %q", cond.Reason, tc.wantReason)
			}
			if cond.ObservedGeneration != cr.Generation {
				t.Fatalf("observedGeneration = %d, want %d", cond.ObservedGeneration, cr.Generation)
			}
		})
	}
}

func TestEnforceMinimumDPFVersionReadError(t *testing.T) {
	for _, tc := range []struct {
		name   string
		client client.Client
	}{
		{
			name:   "no DPFOperatorConfig",
			client: fake.NewClientBuilder().WithScheme(dpfOperatorScheme(t)).Build(),
		},
		{
			name:   "status.version not set",
			client: dpfVersionClient(t, nil),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &DPFHCPProvisionerReconciler{Client: tc.client}
			cr := &provisioningv1alpha1.DPFHCPProvisioner{}

			_, unsupported, err := r.enforceMinimumDPFVersion(context.Background(), cr)
			if err == nil {
				t.Fatal("expected an error when the version cannot be read")
			}
			if unsupported {
				t.Fatal("a read error must not be reported as an unsupported version")
			}
		})
	}
}

func TestEnforceMinimumDPFVersionUnparseable(t *testing.T) {
	version := "not-a-version"
	r := &DPFHCPProvisionerReconciler{Client: dpfVersionClient(t, &version)}
	cr := &provisioningv1alpha1.DPFHCPProvisioner{}

	_, unsupported, err := r.enforceMinimumDPFVersion(context.Background(), cr)
	if err == nil {
		t.Fatal("expected an error when the version cannot be parsed")
	}
	if unsupported {
		t.Fatal("a parse error must not be reported as an unsupported version")
	}
	if cond := meta.FindStatusCondition(cr.Status.Conditions, provisioningv1alpha1.DPFVersionSupported); cond != nil {
		t.Fatalf("condition must not be set on a parse error, got %+v", cond)
	}
}

func TestUnsupportedDPFVersionFailsPhase(t *testing.T) {
	r := &DPFHCPProvisionerReconciler{}
	cr := &provisioningv1alpha1.DPFHCPProvisioner{}
	meta.SetStatusCondition(&cr.Status.Conditions, metav1.Condition{
		Type:   provisioningv1alpha1.DPFVersionSupported,
		Status: metav1.ConditionFalse,
		Reason: provisioningv1alpha1.ReasonUnsupportedDPFVersion,
	})

	r.updatePhaseFromConditions(context.Background(), cr)

	if cr.Status.Phase != provisioningv1alpha1.PhaseFailed {
		t.Fatalf("phase = %q, want %q", cr.Status.Phase, provisioningv1alpha1.PhaseFailed)
	}
}

func TestReconcileUnsupportedDPFVersionSetsReadyFalseAndRequeues(t *testing.T) {
	cr := &provisioningv1alpha1.DPFHCPProvisioner{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "unsupported-dpf",
			Namespace:  "default",
			Finalizers: []string{FinalizerName},
		},
		Status: provisioningv1alpha1.DPFHCPProvisionerStatus{
			Phase: provisioningv1alpha1.PhaseReady,
			Conditions: []metav1.Condition{
				{
					Type:               provisioningv1alpha1.Ready,
					Status:             metav1.ConditionTrue,
					Reason:             provisioningv1alpha1.ReasonAllComponentsOperational,
					LastTransitionTime: metav1.Now(),
				},
				{
					Type:               provisioningv1alpha1.DPFVersionSupported,
					Status:             metav1.ConditionTrue,
					Reason:             provisioningv1alpha1.ReasonDPFVersionSupported,
					LastTransitionTime: metav1.Now(),
				},
			},
		},
	}

	c := dpfVersionGateClient(t, "v29.12.0", testProvisionerConfig(), cr)
	r := &DPFHCPProvisionerReconciler{
		Client:   c,
		Recorder: record.NewFakeRecorder(10),
	}

	result, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: cr.Name, Namespace: cr.Namespace},
	})
	if err != nil {
		t.Fatalf("unexpected reconcile error: %v", err)
	}
	if result.RequeueAfter != 5*time.Minute {
		t.Fatalf("RequeueAfter = %v, want %v", result.RequeueAfter, 5*time.Minute)
	}

	updated := &provisioningv1alpha1.DPFHCPProvisioner{}
	if err := c.Get(context.Background(), types.NamespacedName{Name: cr.Name, Namespace: cr.Namespace}, updated); err != nil {
		t.Fatalf("getting reconciled provisioner: %v", err)
	}
	if updated.Status.Phase != provisioningv1alpha1.PhaseFailed {
		t.Fatalf("phase = %q, want %q", updated.Status.Phase, provisioningv1alpha1.PhaseFailed)
	}
	ready := meta.FindStatusCondition(updated.Status.Conditions, provisioningv1alpha1.Ready)
	if ready == nil {
		t.Fatal("Ready condition was not set")
	}
	if ready.Status != metav1.ConditionFalse {
		t.Fatalf("Ready status = %q, want %q", ready.Status, metav1.ConditionFalse)
	}
	if ready.Reason != provisioningv1alpha1.ReasonUnsupportedDPFVersion {
		t.Fatalf("Ready reason = %q, want %q", ready.Reason, provisioningv1alpha1.ReasonUnsupportedDPFVersion)
	}
}

func TestReconcileDPFUpgradeRecomputesStaleFailedPhase(t *testing.T) {
	cr := &provisioningv1alpha1.DPFHCPProvisioner{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "upgraded-dpf",
			Namespace:  "default",
			Generation: 1,
			Finalizers: []string{FinalizerName},
		},
		Spec: provisioningv1alpha1.DPFHCPProvisionerSpec{
			DPUClusterRef: provisioningv1alpha1.DPUClusterReference{
				Name:      "dpu-cluster",
				Namespace: "dpu-cluster-ns",
			},
		},
		Status: provisioningv1alpha1.DPFHCPProvisionerStatus{
			Phase: provisioningv1alpha1.PhaseFailed,
			Conditions: []metav1.Condition{
				{
					Type:               provisioningv1alpha1.DPFVersionSupported,
					Status:             metav1.ConditionFalse,
					Reason:             provisioningv1alpha1.ReasonUnsupportedDPFVersion,
					LastTransitionTime: metav1.Now(),
				},
				{
					Type:               provisioningv1alpha1.SecretsValid,
					Status:             metav1.ConditionTrue,
					Reason:             "SecretsValid",
					LastTransitionTime: metav1.Now(),
				},
				{
					Type:               provisioningv1alpha1.BlueFieldOCPLayerImageFound,
					Status:             metav1.ConditionTrue,
					Reason:             "ImageFound",
					LastTransitionTime: metav1.Now(),
				},
				{
					Type:               provisioningv1alpha1.IgnitionConfigured,
					Status:             metav1.ConditionTrue,
					Reason:             "IgnitionConfigured",
					ObservedGeneration: 1,
					LastTransitionTime: metav1.Now(),
				},
				{
					Type:               provisioningv1alpha1.Ready,
					Status:             metav1.ConditionFalse,
					Reason:             provisioningv1alpha1.ReasonUnsupportedDPFVersion,
					LastTransitionTime: metav1.Now(),
				},
			},
		},
	}
	dpuCluster := &dpuprovisioningv1alpha1.DPUCluster{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "dpu-cluster",
			Namespace: "dpu-cluster-ns",
		},
		Spec: dpuprovisioningv1alpha1.DPUClusterSpec{
			Type: string(dpuprovisioningv1alpha1.StaticCluster),
		},
	}

	c := dpfVersionGateClient(t, "v30.0.0", testProvisionerConfig(), cr, dpuCluster)
	recorder := record.NewFakeRecorder(20)
	secretsClient := fake.NewClientBuilder().WithScheme(runtime.NewScheme()).Build()
	r := &DPFHCPProvisionerReconciler{
		Client:              c,
		Recorder:            recorder,
		DPUClusterValidator: dpucluster.NewValidator(c, recorder),
		SecretsValidator:    secrets.NewValidator(secretsClient, recorder),
	}

	_, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: cr.Name, Namespace: cr.Namespace},
	})
	if err == nil {
		t.Fatal("expected the secrets validator to stop reconciliation")
	}

	updated := &provisioningv1alpha1.DPFHCPProvisioner{}
	if err := c.Get(context.Background(), types.NamespacedName{Name: cr.Name, Namespace: cr.Namespace}, updated); err != nil {
		t.Fatalf("getting reconciled provisioner: %v", err)
	}
	if updated.Status.Phase != provisioningv1alpha1.PhaseClusterVersionProgressing {
		t.Fatalf("phase = %q, want %q", updated.Status.Phase, provisioningv1alpha1.PhaseClusterVersionProgressing)
	}
}
