package bmhinventory

import (
	"time"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
)

const (
	// retryDelay is the short retry used while a serial is still expected: a
	// BMC that answers Redfish before it has populated its inventory, or a
	// transient network/5xx failure, is retried in seconds rather than at the
	// 10-minute resync. It is not bounded: a host that reports a DPU but whose
	// BMH is late to expose the serial keeps retrying until it matches.
	retryDelay = 30 * time.Second

	// notReadyReason is the stable annotation text while the BMH hardware
	// reports a DPU that the BMC inventory has not exposed yet. It is a pure
	// function of the BMH: nothing here depends on time, and inspection
	// populating hardware is itself a BMH update that wakes the controller.
	notReadyReason = "BareMetalHost hardware reports a BlueField"
)

// hardwareKnown distinguishes "inspected, no DPU" from "not inspected yet".
// Only the NIC list is a reliable inspection marker: SystemVendor can be set
// while the PCIe/NIC walk is still in progress.
func hardwareKnown(bmh *bmov1alpha1.BareMetalHost) bool {
	return bmh.Status.HardwareDetails != nil && len(bmh.Status.HardwareDetails.NIC) > 0
}
