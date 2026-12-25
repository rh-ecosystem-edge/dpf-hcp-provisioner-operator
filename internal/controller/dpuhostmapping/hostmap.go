package dpuhostmapping

import (
	"context"
	"fmt"
	"slices"
	"strconv"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	provisioningv1alpha1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	operatorv1alpha1 "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/api/v1alpha1"
	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/hostmapping"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	// Mapping states, exposed as the Mapped condition reason. mappedCondition
	// derives the condition status from the reason.
	ReasonSynced       = "Synced"
	ReasonUnmapped     = "Unmapped"
	ReasonAmbiguous    = "Ambiguous"
	ReasonAgentMissing = "AgentMissing"
	ReasonAgentUnbound = "AgentUnbound"
	ReasonInvalid      = "Invalid"
	ReasonNodeJoining  = "NodeJoining"
)

// SourceRef names a namespaced object the resolver selected.
type SourceRef = types.NamespacedName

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

// HoldState is the node-effect hold DPF has on one DPUNode, as DPF itself
// evaluates it.
type HoldState string

const (
	// HoldNone: no DPUNodeMaintenance for the hold exists.
	HoldNone HoldState = ""
	// HoldPending: DPF created the object but has not armed the hold yet.
	HoldPending HoldState = "Pending"
	// HoldArmed: the DPU is stopped before any disruptive step.
	HoldArmed HoldState = "Armed"
	// HoldReleased: the hold is released or the node effect is already applied;
	// DPF may still be working.
	HoldReleased HoldState = "Released"
	// HoldDeleting: the object is being deleted. That does not release the
	// hold: while requestors remain DPF parks the DPU.
	HoldDeleting HoldState = "Deleting"
	// HoldError: the annotation value cannot be parsed and DPF stops with an
	// error.
	HoldError HoldState = "Error"
)

// preferInstallation reports whether candidate should replace current: a DPU
// not being deleted wins, then the newer creation time, then the smaller name.
func preferInstallation(candidate, current *provisioningv1alpha1.DPU) bool {
	if candidateLive, currentLive := candidate.DeletionTimestamp.IsZero(), current.DeletionTimestamp.IsZero(); candidateLive != currentLive {
		return candidateLive
	}
	if !candidate.CreationTimestamp.Equal(&current.CreationTimestamp) {
		return current.CreationTimestamp.Before(&candidate.CreationTimestamp)
	}
	return candidate.Name < current.Name
}

// applyHold builds the hold and reprovision conditions. The
// DPUNodeMaintenance is kept in every state, so the hold condition can tell
// "DPF has not armed it yet" and "DPF released it" from "there is no hold".
func applyHold(
	obj *operatorv1alpha1.DPUHostMapping,
	maintenance *provisioningv1alpha1.DPUNodeMaintenance,
	dpu *provisioningv1alpha1.DPU,
) {
	hold := HoldNone
	holdValue := ""
	var holdRef *SourceRef
	holdOutlivesDPU := false
	if maintenance != nil {
		ref := SourceRef{Namespace: maintenance.Namespace, Name: maintenance.Name}
		holdRef = &ref
		holdValue = maintenance.Annotations[NodeEffectHoldAnnotation]
		hold = HoldOf(maintenance)
		// The object outlives this DPU's delete only when another requestor
		// keeps it alive; otherwise the DPU's own requestor goes with the DPU.
		if meta.IsStatusConditionTrue(maintenance.Status.Conditions, conditionNodeEffectApplied) && dpu != nil {
			holdOutlivesDPU = slices.ContainsFunc(
				maintenance.Spec.Requestor, func(requestor string) bool { return requestor != dpu.Name })
		}
	}
	obj.Status.HoldRef = mappedRef(provisioningv1alpha1.DPUNodeMaintenanceGroupVersionKind, holdRef)
	setCondition(obj, holdCondition(obj, hold, holdValue))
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
	listing []provisioningv1alpha1.DPUNode,
) (operatorv1alpha1.DPUHostMapping, error) {
	obj := projectionObject(device)
	obj.Status.DPUMode = string(device.Status.DPUMode)
	obj.Status.Serial = device.Spec.SerialNumber
	observed := observedSerial(device)
	if observed != "" {
		obj.Status.Serial = observed
	}
	applyInstallation(&obj, dpu)
	var node *provisioningv1alpha1.DPUNode
	if len(listing) == 1 {
		node = &listing[0]
		obj.Status.DPUNodeName = node.Name
	}

	bmh, reason, detail, err := r.resolveBMH(ctx, device, observed, listing)
	if err != nil {
		return operatorv1alpha1.DPUHostMapping{}, err
	}
	if bmh == nil {
		setMapped(&obj, reason, detail)
	} else if err := r.linkForBMH(ctx, &obj, bmh); err != nil {
		return obj, err
	}
	finishEntry(&obj, node)
	return obj, nil
}

func applyInstallation(obj *operatorv1alpha1.DPUHostMapping, dpu *provisioningv1alpha1.DPU) {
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
	return hostmapping.NormalizeSerial(*device.Status.SerialNumber)
}

