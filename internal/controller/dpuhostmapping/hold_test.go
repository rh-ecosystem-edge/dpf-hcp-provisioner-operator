package dpuhostmapping

import (
	"context"
	"strings"
	"testing"
	"time"

	provisioningv1alpha1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	operatorv1alpha1 "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/api/v1alpha1"
	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/hostmapping"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

var (
	testApplied = time.Date(2026, 12, 9, 8, 0, 0, 0, time.UTC)
	testOldDPU  = testApplied.Add(-time.Hour)
	testNewDPU  = testApplied.Add(time.Hour)
)

// appliedMaintenance is a hold object whose node effect DPF applied at
// testApplied. The annotation stays false, as DPF leaves it after the release.
func appliedMaintenance(node string) *provisioningv1alpha1.DPUNodeMaintenance {
	maintenance := holdMaintenance(node, "false")
	maintenance.Status.Conditions = []metav1.Condition{{
		Type:               string(provisioningv1alpha1.ConditionNodeEffectApplied),
		Status:             metav1.ConditionTrue,
		Reason:             "NodeEffectApplied",
		LastTransitionTime: metav1.NewTime(testApplied),
	}}
	return maintenance
}

func deletingMaintenance(node string) *provisioningv1alpha1.DPUNodeMaintenance {
	maintenance := holdMaintenance(node, "true")
	now := metav1.NewTime(testApplied)
	maintenance.DeletionTimestamp = &now
	// DPF keeps a finalizer while requestors remain; the fake client also
	// refuses a deleting object without one.
	maintenance.Finalizers = []string{"provisioning.dpu.nvidia.com/dpunodemaintenance-protection"}
	return maintenance
}

func TestHoldOf(t *testing.T) {
	old := metav1.NewTime(testOldDPU)
	created := metav1.NewTime(testNewDPU)
	withinSlack := metav1.NewTime(testApplied.Add(2 * time.Second))
	for _, test := range []struct {
		name        string
		maintenance *provisioningv1alpha1.DPUNodeMaintenance
		dpuCreated  *metav1.Time
		want        HoldState
	}{
		{name: "no object", want: HoldNone},
		{name: "annotation absent is pending", maintenance: holdMaintenance("n", ""), want: HoldPending},
		{name: "true", maintenance: holdMaintenance("n", "true"), want: HoldArmed},
		{name: "1", maintenance: holdMaintenance("n", "1"), want: HoldArmed},
		{name: "True", maintenance: holdMaintenance("n", "True"), want: HoldArmed},
		{name: "false", maintenance: holdMaintenance("n", "false"), want: HoldReleased},
		{name: "0", maintenance: holdMaintenance("n", "0"), want: HoldReleased},
		{name: "no is not a boolean", maintenance: holdMaintenance("n", "no"), want: HoldError},
		{name: "deleting", maintenance: deletingMaintenance("n"), want: HoldDeleting},
		{name: "applied without a DPU", maintenance: appliedMaintenance("n"), want: HoldReleased},
		{name: "applied with the held DPU", maintenance: appliedMaintenance("n"), dpuCreated: &old, want: HoldReleased},
		{name: "applied within the slack", maintenance: appliedMaintenance("n"), dpuCreated: &withinSlack, want: HoldReleased},
		{name: "applied before the DPU existed", maintenance: appliedMaintenance("n"), dpuCreated: &created, want: HoldSkipped},
		{
			name: "applied wins over an armed annotation",
			maintenance: func() *provisioningv1alpha1.DPUNodeMaintenance {
				m := appliedMaintenance("n")
				m.Annotations[NodeEffectHoldAnnotation] = "true"
				return m
			}(),
			want: HoldReleased,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := HoldOf(test.maintenance, test.dpuCreated); got != test.want {
				t.Fatalf("HoldOf() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestHoldIndexMatchesTheExactName(t *testing.T) {
	hold := *holdMaintenance(testDPUNodeName, "true")
	customHold := *holdMaintenance(testDPUNodeName, "true")
	customHold.Name = testDPUNodeName + "-custom-action-hold"
	mismatch := *holdMaintenance("other-node", "true")
	mismatch.Name = HoldMaintenanceName(testDPUNodeName) // names a node its spec does not
	noSpec := *holdMaintenance("", "true")
	noSpec.Name = HoldMaintenanceName(testDPUNodeName)

	t.Run("custom action named hold is ignored", func(t *testing.T) {
		holds := holdIndex([]provisioningv1alpha1.DPUNodeMaintenance{customHold})
		if len(holds) != 0 {
			t.Fatalf("holdIndex() = %v, want no hold", holds)
		}
	})
	t.Run("the hold object wins next to a custom action", func(t *testing.T) {
		holds := holdIndex([]provisioningv1alpha1.DPUNodeMaintenance{hold, customHold})
		got := holds[refKey(SourceRef{Namespace: testDPFNamespace, Name: testDPUNodeName})]
		if got == nil || got.Name != hold.Name {
			t.Fatalf("holdIndex() = %v, want %s", holds, hold.Name)
		}
	})
	t.Run("name and spec must agree", func(t *testing.T) {
		if holds := holdIndex([]provisioningv1alpha1.DPUNodeMaintenance{mismatch, noSpec}); len(holds) != 0 {
			t.Fatalf("holdIndex() = %v, want no hold", holds)
		}
	})
}

// withDPU edits the fixture's DPU object.
func withDPU(objs []client.Object, edit func(*provisioningv1alpha1.DPU)) []client.Object {
	for _, obj := range objs {
		if dpu, ok := obj.(*provisioningv1alpha1.DPU); ok {
			edit(dpu)
		}
	}
	return objs
}

func TestProjectEveryHoldState(t *testing.T) {
	observed := time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		name        string
		maintenance *provisioningv1alpha1.DPUNodeMaintenance
		dpuCreated  time.Time
		wantStatus  metav1.ConditionStatus
		wantReason  string
		wantText    string
	}{
		{"no object", nil, testOldDPU, metav1.ConditionFalse, operatorv1alpha1.DPUHostMappingReasonNoHold, ""},
		{"pending", holdMaintenance(testDPUNodeName, ""), testOldDPU, metav1.ConditionFalse,
			operatorv1alpha1.DPUHostMappingReasonHoldPending, "would bypass the hold"},
		{"armed", holdMaintenance(testDPUNodeName, "true"), testOldDPU, metav1.ConditionTrue,
			operatorv1alpha1.DPUHostMappingReasonNodeEffectHold, "Confirm that node " + testNodeName + " in cluster " + testClusterName + " is drained"},
		{"released", holdMaintenance(testDPUNodeName, "false"), testOldDPU, metav1.ConditionFalse,
			operatorv1alpha1.DPUHostMappingReasonHoldReleased, "Keep the node cordoned"},
		{"deleting", deletingMaintenance(testDPUNodeName), testOldDPU, metav1.ConditionFalse,
			operatorv1alpha1.DPUHostMappingReasonHoldDeleting, "DPUNodeMaintenanceDeleting"},
		// A malformed hold is not a confirmed pause.
		{"error", holdMaintenance(testDPUNodeName, "no"), testOldDPU, metav1.ConditionUnknown,
			operatorv1alpha1.DPUHostMappingReasonHoldError, `value "no"`},
		{"applied with the held DPU", appliedMaintenance(testDPUNodeName), testOldDPU, metav1.ConditionFalse,
			operatorv1alpha1.DPUHostMappingReasonHoldReleased, "Keep the node cordoned"},
		{"applied before the DPU existed", appliedMaintenance(testDPUNodeName), testNewDPU, metav1.ConditionFalse,
			operatorv1alpha1.DPUHostMappingReasonHoldSkipped, "This DPU is not held"},
	} {
		t.Run(test.name, func(t *testing.T) {
			objs := withDPU(fixtureObjects(defaultFixture()), func(dpu *provisioningv1alpha1.DPU) {
				dpu.CreationTimestamp = metav1.NewTime(test.dpuCreated)
			})
			if test.maintenance != nil {
				objs = append(objs, test.maintenance)
			}
			r, c := newReconciler(t, objs...)
			r.Now = func() time.Time { return observed }
			reconcileProjection(t, r)

			obj := findProjection(t, c, testDeviceName)
			drain := condition(t, obj, operatorv1alpha1.DPUHostMappingConditionProvisioningOnHold)
			if drain.Status != test.wantStatus || drain.Reason != test.wantReason {
				t.Fatalf("ProvisioningOnHold = %s/%s, want %s/%s", drain.Status, drain.Reason, test.wantStatus, test.wantReason)
			}
			if !strings.Contains(drain.Message, test.wantText) {
				t.Fatalf("message = %q, want it to contain %q", drain.Message, test.wantText)
			}
			if (test.maintenance != nil) != (obj.Status.HoldRef != nil) {
				t.Fatalf("HoldRef = %#v, want it set exactly when the object exists", obj.Status.HoldRef)
			}
			if test.maintenance != nil && (obj.Status.HoldRef.Name != test.maintenance.Name ||
				obj.Status.HoldRef.Namespace != test.maintenance.Namespace ||
				obj.Status.HoldRef.Kind != provisioningv1alpha1.DPUNodeMaintenanceKind) {
				t.Fatalf("HoldRef = %#v, want %s/%s", obj.Status.HoldRef, test.maintenance.Namespace, test.maintenance.Name)
			}
			if !drain.LastTransitionTime.Time.Equal(observed) {
				t.Fatalf("ProvisioningOnHold time = %s, want the observed %s", drain.LastTransitionTime.UTC(), observed)
			}
			// An unchanged hold keeps the first time.
			r.Now = func() time.Time { return observed.Add(time.Hour) }
			reconcileProjection(t, r)
			again := condition(t, findProjection(t, c, testDeviceName), operatorv1alpha1.DPUHostMappingConditionProvisioningOnHold)
			if !again.LastTransitionTime.Time.Equal(observed) {
				t.Fatalf("ProvisioningOnHold time moved to %s", again.LastTransitionTime.UTC())
			}
		})
	}
}

func TestDrainGuidanceFollowsTheMappingReason(t *testing.T) {
	holdRef := &SourceRef{Namespace: testDPFNamespace, Name: HoldMaintenanceName(testDPUNodeName)}
	release := NodeEffectHoldAnnotation + "=false on DPUNodeMaintenance " + testDPFNamespace + "/" + holdRef.Name
	for _, test := range []struct {
		name    string
		entry   HostMapEntry
		want    []string
		notWant string
	}{
		{
			name:  "synced names the node",
			entry: HostMapEntry{Reason: ReasonSynced, Cluster: "tenant", Node: "worker-1"},
			want:  []string{"Confirm that node worker-1 in cluster tenant is drained", release},
		},
		{
			name:    "agent unbound does not imply an unused server",
			entry:   HostMapEntry{Reason: ReasonAgentUnbound},
			want:    []string{"No tenant Node was identified", "resolve the mapping", "independently identify and drain", "confirm the server is unused", release},
			notWant: "nothing to drain",
		},
		{
			name:    "unmapped does not imply an unbound host",
			entry:   HostMapEntry{Reason: ReasonUnmapped},
			want:    []string{"No tenant Node was identified", "resolve the mapping", "independently identify and drain", "confirm the server is unused", release},
			notWant: "not bound to a tenant cluster",
		},
		{
			name:    "invalid may run a node of a known cluster",
			entry:   HostMapEntry{Reason: ReasonInvalid, Cluster: "tenant", Node: "stale-node-7"},
			want:    []string{"A tenant Node may run on this host (cluster tenant)", "out of band", release},
			notWant: "stale-node-7",
		},
		{
			name:    "agent missing",
			entry:   HostMapEntry{Reason: ReasonAgentMissing},
			want:    []string{"A tenant Node may run on this host;", "out of band"},
			notWant: "nothing to drain",
		},
		{
			name:    "node joining",
			entry:   HostMapEntry{Reason: ReasonNodeJoining, Cluster: "tenant"},
			want:    []string{"(cluster tenant)", "out of band"},
			notWant: "Confirm that node",
		},
		{
			name:    "ambiguous stops on the conflict",
			entry:   HostMapEntry{Reason: ReasonAmbiguous},
			want:    []string{"Resolve the conflict", "drain that Node out of band", release},
			notWant: "nothing to drain",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			entry := test.entry
			entry.HoldRef = holdRef
			got := drainGuidance(&entry)
			for _, want := range test.want {
				if !strings.Contains(got, want) {
					t.Fatalf("drainGuidance() = %q, want it to contain %q", got, want)
				}
			}
			if test.notWant != "" && strings.Contains(got, test.notWant) {
				t.Fatalf("drainGuidance() = %q, must not contain %q", got, test.notWant)
			}
		})
	}
}

func TestProjectNodeRowForAHoldWithoutADevice(t *testing.T) {
	for _, test := range []struct {
		name        string
		maintenance *provisioningv1alpha1.DPUNodeMaintenance
		wantRow     bool
		wantReason  string
	}{
		{"armed", holdMaintenance(testDPUNodeName, "true"), true, operatorv1alpha1.DPUHostMappingReasonNodeEffectHold},
		{"deleting", deletingMaintenance(testDPUNodeName), true, operatorv1alpha1.DPUHostMappingReasonHoldDeleting},
		{"error", holdMaintenance(testDPUNodeName, "maybe"), true, operatorv1alpha1.DPUHostMappingReasonHoldError},
		{"pending", holdMaintenance(testDPUNodeName, ""), false, ""},
		{"released", holdMaintenance(testDPUNodeName, "false"), false, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := defaultFixture()
			fixture.omitDevice = true
			fixture.live = false
			r, c := newReconciler(t, append(fixtureObjects(fixture), test.maintenance)...)
			reconcileProjection(t, r)

			obj := findProjection(t, c, testNodeRowName)
			if !test.wantRow {
				if obj != nil {
					t.Fatalf("row %s exists for a %s hold with no device", testNodeRowName, test.name)
				}
				return
			}
			if obj == nil {
				t.Fatalf("projections = %#v, want the node row", managedProjections(t, c))
			}
			drain := condition(t, obj, operatorv1alpha1.DPUHostMappingConditionProvisioningOnHold)
			if drain.Reason != test.wantReason {
				t.Fatalf("ProvisioningOnHold reason = %s, want %s", drain.Reason, test.wantReason)
			}
			if obj.Status.HoldRef == nil || obj.Status.HoldRef.Name != test.maintenance.Name {
				t.Fatalf("HoldRef = %#v, want %s", obj.Status.HoldRef, test.maintenance.Name)
			}
		})
	}
}

func setOutdated(objs []client.Object, reason string, since time.Time) []client.Object {
	return withDPU(objs, func(dpu *provisioningv1alpha1.DPU) {
		dpu.Status.Outdated = &provisioningv1alpha1.DPUOutdated{
			TimeStamp: metav1.NewTime(since),
			Reason:    reason,
			Message:   "DPU template has changed.",
		}
	})
}

func TestProjectReprovisionPendingKeepsItsTimeWhenDPFChangesTheReason(t *testing.T) {
	first := time.Date(2026, 12, 3, 8, 0, 0, 0, time.UTC)
	objs := setOutdated(fixtureObjects(defaultFixture()), provisioningv1alpha1.DPUOutdatedReasonBFB, first)
	r, c := newReconciler(t, objs...)
	reconcileProjection(t, r)

	// DPF moves to another drift code and resets its own time.
	var dpu provisioningv1alpha1.DPU
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: testDPFNamespace, Name: testDPUName}, &dpu); err != nil {
		t.Fatal(err)
	}
	dpu.Status.Outdated.Reason = provisioningv1alpha1.DPUOutdatedReasonDPUFlavor
	dpu.Status.Outdated.TimeStamp = metav1.NewTime(first.Add(48 * time.Hour))
	if err := c.Update(context.Background(), &dpu); err != nil {
		t.Fatal(err)
	}
	reconcileProjection(t, r)

	reprovision := condition(t, findProjection(t, c, testDeviceName), operatorv1alpha1.DPUHostMappingConditionReprovisionPending)
	if reprovision.Reason != operatorv1alpha1.DPUHostMappingReasonOutdatedDPUFlavor {
		t.Fatalf("reason = %s, want the new drift code", reprovision.Reason)
	}
	if !reprovision.LastTransitionTime.Time.Equal(first) {
		t.Fatalf("lastTransitionTime = %s, want the first drift %s", reprovision.LastTransitionTime.UTC(), first)
	}
}

