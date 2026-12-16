package bmhinventory

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/hostmapping"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/event"
)

func hardwareBMH(models ...string) *bmov1alpha1.BareMetalHost {
	bmh := testBMH()
	bmh.Status.HardwareDetails = &bmov1alpha1.HardwareDetails{
		SystemVendor: bmov1alpha1.HardwareSystemVendor{Manufacturer: "Dell Inc."},
	}
	for _, model := range models {
		bmh.Status.HardwareDetails.NIC = append(bmh.Status.HardwareDetails.NIC,
			bmov1alpha1.NIC{Name: "nic", Model: model})
	}
	return bmh
}

const (
	blueField3  = "0x15b3 0xa2dc"
	blueField4  = "0x15b3 0xa2df"
	connectX9   = "0x15b3 0x1025"
	connectX6Dx = "0x15b3 0x101b"
	otherSerial = "MT2228T01818"
	nicSerial   = "MT2228T01816" // a ConnectX serial, never a DPUDevice
)

func seenOf(t *testing.T, c client.Client, bmh *bmov1alpha1.BareMetalHost) string {
	t.Helper()
	return bmhFrom(t, c, bmh).Annotations[hostmapping.BMHHardwareSerialsAnnotation]
}

// inspectedAt is when the tests' re-inspections finish: later than the
// records they stamp, so it is a new inspection.
var inspectedAt = testNow.Add(time.Hour)

// finishInspection records on the live BMH that Metal3 finished an inspection
// at end with an unchanged NIC list, and returns the BMH before and after.
func finishInspection(t *testing.T, c client.Client, bmh *bmov1alpha1.BareMetalHost, end time.Time) (*bmov1alpha1.BareMetalHost, *bmov1alpha1.BareMetalHost) {
	t.Helper()
	live := bmhFrom(t, c, bmh)
	before := live.DeepCopy()
	live.Status.Provisioning.State = bmov1alpha1.StateAvailable
	live.Status.OperationHistory.Inspect = bmov1alpha1.OperationMetric{
		Start: metav1.NewTime(end.Add(-time.Minute)),
		End:   metav1.NewTime(end),
	}
	if err := c.Update(context.Background(), &live); err != nil {
		t.Fatal(err)
	}
	return before, live.DeepCopy()
}

// withFreshInventory stamps a record taken now with the BMH's current inputs.
func withFreshInventory(bmh *bmov1alpha1.BareMetalHost, seen ...string) {
	if bmh.Annotations == nil {
		bmh.Annotations = map[string]string{}
	}
	bmh.Annotations[hostmapping.BMHHardwareSerialsAnnotation] = strings.Join(seen, ",")
	bmh.Annotations[hostmapping.BMHHardwareScanAnnotation] =
		hostmapping.FormatScanRecord(testNow, scanInputs(bmh))
}

// A temporarily empty scan is not a confirmed removal: while DPU hardware may
// still be present, the last known serials are kept as evidence, the host
// reports NotReady, and it retries only inside the bounded fast window.
func TestTemporaryEmptyScanKeepsTheLastKnownSerials(t *testing.T) {
	bmh := hardwareBMH(blueField3)
	rf := &fakeRedfish{serials: []string{nicSerial, testSerial}}
	r, c, recorder := newFakeResolver(t, rf, bmh, testSecret(bmh.Spec.BMC.CredentialsName))

	// A first scan stores the serials as evidence.
	if _, err := r.Reconcile(context.Background(), requestFor(bmh)); err != nil {
		t.Fatal(err)
	}

	// The next triggered scan (here: a completed inspection) finds nothing.
	rf.serials = []string{}
	finishInspection(t, c, bmh, inspectedAt)
	result, err := r.Reconcile(context.Background(), requestFor(bmh))
	if err != nil {
		t.Fatal(err)
	}
	if result.RequeueAfter != retryDelay {
		t.Fatalf("RequeueAfter = %v, want %v inside the fast window", result.RequeueAfter, retryDelay)
	}
	got := bmhFrom(t, c, bmh)
	if seen := got.Annotations[hostmapping.BMHHardwareSerialsAnnotation]; seen != nicSerial+","+testSerial {
		t.Fatalf("hardware serials = %q, want the last known serials retained", seen)
	}
	if events := drainEvents(recorder); !strings.Contains(events, EventBMCSerialNotReady) {
		t.Fatalf("events = %q, want %s", events, EventBMCSerialNotReady)
	}
	if _, ok := hostmapping.ParseScanRecord(got.Annotations[hostmapping.BMHHardwareScanAnnotation]); !ok {
		t.Fatal("the empty scan did not record its read")
	}

	// After the fast window the retry stops; the evidence stays until the next
	// trigger rescans.
	now := testNow.Add(fastRetryWindow + time.Second)
	r.Now = func() time.Time { return now }
	result, err = r.Reconcile(context.Background(), requestFor(bmh))
	if err != nil {
		t.Fatal(err)
	}
	if rf.calls != 2 {
		t.Fatalf("redfish calls = %d, want no scan after the fast window", rf.calls)
	}
	if result.RequeueAfter != 0 {
		t.Fatalf("RequeueAfter = %v, want none once the retry window closed", result.RequeueAfter)
	}
	if seen := seenOf(t, c, bmh); seen != nicSerial+","+testSerial {
		t.Fatalf("hardware serials = %q, want the last known serials retained", seen)
	}
}

