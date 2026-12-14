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
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/event"
)

const (
	testSerial  = "MT2536600EMJ"
	bothSerials = "MT2228T01816,MT2536600EMJ"

	// legacyClaimAnnotation is the matched-serial claim key the resolver used
	// to write before matching moved to the mapping controller. The tests pin
	// that it never comes back.
	legacyClaimAnnotation = "host.dpu.hcp.io/dpu-serials"

	// changedBMCAddress is a different BMC address than testBMH ships with.
	changedBMCAddress = "redfish-virtualmedia+https://10.6.136.99"
)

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

// testDPUDevice exists only to prove the resolver ignores DPUDevices: the
// stored evidence must not depend on them.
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
	return &Resolver{
		Client:   c,
		Redfish:  rf,
		Recorder: recorder,
		Now:      func() time.Time { return testNow },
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

func bmhFrom(t *testing.T, c client.Client, bmh *bmov1alpha1.BareMetalHost) bmov1alpha1.BareMetalHost {
	t.Helper()
	var got bmov1alpha1.BareMetalHost
	if err := c.Get(context.Background(), client.ObjectKeyFromObject(bmh), &got); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestPatchAnnotationsRejectsARecreatedHost(t *testing.T) {
	bmh := testBMH()
	bmh.UID = "uid-old"
	r, c, _ := newFakeResolver(t, &fakeRedfish{}, bmh)

	// Read a copy, then let the host be deleted and recreated under the same
	// name before the scan result is patched back.
	var stale bmov1alpha1.BareMetalHost
	if err := c.Get(context.Background(), client.ObjectKeyFromObject(bmh), &stale); err != nil {
		t.Fatal(err)
	}
	var live bmov1alpha1.BareMetalHost
	if err := c.Get(context.Background(), client.ObjectKeyFromObject(bmh), &live); err != nil {
		t.Fatal(err)
	}
	if err := c.Delete(context.Background(), &live); err != nil {
		t.Fatal(err)
	}
	replacement := testBMH()
	replacement.UID = "uid-new"
	if err := c.Create(context.Background(), replacement); err != nil {
		t.Fatal(err)
	}

	err := r.patchAnnotations(context.Background(), &stale, map[string]string{
		hostmapping.BMHHardwareSerialsAnnotation: "MT111",
	})
	if !apierrors.IsConflict(err) {
		t.Fatalf("err = %v, want a conflict for a recreated host", err)
	}
	if seen := bmhFrom(t, c, bmh).Annotations[hostmapping.BMHHardwareSerialsAnnotation]; seen != "" {
		t.Fatalf("hardware serials = %q, want the recreated host untouched", seen)
	}
}

// Registration: a host whose BMC BMO has validated is read once, and the scan
// stores evidence only. No claim annotation exists, even when a DPUDevice
// matches one of the reported serials: matching evidence to devices is the
// mapping controller's job.
func TestReconcileScansOnRegistration(t *testing.T) {
	bmh := testBMH()
	rf := &fakeRedfish{serials: []string{
		"MT2536600EMJ                 ",
		"MT2228T01816                 ",
	}}
	r, c, recorder := newFakeResolver(t, rf, bmh,
		testSecret(bmh.Spec.BMC.CredentialsName), testDPUDevice("mt2536600emj", testSerial))

	result, err := r.Reconcile(context.Background(), requestFor(bmh))
	if err != nil {
		t.Fatal(err)
	}
	if result.RequeueAfter != 0 {
		t.Fatalf("RequeueAfter = %v, want none: a settled host waits for the next trigger", result.RequeueAfter)
	}
	got := bmhFrom(t, c, bmh)
	if seen := got.Annotations[hostmapping.BMHHardwareSerialsAnnotation]; seen != bothSerials {
		t.Fatalf("hardware serials = %q, want every reported serial as evidence", seen)
	}
	scanRecord, ok := hostmapping.ParseScanRecord(got.Annotations[hostmapping.BMHHardwareScanAnnotation])
	if !ok {
		t.Fatalf("scan record = %q, want a record of the read", got.Annotations[hostmapping.BMHHardwareScanAnnotation])
	}
	if scanRecord.Inputs != scanInputs(&got) {
		t.Fatalf("record inputs = %q, want the current inputs %q", scanRecord.Inputs, scanInputs(&got))
	}
	if !scanRecord.At.Equal(testNow) {
		t.Fatalf("record time = %v, want the injected clock %v", scanRecord.At, testNow)
	}
	if _, ok := got.Annotations[legacyClaimAnnotation]; ok {
		t.Fatal("a matched-serial claim annotation was written; the resolver stores evidence only")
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

// The second reconcile of a settled host reads nothing and writes nothing: the
// resolver is event driven and its own annotations never re-trigger it.
func TestReconcileSettlesWithoutWrites(t *testing.T) {
	bmh := testBMH()
	rf := &fakeRedfish{serials: []string{testSerial}}
	r, c, _ := newFakeResolver(t, rf, bmh,
		testSecret(bmh.Spec.BMC.CredentialsName), testDPUDevice("mt2536600emj", testSerial))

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
		t.Fatalf("redfish calls = %d, want the second reconcile to reuse the stored record", rf.calls)
	}
	var after bmov1alpha1.BareMetalHost
	if err := c.Get(context.Background(), client.ObjectKeyFromObject(bmh), &after); err != nil {
		t.Fatal(err)
	}
	if after.ResourceVersion != before.ResourceVersion {
		t.Fatalf("resourceVersion changed from %s to %s; want no patch", before.ResourceVersion, after.ResourceVersion)
	}
	if result.RequeueAfter != 0 {
		t.Fatalf("RequeueAfter = %v, want none: nothing is scheduled for a settled host", result.RequeueAfter)
	}
}

// DPUDevices are not an input: stored evidence next to a matching device does
// not start a scan, a write, or a requeue.
func TestReconcileIgnoresDPUDevices(t *testing.T) {
	bmh := hardwareBMH(blueField3)
	withFreshInventory(bmh, nicSerial, testSerial)
	rf := &fakeRedfish{}
	r, c, _ := newFakeResolver(t, rf, bmh, testDPUDevice("own", testSerial))

	var before bmov1alpha1.BareMetalHost
	if err := c.Get(context.Background(), client.ObjectKeyFromObject(bmh), &before); err != nil {
		t.Fatal(err)
	}
	result, err := r.Reconcile(context.Background(), requestFor(bmh))
	if err != nil {
		t.Fatal(err)
	}
	if rf.calls != 0 {
		t.Fatalf("redfish calls = %d, want no scan: a device is not a scan input", rf.calls)
	}
	var after bmov1alpha1.BareMetalHost
	if err := c.Get(context.Background(), client.ObjectKeyFromObject(bmh), &after); err != nil {
		t.Fatal(err)
	}
	if after.ResourceVersion != before.ResourceVersion {
		t.Fatalf("resourceVersion changed from %s to %s; want no patch", before.ResourceVersion, after.ResourceVersion)
	}
	if result.RequeueAfter != 0 {
		t.Fatalf("RequeueAfter = %v, want none", result.RequeueAfter)
	}
	if _, ok := after.Annotations[legacyClaimAnnotation]; ok {
		t.Fatal("a matched-serial claim annotation was written; the resolver stores evidence only")
	}
}

func TestReconcileScansWhenTheInputsChange(t *testing.T) {
	bmh := hardwareBMH(blueField3)
	withFreshInventory(bmh, testSerial)
	rf := &fakeRedfish{serials: []string{testSerial}}
	r, c, _ := newFakeResolver(t, rf, bmh, testSecret(bmh.Spec.BMC.CredentialsName))

	var live bmov1alpha1.BareMetalHost
	if err := c.Get(context.Background(), client.ObjectKeyFromObject(bmh), &live); err != nil {
		t.Fatal(err)
	}
	live.Spec.BMC.Address = changedBMCAddress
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

// A credential rotation changes GoodCredentials.Version, which is part of the
// scan inputs: the next reconcile reads the BMC again.
func TestReconcileScansWhenCredentialsRotate(t *testing.T) {
	bmh := hardwareBMH(blueField3)
	withFreshInventory(bmh, testSerial)
	rf := &fakeRedfish{serials: []string{testSerial}}
	r, c, _ := newFakeResolver(t, rf, bmh, testSecret(bmh.Spec.BMC.CredentialsName))

	var live bmov1alpha1.BareMetalHost
	if err := c.Get(context.Background(), client.ObjectKeyFromObject(bmh), &live); err != nil {
		t.Fatal(err)
	}
	live.Status.GoodCredentials.Version = "2"
	if err := c.Update(context.Background(), &live); err != nil {
		t.Fatal(err)
	}

	if _, err := r.Reconcile(context.Background(), requestFor(bmh)); err != nil {
		t.Fatal(err)
	}
	if rf.calls != 1 {
		t.Fatalf("redfish calls = %d, want a scan after the credentials rotated", rf.calls)
	}
}

func TestReconcileSkipsABMCTheHubHasNotReached(t *testing.T) {
	bmh := testBMH()
	bmh.Status.GoodCredentials = bmov1alpha1.CredentialsStatus{}
	rf := &fakeRedfish{serials: []string{testSerial}}
	r, _, recorder := newFakeResolver(t, rf, bmh, testSecret(bmh.Spec.BMC.CredentialsName))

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

// A missing or unusable Secret is a failure like a BMC error: it is recorded
// once, retried, and cleared by the next good read. Its message never carries
// credential data.
func TestReconcileMissingSecret(t *testing.T) {
	bmh := testBMH()
	rf := &fakeRedfish{serials: []string{testSerial}}
	r, c, recorder := newFakeResolver(t, rf, bmh)

	for i := 0; i < 2; i++ {
		result, err := r.Reconcile(context.Background(), requestFor(bmh))
		if err != nil {
			t.Fatal(err)
		}
		if result.RequeueAfter != retryDelay {
			t.Fatalf("RequeueAfter = %v, want %v for a quick retry", result.RequeueAfter, retryDelay)
		}
	}
	if rf.calls != 0 {
		t.Fatalf("redfish calls = %d, want 0 without credentials", rf.calls)
	}
	if events := drainEvents(recorder); strings.Count(events, EventBMCRedfishError) != 1 {
		t.Fatalf("events = %q, want one %s for a repeated failure", events, EventBMCRedfishError)
	}

	// A Secret without a password is reported without echoing its data.
	secret := testSecret(bmh.Spec.BMC.CredentialsName)
	delete(secret.Data, "password")
	if err := c.Create(context.Background(), secret); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(context.Background(), requestFor(bmh)); err != nil {
		t.Fatal(err)
	}
	events := drainEvents(recorder)
	if !strings.Contains(events, "CredentialsUnavailable: ") || strings.Contains(events, "root") {
		t.Fatalf("events = %q, want a credential-free CredentialsUnavailable reason", events)
	}

	// The fixed Secret recovers the host.
	secret.Data["password"] = []byte("calvin")
	if err := c.Update(context.Background(), secret); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(context.Background(), requestFor(bmh)); err != nil {
		t.Fatal(err)
	}
	got := bmhFrom(t, c, bmh)
	if seen := got.Annotations[hostmapping.BMHHardwareSerialsAnnotation]; seen != testSerial {
		t.Fatalf("hardware serials = %q, want %q", seen, testSerial)
	}
}

// A failed read is not evidence: the stored inventory and its record are left
// untouched and a stable error message is recorded. The host retries its own
// BMC quickly.
func TestReconcileTransientErrorKeepsTheStoredInventory(t *testing.T) {
	bmh := hardwareBMH(blueField3)
	rf := &fakeRedfish{serials: []string{nicSerial, testSerial}}
	r, c, recorder := newFakeResolver(t, rf, bmh, testSecret(bmh.Spec.BMC.CredentialsName))

	// A first scan stores the serials as evidence.
	if _, err := r.Reconcile(context.Background(), requestFor(bmh)); err != nil {
		t.Fatal(err)
	}

	// The next triggered scan fails: the stored evidence is not touched.
	rf.serials = nil
	rf.err = fmt.Errorf("%w: bmc unreachable", ErrBMCUnavailable)
	finishInspection(t, c, bmh, inspectedAt)
	result, err := r.Reconcile(context.Background(), requestFor(bmh))
	if err != nil {
		t.Fatalf("Reconcile() error = %v, want no error loop", err)
	}
	// This host's own failure gets a short retry, whoever else is waiting.
	if result.RequeueAfter != retryDelay {
		t.Fatalf("RequeueAfter = %v, want %v", result.RequeueAfter, retryDelay)
	}
	got := bmhFrom(t, c, bmh)
	if seen := got.Annotations[hostmapping.BMHHardwareSerialsAnnotation]; seen != nicSerial+","+testSerial {
		t.Fatalf("hardware serials = %q, want the stored evidence kept", seen)
	}
	if events := drainEvents(recorder); !strings.Contains(events, "Unavailable: ") || !strings.Contains(events, EventBMCRedfishError) {
		t.Fatalf("events = %q, want an Unavailable reason under %s", events, EventBMCRedfishError)
	}
}

// Auth and unsupported failures cannot clear without a BMH or Secret change,
// which BMO reports as a BMH update; the resolver does not poll for them.
func TestReconcilePermanentErrorWaitsForAChange(t *testing.T) {
	bmh := testBMH()
	rf := &fakeRedfish{err: fmt.Errorf("%w: 401 Unauthorized", ErrBMCAuth)}
	r, c, recorder := newFakeResolver(t, rf, bmh, testSecret(bmh.Spec.BMC.CredentialsName))

	result, err := r.Reconcile(context.Background(), requestFor(bmh))
	if err != nil {
		t.Fatalf("Reconcile() error = %v, want a skip", err)
	}
	if result.RequeueAfter != 0 {
		t.Fatalf("RequeueAfter = %v, want none: a BMH or Secret change wakes the host", result.RequeueAfter)
	}
	got := bmhFrom(t, c, bmh)
	if events := drainEvents(recorder); !strings.Contains(events, "AuthenticationFailed: ") {
		t.Fatalf("events = %q, want an AuthenticationFailed reason", events)
	}
	if _, ok := got.Annotations[hostmapping.BMHHardwareSerialsAnnotation]; ok {
		t.Fatal("a failed read wrote evidence")
	}
}

// A success ends the failure episode: the next failure with the same text
// reports again instead of staying silent from the previous one.
func TestReconcileReportsTheSameFailureAgainAfterSuccess(t *testing.T) {
	bmh := testBMH()
	rf := &fakeRedfish{err: fmt.Errorf("%w: 401 Unauthorized", ErrBMCAuth)}
	r, c, recorder := newFakeResolver(t, rf, bmh, testSecret(bmh.Spec.BMC.CredentialsName))

	if _, err := r.Reconcile(context.Background(), requestFor(bmh)); err != nil {
		t.Fatal(err)
	}
	if events := drainEvents(recorder); strings.Count(events, EventBMCRedfishError) != 1 {
		t.Fatalf("events = %q, want one %s", events, EventBMCRedfishError)
	}
	// The same failure on a changed BMH is silent until a read succeeds.
	if _, err := r.Reconcile(context.Background(), requestFor(bmh)); err != nil {
		t.Fatal(err)
	}
	if events := drainEvents(recorder); events != "" {
		t.Fatalf("events = %q, want none for a repeated failure", events)
	}

	rf.err = nil
	rf.serials = []string{testSerial}
	if _, err := r.Reconcile(context.Background(), requestFor(bmh)); err != nil {
		t.Fatal(err)
	}
	got := bmhFrom(t, c, bmh)
	if value := got.Annotations[hostmapping.BMHHardwareSerialsAnnotation]; value != testSerial {
		t.Fatalf("hardware serials = %q, want %q", value, testSerial)
	}
	drainEvents(recorder)

	// A manual refresh triggers the next read.
	live := bmhFrom(t, c, bmh)
	delete(live.Annotations, hostmapping.BMHHardwareScanAnnotation)
	if err := c.Update(context.Background(), &live); err != nil {
		t.Fatal(err)
	}
	rf.err = fmt.Errorf("%w: 401 Unauthorized", ErrBMCAuth)
	if _, err := r.Reconcile(context.Background(), requestFor(bmh)); err != nil {
		t.Fatal(err)
	}
	if events := drainEvents(recorder); strings.Count(events, EventBMCRedfishError) != 1 {
		t.Fatalf("events = %q, want the failure reported again after a success", events)
	}
}

// A conflict means the host changed under the read, most often a status write
// from BMO. The evidence is still valid on the same host with the same inputs,
// so the resolver re-reads the BMH and applies the annotations again instead of
// scanning the BMC twice.
func TestPatchAnnotationsRetriesOnConflict(t *testing.T) {
	bmh := testBMH()
	conflicts := 0
	c := fake.NewClientBuilder().
		WithScheme(testScheme(t)).
		WithObjects(bmh).
		WithInterceptorFuncs(interceptor.Funcs{
			Patch: func(ctx context.Context, cl client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
				if conflicts == 0 {
					conflicts++
					return apierrors.NewConflict(
						schema.GroupResource{Group: "metal3.io", Resource: "baremetalhosts"},
						obj.GetName(), errors.New("host changed during the read"))
				}
				return cl.Patch(ctx, obj, patch, opts...)
			},
		}).
		Build()
	r := &Resolver{Client: c}

	live := bmhFrom(t, c, bmh)
	set := map[string]string{hostmapping.BMHHardwareSerialsAnnotation: testSerial}
	if err := r.patchAnnotations(context.Background(), &live, set); err != nil {
		t.Fatalf("patchAnnotations() error = %v, want the conflict retried", err)
	}
	if conflicts != 1 {
		t.Fatalf("conflicts = %d, want 1", conflicts)
	}
	if seen := bmhFrom(t, c, bmh).Annotations[hostmapping.BMHHardwareSerialsAnnotation]; seen != testSerial {
		t.Fatalf("hardware serials = %q, want %q", seen, testSerial)
	}
}

// A conflict on a host whose scan inputs changed ends the attempt: the
// annotations describe a read that no longer applies.
func TestPatchAnnotationsGivesUpWhenInputsChanged(t *testing.T) {
	bmh := testBMH()
	c := fake.NewClientBuilder().
		WithScheme(testScheme(t)).
		WithObjects(bmh).
		WithInterceptorFuncs(interceptor.Funcs{
			Patch: func(ctx context.Context, cl client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
				var live bmov1alpha1.BareMetalHost
				if err := cl.Get(ctx, client.ObjectKeyFromObject(obj), &live); err != nil {
					return err
				}
				live.Spec.BMC.Address = "10.0.0.99"
				if err := cl.Update(ctx, &live); err != nil {
					return err
				}
				return apierrors.NewConflict(
					schema.GroupResource{Group: "metal3.io", Resource: "baremetalhosts"},
					obj.GetName(), errors.New("host changed during the read"))
			},
		}).
		Build()
	r := &Resolver{Client: c}

	live := bmhFrom(t, c, bmh)
	set := map[string]string{hostmapping.BMHHardwareSerialsAnnotation: testSerial}
	if err := r.patchAnnotations(context.Background(), &live, set); !apierrors.IsConflict(err) {
		t.Fatalf("patchAnnotations() error = %v, want the conflict returned", err)
	}
	if _, ok := bmhFrom(t, c, bmh).Annotations[hostmapping.BMHHardwareSerialsAnnotation]; ok {
		t.Fatal("annotations written for a read whose inputs changed")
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
	if _, ok := bmhFrom(t, c, bmh).Annotations[hostmapping.BMHHardwareSerialsAnnotation]; ok {
		t.Fatal("hardware serials written with the feature disabled")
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

// A restart starts with empty in-memory state. A fresh stored record still
// means no BMC walk: the evidence and its inputs fingerprint survive in the
// annotations.
func TestRestartDoesNotRescanAFreshHost(t *testing.T) {
	bmh := hardwareBMH(blueField3)
	withFreshInventory(bmh, testSerial)
	rf := &fakeRedfish{}
	r, _, _ := newFakeResolver(t, rf, bmh)

	// A new Resolver over the same objects simulates a restart.
	restarted := &Resolver{
		Client:  r.Client,
		Redfish: rf,
		Now:     func() time.Time { return testNow },
	}
	result, err := restarted.Reconcile(context.Background(), requestFor(bmh))
	if err != nil {
		t.Fatal(err)
	}
	if rf.calls != 0 {
		t.Fatalf("redfish calls = %d, want a restart to reuse the stored record", rf.calls)
	}
	if result.RequeueAfter != 0 {
		t.Fatalf("RequeueAfter = %v, want none", result.RequeueAfter)
	}
}

// The default clock works: a first reconcile scans and settles without
// scheduling anything.
func TestReconcileDefaultClock(t *testing.T) {
	bmh := hardwareBMH(blueField3)
	r, _, _ := newFakeResolver(t, &fakeRedfish{serials: []string{testSerial}}, bmh,
		testSecret(bmh.Spec.BMC.CredentialsName))
	r.Now = nil

	result, err := r.Reconcile(context.Background(), requestFor(bmh))
	if err != nil {
		t.Fatal(err)
	}
	if result.RequeueAfter != 0 {
		t.Fatalf("RequeueAfter = %v, want none", result.RequeueAfter)
	}
}
