// Package hostmapping holds the BMH mapping annotation, the serial
// normalization and the API discovery check shared by the inventory resolver
// and the reboot notifier.
package hostmapping

import (
	"sort"
	"strings"
)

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