// An uninspected host may still carry a DPU: an empty scan reports NotReady
// instead of an empty inventory.
func TestEmptyScanOnAnUninspectedHostReportsNotReady(t *testing.T) {
	bmh := testBMH()
	rf := &fakeRedfish{serials: []string{}}
	r, _, recorder := newFakeResolver(t, rf, bmh, testSecret(bmh.Spec.BMC.CredentialsName))

	result, err := r.Reconcile(context.Background(), requestFor(bmh))
	if err != nil {
		t.Fatal(err)
	}
	if result.RequeueAfter != retryDelay {
		t.Fatalf("RequeueAfter = %v, want %v inside the fast window", result.RequeueAfter, retryDelay)
	}
	if events := drainEvents(recorder); !strings.Contains(events, EventBMCSerialNotReady) {
		t.Fatalf("events = %q, want %s", events, EventBMCSerialNotReady)
	}
}

// A confirmed absence is the opposite of a transient one: an inspection that
// reports no DPU hardware ends the use of the old serials, so the evidence is
// dropped and the host settles without retries.
func TestConfirmedAbsenceDropsTheOldSerials(t *testing.T) {
	bmh := hardwareBMH(connectX6Dx)
	rf := &fakeRedfish{serials: []string{testSerial}}
	r, c, recorder := newFakeResolver(t, rf, bmh, testSecret(bmh.Spec.BMC.CredentialsName))

	// The host once reported a serial that was kept as evidence.
	if _, err := r.Reconcile(context.Background(), requestFor(bmh)); err != nil {
		t.Fatal(err)
	}

	// The inspection now reports no DPU hardware, and the next scan finds
	// nothing: the old serials stop being used for matching.
	rf.serials = []string{}
	finishInspection(t, c, bmh, inspectedAt)
	result, err := r.Reconcile(context.Background(), requestFor(bmh))
	if err != nil {
		t.Fatal(err)
	}
	if result.RequeueAfter != 0 {
		t.Fatalf("RequeueAfter = %v, want none: the host settled", result.RequeueAfter)
	}
	got := bmhFrom(t, c, bmh)
	if _, ok := got.Annotations[hostmapping.BMHHardwareSerialsAnnotation]; ok {
		t.Fatalf("hardware serials = %q, want the old serials dropped", got.Annotations[hostmapping.BMHHardwareSerialsAnnotation])
	}
	if _, ok := hostmapping.ParseScanRecord(got.Annotations[hostmapping.BMHHardwareScanAnnotation]); !ok {
		t.Fatal("the scan did not record its read")
	}
	if events := drainEvents(recorder); !strings.Contains(events, EventDPUSerialNotFound) {
		t.Fatalf("events = %q, want %s", events, EventDPUSerialNotFound)
	}

	// The host is settled: a second reconcile neither scans nor writes.
	before := got.ResourceVersion
	result, err = r.Reconcile(context.Background(), requestFor(bmh))
	if err != nil {
		t.Fatal(err)
	}
	if rf.calls != 2 || result.RequeueAfter != 0 {
		t.Fatalf("calls = %d, RequeueAfter = %v; want a settled host", rf.calls, result.RequeueAfter)
	}
	if after := bmhFrom(t, c, bmh); after.ResourceVersion != before {
		t.Fatalf("resourceVersion changed from %s to %s; want no patch", before, after.ResourceVersion)
	}
}

