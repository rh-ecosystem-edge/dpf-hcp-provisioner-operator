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

import (
	provisioningv1alpha1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// DPUHostMapping condition types and the reasons the operator sets on
// RebootRequired. The Mapped condition reason is the specific mapping state:
// Synced (True); NodeJoining or AgentUnbound (Unknown); Ambiguous, Invalid,
// AgentMissing or Unmapped (False).
const (
	// DPUHostMappingConditionMapped reports whether the DPU resolves to a
	// tenant host and node.
	DPUHostMappingConditionMapped = "Mapped"
	// DPUHostMappingConditionRebootRequired is True while DPF waits for an
	// external reboot of the host. Its lastTransitionTime is DPF's request time
	// when DPF records one, otherwise when the operator first observed the
	// request.
	DPUHostMappingConditionRebootRequired = "RebootRequired"
	// DPUHostMappingConditionRebootFailed is True while DPF reports a failed host reboot.
	DPUHostMappingConditionRebootFailed = "RebootFailed"
	// DPUHostMappingConditionProvisioningOnHold is True with reason
	// NodeEffectHold while DPF is paused at the node-effect hold of the card's
	// DPUNode. It is Unknown with reason HoldError when the hold annotation
	// cannot be parsed, so a malformed hold never reads as a confirmed pause.
	// Every other hold state is False with its own reason; False does not mean
	// a drain is unnecessary. Its lastTransitionTime is when the operator
	// first observed the state; DPF records no time for the hold.
	DPUHostMappingConditionProvisioningOnHold = "ProvisioningOnHold"
	// DPUHostMappingConditionReprovisionPending is True while the DPU is
	// outdated and needs to be reprovisioned. Its reason is DPF's drift code
	// (OutdatedBFB, OutdatedDPUFlavor, OutdatedSecureBoot,
	// OutdatedBlueFieldSoftware) or Outdated for any other value. Its
	// lastTransitionTime is DPF's drift time when the condition turns True and
	// is kept while it stays True, even when DPF changes the drift code and
	// resets its own time.
	DPUHostMappingConditionReprovisionPending = "ReprovisionPending"

	// DPUHostMappingReasonExternalRebootRequested is the RebootRequired=True reason.
	DPUHostMappingReasonExternalRebootRequested = "ExternalRebootRequested"
	// DPUHostMappingReasonNoRebootRequested is the RebootRequired=False reason.
	DPUHostMappingReasonNoRebootRequested = "NoRebootRequested"

	// DPUHostMappingReasonNodeEffectHold is the ProvisioningOnHold=True
	// reason while the hold is armed.
	DPUHostMappingReasonNodeEffectHold = "NodeEffectHold"
	// DPUHostMappingReasonHoldError is the ProvisioningOnHold=Unknown reason
	// when the hold annotation cannot be parsed as a boolean.
	DPUHostMappingReasonHoldError = "HoldError"
	// DPUHostMappingReasonHoldPending is the ProvisioningOnHold=False reason
	// when DPF created the DPUNodeMaintenance but has not armed the hold yet.
	DPUHostMappingReasonHoldPending = "HoldPending"
	// DPUHostMappingReasonHoldReleased is the ProvisioningOnHold=False reason
	// while the hold is released or the node effect is applied and DPF may
	// still be working.
	DPUHostMappingReasonHoldReleased = "HoldReleased"
	// DPUHostMappingReasonHoldDeleting is the ProvisioningOnHold=False reason
	// while the DPUNodeMaintenance is being deleted. Deleting it does not
	// release the hold.
	DPUHostMappingReasonHoldDeleting = "HoldDeleting"
	// DPUHostMappingReasonHoldSkipped is the ProvisioningOnHold=False reason
	// when the node effect was applied before the card's DPU was created, so
	// DPF never held it and its host may not have been drained.
	DPUHostMappingReasonHoldSkipped = "HoldSkipped"
	// DPUHostMappingReasonNoHold is the ProvisioningOnHold=False reason when
	// no DPUNodeMaintenance for the hold exists.
	DPUHostMappingReasonNoHold = "NoHold"

	// DPUHostMappingReasonUpToDate is the ReprovisionPending=False reason.
	DPUHostMappingReasonUpToDate = "UpToDate"
	// DPUHostMappingReasonOutdated is the ReprovisionPending=True reason when
	// DPF reports a drift code this API does not list.
	DPUHostMappingReasonOutdated = "Outdated"
	// The ReprovisionPending=True reasons are DPF's drift codes.
	DPUHostMappingReasonOutdatedBFB               = provisioningv1alpha1.DPUOutdatedReasonBFB
	DPUHostMappingReasonOutdatedDPUFlavor         = provisioningv1alpha1.DPUOutdatedReasonDPUFlavor
	DPUHostMappingReasonOutdatedSecureBoot        = provisioningv1alpha1.DPUOutdatedReasonSecureBoot
	DPUHostMappingReasonOutdatedBlueFieldSoftware = provisioningv1alpha1.DPUOutdatedReasonBlueFieldSoftware
)

// MappedObjectReference identifies an object the mapping resolved to.
type MappedObjectReference struct {
	// APIVersion is the served group/version of the object.
	APIVersion string `json:"apiVersion"`
	// Kind is the object kind.
	Kind string `json:"kind"`
	// Namespace is the object namespace.
	Namespace string `json:"namespace"`
	// Name is the object name.
	Name string `json:"name"`
}

// DPUHostMappingSpec names the one DPF object this mapping describes, in the
// mapping's namespace. The operator sets the spec when it creates the object;
// it never changes.
// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="spec is immutable"
// +kubebuilder:validation:XValidation:rule="has(self.dpuDeviceName) != has(self.dpuNodeName)",message="exactly one of dpuDeviceName or dpuNodeName is required"
type DPUHostMappingSpec struct {
	// DPUDeviceName is the physical card this mapping describes.
	// +kubebuilder:validation:MinLength=1
	// +optional
	DPUDeviceName string `json:"dpuDeviceName,omitempty"`
	// DPUNodeName is set instead of DPUDeviceName on a temporary mapping that
	// keeps a DPUNode's hold or reboot request visible while no card mapping
	// exists for that DPUNode.
	// +kubebuilder:validation:MinLength=1
	// +optional
	DPUNodeName string `json:"dpuNodeName,omitempty"`
}

// DPUHostMappingStatus is the host, tenant and node the card resolves to.
type DPUHostMappingStatus struct {
	// Cluster is the tenant cluster's ClusterDeployment name, read from the
	// Agent. Empty when the DPU cannot be attributed to a tenant.
	// +optional
	Cluster string `json:"cluster,omitempty"`
	// Serial is the card serial: the one DPF observed on the card, or the
	// DPUDevice spec serial until DPF observes one. Only an observed serial is
	// matched against Metal3 firmware inventory.
	// +optional
	Serial string `json:"serial,omitempty"`
	// DPUMode is the card mode DPF reports, nic or dpu. It does not affect
	// host matching.
	// +optional
	DPUMode string `json:"dpuMode,omitempty"`
	// DPUNodeName is the DPUNode whose holds and reboot requests apply to the
	// card. Empty when no DPUNode, or more than one, lists the card.
	// +optional
	DPUNodeName string `json:"dpuNodeName,omitempty"`
	// DPUName is the DPU that installs the card. Empty when the card has no
	// DPU, for example before provisioning or after the DPU is deleted.
	// +optional
	DPUName string `json:"dpuName,omitempty"`
	// Host is the BareMetalHost name. It is kept from the Agent's BMH label
	// when the BareMetalHost object is gone.
	// +optional
	Host string `json:"host,omitempty"`
	// TenantNodeName identifies the worker in the tenant cluster. It is set only
	// while Mapped is True with reason Synced. An empty value does not mean the server is unused.
	// +optional
	TenantNodeName string `json:"tenantNodeName,omitempty"`
	// DPUPhase is DPF's phase for the DPU, for example "OS Installing",
	// "Rebooting" or "Ready". It is empty when the card has no DPU.
	// +optional
	DPUPhase string `json:"dpuPhase,omitempty"`
	// BareMetalHostRef is the BareMetalHost the card is associated with,
	// either explicitly or through an exact firmware serial match.
	// +optional
	BareMetalHostRef *MappedObjectReference `json:"bareMetalHostRef,omitempty"`
	// AgentRef is the Assisted Agent installed on the host.
	// +optional
	AgentRef *MappedObjectReference `json:"agentRef,omitempty"`
	// AgentMachineRef is the AgentMachine linked to the Agent.
	// +optional
	AgentMachineRef *MappedObjectReference `json:"agentMachineRef,omitempty"`
	// MachineRef is the CAPI Machine that owns the AgentMachine.
	// +optional
	MachineRef *MappedObjectReference `json:"machineRef,omitempty"`
	// HoldRef is the DPUNodeMaintenance that carries DPF's node-effect hold for
	// this DPUNode: the object named exactly <dpuNodeName>-hold. It is set
	// while the object exists, in every hold state, and is not part of the
	// attribution chain: the chain ends at Machine -> Node.
	// +optional
	HoldRef *MappedObjectReference `json:"holdRef,omitempty"`
	// Conditions are Mapped, RebootRequired, RebootFailed, ProvisioningOnHold and
	// ReprovisionPending. They are independent: a broken mapping never hides a
	// hold or reboot request, and the reverse.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Namespaced,shortName=dhm
// +kubebuilder:printcolumn:name="Cluster",type=string,JSONPath=`.status.cluster`
// +kubebuilder:printcolumn:name="Host",type=string,JSONPath=`.status.host`
// +kubebuilder:printcolumn:name="Node",type=string,JSONPath=`.status.tenantNodeName`
// +kubebuilder:printcolumn:name="Mapped",type=string,JSONPath=".status.conditions[?(@.type==\"Mapped\")].status"
// +kubebuilder:printcolumn:name="Reason",type=string,JSONPath=".status.conditions[?(@.type==\"Mapped\")].reason"
// +kubebuilder:printcolumn:name="Mode",type=string,JSONPath=`.status.dpuMode`
// +kubebuilder:printcolumn:name="OnHold",type=string,JSONPath=".status.conditions[?(@.type==\"ProvisioningOnHold\")].status"
// +kubebuilder:printcolumn:name="Reboot",type=string,JSONPath=".status.conditions[?(@.type==\"RebootRequired\")].status"
// +kubebuilder:printcolumn:name="HoldReason",type=string,JSONPath=".status.conditions[?(@.type==\"ProvisioningOnHold\")].reason",priority=1
// +kubebuilder:printcolumn:name="Reprovision",type=string,JSONPath=".status.conditions[?(@.type==\"ReprovisionPending\")].status",priority=1
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.dpuPhase`,priority=1
// +kubebuilder:printcolumn:name="DPUNode",type=string,JSONPath=`.status.dpuNodeName`,priority=1
// +kubebuilder:printcolumn:name="DPU",type=string,JSONPath=`.status.dpuName`,priority=1
// +kubebuilder:printcolumn:name="Serial",type=string,JSONPath=`.status.serial`,priority=1
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// DPUHostMapping maps one physical card to the host, tenant and node it
// serves. It is informational: it never authorizes a drain, a hold release or
// a reboot. The operator owns it: it lives next to its DPUDevice, has the
// device's name, and is owned by the device, so it survives replacement of
// the DPU and goes away with the device. A DPUNode with a hold or reboot
// request but no card mapping gets a temporary node-<dpunode> mapping, owned
// by the DPUNode. If a DPUDevice already has that name, the temporary mapping
// is named node-<hash of the DPUNode name> instead; spec.dpuNodeName always
// names its DPUNode.
type DPUHostMapping struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   DPUHostMappingSpec   `json:"spec"`
	Status DPUHostMappingStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// DPUHostMappingList contains DPUHostMapping items.
type DPUHostMappingList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []DPUHostMapping `json:"items"`
}

func init() {
	SchemeBuilder.Register(&DPUHostMapping{}, &DPUHostMappingList{})
}
