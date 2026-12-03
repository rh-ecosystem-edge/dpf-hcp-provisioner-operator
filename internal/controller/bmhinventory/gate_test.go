package bmhinventory

import (
	"testing"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

func TestIsBMHAPISupported(t *testing.T) {
	mapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{bmov1alpha1.GroupVersion})
	mapper.Add(bmov1alpha1.GroupVersion.WithKind("BareMetalHost"), meta.RESTScopeNamespace)

	supported, err := IsBMHAPISupported(mapper)
	if err != nil {
		t.Fatal(err)
	}
	if !supported {
		t.Fatal("supported = false, want true")
	}

	missing := meta.NewDefaultRESTMapper([]schema.GroupVersion{bmov1alpha1.GroupVersion})
	supported, err = IsBMHAPISupported(missing)
	if err != nil {
		t.Fatal(err)
	}
	if supported {
		t.Fatal("supported = true for a mapper without BareMetalHost")
	}
}