// A successful scan replaces the evidence with exactly the serials it found,
// so a serial the BMC no longer reports leaves the evidence.
func TestSuccessfulScanReplacesEvidence(t *testing.T) {
	const movedSerial = "MT2228T01818"

	bmh := hardwareBMH(blueField3)
	rf := &fakeRedfish{serials: []string{testSerial, movedSerial}}
	r, c, _ := newFakeResolver(t, rf, bmh, testSecret(bmh.Spec.BMC.CredentialsName))

	// A first scan stores both serials as evidence.
	if _, err := r.Reconcile(context.Background(), requestFor(bmh)); err != nil {
		t.Fatal(err)
	}

	// A later scan no longer reports the moved serial.
	rf.serials = []string{testSerial, nicSerial}
	finishInspection(t, c, bmh, inspectedAt)
	if _, err := r.Reconcile(context.Background(), requestFor(bmh)); err != nil {
		t.Fatal(err)
	}
	if seen := seenOf(t, c, bmh); seen != nicSerial+","+testSerial {
		t.Fatalf("hardware serials = %q, want exactly the reported serials", seen)
	}
}

// Metal3 finishing an inspection or re-inspection is a scan trigger even when
// the reported hardware is identical: the BMC may have enumerated the DPU
// since the last read. The trigger is the persisted inspection end time, so it
// survives a restart between the inspection and the reconcile.
func TestInspectionCompletionTriggersAScan(t *testing.T) {
	bmh := hardwareBMH(blueField3)
	withFreshInventory(bmh, testSerial)
	rf := &fakeRedfish{serials: []string{testSerial, nicSerial}}
	r, c, _ := newFakeResolver(t, rf, bmh,
		testSecret(bmh.Spec.BMC.CredentialsName), testDPUDevice("own", testSerial))

	// Re-inspection finished with an identical NIC list.
	oldBMH, newBMH := finishInspection(t, c, bmh, inspectedAt)
	q := newTypedQueue(t)
	defer q.ShutDown()
	r.bmhHandler().Update(context.Background(), event.UpdateEvent{ObjectOld: oldBMH, ObjectNew: newBMH}, q)
	if got := drainQueue(q); len(got) != 1 || got[0] != keyOf(bmh) {
		t.Fatalf("inspection completion enqueued %v, want only this host", got)
	}

	// The operator restarts before the reconcile runs: nothing in memory
	// remembers the inspection.
	restarted := &Resolver{Client: r.Client, Redfish: rf, Now: r.Now}
	result, err := restarted.Reconcile(context.Background(), requestFor(bmh))
	if err != nil {
		t.Fatal(err)
	}
	if rf.calls != 1 {
		t.Fatalf("redfish calls = %d, want the inspection-triggered read", rf.calls)
	}
	if seen := seenOf(t, c, bmh); seen != nicSerial+","+testSerial {
		t.Fatalf("hardware serials = %q, want the refreshed inventory", seen)
	}
	if result.RequeueAfter != 0 {
		t.Fatalf("RequeueAfter = %v, want none", result.RequeueAfter)
	}

	// The read consumed the trigger: a later reconcile does not rescan.
	if _, err := restarted.Reconcile(context.Background(), requestFor(bmh)); err != nil {
		t.Fatal(err)
	}
	if rf.calls != 1 {
		t.Fatalf("redfish calls = %d, want the inspection trigger consumed", rf.calls)
	}
}

// While Metal3 inspects the host, its hardware view and the BMC inventory are
// both in flux: the resolver waits for the inspection to finish.
func TestNoScanDuringInspection(t *testing.T) {
	bmh := hardwareBMH(blueField3)
	bmh.Status.OperationHistory.Inspect.End = metav1.NewTime(testNow.Add(-time.Hour))
	withFreshInventory(bmh, testSerial)
	// A re-inspection started: BMO clears the end time.
	bmh.Status.Provisioning.State = bmov1alpha1.StateInspecting
	bmh.Status.OperationHistory.Inspect = bmov1alpha1.OperationMetric{Start: metav1.NewTime(testNow)}
	rf := &fakeRedfish{serials: []string{nicSerial}}
	r, c, _ := newFakeResolver(t, rf, bmh, testSecret(bmh.Spec.BMC.CredentialsName))

	result, err := r.Reconcile(context.Background(), requestFor(bmh))
	if err != nil {
		t.Fatal(err)
	}
	if rf.calls != 0 || result.RequeueAfter != 0 {
		t.Fatalf("calls = %d, RequeueAfter = %v; want no scan during inspection", rf.calls, result.RequeueAfter)
	}
	if seen := seenOf(t, c, bmh); seen != testSerial {
		t.Fatalf("hardware serials = %q, want the evidence untouched", seen)
	}
}

