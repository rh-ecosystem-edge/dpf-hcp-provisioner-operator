package hostreboot

import (
	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime/schema"
	clusterv1 "open-cluster-management.io/api/cluster/v1"
)

// APIs are the served API versions the notifier will use.
type APIs struct {
	Machine      schema.GroupVersionKind
	AgentMachine schema.GroupVersionKind
}

var (
	machineCandidates = []schema.GroupVersionKind{
		{Group: "cluster.x-k8s.io", Version: "v1beta2", Kind: "Machine"},
		{Group: "cluster.x-k8s.io", Version: "v1beta1", Kind: "Machine"},
	}
	agentMachineCandidates = []schema.GroupVersionKind{
		{Group: "capi-provider.agent-install.openshift.io", Version: "v1beta1", Kind: "AgentMachine"},
		{Group: "infrastructure.cluster.x-k8s.io", Version: "v1beta1", Kind: "AgentMachine"},
	}
	requiredGVKs = []schema.GroupVersionKind{
		clusterv1.GroupVersion.WithKind("ManagedCluster"),
		bmov1alpha1.GroupVersion.WithKind("BareMetalHost"),
		{Group: "agent-install.openshift.io", Version: "v1beta1", Kind: "Agent"},
	}
)

// DiscoverAPIs selects the Machine and AgentMachine versions served by the
// cluster. It prefers CAPI v1beta2 over v1beta1 and the agent provider's
// capi-provider.agent-install.openshift.io group over the older
// infrastructure.cluster.x-k8s.io group.
func DiscoverAPIs(mapper meta.RESTMapper) (APIs, bool, error) {
	for _, gvk := range requiredGVKs {
		served, err := isServed(mapper, gvk)
		if err != nil {
			return APIs{}, false, err
		}
		if !served {
			return APIs{}, false, nil
		}
	}

	machine, ok, err := firstServed(mapper, machineCandidates)
	if err != nil || !ok {
		return APIs{}, false, err
	}
	agentMachine, ok, err := firstServed(mapper, agentMachineCandidates)
	if err != nil || !ok {
		return APIs{}, false, err
	}
	return APIs{Machine: machine, AgentMachine: agentMachine}, true, nil
}

// IsHostRebootAPISupported reports whether the cluster serves every API the
// notifier reads, in at least one supported version.
func IsHostRebootAPISupported(mapper meta.RESTMapper) (bool, error) {
	_, supported, err := DiscoverAPIs(mapper)
	return supported, err
}

func firstServed(mapper meta.RESTMapper, candidates []schema.GroupVersionKind) (schema.GroupVersionKind, bool, error) {
	for _, gvk := range candidates {
		served, err := isServed(mapper, gvk)
		if err != nil {
			return schema.GroupVersionKind{}, false, err
		}
		if served {
			return gvk, true, nil
		}
	}
	return schema.GroupVersionKind{}, false, nil
}

func isServed(mapper meta.RESTMapper, gvk schema.GroupVersionKind) (bool, error) {
	_, err := mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
	if err == nil {
		return true, nil
	}
	if meta.IsNoMatchError(err) {
		return false, nil
	}
	return false, err
}
