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
	"errors"
	"testing"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	provisioningv1alpha1 "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/api/v1alpha1"
)

func versionReader(version string) func(context.Context, client.Client) (string, error) {
	return func(context.Context, client.Client) (string, error) { return version, nil }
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
			name:              "26.4 is below the floor",
			version:           "v26.4.1",
			wantUnsupported:   true,
			wantConditionStat: metav1.ConditionFalse,
			wantReason:        provisioningv1alpha1.ReasonUnsupportedDPFVersion,
		},
		{
			name:              "26.11.0 meets the floor",
			version:           "v26.11.0",
			wantUnsupported:   false,
			wantConditionStat: metav1.ConditionTrue,
			wantReason:        provisioningv1alpha1.ReasonDPFVersionSupported,
		},
		{
			name:              "26.11 dev build meets the floor",
			version:           "v26.11.0-main.81164ef.hostname-jsonfix.2",
			wantUnsupported:   false,
			wantConditionStat: metav1.ConditionTrue,
			wantReason:        provisioningv1alpha1.ReasonDPFVersionSupported,
		},
		{
			name:              "26.12 meets the floor",
			version:           "v26.12.0",
			wantUnsupported:   false,
			wantConditionStat: metav1.ConditionTrue,
			wantReason:        provisioningv1alpha1.ReasonDPFVersionSupported,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &DPFHCPProvisionerReconciler{DPFVersionReader: versionReader(tc.version)}
			cr := &provisioningv1alpha1.DPFHCPProvisioner{}
			cr.Generation = 3

			unsupported, err := r.enforceMinimumDPFVersion(context.Background(), cr)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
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
	r := &DPFHCPProvisionerReconciler{
		DPFVersionReader: func(context.Context, client.Client) (string, error) {
			return "", errors.New("DPFOperatorConfig not found")
		},
	}
	cr := &provisioningv1alpha1.DPFHCPProvisioner{}

	unsupported, err := r.enforceMinimumDPFVersion(context.Background(), cr)
	if err == nil {
		t.Fatal("expected an error when the version cannot be read")
	}
	if unsupported {
		t.Fatal("a read error must not be reported as an unsupported version")
	}
}

func TestEnforceMinimumDPFVersionUnparseable(t *testing.T) {
	r := &DPFHCPProvisionerReconciler{DPFVersionReader: versionReader("not-a-version")}
	cr := &provisioningv1alpha1.DPFHCPProvisioner{}

	unsupported, err := r.enforceMinimumDPFVersion(context.Background(), cr)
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