// A conflicting patch is retried against the fresh host rather than turned
// into a second BMC read: the evidence is still valid while the host and its
// inputs are unchanged.
func TestPatchConflictDoesNotRescan(t *testing.T) {
	bmh := hardwareBMH(blueField3)
	withFreshInventory(bmh, testSerial)
	rf := &fakeRedfish{serials: []string{testSerial, nicSerial}}
	conflicts := 1
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).
		WithObjects(bmh, testSecret(bmh.Spec.BMC.CredentialsName)).
		WithInterceptorFuncs(interceptor.Funcs{
			Patch: func(ctx context.Context, cl client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
				if conflicts > 0 {
					conflicts--
					return apierrors.NewConflict(schema.GroupResource{Resource: "baremetalhosts"}, obj.GetName(), errors.New("changed"))
				}
				return cl.Patch(ctx, obj, patch, opts...)
			},
		}).Build()
	r := &Resolver{Client: c, Redfish: rf, Now: func() time.Time { return testNow }}
	finishInspection(t, c, bmh, inspectedAt)

	if _, err := r.Reconcile(context.Background(), requestFor(bmh)); err != nil {
		t.Fatalf("err = %v, want the conflict retried in place", err)
	}
	if rf.calls != 1 {
		t.Fatalf("redfish calls = %d, want one read: a conflict must not rescan", rf.calls)
	}
	if seen := seenOf(t, c, bmh); seen != nicSerial+","+testSerial {
		t.Fatalf("hardware serials = %q, want the refreshed inventory", seen)
	}
}

// A read that succeeds but cannot be stored has not ended the failure
// episode: the host keeps its failure retry schedule.
func TestFailureSurvivesAConflictingPatch(t *testing.T) {
	bmh := hardwareBMH(blueField3)
	rf := &fakeRedfish{err: fmt.Errorf("%w: bmc unreachable", ErrBMCUnavailable)}
	failPatch := false
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).
		WithObjects(bmh, testSecret(bmh.Spec.BMC.CredentialsName)).
		WithInterceptorFuncs(interceptor.Funcs{
			Patch: func(ctx context.Context, cl client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
				if failPatch {
					return apierrors.NewConflict(schema.GroupResource{Resource: "baremetalhosts"}, obj.GetName(), errors.New("changed"))
				}
				return cl.Patch(ctx, obj, patch, opts...)
			},
		}).Build()
	r := &Resolver{Client: c, Redfish: rf, Now: func() time.Time { return testNow }}

	if _, err := r.Reconcile(context.Background(), requestFor(bmh)); err != nil {
		t.Fatal(err)
	}
	rf.err, rf.serials, failPatch = nil, []string{testSerial}, true
	if _, err := r.Reconcile(context.Background(), requestFor(bmh)); !apierrors.IsConflict(err) {
		t.Fatalf("err = %v, want the conflict", err)
	}
	if !r.failurePending(keyOf(bmh)) {
		t.Fatal("the failure episode ended although the result was never stored")
	}
}

// A NotReady window that expired belongs to an old episode. A new refresh
// (here: the manual one) that again finds no serials gets its own fast retries.
func TestNewRefreshAfterAnExpiredNotReadyWindowRetriesFast(t *testing.T) {
	bmh := hardwareBMH(blueField3)
	rf := &fakeRedfish{serials: []string{}}
	now := testNow
	r, c, _ := newFakeResolver(t, rf, bmh, testSecret(bmh.Spec.BMC.CredentialsName))
	r.Now = func() time.Time { return now }

	if result, err := r.Reconcile(context.Background(), requestFor(bmh)); err != nil || result.RequeueAfter != retryDelay {
		t.Fatalf("result = %v, err = %v; want a fast NotReady retry", result, err)
	}
	now = testNow.Add(fastRetryWindow + time.Second)
	if result, err := r.Reconcile(context.Background(), requestFor(bmh)); err != nil || result.RequeueAfter != 0 {
		t.Fatalf("result = %v, err = %v; want the window closed", result, err)
	}

	// Much later the administrator requests a manual refresh.
	now = testNow.Add(time.Hour)
	live := bmhFrom(t, c, bmh)
	delete(live.Annotations, hostmapping.BMHHardwareScanAnnotation)
	if err := c.Update(context.Background(), &live); err != nil {
		t.Fatal(err)
	}
	result, err := r.Reconcile(context.Background(), requestFor(bmh))
	if err != nil {
		t.Fatal(err)
	}
	if result.RequeueAfter != retryDelay {
		t.Fatalf("RequeueAfter = %v, want %v for the new refresh episode", result.RequeueAfter, retryDelay)
	}
}

