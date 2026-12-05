package bmhinventory

import (
	"strings"
	"time"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

const (
	// notReadyRetryDelay matches the bounded fast retry used by the installer
	// for the same race: a BMC that answers Redfish before it has populated its
	// inventory must be retried quickly, not at the 10-minute resync.
	notReadyRetryDelay = 10 * time.Second
	// maxNotReadyAttempts bounds the fast window to two minutes.
	maxNotReadyAttempts = 12
	// freshBMHWindow keeps the fast retry for hosts whose inspection has not
	// populated status.hardware yet, without retrying settled non-DPU hosts.
	freshBMHWindow = 15 * time.Minute

	// PCI IDs from DPF (internal/provisioning/utils/pci/pci.go). Keep this set
	// in sync with DPF's detector when a new DPU generation appears.
	nvidiaVendorID     = "15b3"
	blueField2DeviceID = "a2d6"
	blueField3DeviceID = "a2dc"
	blueField4DeviceID = "a2df"
	// ConnectX-9 is how BlueField-4 CMX presents its two cards; a plain
	// ConnectX-9 NIC also matches, which only costs one bounded retry window.
	connectX9DeviceID = "1025"
)

var dpuPCIDeviceIDs = map[string]struct{}{
	blueField2DeviceID: {},
	blueField3DeviceID: {},
	blueField4DeviceID: {},
	connectX9DeviceID:  {},
}

// shouldFastRetry decides whether an empty BMC inventory is a transient
// condition worth retrying in seconds. Hardware is the only positive signal
// that a serial is expected; freshness covers the window before inspection
// populates status.hardware.
func shouldFastRetry(bmh *bmov1alpha1.BareMetalHost, now time.Time) (bool, string) {
	if hasDPUHardware(bmh) {
		return true, "BareMetalHost hardware reports a BlueField"
	}
	if hardwareKnown(bmh) {
		return false, ""
	}
	if bmhFresh(bmh, now) {
		return true, "hardware not inspected yet on a fresh host"
	}
	return false, ""
}

// hasDPUHardware reports whether the BMH inventory lists a DPU-class PCI
// function (BlueField-2/3/4 or the ConnectX-9 cards of a BlueField-4 CMX).
func hasDPUHardware(bmh *bmov1alpha1.BareMetalHost) bool {
	if bmh.Status.HardwareDetails == nil {
		return false
	}
	for _, nic := range bmh.Status.HardwareDetails.NIC {
		if isDPUModel(nic.Model) {
			return true
		}
	}
	return false
}

// hardwareKnown distinguishes "inspected, no DPU" from "not inspected yet".
func hardwareKnown(bmh *bmov1alpha1.BareMetalHost) bool {
	hardware := bmh.Status.HardwareDetails
	if hardware == nil {
		return false
	}
	return len(hardware.NIC) > 0 || hardware.SystemVendor.Manufacturer != ""
}

// bmhFresh covers the gap between BMH creation/power-on and inspection, where
// status.hardware is still empty. The timestamps are the latest evidence that
// the host is new or was just provisioned.
func bmhFresh(bmh *bmov1alpha1.BareMetalHost, now time.Time) bool {
	switch bmh.Status.Provisioning.State {
	case bmov1alpha1.StateRegistering, bmov1alpha1.StatePreparing, bmov1alpha1.StateProvisioning:
		return true
	}
	cutoff := now.Add(-freshBMHWindow)
	for _, timestamp := range []metav1.Time{
		bmh.CreationTimestamp,
		bmh.Status.OperationHistory.Register.End,
		bmh.Status.OperationHistory.Provision.Start,
		bmh.Status.OperationHistory.Provision.End,
	} {
		if !timestamp.IsZero() && timestamp.After(cutoff) {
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

// nextNotReadyAttempt counts the fast retries for one BMH. The map is bounded
// by the number of BMHs and reset as soon as the inventory resolves.
func (r *Resolver) nextNotReadyAttempt(bmh *bmov1alpha1.BareMetalHost) int {
	r.notReadyMu.Lock()
	defer r.notReadyMu.Unlock()
	if r.notReadyAttempts == nil {
		r.notReadyAttempts = make(map[types.UID]int)
	}
	r.notReadyAttempts[bmh.UID]++
	return r.notReadyAttempts[bmh.UID]
}

func (r *Resolver) clearNotReady(bmh *bmov1alpha1.BareMetalHost) {
	r.notReadyMu.Lock()
	defer r.notReadyMu.Unlock()
	delete(r.notReadyAttempts, bmh.UID)
}
