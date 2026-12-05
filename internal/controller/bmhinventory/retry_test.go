package bmhinventory

import (
	"context"
	"strings"
	"testing"
	"time"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/hostmapping"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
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

func TestReconcileRetryPolicy(t *testing.T) {
	tests := []struct {
		name       string
		bmh        func() *bmov1alpha1.BareMetalHost
		wantDelay  time.Duration
		wantPrefix string
		wantEvent  string
	}{
		{
			name:       "bluefield 3 hardware",
			bmh:        func() *bmov1alpha1.BareMetalHost { return hardwareBMH("0x15b3 0xa2dc") },
			wantDelay:  retryDelay,
			wantPrefix: "NotReady: ",
			wantEvent:  EventBMCSerialNotReady,
		},
		{
			name:       "bluefield 4 hardware",
			bmh:        func() *bmov1alpha1.BareMetalHost { return hardwareBMH("0x15b3 0xa2df") },
			wantDelay:  retryDelay,
			wantPrefix: "NotReady: ",
			wantEvent:  EventBMCSerialNotReady,
		},
		{
			name:       "bluefield 4 cmx connectx 9",
			bmh:        func() *bmov1alpha1.BareMetalHost { return hardwareBMH("0x15b3 0x1025") },
			wantDelay:  retryDelay,
			wantPrefix: "NotReady: ",
			wantEvent:  EventBMCSerialNotReady,
		},
		{
			name:      "non dpu hardware settles",
			bmh:       func() *bmov1alpha1.BareMetalHost { return hardwareBMH("0x15b3 0x101b") },
			wantDelay: 10 * time.Minute,
			wantEvent: EventDPUSerialNotFound,
		},
		{
			// No time-based freshness: an uninspected host has no positive
			// signal that a serial is expected. Inspection completing is a BMH
			// update that wakes the controller, so a timer adds nothing.
			name: "uninspected registering bmh waits for the resync",
			bmh: func() *bmov1alpha1.BareMetalHost {
				bmh := testBMH()
				bmh.Status.Provisioning.State = bmov1alpha1.StateRegistering
				return bmh
			},
			wantDelay: 10 * time.Minute,
			wantEvent: EventDPUSerialNotFound,
		},
		{
			// A recent operation is still not a hardware signal: no fast retry.
			name: "recent provisioning operation does not fast retry",
			bmh: func() *bmov1alpha1.BareMetalHost {
				bmh := testBMH()
				bmh.Status.OperationHistory.Provision.End = metav1.NewTime(time.Now().Add(-time.Minute))
				return bmh
			},
			wantDelay: 10 * time.Minute,
			wantEvent: EventDPUSerialNotFound,
		},
		{
			name:      "uninspected settled bmh settles",
			bmh:       testBMH,
			wantDelay: 10 * time.Minute,
			wantEvent: EventDPUSerialNotFound,
		},
		{
			// SystemVendor is populated but the NIC walk has not finished; that
			// is not a positive DPU signal, so it waits like any uninspected
			// host.
			name: "partial inspection waits for the resync",
			bmh: func() *bmov1alpha1.BareMetalHost {
				bmh := testBMH()
				bmh.Status.HardwareDetails = &bmov1alpha1.HardwareDetails{
					SystemVendor: bmov1alpha1.HardwareSystemVendor{Manufacturer: "Dell Inc."},
				}
				bmh.Status.Provisioning.State = bmov1alpha1.StateProvisioning
				return bmh
			},
			wantDelay: 10 * time.Minute,
			wantEvent: EventDPUSerialNotFound,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			bmh := test.bmh()
			rf := &fakeRedfish{}
			r, c, recorder := newFakeResolver(t, rf, bmh, testSecret(bmh.Spec.BMC.CredentialsName))

			result, err := r.Reconcile(context.Background(), requestFor(bmh))
			if err != nil {
				t.Fatal(err)
			}
			if result.RequeueAfter != test.wantDelay {
				t.Fatalf("RequeueAfter = %v, want %v", result.RequeueAfter, test.wantDelay)
			}
			message := bmhFrom(t, c, bmh).Annotations[hostmapping.BMHSerialsErrorAnnotation]
			if test.wantPrefix == "" {
				if message != "" {
					t.Fatalf("error annotation = %q, want empty", message)
				}
			} else if !strings.HasPrefix(message, test.wantPrefix) {
				t.Fatalf("error annotation = %q, want prefix %q", message, test.wantPrefix)
			}
			if events := drainEvents(recorder); !strings.Contains(events, test.wantEvent) {
				t.Fatalf("events = %q, want %s", events, test.wantEvent)
			}
		})
	}
}