func TestProjectReprovisionPendingReasons(t *testing.T) {
	for _, test := range []struct{ dpf, want string }{
		{provisioningv1alpha1.DPUOutdatedReasonBFB, operatorv1alpha1.DPUHostMappingReasonOutdatedBFB},
		{provisioningv1alpha1.DPUOutdatedReasonDPUFlavor, operatorv1alpha1.DPUHostMappingReasonOutdatedDPUFlavor},
		{provisioningv1alpha1.DPUOutdatedReasonSecureBoot, operatorv1alpha1.DPUHostMappingReasonOutdatedSecureBoot},
		{provisioningv1alpha1.DPUOutdatedReasonBlueFieldSoftware, operatorv1alpha1.DPUHostMappingReasonOutdatedBlueFieldSoftware},
		{"", operatorv1alpha1.DPUHostMappingReasonOutdated},
		{"Something New", operatorv1alpha1.DPUHostMappingReasonOutdated},
	} {
		t.Run(test.want+"/"+test.dpf, func(t *testing.T) {
			r, c := newReconciler(t, setOutdated(fixtureObjects(defaultFixture()), test.dpf, testOldDPU)...)
			reconcileProjection(t, r)
			if got := condition(t, findProjection(t, c, testDeviceName), operatorv1alpha1.DPUHostMappingConditionReprovisionPending).Reason; got != test.want {
				t.Fatalf("reason = %q, want %q", got, test.want)
			}
		})
	}
}

