package bmhinventory

import (
	"time"

	"k8s.io/apimachinery/pkg/types"
)

// Each host owns its retry schedule. A scan is retried quickly when the host
// itself is in an inconsistent state (its BMC just failed, answered without
// serials, or returned a shrinking inventory), and every window is bounded:
// past it the host waits for the next trigger instead of polling.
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

	// notReadyReason is the stable event text while the BMC answers without
	// serials. The last known inventory is kept until a read replaces it.
	notReadyReason = "the BMC answered without serials"

	// partialReason is the event text when a read shrinks the stored inventory.
	partialReason = "the BMC reported fewer serials than the stored inventory; rechecking"
)

// hostState is the in-memory retry state for one host. It is deliberately not
// persisted: a restart loses an in-flight recheck, never the published
// evidence.
type hostState struct {
	failureSince time.Time
	retryAt      time.Time
	retryUntil   time.Time
}

func (r *Resolver) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *Resolver) stateFor(key types.NamespacedName) *hostState {
	if r.state == nil {
		r.state = make(map[types.NamespacedName]*hostState)
	}
	state := r.state[key]
	if state == nil {
		state = &hostState{}
		r.state[key] = state
	}
	return state
}

// failurePending reports whether this host has an unresolved read failure. It
// keeps the next reconcile scanning even though the stored scan record is
// fresh, until a scan succeeds.
func (r *Resolver) failurePending(key types.NamespacedName) bool {
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	state := r.state[key]
	return state != nil && !state.failureSince.IsZero()
}

// failureDelay records the current failure episode and returns how long to
// wait before the next read: fast at first, then the failure backoff.
func (r *Resolver) failureDelay(key types.NamespacedName) time.Duration {
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	state := r.stateFor(key)
	now := r.now()
	if state.failureSince.IsZero() {
		state.failureSince = now
		return retryDelay
	}
	if now.Sub(state.failureSince) < fastRetryWindow {
		return retryDelay
	}
	return failureBackoff
}

// clearFailure ends a failure episode after a successful read.
func (r *Resolver) clearFailure(key types.NamespacedName) {
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	if state := r.state[key]; state != nil {
		state.failureSince = time.Time{}
	}
}

// retryDue reports whether a pending recheck is due. A recheck scheduled for
// later returns its remaining delay so a reconcile does not scan early.
func (r *Resolver) retryDue(key types.NamespacedName, now time.Time) (bool, time.Duration) {
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	state := r.state[key]
	if state == nil || state.retryAt.IsZero() {
		return false, 0
	}
	if !state.retryUntil.IsZero() && !now.Before(state.retryUntil) {
		state.retryAt = time.Time{}
		state.retryUntil = time.Time{}
		return false, 0
	}
	if now.Before(state.retryAt) {
		return false, state.retryAt.Sub(now)
	}
	return true, 0
}

// retryState returns the pending recheck for a host.
func (r *Resolver) retryState(key types.NamespacedName) (time.Time, time.Time) {
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	state := r.state[key]
	if state == nil {
		return time.Time{}, time.Time{}
	}
	return state.retryAt, state.retryUntil
}

// setRetry schedules a recheck. A zero until means a single confirmation;
// otherwise the recheck repeats until the deadline.
func (r *Resolver) setRetry(key types.NamespacedName, at, until time.Time) {
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	state := r.stateFor(key)
	state.retryAt = at
	state.retryUntil = until
}

// clearRetry drops a pending recheck.
func (r *Resolver) clearRetry(key types.NamespacedName) {
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	if state := r.state[key]; state != nil {
		state.retryAt = time.Time{}
		state.retryUntil = time.Time{}
	}
}

// forget releases the per-host state when the BMH goes away.
func (r *Resolver) forget(key types.NamespacedName) {
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	delete(r.state, key)
}
