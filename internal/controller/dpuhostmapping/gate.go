package dpuhostmapping

import (
	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/hostmapping"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// APIs are the served API versions the projector will use.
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
	requiredGVKs = []schema.GroupVersionKind{bmhGVK, agentGVK}
)

// DiscoverAPIs selects the Machine and AgentMachine versions served by the
// cluster. It prefers CAPI v1beta2 over v1beta1 and the agent provider's
// capi-provider.agent-install.openshift.io group over the older
// infrastructure.cluster.x-k8s.io group.
func DiscoverAPIs(mapper meta.RESTMapper) (APIs, bool, error) {
	for _, gvk := range requiredGVKs {
		served, err := hostmapping.IsServed(mapper, gvk)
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

func firstServed(mapper meta.RESTMapper, candidates []schema.GroupVersionKind) (schema.GroupVersionKind, bool, error) {
	for _, gvk := range candidates {
		served, err := hostmapping.IsServed(mapper, gvk)
		if err != nil {
			return schema.GroupVersionKind{}, false, err
		}
		if served {
			return gvk, true, nil
		}
	}
	return schema.GroupVersionKind{}, false, nil
}
