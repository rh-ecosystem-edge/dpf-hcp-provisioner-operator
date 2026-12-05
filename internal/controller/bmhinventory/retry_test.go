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

func TestIsDPUModel(t *testing.T) {
	tests := []struct {
		model string
		want  bool
	}{
		{"0x15b3 0xa2d6", true},  // BlueField-2
		{"0x15b3 0xa2dc", true},  // BlueField-3
		{"0x15b3 0xa2df", true},  // BlueField-4
		{"0x15b3 0x1025", true},  // BlueField-4 CMX ConnectX-9
		{"15b3:a2df", true},      // tolerate the lspci colon form
		{"0x15b3 0x101b", false}, // ConnectX-6 Dx
		{"0x8086 0x1572", false}, // Intel NIC
		{"0x15b3", false},
		{"", false},
	}
	for _, test := range tests {
		if got := isDPUModel(test.model); got != test.want {
			t.Errorf("isDPUModel(%q) = %v, want %v", test.model, got, test.want)
		}
	}
}

func TestReconcileNotReadyRetryPolicy(t *testing.T) {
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
			wantDelay:  notReadyRetryDelay,
			wantPrefix: "NotReady: ",
			wantEvent:  EventBMCSerialNotReady,
		},
		{
			name:       "bluefield 4 hardware",
			bmh:        func() *bmov1alpha1.BareMetalHost { return hardwareBMH("0x15b3 0xa2df") },
			wantDelay:  notReadyRetryDelay,
			wantPrefix: "NotReady: ",
			wantEvent:  EventBMCSerialNotReady,
		},
		{
			name:       "bluefield 4 cmx connectx 9",
			bmh:        func() *bmov1alpha1.BareMetalHost { return hardwareBMH("0x15b3 0x1025") },
			wantDelay:  notReadyRetryDelay,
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
			name: "uninspected fresh bmh retries",
			bmh: func() *bmov1alpha1.BareMetalHost {
				bmh := testBMH()
				bmh.Status.Provisioning.State = bmov1alpha1.StateRegistering
				return bmh
			},
			wantDelay:  notReadyRetryDelay,
			wantPrefix: "NotReady: ",
			wantEvent:  EventBMCSerialNotReady,
		},
		{
			name: "recent provisioning operation retries",
			bmh: func() *bmov1alpha1.BareMetalHost {
				bmh := testBMH()
				bmh.Status.OperationHistory.Provision.End = metav1.NewTime(time.Now().Add(-time.Minute))
				return bmh
			},
			wantDelay:  notReadyRetryDelay,
			wantPrefix: "NotReady: ",
			wantEvent:  EventBMCSerialNotReady,
		},
		{
			name:      "uninspected settled bmh settles",
			bmh:       testBMH,
			wantDelay: 10 * time.Minute,
			wantEvent: EventDPUSerialNotFound,
		},
		{
			name: "partial inspection falls back to freshness",
			bmh: func() *bmov1alpha1.BareMetalHost {
				bmh := testBMH()
				// SystemVendor is populated but the NIC walk has not finished;
				// this must not be read as "inspected, no DPU".
				bmh.Status.HardwareDetails = &bmov1alpha1.HardwareDetails{
					SystemVendor: bmov1alpha1.HardwareSystemVendor{Manufacturer: "Dell Inc."},
				}
				bmh.Status.Provisioning.State = bmov1alpha1.StateProvisioning
				return bmh
			},
			wantDelay:  notReadyRetryDelay,
			wantPrefix: "NotReady: ",
			wantEvent:  EventBMCSerialNotReady,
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
	if result.RequeueAfter != notReadyRetryDelay {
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
	if result.RequeueAfter != notReadyRetryDelay {
		t.Fatalf("RequeueAfter = %v, want %v", result.RequeueAfter, notReadyRetryDelay)
	}
	if got := annotationOf(t, c, bmh); got != testSerial {
		t.Fatalf("serials annotation = %q, want the last good %q", got, testSerial)
	}
}

func TestReconcileNotReadyWindowIsTimeBased(t *testing.T) {
	bmh := hardwareBMH("0x15b3 0xa2dc")
	rf := &fakeRedfish{}
	r, c, _ := newFakeResolver(t, rf, bmh, testSecret(bmh.Spec.BMC.CredentialsName))
	now := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	r.Now = func() time.Time { return now }

	// Many rapid reconciles must not consume the window.
	for i := 0; i < 30; i++ {
		result, err := r.Reconcile(context.Background(), requestFor(bmh))
		if err != nil {
			t.Fatal(err)
		}
		if result.RequeueAfter != notReadyRetryDelay {
			t.Fatalf("RequeueAfter = %v at reconcile %d, want %v", result.RequeueAfter, i, notReadyRetryDelay)
		}
		if message := bmhFrom(t, c, bmh).Annotations[hostmapping.BMHSerialsErrorAnnotation]; strings.Contains(message, "gave up") {
			t.Fatalf("gave up too early at reconcile %d: %q", i, message)
		}
	}

	now = now.Add(notReadyWindow + time.Second)
	result, err := r.Reconcile(context.Background(), requestFor(bmh))
	if err != nil {
		t.Fatal(err)
	}
	if result.RequeueAfter != 10*time.Minute {
		t.Fatalf("RequeueAfter = %v after the window, want the 10m resync", result.RequeueAfter)
	}
	message := bmhFrom(t, c, bmh).Annotations[hostmapping.BMHSerialsErrorAnnotation]
	if !strings.Contains(message, "gave up") {
		t.Fatalf("error annotation = %q, want a gave-up message", message)
	}
}

func TestNotReadyWindowRestartsAfterASpecChange(t *testing.T) {
	r := &Resolver{}
	now := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	r.Now = func() time.Time { return now }
	bmh := hardwareBMH("0x15b3 0xa2dc")
	bmh.Generation = 1

	if _, gaveUp, first := r.noteNotReady(bmh, "why"); gaveUp || !first {
		t.Fatalf("first observation: gaveUp=%v first=%v, want false/true", gaveUp, first)
	}
	now = now.Add(notReadyWindow + time.Second)
	if _, gaveUp, _ := r.noteNotReady(bmh, "why"); !gaveUp {
		t.Fatal("window not exhausted")
	}
	// A new BMC address/credentials bumps generation: the fast window restarts.
	bmh.Generation = 2
	if _, gaveUp, first := r.noteNotReady(bmh, "why"); gaveUp || !first {
		t.Fatalf("after spec change: gaveUp=%v first=%v, want a fresh window", gaveUp, first)
	}
	// A same-name replacement has a new UID: it must not inherit the window.
	bmh.UID = "replacement-uid"
	if _, gaveUp, first := r.noteNotReady(bmh, "why"); gaveUp || !first {
		t.Fatalf("after object replacement: gaveUp=%v first=%v, want a fresh window", gaveUp, first)
	}
}

func TestReconcileNotFoundClearsNotReadyState(t *testing.T) {
	bmh := hardwareBMH("0x15b3 0xa2dc")
	r, c, _ := newFakeResolver(t, &fakeRedfish{}, bmh, testSecret(bmh.Spec.BMC.CredentialsName))

	if _, err := r.Reconcile(context.Background(), requestFor(bmh)); err != nil {
		t.Fatal(err)
	}
	if len(r.notReadyStates) != 1 {
		t.Fatalf("notReadyStates = %d, want one retry window", len(r.notReadyStates))
	}

	if err := c.Delete(context.Background(), bmh); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(context.Background(), requestFor(bmh)); err != nil {
		t.Fatal(err)
	}
	if len(r.notReadyStates) != 0 {
		t.Fatalf("notReadyStates = %d after NotFound, want the window removed", len(r.notReadyStates))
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
			name: "foreign annotation",
			mutate: func(b *bmov1alpha1.BareMetalHost) {
				b.Annotations = map[string]string{"example.com/foreign": "x"}
			},
			want: true,
		},
		{
			name: "status change",
			mutate: func(b *bmov1alpha1.BareMetalHost) {
				b.Status.HardwareDetails = &bmov1alpha1.HardwareDetails{
					NIC: []bmov1alpha1.NIC{{Model: "0x15b3 0xa2dc"}},
				}
			},
			want: true,
		},
		{
			name:   "spec change",
			mutate: func(b *bmov1alpha1.BareMetalHost) { b.Spec.BMC.Address = "redfish-virtualmedia+https://10.6.136.9" },
			want:   true,
		},
		{
			name:   "label change",
			mutate: func(b *bmov1alpha1.BareMetalHost) { b.Labels = map[string]string{"a": "b"} },
			want:   true,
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
