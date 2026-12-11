package bmhinventory

import (
	"context"
	"testing"
	"time"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/hostmapping"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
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
	blueField3   = "0x15b3 0xa2dc"
	blueField4   = "0x15b3 0xa2df"
	connectX9    = "0x15b3 0x1025"
	connectX6Dx  = "0x15b3 0x101b"
	otherSerial  = "MT2228T01818"
	nicSerial    = "MT2228T01816" // a ConnectX serial, never a DPUDevice
	youngAge     = time.Minute
	oldAge       = 30 * time.Minute
	staleSerial  = "MT0000DELETED"
	otherHostRef = "nvd-srv-24"
)

// sweepDelay is the delay a reconcile schedules after a scan taken now: one
// interval plus this host's stable jitter.
func sweepDelay(r *Resolver, bmh *bmov1alpha1.BareMetalHost) time.Duration {
	return r.syncInterval() + hostJitter(bmh, r.syncInterval())
}

func TestHostJitterIsStableAndBounded(t *testing.T) {
	bmh := hardwareBMH(blueField3)
	first := hostJitter(bmh, time.Hour)
	if first < 0 || first >= time.Hour {
		t.Fatalf("jitter = %v, want [0, 1h)", first)
	}
	if second := hostJitter(bmh, time.Hour); second != first {
		t.Fatalf("jitter changed between calls: %v then %v", first, second)
	}
	if got := hostJitter(bmh, 0); got != 0 {
		t.Fatalf("jitter with a zero window = %v, want 0", got)
	}
}

func TestNextScanDelay(t *testing.T) {
	bmh := hardwareBMH(blueField3)
	r := &Resolver{SyncInterval: time.Hour, Now: func() time.Time { return testNow }}
	want := time.Hour + hostJitter(bmh, time.Hour)

	if got := r.nextScanDelay(bmh, testNow); got != want {
		t.Fatalf("delay after a scan taken now = %v, want %v", got, want)
	}
	if got := r.nextScanDelay(bmh, time.Time{}); got != want {
		t.Fatalf("delay without a record = %v, want a full sweep %v", got, want)
	}
	if got := r.nextScanDelay(bmh, testNow.Add(-want)); got != want {
		t.Fatalf("delay for an overdue record = %v, want a full sweep %v", got, want)
	}
	if got := r.scanDueAt(bmh, testNow); !got.Equal(testNow.Add(want)) {
		t.Fatalf("due at %v, want %v", got, testNow.Add(want))
	}
}

func TestFailureRetryBacksOff(t *testing.T) {
	now := testNow
	r := &Resolver{Now: func() time.Time { return now }}
	key := types.NamespacedName{Namespace: "ns", Name: "host"}

	if got := r.failureDelay(key); got != retryDelay {
		t.Fatalf("first failure delay = %v, want %v", got, retryDelay)
	}
	if !r.failurePending(key) {
		t.Fatal("a failure must force the next read")
	}
	now = testNow.Add(fastRetryWindow)
	if got := r.failureDelay(key); got != failureBackoff {
		t.Fatalf("delay after the fast window = %v, want %v", got, failureBackoff)
	}
	if !r.failurePending(key) {
		t.Fatal("a failing host must keep retrying its own BMC")
	}
	r.clearFailure(key)
	if r.failurePending(key) {
		t.Fatal("cleared failure is still pending")
	}
}

func TestNotReadyWindowCloses(t *testing.T) {
	now := testNow
	r := &Resolver{Now: func() time.Time { return now }}
	key := types.NamespacedName{Namespace: "ns", Name: "host"}

	if !r.noteNotReady(key) {
		t.Fatal("first observation is not in the fast window")
	}
	if !r.notReadyActive(key) {
		t.Fatal("not-ready state is not active inside the window")
	}
	now = testNow.Add(fastRetryWindow)
	if r.notReadyActive(key) {
		t.Fatal("not-ready state is still active after the window")
	}
	r.forget(key)
	if r.notReadyActive(key) {
		t.Fatal("forgotten host is still active")
	}
}

// A reconcile against a BMH that cannot be scanned before this change is still
// not requeued by the resolver; BMO, config and annotation events wake it.
func TestReconcileDefaultClock(t *testing.T) {
	bmh := hardwareBMH(blueField3)
	r, _, _ := newFakeResolver(t, &fakeRedfish{serials: []string{testSerial}}, bmh,
		testSecret(bmh.Spec.BMC.CredentialsName), testDPUDevice("own", testSerial))
	r.Now = nil

	result, err := r.Reconcile(context.Background(), requestFor(bmh))
	if err != nil {
		t.Fatal(err)
	}
	if result.RequeueAfter < time.Hour {
		t.Fatalf("RequeueAfter = %v, want at least one sweep", result.RequeueAfter)
	}
}

func TestBMHUpdateNeedsReconcile(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*bmov1alpha1.BareMetalHost)
		want   bool
	}{
		{
			name: "owned serial annotation only",
			mutate: func(b *bmov1alpha1.BareMetalHost) {
				b.Annotations = map[string]string{hostmapping.BMHSerialsAnnotation: "X"}
			},
			want: false,
		},
		{
			name: "owned error annotation only",
			mutate: func(b *bmov1alpha1.BareMetalHost) {
				b.Annotations = map[string]string{hostmapping.BMHSerialsErrorAnnotation: "NotReady"}
			},
			want: false,
		},
		{
			name: "hardware serials annotation only",
			mutate: func(b *bmov1alpha1.BareMetalHost) {
				b.Annotations = map[string]string{hostmapping.BMHHardwareSerialsAnnotation: "X"}
			},
			want: false,
		},
		{
			// Foreign annotations are not read by the resolver.
			name: "foreign annotation",
			mutate: func(b *bmov1alpha1.BareMetalHost) {
				b.Annotations = map[string]string{"example.com/foreign": "x"}
			},
			want: false,
		},
		{
			name: "hardware NICs change",
			mutate: func(b *bmov1alpha1.BareMetalHost) {
				b.Status.HardwareDetails = &bmov1alpha1.HardwareDetails{
					NIC: []bmov1alpha1.NIC{{Model: "0x15b3 0xa2dc"}},
				}
			},
			want: true,
		},
		{
			name: "BMC change",
			mutate: func(b *bmov1alpha1.BareMetalHost) {
				b.Spec.BMC.Address = "redfish-virtualmedia+https://10.6.136.9"
			},
			want: true,
		},
		{
			name: "good credentials change",
			mutate: func(b *bmov1alpha1.BareMetalHost) {
				b.Status.GoodCredentials.Version = "2"
			},
			want: true,
		},
		{
			name:   "label change",
			mutate: func(b *bmov1alpha1.BareMetalHost) { b.Labels = map[string]string{"a": "b"} },
			want:   false,
		},
		{
			// BMO rewrites status during provisioning; the scan does not use it.
			name: "provisioning state change",
			mutate: func(b *bmov1alpha1.BareMetalHost) {
				b.Status.Provisioning.State = bmov1alpha1.StateProvisioning
			},
			want: false,
		},
		{
			name: "deletion",
			mutate: func(b *bmov1alpha1.BareMetalHost) {
				now := metav1.NewTime(time.Now())
				b.DeletionTimestamp = &now
			},
			want: true,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			oldBMH := testBMH()
			newBMH := oldBMH.DeepCopy()
			test.mutate(newBMH)
			got := bmhUpdateNeedsReconcile(event.UpdateEvent{ObjectOld: oldBMH, ObjectNew: newBMH})
			if got != test.want {
				t.Fatalf("bmhUpdateNeedsReconcile = %v, want %v", got, test.want)
			}
		})
	}
}
