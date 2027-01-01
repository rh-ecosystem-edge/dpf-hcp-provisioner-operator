package dpuhostmapping

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"unicode/utf8"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	provisioningv1alpha1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	operatorv1alpha1 "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/api/v1alpha1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
)

const (
	rebootRequestedMessage = "Check DPUNode.status.rebootMethod for the required host operation. " +
		"Only after verifying completion, remove the " + provisioningv1alpha1.DPUNodeExternalRebootRequiredAnnotation +
		" annotation from the DPUNode."

	// metav1.Condition limits message length in Unicode code points.
	maxConditionMessage = 32768

	// maxHoldValueInMessage bounds the raw annotation value echoed into a
	// condition message. The CRD caps a message at 32768 characters, and an
	// annotation can be much larger.
	maxHoldValueInMessage = 200

	// armedMessage opens the armed message.
	armedMessage = "DPF is holding this DPU before any disruptive work."
)

var (
	bmhGVK = bmov1alpha1.GroupVersion.WithKind("BareMetalHost")

	// DPF's free-form reason must fit the Kubernetes condition reason schema.
	validRebootReason = regexp.MustCompile(`^[A-Za-z]([A-Za-z0-9_,:]*[A-Za-z0-9_])?$`)

	// outdatedReasons are DPF's drift codes the API publishes as they are.
	outdatedReasons = []string{
		provisioningv1alpha1.DPUOutdatedReasonBFB,
		provisioningv1alpha1.DPUOutdatedReasonDPUFlavor,
		provisioningv1alpha1.DPUOutdatedReasonSecureBoot,
		provisioningv1alpha1.DPUOutdatedReasonBlueFieldSoftware,
	}
)

// createMapping creates the object, then writes its status: the status
// subresource ignores status on create.
func (r *Reconciler) createMapping(ctx context.Context, want operatorv1alpha1.DPUHostMapping) error {
	obj := want.DeepCopy()
	if err := r.Create(ctx, obj); err != nil {
		if apierrors.IsAlreadyExists(err) {
			// The cache has not seen it yet; the next run updates it.
			return nil
		}
		return err
	}
	obj.Status = r.mappingStatus(want.Status, nil, obj.Generation)
	return r.Status().Update(ctx, obj)
}

// updateMapping brings an existing object to the desired mapping. An object
// with a different immutable spec is left alone: the name is occupied, and
// deleting it could destroy someone else's object. The mapping watch
// reconciles again when it goes away.
func (r *Reconciler) updateMapping(ctx context.Context, got *operatorv1alpha1.DPUHostMapping, want operatorv1alpha1.DPUHostMapping) error {
	if !equality.Semantic.DeepEqual(got.Spec, want.Spec) {
		// If the device named by the conflicting spec is gone, the object is an
		// orphan and can be removed. This is also the recovery path after a
		// controller restart, when the absent device produces no watch event.
		if got.Spec.DPUDeviceName != "" {
			var device provisioningv1alpha1.DPUDevice
			err := r.reader().Get(ctx, types.NamespacedName{
				Namespace: got.Namespace, Name: got.Spec.DPUDeviceName,
			}, &device)
			if apierrors.IsNotFound(err) {
				return client.IgnoreNotFound(r.Delete(ctx, got, client.Preconditions{UID: &got.UID}))
			}
			if err != nil {
				return err
			}
		}
		log.FromContext(ctx).Info("DPUHostMapping name is occupied by an object with a different spec; leaving it untouched",
			"object", objectKey(got), "spec", got.Spec.DPUDeviceName, "want", want.Spec.DPUDeviceName)
		return nil
	}
	if !equality.Semantic.DeepEqual(got.OwnerReferences, want.OwnerReferences) {
		got.OwnerReferences = want.OwnerReferences
		if err := r.Update(ctx, got); err != nil {
			return err
		}
	}
	status := r.mappingStatus(want.Status, got.Status.Conditions, got.Generation)
	if equality.Semantic.DeepEqual(got.Status, status) {
		return nil
	}
	got.Status = status
	return r.Status().Update(ctx, got)
}

