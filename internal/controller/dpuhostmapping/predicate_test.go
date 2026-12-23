package dpuhostmapping

import (
	"testing"

	operatorv1alpha1 "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/api/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/event"
)

// The projector repairs metadata, so a metadata-only edit must enqueue it.
// Its own status writes must not, or the watch would loop.
func TestProjectionWatchPredicate(t *testing.T) {
	const other = "other"
	base := &operatorv1alpha1.DPUHostMapping{
		ObjectMeta: metav1.ObjectMeta{
			Generation:      2,
			Labels:          map[string]string{clusterLabel: testClusterName},
			Annotations:     map[string]string{"example.com/keep": "true"},
			OwnerReferences: []metav1.OwnerReference{{Name: "owner"}},
		},
	}
	predicate := projectionWatchPredicate()
	update := func(mutate func(*operatorv1alpha1.DPUHostMapping)) bool {
		next := base.DeepCopy()
		mutate(next)
		return predicate.Update(event.UpdateEvent{ObjectOld: base, ObjectNew: next})
	}

	if update(func(obj *operatorv1alpha1.DPUHostMapping) { obj.Status.Cluster = other }) {
		t.Fatal("a status-only write must not enqueue the projector")
	}
	if !update(func(obj *operatorv1alpha1.DPUHostMapping) { obj.Labels[clusterLabel] = other }) {
		t.Fatal("a label edit must enqueue the projector")
	}
	if !update(func(obj *operatorv1alpha1.DPUHostMapping) { obj.OwnerReferences = nil }) {
		t.Fatal("an owner-reference edit must enqueue the projector")
	}
	if !update(func(obj *operatorv1alpha1.DPUHostMapping) { obj.Generation = 3 }) {
		t.Fatal("a spec change must enqueue the projector")
	}
}
