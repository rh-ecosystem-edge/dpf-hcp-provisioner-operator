package bmhinventory

import (
	"context"
	"strings"
	"testing"
	"time"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/hostmapping"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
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
				bmh.CreationTimestamp = metav1.NewTime(time.Now().Add(-time.Minute))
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

func TestReconcileNotReadyGivesUpAfterWindow(t *testing.T) {
	bmh := hardwareBMH("0x15b3 0xa2dc")
	rf := &fakeRedfish{}
	r, c, recorder := newFakeResolver(t, rf, bmh, testSecret(bmh.Spec.BMC.CredentialsName))

	var result = struct {
		RequeueAfter time.Duration
	}{}
	for attempt := 0; attempt <= maxNotReadyAttempts; attempt++ {
		res, err := r.Reconcile(context.Background(), requestFor(bmh))
		if err != nil {
			t.Fatal(err)
		}
		result.RequeueAfter = res.RequeueAfter
	}

	if result.RequeueAfter != 10*time.Minute {
		t.Fatalf("RequeueAfter = %v after the window, want the 10m resync", result.RequeueAfter)
	}
	message := bmhFrom(t, c, bmh).Annotations[hostmapping.BMHSerialsErrorAnnotation]
	if !strings.Contains(message, "gave up") {
		t.Fatalf("error annotation = %q, want a gave-up message", message)
	}
	if events := drainEvents(recorder); !strings.Contains(events, EventDPUSerialNotFound) {
		t.Fatalf("events = %q, want %s", events, EventDPUSerialNotFound)
	}
}