// newMapping places a card's mapping next to its DPUDevice, under the
// device's name and owned by it: deleting the DPU keeps the mapping, deleting
// the device garbage-collects it.
func newMapping(device *provisioningv1alpha1.DPUDevice) operatorv1alpha1.DPUHostMapping {
	var obj operatorv1alpha1.DPUHostMapping
	obj.Namespace, obj.Name = device.Namespace, device.Name
	obj.Spec.DPUDeviceName = device.Name
	if device.UID != "" {
		// No blockOwnerDeletion: it would need update on the device's finalizers.
		obj.OwnerReferences = []metav1.OwnerReference{{
			APIVersion: provisioningv1alpha1.DPUDeviceGroupVersionKind.GroupVersion().String(),
			Kind:       provisioningv1alpha1.DPUDeviceGroupVersionKind.Kind,
			Name:       device.Name,
			UID:        device.UID,
		}}
	}
	return obj
}

// mappingStatus builds the status for a mapping. current holds the conditions
// already on the object; a condition whose status is unchanged keeps its
// lastTransitionTime, so an unchanged mapping compares equal and is not
// written.
func (r *Reconciler) mappingStatus(
	status operatorv1alpha1.DPUHostMappingStatus,
	current []metav1.Condition,
	generation int64,
) operatorv1alpha1.DPUHostMappingStatus {
	now := r.now()
	// A Machine can name a Node even when a later check fails. Keep the
	// resolved references for diagnosis, but publish only a synced drain target.
	if mapped := meta.FindStatusCondition(status.Conditions, operatorv1alpha1.DPUHostMappingConditionMapped); mapped == nil ||
		mapped.Status != metav1.ConditionTrue || mapped.Reason != ReasonSynced {
		status.TenantNodeName = ""
	}
	for i := range status.Conditions {
		condition := status.Conditions[i]
		condition.ObservedGeneration = generation
		if condition.Type == operatorv1alpha1.DPUHostMappingConditionReprovisionPending {
			condition = stableTransition(condition, current, now)
		} else {
			condition = withTransition(condition, current, now)
		}
		status.Conditions[i] = condition
	}
	return status
}

func mappedRef(gvk schema.GroupVersionKind, ref *types.NamespacedName) *operatorv1alpha1.MappedObjectReference {
	if ref == nil {
		return nil
	}
	return &operatorv1alpha1.MappedObjectReference{
		APIVersion: gvk.GroupVersion().String(),
		Kind:       gvk.Kind,
		Namespace:  ref.Namespace,
		Name:       ref.Name,
	}
}

// rebootCondition is independent of the mapping health. While DPF asks for a
// reboot, lastTransitionTime is DPF's own request time when DPF records one;
// otherwise withTransition stamps when the reconciler first saw the request.
func rebootCondition(node *provisioningv1alpha1.DPUNode) metav1.Condition {
	condition := metav1.Condition{
		Type:   operatorv1alpha1.DPUHostMappingConditionRebootRequired,
		Status: metav1.ConditionFalse,
		Reason: operatorv1alpha1.DPUHostMappingReasonNoRebootRequested,
	}
	if !ExternalRebootRequested(node) {
		return condition
	}
	condition.Status = metav1.ConditionTrue
	condition.Reason = operatorv1alpha1.DPUHostMappingReasonExternalRebootRequested
	condition.Message = rebootRequestedMessage
	if since, ok := externalRebootRequestTime(node); ok {
		condition.LastTransitionTime = since.Rfc3339Copy()
	}
	return condition
}

func rebootFailedCondition(dpu *provisioningv1alpha1.DPU) metav1.Condition {
	condition := metav1.Condition{
		Type:   operatorv1alpha1.DPUHostMappingConditionRebootFailed,
		Status: metav1.ConditionFalse,
		Reason: "NoRebootFailure",
	}
	if dpu == nil || dpu.Status.RebootStatus == nil || dpu.Status.RebootStatus.Phase != provisioningv1alpha1.RebootStatusFailed {
		return condition
	}
	reason := dpu.Status.RebootStatus.Reason
	if reason == "" {
		reason = "RebootFailed"
	}
	condition.Status = metav1.ConditionTrue
	condition.Reason = reason
	if len(reason) > 1024 || !validRebootReason.MatchString(reason) {
		condition.Reason = "RebootFailed"
	}
	condition.Message = "Check the DPU's status.rebootStatus and verify host power before retrying."
	return condition
}

