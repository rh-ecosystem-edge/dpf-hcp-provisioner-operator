package bmhinventory

import (
	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	"k8s.io/apimachinery/pkg/api/meta"
)

// IsBMHAPISupported reports whether the cluster serves the BareMetalHost API.
func IsBMHAPISupported(mapper meta.RESTMapper) (bool, error) {
	gvk := bmov1alpha1.GroupVersion.WithKind("BareMetalHost")
	_, err := mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
	if err == nil {
		return true, nil
	}
	if meta.IsNoMatchError(err) {
		return false, nil
	}
	return false, err
}
