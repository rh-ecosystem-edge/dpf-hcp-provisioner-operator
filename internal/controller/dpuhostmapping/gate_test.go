package dpuhostmapping

import (
	"errors"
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

	t.Run("missing agent", func(t *testing.T) {
		mapper := testMapper(requiredGVKs[0], machineV2, agentMachineNew)
		if _, supported, err := DiscoverAPIs(mapper); err != nil || supported {
			t.Fatalf("supported = %v, err = %v; want false, nil", supported, err)
		}
	})
}

var errTestDiscovery = errors.New("discovery unavailable")

type failingRESTMapper struct {
	meta.RESTMapper
}

func (failingRESTMapper) RESTMapping(schema.GroupKind, ...string) (*meta.RESTMapping, error) {
	return nil, errTestDiscovery
}

func TestDiscoverFirmwareAPI(t *testing.T) {
	t.Run("served", func(t *testing.T) {
		mapper := testMapper(firmwareComponentsGVK)
		gvk, served, err := DiscoverFirmwareAPI(mapper)
		if err != nil || !served {
			t.Fatalf("served = %v, err = %v; want true, nil", served, err)
		}
		if gvk != firmwareComponentsGVK {
			t.Fatalf("gvk = %s, want %s", gvk, firmwareComponentsGVK)
		}
	})

	t.Run("not installed", func(t *testing.T) {
		gvk, served, err := DiscoverFirmwareAPI(testMapper())
		if err != nil || served {
			t.Fatalf("served = %v, err = %v; want false, nil", served, err)
		}
		if !gvk.Empty() {
			t.Fatalf("gvk = %s, want empty", gvk)
		}
	})

	t.Run("discovery failure", func(t *testing.T) {
		if _, served, err := DiscoverFirmwareAPI(failingRESTMapper{}); err == nil || served {
			t.Fatalf("served = %v, err = %v; want false and an error", served, err)
		}
	})
}
