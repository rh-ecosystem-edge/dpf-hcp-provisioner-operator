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
	// notReadyWindow bounds the fast retry to two minutes from the first
	// NotReady observation. It is time-based, not attempt-counted, so a spurious
	// reconcile cannot consume the window.
	notReadyWindow = 2 * time.Minute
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
// Only the NIC list is a reliable inspection marker: SystemVendor can be set
// while the PCIe/NIC walk is still in progress.
func hardwareKnown(bmh *bmov1alpha1.BareMetalHost) bool {
	return bmh.Status.HardwareDetails != nil && len(bmh.Status.HardwareDetails.NIC) > 0
}

// bmhFresh covers the gap between BMH power-on and inspection, where
// status.hardware is still empty. BMO's provisioning state and operation
// history are the evidence; object creation time is deliberately not used
// (an imported or recreated object can carry a misleading timestamp).
func bmhFresh(bmh *bmov1alpha1.BareMetalHost, now time.Time) bool {
	switch bmh.Status.Provisioning.State {
	case bmov1alpha1.StateRegistering, bmov1alpha1.StatePreparing, bmov1alpha1.StateProvisioning:
		return true
	}
	cutoff := now.Add(-freshBMHWindow)
	for _, timestamp := range []metav1.Time{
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

// notReadyState is the bounded fast-retry window for one BMH name. The window
// is time-based: repeated reconciles inside it (for example the 10 s requeue)
// do not shorten it. The UID is stored so a same-name replacement starts clean.
type notReadyState struct {
	uid        types.UID
	since      time.Time
	reason     string
	generation int64
	gaveUp     bool
}

// noteNotReady records a NotReady observation for a BMH and reports how long it
// has been not ready, whether the window is exhausted, and whether this is the
// first observation for the current episode. A reason change (for example
// inspection completing and reporting a BlueField), a spec change (a new BMC
// address or credentials) or a recreated object (new UID) starts a fresh window.
func (r *Resolver) noteNotReady(bmh *bmov1alpha1.BareMetalHost, reason string) (elapsed time.Duration, gaveUp, first bool) {
	r.notReadyMu.Lock()
	defer r.notReadyMu.Unlock()
	if r.notReadyStates == nil {
		r.notReadyStates = make(map[types.NamespacedName]*notReadyState)
	}
	key := types.NamespacedName{Namespace: bmh.Namespace, Name: bmh.Name}
	now := r.now()
	state, ok := r.notReadyStates[key]
	if !ok || state.uid != bmh.UID || state.reason != reason || state.generation != bmh.Generation {
		state = &notReadyState{uid: bmh.UID, since: now, reason: reason, generation: bmh.Generation}
		r.notReadyStates[key] = state
		first = true
	}
	elapsed = now.Sub(state.since)
	if !state.gaveUp && elapsed > notReadyWindow {
		state.gaveUp = true
	}
	return elapsed, state.gaveUp, first
}

func (r *Resolver) clearNotReady(bmh *bmov1alpha1.BareMetalHost) {
	r.clearNotReadyByName(types.NamespacedName{Namespace: bmh.Namespace, Name: bmh.Name})
}

func (r *Resolver) clearNotReadyByName(key types.NamespacedName) {
	r.notReadyMu.Lock()
	defer r.notReadyMu.Unlock()
	delete(r.notReadyStates, key)
}

func (r *Resolver) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}
