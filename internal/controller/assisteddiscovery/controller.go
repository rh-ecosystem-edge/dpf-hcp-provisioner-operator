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

package assisteddiscovery

import (
	"context"
	"fmt"
	"strings"

	dpfv1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

const (
	infraEnvAnnotation = "host.dpu.hcp.io/infra-env"
	dpuNodeAnnotation  = "host.dpu.hcp.io/dpu-node"
	releasedAnnotation = "host.dpu.hcp.io/discovery-released"
	infraEnvLabel      = "infraenvs.agent-install.openshift.io"

	controllerName = "assisted-discovery"
	dpuNodeIndex   = "assisted-discovery.dpu-node"
)

var bmhGVK = schema.GroupVersionKind{Group: "metal3.io", Version: "v1alpha1", Kind: "BareMetalHost"}

// Reconciler hands an opted-in BareMetalHost to Assisted once.
type Reconciler struct {
	client.Client
	APIReader   client.Reader
	Recorder    record.EventRecorder
	indexReader client.Reader
}

// +kubebuilder:rbac:groups=metal3.io,resources=baremetalhosts,verbs=get;list;watch;patch
// +kubebuilder:rbac:groups=provisioning.dpu.nvidia.com,resources=dpus;dpunodes,verbs=get;list;watch

func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	host := newBareMetalHost()
	if err := r.APIReader.Get(ctx, req.NamespacedName, host); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !host.GetDeletionTimestamp().IsZero() {
		return ctrl.Result{}, nil
	}

	annotations := host.GetAnnotations()
	labels := host.GetLabels()
	target, requested := annotations[infraEnvAnnotation]
	label, labeled := labels[infraEnvLabel]
	if releasedTo, released := annotations[releasedAnnotation]; released {
		if !labeled || label != releasedTo || releasedTo != target {
			r.Recorder.Event(host, "Warning", "DiscoveryLabelConflict", "Discovery was already released for this host. Check its Assisted lifecycle before reenrolling.")
		}
		return ctrl.Result{}, nil
	}
	if !requested {
		return ctrl.Result{}, nil
	}
	if labeled {
		r.Recorder.Event(host, "Warning", "DiscoveryLabelConflict", "This host already has an Assisted InfraEnv label. Finish or cancel the existing Assisted workflow before enrolling it.")
		return ctrl.Result{}, nil
	}

	nodeKey, validNode := parseDPUNode(annotations[dpuNodeAnnotation])
	if !validNode || len(validation.IsDNS1123Subdomain(target)) != 0 || len(validation.IsValidLabelValue(target)) != 0 {
		r.Recorder.Event(host, "Warning", "InvalidAssociation", "Set host.dpu.hcp.io/infra-env to an InfraEnv name and host.dpu.hcp.io/dpu-node to a namespace/name.")
		return ctrl.Result{}, nil
	}

	ready, message, err := r.readyForDiscovery(ctx, nodeKey)
	if err != nil {
		return ctrl.Result{}, err
	}
	if !ready {
		r.Recorder.Event(host, "Normal", "WaitingForDPUs", message)
		return ctrl.Result{}, nil
	}

	// Both fields are written together. A concurrent update forces the next
	// reconciliation to read the host and reevaluate all expected DPUs again.
	before := host.DeepCopy()
	if labels == nil {
		labels = make(map[string]string, 1)
	}
	labels[infraEnvLabel] = target
	host.SetLabels(labels)
	annotations[releasedAnnotation] = target
	host.SetAnnotations(annotations)
	if err := r.Patch(ctx, host, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{})); err != nil {
		return ctrl.Result{}, fmt.Errorf("release Assisted discovery for %s: %w", req.NamespacedName, err)
	}
	r.Recorder.Eventf(host, "Normal", "DiscoveryReleased", "Released Assisted discovery for InfraEnv %s.", target)
	return ctrl.Result{}, nil
}

func (r *Reconciler) readyForDiscovery(ctx context.Context, key client.ObjectKey) (bool, string, error) {
	node := &dpfv1.DPUNode{}
	if err := r.APIReader.Get(ctx, key, node); err != nil {
		if apierrors.IsNotFound(err) {
			return false, fmt.Sprintf("Waiting for DPUNode %s.", key), nil
		}
		return false, "", fmt.Errorf("get DPUNode %s: %w", key, err)
	}
	if !node.DeletionTimestamp.IsZero() {
		return false, fmt.Sprintf("DPUNode %s is being deleted.", key), nil
	}
	if len(node.Spec.DPUs) == 0 {
		return false, fmt.Sprintf("DPUNode %s has no expected cards in spec.dpus.", key), nil
	}

	dpus := &dpfv1.DPUList{}
	if err := r.APIReader.List(ctx, dpus, client.InNamespace(key.Namespace)); err != nil {
		return false, "", fmt.Errorf("list DPUs for DPUNode %s: %w", key, err)
	}
	ready, message := allDPUsReady(node, dpus.Items)
	return ready, message, nil
}

