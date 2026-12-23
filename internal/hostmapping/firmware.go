package hostmapping

import (
	"sort"
	"strings"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
)

// NICSerials returns the normalized serials of the NIC firmware components.
// Only component names prefixed with "nic:" count. The whole suffix is the
// serial: HFC does not distinguish a real serial from an Ironic resource ID,
// so callers must accept only an exact match to a serial observed on a
// DPUDevice and never infer a card from a slot, a prefix or a sibling.
func NICSerials(components []bmov1alpha1.FirmwareComponentStatus) []string {
	seen := make(map[string]struct{}, len(components))
	var out []string
	for _, component := range components {
		name := strings.TrimSpace(component.Component)
		if !strings.HasPrefix(name, bmov1alpha1.NICComponentPrefix) {
			continue
		}
		serial := NormalizeSerial(strings.TrimPrefix(name, bmov1alpha1.NICComponentPrefix))
		if serial == "" {
			continue
		}
		if _, duplicate := seen[serial]; duplicate {
			continue
		}
		seen[serial] = struct{}{}
		out = append(out, serial)
	}
	sort.Strings(out)
	return out
}

// HasNICSerial reports whether components contain an exact normalized match
// for observedSerial. observedSerial must already be normalized and nonempty.
func HasNICSerial(components []bmov1alpha1.FirmwareComponentStatus, observedSerial string) bool {
	if observedSerial == "" {
		return false
	}
	for _, serial := range NICSerials(components) {
		if serial == observedSerial {
			return true
		}
	}
	return false
}
