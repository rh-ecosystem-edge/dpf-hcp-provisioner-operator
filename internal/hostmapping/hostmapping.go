// Package hostmapping holds the BMH mapping annotation, the serial
// normalization and the API discovery check shared by the inventory resolver
// and the reboot notifier.
package hostmapping

import "strings"

// NormalizeSerial trims whitespace and upper-cases a DPU serial so the host BMC
// and DPF spellings compare equal.
func NormalizeSerial(s string) string {
	return strings.ToUpper(strings.TrimSpace(s))
}