func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	// The manager client bypasses its cache for unstructured objects. Indexed
	// BareMetalHost lists must use the cache directly.
	r.indexReader = mgr.GetCache()
	if err := mgr.GetFieldIndexer().IndexField(context.Background(), newBareMetalHost(), dpuNodeIndex, indexDPUNode); err != nil {
		return fmt.Errorf("index BareMetalHosts by DPUNode: %w", err)
	}
	return ctrl.NewControllerManagedBy(mgr).
		Named(controllerName).
		For(newBareMetalHost(), builder.WithPredicates(predicate.NewPredicateFuncs(managedHost))).
		Watches(&dpfv1.DPUNode{}, handler.EnqueueRequestsFromMapFunc(r.requestsForNode)).
		Watches(&dpfv1.DPU{}, handler.EnqueueRequestsFromMapFunc(r.requestsForDPU), builder.WithPredicates(predicate.Funcs{
			UpdateFunc: func(e event.UpdateEvent) bool {
				oldDPU := e.ObjectOld.(*dpfv1.DPU)
				newDPU := e.ObjectNew.(*dpfv1.DPU)
				return oldDPU.DeletionTimestamp.IsZero() != newDPU.DeletionTimestamp.IsZero() ||
					dpuReady(oldDPU) != dpuReady(newDPU)
			},
		})).
		Complete(r)
}

// APIsServed keeps the controller optional on hubs without the required APIs.
func APIsServed(mapper meta.RESTMapper) (bool, error) {
	for _, gvk := range []schema.GroupVersionKind{
		bmhGVK, dpfv1.GroupVersion.WithKind("DPUNode"), dpfv1.GroupVersion.WithKind("DPU"),
	} {
		if _, err := mapper.RESTMapping(gvk.GroupKind(), gvk.Version); err != nil {
			if meta.IsNoMatchError(err) {
				return false, nil
			}
			return false, err
		}
	}
	return true, nil
}

func newBareMetalHost() *unstructured.Unstructured {
	host := &unstructured.Unstructured{}
	host.SetGroupVersionKind(bmhGVK)
	return host
}

func managedHost(obj client.Object) bool {
	annotations := obj.GetAnnotations()
	_, requested := annotations[infraEnvAnnotation]
	_, released := annotations[releasedAnnotation]
	return requested || released
}

func indexDPUNode(obj client.Object) []string {
	annotations := obj.GetAnnotations()
	if _, requested := annotations[infraEnvAnnotation]; !requested {
		return nil
	}
	if _, released := annotations[releasedAnnotation]; released || !obj.GetDeletionTimestamp().IsZero() {
		return nil
	}
	key, ok := parseDPUNode(annotations[dpuNodeAnnotation])
	if !ok {
		return nil
	}
	return []string{key.String()}
}

func parseDPUNode(value string) (client.ObjectKey, bool) {
	namespace, name, ok := strings.Cut(value, "/")
	if !ok || len(validation.IsDNS1123Label(namespace)) != 0 || len(validation.IsDNS1123Subdomain(name)) != 0 {
		return client.ObjectKey{}, false
	}
	return client.ObjectKey{Namespace: namespace, Name: name}, true
}

func (r *Reconciler) requestsForDPU(ctx context.Context, obj client.Object) []reconcile.Request {
	dpu := obj.(*dpfv1.DPU)
	return r.requestsForDPUNode(ctx, client.ObjectKey{Namespace: dpu.Namespace, Name: dpu.Spec.DPUNodeName})
}

func (r *Reconciler) requestsForNode(ctx context.Context, obj client.Object) []reconcile.Request {
	return r.requestsForDPUNode(ctx, client.ObjectKeyFromObject(obj))
}

func (r *Reconciler) requestsForDPUNode(ctx context.Context, key client.ObjectKey) []reconcile.Request {
	hosts := &unstructured.UnstructuredList{}
	hosts.SetGroupVersionKind(bmhGVK.GroupVersion().WithKind("BareMetalHostList"))
	if err := r.indexReader.List(ctx, hosts, client.MatchingFields{dpuNodeIndex: key.String()}); err != nil {
		log.FromContext(ctx).Error(err, "routing DPF change to BareMetalHosts", "dpuNode", key)
		return nil
	}
	requests := make([]reconcile.Request, 0, len(hosts.Items))
	for _, host := range hosts.Items {
		requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&host)})
	}
	return requests
}