// holdCondition reports the hold even when the worker is unknown.
// The worker mapping only affects the drain guidance for an armed hold.
func holdCondition(obj *operatorv1alpha1.DPUHostMapping, maintenance *provisioningv1alpha1.DPUNodeMaintenance) metav1.Condition {
	condition := metav1.Condition{
		Type:   operatorv1alpha1.DPUHostMappingConditionProvisioningOnHold,
		Status: metav1.ConditionFalse,
	}
	if maintenance == nil {
		condition.Reason = operatorv1alpha1.DPUHostMappingReasonNoHold
		return condition
	}

	// A false annotation releases the hold. Once DPF applies the node effect,
	// the hold stays released even during deletion or if the annotation changes.
	condition.Reason = operatorv1alpha1.DPUHostMappingReasonHoldReleased
	condition.Message = "The hold is released or the maintenance is applied, and DPF may still be working on this host. " +
		"Keep the node cordoned until the DPU is Ready."
	if meta.IsStatusConditionTrue(maintenance.Status.Conditions, conditionNodeEffectApplied) {
		return condition
	}
	name := holdRefString(obj.Status.HoldRef)
	if !maintenance.DeletionTimestamp.IsZero() {
		condition.Reason = operatorv1alpha1.DPUHostMappingReasonHoldDeleting
		condition.Message = fmt.Sprintf(
			"DPUNodeMaintenance %s is being deleted and will not clear on its own while requestors remain: "+
				"DPF skips the deletion and the DPU stays parked in DPUNodeMaintenanceDeleting. Drain the host, "+
				"then remove this DPU from the maintenance's requestors or delete the DPU; DPF then finishes the "+
				"deletion and creates a new hold for the replacement, which is released normally.",
			name)
		return condition
	}
	value, present := maintenance.Annotations[NodeEffectHoldAnnotation]
	if !present {
		condition.Reason = operatorv1alpha1.DPUHostMappingReasonHoldPending
		condition.Message = fmt.Sprintf(
			"DPF created DPUNodeMaintenance %s but has not armed the hold yet. "+
				"Do not set %s=false now: DPF never overwrites a value that is already false, so it would bypass the hold.",
			name, NodeEffectHoldAnnotation)
		return condition
	}
	armed, err := strconv.ParseBool(value)
	switch {
	case err != nil:
		condition.Status = metav1.ConditionUnknown
		condition.Reason = operatorv1alpha1.DPUHostMappingReasonHoldError
		condition.Message = fmt.Sprintf(
			"The %s value %s on DPUNodeMaintenance %s cannot be parsed as a boolean, so DPF stops at this hold "+
				"with an error and the hold state is unknown. Set %s=true to restore the hold; once this row reports "+
				"NodeEffectHold, follow its drain guidance before any release.",
			NodeEffectHoldAnnotation, quotedHoldValue(value), name, NodeEffectHoldAnnotation)
	case armed:
		condition.Status = metav1.ConditionTrue
		condition.Reason = operatorv1alpha1.DPUHostMappingReasonNodeEffectHold
		condition.Message = armedMessage + " " + drainGuidance(obj)
	}
	return condition
}

func quotedHoldValue(value string) string {
	runes := []rune(value)
	if len(runes) > maxHoldValueInMessage {
		return fmt.Sprintf("%q (truncated)", string(runes[:maxHoldValueInMessage]))
	}
	return fmt.Sprintf("%q", value)
}

// drainGuidance tells a person which drain to confirm before the release.
// Only a Synced mapping names a Node; every other reason says what attribution
// can and cannot prove. A Synced mapping always has a cluster and a Node, so
// neither is re-checked here.
func drainGuidance(obj *operatorv1alpha1.DPUHostMapping) string {
	release := fmt.Sprintf("%s=false on DPUNodeMaintenance %s", NodeEffectHoldAnnotation, holdRefString(obj.Status.HoldRef))
	switch mappedReason(obj) {
	case ReasonSynced:
		return fmt.Sprintf("Confirm that node %s in cluster %s is drained, then release the hold by setting %s.",
			obj.Status.TenantNodeName, obj.Status.Cluster, release)
	case ReasonAgentUnbound, ReasonUnmapped:
		return "No tenant Node was identified. Before releasing the hold, resolve the mapping and follow its drain guidance, " +
			"independently identify and drain the affected Node, or confirm the server is unused. To release the hold, set " + release + "."
	case ReasonAmbiguous:
		return "The host's attribution conflicts, and a tenant Node may run here. " +
			"Resolve the conflict, or identify and drain that Node out of band, then release the hold by setting " +
			release + "."
	default:
		// Invalid, AgentMissing or NodeJoining. A broken Machine link keeps
		// the cluster the chain resolved, so the hint can name it.
		return "A tenant Node may run on this host" + clusterHint(obj) + "; identify and drain it out of band, " +
			"then release the hold by setting " + release + "."
	}
}

