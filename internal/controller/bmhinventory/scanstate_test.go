package bmhinventory

import (
	"testing"
	"time"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/hostmapping"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/event"
)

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

func TestSerialSetComparison(t *testing.T) {
	if !sameSerials([]string{" mt1 ", "MT2"}, []string{"MT1", "mt2"}) {
		t.Fatal("same serials with different case or space compare unequal")
	}
	if sameSerials([]string{"MT1"}, []string{"MT1", "MT2"}) {
		t.Fatal("different-sized serial sets compare equal")
	}
	if !strictSubset([]string{"MT1"}, []string{"MT1", "MT2"}) {
		t.Fatal("a smaller contained set is not a strict subset")
	}
	if strictSubset([]string{"MT1", "MT2"}, []string{"MT1", "MT2"}) {
		t.Fatal("an equal set is a strict subset")
	}
	if strictSubset([]string{"MT3"}, []string{"MT1", "MT2"}) {
		t.Fatal("a set with a new serial is a strict subset")
	}
}

// The BMH watch is the only scan wake-up besides the config watch. An update
// passes the predicate only when a value the scan reads changed, the BMC became
// validated, the host is being deleted, or an administrator removed the scan
// record. BMO's status churn and the resolver's own annotations never do.
func TestBMHPredicate(t *testing.T) {
	tests := []struct {
		name     string
		old, new func(*bmov1alpha1.BareMetalHost)
		want     bool
	}{
		{
			// The new end time is the trigger even with an identical NIC list.
			name: "inspection completed",
			old: func(b *bmov1alpha1.BareMetalHost) {
				b.Status.Provisioning.State = bmov1alpha1.StateInspecting
			},
			new: func(b *bmov1alpha1.BareMetalHost) {
				b.Status.Provisioning.State = bmov1alpha1.StateAvailable
				b.Status.OperationHistory.Inspect.End = metav1.NewTime(inspectedAt)
			},
			want: true,
		},
		{
			name: "unrelated provisioning state change",
			old: func(b *bmov1alpha1.BareMetalHost) {
				b.Status.Provisioning.State = bmov1alpha1.StateAvailable
			},
			new: func(b *bmov1alpha1.BareMetalHost) {
				b.Status.Provisioning.State = bmov1alpha1.StateProvisioning
			},
		},
		{
			name: "manual scan record removal",
			new: func(b *bmov1alpha1.BareMetalHost) {
				delete(b.Annotations, hostmapping.BMHHardwareScanAnnotation)
			},
			want: true,
		},
		{
			// The resolver writing its own record must not re-enqueue the host.
			name: "scan record written back",
			old: func(b *bmov1alpha1.BareMetalHost) {
				delete(b.Annotations, hostmapping.BMHHardwareScanAnnotation)
			},
		},
		{
			name: "owned evidence annotation",
			new: func(b *bmov1alpha1.BareMetalHost) {
				b.Annotations[hostmapping.BMHHardwareSerialsAnnotation] = "X"
			},
		},
		{
			name: "foreign annotation and label",
			new: func(b *bmov1alpha1.BareMetalHost) {
				b.Annotations["example.com/foreign"] = "x"
				b.Labels = map[string]string{"a": "b"}
			},
		},
		{
			name: "BMC address change",
			new: func(b *bmov1alpha1.BareMetalHost) {
				b.Spec.BMC.Address = changedBMCAddress
			},
			want: true,
		},
		{
			name: "validated credentials rotated",
			new: func(b *bmov1alpha1.BareMetalHost) {
				b.Status.GoodCredentials.Version = "2"
			},
			want: true,
		},
		{
			name: "BMC validated by BMO",
			old: func(b *bmov1alpha1.BareMetalHost) {
				b.Status.GoodCredentials.Reference = nil
			},
			want: true,
		},
		{
			name: "hardware NICs change",
			new: func(b *bmov1alpha1.BareMetalHost) {
				b.Status.HardwareDetails.NIC = append(b.Status.HardwareDetails.NIC, bmov1alpha1.NIC{Model: connectX6Dx})
			},
			want: true,
		},
		{
			name: "deletion",
			new: func(b *bmov1alpha1.BareMetalHost) {
				now := metav1.NewTime(testNow)
				b.DeletionTimestamp = &now
			},
			want: true,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			bmh := hardwareBMH(blueField3)
			withFreshInventory(bmh, testSerial)
			oldBMH := bmh.DeepCopy()
			newBMH := bmh.DeepCopy()
			if test.old != nil {
				test.old(oldBMH)
			}
			if test.new != nil {
				test.new(newBMH)
			}

			got := bmhPredicate().Update(event.UpdateEvent{ObjectOld: oldBMH, ObjectNew: newBMH})
			if got != test.want {
				t.Fatalf("Update = %v, want %v", got, test.want)
			}
		})
	}

	if !bmhPredicate().Create(event.CreateEvent{Object: testBMH()}) {
		t.Fatal("Create = false, want a new host to be scanned")
	}
	if !bmhPredicate().Delete(event.DeleteEvent{Object: testBMH()}) {
		t.Fatal("Delete = false, want a deleted host to be forgotten")
	}
}
