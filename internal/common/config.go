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
	"strings"

	operatorv1alpha1 "github.com/nvidia/doca-platform/api/operator/v1alpha1"
	provisioningv1alpha1 "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/api/v1alpha1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/blang/semver/v4"
)

// OperatorConfig holds operator-wide configuration.
type OperatorConfig struct {
	BlueFieldOCPLayerRepo      string
	DisableMetalLB             bool
	ManageDPUServiceTemplates  bool
	DPUServicesImagePullSecret string
	OVSHugepagesSize           string
	OVSHugepagesAmount         int32
	DPUHostMappingEnabled      bool
}

// LoadOperatorConfigFromCR fetches the DPFHCPProvisionerConfig singleton CR.
// Returns nil when the CR does not exist - the operator should do nothing until a user creates the config CR.
// Fields defaults are handled by CRD defaulting (kubebuilder markers).
func LoadOperatorConfigFromCR(ctx context.Context, c client.Client) (*OperatorConfig, error) {
	logger := log.FromContext(ctx)

	var configCR provisioningv1alpha1.DPFHCPProvisionerConfig
	err := c.Get(ctx, types.NamespacedName{Name: provisioningv1alpha1.DefaultConfigName}, &configCR)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, err
	}

	cfg := &OperatorConfig{
		BlueFieldOCPLayerRepo:      configCR.Spec.BlueFieldOCPLayerRepo,
		DisableMetalLB:             configCR.Spec.DisableMetalLB,
		ManageDPUServiceTemplates:  configCR.Spec.ManageDPUServiceTemplates,
		DPUServicesImagePullSecret: configCR.Spec.DPUServicesImagePullSecret,
		OVSHugepagesSize:           configCR.Spec.OVSHugepagesSize,
		OVSHugepagesAmount:         configCR.Spec.OVSHugepagesAmount,
		DPUHostMappingEnabled:      DPUHostMappingEnabledInSpec(&configCR.Spec),
	}

	logger.V(1).Info("Operator config loaded from CR",
		"blueFieldOCPLayerRepo", cfg.BlueFieldOCPLayerRepo,
		"disableMetalLB", cfg.DisableMetalLB,
		"manageDPUServiceTemplates", cfg.ManageDPUServiceTemplates,
		"dpuServicesImagePullSecret", cfg.DPUServicesImagePullSecret,
		"ovsHugepagesSize", cfg.OVSHugepagesSize,
		"ovsHugepagesAmount", cfg.OVSHugepagesAmount,
		"dpuHostMappingEnabled", cfg.DPUHostMappingEnabled)
	return cfg, nil
}

// DPUHostMappingEnabled reports whether the DPU host mapping feature is
// enabled. A missing config CR leaves it enabled: only an explicit false
// disables it.
func DPUHostMappingEnabled(ctx context.Context, c client.Client) (bool, error) {
	cfg, err := LoadOperatorConfigFromCR(ctx, c)
	if err != nil {
		return false, err
	}
	return cfg == nil || cfg.DPUHostMappingEnabled, nil
}

// DPUHostMappingEnabledInSpec is the effective host mapping flag of a config
// spec: unset means enabled; only an explicit false disables the feature.
func DPUHostMappingEnabledInSpec(spec *provisioningv1alpha1.DPFHCPProvisionerConfigSpec) bool {
	return spec.DPUHostMappingEnabled == nil || *spec.DPUHostMappingEnabled
}

// GetSingletonDPFOperatorConfig returns the single DPFOperatorConfig in the cluster.
// Only one instance exists, but its namespace depends on where the DPF operator is installed.
func GetSingletonDPFOperatorConfig(ctx context.Context, c client.Client) (*operatorv1alpha1.DPFOperatorConfig, error) {
	var list operatorv1alpha1.DPFOperatorConfigList
	if err := c.List(ctx, &list); err != nil {
		return nil, fmt.Errorf("listing DPFOperatorConfig: %w", err)
	}

	if len(list.Items) != 1 {
		return nil, fmt.Errorf("expected exactly one DPFOperatorConfig, found %d", len(list.Items))
	}

	return &list.Items[0], nil
}

// GetDPFVersion returns the DPF operator version string from
// DPFOperatorConfig.status.version (e.g. "v26.4.1").
func GetDPFVersion(ctx context.Context, c client.Client) (string, error) {
	config, err := GetSingletonDPFOperatorConfig(ctx, c)
	if err != nil {
		return "", err
	}

	if config.Status.Version == nil || *config.Status.Version == "" {
		return "", fmt.Errorf("DPFOperatorConfig.status.version is not set")
	}

	return *config.Status.Version, nil
}

// DPFMajorMinorFromVersion returns the major.minor component of a DPF version
// string (e.g. "v26.4.1" -> "26.4").
func DPFMajorMinorFromVersion(version string) (string, error) {
	v := strings.TrimPrefix(version, "v")
	parts := strings.SplitN(v, ".", 3)
	if len(parts) < 2 {
		return "", fmt.Errorf("DPF version %q does not contain a minor component", version)
	}
	return parts[0] + "." + parts[1], nil
}

// DPFVersionGreaterThan reports whether the given DPF version string
// (e.g. "v26.4.1") is newer than the given major.minor version (e.g. "26.4").
// Only major and minor are compared, so patch releases of the threshold minor
// (e.g. "v26.4.2" vs "26.4") are not greater. Returns false when either
// version is empty or unparseable.
func DPFVersionGreaterThan(version, majorMinor string) bool {
	v, err := semver.ParseTolerant(version)
	if err != nil {
		return false
	}
	threshold, err := semver.ParseTolerant(majorMinor)
	if err != nil {
		return false
	}
	return v.Major > threshold.Major || (v.Major == threshold.Major && v.Minor > threshold.Minor)
}
