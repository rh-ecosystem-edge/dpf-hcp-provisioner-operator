package bmhinventory

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/hostmapping"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func seenOf(t *testing.T, c client.Client, bmh *bmov1alpha1.BareMetalHost) string {
	t.Helper()
	return bmhFrom(t, c, bmh).Annotations[hostmapping.BMHHardwareSerialsAnnotation]
}

func keyOf(bmh *bmov1alpha1.BareMetalHost) types.NamespacedName {
	return types.NamespacedName{Namespace: bmh.Namespace, Name: bmh.Name}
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

// Stored evidence is not a claim: it may predate the device, and an
// administrator who removed a stale claim must not see it resurrected. Only a
// scan creates a claim.
func TestStoredInventoryIsNotAClaim(t *testing.T) {
	bmh := hardwareBMH(blueField3)
	withFreshInventory(bmh, otherSerial, testSerial)
	rf := &fakeRedfish{}
	r, c, _ := newFakeResolver(t, rf, bmh, testDPUDevice("own", testSerial))

	result, err := r.Reconcile(context.Background(), requestFor(bmh))
	if err != nil {
		t.Fatal(err)
	}
	if rf.calls != 0 {
		t.Fatalf("redfish calls = %d, want no scan without a verification request", rf.calls)
	}
	if got := annotationOf(t, c, bmh); got != "" {
		t.Fatalf("claim = %q, want none without a scan", got)
	}
	if want := sweepDelay(r, bmh); result.RequeueAfter != want {
		t.Fatalf("RequeueAfter = %v, want the sweep %v", result.RequeueAfter, want)
	}
}

// A DPUDevice create asks the hosts that have seen the serial to confirm it
// with one fresh read; that read is what writes the claim.
func TestVerificationScanClaimsANewDevice(t *testing.T) {
	bmh := hardwareBMH(blueField3)
	withFreshInventory(bmh, testSerial)
	rf := &fakeRedfish{serials: []string{testSerial}}
	r, c, _ := newFakeResolver(t, rf, bmh,
		testSecret(bmh.Spec.BMC.CredentialsName), testDPUDevice("own", testSerial))
	r.markVerify(keyOf(bmh))

	if _, err := r.Reconcile(context.Background(), requestFor(bmh)); err != nil {
		t.Fatal(err)
	}
	if rf.calls != 1 {
		t.Fatalf("redfish calls = %d, want the verification read", rf.calls)
	}
	if got := annotationOf(t, c, bmh); got != testSerial {
		t.Fatalf("claim = %q, want %q after verification", got, testSerial)
	}
}

// A local re-derive says what the stored inventory contains, not whether the
// BMC answered, so it must not clear a scan error.
func TestLocalDeriveKeepsTheScanError(t *testing.T) {
	bmh := hardwareBMH(blueField3)
	withFreshInventory(bmh, testSerial)
	bmh.Annotations[hostmapping.BMHSerialsAnnotation] = testSerial
	bmh.Annotations[hostmapping.BMHSerialsErrorAnnotation] = "Unavailable: old"
	rf := &fakeRedfish{}
	r, c, _ := newFakeResolver(t, rf, bmh, testDPUDevice("own", testSerial))

	if _, err := r.Reconcile(context.Background(), requestFor(bmh)); err != nil {
		t.Fatal(err)
	}
	got := bmhFrom(t, c, bmh)
	if value := got.Annotations[hostmapping.BMHSerialsErrorAnnotation]; value != "Unavailable: old" {
		t.Fatalf("error annotation = %q, want the scan error kept", value)
	}
}

func TestReconcileDropsADeletedDeviceWithoutScanning(t *testing.T) {
	bmh := hardwareBMH(blueField3)
	withFreshInventory(bmh, testSerial, otherSerial)
	bmh.Annotations[hostmapping.BMHSerialsAnnotation] = testSerial + "," + otherSerial
	rf := &fakeRedfish{}
	r, c, _ := newFakeResolver(t, rf, bmh, testDPUDevice("own", testSerial))

	if _, err := r.Reconcile(context.Background(), requestFor(bmh)); err != nil {
		t.Fatal(err)
	}
	if rf.calls != 0 {
		t.Fatalf("redfish calls = %d, want a local re-derive", rf.calls)
	}
	if got := annotationOf(t, c, bmh); got != testSerial {
		t.Fatalf("claim = %q, want the deleted device's serial dropped", got)
	}
}

func TestReconcileScansWhenTheInputsChange(t *testing.T) {
	bmh := hardwareBMH(blueField3)
	withFreshInventory(bmh, testSerial)
	rf := &fakeRedfish{serials: []string{testSerial}}
	r, c, _ := newFakeResolver(t, rf, bmh,
		testSecret(bmh.Spec.BMC.CredentialsName), testDPUDevice("own", testSerial))

	var live bmov1alpha1.BareMetalHost
	if err := c.Get(context.Background(), client.ObjectKeyFromObject(bmh), &live); err != nil {
		t.Fatal(err)
	}
	live.Spec.BMC.Address = "redfish-virtualmedia+https://10.6.136.99"
	if err := c.Update(context.Background(), &live); err != nil {
		t.Fatal(err)
	}

	if _, err := r.Reconcile(context.Background(), requestFor(bmh)); err != nil {
		t.Fatal(err)
	}
	if rf.calls != 1 {
		t.Fatalf("redfish calls = %d, want a scan after the BMC changed", rf.calls)
	}
	if rf.url != live.Spec.BMC.Address {
		t.Fatalf("scanned %q, want the new BMC %q", rf.url, live.Spec.BMC.Address)
	}
}

func TestReconcileScansWhenTheSweepIsDue(t *testing.T) {
	bmh := hardwareBMH(blueField3)
	withFreshInventory(bmh, testSerial)
	rf := &fakeRedfish{serials: []string{testSerial}}
	r, _, _ := newFakeResolver(t, rf, bmh,
		testSecret(bmh.Spec.BMC.CredentialsName), testDPUDevice("own", testSerial))

	now := testNow.Add(sweepDelay(r, bmh))
	r.Now = func() time.Time { return now }
	if _, err := r.Reconcile(context.Background(), requestFor(bmh)); err != nil {
		t.Fatal(err)
	}
	if rf.calls != 1 {
		t.Fatalf("redfish calls = %d, want the sweep to read the BMC", rf.calls)
	}
}

// A restart starts with empty in-memory state. A fresh stored record still
// means no BMC walk: the evidence and its inputs fingerprint survive in the
// annotations.
func TestRestartDoesNotRescanAFreshHost(t *testing.T) {
	bmh := hardwareBMH(blueField3)
	withFreshInventory(bmh, testSerial)
	rf := &fakeRedfish{}
	r, _, _ := newFakeResolver(t, rf, bmh, testDPUDevice("own", testSerial))

	// A new Resolver over the same objects simulates a restart.
	restarted := &Resolver{
		Client:       r.Client,
		Redfish:      rf,
		SyncInterval: testSyncInterval,
		Now:          func() time.Time { return testNow },
	}
	if _, err := restarted.Reconcile(context.Background(), requestFor(bmh)); err != nil {
		t.Fatal(err)
	}
	if rf.calls != 0 {
		t.Fatalf("redfish calls = %d, want a restart to reuse the stored record", rf.calls)
	}
}

// The regression that motivated the redesign: another host's unclaimed device
// must not schedule a rescan of a host that already matched.
func TestAnotherHostsUnclaimedDeviceDoesNotRescan(t *testing.T) {
	bmh := hardwareBMH(blueField3)
	rf := &fakeRedfish{serials: []string{testSerial}}
	r, c, _ := newFakeResolver(t, rf, bmh,
		testSecret(bmh.Spec.BMC.CredentialsName),
		agedDPUDevice("own", testSerial, youngAge),
		agedDPUDevice("other", otherSerial, youngAge))

	result, err := r.Reconcile(context.Background(), requestFor(bmh))
	if err != nil {
		t.Fatal(err)
	}
	if got := annotationOf(t, c, bmh); got != testSerial {
		t.Fatalf("claim = %q, want %q", got, testSerial)
	}
	if want := sweepDelay(r, bmh); result.RequeueAfter != want {
		t.Fatalf("RequeueAfter = %v, want the sweep %v, not a retry for another host's device",
			result.RequeueAfter, want)
	}

	if _, err := r.Reconcile(context.Background(), requestFor(bmh)); err != nil {
		t.Fatal(err)
	}
	if rf.calls != 1 {
		t.Fatalf("redfish calls = %d, want no scan on the second reconcile", rf.calls)
	}
}

// A host whose own claim the BMC does not report gets a short retry, then the
// sweep. The retry is per host; it does not depend on other hosts.
func TestNotReadyRetryIsPerHostAndBounded(t *testing.T) {
	bmh := hardwareBMH(blueField3)
	bmh.Annotations = map[string]string{hostmapping.BMHSerialsAnnotation: testSerial}
	rf := &fakeRedfish{serials: []string{}}
	now := testNow
	r, c, _ := newFakeResolver(t, rf, bmh,
		testSecret(bmh.Spec.BMC.CredentialsName), testDPUDevice("own", testSerial))
	r.Now = func() time.Time { return now }

	result, err := r.Reconcile(context.Background(), requestFor(bmh))
	if err != nil {
		t.Fatal(err)
	}
	if rf.calls != 1 {
		t.Fatalf("redfish calls = %d, want the first read", rf.calls)
	}
	if result.RequeueAfter != retryDelay {
		t.Fatalf("RequeueAfter = %v, want %v inside the fast window", result.RequeueAfter, retryDelay)
	}
	if got := annotationOf(t, c, bmh); got != testSerial {
		t.Fatalf("claim = %q, want the last good serial kept", got)
	}

	now = testNow.Add(fastRetryWindow + time.Second)
	result, err = r.Reconcile(context.Background(), requestFor(bmh))
	if err != nil {
		t.Fatal(err)
	}
	if rf.calls != 1 {
		t.Fatalf("redfish calls = %d, want no scan after the fast window", rf.calls)
	}
	want := sweepDelay(r, bmh) - (fastRetryWindow + time.Second)
	if result.RequeueAfter != want {
		t.Fatalf("RequeueAfter = %v, want the remaining sweep %v", result.RequeueAfter, want)
	}
}

// A BMC that keeps failing is retried by its own host, fast at first and then
// at the failure backoff. It does not wait for the sweep.
func TestTransientFailureKeepsRetryingItsOwnHost(t *testing.T) {
	bmh := hardwareBMH(blueField3)
	bmh.Annotations = map[string]string{hostmapping.BMHSerialsAnnotation: testSerial}
	rf := &fakeRedfish{err: fmt.Errorf("%w: bmc unreachable", ErrBMCUnavailable)}
	now := testNow
	r, c, _ := newFakeResolver(t, rf, bmh,
		testSecret(bmh.Spec.BMC.CredentialsName), testDPUDevice("own", testSerial))
	r.Now = func() time.Time { return now }

	result, err := r.Reconcile(context.Background(), requestFor(bmh))
	if err != nil {
		t.Fatal(err)
	}
	if rf.calls != 1 || result.RequeueAfter != retryDelay {
		t.Fatalf("calls = %d, RequeueAfter = %v; want one read and %v", rf.calls, result.RequeueAfter, retryDelay)
	}

	now = testNow.Add(fastRetryWindow)
	result, err = r.Reconcile(context.Background(), requestFor(bmh))
	if err != nil {
		t.Fatal(err)
	}
	if rf.calls != 2 {
		t.Fatalf("calls = %d, want a retry after the fast window", rf.calls)
	}
	if result.RequeueAfter != failureBackoff {
		t.Fatalf("RequeueAfter = %v, want %v", result.RequeueAfter, failureBackoff)
	}
	if got := annotationOf(t, c, bmh); got != testSerial {
		t.Fatalf("claim = %q, want the last good serial kept", got)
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
	bmc.Spec.BMC.Address = "redfish-virtualmedia+https://10.6.136.99"
	if scanInputs(bmc) == base {
		t.Fatal("fingerprint ignored the BMC address")
	}

	creds := bmh.DeepCopy()
	creds.Status.GoodCredentials.Version = "7"
	if scanInputs(creds) == base {
		t.Fatal("fingerprint ignored the credentials version")
	}

	hardware := bmh.DeepCopy()
	hardware.Status.HardwareDetails.NIC = append(hardware.Status.HardwareDetails.NIC,
		bmov1alpha1.NIC{Name: "extra", Model: connectX6Dx})
	if scanInputs(hardware) == base {
		t.Fatal("fingerprint ignored the hardware inventory")
	}
}
