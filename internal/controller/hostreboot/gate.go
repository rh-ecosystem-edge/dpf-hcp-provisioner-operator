package hostreboot

import (
	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime/schema"
	clusterv1 "open-cluster-management.io/api/cluster/v1"
)

var hostRebootAPIs = []schema.GroupVersionKind{
	clusterv1.GroupVersion.WithKind("ManagedCluster"),
	bmov1alpha1.GroupVersion.WithKind("BareMetalHost"),
	{Group: "agent-install.openshift.io", Version: "v1beta1", Kind: "Agent"},
	{Group: "capi-provider.agent-install.openshift.io", Version: "v1beta1", Kind: "AgentMachine"},
	{Group: "cluster.x-k8s.io", Version: "v1beta1", Kind: "Machine"},
}

// IsHostRebootAPISupported reports whether the cluster serves every API the
// notifier reads: ManagedCluster, BareMetalHost, Agent, AgentMachine, Machine.
func IsHostRebootAPISupported(mapper meta.RESTMapper) (bool, error) {
	for _, gvk := range hostRebootAPIs {
		_, err := mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
		if err == nil {
			continue
		}
		if meta.IsNoMatchError(err) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}
