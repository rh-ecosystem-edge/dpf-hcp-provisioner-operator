package hostreboot

import (
	"context"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	provisioningv1alpha1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

// LinkWriter records the discovered host on the DPUNode before a reboot can
// happen. It is DPUNode-keyed on purpose: the notifier only looks at live
// reboot requests, and the API is read-only, so a BMH that appears and
// disappears before any request would otherwise leave no trace.
type LinkWriter struct {
	*Reconciler
}

// +kubebuilder:rbac:groups=provisioning.dpu.nvidia.com,resources=dpunodes,verbs=get;list;watch;patch
// +kubebuilder:rbac:groups=provisioning.dpu.nvidia.com,resources=dpus,verbs=get;list;watch
// +kubebuilder:rbac:groups=provisioning.dpu.nvidia.com,resources=dpudevices,verbs=get;list;watch
// +kubebuilder:rbac:groups=metal3.io,resources=baremetalhosts,verbs=get;list;watch

func (w *LinkWriter) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx).WithValues("dpuNode", req.NamespacedName)
	var node provisioningv1alpha1.DPUNode
	if err := w.Get(ctx, req.NamespacedName, &node); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !node.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil
	}

	bmh, serials, err := w.discoveredBMHForNode(ctx, &node)
	if err != nil {
		return ctrl.Result{}, err
	}
	if bmh == nil {
		return ctrl.Result{}, nil
	}

	desired := bmh.Namespace + "/" + bmh.Name
	desiredUID := string(bmh.UID)
	current := node.Annotations[BMHAnnotation]
	uidChanged := desiredUID != "" && node.Annotations[BMHUIDAnnotation] != desiredUID
	if current == desired && !uidChanged {
		return ctrl.Result{}, nil
	}
	if current != "" && current != desired {
		if ref, ok := parseAnnotationRef(current); ok {
			var existing bmov1alpha1.BareMetalHost
			err := w.Get(ctx, types.NamespacedName{Namespace: ref.Namespace, Name: ref.Name}, &existing)
			switch {
			case err == nil:
				if claimsAnySerial(&existing, serials) {
					// Both hosts still claim the node's serial: contradictory
					// evidence blocks publication; keep what we have.
					logger.Info("keeping existing BMH evidence", "current", current, "discovered", desired)
					return ctrl.Result{}, nil
				}
				// The remembered host no longer claims the serial. The node has
				// moved (or the BMH was reused); record the fresh evidence.
				logger.Info("refreshing stale BMH evidence", "current", current, "discovered", desired)
			case apierrors.IsNotFound(err):
				// Last-known evidence for a deleted BMH is replaced by the live
				// resolution.
			default:
				return ctrl.Result{}, err
			}
		}
	}

	base := node.DeepCopy()
	if node.Annotations == nil {
		node.Annotations = map[string]string{}
	}
	node.Annotations[BMHAnnotation] = desired
	if desiredUID != "" {
		node.Annotations[BMHUIDAnnotation] = desiredUID
	} else {
		delete(node.Annotations, BMHUIDAnnotation)
	}
	if err := w.Patch(ctx, &node, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})); err != nil {
		// A concurrent writer changed the object; the retry re-reads and
		// recomputes, including any manual override the user just added.
		return ctrl.Result{}, err
	}
	logger.Info("recorded BMH evidence", "bmh", desired)
	return ctrl.Result{}, nil
}

// discoveredBMHForNode returns the single BMH claimed by the node's DPU
// serials, together with the normalized serial set. Conflicting member serials
// yield no evidence rather than letting the first processed DPU win.
func (w *LinkWriter) discoveredBMHForNode(ctx context.Context, node *provisioningv1alpha1.DPUNode) (*bmov1alpha1.BareMetalHost, []string, error) {
	var dpus provisioningv1alpha1.DPUList
	if err := w.List(ctx, &dpus,
		client.InNamespace(node.Namespace),
		client.MatchingFields{dpuNodeIndexField: node.Name},
	); err != nil {
		return nil, nil, err
	}
	var found *bmov1alpha1.BareMetalHost
	foundKey := ""
	serialSet := make(map[string]struct{})
	for i := range dpus.Items {
		dpu := &dpus.Items[i]
		if dpu.Spec.SerialNumber == "" {
			continue
		}
		serialSet[NormalizeSerial(dpu.Spec.SerialNumber)] = struct{}{}
		bmh, _, _, err := w.bmhForSerial(ctx, dpu.Spec.SerialNumber)
		if err != nil {
			return nil, nil, err
		}
		if bmh == nil {
			continue
		}
		key := bmh.Namespace + "/" + bmh.Name
		if foundKey == "" {
			found, foundKey = bmh, key
			continue
		}
		if foundKey != key {
			return nil, nil, nil
		}
	}
	if found == nil {
		return nil, nil, nil
	}
	return found, serialList(serialSet), nil
}

