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

package v1alpha1

import metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

const (
	// DefaultConfigName is the well-known singleton name for DPFHCPProvisionerConfig
	DefaultConfigName = "default"
)

// DPFHCPProvisionerConfigSpec defines the operator-wide configuration
type DPFHCPProvisionerConfigSpec struct {
	// BlueFieldOCPLayerRepo is the container registry repository for BlueField OCP layer images.
	// The operator queries this repository to find an image tag matching the OCP version.
	// TODO: Replace with the official registry once we have one
	// +kubebuilder:default="quay.io/edge-infrastructure/bluefield-ocp"
	// +optional
	BlueFieldOCPLayerRepo string `json:"blueFieldOCPLayerRepo,omitempty"`

	// DisableMetalLB disables MetalLB configuration even when VirtualIP is specified.
	// This is useful when the management cluster runs on a cloud platform (AWS, Azure, GCP)
	// that provides native LoadBalancer support via cloud controller manager.
	// +kubebuilder:default=false
	// +optional
	DisableMetalLB bool `json:"disableMetalLB,omitempty"`

	// TODO(NVIDIA-849): Remove this field and always enable DPUServiceTemplate management.

	// ManageDPUServiceTemplates controls whether the operator creates and manages
	// DPUServiceTemplate resources (OVN, DTS, HBN) in the DPUCluster namespace.
	// Deprecated: This field will be removed in a future release, at which point
	// DPUServiceTemplate management will always be enabled.
	// +kubebuilder:default=false
	// +optional
	ManageDPUServiceTemplates bool `json:"manageDPUServiceTemplates,omitempty"`

	// DPUServicesImagePullSecret is the name of the image pull secret to inject into
	// DPUServiceTemplates that require pull credentials (DTS, HBN).
	// When empty, no imagePullSecrets section is added to the templates.
	// +optional
	DPUServicesImagePullSecret string `json:"dpuServicesImagePullSecret,omitempty"`

	// OVSHugepagesSize is the hugepage size reserved on every hosted-cluster node by
	// the OVS hugepages reservation DaemonSet. It selects the Kubernetes extended
	// resource "hugepages-<size>" (e.g. "2Mi" -> hugepages-2Mi).
	// +kubebuilder:validation:Enum="1Gi";"2Mi";"32Mi";"64Ki"
	// +kubebuilder:default="2Mi"
	// +optional
	OVSHugepagesSize string `json:"ovsHugepagesSize,omitempty"`

	// OVSHugepagesAmount is the number of hugepages (each of OVSHugepagesSize) reserved
	// per hosted-cluster node by the OVS hugepages reservation DaemonSet. Set to 0 to
	// disable the reservation DaemonSet.
	// The operator reserves OVSHugepagesAmount x OVSHugepagesSize on each node; the default
	// reserves 250 pages of 2Mi (250 x 2Mi = 500Mi).
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:default=250
	// +optional
	OVSHugepagesAmount int32 `json:"ovsHugepagesAmount,omitempty"`

	// HostRebootEnabled enables the host-reboot feature: BMC serial discovery,
	// the external reboot notifier and the live host API. Disabling it stops
	// new scans and record updates and makes the API return 503; it does not
	// remove annotations or records already written. A pointer keeps an
	// explicit false distinct from an unset field (which defaults to true),
	// so a typed client cannot re-enable the feature by omitting it.
	// +kubebuilder:default=true
	// +optional
	HostRebootEnabled *bool `json:"hostRebootEnabled,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:resource:scope=Cluster,shortName=dpfhcpconfig
// +kubebuilder:metadata:annotations=helm.sh/resource-policy=keep
// +kubebuilder:validation:XValidation:rule="self.metadata.name == 'default'",message="DPFHCPProvisionerConfig must be named 'default'"
// +kubebuilder:printcolumn:name="BlueFieldOCPLayerRepo",type=string,JSONPath=`.spec.blueFieldOCPLayerRepo`
// +kubebuilder:printcolumn:name="DisableMetalLB",type=boolean,JSONPath=`.spec.disableMetalLB`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// DPFHCPProvisionerConfig is the cluster-scoped singleton configuration for the DPF HCP Provisioner operator.
// Only one instance named "default" is allowed.
type DPFHCPProvisionerConfig struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec DPFHCPProvisionerConfigSpec `json:"spec,omitempty"`
}

// +kubebuilder:object:root=true

// DPFHCPProvisionerConfigList contains a list of DPFHCPProvisionerConfig
type DPFHCPProvisionerConfigList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []DPFHCPProvisionerConfig `json:"items"`
}

func init() {
	SchemeBuilder.Register(&DPFHCPProvisionerConfig{}, &DPFHCPProvisionerConfigList{})
}
