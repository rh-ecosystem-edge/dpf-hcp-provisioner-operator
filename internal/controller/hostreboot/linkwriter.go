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

	bmh, err := w.discoveredBMHForNode(ctx, &node)
	if err != nil {
		return ctrl.Result{}, err
	}
	if bmh == nil {
		return ctrl.Result{}, nil
	}

	desired := bmh.Namespace + "/" + bmh.Name
	current := node.Annotations[BMHAnnotation]
	if current == desired {
		return ctrl.Result{}, nil
	}
	if current != "" {
		if ref, ok := parseAnnotationRef(current); ok {
			var existing bmov1alpha1.BareMetalHost
			err := w.Get(ctx, types.NamespacedName{Namespace: ref.Namespace, Name: ref.Name}, &existing)
			if err == nil {
				// A different live host is already recorded. Contradictory
				// evidence blocks publication; keep what we have.
				logger.Info("keeping existing BMH evidence", "current", current, "discovered", desired)
				return ctrl.Result{}, nil
			}
			if !apierrors.IsNotFound(err) {
				return ctrl.Result{}, err
			}
		}
	}

	base := node.DeepCopy()
	if node.Annotations == nil {
		node.Annotations = map[string]string{}
	}
	node.Annotations[BMHAnnotation] = desired
	if err := w.Patch(ctx, &node, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})); err != nil {
		// A concurrent writer changed the object; the retry re-reads and
		// recomputes, including any manual override the user just added.
		return ctrl.Result{}, err
	}
	logger.Info("recorded BMH evidence", "bmh", desired)
	return ctrl.Result{}, nil
}

// discoveredBMHForNode returns the single BMH claimed by the node's DPU
// serials. Conflicting member serials yield no evidence rather than letting the
// first processed DPU win.
func (w *LinkWriter) discoveredBMHForNode(ctx context.Context, node *provisioningv1alpha1.DPUNode) (*bmov1alpha1.BareMetalHost, error) {
	var dpus provisioningv1alpha1.DPUList
	if err := w.List(ctx, &dpus); err != nil {
		return nil, err
	}
	var found *bmov1alpha1.BareMetalHost
	foundKey := ""
	for i := range dpus.Items {
		dpu := &dpus.Items[i]
		if dpu.Namespace != node.Namespace || dpu.Spec.DPUNodeName != node.Name || dpu.Spec.SerialNumber == "" {
			continue
		}
		bmh, _, _, err := w.bmhForSerial(ctx, dpu.Spec.SerialNumber)
		if err != nil {
			return nil, err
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
			return nil, nil
		}
	}
	return found, nil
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
	if err := w.List(ctx, &dpus); err != nil {
		return nil
	}
	seen := make(map[types.NamespacedName]struct{})
	for i := range dpus.Items {
		dpu := &dpus.Items[i]
		if dpu.Namespace != obj.GetNamespace() || dpu.Spec.DPUDeviceName != obj.GetName() {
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
	if err := w.List(ctx, &dpus); err != nil {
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
