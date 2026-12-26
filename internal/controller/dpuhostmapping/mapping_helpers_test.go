package dpuhostmapping

import (
	"context"
	"testing"

	provisioningv1alpha1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	operatorv1alpha1 "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/api/v1alpha1"
)

// resolveMappings keeps the existing test suite's full-set view while
// production reconciles one device at a time.
func (r *Reconciler) resolveMappings(ctx context.Context) ([]operatorv1alpha1.DPUHostMapping, error) {
	var devices provisioningv1alpha1.DPUDeviceList
	if err := r.List(ctx, &devices); err != nil {
		return nil, err
	}
	mappings := make([]operatorv1alpha1.DPUHostMapping, 0, len(devices.Items))
	for i := range devices.Items {
		obj, err := r.mappingForDevice(ctx, &devices.Items[i])
		if err != nil {
			return nil, err
		}
		mappings = append(mappings, obj)
	}
	return mappings, nil
}

func resolveFor(t *testing.T, fixture hostFixture) []operatorv1alpha1.DPUHostMapping {
	t.Helper()
	r, _ := newReconciler(t, fixtureObjects(fixture)...)
	mappings, err := r.resolveMappings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return mappings
}

func resolveOne(t *testing.T, fixture hostFixture) operatorv1alpha1.DPUHostMapping {
	t.Helper()
	mappings := resolveFor(t, fixture)
	if len(mappings) != 1 {
		t.Fatalf("mappings = %#v, want one", mappings)
	}
	return mappings[0]
}
