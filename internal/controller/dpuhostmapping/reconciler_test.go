package dpuhostmapping

import (
	"errors"
	"testing"

	operatorv1alpha1 "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/api/v1alpha1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/event"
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

	tests := []struct {
		name      string
		mapper    meta.RESTMapper
		want      APIs
		supported bool
	}{
		{
			name:      "prefers v1beta2 and the new agent group",
			mapper:    testMapper(append(baseAPIs(), machineV1, machineV2, agentMachineOld, agentMachineNew)...),
			want:      APIs{Machine: machineV2, AgentMachine: agentMachineNew},
			supported: true,
		},
		{
			name:      "falls back to v1beta1 and the old agent group",
			mapper:    testMapper(append(baseAPIs(), machineV1, agentMachineOld)...),
			want:      APIs{Machine: machineV1, AgentMachine: agentMachineOld},
			supported: true,
		},
		{
			name:   "missing machine",
			mapper: testMapper(append(baseAPIs(), agentMachineNew)...),
		},
		{
			name:   "missing agentmachine",
			mapper: testMapper(append(baseAPIs(), machineV2)...),
		},
		{
			name:   "missing agent",
			mapper: testMapper(requiredGVKs[0], machineV2, agentMachineNew),
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			apis, supported, err := DiscoverAPIs(test.mapper)
			if err != nil {
				t.Fatal(err)
			}
			if supported != test.supported {
				t.Fatalf("supported = %v, want %v", supported, test.supported)
			}
			if apis != test.want {
				t.Fatalf("APIs = %#v, want %#v", apis, test.want)
			}
		})
	}
}

var errTestDiscovery = errors.New("discovery unavailable")

type failingRESTMapper struct {
	meta.RESTMapper
}

func (failingRESTMapper) RESTMapping(schema.GroupKind, ...string) (*meta.RESTMapping, error) {
	return nil, errTestDiscovery
}

func TestDiscoverFirmwareAPI(t *testing.T) {
	tests := []struct {
		name    string
		mapper  meta.RESTMapper
		want    schema.GroupVersionKind
		served  bool
		wantErr bool
	}{
		{name: "served", mapper: testMapper(firmwareComponentsGVK), want: firmwareComponentsGVK, served: true},
		{name: "not installed", mapper: testMapper()},
		{name: "discovery failure", mapper: failingRESTMapper{}, wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			gvk, served, err := DiscoverFirmwareAPI(test.mapper)
			if (err != nil) != test.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, test.wantErr)
			}
			if served != test.served || gvk != test.want {
				t.Fatalf("gvk = %s, served = %v; want %s, %v", gvk, served, test.want, test.served)
			}
		})
	}
}

// The projector repairs metadata, so a metadata-only edit must enqueue it.
// Its own status writes must not, or the watch would loop.
func TestProjectionWatchPredicate(t *testing.T) {
	const other = "other"
	base := &operatorv1alpha1.DPUHostMapping{
		ObjectMeta: metav1.ObjectMeta{
			Generation:      2,
			Labels:          map[string]string{clusterLabel: testClusterName},
			Annotations:     map[string]string{"example.com/keep": "true"},
			OwnerReferences: []metav1.OwnerReference{{Name: "owner"}},
		},
	}
	predicate := projectionWatchPredicate()
	update := func(mutate func(*operatorv1alpha1.DPUHostMapping)) bool {
		next := base.DeepCopy()
		mutate(next)
		return predicate.Update(event.UpdateEvent{ObjectOld: base, ObjectNew: next})
	}

	if update(func(obj *operatorv1alpha1.DPUHostMapping) { obj.Status.Cluster = other }) {
		t.Fatal("a status-only write must not enqueue the projector")
	}
	if !update(func(obj *operatorv1alpha1.DPUHostMapping) { obj.Labels[clusterLabel] = other }) {
		t.Fatal("a label edit must enqueue the projector")
	}
	if !update(func(obj *operatorv1alpha1.DPUHostMapping) { obj.OwnerReferences = nil }) {
		t.Fatal("an owner-reference edit must enqueue the projector")
	}
	if !update(func(obj *operatorv1alpha1.DPUHostMapping) { obj.Generation = 3 }) {
		t.Fatal("a spec change must enqueue the projector")
	}
}