func TestReconcileNotReadyRetriesOnNonDPUSerialOnly(t *testing.T) {
	bmh := hardwareBMH("0x15b3 0xa2dc")
	rf := &fakeRedfish{serials: []string{"MT2228T01816"}} // a ConnectX serial, not a DPU
	r, c, _ := newFakeResolver(t, rf, bmh, testSecret(bmh.Spec.BMC.CredentialsName))

	result, err := r.Reconcile(context.Background(), requestFor(bmh))
	if err != nil {
		t.Fatal(err)
	}
	if result.RequeueAfter != retryDelay {
		t.Fatalf("RequeueAfter = %v, want the fast retry; a non-DPU serial must not settle the window", result.RequeueAfter)
	}
	message := bmhFrom(t, c, bmh).Annotations[hostmapping.BMHSerialsErrorAnnotation]
	if !strings.HasPrefix(message, "NotReady: ") {
		t.Fatalf("error annotation = %q, want NotReady", message)
	}
	if got := annotationOf(t, c, bmh); got != "" {
		t.Fatalf("serials annotation = %q, want empty", got)
	}
}

func TestReconcileNotReadyKeepsLastGoodSerials(t *testing.T) {
	bmh := hardwareBMH("0x15b3 0xa2dc")
	bmh.Annotations = map[string]string{hostmapping.BMHSerialsAnnotation: testSerial}
	rf := &fakeRedfish{}
	r, c, _ := newFakeResolver(t, rf, bmh, testSecret(bmh.Spec.BMC.CredentialsName))

	result, err := r.Reconcile(context.Background(), requestFor(bmh))
	if err != nil {
		t.Fatal(err)
	}
	if result.RequeueAfter != retryDelay {
		t.Fatalf("RequeueAfter = %v, want %v", result.RequeueAfter, retryDelay)
	}
	if got := annotationOf(t, c, bmh); got != testSerial {
		t.Fatalf("serials annotation = %q, want the last good %q", got, testSerial)
	}
}

func TestReconcileConfidentScanClearsSerials(t *testing.T) {
	bmh := hardwareBMH("0x15b3 0x101b") // inspected, no DPU
	bmh.Annotations = map[string]string{
		hostmapping.BMHSerialsAnnotation:      "MT2536600EMJ",
		hostmapping.BMHSerialsErrorAnnotation: "NotReady: old",
	}
	rf := &fakeRedfish{}
	r, c, _ := newFakeResolver(t, rf, bmh, testSecret(bmh.Spec.BMC.CredentialsName))

	if _, err := r.Reconcile(context.Background(), requestFor(bmh)); err != nil {
		t.Fatal(err)
	}
	got := bmhFrom(t, c, bmh)
	if value, ok := got.Annotations[hostmapping.BMHSerialsAnnotation]; ok {
		t.Fatalf("serials annotation = %q, want it cleared by a confident scan", value)
	}
	if value, ok := got.Annotations[hostmapping.BMHSerialsErrorAnnotation]; ok {
		t.Fatalf("error annotation = %q, want it cleared", value)
	}
}

func TestReconcileUnconfidentScanKeepsSerials(t *testing.T) {
	// Inspected is unknown (no NIC list) and the host is not fresh: do not
	// claim the serial is gone.
	bmh := testBMH()
	bmh.Annotations = map[string]string{hostmapping.BMHSerialsAnnotation: testSerial}
	rf := &fakeRedfish{}
	r, c, _ := newFakeResolver(t, rf, bmh, testSecret(bmh.Spec.BMC.CredentialsName))

	if _, err := r.Reconcile(context.Background(), requestFor(bmh)); err != nil {
		t.Fatal(err)
	}
	if got := annotationOf(t, c, bmh); got != testSerial {
		t.Fatalf("serials annotation = %q, want the last good %q", got, testSerial)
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
