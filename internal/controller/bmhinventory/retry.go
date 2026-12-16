package bmhinventory

import (
	"time"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/hostmapping"
	"k8s.io/apimachinery/pkg/types"
)

// Each host owns its retry schedule. A scan is retried quickly when the host
// itself is in an inconsistent state (its BMC just failed, or it answered
// without serials or with a partial-looking inventory while DPU hardware may
// still be present), and every window is bounded: past it the host waits for
// the next trigger instead of polling.
const (
	// retryDelay is the fast retry while a host's own inconsistency is fresh.
	retryDelay = 30 * time.Second

	// fastRetryWindow bounds the fast retries after the first observation.
	fastRetryWindow = 5 * time.Minute

	// failureBackoff is the retry for a host whose own BMC keeps failing after
	// the fast window. It is per host: a read failure is about this BMC, not
	// about another host's devices.
	failureBackoff = 10 * time.Minute

	// scanTimeout bounds one whole BMC scan, not one request. Each request
	// already has its own timeout; this stops a BMC that answers slowly from
	// holding the controller's worker while other hosts wait.
	scanTimeout = 5 * time.Minute

	// notReadyReason is the stable annotation text while the BMC answers
	// without serials on a host that may still carry DPU hardware.
	notReadyReason = "the BMC answered without serials while DPU hardware may still be present"

	// partialReason is the event text when a read looks partial.
	partialReason = "the BMC reported a partial inventory while DPU hardware may still be present; rechecking"
)

// hardwareKnown distinguishes "inspected, no DPU" from "not inspected yet".
// Only the NIC list is a reliable inspection marker: SystemVendor can be set
// while the PCIe/NIC walk is still in progress.
func hardwareKnown(bmh *bmov1alpha1.BareMetalHost) bool {
	return bmh.Status.HardwareDetails != nil && len(bmh.Status.HardwareDetails.NIC) > 0
}

// couldCarryDPU reports whether bmh could be the host of a DPU its BMC has not
// reported: its inspection reports DPU hardware, or its NIC inventory is not
// known yet. An inspected host without a DPU-class NIC cannot, so an empty
// scan on such a host is a confirmed absence.
func couldCarryDPU(bmh *bmov1alpha1.BareMetalHost) bool {
	return !hardwareKnown(bmh) || hostmapping.HasDPUHardware(bmh)
}

func (r *Resolver) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// failurePending reports whether this host has an unresolved read failure. It
// keeps the next reconcile scanning even though the stored scan record is
// fresh, until a scan succeeds.
func (r *Resolver) failurePending(key types.NamespacedName) bool {
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	_, ok := r.failureSince[key]
	return ok
}

// failureDelay records the current failure episode and returns how long to
// wait before the next read: fast at first, then the failure backoff.
func (r *Resolver) failureDelay(key types.NamespacedName) time.Duration {
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	now := r.now()
	since, ok := r.failureSince[key]
	if !ok {
		if r.failureSince == nil {
			r.failureSince = make(map[types.NamespacedName]time.Time)
		}
		r.failureSince[key] = now
		return retryDelay
	}
	if now.Sub(since) < fastRetryWindow {
		return retryDelay
	}
	return failureBackoff
}

// clearFailure ends a failure episode after a successful read.
func (r *Resolver) clearFailure(key types.NamespacedName) {
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	delete(r.failureSince, key)
}

// notReadyActive reports whether the host is inside the fast-retry window of
// a NotReady observation.
func (r *Resolver) notReadyActive(key types.NamespacedName) bool {
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	return windowOpen(r.notReadySince[key], r.now())
}

// noteNotReady records the first observation of the inconsistency and reports
// whether the fast window is still open.
func (r *Resolver) noteNotReady(key types.NamespacedName) bool {
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	now := r.now()
	since, ok := r.notReadySince[key]
	if !ok {
		if r.notReadySince == nil {
			r.notReadySince = make(map[types.NamespacedName]time.Time)
		}
		r.notReadySince[key] = now
		return true
	}
	return windowOpen(since, now)
}

// partialRead reports whether a nonempty read on a host that could carry a
// DPU looks like a BMC that answered before its PCIe walk finished, so it
// deserves a bounded recheck. Two shapes qualify:
//
//   - a strict subset of the inventory it is compared with: the published
//     evidence, or, inside a NotReady window, the inventory the window's
//     first partial read shrank from. Keeping that point for the window is
//     what keeps an identical second partial read rechecking;
//   - only the host's own serial (HardwareDetails.SystemVendor.SerialNumber)
//     on a host whose inspection lists DPU hardware. Without prior evidence,
//     other nonempty first reads cannot be distinguished from complete ones.
//
// This is a heuristic with a deliberate tradeoff: a genuine removal looks
// exactly like a partial read, so it costs at most one fast window of
// rechecks. It never changes what is published, so a moved card leaves the
// evidence at once, and a replacement or growth is not a subset and settles
// immediately. No serial is filtered and no vendor string is consulted: a
// DPU exposed as the only chassis is a nonempty read that is neither shape.
func (r *Resolver) partialRead(key types.NamespacedName, bmh *bmov1alpha1.BareMetalHost, stored []string) bool {
	// stored is sanitized: unique once normalized, so only the case changes.
	current := make([]string, 0, len(stored))
	for _, serial := range stored {
		current = append(current, hostmapping.NormalizeSerial(serial))
	}
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	previous, ok := r.partialFrom[key]
	if !ok || !windowOpen(r.notReadySince[key], r.now()) {
		previous = hostmapping.ParseSerials(bmh.Annotations[hostmapping.BMHHardwareSerialsAnnotation])
		ok = false
	}
	if strictSubset(current, previous) {
		if !ok {
			if r.partialFrom == nil {
				r.partialFrom = make(map[types.NamespacedName][]string)
			}
			r.partialFrom[key] = previous
		}
		return true
	}
	own := ""
	if bmh.Status.HardwareDetails != nil {
		own = hostmapping.NormalizeSerial(bmh.Status.HardwareDetails.SystemVendor.SerialNumber)
	}
	return own != "" && hostmapping.HasDPUHardware(bmh) && len(current) == 1 && current[0] == own
}

// strictSubset reports whether every element of sub is in set and set has
// more. Both are normalized, deduplicated lists.
func strictSubset(sub, set []string) bool {
	if len(sub) >= len(set) {
		return false
	}
	members := make(map[string]struct{}, len(set))
	for _, serial := range set {
		members[serial] = struct{}{}
	}
	for _, serial := range sub {
		if _, ok := members[serial]; !ok {
			return false
		}
	}
	return true
}

// startRefresh begins a new refresh episode: a NotReady window left from an
// earlier episode, expired or not, does not shorten this one's fast retries,
// and its partial-read comparison point is dropped with it. A failure episode
// is kept: a failed read does not write a record, so its retries also arrive
// here and must keep their backoff.
func (r *Resolver) startRefresh(key types.NamespacedName) {
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	delete(r.notReadySince, key)
	delete(r.partialFrom, key)
}

// clearRetries forgets every per-host window after a scan settles the host.
func (r *Resolver) clearRetries(key types.NamespacedName) {
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	delete(r.failureSince, key)
	delete(r.notReadySince, key)
	delete(r.partialFrom, key)
}

// forget releases the per-host state when the BMH goes away.
func (r *Resolver) forget(key types.NamespacedName) {
	r.clearRetries(key)
	r.clearFailureMessage(key)
}

// windowOpen reports whether since is set and younger than fastRetryWindow.
func windowOpen(since, now time.Time) bool {
	return !since.IsZero() && now.Sub(since) < fastRetryWindow
}