func TestProjectReprovisionPendingWarnsOfAnAppliedHold(t *testing.T) {
	appliedWith := func(requestors ...string) *provisioningv1alpha1.DPUNodeMaintenance {
		maintenance := appliedMaintenance(testDPUNodeName)
		maintenance.Spec.Requestor = requestors
		return maintenance
	}
	for _, test := range []struct {
		name        string
		maintenance *provisioningv1alpha1.DPUNodeMaintenance
		warn        bool
	}{
		// Another requestor keeps the object alive after this DPU is deleted,
		// so the replacement would join an applied object and skip the hold.
		{"applied hold with another requestor",
			appliedWith(testDPUName, "dpf-operator-system_dpudeployment_hbn"), true},
		// This DPU is the only requestor: deleting it removes the object, and
		// the replacement gets a fresh hold.
		{"applied hold held only by this DPU", appliedWith(testDPUName), false},
		{"armed hold", holdMaintenance(testDPUNodeName, "true"), false},
		{"no hold", nil, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			objs := setOutdated(fixtureObjects(defaultFixture()), provisioningv1alpha1.DPUOutdatedReasonBFB, testOldDPU)
			objs = withDPU(objs, func(dpu *provisioningv1alpha1.DPU) { dpu.CreationTimestamp = metav1.NewTime(testOldDPU) })
			if test.maintenance != nil {
				objs = append(objs, test.maintenance)
			}
			r, c := newReconciler(t, objs...)
			reconcileProjection(t, r)

			message := condition(t, findProjection(t, c, testDeviceName), operatorv1alpha1.DPUHostMappingConditionReprovisionPending).Message
			if got := strings.Contains(message, "lets its replacement skip the hold"); got != test.warn {
				t.Fatalf("message = %q, want warning %v", message, test.warn)
			}
			if !strings.HasPrefix(message, "DPU template has changed.") {
				t.Fatalf("message = %q, want DPF's drift message first", message)
			}
		})
	}
}

