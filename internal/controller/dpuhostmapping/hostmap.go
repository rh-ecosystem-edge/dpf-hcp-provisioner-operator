package dpuhostmapping

import (
	"context"
	"fmt"
	"slices"
	"strings"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	provisioningv1alpha1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	operatorv1alpha1 "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/api/v1alpha1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	// Mapping states, exposed as the Mapped condition reason. setMapped derives
	// the condition status from the reason.
	ReasonSynced       = "Synced"
	ReasonUnmapped     = "Unmapped"
	ReasonAmbiguous    = "Ambiguous"
	ReasonAgentMissing = "AgentMissing"
	ReasonAgentUnbound = "AgentUnbound"
	ReasonInvalid      = "Invalid"
	ReasonNodeJoining  = "NodeJoining"
)

const (
	// BMHDPUNodeAnnotation is the explicit server association on a
	// BareMetalHost. Its value is <namespace>/<name> of the DPUNode. A present
	// but malformed value is invalid; it never enables the firmware fallback.
	BMHDPUNodeAnnotation = "host.dpu.hcp.io/dpu-node"
)

const (
	// NodeEffectHoldAnnotation arms and releases the node-effect hold on a
	// DPUNodeMaintenance. DPF writes "true" when the annotation is absent and
	// then waits until strconv.ParseBool reads false. A value that is already
	// false when DPF first looks is never overwritten, so a pre-set false
	// bypasses the hold; an unparsable value stops DPF with an error.
	NodeEffectHoldAnnotation = "provisioning.dpu.nvidia.com/wait-for-external-nodeeffect"
	// HoldSuffix names the DPUNodeMaintenance DPF creates for the node-effect
	// hold: <dpuNode>-hold.
	HoldSuffix = "-hold"

	// conditionNodeEffectApplied is the DPUNodeMaintenance condition DPF sets
	// once the node effect is applied. From then on DPF returns before reading
	// the hold annotation.
	conditionNodeEffectApplied = string(provisioningv1alpha1.ConditionNodeEffectApplied)

	// ReasonWaitForExternalReboot is the DPUNode RebootInProgress=True reason
	// DPF sets while it waits for an external reboot. The pinned DPF sets it
	// together with the DPUNode annotation; its LastTransitionTime is DPF's
	// request time.
	ReasonWaitForExternalReboot = "WaitForExternalReboot"
)

// NormalizeSerial trims whitespace and upper-cases a DPU serial so the host BMC
// and DPF spellings compare equal.
func NormalizeSerial(s string) string {
	return strings.ToUpper(strings.TrimSpace(s))
}

// DPUNodeClaim reads the explicit association from a BMH. present reports
// whether the annotation exists at all, so a caller can tell an absent
// annotation (firmware fallback allowed) from a present but malformed one
// (invalid, no fallback). The value must be <namespace>/<name>.
func DPUNodeClaim(annotations map[string]string) (namespace, name string, present bool) {
	value, present := annotations[BMHDPUNodeAnnotation]
	if !present {
		return "", "", false
	}
	value = strings.TrimSpace(value)
	if strings.Count(value, "/") != 1 {
		return "", "", true
	}
	namespace, name, _ = strings.Cut(value, "/")
	namespace, name = strings.TrimSpace(namespace), strings.TrimSpace(name)
	if namespace == "" || name == "" {
		return "", "", true
	}
	return namespace, name, true
}

