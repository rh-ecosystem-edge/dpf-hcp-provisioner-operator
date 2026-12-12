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

// DPUHostMapping condition types and the reasons the operator sets on
// RebootRequired. The Mapped condition reason is the specific mapping state:
// Synced (True); NodeJoining or AgentUnbound (Unknown); Ambiguous, Invalid,
// AgentMissing, Unmapped or Orphan (False).
const (
	// DPUHostMappingConditionMapped reports whether the DPU resolves to a
	// tenant host and node.
	DPUHostMappingConditionMapped = "Mapped"
	// DPUHostMappingConditionRebootRequired is True while DPF waits for an
	// external reboot of the host. Its lastTransitionTime is DPF's request time
	// when DPF records one, otherwise when the operator first observed the
	// request.
	DPUHostMappingConditionRebootRequired = "RebootRequired"
	// DPUHostMappingConditionDrainRequired is True while DPF waits at the
	// node-effect hold for a person: reason NodeEffectHold (armed) or
	// HoldError (the annotation cannot be parsed). Every other hold state is
	// False with its own reason. Its lastTransitionTime is when the operator
	// first observed the state; DPF records no time for the hold.
	DPUHostMappingConditionDrainRequired = "DrainRequired"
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

	// DPUHostMappingReasonNodeEffectHold is the DrainRequired=True reason
	// while the hold is armed.
	DPUHostMappingReasonNodeEffectHold = "NodeEffectHold"
	// DPUHostMappingReasonHoldError is the DrainRequired=True reason when the
	// hold annotation cannot be parsed as a boolean.
	DPUHostMappingReasonHoldError = "HoldError"
	// DPUHostMappingReasonHoldPending is the DrainRequired=False reason when
	// DPF created the DPUNodeMaintenance but has not armed the hold yet.
	DPUHostMappingReasonHoldPending = "HoldPending"
	// DPUHostMappingReasonHoldReleased is the DrainRequired=False reason while
	// the hold is released or the node effect is applied and DPF may still be
	// working.
	DPUHostMappingReasonHoldReleased = "HoldReleased"
	// DPUHostMappingReasonHoldDeleting is the DrainRequired=False reason while
	// the DPUNodeMaintenance is being deleted. Deleting it does not release
	// the hold.
	DPUHostMappingReasonHoldDeleting = "HoldDeleting"
	// DPUHostMappingReasonHoldSkipped is the DrainRequired=False reason when
	// the node effect was applied before this DPU was created, so DPF never
	// held it and its host may not have been drained.
	DPUHostMappingReasonHoldSkipped = "HoldSkipped"
	// DPUHostMappingReasonNoHold is the DrainRequired=False reason when no
	// DPUNodeMaintenance for the hold exists.
	DPUHostMappingReasonNoHold = "NoHold"

	// DPUHostMappingReasonUpToDate is the ReprovisionPending=False reason.
	DPUHostMappingReasonUpToDate = "UpToDate"
	// DPUHostMappingReasonOutdated is the ReprovisionPending=True reason when
	// DPF reports a drift code this API does not list.
	DPUHostMappingReasonOutdated = "Outdated"
	// The ReprovisionPending=True reasons copied from DPF's drift codes.
	DPUHostMappingReasonOutdatedBFB               = "OutdatedBFB"
	DPUHostMappingReasonOutdatedDPUFlavor         = "OutdatedDPUFlavor"
	DPUHostMappingReasonOutdatedSecureBoot        = "OutdatedSecureBoot"
	DPUHostMappingReasonOutdatedBlueFieldSoftware = "OutdatedBlueFieldSoftware"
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

// DPUHostMappingSpec names the DPF objects this mapping describes. Both live in
// the mapping's namespace. The operator sets the spec when it creates the
// object; it never changes.
// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="spec is immutable"
// +kubebuilder:validation:XValidation:rule="has(self.dpuName) || has(self.dpuNodeName)",message="dpuName or dpuNodeName is required"
type DPUHostMappingSpec struct {
	// DPUName is the DPU. Empty for a live DPUNode that has no DPU object.
	// +optional
	DPUName string `json:"dpuName,omitempty"`
	// DPUNodeName is the DPUNode the DPU belongs to.
	// +optional
	DPUNodeName string `json:"dpuNodeName,omitempty"`
}

// DPUHostMappingStatus is the host, tenant and node the DPU resolves to.
type DPUHostMappingStatus struct {
	// Cluster is the tenant cluster's ClusterDeployment name, read from the
	// Agent. Empty when the DPU cannot be attributed to a tenant.
	// +optional
	Cluster string `json:"cluster,omitempty"`
	// Serial is the DPU serial the host was found by.
	// +optional
	Serial string `json:"serial,omitempty"`
	// Host is the BareMetalHost name. It is kept from the Agent's BMH label
	// when the BareMetalHost object is gone.
	// +optional
	Host string `json:"host,omitempty"`
	// Node is the tenant node name; empty while the host is joining.
	// +optional
	Node string `json:"node,omitempty"`
	// DPUPhase is DPF's phase for the DPU, for example "OS Installing",
	// "Rebooting" or "Ready". It is empty for a row that has no DPU object.
	// +optional
	DPUPhase string `json:"dpuPhase,omitempty"`
	// BareMetalHostRef is the BareMetalHost that carries the DPU serial.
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
	// Conditions are Mapped, RebootRequired, DrainRequired and
	// ReprovisionPending. They are independent: a broken mapping never hides a
	// pending drain or reboot, and the reverse.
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
// +kubebuilder:printcolumn:name="Node",type=string,JSONPath=`.status.node`
// +kubebuilder:printcolumn:name="Mapped",type=string,JSONPath=".status.conditions[?(@.type==\"Mapped\")].status"
// +kubebuilder:printcolumn:name="Reason",type=string,JSONPath=".status.conditions[?(@.type==\"Mapped\")].reason"
// +kubebuilder:printcolumn:name="Reboot",type=string,JSONPath=".status.conditions[?(@.type==\"RebootRequired\")].status"
// +kubebuilder:printcolumn:name="Drain",type=string,JSONPath=".status.conditions[?(@.type==\"DrainRequired\")].status"
// +kubebuilder:printcolumn:name="DrainReason",type=string,JSONPath=".status.conditions[?(@.type==\"DrainRequired\")].reason",priority=1
// +kubebuilder:printcolumn:name="Reprovision",type=string,JSONPath=".status.conditions[?(@.type==\"ReprovisionPending\")].status",priority=1
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.dpuPhase`,priority=1
// +kubebuilder:printcolumn:name="DPUNode",type=string,JSONPath=`.spec.dpuNodeName`,priority=1
// +kubebuilder:printcolumn:name="Serial",type=string,JSONPath=`.status.serial`,priority=1
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// DPUHostMapping maps one DPU to the host, tenant and node it serves. The
// operator owns it: it lives next to its DPU, has the DPU's name, and is owned
// by the DPU. A live DPUNode with no DPU object gets a row named
// node-<dpunode>, owned by the DPUNode.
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
