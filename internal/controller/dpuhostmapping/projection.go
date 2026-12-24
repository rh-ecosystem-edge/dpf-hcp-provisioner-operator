package dpuhostmapping

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	provisioningv1alpha1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	operatorv1alpha1 "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/api/v1alpha1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	clusterLabel = "host.dpu.hcp.io/cluster"
	dpuNodeLabel = "host.dpu.hcp.io/dpu-node"

	unattributedLabel = "unattributed"

	rebootRequestedMessage = "DPF is waiting for an external reboot of this host: power-cycle it, " +
		"then remove the " + provisioningv1alpha1.DPUNodeExternalRebootRequiredAnnotation +
		" annotation from the DPUNode"
)

var bmhGVK = bmov1alpha1.GroupVersion.WithKind("BareMetalHost")

// project reconciles the full row set. Every DPUHostMapping that is not a
// current row is deleted, so the object set always equals the row set. A
// failure on one row does not stop the others; the errors are returned
// together and the run is retried.
func (r *Reconciler) project(ctx context.Context, mappings []operatorv1alpha1.DPUHostMapping) error {
	desired := make(map[types.NamespacedName]operatorv1alpha1.DPUHostMapping, len(mappings))
	for i := range mappings {
		obj := mappings[i]
		obj.Labels = projectionLabels(&obj)
		desired[client.ObjectKeyFromObject(&obj)] = obj
	}

	var list operatorv1alpha1.DPUHostMappingList
	if err := r.List(ctx, &list); err != nil {
		return err
	}
	existing := make(map[types.NamespacedName]*operatorv1alpha1.DPUHostMapping, len(list.Items))
	for i := range list.Items {
		existing[client.ObjectKeyFromObject(&list.Items[i])] = &list.Items[i]
	}

	var errs []error
	for key, want := range desired {
		if got, ok := existing[key]; ok {
			errs = append(errs, r.updateMapping(ctx, got, want))
		} else {
			errs = append(errs, r.createMapping(ctx, want))
		}
	}
	for key, got := range existing {
		if _, ok := desired[key]; ok {
			continue
		}
		if err := r.Delete(ctx, got); client.IgnoreNotFound(err) != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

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
	obj.Status = r.projectionStatus(want.Status, nil, obj.Generation)
	return r.Status().Update(ctx, obj)
}

// updateMapping brings an existing object to the desired row. The spec is
// immutable, so a changed identity is a delete; the watch on DPUHostMapping
// re-runs the projector, which creates the replacement.
func (r *Reconciler) updateMapping(ctx context.Context, got *operatorv1alpha1.DPUHostMapping, want operatorv1alpha1.DPUHostMapping) error {
	if !equality.Semantic.DeepEqual(got.Spec, want.Spec) {
		return client.IgnoreNotFound(r.Delete(ctx, got))
	}
	labels := mergeLabels(got.Labels, want.Labels)
	if !equality.Semantic.DeepEqual(got.Labels, labels) ||
		!equality.Semantic.DeepEqual(got.OwnerReferences, want.OwnerReferences) {
		got.Labels = labels
		got.OwnerReferences = want.OwnerReferences
		if err := r.Update(ctx, got); err != nil {
			return err
		}
	}
	status := r.projectionStatus(want.Status, got.Status.Conditions, got.Generation)
	if equality.Semantic.DeepEqual(got.Status, status) {
		return nil
	}
	got.Status = status
	return r.Status().Update(ctx, got)
}

// ownedLabels are the label keys the operator manages on a row.
var ownedLabels = []string{clusterLabel, dpuNodeLabel}

// mergeLabels sets the operator's own keys from want, removes the ones want no
// longer has, and keeps every foreign label, such as Argo CD tracking.
func mergeLabels(current, want map[string]string) map[string]string {
	merged := make(map[string]string, len(current)+len(want))
	for key, value := range current {
		merged[key] = value
	}
	for _, key := range ownedLabels {
		if value, ok := want[key]; ok {
			merged[key] = value
		} else {
			delete(merged, key)
		}
	}
	return merged
}

// projectionObject places a card row next to its DPUDevice, under the
// device's name and owned by it: deleting the DPU keeps the row, deleting the
// device garbage-collects it.
func projectionObject(device *provisioningv1alpha1.DPUDevice) operatorv1alpha1.DPUHostMapping {
	var obj operatorv1alpha1.DPUHostMapping
	obj.Namespace, obj.Name = device.Namespace, device.Name
	obj.Spec.DPUDeviceName = device.Name
	obj.OwnerReferences = ownerReferences(provisioningv1alpha1.DPUDeviceGroupVersionKind, device.Name, device.UID)
	return obj
}

// ownerReferences links the row to its source without blockOwnerDeletion,
// which would need update on the source's finalizers subresource.
func ownerReferences(gvk schema.GroupVersionKind, name string, uid types.UID) []metav1.OwnerReference {
	if uid == "" {
		return nil
	}
	return []metav1.OwnerReference{{
		APIVersion: gvk.GroupVersion().String(),
		Kind:       gvk.Kind,
		Name:       name,
		UID:        uid,
	}}
}

func projectionLabels(obj *operatorv1alpha1.DPUHostMapping) map[string]string {
	cluster := obj.Status.Cluster
	if cluster == "" {
		cluster = unattributedLabel
	}
	labels := map[string]string{
		clusterLabel: safeLabelValue(cluster),
	}
	if obj.Status.DPUNodeName != "" {
		labels[dpuNodeLabel] = safeLabelValue(obj.Status.DPUNodeName)
	}
	return labels
}

// safeLabelValue keeps a value valid (label values cap at 63 and must start and
// end with an alphanumeric character).
func safeLabelValue(value string) string {
	value = strings.Trim(value, "-_.")
	if value == "" {
		return "none"
	}
	if len(value) > validation.LabelValueMaxLength {
		sum := sha256.Sum256([]byte(value))
		value = value[:50] + "-" + hex.EncodeToString(sum[:6])
	}
	return value
}

// projectionStatus builds the status for a row. current holds the conditions
// already on the object; a condition whose status is unchanged keeps its
// lastTransitionTime, so an unchanged row compares equal and is not written.
func (r *Reconciler) projectionStatus(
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

func mappedRef(gvk schema.GroupVersionKind, ref *SourceRef) *operatorv1alpha1.MappedObjectReference {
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
// otherwise withTransition stamps when the projector first saw the request.
func rebootCondition(node *provisioningv1alpha1.DPUNode) metav1.Condition {
	condition := metav1.Condition{
		Type:   operatorv1alpha1.DPUHostMappingConditionRebootRequired,
		Status: metav1.ConditionFalse,
		Reason: operatorv1alpha1.DPUHostMappingReasonNoRebootRequested,
	}
	if !IsLiveRequest(node) {
		return condition
	}
	condition.Status = metav1.ConditionTrue
	condition.Reason = operatorv1alpha1.DPUHostMappingReasonExternalRebootRequested
	condition.Message = rebootRequestedMessage
	if since, ok := liveSince(node); ok {
		condition.LastTransitionTime = since.Rfc3339Copy()
	}
	return condition
}

// DPF's free-form reason must fit the Kubernetes condition reason schema.
var validRebootReason = regexp.MustCompile(`^[A-Za-z]([A-Za-z0-9_,:]*[A-Za-z0-9_])?$`)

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

// holdCondition reports DPF's node-effect hold as DPF evaluates it. It is
// independent of the mapping: a held card whose host cannot be attributed
// still reports the hold, and the message then gives the release guidance for
// the mapping reason. A malformed hold is Unknown, never a confirmed pause, and
// its message only says how to restore the hold, never how to release it.
// lastTransitionTime is when the projector first observed the status, because
// DPF does not record a time for the hold.
func holdCondition(obj *operatorv1alpha1.DPUHostMapping, hold HoldState, holdValue string) metav1.Condition {
	condition := metav1.Condition{
		Type:   operatorv1alpha1.DPUHostMappingConditionProvisioningOnHold,
		Status: metav1.ConditionFalse,
	}
	if hold == HoldNone {
		condition.Reason = operatorv1alpha1.DPUHostMappingReasonNoHold
		return condition
	}
	maintenance := holdName(obj.Status.HoldRef)
	switch hold {
	case HoldArmed:
		condition.Status = metav1.ConditionTrue
		condition.Reason = operatorv1alpha1.DPUHostMappingReasonNodeEffectHold
		condition.Message = armedMessage + " " + drainGuidance(obj)
	case HoldError:
		condition.Status = metav1.ConditionUnknown
		condition.Reason = operatorv1alpha1.DPUHostMappingReasonHoldError
		condition.Message = fmt.Sprintf(
			"The %s value %s on DPUNodeMaintenance %s cannot be parsed as a boolean, so DPF stops at this hold "+
				"with an error and the hold state is unknown. Set %s=true to restore the hold; once this row reports "+
				"NodeEffectHold, follow its drain guidance before any release.",
			NodeEffectHoldAnnotation, quotedHoldValue(holdValue), maintenance, NodeEffectHoldAnnotation)
	case HoldPending:
		condition.Reason = operatorv1alpha1.DPUHostMappingReasonHoldPending
		condition.Message = fmt.Sprintf(
			"DPF created DPUNodeMaintenance %s but has not armed the hold yet. "+
				"Do not set %s=false now: DPF never overwrites a value that is already false, so it would bypass the hold.",
			maintenance, NodeEffectHoldAnnotation)
	case HoldReleased:
		condition.Reason = operatorv1alpha1.DPUHostMappingReasonHoldReleased
		condition.Message = "The hold is released or the maintenance is applied, and DPF may still be working on this host. " +
			"Keep the node cordoned until the DPU is Ready."
	case HoldDeleting:
		condition.Reason = operatorv1alpha1.DPUHostMappingReasonHoldDeleting
		condition.Message = fmt.Sprintf(
			"DPUNodeMaintenance %s is being deleted and will not clear on its own while requestors remain: "+
				"DPF skips the deletion and the DPU stays parked in DPUNodeMaintenanceDeleting. Drain the host, "+
				"then remove this DPU from the maintenance's requestors or delete the DPU; DPF then finishes the "+
				"deletion and creates a new hold for the replacement, which is released normally.",
			maintenance)
	case HoldSkipped:
		condition.Reason = operatorv1alpha1.DPUHostMappingReasonHoldSkipped
		condition.Message = fmt.Sprintf(
			"This DPU is not held: DPUNodeMaintenance %s had already applied its node effect before the DPU was "+
				"created, and DPF ignores the hold annotation from then on. Its host may not have been drained; "+
				"check the host and its tenant node now.",
			maintenance)
	}
	return condition
}

// maxHoldValueInMessage bounds the raw annotation value echoed into a
// condition message. The CRD caps a message at 32768 bytes, and an annotation
// can be much larger.
const maxHoldValueInMessage = 200

func quotedHoldValue(value string) string {
	runes := []rune(value)
	if len(runes) > maxHoldValueInMessage {
		return fmt.Sprintf("%q (truncated)", string(runes[:maxHoldValueInMessage]))
	}
	return fmt.Sprintf("%q", value)
}

// armedMessage opens the armed message.
const armedMessage = "DPF is holding this DPU before any disruptive work."

// drainGuidance tells a person which drain to confirm before the release.
// Only a Synced mapping names a Node; every other reason says what attribution
// can and cannot prove. A Synced row always has a cluster and a Node, so
// neither is re-checked here.
func drainGuidance(obj *operatorv1alpha1.DPUHostMapping) string {
	release := fmt.Sprintf("%s=false on DPUNodeMaintenance %s", NodeEffectHoldAnnotation, holdName(obj.Status.HoldRef))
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

// holdName names a DPUNodeMaintenance the operator read the hold from. Only
// call it when the object has one: every hold state except HoldNone comes from
// a DPUNodeMaintenance that applyHold found.
func holdName(ref *operatorv1alpha1.MappedObjectReference) string {
	if ref == nil {
		return ""
	}
	return ref.Namespace + "/" + ref.Name
}

// outdatedReasons are DPF's drift codes the API publishes as they are.
var outdatedReasons = []string{
	operatorv1alpha1.DPUHostMappingReasonOutdatedBFB,
	operatorv1alpha1.DPUHostMappingReasonOutdatedDPUFlavor,
	operatorv1alpha1.DPUHostMappingReasonOutdatedSecureBoot,
	operatorv1alpha1.DPUHostMappingReasonOutdatedBlueFieldSoftware,
}

// reprovisionCondition reports an outdated DPU. Under OnDelete nothing happens
// until the DPU object is deleted, so the row is the warning that a drain is
// needed before that delete. When the hold object is already applied, a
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
	if holdOutlivesDPU {
		warning := fmt.Sprintf(
			"Warning: DPUNodeMaintenance %s already has its node effect applied and stays while requestors remain. "+
				"Deleting this DPU now lets its replacement skip the hold; drain the host before deleting the DPU.",
			holdName(obj.Status.HoldRef))
		if message == "" {
			message = warning
		} else {
			message = message + " " + warning
		}
	}
	condition := metav1.Condition{
		Type:    operatorv1alpha1.DPUHostMappingConditionReprovisionPending,
		Status:  metav1.ConditionTrue,
		Reason:  reason,
		Message: message,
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
