package hostmapping

import (
	"testing"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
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