// Removing the scan record is the documented manual refresh: it triggers
// exactly one read, which writes the record back.
func TestManualScanRecordRemovalTriggersOneScan(t *testing.T) {
	bmh := hardwareBMH(blueField3)
	withFreshInventory(bmh, testSerial)
	rf := &fakeRedfish{serials: []string{testSerial, nicSerial}}
	r, c, _ := newFakeResolver(t, rf, bmh,
		testSecret(bmh.Spec.BMC.CredentialsName), testDPUDevice("own", testSerial))

	// The administrator removes the record from the BMH.
	oldBMH := bmh.DeepCopy()
	var live bmov1alpha1.BareMetalHost
	if err := c.Get(context.Background(), client.ObjectKeyFromObject(bmh), &live); err != nil {
		t.Fatal(err)
	}
	delete(live.Annotations, hostmapping.BMHHardwareScanAnnotation)
	if err := c.Update(context.Background(), &live); err != nil {
		t.Fatal(err)
	}
	newBMH := live.DeepCopy()

	q := newTypedQueue(t)
	defer q.ShutDown()
	r.bmhHandler().Update(context.Background(), event.UpdateEvent{ObjectOld: oldBMH, ObjectNew: newBMH}, q)
	if got := drainQueue(q); len(got) != 1 || got[0] != keyOf(bmh) {
		t.Fatalf("record removal enqueued %v, want only this host", got)
	}

	if _, err := r.Reconcile(context.Background(), requestFor(bmh)); err != nil {
		t.Fatal(err)
	}
	if rf.calls != 1 {
		t.Fatalf("redfish calls = %d, want the manual refresh read", rf.calls)
	}
	got := bmhFrom(t, c, bmh)
	if seen := got.Annotations[hostmapping.BMHHardwareSerialsAnnotation]; seen != nicSerial+","+testSerial {
		t.Fatalf("hardware serials = %q, want the refreshed inventory", seen)
	}
	if _, ok := hostmapping.ParseScanRecord(got.Annotations[hostmapping.BMHHardwareScanAnnotation]); !ok {
		t.Fatal("the manual refresh did not write the record back")
	}

	// The refresh fired once: with the record back, nothing rescans.
	result, err := r.Reconcile(context.Background(), requestFor(bmh))
	if err != nil {
		t.Fatal(err)
	}
	if rf.calls != 1 || result.RequeueAfter != 0 {
		t.Fatalf("calls = %d, RequeueAfter = %v; want the refresh to fire once", rf.calls, result.RequeueAfter)
	}
}

// A host whose own scan keeps failing is retried by its own host, fast at
// first and then at the failure backoff. The stored evidence is never touched
// by a failed read.
func TestTransientFailureKeepsRetryingItsOwnHost(t *testing.T) {
	bmh := hardwareBMH(blueField3)
	rf := &fakeRedfish{serials: []string{testSerial}}
	now := testNow
	r, c, _ := newFakeResolver(t, rf, bmh, testSecret(bmh.Spec.BMC.CredentialsName))
	r.Now = func() time.Time { return now }

	// A first scan stores the serials as evidence.
	if _, err := r.Reconcile(context.Background(), requestFor(bmh)); err != nil {
		t.Fatal(err)
	}

	// The next triggered scan fails, and keeps failing.
	rf.serials = nil
	rf.err = fmt.Errorf("%w: bmc unreachable", ErrBMCUnavailable)
	finishInspection(t, c, bmh, inspectedAt)
	result, err := r.Reconcile(context.Background(), requestFor(bmh))
	if err != nil {
		t.Fatal(err)
	}
	if rf.calls != 2 || result.RequeueAfter != retryDelay {
		t.Fatalf("calls = %d, RequeueAfter = %v; want one read and %v", rf.calls, result.RequeueAfter, retryDelay)
	}

	now = testNow.Add(fastRetryWindow)
	result, err = r.Reconcile(context.Background(), requestFor(bmh))
	if err != nil {
		t.Fatal(err)
	}
	if rf.calls != 3 {
		t.Fatalf("calls = %d, want a retry after the fast window", rf.calls)
	}
	if result.RequeueAfter != failureBackoff {
		t.Fatalf("RequeueAfter = %v, want %v", result.RequeueAfter, failureBackoff)
	}
	if seen := seenOf(t, c, bmh); seen != testSerial {
		t.Fatalf("hardware serials = %q, want the stored evidence kept", seen)
	}
}

