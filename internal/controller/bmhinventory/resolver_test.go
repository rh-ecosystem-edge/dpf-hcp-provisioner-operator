package bmhinventory

import (
	"context"
	"errors"
	"strings"
	"testing"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	provisioningv1alpha1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/hostmapping"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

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
	return scheme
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
	return &Resolver{Client: c, Redfish: rf, Recorder: recorder}, c, recorder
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
	var got bmov1alpha1.BareMetalHost
	if err := c.Get(context.Background(), client.ObjectKeyFromObject(bmh), &got); err != nil {
		t.Fatal(err)
	}
	return got.Annotations[hostmapping.BMHSerialsAnnotation]
}

func TestReconcileWritesKnownSerials(t *testing.T) {
	bmh := testBMH()
	rf := &fakeRedfish{serials: []string{
		"MT2536600EMJ                 ",
		"MT2228T01816                 ",
	}}
	r, c, recorder := newFakeResolver(t, rf, bmh, testSecret(bmh.Spec.BMC.CredentialsName), testDPUDevice("mt2536600emj", "MT2536600EMJ"))

	if _, err := r.Reconcile(context.Background(), requestFor(bmh)); err != nil {
		t.Fatal(err)
	}

	if got := annotationOf(t, c, bmh); got != "MT2536600EMJ" {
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

func TestReconcileRedfishError(t *testing.T) {
	bmh := testBMH()
	rf := &fakeRedfish{err: errors.New("bmc unreachable")}
	r, c, recorder := newFakeResolver(t, rf, bmh, testSecret(bmh.Spec.BMC.CredentialsName), testDPUDevice("mt2536600emj", "MT2536600EMJ"))

	if _, err := r.Reconcile(context.Background(), requestFor(bmh)); err == nil {
		t.Fatal("Reconcile() = nil error, want the Redfish error")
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
	bmh.Annotations = map[string]string{hostmapping.BMHSerialsAnnotation: "MT2536600EMJ"}
	rf := &fakeRedfish{serials: []string{"MT2536600EMJ"}}
	r, c, _ := newFakeResolver(t, rf, bmh, testSecret(bmh.Spec.BMC.CredentialsName), testDPUDevice("mt2536600emj", "MT2536600EMJ"))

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
	rf := &fakeRedfish{serials: []string{"MT2536600EMJ"}}
	r, c, recorder := newFakeResolver(t, rf, bmh, testDPUDevice("mt2536600emj", "MT2536600EMJ"))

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
		testDPUDevice("mt2536600emj", "MT2536600EMJ"),
		testDPUDevice("mt2228t01816", "MT2228T01816"),
	)

	if _, err := r.Reconcile(context.Background(), requestFor(bmh)); err != nil {
		t.Fatal(err)
	}
	if got := annotationOf(t, c, bmh); got != "MT2228T01816,MT2536600EMJ" {
		t.Fatalf("annotation = %q, want sorted comma list", got)
	}
}
