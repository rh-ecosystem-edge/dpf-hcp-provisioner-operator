package bmhinventory

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	provisioningv1alpha1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	dpfhcpv1alpha1 "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/api/v1alpha1"
	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/hostmapping"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	"k8s.io/client-go/util/workqueue"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

const (
	testSerial  = "MT2536600EMJ"
	bothSerials = "MT2228T01816,MT2536600EMJ"
)

// testSyncInterval is the sweep period; testNow is the injected clock, so a
// record's age is exact.
const testSyncInterval = time.Hour

var testNow = time.Date(2026, time.December, 8, 12, 0, 0, 0, time.UTC)

type fakeRedfish struct {
	serials  []string
	err      error
	calls    int
	url      string
	insecure bool
}

func (f *fakeRedfish) SerialNumbers(_ context.Context, bmcURL string, _ Credentials, insecure bool) ([]string, error) {
	f.calls++
	f.url = bmcURL
	f.insecure = insecure
	return f.serials, f.err
}

func testScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := bmov1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := provisioningv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := dpfhcpv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return scheme
}

func disabledDPUHostMappingConfig() *dpfhcpv1alpha1.DPFHCPProvisionerConfig {
	return &dpfhcpv1alpha1.DPFHCPProvisionerConfig{
		ObjectMeta: metav1.ObjectMeta{Name: dpfhcpv1alpha1.DefaultConfigName},
		Spec:       dpfhcpv1alpha1.DPFHCPProvisionerConfigSpec{DPUHostMappingEnabled: ptr.To(false)},
	}
}

func testBMH() *bmov1alpha1.BareMetalHost {
	return &bmov1alpha1.BareMetalHost{
		ObjectMeta: metav1.ObjectMeta{Name: "nvd-srv-23", Namespace: "clusters-tenant"},
		Spec: bmov1alpha1.BareMetalHostSpec{
			BMC: bmov1alpha1.BMCDetails{
				Address:                        "redfish-virtualmedia+https://10.6.136.2",
				CredentialsName:                "nvd-srv-23-bmc-secret",
				DisableCertificateVerification: true,
			},
		},
		Status: bmov1alpha1.BareMetalHostStatus{
			// BMO validated these credentials; the resolver only scans a BMC
			// the hub already reached.
			GoodCredentials: bmov1alpha1.CredentialsStatus{
				Reference: &corev1.SecretReference{Name: "nvd-srv-23-bmc-secret", Namespace: "clusters-tenant"},
			},
		},
	}
}

func testSecret(name string) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "clusters-tenant"},
		Data: map[string][]byte{
			"username": []byte("root"),
			"password": []byte("calvin"),
		},
	}
}

// testDPUDevice is a device with no creation time, which reads as old: past
// the fast retry window.
func testDPUDevice(name, serial string) *provisioningv1alpha1.DPUDevice {
	return &provisioningv1alpha1.DPUDevice{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "dpf-operator-system"},
		Spec:       provisioningv1alpha1.DPUDeviceSpec{SerialNumber: serial},
	}
}

// agedDPUDevice is a device created age before testNow.
func agedDPUDevice(name, serial string, age time.Duration) *provisioningv1alpha1.DPUDevice {
	device := testDPUDevice(name, serial)
	device.CreationTimestamp = metav1.NewTime(testNow.Add(-age))
	return device
}

func newFakeResolver(t *testing.T, rf RedfishClient, objs ...client.Object) (*Resolver, client.Client, *record.FakeRecorder) {
	t.Helper()
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(objs...).Build()
	recorder := record.NewFakeRecorder(20)
	return &Resolver{
		Client:       c,
		Redfish:      rf,
		Recorder:     recorder,
		SyncInterval: testSyncInterval,
		Now:          func() time.Time { return testNow },
	}, c, recorder
}

func requestFor(bmh *bmov1alpha1.BareMetalHost) ctrl.Request {
	return ctrl.Request{NamespacedName: types.NamespacedName{Namespace: bmh.Namespace, Name: bmh.Name}}
}