func TestHardwareSerialsAreSanitized(t *testing.T) {
	bmh := hardwareBMH(blueField3)
	rf := &fakeRedfish{serials: []string{
		"ok-1",
		"bad,comma",
		"bad;semicolon",
		strings.Repeat("X", hostmapping.MaxHardwareSerialLength+1),
		"café",
	}}
	r, c, _ := newFakeResolver(t, rf, bmh, testSecret(bmh.Spec.BMC.CredentialsName))

	if _, err := r.Reconcile(context.Background(), requestFor(bmh)); err != nil {
		t.Fatal(err)
	}
	if got := seenOf(t, c, bmh); got != "ok-1" {
		t.Fatalf("hardware serials = %q, want only the storable serial", got)
	}
}

func TestScanInputsChangeWithEveryInput(t *testing.T) {
	bmh := hardwareBMH(blueField3)
	base := scanInputs(bmh)
	if scanInputs(bmh.DeepCopy()) != base {
		t.Fatal("fingerprint changed without an input change")
	}

	bmc := bmh.DeepCopy()
	bmc.Spec.BMC.Address = changedBMCAddress
	if scanInputs(bmc) == base {
		t.Fatal("fingerprint ignored the BMC address")
	}

	creds := bmh.DeepCopy()
	creds.Status.GoodCredentials.Version = "7"
	if scanInputs(creds) == base {
		t.Fatal("fingerprint ignored the credentials version")
	}

	inspected := bmh.DeepCopy()
	inspected.Status.OperationHistory.Inspect.End = metav1.NewTime(inspectedAt)
	if scanInputs(inspected) == base {
		t.Fatal("fingerprint ignored the inspection end time")
	}

	hardware := bmh.DeepCopy()
	hardware.Status.HardwareDetails.NIC = append(hardware.Status.HardwareDetails.NIC,
		bmov1alpha1.NIC{Name: "extra", Model: connectX6Dx})
	if scanInputs(hardware) == base {
		t.Fatal("fingerprint ignored the hardware inventory")
	}
}

const (
	chassisSerial = "CHASSIS1"
	cardSerial    = "MT2536600EMK"
	swapSerial    = "MT2536600EML"
	hostSerial    = "HOSTSN0001"
)

// reconcileAt runs one reconcile with the clock at now.
func reconcileAt(t *testing.T, r *Resolver, bmh *bmov1alpha1.BareMetalHost, now time.Time) time.Duration {
	t.Helper()
	r.Now = func() time.Time { return now }
	result, err := r.Reconcile(context.Background(), requestFor(bmh))
	if err != nil {
		t.Fatal(err)
	}
	return result.RequeueAfter
}

