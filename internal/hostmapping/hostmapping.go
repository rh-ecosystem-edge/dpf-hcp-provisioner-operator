// Package hostmapping holds the BMH mapping annotation and the serial
// normalization shared by the inventory resolver and the reboot notifier.
package hostmapping

import (
	"sort"
	"strings"
)

// BMHSerialsAnnotation is set on a BareMetalHost by the inventory resolver. Its
// value is a comma-separated list of DPU serial numbers known to DPF.
const BMHSerialsAnnotation = "host.dpu.hcp.io/dpu-serials"

// BMHSerialsErrorAnnotation records why the last BMC inventory scan failed. It
// is removed on the next successful scan; its presence means the serial
// annotation is stale or absent.
const BMHSerialsErrorAnnotation = "host.dpu.hcp.io/dpu-serials-error"

// NormalizeSerial trims whitespace and upper-cases a DPU serial so the host BMC
// and DPF spellings compare equal.
func NormalizeSerial(s string) string {
	return strings.ToUpper(strings.TrimSpace(s))
}

// ParseSerials parses a comma-separated serial list, normalizes each entry,
// drops empties, deduplicates, and sorts the result. It returns nil for an
// empty or punctuation-only value.
func ParseSerials(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	seen := make(map[string]struct{})
	out := make([]string, 0, 4)
	for _, part := range strings.Split(raw, ",") {
		serial := NormalizeSerial(part)
		if serial == "" {
			continue
		}
		if _, ok := seen[serial]; ok {
			continue
		}
		seen[serial] = struct{}{}
		out = append(out, serial)
	}
	if len(out) == 0 {
		return nil
	}
	sort.Strings(out)
	return out
}
