package dpuhostmapping

import (
	"context"

	provisioningv1alpha1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	operatorv1alpha1 "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/api/v1alpha1"
)

// resolveEntries keeps the existing test suite's full-set view while
// production reconciles one device at a time.
func (r *Reconciler) resolveEntries(ctx context.Context) ([]operatorv1alpha1.DPUHostMapping, error) {
	var devices provisioningv1alpha1.DPUDeviceList
	if err := r.List(ctx, &devices); err != nil {
		return nil, err
	}
	entries := make([]operatorv1alpha1.DPUHostMapping, 0, len(devices.Items))
	for i := range devices.Items {
		obj, err := r.resolveDevice(ctx, &devices.Items[i])
		if err != nil {
			return nil, err
		}
		entries = append(entries, obj)
	}
	return entries, nil
}
