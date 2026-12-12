package hostmapping

import (
	"errors"
	"testing"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

func TestIsDPUModel(t *testing.T) {
	tests := []struct {
		model string
		want  bool
	}{
		{"0x15b3 0xa2d6", true},  // BlueField-2
		{"0x15b3 0xa2dc", true},  // BlueField-3
		{"0x15b3 0xa2df", true},  // BlueField-4
		{"0x15b3 0x1025", true},  // BlueField-4 CMX ConnectX-9
		{"15b3:a2df", true},      // tolerate the lspci colon form
		{"0x15b3 0x101b", false}, // ConnectX-6 Dx
		{"0x8086 0x1572", false}, // Intel NIC
		{"0x15b3", false},
		{"", false},
	}
	for _, test := range tests {
		if got := isDPUModel(test.model); got != test.want {
			t.Errorf("isDPUModel(%q) = %v, want %v", test.model, got, test.want)
		}
	}
}

func TestHasDPUHardware(t *testing.T) {
	bmh := &bmov1alpha1.BareMetalHost{}
	if HasDPUHardware(bmh) {
		t.Fatal("a host with no hardware details reports a DPU")
	}
	bmh.Status.HardwareDetails = &bmov1alpha1.HardwareDetails{
		NIC: []bmov1alpha1.NIC{{Model: "0x15b3 0xa2dc"}},
	}
	if !HasDPUHardware(bmh) {
		t.Fatal("a BlueField NIC was not reported as DPU hardware")
	}
	bmh.Status.HardwareDetails.NIC = []bmov1alpha1.NIC{{Model: "0x15b3 0x101b"}}
	if HasDPUHardware(bmh) {
		t.Fatal("a ConnectX-6 NIC was reported as DPU hardware")
	}
}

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
