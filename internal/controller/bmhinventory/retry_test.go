package bmhinventory

import (
	"context"
	"testing"
	"time"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/hostmapping"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/workqueue"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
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

func newTypedQueue(t *testing.T) workqueue.TypedRateLimitingInterface[reconcile.Request] {
	t.Helper()
	return workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[reconcile.Request]())
}

func drainQueue(q workqueue.TypedRateLimitingInterface[reconcile.Request]) []types.NamespacedName {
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

// The BMH watch is the only scan wake-up besides the config watch. An update
// enqueues a host only when a value the scan reads changed, the BMC became
// validated, the host is being deleted, or an administrator removed the scan
// record. BMO's status churn and the resolver's own annotations never do.
func TestBMHHandler(t *testing.T) {
	tests := []struct {
		name      string
		old, new  func(*bmov1alpha1.BareMetalHost)
		wantQueue bool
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
			wantQueue: true,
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
			wantQueue: true,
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
			wantQueue: true,
		},
		{
			name: "validated credentials rotated",
			new: func(b *bmov1alpha1.BareMetalHost) {
				b.Status.GoodCredentials.Version = "2"
			},
			wantQueue: true,
		},
		{
			name: "BMC validated by BMO",
			old: func(b *bmov1alpha1.BareMetalHost) {
				b.Status.GoodCredentials.Reference = nil
			},
			wantQueue: true,
		},
		{
			name: "hardware NICs change",
			new: func(b *bmov1alpha1.BareMetalHost) {
				b.Status.HardwareDetails.NIC = append(b.Status.HardwareDetails.NIC, bmov1alpha1.NIC{Model: connectX6Dx})
			},
			wantQueue: true,
		},
		{
			name: "deletion",
			new: func(b *bmov1alpha1.BareMetalHost) {
				now := metav1.NewTime(testNow)
				b.DeletionTimestamp = &now
			},
			wantQueue: true,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			r := &Resolver{Now: func() time.Time { return testNow }}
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

			q := newTypedQueue(t)
			defer q.ShutDown()
			r.bmhHandler().Update(context.Background(), event.UpdateEvent{ObjectOld: oldBMH, ObjectNew: newBMH}, q)
			got := drainQueue(q)
			if test.wantQueue && (len(got) != 1 || got[0] != keyOf(bmh)) {
				t.Fatalf("update enqueued %v, want only this host", got)
			}
			if !test.wantQueue && len(got) != 0 {
				t.Fatalf("update enqueued %v, want none", got)
			}
		})
	}

	t.Run("create enqueues the host", func(t *testing.T) {
		r := &Resolver{Now: func() time.Time { return testNow }}
		bmh := testBMH()
		q := newTypedQueue(t)
		defer q.ShutDown()
		r.bmhHandler().Create(context.Background(), event.CreateEvent{Object: bmh}, q)
		if got := drainQueue(q); len(got) != 1 || got[0] != keyOf(bmh) {
			t.Fatalf("create enqueued %v, want the host", got)
		}
	})

	t.Run("delete enqueues the host", func(t *testing.T) {
		r := &Resolver{Now: func() time.Time { return testNow }}
		bmh := testBMH()
		q := newTypedQueue(t)
		defer q.ShutDown()
		r.bmhHandler().Delete(context.Background(), event.DeleteEvent{Object: bmh}, q)
		if got := drainQueue(q); len(got) != 1 || got[0] != keyOf(bmh) {
			t.Fatalf("delete enqueued %v, want the host so its state is forgotten", got)
		}
	})
}