func TestProjectMergesLabels(t *testing.T) {
	r, c := newReconciler(t, fixtureObjects(defaultFixture())...)
	reconcileProjection(t, r)
	obj := findProjection(t, c, testDeviceName)
	obj.Labels["argocd.argoproj.io/instance"] = "dpf"
	obj.Labels[clusterLabel] = "someone-else"
	if err := c.Update(context.Background(), obj); err != nil {
		t.Fatal(err)
	}
	reconcileProjection(t, r)

	obj = findProjection(t, c, testDeviceName)
	if obj.Labels["argocd.argoproj.io/instance"] != "dpf" {
		t.Fatalf("labels = %#v, want the foreign label kept", obj.Labels)
	}
	if obj.Labels[clusterLabel] != testClusterName || obj.Labels[dpuNodeLabel] != testDPUNodeName {
		t.Fatalf("labels = %#v, want the operator's own labels repaired", obj.Labels)
	}
}

func TestMergeLabels(t *testing.T) {
	got := mergeLabels(
		map[string]string{clusterLabel: "old", dpuNodeLabel: "gone", "team": "infra"},
		map[string]string{clusterLabel: "new"},
	)
	want := map[string]string{clusterLabel: "new", "team": "infra"}
	if len(got) != len(want) || got[clusterLabel] != "new" || got["team"] != "infra" {
		t.Fatalf("mergeLabels() = %#v, want %#v", got, want)
	}
	if _, ok := got[dpuNodeLabel]; ok {
		t.Fatalf("mergeLabels() kept the owned label the row no longer wants: %#v", got)
	}
}

func TestProjectIsIdempotentWithDPFTimes(t *testing.T) {
	// The row carries DPF's reboot request time and drift time, plus an armed
	// hold; a later run with a moved clock must not rewrite it.
	clock := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	objs := setOutdated(fixtureObjects(defaultFixture()), provisioningv1alpha1.DPUOutdatedReasonBFB,
		time.Date(2026, 12, 3, 8, 0, 0, 0, time.UTC))
	objs = withDPU(objs, func(dpu *provisioningv1alpha1.DPU) { dpu.CreationTimestamp = metav1.NewTime(testOldDPU) })
	r, c := newReconciler(t, append(objs, holdMaintenance(testDPUNodeName, "true"))...)
	r.Now = func() time.Time { return clock }
	reconcileProjection(t, r)
	before := findProjection(t, c, testDeviceName)

	clock = clock.Add(time.Hour)
	reconcileProjection(t, r)
	after := findProjection(t, c, testDeviceName)
	if before.ResourceVersion != after.ResourceVersion {
		t.Fatalf("second reconcile rewrote the object (%s -> %s)", before.ResourceVersion, after.ResourceVersion)
	}
	if reboot := condition(t, after, operatorv1alpha1.DPUHostMappingConditionRebootRequired); !reboot.LastTransitionTime.Time.Equal(mustParse(t, testFixtureSince)) {
		t.Fatalf("RebootRequired time = %s, want DPF's request time", reboot.LastTransitionTime.UTC())
	}
}

