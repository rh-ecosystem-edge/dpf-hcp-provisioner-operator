// Package hostmapping holds the BMH mapping annotation, the serial
// normalization and the API discovery check shared by the inventory resolver
// and the DPU host mapping projector.
package hostmapping

import (
	"sort"
	"strings"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
)

// DPU-class PCI functions. Keep this set in sync with DPF's detector
// (internal/provisioning/utils/pci/pci.go) when a new DPU generation appears.
const (
	nvidiaVendorID     = "15b3"
	blueField2DeviceID = "a2d6"
	blueField3DeviceID = "a2dc"
	blueField4DeviceID = "a2df"
	// ConnectX-9 is how BlueField-4 CMX presents its two cards; a plain
	// ConnectX-9 NIC also matches.
	connectX9DeviceID = "1025"
)

var dpuPCIDeviceIDs = map[string]struct{}{
	blueField2DeviceID: {},
	blueField3DeviceID: {},
	blueField4DeviceID: {},
	connectX9DeviceID:  {},
}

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

// HasDPUHardware reports whether the BMH inventory lists a DPU-class PCI
// function (BlueField-2/3/4 or the ConnectX-9 cards of a BlueField-4 CMX). It
// is the positive evidence that a serial is expected from the BMC.
func HasDPUHardware(bmh *bmov1alpha1.BareMetalHost) bool {
	if bmh == nil || bmh.Status.HardwareDetails == nil {
		return false
	}
	for _, nic := range bmh.Status.HardwareDetails.NIC {
		if isDPUModel(nic.Model) {
			return true
		}
	}
	return false
}

// isDPUModel parses the "0x15b3 0xa2dc" model form used by the hardware
// inventory and accepts "15b3:a2dc" too.
func isDPUModel(model string) bool {
	fields := strings.Fields(strings.ToLower(strings.ReplaceAll(model, ":", " ")))
	if len(fields) < 2 {
		return false
	}
	vendor := strings.TrimPrefix(fields[0], "0x")
	device := strings.TrimPrefix(fields[1], "0x")
	if vendor != nvidiaVendorID {
		return false
	}
	_, ok := dpuPCIDeviceIDs[device]
	return ok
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