func finishEntry(obj *operatorv1alpha1.DPUHostMapping, node *provisioningv1alpha1.DPUNode) {
	setCondition(obj, rebootCondition(node))
	if mappedReason(obj) == "" {
		setMapped(obj, ReasonSynced, "")
	}
	if obj.Status.TenantNodeName == "" && mappedReason(obj) == ReasonSynced {
		// Do not mask an incomplete mapping with NodeJoining.
		setMapped(obj, ReasonNodeJoining, "the Machine has no node yet")
	}
}

// liveSince returns DPF's own request time: the DPUNode condition
// RebootInProgress=True with reason WaitForExternalReboot, which the pinned
// DPF sets together with the annotation. Any other state of that condition
// (False/idle, another reason) is not a request time. The DPU's Rebooted=False
// condition is not used: it stays on a Ready DPU and its time does not move on
// a new request.
func liveSince(node *provisioningv1alpha1.DPUNode) (metav1.Time, bool) {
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
	ref := objectRef(bmh)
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
		return r.bindAgent(ctx, obj, &agents.Items[0])
	default:
		setMapped(obj, ReasonAmbiguous, "more than one Agent is linked to the BareMetalHost")
		return nil
	}
}

// bindAgent attributes a resolved Agent: tenant first, then the machine chain.
func (r *Reconciler) bindAgent(ctx context.Context, obj *operatorv1alpha1.DPUHostMapping, agent *unstructured.Unstructured) error {
	agentRef := objectRef(agent)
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
	return r.bindMachine(ctx, obj, agent)
}

// CAPA labels the Agent with the same namespaced AgentMachine reference
// that CAPI writes to Machine.spec.infrastructureRef. We only display this
// association and do not need to fetch the AgentMachine itself.
func (r *Reconciler) bindMachine(ctx context.Context, obj *operatorv1alpha1.DPUHostMapping, agent *unstructured.Unstructured) error {
	ref := infrastructureKey(agent)
	if ref.Name == "" {
		setMapped(obj, ReasonInvalid, "Agent has no namespaced agentMachineRef")
		return nil
	}
	agents, err := r.agentsForInfrastructure(ctx, ref)
	if err != nil {
		return err
	}
	if len(agents) != 1 || objectRef(&agents[0]) != objectRef(agent) {
		setMapped(obj, ReasonAmbiguous, "AgentMachine reference does not identify a unique Agent")
		return nil
	}
	machines := newUnstructuredList(machineGVK)
	if err := r.List(ctx, machines, client.MatchingFields{infrastructureIndexField: ref.String()}); err != nil {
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
		machineRef := objectRef(machine)
		infraGVK := schema.FromAPIVersionAndKind(nestedString(machine.Object, "spec", "infrastructureRef", "apiVersion"), agentMachineGK.Kind)
		obj.Status.AgentMachineRef = mappedRef(infraGVK, &ref)
		obj.Status.MachineRef = mappedRef(machineGVK, &machineRef)
		obj.Status.TenantNodeName = nestedString(machine.Object, "status", "nodeRef", "name")
	default:
		setMapped(obj, ReasonAmbiguous, fmt.Sprintf("multiple Machines reference AgentMachine %s", ref))
	}
	return nil
}

// setMapped records the Mapped condition. An empty reason means healthy until
// finishEntry turns it into Synced.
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

// setCondition upserts without stamping a transition time. The projector fills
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

func objectRef(obj client.Object) SourceRef {
	return client.ObjectKeyFromObject(obj)
}

// HoldOf evaluates the hold the way DPF does.
func HoldOf(maintenance *provisioningv1alpha1.DPUNodeMaintenance) HoldState {
	if maintenance == nil {
		return HoldNone
	}
	// The applied condition wins: from then on DPF ignores the hold, so a
	// deletion started afterwards finishes on its own at Node Effect Removal
	// and is not a stuck object.
	if meta.IsStatusConditionTrue(maintenance.Status.Conditions, conditionNodeEffectApplied) {
		return HoldReleased
	}
	if !maintenance.DeletionTimestamp.IsZero() {
		return HoldDeleting
	}
	value, ok := maintenance.Annotations[NodeEffectHoldAnnotation]
	if !ok {
		return HoldPending
	}
	hold, err := strconv.ParseBool(value)
	switch {
	case err != nil:
		return HoldError
	case hold:
		return HoldArmed
	default:
		return HoldReleased
	}
}

// HoldMaintenanceName is the DPUNodeMaintenance DPF creates for the hold.
func HoldMaintenanceName(dpuNode string) string {
	return dpuNode + HoldSuffix
}

// IsLiveRequest reports whether a DPUNode currently asks for an external host
// reboot. DPF signals this with the external method plus the annotation on the
// DPUNode; the documented recovery flow is a manual power cycle followed by
// removing that annotation. DPF also sets RebootInProgress=True with reason
// WaitForExternalReboot, but the annotation is what the recovery flow removes,
// so it alone decides.
func IsLiveRequest(node *provisioningv1alpha1.DPUNode) bool {
	if node == nil || !node.DeletionTimestamp.IsZero() {
		return false
	}
	if node.Spec.NodeRebootMethod == nil || node.Spec.NodeRebootMethod.External == nil {
		return false
	}
	_, ok := node.Annotations[provisioningv1alpha1.DPUNodeExternalRebootRequiredAnnotation]
	return ok
}
