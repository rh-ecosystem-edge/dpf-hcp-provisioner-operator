package hostmapping

import "strings"

const (
	// BMHDPUNodeAnnotation is the explicit server association on a
	// BareMetalHost. Its value is the name of the DPUNode in the DPF namespace.
	// A present but empty value is invalid; it never enables the firmware
	// inventory fallback.
	BMHDPUNodeAnnotation = "host.dpu.hcp.io/dpu-node"
)

// DPUNodeClaim reads the explicit association from a BMH. present reports
// whether the annotation exists at all, so a caller can tell an absent
// annotation (firmware fallback allowed) from a present but empty one
// (invalid, no fallback). The returned name is trimmed.
func DPUNodeClaim(annotations map[string]string) (name string, present bool) {
	value, present := annotations[BMHDPUNodeAnnotation]
	if !present {
		return "", false
	}
	return strings.TrimSpace(value), true
}
