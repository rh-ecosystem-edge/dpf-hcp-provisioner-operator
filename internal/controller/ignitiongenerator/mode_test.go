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
	"testing"

	operatorv1alpha1 "github.com/nvidia/doca-platform/api/operator/v1alpha1"
	dpuprovisioningv1alpha1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
)

func TestIsRedfishInstall(t *testing.T) {
	t.Run("nil operator config", func(t *testing.T) {
		if isRedfishInstall(nil) {
			t.Fatal("nil operator config must not select Redfish")
		}
	})

	tests := []struct {
		name         string
		provisioning *operatorv1alpha1.ProvisioningControllerConfiguration
		want         bool
	}{
		{name: "missing provisioning configuration"},
		{name: "missing install interface", provisioning: &operatorv1alpha1.ProvisioningControllerConfiguration{}},
		{
			name: "empty install interface",
			provisioning: &operatorv1alpha1.ProvisioningControllerConfiguration{
				InstallInterface: &operatorv1alpha1.ProvisioningInstallInterface{},
			},
		},
		{
			name: "hostagent",
			provisioning: &operatorv1alpha1.ProvisioningControllerConfiguration{
				InstallInterface: &operatorv1alpha1.ProvisioningInstallInterface{InstallViaHostAgent: &operatorv1alpha1.InstallViaHostAgent{}},
			},
		},
		{
			name: "legacy GNOI",
			provisioning: &operatorv1alpha1.ProvisioningControllerConfiguration{
				InstallInterface: &operatorv1alpha1.ProvisioningInstallInterface{InstallViaGNOI: &operatorv1alpha1.InstallViaGNOI{}},
			},
		},
		{
			name: "Redfish",
			provisioning: &operatorv1alpha1.ProvisioningControllerConfiguration{
				InstallInterface: &operatorv1alpha1.ProvisioningInstallInterface{InstallViaRedfish: &operatorv1alpha1.InstallViaRedfish{}},
			},
			want: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &operatorv1alpha1.DPFOperatorConfig{
				Spec: operatorv1alpha1.DPFOperatorConfigSpec{ProvisioningController: tt.provisioning},
			}
			if got := isRedfishInstall(cfg); got != tt.want {
				t.Fatalf("isRedfishInstall: want %v, got %v", tt.want, got)
			}
		})
	}
}

func TestIsZeroTrustModeResolution(t *testing.T) {
	hostTrustedOperator := &operatorv1alpha1.DPFOperatorConfig{
		Spec: operatorv1alpha1.DPFOperatorConfigSpec{
			DeploymentMode: operatorv1alpha1.DeploymentModeHostTrusted,
		},
	}
	ztOperator := &operatorv1alpha1.DPFOperatorConfig{
		Spec: operatorv1alpha1.DPFOperatorConfigSpec{
			DeploymentMode: operatorv1alpha1.DeploymentModeZeroTrust,
		},
	}
	legacyRedfish := &operatorv1alpha1.DPFOperatorConfig{
		Spec: operatorv1alpha1.DPFOperatorConfigSpec{
			ProvisioningController: &operatorv1alpha1.ProvisioningControllerConfiguration{
				InstallInterface: &operatorv1alpha1.ProvisioningInstallInterface{
					InstallViaRedfish: &operatorv1alpha1.InstallViaRedfish{},
				},
			},
		},
	}
	legacyHostAgent := &operatorv1alpha1.DPFOperatorConfig{
		Spec: operatorv1alpha1.DPFOperatorConfigSpec{
			ProvisioningController: &operatorv1alpha1.ProvisioningControllerConfiguration{
				InstallInterface: &operatorv1alpha1.ProvisioningInstallInterface{
					InstallViaHostAgent: &operatorv1alpha1.InstallViaHostAgent{},
				},
			},
		},
	}
	unsupportedMode := &operatorv1alpha1.DPFOperatorConfig{
		Spec: operatorv1alpha1.DPFOperatorConfigSpec{
			DeploymentMode: operatorv1alpha1.DeploymentMode("bogus"),
		},
	}

	tests := []struct {
		name        string
		cfg         *operatorv1alpha1.DPFOperatorConfig
		wantZT      bool
		wantMode    dpuprovisioningv1alpha1.DpuModeType
		expectError bool
	}{
		{
			name:     "host-trusted deploymentMode",
			cfg:      hostTrustedOperator,
			wantZT:   false,
			wantMode: dpuprovisioningv1alpha1.DpuMode,
		},
		{
			name:     "zero-trust deploymentMode",
			cfg:      ztOperator,
			wantZT:   true,
			wantMode: dpuprovisioningv1alpha1.ZeroTrustMode,
		},
		{
			name:     "legacy redfish when deploymentMode unset",
			cfg:      legacyRedfish,
			wantZT:   true,
			wantMode: dpuprovisioningv1alpha1.ZeroTrustMode,
		},
		{
			name:        "host-agent with deploymentMode unset errors",
			cfg:         legacyHostAgent,
			expectError: true,
		},
		{
			name:        "unsupported deploymentMode errors",
			cfg:         unsupportedMode,
			expectError: true,
		},
		{
			name:        "nil operator config errors",
			cfg:         nil,
			expectError: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotZT, gotMode, err := isZeroTrustMode(tt.cfg)
			if tt.expectError {
				if err == nil {
					t.Fatal("expected error")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if gotZT != tt.wantZT {
				t.Fatalf("zeroTrust: want %v, got %v", tt.wantZT, gotZT)
			}
			if gotMode != tt.wantMode {
				t.Fatalf("mode: want %s, got %s", tt.wantMode, gotMode)
			}
		})
	}
}
