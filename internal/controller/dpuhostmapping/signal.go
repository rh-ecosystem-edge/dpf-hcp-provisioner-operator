package dpuhostmapping

import (
	"strconv"
	"time"

	provisioningv1alpha1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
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

	// skipSlack absorbs clock skew and second-granularity timestamps when the
	// DPU creation time is compared with the applied time.
	skipSlack = 5 * time.Second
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
	// HoldSkipped: the node effect was applied before this DPU existed, so DPF
	// never held it.
	HoldSkipped HoldState = "Skipped"
	// HoldError: the annotation value cannot be parsed and DPF stops with an
	// error.
	HoldError HoldState = "Error"
)

// HoldOf evaluates the hold the way DPF does. dpuCreated is the creation time
// of the row's DPU, or nil when the row has no DPU object.
func HoldOf(maintenance *provisioningv1alpha1.DPUNodeMaintenance, dpuCreated *metav1.Time) HoldState {
	if maintenance == nil {
		return HoldNone
	}
	// The applied condition wins: from then on DPF ignores the hold, so a
	// deletion started afterwards finishes on its own at Node Effect Removal
	// and is not a stuck object.
	if applied, ok := NodeEffectAppliedAt(maintenance); ok {
		if dpuCreated != nil && !applied.IsZero() && dpuCreated.After(applied.Add(skipSlack)) {
			return HoldSkipped
		}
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

// NodeEffectAppliedAt reports whether DPF has applied the node effect of this
// DPUNodeMaintenance and when the condition last changed.
func NodeEffectAppliedAt(maintenance *provisioningv1alpha1.DPUNodeMaintenance) (metav1.Time, bool) {
	if maintenance == nil {
		return metav1.Time{}, false
	}
	condition := meta.FindStatusCondition(maintenance.Status.Conditions, conditionNodeEffectApplied)
	if condition == nil || condition.Status != metav1.ConditionTrue {
		return metav1.Time{}, false
	}
	return condition.LastTransitionTime, true
}

// HoldMaintenanceName is the DPUNodeMaintenance DPF creates for the hold.
func HoldMaintenanceName(dpuNode string) string {
	return dpuNode + HoldSuffix
}

// ReasonWaitForExternalReboot is the DPUNode RebootInProgress=True reason DPF
// sets while it waits for an external reboot. The pinned DPF sets it together
// with the DPUNode annotation; its LastTransitionTime is DPF's request time.
const ReasonWaitForExternalReboot = "WaitForExternalReboot"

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