func clusterHint(obj *operatorv1alpha1.DPUHostMapping) string {
	if obj.Status.Cluster == "" {
		return ""
	}
	return " (cluster " + obj.Status.Cluster + ")"
}

// holdRefString formats a mapped reference as namespace/name.
func holdRefString(ref *operatorv1alpha1.MappedObjectReference) string {
	if ref == nil {
		return ""
	}
	return ref.Namespace + "/" + ref.Name
}

// reprovisionCondition reports an outdated DPU. Under OnDelete nothing happens
// until the DPU object is deleted, so the mapping is the warning that a drain
// is needed before that delete. When the hold object is already applied, a
// replacement DPU would not be held at all, and the message says so.
func reprovisionCondition(
	obj *operatorv1alpha1.DPUHostMapping,
	outdated *provisioningv1alpha1.DPUOutdated,
	holdOutlivesDPU bool,
) metav1.Condition {
	if outdated == nil {
		return metav1.Condition{
			Type:   operatorv1alpha1.DPUHostMappingConditionReprovisionPending,
			Status: metav1.ConditionFalse,
			Reason: operatorv1alpha1.DPUHostMappingReasonUpToDate,
		}
	}
	reason := outdated.Reason
	if !slices.Contains(outdatedReasons, reason) {
		reason = operatorv1alpha1.DPUHostMappingReasonOutdated
	}
	message := outdated.Message
	var warning string
	if holdOutlivesDPU {
		warning = fmt.Sprintf(
			"Warning: DPUNodeMaintenance %s already has its node effect applied and stays while requestors remain. "+
				"Deleting this DPU now lets its replacement skip the hold; drain the host before deleting the DPU.",
			holdRefString(obj.Status.HoldRef))
		if message != "" {
			warning = " " + warning
		}
	}
	// Reserve space for the full drain warning before truncating DPF's text.
	if available := maxConditionMessage - utf8.RuneCountInString(warning); utf8.RuneCountInString(message) > available {
		message = fmt.Sprintf("%.*s…", available-1, message)
	}
	condition := metav1.Condition{
		Type:    operatorv1alpha1.DPUHostMappingConditionReprovisionPending,
		Status:  metav1.ConditionTrue,
		Reason:  reason,
		Message: message + warning,
	}
	if !outdated.TimeStamp.IsZero() {
		condition.LastTransitionTime = outdated.TimeStamp.Rfc3339Copy()
	}
	return condition
}

// withTransition fills lastTransitionTime when the condition does not carry
// one: unchanged status keeps the current time, a change takes now.
func withTransition(want metav1.Condition, current []metav1.Condition, now metav1.Time) metav1.Condition {
	if !want.LastTransitionTime.IsZero() {
		return want
	}
	want.LastTransitionTime = now
	if previous := meta.FindStatusCondition(current, want.Type); previous != nil && previous.Status == want.Status {
		want.LastTransitionTime = previous.LastTransitionTime
	}
	return want
}

// stableTransition keeps the current lastTransitionTime while the status is
// unchanged, even when want carries a source time. DPF resets its drift time
// when the drift code changes; the condition did not transition then.
func stableTransition(want metav1.Condition, current []metav1.Condition, now metav1.Time) metav1.Condition {
	if previous := meta.FindStatusCondition(current, want.Type); previous != nil &&
		previous.Status == want.Status && !previous.LastTransitionTime.IsZero() {
		want.LastTransitionTime = previous.LastTransitionTime
		return want
	}
	return withTransition(want, current, now)
}