// A BMC may answer before its PCIe walk finished and list the chassis but not
// yet the card. The partial read is published as is, the host rechecks inside
// the bounded window even when the next read is identical, and a read that
// lists the card again settles the host.
func TestPartialScanThenRecovery(t *testing.T) {
	bmh := hardwareBMH(blueField3)
	rf := &fakeRedfish{serials: []string{chassisSerial, cardSerial}}
	r, c, recorder := newFakeResolver(t, rf, bmh, testSecret(bmh.Spec.BMC.CredentialsName))
	if got := reconcileAt(t, r, bmh, testNow); got != 0 {
		t.Fatalf("RequeueAfter = %v, want a settled first scan", got)
	}
	drainEvents(recorder)

	rf.serials = []string{chassisSerial}
	finishInspection(t, c, bmh, inspectedAt)
	if got := reconcileAt(t, r, bmh, inspectedAt); got != retryDelay {
		t.Fatalf("RequeueAfter = %v, want %v for a partial read", got, retryDelay)
	}
	got := bmhFrom(t, c, bmh)
	if seen := got.Annotations[hostmapping.BMHHardwareSerialsAnnotation]; seen != chassisSerial {
		t.Fatalf("hardware serials = %q, want only the current read", seen)
	}
	if events := drainEvents(recorder); !strings.Contains(events, EventBMCSerialNotReady) {
		t.Fatalf("events = %q, want %s", events, EventBMCSerialNotReady)
	}

	// The identical second read must not settle the host.
	if got := reconcileAt(t, r, bmh, inspectedAt.Add(retryDelay)); got != retryDelay {
		t.Fatalf("RequeueAfter = %v, want the recheck to survive an identical read", got)
	}
	if rf.calls != 3 {
		t.Fatalf("redfish calls = %d, want 3", rf.calls)
	}

	rf.serials = []string{chassisSerial, cardSerial}
	if got := reconcileAt(t, r, bmh, inspectedAt.Add(2*retryDelay)); got != 0 {
		t.Fatalf("RequeueAfter = %v, want a settled host after recovery", got)
	}
	if seen := seenOf(t, c, bmh); seen != chassisSerial+","+cardSerial {
		t.Fatalf("hardware serials = %q, want the recovered inventory", seen)
	}
	if got := reconcileAt(t, r, bmh, inspectedAt.Add(3*retryDelay)); got != 0 || rf.calls != 4 {
		t.Fatalf("calls = %d, RequeueAfter = %v; want no scan after recovery", rf.calls, got)
	}
}

// A card that really left the host is published as gone at once; the recheck
// is bounded by the fast window, after which the host waits for a trigger. A
// later trigger compares against the published evidence, not the old card.
func TestGenuineRemovalStopsAfterTheWindow(t *testing.T) {
	bmh := hardwareBMH(blueField3)
	rf := &fakeRedfish{serials: []string{chassisSerial, cardSerial}}
	r, c, _ := newFakeResolver(t, rf, bmh, testSecret(bmh.Spec.BMC.CredentialsName))
	reconcileAt(t, r, bmh, testNow)

	rf.serials = []string{chassisSerial}
	finishInspection(t, c, bmh, inspectedAt)
	now := inspectedAt
	for i := 0; ; i++ {
		if i > int(fastRetryWindow/retryDelay)+1 {
			t.Fatal("the recheck did not stop after the fast window")
		}
		if reconcileAt(t, r, bmh, now) == 0 {
			if want := int(fastRetryWindow / retryDelay); i != want {
				t.Fatalf("rechecks = %d, want %d: one per fast retry in the window", i, want)
			}
			break
		}
		if seen := seenOf(t, c, bmh); seen != chassisSerial {
			t.Fatalf("hardware serials = %q, want the removal published", seen)
		}
		now = now.Add(retryDelay)
	}
	calls := rf.calls
	if got := reconcileAt(t, r, bmh, now.Add(time.Hour)); got != 0 || rf.calls != calls {
		t.Fatalf("calls = %d -> %d, RequeueAfter = %v; want no scan after the window", calls, rf.calls, got)
	}

	// The next inspection rereads the same chassis-only inventory: that is
	// the published evidence now, so the host settles at once.
	finishInspection(t, c, bmh, inspectedAt.Add(2*time.Hour))
	if got := reconcileAt(t, r, bmh, inspectedAt.Add(2*time.Hour)); got != 0 || rf.calls != calls+1 {
		t.Fatalf("calls = %d, RequeueAfter = %v; want one settling scan", rf.calls, got)
	}
}

