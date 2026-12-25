// Package hostmapping holds the BMH mapping annotation, the serial
// normalization and the API discovery check shared by the inventory resolver
// and the reboot notifier.
package hostmapping

import (
	"slices"
	"strings"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

const (
	// BMHDPUNodeAnnotation is the explicit server association on a
	// BareMetalHost. Its value is <namespace>/<name> of the DPUNode. A present
	// but malformed value is invalid; it never enables the firmware fallback.
	BMHDPUNodeAnnotation = "host.dpu.hcp.io/dpu-node"
)

// NormalizeSerial trims whitespace and upper-cases a DPU serial so the host BMC
// and DPF spellings compare equal.
func NormalizeSerial(s string) string {
	return strings.ToUpper(strings.TrimSpace(s))
}

// DPUNodeClaim reads the explicit association from a BMH. present reports
// whether the annotation exists at all, so a caller can tell an absent
// annotation (firmware fallback allowed) from a present but malformed one
// (invalid, no fallback). The value must be <namespace>/<name>.
func DPUNodeClaim(annotations map[string]string) (namespace, name string, present bool) {
	value, present := annotations[BMHDPUNodeAnnotation]
	if !present {
		return "", "", false
	}
	value = strings.TrimSpace(value)
	if strings.Count(value, "/") != 1 {
		return "", "", true
	}
	namespace, name, _ = strings.Cut(value, "/")
	namespace, name = strings.TrimSpace(namespace), strings.TrimSpace(name)
	if namespace == "" || name == "" {
		return "", "", true
	}
	return namespace, name, true
}

// NICSerials returns the normalized serials of the NIC firmware components.
// Only component names prefixed with "nic:" count. The whole suffix is the
// serial: HFC does not distinguish a real serial from an Ironic resource ID,
// so callers must accept only an exact match to a serial observed on a
// DPUDevice and never infer a card from a slot, a prefix or a sibling.
func NICSerials(components []bmov1alpha1.FirmwareComponentStatus) []string {
	var out []string
	for _, component := range components {
		if serial, ok := nicSerial(component.Component); ok {
			out = append(out, serial)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// nicSerial parses one NIC firmware component name. The whole suffix is the
// serial: HFC does not distinguish a real serial from an Ironic resource ID.
func nicSerial(component string) (string, bool) {
	name := strings.TrimSpace(component)
	serial, ok := strings.CutPrefix(name, bmov1alpha1.NICComponentPrefix)
	if !ok {
		return "", false
	}
	serial = NormalizeSerial(serial)
	return serial, serial != ""
}

// HasNICSerial reports whether components contain an exact normalized match
// for observedSerial. observedSerial must already be normalized and nonempty.
func HasNICSerial(components []bmov1alpha1.FirmwareComponentStatus, observedSerial string) bool {
	return slices.ContainsFunc(components, func(component bmov1alpha1.FirmwareComponentStatus) bool {
		serial, ok := nicSerial(component.Component)
		return ok && serial == observedSerial
	})
}

// IsServed reports whether the cluster serves gvk. A no-match error means the
// API is not installed and returns false; any other discovery error is
// returned so the caller does not mistake an outage for a missing API.
func IsServed(mapper meta.RESTMapper, gvk schema.GroupVersionKind) (bool, error) {
	_, err := mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
	if err == nil {
		return true, nil
	}
	if meta.IsNoMatchError(err) {
		return false, nil
	}
	return false, err
}
