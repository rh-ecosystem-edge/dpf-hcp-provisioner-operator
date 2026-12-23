package hostmapping

import (
	"reflect"
	"testing"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
)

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