// A replaced card is not a subset of the old inventory: the host settles on
// the new serials at once, also when the replacement shows up mid-recheck.
func TestReplacementSettlesAtOnce(t *testing.T) {
	t.Run("direct swap", func(t *testing.T) {
		bmh := hardwareBMH(blueField3)
		rf := &fakeRedfish{serials: []string{chassisSerial, cardSerial}}
		r, c, _ := newFakeResolver(t, rf, bmh, testSecret(bmh.Spec.BMC.CredentialsName))
		reconcileAt(t, r, bmh, testNow)

		rf.serials = []string{chassisSerial, swapSerial}
		finishInspection(t, c, bmh, inspectedAt)
		if got := reconcileAt(t, r, bmh, inspectedAt); got != 0 {
			t.Fatalf("RequeueAfter = %v, want a settled host", got)
		}
		if seen := seenOf(t, c, bmh); seen != chassisSerial+","+swapSerial {
			t.Fatalf("hardware serials = %q, want the replacement", seen)
		}
	})
	t.Run("one of two cards moved, then a replacement mid-recheck", func(t *testing.T) {
		bmh := hardwareBMH(blueField3, blueField3)
		rf := &fakeRedfish{serials: []string{chassisSerial, cardSerial, testSerial}}
		r, c, _ := newFakeResolver(t, rf, bmh, testSecret(bmh.Spec.BMC.CredentialsName))
		reconcileAt(t, r, bmh, testNow)

		rf.serials = []string{chassisSerial, testSerial}
		finishInspection(t, c, bmh, inspectedAt)
		if got := reconcileAt(t, r, bmh, inspectedAt); got != retryDelay {
			t.Fatalf("RequeueAfter = %v, want a recheck", got)
		}
		if seen := seenOf(t, c, bmh); seen != chassisSerial+","+testSerial {
			t.Fatalf("hardware serials = %q, want the moved card gone at once", seen)
		}

		rf.serials = []string{chassisSerial, swapSerial, testSerial}
		if got := reconcileAt(t, r, bmh, inspectedAt.Add(retryDelay)); got != 0 {
			t.Fatalf("RequeueAfter = %v, want a settled host", got)
		}
		if seen := seenOf(t, c, bmh); seen != chassisSerial+","+testSerial+","+swapSerial {
			t.Fatalf("hardware serials = %q, want the replacement", seen)
		}
	})
}

// On a first scan there is no earlier inventory to compare with, but a read
// that lists only the host's own serial on a host with DPU hardware is
// rechecked the same way. It is still published: nothing is filtered.
func TestHostSerialOnlyScan(t *testing.T) {
	withHostSerial := func(models ...string) *bmov1alpha1.BareMetalHost {
		bmh := hardwareBMH(models...)
		bmh.Status.HardwareDetails.SystemVendor.SerialNumber = hostSerial
		return bmh
	}

	t.Run("DPU host rechecks, then settles on the card", func(t *testing.T) {
		bmh := withHostSerial(blueField3)
		rf := &fakeRedfish{serials: []string{strings.ToLower(hostSerial)}}
		r, c, _ := newFakeResolver(t, rf, bmh, testSecret(bmh.Spec.BMC.CredentialsName))
		if got := reconcileAt(t, r, bmh, testNow); got != retryDelay {
			t.Fatalf("RequeueAfter = %v, want a recheck", got)
		}
		if seen := seenOf(t, c, bmh); seen != strings.ToLower(hostSerial) {
			t.Fatalf("hardware serials = %q, want the read published", seen)
		}
		if got := reconcileAt(t, r, bmh, testNow.Add(retryDelay)); got != retryDelay {
			t.Fatalf("RequeueAfter = %v, want the recheck to survive an identical read", got)
		}
		rf.serials = []string{hostSerial, cardSerial}
		if got := reconcileAt(t, r, bmh, testNow.Add(2*retryDelay)); got != 0 {
			t.Fatalf("RequeueAfter = %v, want a settled host", got)
		}
	})
	t.Run("host without DPU hardware settles", func(t *testing.T) {
		bmh := withHostSerial(connectX6Dx)
		rf := &fakeRedfish{serials: []string{hostSerial}}
		r, _, _ := newFakeResolver(t, rf, bmh, testSecret(bmh.Spec.BMC.CredentialsName))
		if got := reconcileAt(t, r, bmh, testNow); got != 0 {
			t.Fatalf("RequeueAfter = %v, want a settled host", got)
		}
	})
	t.Run("a DPU reported as the only chassis settles", func(t *testing.T) {
		bmh := withHostSerial(blueField3)
		rf := &fakeRedfish{serials: []string{cardSerial}}
		r, c, _ := newFakeResolver(t, rf, bmh, testSecret(bmh.Spec.BMC.CredentialsName))
		if got := reconcileAt(t, r, bmh, testNow); got != 0 {
			t.Fatalf("RequeueAfter = %v, want a settled host", got)
		}
		if seen := seenOf(t, c, bmh); seen != cardSerial {
			t.Fatalf("hardware serials = %q, want the DPU serial kept", seen)
		}
	})
}