func drainEvents(recorder *record.FakeRecorder) string {
	var out strings.Builder
	for {
		select {
		case recorded := <-recorder.Events:
			out.WriteString(recorded)
			out.WriteString("\n")
		default:
			return out.String()
		}
	}
}

func annotationOf(t *testing.T, c client.Client, bmh *bmov1alpha1.BareMetalHost) string {
	t.Helper()
	return bmhFrom(t, c, bmh).Annotations[hostmapping.BMHSerialsAnnotation]
}

func bmhFrom(t *testing.T, c client.Client, bmh *bmov1alpha1.BareMetalHost) bmov1alpha1.BareMetalHost {
	t.Helper()
	var got bmov1alpha1.BareMetalHost
	if err := c.Get(context.Background(), client.ObjectKeyFromObject(bmh), &got); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestPatchAnnotationsRejectsAStaleObject(t *testing.T) {
	bmh := testBMH()
	r, c, _ := newFakeResolver(t, &fakeRedfish{}, bmh)

	// Read a copy, then let another writer change the BMH before the scan
	// result is patched back.
	var stale bmov1alpha1.BareMetalHost
	if err := c.Get(context.Background(), client.ObjectKeyFromObject(bmh), &stale); err != nil {
		t.Fatal(err)
	}
	var live bmov1alpha1.BareMetalHost
	if err := c.Get(context.Background(), client.ObjectKeyFromObject(bmh), &live); err != nil {
		t.Fatal(err)
	}
	live.Annotations = map[string]string{"example.com/foreign": "changed"}
	if err := c.Update(context.Background(), &live); err != nil {
		t.Fatal(err)
	}

	err := r.patchAnnotations(context.Background(), &stale, map[string]string{
		hostmapping.BMHSerialsAnnotation: "MT111",
	})
	if !apierrors.IsConflict(err) {
		t.Fatalf("err = %v, want a conflict for a stale resourceVersion", err)
	}
}

func TestReconcileWritesKnownSerials(t *testing.T) {
	bmh := testBMH()
	rf := &fakeRedfish{serials: []string{
		"MT2536600EMJ                 ",
		"MT2228T01816                 ",
	}}
	r, c, recorder := newFakeResolver(t, rf, bmh, testSecret(bmh.Spec.BMC.CredentialsName), testDPUDevice("mt2536600emj", testSerial))

	if _, err := r.Reconcile(context.Background(), requestFor(bmh)); err != nil {
		t.Fatal(err)
	}

	if got := annotationOf(t, c, bmh); got != testSerial {
		t.Fatalf("annotation = %q, want MT2536600EMJ (ConnectX filtered out)", got)
	}
	// The raw inventory keeps every serial; only the claim filters.
	got := bmhFrom(t, c, bmh)
	if seen := got.Annotations[hostmapping.BMHHardwareSerialsAnnotation]; seen != bothSerials {
		t.Fatalf("hardware serials = %q, want both reported serials", seen)
	}
	if _, ok := got.Annotations[hostmapping.BMHHardwareScanAnnotation]; !ok {
		t.Fatal("scan record annotation missing")
	}
	if rf.calls != 1 {
		t.Fatalf("redfish calls = %d, want 1", rf.calls)
	}
	if rf.url != bmh.Spec.BMC.Address {
		t.Fatalf("redfish url = %q, want %q", rf.url, bmh.Spec.BMC.Address)
	}
	if !rf.insecure {
		t.Fatal("insecure = false, want the BMH's disableCertificateVerification")
	}
	if events := drainEvents(recorder); strings.Contains(events, EventBMCRedfishError) {
		t.Fatalf("unexpected BMC error event: %s", events)
	}
}

func TestReconcileFiltersUnknownSerials(t *testing.T) {
	bmh := testBMH()
	rf := &fakeRedfish{serials: []string{"MT2228T01816"}}
	r, c, recorder := newFakeResolver(t, rf, bmh, testSecret(bmh.Spec.BMC.CredentialsName))

	if _, err := r.Reconcile(context.Background(), requestFor(bmh)); err != nil {
		t.Fatal(err)
	}

	if got := annotationOf(t, c, bmh); got != "" {
		t.Fatalf("annotation = %q, want empty", got)
	}
	if seen := bmhFrom(t, c, bmh).Annotations[hostmapping.BMHHardwareSerialsAnnotation]; seen != "MT2228T01816" {
		t.Fatalf("hardware serials = %q, want the reported serial kept as evidence", seen)
	}
	if events := drainEvents(recorder); !strings.Contains(events, EventDPUSerialNotFound) {
		t.Fatalf("events = %q, want %s", events, EventDPUSerialNotFound)
	}
}

// A failed scan must not erase a mapping the device still backs.
func TestReconcileTransientErrorKeepsMapping(t *testing.T) {
	bmh := testBMH()
	bmh.Annotations = map[string]string{hostmapping.BMHSerialsAnnotation: testSerial}
	rf := &fakeRedfish{err: fmt.Errorf("%w: bmc unreachable", ErrBMCUnavailable)}
	r, c, recorder := newFakeResolver(t, rf, bmh, testSecret(bmh.Spec.BMC.CredentialsName),
		agedDPUDevice("mt2536600emj", testSerial, time.Minute))

	result, err := r.Reconcile(context.Background(), requestFor(bmh))
	if err != nil {
		t.Fatalf("Reconcile() error = %v, want no error loop", err)
	}
	// This host's own failure gets a short retry, whoever else is waiting.
	if result.RequeueAfter != retryDelay {
		t.Fatalf("RequeueAfter = %v, want %v", result.RequeueAfter, retryDelay)
	}
	if got := annotationOf(t, c, bmh); got != testSerial {
		t.Fatalf("serials annotation = %q, want the previous mapping", got)
	}
	got := bmhFrom(t, c, bmh)
	if value := got.Annotations[hostmapping.BMHSerialsErrorAnnotation]; !strings.HasPrefix(value, "Unavailable: ") {
		t.Fatalf("error annotation = %q, want an Unavailable reason", value)
	}
	if events := drainEvents(recorder); !strings.Contains(events, EventBMCRedfishError) {
		t.Fatalf("events = %q, want %s", events, EventBMCRedfishError)
	}
}

func TestReconcilePermanentErrorSkipsWithoutLoop(t *testing.T) {
	bmh := testBMH()
	rf := &fakeRedfish{err: fmt.Errorf("%w: 401 Unauthorized", ErrBMCAuth)}
	r, c, _ := newFakeResolver(t, rf, bmh, testSecret(bmh.Spec.BMC.CredentialsName))

	result, err := r.Reconcile(context.Background(), requestFor(bmh))
	if err != nil {
		t.Fatalf("Reconcile() error = %v, want a skip", err)
	}
	if want := sweepDelay(r, bmh); result.RequeueAfter != want {
		t.Fatalf("RequeueAfter = %v, want the sweep %v", result.RequeueAfter, want)
	}
	got := bmhFrom(t, c, bmh)
	if value := got.Annotations[hostmapping.BMHSerialsErrorAnnotation]; !strings.HasPrefix(value, "AuthenticationFailed: ") {
		t.Fatalf("error annotation = %q, want an AuthenticationFailed reason", value)
	}
	if _, ok := got.Annotations[hostmapping.BMHSerialsAnnotation]; ok {
		t.Fatal("serials annotation written on failure")
	}
}

func TestReconcileClearsErrorOnSuccess(t *testing.T) {
	bmh := testBMH()
	bmh.Annotations = map[string]string{
		hostmapping.BMHSerialsErrorAnnotation: "AuthenticationFailed: old",
	}
	rf := &fakeRedfish{serials: []string{testSerial}}
	r, c, _ := newFakeResolver(t, rf, bmh, testSecret(bmh.Spec.BMC.CredentialsName), testDPUDevice("mt2536600emj", testSerial))

	if _, err := r.Reconcile(context.Background(), requestFor(bmh)); err != nil {
		t.Fatal(err)
	}
	got := bmhFrom(t, c, bmh)
	if value, ok := got.Annotations[hostmapping.BMHSerialsErrorAnnotation]; ok {
		t.Fatalf("stale error annotation = %q", value)
	}
	if value := got.Annotations[hostmapping.BMHSerialsAnnotation]; value != testSerial {
		t.Fatalf("serials annotation = %q, want MT2536600EMJ", value)
	}
}

func TestReconcileSkipsABMCTheHubHasNotReached(t *testing.T) {
	bmh := testBMH()
	bmh.Status.GoodCredentials = bmov1alpha1.CredentialsStatus{}
	rf := &fakeRedfish{serials: []string{testSerial}}
	r, _, recorder := newFakeResolver(t, rf, bmh, testSecret(bmh.Spec.BMC.CredentialsName), testDPUDevice("mt2536600emj", testSerial))

	result, err := r.Reconcile(context.Background(), requestFor(bmh))
	if err != nil {
		t.Fatal(err)
	}
	if rf.calls != 0 {
		t.Fatalf("SerialNumbers called %d time(s); a BMC BMO has not validated must not be scanned", rf.calls)
	}
	// BMO's credential validation is a BMH status update that wakes the host.
	if result.RequeueAfter != 0 {
		t.Fatalf("RequeueAfter = %v, want none", result.RequeueAfter)
	}
	if events := drainEvents(recorder); events != "" {
		t.Fatalf("events = %q, want none", events)
	}
}

func TestReconcileRedfishError(t *testing.T) {
	bmh := testBMH()
	rf := &fakeRedfish{err: errors.New("bmc unreachable")}
	r, c, recorder := newFakeResolver(t, rf, bmh, testSecret(bmh.Spec.BMC.CredentialsName),
		agedDPUDevice("mt2536600emj", testSerial, time.Minute))

	result, err := r.Reconcile(context.Background(), requestFor(bmh))
	if err != nil {
		t.Fatalf("Reconcile() error = %v, want no error loop", err)
	}
	if result.RequeueAfter != retryDelay {
		t.Fatalf("RequeueAfter = %v, want %v for an unclassified failure", result.RequeueAfter, retryDelay)
	}
	if got := annotationOf(t, c, bmh); got != "" {
		t.Fatalf("annotation = %q, want empty", got)
	}
	if events := drainEvents(recorder); !strings.Contains(events, EventBMCRedfishError) {
		t.Fatalf("events = %q, want %s", events, EventBMCRedfishError)
	}
}

// The second reconcile reuses the stored inventory: no BMC call and no patch.
func TestReconcileReusesTheStoredInventory(t *testing.T) {
	bmh := testBMH()
	rf := &fakeRedfish{serials: []string{testSerial}}
	r, c, _ := newFakeResolver(t, rf, bmh, testSecret(bmh.Spec.BMC.CredentialsName), testDPUDevice("mt2536600emj", testSerial))

	if _, err := r.Reconcile(context.Background(), requestFor(bmh)); err != nil {
		t.Fatal(err)
	}
	if rf.calls != 1 {
		t.Fatalf("redfish calls = %d, want the first reconcile to scan once", rf.calls)
	}

	var before bmov1alpha1.BareMetalHost
	if err := c.Get(context.Background(), client.ObjectKeyFromObject(bmh), &before); err != nil {
		t.Fatal(err)
	}
	result, err := r.Reconcile(context.Background(), requestFor(bmh))
	if err != nil {
		t.Fatal(err)
	}
	if rf.calls != 1 {
		t.Fatalf("redfish calls = %d, want the second reconcile to reuse the stored inventory", rf.calls)
	}
	var after bmov1alpha1.BareMetalHost
	if err := c.Get(context.Background(), client.ObjectKeyFromObject(bmh), &after); err != nil {
		t.Fatal(err)
	}
	if after.ResourceVersion != before.ResourceVersion {
		t.Fatalf("resourceVersion changed from %s to %s; want no patch", before.ResourceVersion, after.ResourceVersion)
	}
	if want := sweepDelay(r, bmh); result.RequeueAfter != want {
		t.Fatalf("RequeueAfter = %v, want the sweep %v", result.RequeueAfter, want)
	}
}

func TestReconcileMissingSecret(t *testing.T) {
	bmh := testBMH()
	rf := &fakeRedfish{serials: []string{testSerial}}
	r, c, recorder := newFakeResolver(t, rf, bmh, testDPUDevice("mt2536600emj", testSerial))

	if _, err := r.Reconcile(context.Background(), requestFor(bmh)); err != nil {
		t.Fatal(err)
	}
	if rf.calls != 0 {
		t.Fatalf("redfish calls = %d, want 0 without credentials", rf.calls)
	}
	if got := annotationOf(t, c, bmh); got != "" {
		t.Fatalf("annotation = %q, want empty", got)
	}
	if events := drainEvents(recorder); !strings.Contains(events, EventBMCRedfishError) {
		t.Fatalf("events = %q, want %s", events, EventBMCRedfishError)
	}
}

func TestReconcileMultipleSerialsSorted(t *testing.T) {
	bmh := testBMH()
	rf := &fakeRedfish{serials: []string{
		"MT2536600EMJ                 ",
		"MT2228T01816                 ",
	}}
	r, c, _ := newFakeResolver(t, rf,
		bmh,
		testSecret(bmh.Spec.BMC.CredentialsName),
		testDPUDevice("mt2536600emj", testSerial),
		testDPUDevice("mt2228t01816", "MT2228T01816"),
	)

	if _, err := r.Reconcile(context.Background(), requestFor(bmh)); err != nil {
		t.Fatal(err)
	}
	if got := annotationOf(t, c, bmh); got != bothSerials {
		t.Fatalf("annotation = %q, want sorted comma list", got)
	}
	if seen := bmhFrom(t, c, bmh).Annotations[hostmapping.BMHHardwareSerialsAnnotation]; seen != bothSerials {
		t.Fatalf("hardware serials = %q, want the same sorted list", seen)
	}
}

// A successful scan replaces the annotation with exactly the serials it found,
// so a serial this host no longer reports goes away whenever the host scans.
// This is not a background sweep: a host whose claim is still held schedules no
// scan of its own, so a stale claim can stay until an event brings a scan or an
// admin removes it.
func TestReconcileDropsASerialTheScanNoLongerFinds(t *testing.T) {
	const movedSerial = "MT2228T01818"

	bmh := hardwareBMH(blueField3)
	bmh.Annotations = map[string]string{
		hostmapping.BMHSerialsAnnotation: testSerial + "," + movedSerial,
	}
	// The moved DPU is still a live DPUDevice: DPF sees it on another host now.
	rf := &fakeRedfish{serials: []string{testSerial}}
	r, c, _ := newFakeResolver(t, rf, bmh,
		testSecret(bmh.Spec.BMC.CredentialsName),
		testDPUDevice("own", testSerial),
		testDPUDevice("moved", movedSerial),
	)

	if _, err := r.Reconcile(context.Background(), requestFor(bmh)); err != nil {
		t.Fatal(err)
	}
	if got := annotationOf(t, c, bmh); got != testSerial {
		t.Fatalf("annotation = %q, want only the serial the BMC still reports", got)
	}
}

// The serial indexes are what make a DPUDevice event cheap: one lookup per
// changed serial, no fleet listing.
func TestSerialIndexes(t *testing.T) {
	bmh := hardwareBMH(blueField3)
	bmh.Annotations = map[string]string{
		hostmapping.BMHHardwareSerialsAnnotation: "b," + testSerial,
		hostmapping.BMHSerialsAnnotation:         testSerial,
	}
	hardware := hardwareSerialsOf(bmh)
	if len(hardware) != 2 || hardware[0] != "B" || hardware[1] != testSerial {
		t.Fatalf("hardware index = %v, want the normalized sorted evidence", hardware)
	}
	claims := claimSerialsOf(bmh)
	if len(claims) != 1 || claims[0] != testSerial {
		t.Fatalf("claim index = %v, want only the claim", claims)
	}
}

func TestDPUDeviceHandlerEnqueuesOnlyIndexedHosts(t *testing.T) {
	seen := hardwareBMH(blueField3)
	seen.Name = "seen"
	seen.Annotations = map[string]string{hostmapping.BMHHardwareSerialsAnnotation: otherSerial}
	claimed := hardwareBMH(blueField3)
	claimed.Name = "claimed"
	claimed.Annotations = map[string]string{hostmapping.BMHSerialsAnnotation: testSerial}
	other := hardwareBMH(blueField3)
	other.Name = "other"

	c := fake.NewClientBuilder().WithScheme(testScheme(t)).
		WithObjects(seen, claimed, other).
		WithIndex(&bmov1alpha1.BareMetalHost{}, bmhHardwareSerialIndex, hardwareSerialsOf).
		WithIndex(&bmov1alpha1.BareMetalHost{}, bmhClaimSerialIndex, claimSerialsOf).
		Build()
	r := &Resolver{Client: c}
	h := r.dpuDeviceHandler()

	run := func(dispatch func(workqueue.TypedRateLimitingInterface[reconcile.Request])) []types.NamespacedName {
		q := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[reconcile.Request]())
		defer q.ShutDown()
		dispatch(q)
		var got []types.NamespacedName
		for q.Len() > 0 {
			item, shutdown := q.Get()
			if shutdown {
				break
			}
			got = append(got, item.NamespacedName)
			q.Done(item)
		}
		return got
	}

	got := run(func(q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
		h.Create(context.Background(), event.CreateEvent{Object: testDPUDevice("new", otherSerial)}, q)
	})
	if len(got) != 1 || got[0].Name != seen.Name {
		t.Fatalf("create enqueued %v, want only the host whose inventory has the serial", got)
	}
	if !r.verifyActive(keyOf(seen)) {
		t.Fatal("create did not request a verification read")
	}

	got = run(func(q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
		h.Delete(context.Background(), event.DeleteEvent{Object: testDPUDevice("gone", testSerial)}, q)
	})
	if len(got) != 1 || got[0].Name != claimed.Name {
		t.Fatalf("delete enqueued %v, want only the claimant", got)
	}
	if r.verifyActive(keyOf(claimed)) {
		t.Fatal("delete requested a verification read; a local re-derive is enough")
	}

	got = run(func(q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
		h.Create(context.Background(), event.CreateEvent{Object: testDPUDevice("unknown", "NOPE")}, q)
	})
	if len(got) != 0 {
		t.Fatalf("an unknown serial enqueued %v; it must wait for the sweep", got)
	}
}