// A malformed hold is a diagnosis, not a confirmed pause: the message tells a
// person to restore the hold and never to release it from that state.
func TestHoldErrorMessageDoesNotGuideARelease(t *testing.T) {
	for _, reason := range []string{ReasonSynced, ReasonUnmapped, ReasonAmbiguous, ReasonInvalid} {
		t.Run(reason, func(t *testing.T) {
			entry := HostMapEntry{
				Reason: reason, Cluster: "tenant", Node: "worker-1",
				Hold: HoldError, HoldValue: "maybe",
				HoldRef: &SourceRef{Namespace: testDPFNamespace, Name: HoldMaintenanceName(testDPUNodeName)},
			}
			message := holdCondition(&entry, 1).Message
			for _, want := range []string{`value "maybe"`, NodeEffectHoldAnnotation + "=true", "NodeEffectHold"} {
				if !strings.Contains(message, want) {
					t.Fatalf("message = %q, want it to contain %q", message, want)
				}
			}
			for _, notWant := range []string{"=false", "release the hold", "to false"} {
				if strings.Contains(message, notWant) {
					t.Fatalf("message = %q, must not contain %q", message, notWant)
				}
			}
		})
	}
}

// A temporary DPUNode row must resolve the DPU of the node's listed device.
// Without it, a DPU created after the node effect was applied reads as
// HoldReleased (or the row is omitted) instead of HoldSkipped, and the row
// loses the DPU phase, reboot failure and reprovision state.
func TestProjectNodeRowCarriesDPUSkipAndState(t *testing.T) {
	newDPU := func() *provisioningv1alpha1.DPU {
		return &provisioningv1alpha1.DPU{
			ObjectMeta: metav1.ObjectMeta{
				Name:              testDPUName,
				Namespace:         testDPFNamespace,
				UID:               types.UID("dpu-uid"),
				CreationTimestamp: metav1.NewTime(testNewDPU),
			},
			Spec: provisioningv1alpha1.DPUSpec{
				DPUNodeName:   testDPUNodeName,
				DPUDeviceName: testDeviceName,
				SerialNumber:  testSerial,
			},
			Status: provisioningv1alpha1.DPUStatus{
				Phase:        provisioningv1alpha1.DPUReady,
				RebootStatus: &provisioningv1alpha1.RebootStatus{Phase: provisioningv1alpha1.RebootStatusFailed, Reason: "RebootScriptFailed"},
				Outdated: &provisioningv1alpha1.DPUOutdated{
					Reason:    provisioningv1alpha1.DPUOutdatedReasonBFB,
					Message:   "DPU template has changed.",
					TimeStamp: metav1.NewTime(testApplied),
				},
			},
		}
	}
	for _, test := range []struct {
		name   string
		addDPU bool
		setup  func(*hostFixture) []client.Object
	}{
		{
			name:   "device object is missing",
			addDPU: true,
			setup: func(f *hostFixture) []client.Object {
				f.omitDevice = true
				return nil
			},
		},
		{
			name: "device is listed by two DPUNodes",
			setup: func(f *hostFixture) []client.Object {
				return []client.Object{secondNodeListing()}
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := defaultFixture()
			fixture.live = false
			extra := test.setup(&fixture)
			objs := fixtureObjects(fixture)
			if test.addDPU {
				objs = append(objs, newDPU())
			} else {
				want := newDPU()
				objs = withDPU(objs, func(dpu *provisioningv1alpha1.DPU) {
					dpu.CreationTimestamp = want.CreationTimestamp
					dpu.Status = want.Status
				})
			}
			objs = append(objs, appliedMaintenance(testDPUNodeName))
			objs = append(objs, extra...)
			r, c := newReconciler(t, objs...)
			reconcileProjection(t, r)

			obj := findProjection(t, c, testNodeRowName)
			if obj == nil {
				t.Fatalf("projections = %#v, want the temporary row", managedProjections(t, c))
			}
			if obj.Status.DPUName != testDPUName || obj.Status.DPUPhase != string(provisioningv1alpha1.DPUReady) {
				t.Fatalf("status = %#v, want the DPU name and phase", obj.Status)
			}
			if hold := condition(t, obj, operatorv1alpha1.DPUHostMappingConditionProvisioningOnHold); hold.Reason != operatorv1alpha1.DPUHostMappingReasonHoldSkipped {
				t.Fatalf("ProvisioningOnHold = %s/%s, want False/%s", hold.Status, hold.Reason, operatorv1alpha1.DPUHostMappingReasonHoldSkipped)
			}
			if reboot := condition(t, obj, operatorv1alpha1.DPUHostMappingConditionRebootFailed); reboot.Status != metav1.ConditionTrue || reboot.Reason != "RebootScriptFailed" {
				t.Fatalf("RebootFailed = %s/%s, want True/RebootScriptFailed", reboot.Status, reboot.Reason)
			}
			if reprovision := condition(t, obj, operatorv1alpha1.DPUHostMappingConditionReprovisionPending); reprovision.Status != metav1.ConditionTrue {
				t.Fatalf("ReprovisionPending = %s, want True", reprovision.Status)
			}
			if test.name == "device is listed by two DPUNodes" {
				other := findProjection(t, c, nodeRowName(secondDPUNodeName))
				if other == nil {
					t.Fatalf("projections = %#v, want the second node's temporary row", managedProjections(t, c))
				}
				if other.Status.DPUName != "" || other.Status.DPUPhase != "" {
					t.Fatalf("status = %#v, want no DPU state from the other DPUNode", other.Status)
				}
				if reboot := condition(t, other, operatorv1alpha1.DPUHostMappingConditionRebootFailed); reboot.Status != metav1.ConditionFalse {
					t.Fatalf("RebootFailed = %s/%s, want False", reboot.Status, reboot.Reason)
				}
				if reprovision := condition(t, other, operatorv1alpha1.DPUHostMappingConditionReprovisionPending); reprovision.Status != metav1.ConditionFalse {
					t.Fatalf("ReprovisionPending = %s, want False", reprovision.Status)
				}
			}
		})
	}
}

