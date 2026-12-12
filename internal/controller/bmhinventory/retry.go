package bmhinventory

import (
	"hash/fnv"
	"time"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/hostmapping"
	"k8s.io/apimachinery/pkg/types"
)

// Each host owns its retry schedule. A scan is retried quickly when the host
// itself is in an inconsistent state (its claim is not visible on its BMC, or
// the BMC just failed), and every host is re-read once per sweep. Nothing
// makes one host retry because another host's DPUDevice is unclaimed: that was
// a fleet-wide multiplier, not evidence about this BMC.
const (
	// retryDelay is the fast retry while a host's own inconsistency is fresh.
	retryDelay = 30 * time.Second

	// fastRetryWindow bounds the fast retries after the first observation.
	fastRetryWindow = 5 * time.Minute

	// failureBackoff is the retry for a host whose own BMC keeps failing after
	// the fast window. It is per host: a read failure is about this BMC, not
	// about another host's DPUDevice. A host whose claim the BMC does not
	// report does not use this delay; it waits for the sweep instead, because
	// polling it would be polling for a moved card.
	failureBackoff = 10 * time.Minute

	// defaultSyncInterval is the sweep period when the Resolver does not set
	// one. Each host is read every SyncInterval plus a per-host jitter of up
	// to SyncInterval, so no host is read more often than once per interval.
	defaultSyncInterval = time.Hour

	// notReadyReason is the stable annotation text while the host claims a DPU
	// serial its BMC does not report yet.
	notReadyReason = "the BMC does not report a claimed DPU serial yet"
)

// hardwareKnown distinguishes "inspected, no DPU" from "not inspected yet".
// Only the NIC list is a reliable inspection marker: SystemVendor can be set
// while the PCIe/NIC walk is still in progress.
func hardwareKnown(bmh *bmov1alpha1.BareMetalHost) bool {
	return bmh.Status.HardwareDetails != nil && len(bmh.Status.HardwareDetails.NIC) > 0
}

// couldCarryDPU reports whether bmh could be the host of a DPUDevice it does
// not claim yet: its inspection reports DPU hardware, or its NIC inventory is
// not known yet. An inspected host without a DPU-class NIC cannot.
func couldCarryDPU(bmh *bmov1alpha1.BareMetalHost) bool {
	return !hardwareKnown(bmh) || hostmapping.HasDPUHardware(bmh)
}

func (r *Resolver) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// syncInterval is the configured sweep period.
func (r *Resolver) syncInterval() time.Duration {
	if r.SyncInterval > 0 {
		return r.SyncInterval
	}
	return defaultSyncInterval
}

// scanDueAt is when the next sweep of this host is due, spread by a stable
// per-host jitter so a restart or a fresh install does not read every BMC at
// the same moment.
func (r *Resolver) scanDueAt(bmh *bmov1alpha1.BareMetalHost, record time.Time) time.Time {
	interval := r.syncInterval()
	return record.Add(interval + hostJitter(bmh, interval))
}

// nextScanDelay is the remaining time until this host's sweep is due. A host
// that has never produced a record waits one full sweep.
func (r *Resolver) nextScanDelay(bmh *bmov1alpha1.BareMetalHost, record time.Time) time.Duration {
	if record.IsZero() {
		return r.syncInterval() + hostJitter(bmh, r.syncInterval())
	}
	delay := r.scanDueAt(bmh, record).Sub(r.now())
	if delay <= 0 {
		return r.syncInterval() + hostJitter(bmh, r.syncInterval())
	}
	return delay
}

// hostJitter derives a stable duration in [0, max) from the host identity.
func hostJitter(bmh *bmov1alpha1.BareMetalHost, max time.Duration) time.Duration {
	if max <= 0 {
		return 0
	}
	hash := fnv.New64a()
	_, _ = hash.Write([]byte(bmh.Namespace + "/" + bmh.Name))
	return time.Duration(hash.Sum64() % uint64(max))
}

// failurePending reports whether this host has an unresolved read failure. It
// keeps the next reconcile scanning even though the stored scan record is
// unchanged, until a scan succeeds.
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

// notReadyActive mirrors failureActive for a host whose claim is not visible
// on its own BMC.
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

// verifyActive reports whether a DPUDevice event asked this host to confirm
// its stored inventory with a fresh read. A claim is only ever created by a
// scan, so evidence that predates the device is checked, not trusted. The
// request has no expiry: it must survive a queue backlog and a failed read.
func (r *Resolver) verifyActive(key types.NamespacedName) bool {
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	_, ok := r.verifyPending[key]
	return ok
}

// markVerify schedules one verification read for this host. Device events come
// from several informer goroutines, and the read itself runs on a worker, so
// the per-host state is mutex-protected.
func (r *Resolver) markVerify(key types.NamespacedName) {
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	if r.verifyPending == nil {
		r.verifyPending = make(map[types.NamespacedName]struct{})
	}
	r.verifyPending[key] = struct{}{}
}

// clearVerify drops the verification request after a scan has run.
func (r *Resolver) clearVerify(key types.NamespacedName) {
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	delete(r.verifyPending, key)
}

// clearRetries forgets every per-host window after a scan settles the host.
func (r *Resolver) clearRetries(key types.NamespacedName) {
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	delete(r.failureSince, key)
	delete(r.notReadySince, key)
	delete(r.verifyPending, key)
}

// forget releases the per-host state when the BMH goes away.
func (r *Resolver) forget(key types.NamespacedName) {
	r.clearRetries(key)
}

// windowOpen reports whether since is set and younger than fastRetryWindow.
func windowOpen(since, now time.Time) bool {
	return !since.IsZero() && now.Sub(since) < fastRetryWindow
}