func TestReconcileSkipsWhenTheFeatureIsDisabled(t *testing.T) {
	bmh := testBMH()
	rf := &fakeRedfish{serials: []string{testSerial}}
	r, c, recorder := newFakeResolver(t, rf, bmh,
		testSecret(bmh.Spec.BMC.CredentialsName), disabledDPUHostMappingConfig())

	result, err := r.Reconcile(context.Background(), requestFor(bmh))
	if err != nil {
		t.Fatal(err)
	}
	if rf.calls != 0 {
		t.Fatalf("SerialNumbers called %d time(s) with the feature disabled", rf.calls)
	}
	// Re-enabling the feature is a config event that wakes every host.
	if result.RequeueAfter != 0 {
		t.Fatalf("RequeueAfter = %v, want none", result.RequeueAfter)
	}
	if got := annotationOf(t, c, bmh); got != "" {
		t.Fatalf("serials annotation = %q, want none", got)
	}
	if events := drainEvents(recorder); events != "" {
		t.Fatalf("events = %q, want none", events)
	}
}

func TestAllHostsEnqueuesEveryBMH(t *testing.T) {
	bmh := testBMH()
	other := testBMH()
	other.Name = "nvd-srv-24"
	r, _, _ := newFakeResolver(t, &fakeRedfish{}, bmh, other)

	got := r.allHosts(context.Background(), disabledDPUHostMappingConfig())
	if len(got) != 2 {
		t.Fatalf("requests = %v, want both hosts", got)
	}
}