func TestProjectHoldErrorMessageIsBounded(t *testing.T) {
	long := strings.Repeat("x", 40000)
	objs := append(fixtureObjects(defaultFixture()), holdMaintenance(testDPUNodeName, long))
	r, c := newReconciler(t, objs...)
	reconcileProjection(t, r)

	obj := findProjection(t, c, testDeviceName)
	hold := condition(t, obj, operatorv1alpha1.DPUHostMappingConditionProvisioningOnHold)
	if len(hold.Message) > 32768 {
		t.Fatalf("message is %d bytes, want at most the CRD limit of 32768", len(hold.Message))
	}
	if !strings.Contains(hold.Message, "truncated") {
		t.Fatalf("message = %q, want the raw value truncated", hold.Message)
	}
}

// Two DPUs can reference one device while belonging to different DPUNodes.
// The globally newer DPU must not hide the other node's DPU from its
// temporary row: each row resolves its own DPU.
func TestProjectNodeRowsKeepTheirOwnDPU(t *testing.T) {
	fixture := defaultFixture()
	fixture.live = false
	objs := fixtureObjects(fixture)
	objs = withDPU(objs, func(dpu *provisioningv1alpha1.DPU) {
		dpu.CreationTimestamp = metav1.NewTime(testNewDPU)
		dpu.Status.Phase = provisioningv1alpha1.DPUReady
	})
	otherDPU := &provisioningv1alpha1.DPU{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "dpu-node-worker-2-mt2536600emj",
			Namespace:         testDPFNamespace,
			UID:               types.UID("dpu-uid-2"),
			CreationTimestamp: metav1.NewTime(testNewDPU.Add(2 * time.Hour)),
		},
		Spec: provisioningv1alpha1.DPUSpec{
			DPUNodeName:   secondDPUNodeName,
			DPUDeviceName: testDeviceName,
			SerialNumber:  testSerial,
		},
		Status: provisioningv1alpha1.DPUStatus{Phase: provisioningv1alpha1.DPUPhase("OtherPhase")},
	}
	objs = append(objs, otherDPU, secondNodeListing(), appliedMaintenance(testDPUNodeName))
	r, c := newReconciler(t, objs...)
	reconcileProjection(t, r)

	owner := findProjection(t, c, testNodeRowName)
	if owner == nil {
		t.Fatalf("projections = %#v, want the owning node's temporary row", managedProjections(t, c))
	}
	if owner.Status.DPUName != testDPUName || owner.Status.DPUPhase != string(provisioningv1alpha1.DPUReady) {
		t.Fatalf("owner status = %#v, want its own DPU", owner.Status)
	}
	if hold := condition(t, owner, operatorv1alpha1.DPUHostMappingConditionProvisioningOnHold); hold.Reason != operatorv1alpha1.DPUHostMappingReasonHoldSkipped {
		t.Fatalf("owner hold = %s/%s, want HoldSkipped", hold.Status, hold.Reason)
	}

	other := findProjection(t, c, nodeRowName(secondDPUNodeName))
	if other == nil {
		t.Fatalf("projections = %#v, want the second node's temporary row", managedProjections(t, c))
	}
	if other.Status.DPUName != otherDPU.Name || other.Status.DPUPhase != "OtherPhase" {
		t.Fatalf("other status = %#v, want its own DPU", other.Status)
	}
}

// A node can list one device with a card row and another whose DPUDevice is
// missing. The card row covers the node's signals, but the missing device's
// DPU state must still get a temporary row.
func TestProjectNodeWithMissingSecondDeviceShowsItsDPUState(t *testing.T) {
	fixture := defaultFixture()
	fixture.live = false
	objs := fixtureObjects(fixture)
	for _, obj := range objs {
		if node, ok := obj.(*provisioningv1alpha1.DPUNode); ok && node.Name == testDPUNodeName {
			node.Spec.DPUs = append(node.Spec.DPUs, provisioningv1alpha1.DPURef{Name: "missing-device"})
		}
	}
	objs = withDPU(objs, func(dpu *provisioningv1alpha1.DPU) {
		dpu.CreationTimestamp = metav1.NewTime(testOldDPU)
	})
	objs = append(objs,
		&provisioningv1alpha1.DPU{
			ObjectMeta: metav1.ObjectMeta{
				Name:              "dpu-missing",
				Namespace:         testDPFNamespace,
				UID:               types.UID("dpu-missing-uid"),
				CreationTimestamp: metav1.NewTime(testNewDPU),
			},
			Spec: provisioningv1alpha1.DPUSpec{
				DPUNodeName:   testDPUNodeName,
				DPUDeviceName: "missing-device",
			},
			Status: provisioningv1alpha1.DPUStatus{
				Phase:        provisioningv1alpha1.DPUError,
				RebootStatus: &provisioningv1alpha1.RebootStatus{Phase: provisioningv1alpha1.RebootStatusFailed, Reason: "RebootScriptFailed"},
				Outdated: &provisioningv1alpha1.DPUOutdated{
					Reason:    provisioningv1alpha1.DPUOutdatedReasonBFB,
					Message:   "DPU template has changed.",
					TimeStamp: metav1.NewTime(testApplied),
				},
			},
		},
		appliedMaintenance(testDPUNodeName),
	)
	r, c := newReconciler(t, objs...)
	reconcileProjection(t, r)

	card := findProjection(t, c, testDeviceName)
	if card == nil {
		t.Fatalf("projections = %#v, want the existing device's card row", managedProjections(t, c))
	}
	if hold := condition(t, card, operatorv1alpha1.DPUHostMappingConditionProvisioningOnHold); hold.Reason != operatorv1alpha1.DPUHostMappingReasonHoldReleased {
		t.Fatalf("card hold = %s/%s, want HoldReleased", hold.Status, hold.Reason)
	}

	row := findProjection(t, c, testNodeRowName)
	if row == nil {
		t.Fatalf("projections = %#v, want a temporary row for the missing device's DPU", managedProjections(t, c))
	}
	if row.Status.DPUName != "dpu-missing" || row.Status.DPUPhase != string(provisioningv1alpha1.DPUError) {
		t.Fatalf("status = %#v, want the missing device's DPU", row.Status)
	}
	if hold := condition(t, row, operatorv1alpha1.DPUHostMappingConditionProvisioningOnHold); hold.Reason != operatorv1alpha1.DPUHostMappingReasonHoldSkipped {
		t.Fatalf("hold = %s/%s, want HoldSkipped", hold.Status, hold.Reason)
	}
	if reboot := condition(t, row, operatorv1alpha1.DPUHostMappingConditionRebootFailed); reboot.Status != metav1.ConditionTrue {
		t.Fatalf("RebootFailed = %s, want True", reboot.Status)
	}
	if reprovision := condition(t, row, operatorv1alpha1.DPUHostMappingConditionReprovisionPending); reprovision.Status != metav1.ConditionTrue {
		t.Fatalf("ReprovisionPending = %s, want True", reprovision.Status)
	}
}