func serialList(serials map[string]struct{}) []string {
	out := make([]string, 0, len(serials))
	for serial := range serials {
		out = append(out, serial)
	}
	return out
}

// claimsAnySerial reports whether the BMH's owned serial annotation still
// includes one of the node's serials. With no serials to compare, keep the old
// evidence rather than clearing it blindly.
func claimsAnySerial(bmh *bmov1alpha1.BareMetalHost, serials []string) bool {
	if len(serials) == 0 {
		return true
	}
	claimed := make(map[string]struct{})
	for _, serial := range ParseSerials(bmh.Annotations[BMHSerialsAnnotation]) {
		claimed[serial] = struct{}{}
	}
	for _, serial := range serials {
		if _, ok := claimed[serial]; ok {
			return true
		}
	}
	return false
}

func (w *LinkWriter) mapDPUToNode(_ context.Context, obj client.Object) []reconcile.Request {
	dpu, ok := obj.(*provisioningv1alpha1.DPU)
	if !ok || dpu.Spec.DPUNodeName == "" {
		return nil
	}
	return []reconcile.Request{{NamespacedName: types.NamespacedName{
		Namespace: dpu.Namespace,
		Name:      dpu.Spec.DPUNodeName,
	}}}
}

func (w *LinkWriter) mapDPUDeviceToNodes(ctx context.Context, obj client.Object) []reconcile.Request {
	var dpus provisioningv1alpha1.DPUList
	if err := w.List(ctx, &dpus, client.InNamespace(obj.GetNamespace())); err != nil {
		return nil
	}
	seen := make(map[types.NamespacedName]struct{})
	for i := range dpus.Items {
		dpu := &dpus.Items[i]
		if dpu.Spec.DPUDeviceName != obj.GetName() {
			continue
		}
		key := types.NamespacedName{Namespace: dpu.Namespace, Name: dpu.Spec.DPUNodeName}
		if key.Name != "" {
			seen[key] = struct{}{}
		}
	}
	out := make([]reconcile.Request, 0, len(seen))
	for key := range seen {
		out = append(out, reconcile.Request{NamespacedName: key})
	}
	return out
}

func (w *LinkWriter) mapBMHToNodes(ctx context.Context, obj client.Object) []reconcile.Request {
	bmh, ok := obj.(*bmov1alpha1.BareMetalHost)
	if !ok {
		return nil
	}
	serials := make(map[string]struct{})
	for _, serial := range ParseSerials(bmh.Annotations[BMHSerialsAnnotation]) {
		serials[serial] = struct{}{}
	}
	if len(serials) == 0 {
		return nil
	}
	var dpus provisioningv1alpha1.DPUList
	if err := w.List(ctx, &dpus, client.InNamespace(bmh.Namespace)); err != nil {
		return nil
	}
	seen := make(map[types.NamespacedName]struct{})
	for i := range dpus.Items {
		dpu := &dpus.Items[i]
		if _, ok := serials[NormalizeSerial(dpu.Spec.SerialNumber)]; !ok {
			continue
		}
		key := types.NamespacedName{Namespace: dpu.Namespace, Name: dpu.Spec.DPUNodeName}
		if key.Name != "" {
			seen[key] = struct{}{}
		}
	}
	out := make([]reconcile.Request, 0, len(seen))
	for key := range seen {
		out = append(out, reconcile.Request{NamespacedName: key})
	}
	return out
}

// SetupWithManager registers the DPUNode-keyed link writer.
func (w *LinkWriter) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&provisioningv1alpha1.DPUNode{}).
		Watches(&provisioningv1alpha1.DPU{}, handler.EnqueueRequestsFromMapFunc(w.mapDPUToNode)).
		Watches(&provisioningv1alpha1.DPUDevice{}, handler.EnqueueRequestsFromMapFunc(w.mapDPUDeviceToNodes)).
		Watches(&bmov1alpha1.BareMetalHost{}, handler.EnqueueRequestsFromMapFunc(w.mapBMHToNodes)).
		Named("hostreboot-linkwriter").
		Complete(w)
}
