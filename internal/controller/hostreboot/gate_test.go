package hostreboot

import (
	"testing"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime/schema"
	clusterv1 "open-cluster-management.io/api/cluster/v1"
)

func TestIsHostRebootAPISupported(t *testing.T) {
	gvs := []schema.GroupVersion{
		clusterv1.GroupVersion,
		bmov1alpha1.GroupVersion,
		{Group: "agent-install.openshift.io", Version: "v1beta1"},
		{Group: "capi-provider.agent-install.openshift.io", Version: "v1beta1"},
		{Group: "cluster.x-k8s.io", Version: "v1beta1"},
	}
	complete := meta.NewDefaultRESTMapper(gvs)
	for _, gvk := range hostRebootAPIs {
		complete.Add(gvk, meta.RESTScopeNamespace)
	}
	supported, err := IsHostRebootAPISupported(complete)
	if err != nil {
		t.Fatal(err)
	}
	if !supported {
		t.Fatal("supported = false, want true")
	}

	for _, missing := range hostRebootAPIs {
		mapper := meta.NewDefaultRESTMapper(gvs)
		for _, gvk := range hostRebootAPIs {
			if gvk == missing {
				continue
			}
			mapper.Add(gvk, meta.RESTScopeNamespace)
		}
		supported, err := IsHostRebootAPISupported(mapper)
		if err != nil {
			t.Fatal(err)
		}
		if supported {
			t.Fatalf("supported = true without %s", missing)
		}
	}
}