// A second device shared with another DPUNode has no card row that represents
// this node, so its DPU state must also get a temporary row.
func TestProjectNodeWithSharedSecondDeviceShowsItsDPUState(t *testing.T) {
	fixture := defaultFixture()
	fixture.live = false
	objs := fixtureObjects(fixture)
	for _, obj := range objs {
		if node, ok := obj.(*provisioningv1alpha1.DPUNode); ok && node.Name == testDPUNodeName {
			node.Spec.DPUs = append(node.Spec.DPUs, provisioningv1alpha1.DPURef{Name: "shared-device"})
		}
	}
	objs = withDPU(objs, func(dpu *provisioningv1alpha1.DPU) {
		dpu.CreationTimestamp = metav1.NewTime(testOldDPU)
	})
	second := secondNodeListing()
	second.Spec.DPUs = []provisioningv1alpha1.DPURef{{Name: "shared-device"}}
	objs = append(objs,
		testDevice("shared-device", fixture),
		second,
		&provisioningv1alpha1.DPU{
			ObjectMeta: metav1.ObjectMeta{
				Name:              "dpu-shared-1",
				Namespace:         testDPFNamespace,
				UID:               types.UID("dpu-shared-1-uid"),
				CreationTimestamp: metav1.NewTime(testNewDPU),
			},
			Spec: provisioningv1alpha1.DPUSpec{
				DPUNodeName:   testDPUNodeName,
				DPUDeviceName: "shared-device",
			},
			Status: provisioningv1alpha1.DPUStatus{Phase: provisioningv1alpha1.DPUPhase("SharedOne")},
		},
		&provisioningv1alpha1.DPU{
			ObjectMeta: metav1.ObjectMeta{
				Name:              "dpu-shared-2",
				Namespace:         testDPFNamespace,
				UID:               types.UID("dpu-shared-2-uid"),
				CreationTimestamp: metav1.NewTime(testNewDPU.Add(time.Hour)),
			},
			Spec: provisioningv1alpha1.DPUSpec{
				DPUNodeName:   secondDPUNodeName,
				DPUDeviceName: "shared-device",
			},
			Status: provisioningv1alpha1.DPUStatus{Phase: provisioningv1alpha1.DPUPhase("SharedTwo")},
		},
		appliedMaintenance(testDPUNodeName),
	)
	r, c := newReconciler(t, objs...)
	reconcileProjection(t, r)

	owner := findProjection(t, c, testNodeRowName)
	if owner == nil || owner.Status.DPUName != "dpu-shared-1" || owner.Status.DPUPhase != "SharedOne" {
		t.Fatalf("owner row = %#v, want its own shared DPU", owner)
	}
	if hold := condition(t, owner, operatorv1alpha1.DPUHostMappingConditionProvisioningOnHold); hold.Reason != operatorv1alpha1.DPUHostMappingReasonHoldSkipped {
		t.Fatalf("owner hold = %s/%s, want HoldSkipped", hold.Status, hold.Reason)
	}
	other := findProjection(t, c, nodeRowName(secondDPUNodeName))
	if other == nil || other.Status.DPUName != "dpu-shared-2" || other.Status.DPUPhase != "SharedTwo" {
		t.Fatalf("other row = %#v, want the second node's DPU", other)
	}
}