// NICSerials returns the normalized serials of the NIC firmware components.
// Only component names prefixed with "nic:" count. The whole suffix is the
// serial: HFC does not distinguish a real serial from an Ironic resource ID,
// so callers must accept only an exact match to a serial observed on a
// DPUDevice and never infer a card from a slot, a prefix or a sibling.
func NICSerials(components []bmov1alpha1.FirmwareComponentStatus) []string {
	var out []string
	for _, component := range components {
		if serial, ok := nicSerial(component.Component); ok {
			out = append(out, serial)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// nicSerial parses one NIC firmware component name. The whole suffix is the
// serial: HFC does not distinguish a real serial from an Ironic resource ID.
func nicSerial(component string) (string, bool) {
	name := strings.TrimSpace(component)
	serial, ok := strings.CutPrefix(name, bmov1alpha1.NICComponentPrefix)
	if !ok {
		return "", false
	}
	serial = NormalizeSerial(serial)
	return serial, serial != ""
}

// preferDPU reports whether candidate should replace current: a DPU that is
// not being deleted wins, then the newer creation time, then the smaller name.
func preferDPU(candidate, current *provisioningv1alpha1.DPU) bool {
	if candidate.DeletionTimestamp.IsZero() != current.DeletionTimestamp.IsZero() {
		return candidate.DeletionTimestamp.IsZero()
	}
	if !candidate.CreationTimestamp.Equal(&current.CreationTimestamp) {
		return current.CreationTimestamp.Before(&candidate.CreationTimestamp)
	}
	return candidate.Name < current.Name
}

// applyHold keeps the maintenance reference until DPF removes the object.
func applyHold(
	obj *operatorv1alpha1.DPUHostMapping,
	maintenance *provisioningv1alpha1.DPUNodeMaintenance,
	dpu *provisioningv1alpha1.DPU,
) {
	obj.Status.HoldRef = nil
	holdOutlivesDPU := false
	if maintenance != nil {
		ref := objectKey(maintenance)
		obj.Status.HoldRef = mappedRef(provisioningv1alpha1.DPUNodeMaintenanceGroupVersionKind, &ref)
		// The object outlives this DPU's delete only when another requestor
		// keeps it alive; otherwise the DPU's own requestor goes with the DPU.
		if meta.IsStatusConditionTrue(maintenance.Status.Conditions, conditionNodeEffectApplied) && dpu != nil {
			holdOutlivesDPU = slices.ContainsFunc(
				maintenance.Spec.Requestor, func(requestor string) bool { return requestor != dpu.Name })
		}
	}
	setCondition(obj, holdCondition(obj, maintenance))
	var outdated *provisioningv1alpha1.DPUOutdated
	if dpu != nil {
		outdated = dpu.Status.Outdated
	}
	setCondition(obj, reprovisionCondition(obj, outdated, holdOutlivesDPU))
}

// mapDevice resolves one card. Its DPUNode, when exactly one lists it, gives
// the explicit association and the signals; its DPU, when one exists, gives
// the phase and the outdated state. Neither is needed to find the server from
// firmware inventory.
func (r *Reconciler) mapDevice(
	ctx context.Context,
	device *provisioningv1alpha1.DPUDevice,
	dpu *provisioningv1alpha1.DPU,
	nodes []provisioningv1alpha1.DPUNode,
) (operatorv1alpha1.DPUHostMapping, error) {
	obj := newMapping(device)
	obj.Status.DPUMode = string(device.Status.DPUMode)
	obj.Status.Serial = device.Spec.SerialNumber
	observed := observedSerial(device)
	if observed != "" {
		obj.Status.Serial = observed
	}
	applyDPU(&obj, dpu)
	var node *provisioningv1alpha1.DPUNode
	if len(nodes) == 1 {
		node = &nodes[0]
		obj.Status.DPUNodeName = node.Name
	}

	bmh, reason, detail, err := r.resolveBMH(ctx, device, observed, nodes)
	if err != nil {
		return operatorv1alpha1.DPUHostMapping{}, err
	}
	if bmh == nil {
		setMapped(&obj, reason, detail)
	} else if err := r.linkForBMH(ctx, &obj, bmh); err != nil {
		return obj, err
	}
	finishMapping(&obj, node)
	return obj, nil
}

func applyDPU(obj *operatorv1alpha1.DPUHostMapping, dpu *provisioningv1alpha1.DPU) {
	if dpu != nil {
		obj.Status.DPUName = dpu.Name
		obj.Status.DPUPhase = string(dpu.Status.Phase)
	}
	setCondition(obj, rebootFailedCondition(dpu))
}

// observedSerial is the serial DPF read from the card, normalized. The spec
// serial is what someone expected, not evidence.
func observedSerial(device *provisioningv1alpha1.DPUDevice) string {
	if device.Status.SerialNumber == nil {
		return ""
	}
	return NormalizeSerial(*device.Status.SerialNumber)
}

func finishMapping(obj *operatorv1alpha1.DPUHostMapping, node *provisioningv1alpha1.DPUNode) {
	setCondition(obj, rebootCondition(node))
	reason := mappedReason(obj)
	if reason == "" {
		reason = ReasonSynced
		setMapped(obj, reason, "")
	}
	if obj.Status.TenantNodeName == "" && reason == ReasonSynced {
		// Do not mask an incomplete mapping with NodeJoining.
		setMapped(obj, ReasonNodeJoining, "the Machine has no node yet")
	}
}

// externalRebootRequestTime returns DPF's own request time: the DPUNode
// condition RebootInProgress=True with reason WaitForExternalReboot, which the
// pinned DPF sets together with the annotation. Any other state of that
// condition (False/idle, another reason) is not a request time. The DPU's
// Rebooted=False condition is not used: it stays on a Ready DPU and its time
// does not move on a new request.
func externalRebootRequestTime(node *provisioningv1alpha1.DPUNode) (metav1.Time, bool) {
	condition := meta.FindStatusCondition(node.Status.Conditions, string(provisioningv1alpha1.DPUNodeConditionRebootInProgress))
	if condition == nil ||
		condition.Status != metav1.ConditionTrue ||
		condition.Reason != ReasonWaitForExternalReboot ||
		condition.LastTransitionTime.IsZero() {
		return metav1.Time{}, false
	}
	return condition.LastTransitionTime, true
}

// Both host lookup paths use the same Agent and Machine references.
func (r *Reconciler) linkForBMH(ctx context.Context, obj *operatorv1alpha1.DPUHostMapping, bmh *bmov1alpha1.BareMetalHost) error {
	ref := objectKey(bmh)
	obj.Status.BareMetalHostRef = mappedRef(bmhGVK, &ref)
	agents := newUnstructuredList(agentGVK)
	if err := r.List(ctx, agents, client.InNamespace(bmh.Namespace), client.MatchingFields{agentBMHIndexField: bmh.Name}); err != nil {
		return err
	}
	switch len(agents.Items) {
	case 0:
		setMapped(obj, ReasonAgentMissing, "no Agent is linked to the BareMetalHost")
		return nil
	case 1:
		return r.linkAgent(ctx, obj, &agents.Items[0])
	default:
		setMapped(obj, ReasonAmbiguous, "more than one Agent is linked to the BareMetalHost")
		return nil
	}
}

// linkAgent attributes a resolved Agent: tenant first, then the machine chain.
func (r *Reconciler) linkAgent(ctx context.Context, obj *operatorv1alpha1.DPUHostMapping, agent *unstructured.Unstructured) error {
	agentRef := objectKey(agent)
	obj.Status.AgentRef = mappedRef(agentGVK, &agentRef)
	// The namespace is not checked. On HyperShift the Agent lives in
	// HostedCluster.spec.platform.agent.agentNamespace, often a shared hardware
	// namespace, while cluster-api-provider-agent copies the ClusterDeployment
	// reference from the AgentCluster in the hosted control-plane namespace.
	obj.Status.Cluster = nestedString(agent.Object, "spec", "clusterDeploymentName", "name")
	if obj.Status.Cluster == "" {
		setMapped(obj, ReasonAgentUnbound, "Agent is not bound to a cluster")
		return nil
	}
	return r.linkMachine(ctx, obj, agent)
}

// CAPA labels the Agent with the same namespaced AgentMachine reference
// that CAPI writes to Machine.spec.infrastructureRef. We only display this
// association and do not need to fetch the AgentMachine itself.
func (r *Reconciler) linkMachine(ctx context.Context, obj *operatorv1alpha1.DPUHostMapping, agent *unstructured.Unstructured) error {
	ref := agentMachineKey(agent)
	if ref.Name == "" {
		setMapped(obj, ReasonInvalid, "Agent has no namespaced agentMachineRef")
		return nil
	}
	agents, err := r.agentsForAgentMachine(ctx, ref)
	if err != nil {
		return err
	}
	if len(agents) != 1 || objectKey(&agents[0]) != objectKey(agent) {
		setMapped(obj, ReasonAmbiguous, "AgentMachine reference does not identify a unique Agent")
		return nil
	}
	machines := newUnstructuredList(machineGVK)
	if err := r.List(ctx, machines, client.MatchingFields{agentMachineIndexField: ref.String()}); err != nil {
		return err
	}
	switch len(machines.Items) {
	case 0:
		setMapped(obj, ReasonInvalid, fmt.Sprintf("no Machine references AgentMachine %s", ref))
	case 1:
		machine := &machines.Items[0]
		// CAPA sets providerID after reserving the Agent. A different ID
		// indicates a stale reference during reassignment.
		if id := nestedString(machine.Object, "spec", "providerID"); id != "" && id != "agent://"+agent.GetName() {
			setMapped(obj, ReasonInvalid, "Machine provider ID does not match the Agent")
			return nil
		}
		machineRef := objectKey(machine)
		agentMachineGVK := schema.FromAPIVersionAndKind(nestedString(machine.Object, "spec", "infrastructureRef", "apiVersion"), agentMachineGK.Kind)
		obj.Status.AgentMachineRef = mappedRef(agentMachineGVK, &ref)
		obj.Status.MachineRef = mappedRef(machineGVK, &machineRef)
		obj.Status.TenantNodeName = nestedString(machine.Object, "status", "nodeRef", "name")
	default:
		setMapped(obj, ReasonAmbiguous, fmt.Sprintf("multiple Machines reference AgentMachine %s", ref))
	}
	return nil
}

// setMapped records the Mapped condition. An empty reason means healthy until
// finishMapping turns it into Synced.
func setMapped(obj *operatorv1alpha1.DPUHostMapping, reason, detail string) {
	status := metav1.ConditionFalse
	switch reason {
	case ReasonSynced:
		status = metav1.ConditionTrue
	case ReasonNodeJoining, ReasonAgentUnbound:
		status = metav1.ConditionUnknown
	}
	if detail == "" && reason == ReasonSynced {
		host := ""
		if ref := obj.Status.BareMetalHostRef; ref != nil {
			host = ref.Name
		}
		detail = fmt.Sprintf("host %s is node %s in cluster %s",
			host, obj.Status.TenantNodeName, obj.Status.Cluster)
	}
	setCondition(obj, metav1.Condition{
		Type:    operatorv1alpha1.DPUHostMappingConditionMapped,
		Status:  status,
		Reason:  reason,
		Message: detail,
	})
}

func mappedReason(obj *operatorv1alpha1.DPUHostMapping) string {
	if condition := meta.FindStatusCondition(obj.Status.Conditions, operatorv1alpha1.DPUHostMappingConditionMapped); condition != nil {
		return condition.Reason
	}
	return ""
}

// setCondition upserts without stamping a transition time. The reconciler fills
// it from the current object so an unchanged condition does not cause a write.
func setCondition(obj *operatorv1alpha1.DPUHostMapping, condition metav1.Condition) {
	for i := range obj.Status.Conditions {
		if obj.Status.Conditions[i].Type == condition.Type {
			obj.Status.Conditions[i] = condition
			return
		}
	}
	obj.Status.Conditions = append(obj.Status.Conditions, condition)
}

// hfcOwnedByBMH reports whether hfc names this BMH as an owner. BMO creates
// HostFirmwareComponents with controllerutil.SetOwnerReference, which leaves
// ownerReferences[].controller unset, so metav1.IsControlledBy rejects every
// real object. Match the BMH group, kind, name and current UID instead; a
// stale UID belongs to a previous BMH with the same name.
func hfcOwnedByBMH(hfc *bmov1alpha1.HostFirmwareComponents, bmh *bmov1alpha1.BareMetalHost) bool {
	for _, ref := range hfc.OwnerReferences {
		if ref.Name != bmh.Name || ref.UID != bmh.UID || ref.Kind != bmhGVK.Kind {
			continue
		}
		gv, err := schema.ParseGroupVersion(ref.APIVersion)
		if err != nil || gv.Group != bmhGVK.Group {
			continue
		}
		return true
	}
	return false
}

func objectKey(obj client.Object) types.NamespacedName {
	return client.ObjectKeyFromObject(obj)
}

// HoldMaintenanceName is the DPUNodeMaintenance DPF creates for the hold.
func HoldMaintenanceName(dpuNode string) string {
	return dpuNode + HoldSuffix
}

// ExternalRebootRequested reports whether a DPUNode currently asks for an
// external host reboot. DPF signals this with the external method plus the
// annotation on the DPUNode; the administrator acknowledges the requested
// operation by removing that annotation. DPF also sets
// RebootInProgress=True with reason WaitForExternalReboot, but the annotation
// is what the recovery flow removes, so it alone decides.
func ExternalRebootRequested(node *provisioningv1alpha1.DPUNode) bool {
	if node == nil || !node.DeletionTimestamp.IsZero() {
		return false
	}
	if node.Spec.NodeRebootMethod == nil || node.Spec.NodeRebootMethod.External == nil {
		return false
	}
	_, ok := node.Annotations[provisioningv1alpha1.DPUNodeExternalRebootRequiredAnnotation]
	return ok
}
