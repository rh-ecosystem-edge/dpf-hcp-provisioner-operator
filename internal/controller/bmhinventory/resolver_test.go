package bmhinventory

import (
	"context"
	"errors"
	"fmt"
	"reflect"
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
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

const testSerial = "MT2536600EMJ"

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

func disabledHostRebootConfig() *dpfhcpv1alpha1.DPFHCPProvisionerConfig {
	return &dpfhcpv1alpha1.DPFHCPProvisionerConfig{
		ObjectMeta: metav1.ObjectMeta{Name: dpfhcpv1alpha1.DefaultConfigName},
		Spec:       dpfhcpv1alpha1.DPFHCPProvisionerConfigSpec{HostRebootEnabled: ptr.To(false)},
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

func testDPUDevice(name, serial string) *provisioningv1alpha1.DPUDevice {
	return &provisioningv1alpha1.DPUDevice{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "dpf-operator-system"},
		Spec:       provisioningv1alpha1.DPUDeviceSpec{SerialNumber: serial},
	}
}

func newFakeResolver(t *testing.T, rf RedfishClient, objs ...client.Object) (*Resolver, client.Client, *record.FakeRecorder) {
	t.Helper()
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(objs...).Build()
	recorder := record.NewFakeRecorder(20)
	return &Resolver{Client: c, Redfish: rf, Recorder: recorder, Resync: 10 * time.Minute}, c, recorder
}

func requestFor(bmh *bmov1alpha1.BareMetalHost) ctrl.Request {
	return ctrl.Request{NamespacedName: types.NamespacedName{Namespace: bmh.Namespace, Name: bmh.Name}}
}

func drainEvents(recorder *record.FakeRecorder) string {
	var out strings.Builder
	for {
		select {
		case event := <-recorder.Events:
			out.WriteString(event)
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
	if events := drainEvents(recorder); !strings.Contains(events, EventDPUSerialNotFound) {
		t.Fatalf("events = %q, want %s", events, EventDPUSerialNotFound)
	}
}

func TestReconcileTransientErrorRetriesSoon(t *testing.T) {
	bmh := testBMH()
	bmh.Annotations = map[string]string{hostmapping.BMHSerialsAnnotation: testSerial}
	rf := &fakeRedfish{err: fmt.Errorf("%w: bmc unreachable", ErrBMCUnavailable)}
	r, c, recorder := newFakeResolver(t, rf, bmh, testSecret(bmh.Spec.BMC.CredentialsName), testDPUDevice("mt2536600emj", testSerial))

	result, err := r.Reconcile(context.Background(), requestFor(bmh))
	if err != nil {
		t.Fatalf("Reconcile() error = %v, want no error loop", err)
	}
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
	if result.RequeueAfter != 10*time.Minute {
		t.Fatalf("RequeueAfter = %v, want the 10m resync", result.RequeueAfter)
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
	if result.RequeueAfter != 10*time.Minute {
		t.Fatalf("RequeueAfter = %v, want the resync", result.RequeueAfter)
	}
	if events := drainEvents(recorder); events != "" {
		t.Fatalf("events = %q, want none", events)
	}
}

func TestReconcileRedfishError(t *testing.T) {
	bmh := testBMH()
	rf := &fakeRedfish{err: errors.New("bmc unreachable")}
	r, c, recorder := newFakeResolver(t, rf, bmh, testSecret(bmh.Spec.BMC.CredentialsName), testDPUDevice("mt2536600emj", testSerial))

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

func TestReconcileAlreadyCurrent(t *testing.T) {
	bmh := testBMH()
	bmh.Annotations = map[string]string{hostmapping.BMHSerialsAnnotation: testSerial}
	rf := &fakeRedfish{serials: []string{testSerial}}
	r, c, _ := newFakeResolver(t, rf, bmh, testSecret(bmh.Spec.BMC.CredentialsName), testDPUDevice("mt2536600emj", testSerial))

	var before bmov1alpha1.BareMetalHost
	if err := c.Get(context.Background(), client.ObjectKeyFromObject(bmh), &before); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(context.Background(), requestFor(bmh)); err != nil {
		t.Fatal(err)
	}
	var after bmov1alpha1.BareMetalHost
	if err := c.Get(context.Background(), client.ObjectKeyFromObject(bmh), &after); err != nil {
		t.Fatal(err)
	}
	if after.ResourceVersion != before.ResourceVersion {
		t.Fatalf("resourceVersion changed from %s to %s; want no patch", before.ResourceVersion, after.ResourceVersion)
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
	if got := annotationOf(t, c, bmh); got != "MT2228T01816,MT2536600EMJ" {
		t.Fatalf("annotation = %q, want sorted comma list", got)
	}
}

// A DPUDevice created after the BMH (or removed before it) is the other half of
// the link this controller writes, so it must re-run the affected hosts instead
// of waiting for the 10-minute resync.
func TestHostsToRescan(t *testing.T) {
	claimed := hardwareBMH("0x15b3 0xa2dc")
	claimed.Name = "claimed"
	claimed.Annotations = map[string]string{
		hostmapping.BMHSerialsAnnotation: "OTHER-" + testSerial + ", " + testSerial,
	}
	uninspected := testBMH()
	uninspected.Name = "uninspected"
	inspectedNoDPU := hardwareBMH("0x8086 0x1572")
	inspectedNoDPU.Name = "inspected-no-dpu"
	inspectedDPU := hardwareBMH("0x15b3 0xa2dc")
	inspectedDPU.Name = "inspected-dpu"

	hosts := []bmov1alpha1.BareMetalHost{*claimed, *uninspected, *inspectedNoDPU, *inspectedDPU}
	normalized := hostmapping.NormalizeSerial(testSerial)

	created := hostsToRescan(hosts, normalized, false)
	wantCreated := []types.NamespacedName{
		{Namespace: uninspected.Namespace, Name: uninspected.Name},
		{Namespace: inspectedDPU.Namespace, Name: inspectedDPU.Name},
	}
	if !reflect.DeepEqual(created, wantCreated) {
		t.Fatalf("new device rescan = %v, want %v", created, wantCreated)
	}

	deleted := hostsToRescan(hosts, normalized, true)
	wantDeleted := []types.NamespacedName{{Namespace: claimed.Namespace, Name: claimed.Name}}
	if !reflect.DeepEqual(deleted, wantDeleted) {
		t.Fatalf("removed device rescan = %v, want %v", deleted, wantDeleted)
	}
}

func TestReconcileSkipsWhenTheFeatureIsDisabled(t *testing.T) {
	bmh := testBMH()
	rf := &fakeRedfish{serials: []string{testSerial}}
	r, c, recorder := newFakeResolver(t, rf, bmh,
		testSecret(bmh.Spec.BMC.CredentialsName), disabledHostRebootConfig())

	result, err := r.Reconcile(context.Background(), requestFor(bmh))
	if err != nil {
		t.Fatal(err)
	}
	if rf.calls != 0 {
		t.Fatalf("SerialNumbers called %d time(s) with the feature disabled", rf.calls)
	}
	if result.RequeueAfter != 10*time.Minute {
		t.Fatalf("RequeueAfter = %v, want the resync", result.RequeueAfter)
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

	got := r.allHosts(context.Background(), disabledHostRebootConfig())
	if len(got) != 2 {
		t.Fatalf("requests = %v, want both hosts", got)
	}
}
