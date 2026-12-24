package hostmapping

import (
	"errors"
	"reflect"
	"testing"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// failingMapper fails every lookup with a discovery error that is not a
// no-match.
type failingMapper struct {
	meta.RESTMapper
}

var errDiscovery = errors.New("discovery unavailable")

func (failingMapper) RESTMapping(schema.GroupKind, ...string) (*meta.RESTMapping, error) {
	return nil, errDiscovery
}

func TestIsServed(t *testing.T) {
	bmhGVK := bmov1alpha1.GroupVersion.WithKind("BareMetalHost")
	served := meta.NewDefaultRESTMapper([]schema.GroupVersion{bmov1alpha1.GroupVersion})
	served.Add(bmhGVK, meta.RESTScopeNamespace)

	tests := []struct {
		name    string
		mapper  meta.RESTMapper
		want    bool
		wantErr error
	}{
		{name: "served", mapper: served, want: true},
		{name: "not installed", mapper: meta.NewDefaultRESTMapper([]schema.GroupVersion{bmov1alpha1.GroupVersion})},
		{name: "discovery failure", mapper: failingMapper{}, wantErr: errDiscovery},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := IsServed(test.mapper, bmhGVK)
			if !errors.Is(err, test.wantErr) {
				t.Fatalf("err = %v, want %v", err, test.wantErr)
			}
			if got != test.want {
				t.Fatalf("IsServed = %v, want %v", got, test.want)
			}
		})
	}
}

func TestDPUNodeClaim(t *testing.T) {
	tests := []struct {
		name          string
		annotations   map[string]string
		wantNamespace string
		wantName      string
		wantPresent   bool
	}{
		{name: "no annotations", annotations: nil},
		{name: "unrelated annotation", annotations: map[string]string{"example.com/other": "dpu-node-7"}},
		{
			name:        "present but empty",
			annotations: map[string]string{BMHDPUNodeAnnotation: ""},
			wantPresent: true,
		},
		{
			name:        "present but blank",
			annotations: map[string]string{BMHDPUNodeAnnotation: "   "},
			wantPresent: true,
		},
		{
			name:        "name without namespace is invalid",
			annotations: map[string]string{BMHDPUNodeAnnotation: "dpu-node-7"},
			wantPresent: true,
		},
		{
			name:          "explicit claim",
			annotations:   map[string]string{BMHDPUNodeAnnotation: "dpf-operator-system/dpu-node-7"},
			wantNamespace: "dpf-operator-system",
			wantName:      "dpu-node-7",
			wantPresent:   true,
		},
		{
			name:          "surrounding whitespace is not part of the name",
			annotations:   map[string]string{BMHDPUNodeAnnotation: "  dpf-operator-system/dpu-node-7\t"},
			wantNamespace: "dpf-operator-system",
			wantName:      "dpu-node-7",
			wantPresent:   true,
		},
		{
			name:        "an extra path element is invalid",
			annotations: map[string]string{BMHDPUNodeAnnotation: "dpf-operator-system/dpu-node-7/extra"},
			wantPresent: true,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			namespace, name, present := DPUNodeClaim(test.annotations)
			if namespace != test.wantNamespace || name != test.wantName || present != test.wantPresent {
				t.Fatalf("DPUNodeClaim() = %q, %q, %v, want %q, %q, %v",
					namespace, name, present, test.wantNamespace, test.wantName, test.wantPresent)
			}
		})
	}
}

func components(names ...string) []bmov1alpha1.FirmwareComponentStatus {
	out := make([]bmov1alpha1.FirmwareComponentStatus, 0, len(names))
	for _, name := range names {
		out = append(out, bmov1alpha1.FirmwareComponentStatus{Component: name})
	}
	return out
}

func TestNICSerials(t *testing.T) {
	tests := []struct {
		name       string
		components []bmov1alpha1.FirmwareComponentStatus
		want       []string
	}{
		{
			name:       "exact serial",
			components: components("nic:MT2536600EMJ"),
			want:       []string{"MT2536600EMJ"},
		},
		{
			name:       "padding and case are normalized",
			components: components("  nic: mt2536600emj\t"),
			want:       []string{"MT2536600EMJ"},
		},
		{
			name: "duplicates collapse",
			components: components(
				"nic:MT2536600EMJ",
				"nic: mt2536600emj ",
				"nic:MT2536600EMJ",
			),
			want: []string{"MT2536600EMJ"},
		},
		{
			name: "blank serials are dropped",
			components: components(
				"nic:",
				"nic:   ",
				"nic:\t",
			),
			want: nil,
		},
		{
			name: "non-NIC components are ignored",
			components: components(
				"bmc",
				"bios",
				"NIC:MT2536600EMJ",
				"nic",
				"nicMT2536600EMJ",
				"nic:MT2536600EMJ",
			),
			want: []string{"MT2536600EMJ"},
		},
		{
			name: "a resource ID is a literal string, not a serial to parse",
			components: components(
				"nic:NIC.Integrated.1-1-1",
				"nic:MT2536600EMJ",
			),
			want: []string{"MT2536600EMJ", "NIC.INTEGRATED.1-1-1"},
		},
		{
			name:       "no components",
			components: nil,
			want:       nil,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := NICSerials(test.components); !reflect.DeepEqual(got, test.want) {
				t.Fatalf("NICSerials() = %#v, want %#v", got, test.want)
			}
		})
	}
}

func TestHasNICSerialRequiresAnExactObservedMatch(t *testing.T) {
	inventory := components(
		"nic:MT2536600EMJ",
		"nic:NIC.Integrated.1-1-1",
	)
	for _, observed := range []string{"MT2536600EMJ", "NIC.INTEGRATED.1-1-1"} {
		if !HasNICSerial(inventory, observed) {
			t.Fatalf("HasNICSerial(%q) = false, want an exact match", observed)
		}
	}
	for _, observed := range []string{"", "MT2536600EM", "MT2536600EMJX", "1-1-1", "NIC.INTEGRATED.1"} {
		if HasNICSerial(inventory, observed) {
			t.Fatalf("HasNICSerial(%q) = true, want no partial or empty match", observed)
		}
	}
}