// When more than one DPU is unrepresented, the temporary row must show the
// most severe state rather than an arbitrary one.
func TestProjectNodeRowPicksMostSevereUnrepresentedDPU(t *testing.T) {
	fixture := defaultFixture()
	fixture.live = false
	objs := fixtureObjects(fixture)
	for _, obj := range objs {
		if node, ok := obj.(*provisioningv1alpha1.DPUNode); ok && node.Name == testDPUNodeName {
			node.Spec.DPUs = append(node.Spec.DPUs,
				provisioningv1alpha1.DPURef{Name: "missing-reboot"},
				provisioningv1alpha1.DPURef{Name: "missing-skipped"})
		}
	}
	objs = withDPU(objs, func(dpu *provisioningv1alpha1.DPU) {
		dpu.CreationTimestamp = metav1.NewTime(testOldDPU)
	})
	objs = append(objs,
		&provisioningv1alpha1.DPU{
			ObjectMeta: metav1.ObjectMeta{
				Name:              "dpu-reboot",
				Namespace:         testDPFNamespace,
				UID:               types.UID("dpu-reboot-uid"),
				CreationTimestamp: metav1.NewTime(testOldDPU),
			},
			Spec: provisioningv1alpha1.DPUSpec{
				DPUNodeName:   testDPUNodeName,
				DPUDeviceName: "missing-reboot",
			},
			Status: provisioningv1alpha1.DPUStatus{
				Phase:        provisioningv1alpha1.DPUReady,
				RebootStatus: &provisioningv1alpha1.RebootStatus{Phase: provisioningv1alpha1.RebootStatusFailed, Reason: "RebootScriptFailed"},
			},
		},
		&provisioningv1alpha1.DPU{
			ObjectMeta: metav1.ObjectMeta{
				Name:              "dpu-skipped",
				Namespace:         testDPFNamespace,
				UID:               types.UID("dpu-skipped-uid"),
				CreationTimestamp: metav1.NewTime(testNewDPU),
			},
			Spec: provisioningv1alpha1.DPUSpec{
				DPUNodeName:   testDPUNodeName,
				DPUDeviceName: "missing-skipped",
			},
			Status: provisioningv1alpha1.DPUStatus{Phase: provisioningv1alpha1.DPUError},
		},
		appliedMaintenance(testDPUNodeName),
	)
	r, c := newReconciler(t, objs...)
	reconcileProjection(t, r)

	row := findProjection(t, c, testNodeRowName)
	if row == nil || row.Status.DPUName != "dpu-skipped" || row.Status.DPUPhase != string(provisioningv1alpha1.DPUError) {
		t.Fatalf("row = %#v, want the skipped DPU, the most severe state", row)
	}
	if hold := condition(t, row, operatorv1alpha1.DPUHostMappingConditionProvisioningOnHold); hold.Reason != operatorv1alpha1.DPUHostMappingReasonHoldSkipped {
		t.Fatalf("hold = %s/%s, want HoldSkipped", hold.Status, hold.Reason)
	}
}

const testNodeName = "e8-9e-49-91-b1-3e"

func testLiveNode(name, device, since string) provisioningv1alpha1.DPUNode {
	ts, err := time.Parse(time.RFC3339, since)
	if err != nil {
		panic(err)
	}
	return provisioningv1alpha1.DPUNode{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: "dpf-operator-system",
			UID:       types.UID("uid-" + name),
			Annotations: map[string]string{
				provisioningv1alpha1.DPUNodeExternalRebootRequiredAnnotation: "",
			},
		},
		Spec: provisioningv1alpha1.DPUNodeSpec{
			NodeRebootMethod: &provisioningv1alpha1.NodeRebootMethod{
				External: &provisioningv1alpha1.External{},
			},
			DPUs: []provisioningv1alpha1.DPURef{{Name: device}},
		},
		Status: provisioningv1alpha1.DPUNodeStatus{
			Conditions: []metav1.Condition{{
				Type:               string(provisioningv1alpha1.DPUNodeConditionRebootInProgress),
				Status:             metav1.ConditionTrue,
				Reason:             ReasonWaitForExternalReboot,
				LastTransitionTime: metav1.NewTime(ts),
			}},
		},
	}
}

func TestNormalizeSerial(t *testing.T) {
	if got := hostmapping.NormalizeSerial("  mt2536600emj "); got != testSerial {
		t.Fatalf("hostmapping.NormalizeSerial() = %q, want MT2536600EMJ", got)
	}
}

func TestIsLiveRequest(t *testing.T) {
	live := testLiveNode("dpu-node-worker-1", "mt2536600emj", "2026-12-02T10:00:00Z")
	// The annotation alone decides; the condition DPF sets with it is
	// descriptive and must not gate the signal.
	live.Status.Conditions = nil

	script := live.DeepCopy()
	script.Spec.NodeRebootMethod = &provisioningv1alpha1.NodeRebootMethod{
		Script: &provisioningv1alpha1.Script{Name: "custom-reboot-script"},
	}
	noAnnotation := live.DeepCopy()
	noAnnotation.Annotations = nil
	falseCondition := live.DeepCopy()
	falseCondition.Status.Conditions = []metav1.Condition{{
		Type:   string(provisioningv1alpha1.DPUNodeConditionRebootInProgress),
		Status: metav1.ConditionFalse,
		Reason: ReasonWaitForExternalReboot,
	}}
	deleting := live.DeepCopy()
	now := metav1.Now()
	deleting.DeletionTimestamp = &now

	tests := []struct {
		name string
		node *provisioningv1alpha1.DPUNode
		want bool
	}{
		{name: "nil", node: nil, want: false},
		{name: "annotation without a condition", node: &live, want: true},
		{name: "descriptive condition does not gate", node: falseCondition, want: true},
		{name: "script method", node: script, want: false},
		{name: "missing DPF annotation", node: noAnnotation, want: false},
		{name: "deleting", node: deleting, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := IsLiveRequest(tt.node); got != tt.want {
				t.Fatalf("IsLiveRequest() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestLiveSince(t *testing.T) {
	live := testLiveNode("dpu-node-worker-1", "mt2536600emj", "2026-12-02T10:00:00Z")
	if _, ok := liveSince(&live); !ok {
		t.Fatal("liveSince() = false for the DPF wait condition")
	}

	idle := live.DeepCopy()
	idle.Status.Conditions[0].Status = metav1.ConditionFalse
	if _, ok := liveSince(idle); ok {
		t.Fatal("liveSince() used the idle DPUNode condition")
	}

	wrongReason := live.DeepCopy()
	wrongReason.Status.Conditions[0].Reason = "DPUNodeRebootInProgress"
	if _, ok := liveSince(wrongReason); ok {
		t.Fatal("liveSince() used an unrelated condition reason")
	}
}

func mustParse(t *testing.T, value string) time.Time {
	t.Helper()
	ts, err := time.Parse(time.RFC3339, value)
	if err != nil {
		t.Fatal(err)
	}
	return ts
}