// Only the feature flag on the operator config matters to this controller, so
// only a change of its effective value (unset means enabled) rescans every
// host. Creating or deleting the config always does.
func TestConfigWatchPredicate(t *testing.T) {
	config := func(enabled *bool, mutate func(*dpfhcpv1alpha1.DPFHCPProvisionerConfig)) *dpfhcpv1alpha1.DPFHCPProvisionerConfig {
		cfg := &dpfhcpv1alpha1.DPFHCPProvisionerConfig{
			ObjectMeta: metav1.ObjectMeta{Name: dpfhcpv1alpha1.DefaultConfigName},
			Spec:       dpfhcpv1alpha1.DPFHCPProvisionerConfigSpec{DPUHostMappingEnabled: enabled},
		}
		if mutate != nil {
			mutate(cfg)
		}
		return cfg
	}
	tests := []struct {
		name       string
		oldConfig  *dpfhcpv1alpha1.DPFHCPProvisionerConfig
		newConfig  *dpfhcpv1alpha1.DPFHCPProvisionerConfig
		wantUpdate bool
	}{
		{name: "disabled", oldConfig: config(nil, nil), newConfig: config(ptr.To(false), nil), wantUpdate: true},
		{name: "re-enabled", oldConfig: config(ptr.To(false), nil), newConfig: config(ptr.To(true), nil), wantUpdate: true},
		{name: "unset again", oldConfig: config(ptr.To(false), nil), newConfig: config(nil, nil), wantUpdate: true},
		{name: "unset to explicit true", oldConfig: config(nil, nil), newConfig: config(ptr.To(true), nil)},
		{
			name:      "other spec field",
			oldConfig: config(ptr.To(true), nil),
			newConfig: config(ptr.To(true), func(c *dpfhcpv1alpha1.DPFHCPProvisionerConfig) {
				c.Spec.DisableMetalLB = true
				c.Spec.BlueFieldOCPLayerRepo = "quay.io/example/bluefield"
			}),
		},
		{
			name:      "metadata only",
			oldConfig: config(ptr.To(false), nil),
			newConfig: config(ptr.To(false), func(c *dpfhcpv1alpha1.DPFHCPProvisionerConfig) {
				c.Labels = map[string]string{"a": "b"}
			}),
		},
	}
	p := configWatchPredicate()
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := p.Update(event.UpdateEvent{ObjectOld: test.oldConfig, ObjectNew: test.newConfig})
			if got != test.wantUpdate {
				t.Fatalf("Update = %v, want %v", got, test.wantUpdate)
			}
		})
	}
	if !p.Create(event.CreateEvent{Object: config(nil, nil)}) {
		t.Fatal("Create = false, want a new config to rescan every host")
	}
	if !p.Delete(event.DeleteEvent{Object: config(ptr.To(false), nil)}) {
		t.Fatal("Delete = false, want a removed config to rescan every host")
	}
}

// The BMC's error body is attacker-influenced response data. It must not be
// copied unbounded into an annotation or event.
func TestInventoryErrorMessageIsBounded(t *testing.T) {
	message := inventoryErrorMessage(fmt.Errorf("%w: %s", ErrBMCUnavailable, strings.Repeat("x", 4096)))
	if len(message) > 600 {
		t.Fatalf("message length = %d, want <= 600", len(message))
	}
}
