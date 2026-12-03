package hostreboot

import (
	"testing"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

func testMapper(gvks ...schema.GroupVersionKind) meta.RESTMapper {
	mapper := meta.NewDefaultRESTMapper(nil)
	for _, gvk := range gvks {
		mapper.Add(gvk, meta.RESTScopeNamespace)
	}
	return mapper
}

func baseAPIs() []schema.GroupVersionKind {
	return append([]schema.GroupVersionKind(nil), requiredGVKs...)
}

func TestDiscoverAPIs(t *testing.T) {
	machineV1 := schema.GroupVersionKind{Group: "cluster.x-k8s.io", Version: "v1beta1", Kind: "Machine"}
	machineV2 := schema.GroupVersionKind{Group: "cluster.x-k8s.io", Version: "v1beta2", Kind: "Machine"}
	agentMachineNew := schema.GroupVersionKind{Group: "capi-provider.agent-install.openshift.io", Version: "v1beta1", Kind: "AgentMachine"}
	agentMachineOld := schema.GroupVersionKind{Group: "infrastructure.cluster.x-k8s.io", Version: "v1beta1", Kind: "AgentMachine"}

	t.Run("prefers v1beta2 and the new agent group", func(t *testing.T) {
		mapper := testMapper(append(baseAPIs(), machineV1, machineV2, agentMachineOld, agentMachineNew)...)
		apis, supported, err := DiscoverAPIs(mapper)
		if err != nil {
			t.Fatal(err)
		}
		if !supported {
			t.Fatal("supported = false, want true")
		}
		if apis.Machine != machineV2 {
			t.Fatalf("Machine = %s, want %s", apis.Machine, machineV2)
		}
		if apis.AgentMachine != agentMachineNew {
			t.Fatalf("AgentMachine = %s, want %s", apis.AgentMachine, agentMachineNew)
		}
	})

	t.Run("falls back to v1beta1 and the old agent group", func(t *testing.T) {
		mapper := testMapper(append(baseAPIs(), machineV1, agentMachineOld)...)
		apis, supported, err := DiscoverAPIs(mapper)
		if err != nil {
			t.Fatal(err)
		}
		if !supported {
			t.Fatal("supported = false, want true")
		}
		if apis.Machine != machineV1 {
			t.Fatalf("Machine = %s, want %s", apis.Machine, machineV1)
		}
		if apis.AgentMachine != agentMachineOld {
			t.Fatalf("AgentMachine = %s, want %s", apis.AgentMachine, agentMachineOld)
		}
	})

	t.Run("missing machine", func(t *testing.T) {
		mapper := testMapper(append(baseAPIs(), agentMachineNew)...)
		if _, supported, err := DiscoverAPIs(mapper); err != nil || supported {
			t.Fatalf("supported = %v, err = %v; want false, nil", supported, err)
		}
	})

	t.Run("missing agentmachine", func(t *testing.T) {
		mapper := testMapper(append(baseAPIs(), machineV2)...)
		if _, supported, err := DiscoverAPIs(mapper); err != nil || supported {
			t.Fatalf("supported = %v, err = %v; want false, nil", supported, err)
		}
	})

	t.Run("missing managedcluster", func(t *testing.T) {
		mapper := testMapper(requiredGVKs[1], requiredGVKs[2], machineV2, agentMachineNew)
		if _, supported, err := DiscoverAPIs(mapper); err != nil || supported {
			t.Fatalf("supported = %v, err = %v; want false, nil", supported, err)
		}
	})
}

func TestIsHostRebootAPISupported(t *testing.T) {
	machineV2 := schema.GroupVersionKind{Group: "cluster.x-k8s.io", Version: "v1beta2", Kind: "Machine"}
	agentMachineNew := schema.GroupVersionKind{Group: "capi-provider.agent-install.openshift.io", Version: "v1beta1", Kind: "AgentMachine"}
	mapper := testMapper(append(baseAPIs(), machineV2, agentMachineNew)...)
	supported, err := IsHostRebootAPISupported(mapper)
	if err != nil {
		t.Fatal(err)
	}
	if !supported {
		t.Fatal("supported = false, want true")
	}
}
