package e2e

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	dpuprovisioningv1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	utilrand "k8s.io/apimachinery/pkg/util/rand"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	operatorv1alpha1 "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/api/v1alpha1"
)

var (
	errE2ELockLost     = errors.New("E2E hub lock lost")
	errE2ELeaseExpired = errors.New("E2E hub lease expired")
	e2eLockLost        atomic.Bool
	e2eLeaseExpired    atomic.Bool
	e2eLastRenew       atomic.Int64
	e2eCmdCtx          context.Context
	e2eCmdCancel       context.CancelFunc
	e2eWatchdogStop    chan struct{}
	e2eLeaseFilePath   string
)

func e2eLeaseFileFailed() {
	e2eLeaseExpired.Store(true)
	e2eLockLost.Store(true)
	e2eCancelCommands()
	panic("failed to write the E2E lease deadline")
}

// e2eWriteLeaseDeadline atomically replaces the lease file so the shell
// watchdog never observes an empty or partial deadline.
func e2eWriteLeaseDeadline(deadline time.Time) {
	if e2eLeaseFilePath == "" {
		file, err := os.CreateTemp("", "e2e-lease-*")
		if err != nil {
			e2eLeaseFileFailed()
			return
		}
		e2eLeaseFilePath = file.Name()
		_ = file.Close()
	}
	contents := []byte(strconv.FormatInt(deadline.Unix(), 10))
	tmp, err := os.CreateTemp(filepath.Dir(e2eLeaseFilePath), ".e2e-lease-*")
	if err != nil {
		e2eLeaseFileFailed()
		return
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(contents); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		e2eLeaseFileFailed()
		return
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		e2eLeaseFileFailed()
		return
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		e2eLeaseFileFailed()
		return
	}
	if err := os.Rename(tmpName, e2eLeaseFilePath); err != nil {
		_ = os.Remove(tmpName)
		e2eLeaseFileFailed()
		return
	}
}

func e2eRemoveLeaseFile() {
	if e2eLeaseFilePath == "" {
		return
	}
	_ = os.Remove(e2eLeaseFilePath)
	e2eLeaseFilePath = ""
}

func e2eResetCommandContext() {
	if e2eWatchdogStop != nil {
		close(e2eWatchdogStop)
	}
	e2eWatchdogStop = make(chan struct{})
	e2eCmdCtx, e2eCmdCancel = context.WithCancel(context.Background())
	go e2eWatchCommands(e2eWatchdogStop, e2eCmdCtx)
}

func e2eWatchCommands(stop <-chan struct{}, ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ctx.Done():
			return
		case <-ticker.C:
			if e2eLeaseExpired.Load() {
				return
			}
			last := e2eLastRenew.Load()
			if last == 0 || time.Since(time.Unix(0, last)) <= lceLockLease {
				continue
			}
			e2eLeaseExpired.Store(true)
			e2eLockLost.Store(true)
			e2eCancelCommands()
			return
		}
	}
}

func e2eStopCommandWatchdog() {
	if e2eWatchdogStop != nil {
		close(e2eWatchdogStop)
		e2eWatchdogStop = nil
	}
}

func e2eCommandContext() context.Context {
	if e2eCmdCtx == nil {
		return context.Background()
	}
	return e2eCmdCtx
}

func e2eCancelCommands() {
	if e2eCmdCancel != nil {
		e2eCmdCancel()
	}
}

const (
	lceStateConfigMap      = "e2e-cust-state"
	lceLockConfigMap       = "e2e-hub-lock"
	lceLockNamespace       = "kube-system"
	lceStateNamespaceKey   = "stateNamespace"
	lceLockAcquiredDataKey = "acquired"
	lceLockOwnerKey        = "owner"
	lceLockRenewKey        = "renewTime"
	lceLockLease           = 30 * time.Second
	lceLockHeartbeat       = 5 * time.Second
	lceLockClockSkewMargin = 60 * time.Second
)

type lceOriginalState struct {
	wasSet bool
	value  bool
}

func TestCustomerFlowCleanup(t *testing.T) {
	lceRequireCleanupOptIn(t)
	cfg := lceLoadConfig(t)
	rawClient := lceNewClient(t)
	lockUID, stateNamespace, lockOwner, stopHeartbeat := lceTakeOverLock(t, cfg, rawClient)
	defer stopHeartbeat()
	c := e2eGuardedClient(rawClient)
	restoreCfg := cfg
	restoreCfg.dpfNamespace = stateNamespace
	// Restore the feature flag first so a cleanup timeout cannot leave it changed.
	restored := lceRestoreState(t, restoreCfg, c, true, true)
	lceCleanupStale(t, restoreCfg, c, true, true)
	stopHeartbeat()
	if restored {
		lceReleaseLock(t, rawClient, lockUID, lockOwner, true)
	}
}

func lceReport(t *testing.T, fail bool) func(string, ...any) {
	t.Helper()
	if fail {
		return func(format string, args ...any) { t.Errorf(format, args...) }
	}
	return func(format string, args ...any) { t.Logf(format, args...) }
}

func e2eWriteContext(ctx context.Context) (context.Context, context.CancelFunc) {
	writeCtx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(e2eCommandContext(), cancel)
	return writeCtx, func() {
		stop()
		cancel()
	}
}

// e2eGuardedClient blocks writes after the hub lock is lost. Reads continue so
// diagnostics still work, but no fixture or feature-flag write can race a new
// lock owner.
func e2eGuardedClient(c client.WithWatch) client.WithWatch {
	blocked := func() error {
		if e2eLockLost.Load() || e2eLeaseExpired.Load() {
			return errE2ELockLost
		}
		if last := e2eLastRenew.Load(); last != 0 &&
			time.Since(time.Unix(0, last)) > lceLockLease {
			e2eLeaseExpired.Store(true)
			e2eCancelCommands()
			return errE2ELeaseExpired
		}
		return nil
	}
	return interceptor.NewClient(c, interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if err := blocked(); err != nil {
				return err
			}
			writeCtx, cancel := e2eWriteContext(ctx)
			defer cancel()
			return c.Create(writeCtx, obj, opts...)
		},
		Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			if err := blocked(); err != nil {
				return err
			}
			writeCtx, cancel := e2eWriteContext(ctx)
			defer cancel()
			return c.Delete(writeCtx, obj, opts...)
		},
		DeleteAllOf: func(
			ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteAllOfOption,
		) error {
			if err := blocked(); err != nil {
				return err
			}
			writeCtx, cancel := e2eWriteContext(ctx)
			defer cancel()
			return c.DeleteAllOf(writeCtx, obj, opts...)
		},
		Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
			if err := blocked(); err != nil {
				return err
			}
			writeCtx, cancel := e2eWriteContext(ctx)
			defer cancel()
			return c.Update(writeCtx, obj, opts...)
		},
		Patch: func(
			ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption,
		) error {
			if err := blocked(); err != nil {
				return err
			}
			writeCtx, cancel := e2eWriteContext(ctx)
			defer cancel()
			return c.Patch(writeCtx, obj, patch, opts...)
		},
		Apply: func(
			ctx context.Context, c client.WithWatch, obj runtime.ApplyConfiguration, opts ...client.ApplyOption,
		) error {
			if err := blocked(); err != nil {
				return err
			}
			writeCtx, cancel := e2eWriteContext(ctx)
			defer cancel()
			return c.Apply(writeCtx, obj, opts...)
		},
		SubResourceCreate: func(
			ctx context.Context, c client.Client, sub string, obj, subObj client.Object,
			opts ...client.SubResourceCreateOption,
		) error {
			if err := blocked(); err != nil {
				return err
			}
			writeCtx, cancel := e2eWriteContext(ctx)
			defer cancel()
			return c.SubResource(sub).Create(writeCtx, obj, subObj, opts...)
		},
		SubResourceUpdate: func(
			ctx context.Context, c client.Client, sub string, obj client.Object,
			opts ...client.SubResourceUpdateOption,
		) error {
			if err := blocked(); err != nil {
				return err
			}
			writeCtx, cancel := e2eWriteContext(ctx)
			defer cancel()
			return c.SubResource(sub).Update(writeCtx, obj, opts...)
		},
		SubResourcePatch: func(
			ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch,
			opts ...client.SubResourcePatchOption,
		) error {
			if err := blocked(); err != nil {
				return err
			}
			writeCtx, cancel := e2eWriteContext(ctx)
			defer cancel()
			return c.SubResource(sub).Patch(writeCtx, obj, patch, opts...)
		},
	})
}

// lceAcquireLock serializes E2E runs across the whole hub. The feature flag is
// cluster-scoped, so a per-DPF-namespace state ConfigMap is not enough. The
// lock lives in kube-system and records the DPF namespace holding the state
// snapshot.
func lceAcquireLock(t *testing.T, cfg lceConfig, c client.Client) (types.UID, string, func()) {
	t.Helper()
	e2eLockLost.Store(false)
	e2eLeaseExpired.Store(false)
	acquiredAt := time.Now().Truncate(time.Second)
	e2eLastRenew.Store(acquiredAt.UnixNano())
	e2eResetCommandContext()
	ctx := context.Background()
	owner := cfg.runID + "-" + utilrand.String(8)
	now := acquiredAt.UTC().Format(time.RFC3339)
	lock := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      lceLockConfigMap,
			Namespace: lceLockNamespace,
			Labels:    map[string]string{lceSuiteLabel: lceSuiteValue},
		},
		Data: map[string]string{
			lceRunLabel:            cfg.runID,
			lceStateNamespaceKey:   cfg.dpfNamespace,
			lceLockAcquiredDataKey: now,
			lceLockRenewKey:        now,
			lceLockOwnerKey:        owner,
		},
	}
	if err := c.Create(ctx, lock); err != nil {
		if !apierrors.IsAlreadyExists(err) {
			t.Fatalf("acquire live-run lock: %v", err)
		}
		existing := &corev1.ConfigMap{}
		if getErr := c.Get(ctx, types.NamespacedName{
			Name: lceLockConfigMap, Namespace: lceLockNamespace,
		}, existing); getErr != nil {
			t.Fatalf("get live-run lock: %v", getErr)
		}
		if existing.Labels[lceSuiteLabel] != lceSuiteValue {
			t.Fatalf("ConfigMap %s/%s exists and is not owned by this suite",
				lceLockNamespace, lceLockConfigMap)
		}
		t.Fatalf("another E2E run (%s) is active; run make test-e2e-live-cleanup after it finishes",
			existing.Data[lceRunLabel])
	}
	e2eWriteLeaseDeadline(acquiredAt.Add(lceLockLease))
	return lock.UID, owner, lceStartLockHeartbeat(c, lock.UID, owner)
}

// lceTakeOverLock atomically takes ownership of the hub lock for the explicit
// cleanup target. It only takes over a lock whose lease has expired, so an
// active run or another cleanup keeps ownership. It returns the lock UID, the
// DPF namespace holding the state snapshot, a unique ownership token, and a
// heartbeat stop function.
func lceTakeOverLock(t *testing.T, cfg lceConfig, c client.Client) (types.UID, string, string, func()) {
	t.Helper()
	e2eLockLost.Store(false)
	e2eLeaseExpired.Store(false)
	acquiredAt := time.Now().Truncate(time.Second)
	e2eLastRenew.Store(acquiredAt.UnixNano())
	e2eResetCommandContext()
	ctx := context.Background()
	owner := cfg.runID + "-" + utilrand.String(8)
	now := acquiredAt.UTC().Format(time.RFC3339)
	lock := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      lceLockConfigMap,
			Namespace: lceLockNamespace,
			Labels:    map[string]string{lceSuiteLabel: lceSuiteValue},
		},
		Data: map[string]string{
			lceRunLabel:            cfg.runID,
			lceStateNamespaceKey:   cfg.dpfNamespace,
			lceLockAcquiredDataKey: now,
			lceLockRenewKey:        now,
			lceLockOwnerKey:        owner,
		},
	}
	if err := c.Create(ctx, lock); err == nil {
		e2eWriteLeaseDeadline(acquiredAt.Add(lceLockLease))
		return lock.UID, cfg.dpfNamespace, owner, lceStartLockHeartbeat(c, lock.UID, owner)
	} else if !apierrors.IsAlreadyExists(err) {
		t.Fatalf("acquire cleanup lock: %v", err)
	}

	var uid types.UID
	stateNamespace := cfg.dpfNamespace
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		existing := &corev1.ConfigMap{}
		if err := c.Get(ctx, types.NamespacedName{
			Name: lceLockConfigMap, Namespace: lceLockNamespace,
		}, existing); err != nil {
			return err
		}
		if existing.Labels[lceSuiteLabel] != lceSuiteValue {
			t.Fatalf("ConfigMap %s/%s exists and is not owned by this suite",
				lceLockNamespace, lceLockConfigMap)
		}
		if !lceLockIsStale(existing) {
			t.Fatalf("another E2E run (%s) is active; run cleanup after it finishes",
				existing.Data[lceRunLabel])
		}
		uid = existing.UID
		if existing.Data[lceStateNamespaceKey] != "" {
			stateNamespace = existing.Data[lceStateNamespaceKey]
		}
		if existing.Data == nil {
			existing.Data = map[string]string{}
		}
		existing.Data[lceRunLabel] = cfg.runID
		existing.Data[lceStateNamespaceKey] = stateNamespace
		existing.Data[lceLockAcquiredDataKey] = now
		existing.Data[lceLockRenewKey] = now
		existing.Data[lceLockOwnerKey] = owner
		return c.Update(ctx, existing)
	})
	if err != nil {
		t.Fatalf("take over live-run lock: %v", err)
	}
	// Give the previous owner's heartbeat time to observe the ownership change
	// and stop its writes before cleanup starts.
	time.Sleep(lceLockHeartbeat)
	e2eWriteLeaseDeadline(acquiredAt.Add(lceLockLease))
	return uid, stateNamespace, owner, lceStartLockHeartbeat(c, uid, owner)
}

func lceLockIsStale(lock *corev1.ConfigMap) bool {
	for _, key := range []string{lceLockRenewKey, lceLockAcquiredDataKey} {
		raw := lock.Data[key]
		if raw == "" {
			continue
		}
		stamp, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			continue
		}
		return time.Since(stamp) >= lceLockLease+lceLockClockSkewMargin
	}
	return true
}

// lceStartLockHeartbeat renews the lease until the returned stop function is
// called or the lock changes ownership.
func lceStartLockHeartbeat(c client.Client, uid types.UID, owner string) func() {
	stop := make(chan struct{})
	var once sync.Once
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(lceLockHeartbeat)
		defer ticker.Stop()
		lastOK := time.Unix(0, e2eLastRenew.Load())
		if lastOK.IsZero() {
			lastOK = time.Now()
		}
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				attempt := time.Now().Truncate(time.Second)
				deadline := lastOK.Add(lceLockLease)
				if e2eLeaseExpired.Load() || !time.Now().Before(deadline) {
					e2eLeaseExpired.Store(true)
					e2eLockLost.Store(true)
					e2eCancelCommands()
					time.Sleep(time.Second)
					panic("E2E hub lease expired before it could be renewed")
				}
				ctx, cancel := context.WithDeadline(context.Background(), deadline)
				lock := &corev1.ConfigMap{}
				err := c.Get(ctx, types.NamespacedName{
					Name: lceLockConfigMap, Namespace: lceLockNamespace,
				}, lock)
				if apierrors.IsNotFound(err) {
					cancel()
					e2eLockLost.Store(true)
					e2eLeaseExpired.Store(true)
					e2eCancelCommands()
					time.Sleep(time.Second)
					panic("E2E hub lock was deleted")
				}
				if err == nil {
					if lock.UID != uid || lock.Data[lceLockOwnerKey] != owner {
						cancel()
						e2eLockLost.Store(true)
						e2eLeaseExpired.Store(true)
						e2eCancelCommands()
						time.Sleep(time.Second)
						panic("E2E hub lock ownership was lost")
					}
					if e2eLeaseExpired.Load() || !time.Now().Before(deadline) {
						cancel()
						e2eLeaseExpired.Store(true)
						e2eLockLost.Store(true)
						e2eCancelCommands()
						time.Sleep(time.Second)
						panic("E2E hub lease expired before renewal completed")
					}
					lock.Data[lceLockRenewKey] = time.Now().UTC().Format(time.RFC3339)
					if err := c.Update(ctx, lock); err == nil {
						if e2eLeaseExpired.Load() || !time.Now().Before(deadline) {
							e2eLeaseExpired.Store(true)
							e2eLockLost.Store(true)
							e2eCancelCommands()
							cancel()
							time.Sleep(time.Second)
							panic("E2E hub lease expired during renewal")
						}
						lastOK = attempt
						e2eLastRenew.Store(attempt.UnixNano())
						e2eWriteLeaseDeadline(attempt.Add(lceLockLease))
					}
				}
				cancel()
			}
		}
	}()
	return func() {
		once.Do(func() {
			close(stop)
			wg.Wait()
		})
	}
}

func lceReleaseLock(t *testing.T, c client.Client, uid types.UID, owner string, fail bool) {
	t.Helper()
	if uid == "" {
		return
	}
	report := lceReport(t, fail)
	ctx := context.Background()
	lock := &corev1.ConfigMap{}
	if err := c.Get(ctx, types.NamespacedName{
		Name: lceLockConfigMap, Namespace: lceLockNamespace,
	}, lock); err != nil {
		if !apierrors.IsNotFound(err) {
			report("get live-run lock: %v", err)
		}
		return
	}
	if lock.UID != uid || lock.Data[lceLockOwnerKey] != owner {
		report("live-run lock %s/%s changed ownership; leaving it alone", lceLockNamespace, lceLockConfigMap)
		return
	}
	rv := lock.ResourceVersion
	e2eStopCommandWatchdog()
	e2eRemoveLeaseFile()
	if err := c.Delete(ctx, lock, client.Preconditions{
		UID: &uid, ResourceVersion: &rv,
	}); err != nil && !apierrors.IsNotFound(err) {
		report("delete live-run lock: %v", err)
	}
}

// lceCleanupStale removes objects left by interrupted runs. With allRuns it
// removes every object labeled by this suite; otherwise it only removes the
// current run's objects. Namespaces are matched by label, never by name alone.
func lceCleanupStale(t *testing.T, cfg lceConfig, c client.Client, allRuns, fail bool) {
	t.Helper()
	report := lceReport(t, fail)
	ctx := context.Background()
	lceCleanupDPFObjects(t, ctx, c, cfg, allRuns, report)
	lceCleanupTestNamespaces(t, ctx, c, cfg, allRuns, report)
}

func lceIsSuiteObject(labels map[string]string, cfg lceConfig, allRuns bool) bool {
	if labels[lceSuiteLabel] != lceSuiteValue {
		return false
	}
	return allRuns || labels[lceRunLabel] == cfg.runID
}

// lceShouldDeleteMapping requires positive suite ownership. The operator
// creates mappings without suite labels, so an unlabeled mapping is removed
// only when its name and immutable spec.dpuDeviceName match a synthetic
// DPUDevice selected by this cleanup and its owner reference still carries that
// device's UID. A recreated device with the same name does not make the old
// mapping ours.
func lceShouldDeleteMapping(
	obj *operatorv1alpha1.DPUHostMapping,
	cfg lceConfig,
	allRuns, deviceListOK bool,
	suiteDevices map[string]types.UID,
) bool {
	if obj.Labels[lceSuiteLabel] == lceSuiteValue {
		return allRuns || obj.Labels[lceRunLabel] == cfg.runID
	}
	if !deviceListOK {
		return false
	}
	uid, selected := suiteDevices[obj.Name]
	if !selected || obj.Spec.DPUDeviceName != obj.Name {
		return false
	}
	for _, ref := range obj.GetOwnerReferences() {
		if ref.APIVersion == dpuprovisioningv1.DPUDeviceGroupVersionKind.GroupVersion().String() &&
			ref.Kind == dpuprovisioningv1.DPUDeviceGroupVersionKind.Kind && ref.UID == uid {
			return true
		}
	}
	return false
}

func lceStripAndDelete(
	t *testing.T, ctx context.Context, c client.Client, obj client.Object,
	report func(string, ...any),
) {
	t.Helper()
	uid := obj.GetUID()
	resourceVersion := obj.GetResourceVersion()
	if len(obj.GetFinalizers()) > 0 {
		patched := obj.DeepCopyObject().(client.Object)
		patched.SetFinalizers(nil)
		patch := client.MergeFromWithOptions(obj, client.MergeFromWithOptimisticLock{})
		if err := c.Patch(ctx, patched, patch); err != nil {
			if !apierrors.IsNotFound(err) {
				report("strip finalizers from %T %s: %v", obj, obj.GetName(), err)
			}
			return
		}
		resourceVersion = patched.GetResourceVersion()
	}
	var deleteOpts []client.DeleteOption
	if uid != "" {
		deleteOpts = append(deleteOpts, client.Preconditions{
			UID: &uid, ResourceVersion: &resourceVersion,
		})
	}
	if err := c.Delete(ctx, obj, deleteOpts...); err != nil && !apierrors.IsNotFound(err) {
		report("delete %T %s: %v", obj, obj.GetName(), err)
	}
}

func lceCleanupDPFObjects(
	t *testing.T, ctx context.Context, c client.Client, cfg lceConfig, allRuns bool,
	report func(string, ...any),
) {
	t.Helper()
	namespace := cfg.dpfNamespace
	devices := &dpuprovisioningv1.DPUDeviceList{}
	suiteDevices := make(map[string]types.UID)
	deviceListOK := false
	if err := c.List(ctx, devices, client.InNamespace(namespace)); err != nil {
		report("list DPUDevices: %v", err)
	} else {
		deviceListOK = true
		for i := range devices.Items {
			obj := &devices.Items[i]
			if lceIsSuiteObject(obj.Labels, cfg, allRuns) {
				suiteDevices[obj.Name] = obj.UID
				lceStripAndDelete(t, ctx, c, obj, report)
			}
		}
	}
	nodes := &dpuprovisioningv1.DPUNodeList{}
	if err := c.List(ctx, nodes, client.InNamespace(namespace)); err != nil {
		report("list DPUNodes: %v", err)
	} else {
		for i := range nodes.Items {
			obj := &nodes.Items[i]
			if lceIsSuiteObject(obj.Labels, cfg, allRuns) {
				lceStripAndDelete(t, ctx, c, obj, report)
			}
		}
	}

	// DPU and DPUNodeMaintenance objects are owned by DPF on a live hub.
	// The live suite never creates, modifies, or deletes them, including
	// during cleanup.

	mappings := &operatorv1alpha1.DPUHostMappingList{}
	if err := c.List(ctx, mappings, client.InNamespace(namespace)); err != nil {
		report("list DPUHostMappings: %v", err)
	} else {
		for i := range mappings.Items {
			obj := &mappings.Items[i]
			if lceShouldDeleteMapping(obj, cfg, allRuns, deviceListOK, suiteDevices) {
				lceStripAndDelete(t, ctx, c, obj, report)
			}
		}
	}
}

func lceNamespaceMatches(
	t *testing.T, ctx context.Context, c client.Client, name string, uid types.UID,
	report func(string, ...any),
) bool {
	t.Helper()
	ns := &corev1.Namespace{}
	if err := c.Get(ctx, types.NamespacedName{Name: name}, ns); err != nil {
		if !apierrors.IsNotFound(err) {
			report("get namespace %s: %v", name, err)
		}
		return false
	}
	if ns.UID != uid {
		report("namespace %s was replaced during cleanup; leaving it alone", name)
		return false
	}
	return true
}

func lceCleanupTestNamespaces(
	t *testing.T, ctx context.Context, c client.Client, cfg lceConfig, allRuns bool,
	report func(string, ...any),
) {
	t.Helper()
	namespaces := &corev1.NamespaceList{}
	if err := c.List(ctx, namespaces); err != nil {
		report("list namespaces: %v", err)
		return
	}
	for i := range namespaces.Items {
		ns := &namespaces.Items[i]
		if ns.Labels[lceSuiteLabel] != lceSuiteValue {
			continue
		}
		if !allRuns && ns.Labels[lceRunLabel] != cfg.runID {
			continue
		}
		if !lceNamespaceMatches(t, ctx, c, ns.Name, ns.UID, report) {
			continue
		}
		lceCleanupNamespacedObjects(t, ctx, c, ns.Name, ns.UID, report)
		lceDeleteNamespace(t, ctx, c, ns.Name, ns.UID, report)
	}
}

func lceDeleteNamespace(
	t *testing.T, ctx context.Context, c client.Client, name string, uid types.UID,
	report func(string, ...any),
) {
	t.Helper()
	ns := &corev1.Namespace{}
	if err := c.Get(ctx, types.NamespacedName{Name: name}, ns); err != nil {
		if !apierrors.IsNotFound(err) {
			report("get namespace %s: %v", name, err)
		}
		return
	}
	if ns.UID != uid {
		report("namespace %s was replaced before deletion; leaving it alone", name)
		return
	}
	if err := c.Delete(ctx, ns, client.Preconditions{UID: &uid}); err != nil && !apierrors.IsNotFound(err) {
		report("delete namespace %s: %v", name, err)
	}
	deadline := time.Now().Add(60 * time.Second)
	for {
		latest := &corev1.Namespace{}
		err := c.Get(ctx, types.NamespacedName{Name: name}, latest)
		if apierrors.IsNotFound(err) {
			return
		}
		if err != nil {
			report("get namespace %s: %v", name, err)
			return
		}
		if latest.UID != uid {
			report("namespace %s was replaced during deletion; leaving it alone", name)
			return
		}
		if time.Now().After(deadline) {
			// Never clear the namespace finalizer while resources may remain.
			// Leave the namespace in place so the failure is diagnosable and a
			// later cleanup can retry it.
			report("namespace %s is still %s after 60s; leaving it for diagnosis", name, latest.Status.Phase)
			return
		}
		time.Sleep(2 * time.Second)
	}
}

func lceCleanupNamespacedObjects(
	t *testing.T, ctx context.Context, c client.Client, namespace string, namespaceUID types.UID,
	report func(string, ...any),
) {
	t.Helper()
	if !lceNamespaceMatches(t, ctx, c, namespace, namespaceUID, report) {
		return
	}
	var objects []client.Object
	bmhs := &bmov1alpha1.BareMetalHostList{}
	if err := c.List(ctx, bmhs, client.InNamespace(namespace)); err != nil {
		report("list BMHs in %s: %v", namespace, err)
	} else {
		for i := range bmhs.Items {
			objects = append(objects, &bmhs.Items[i])
		}
	}
	hfcs := &bmov1alpha1.HostFirmwareComponentsList{}
	if err := c.List(ctx, hfcs, client.InNamespace(namespace)); err != nil {
		report("list HFCs in %s: %v", namespace, err)
	} else {
		for i := range hfcs.Items {
			objects = append(objects, &hfcs.Items[i])
		}
	}
	for _, kind := range []string{"AgentList", "MachineList"} {
		gvk := lceAgentGVK
		if kind == "MachineList" {
			gvk = lceMachineGVK
		}
		list := &unstructured.UnstructuredList{}
		list.SetGroupVersionKind(gvk.GroupVersion().WithKind(kind))
		if err := c.List(ctx, list, client.InNamespace(namespace)); err != nil {
			report("list %s in %s: %v", kind, namespace, err)
			continue
		}
		for i := range list.Items {
			objects = append(objects, &list.Items[i])
		}
	}
	// The namespace may have been replaced while the child lists were read.
	// Recheck before deleting anything from the replacement namespace.
	if !lceNamespaceMatches(t, ctx, c, namespace, namespaceUID, report) {
		return
	}
	for _, obj := range objects {
		lceStripAndDelete(t, ctx, c, obj, report)
	}
}

func lceInitState(t *testing.T, cfg lceConfig, c client.Client) {
	t.Helper()
	ctx := context.Background()
	state := &corev1.ConfigMap{}
	err := c.Get(ctx, types.NamespacedName{Name: lceStateConfigMap, Namespace: cfg.dpfNamespace}, state)
	if err == nil {
		if state.Labels[lceSuiteLabel] != lceSuiteValue {
			t.Fatalf("state ConfigMap %s is not owned by this suite", lceStateConfigMap)
		}
		if state.Labels[lceRunLabel] != cfg.runID {
			t.Fatalf("another live run (%s) is active; run make test-e2e-live-cleanup after it finishes",
				state.Labels[lceRunLabel])
		}
		if _, ok := state.Data["wasSet"]; !ok {
			t.Fatalf("state ConfigMap %s is missing wasSet", lceStateConfigMap)
		}
		if _, ok := state.Data["value"]; !ok {
			t.Fatalf("state ConfigMap %s is missing value", lceStateConfigMap)
		}
		return
	}
	if !apierrors.IsNotFound(err) {
		t.Fatalf("get state ConfigMap: %v", err)
	}
	config := &operatorv1alpha1.DPFHCPProvisionerConfig{}
	if err := c.Get(ctx, types.NamespacedName{Name: "default"}, config); err != nil {
		t.Fatalf("get DPFHCPProvisionerConfig/default: %v", err)
	}
	original := lceOriginalState{wasSet: config.Spec.DPUHostMappingEnabled != nil}
	if original.wasSet {
		original.value = *config.Spec.DPUHostMappingEnabled
	}
	state = &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      lceStateConfigMap,
			Namespace: cfg.dpfNamespace,
			Labels: map[string]string{
				lceSuiteLabel: lceSuiteValue,
				lceRunLabel:   cfg.runID,
			},
		},
		Data: map[string]string{
			"wasSet": strconv.FormatBool(original.wasSet),
			"value":  strconv.FormatBool(original.value),
		},
	}
	if err := c.Create(ctx, state); err != nil {
		t.Fatalf("create state ConfigMap: %v", err)
	}
}

func lceRestoreState(t *testing.T, cfg lceConfig, c client.Client, fail, allRuns bool) bool {
	t.Helper()
	report := lceReport(t, fail)
	ctx := context.Background()
	state := &corev1.ConfigMap{}
	if err := c.Get(ctx, types.NamespacedName{Name: lceStateConfigMap, Namespace: cfg.dpfNamespace}, state); err != nil {
		if apierrors.IsNotFound(err) {
			return true
		}
		report("get state ConfigMap: %v", err)
		return false
	}
	if state.Labels[lceSuiteLabel] != lceSuiteValue {
		report("state ConfigMap %s is not owned by this suite", lceStateConfigMap)
		return false
	}
	if !allRuns && state.Labels[lceRunLabel] != cfg.runID {
		report("state ConfigMap %s belongs to run %s, not %s; leaving it alone",
			lceStateConfigMap, state.Labels[lceRunLabel], cfg.runID)
		return true
	}
	wasSet, err := strconv.ParseBool(state.Data["wasSet"])
	if err != nil {
		report("parse state wasSet: %v", err)
		return false
	}
	value, err := strconv.ParseBool(state.Data["value"])
	if err != nil {
		report("parse state value: %v", err)
		return false
	}
	config := &operatorv1alpha1.DPFHCPProvisionerConfig{}
	err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		if err := c.Get(ctx, types.NamespacedName{Name: "default"}, config); err != nil {
			return err
		}
		if wasSet {
			config.Spec.DPUHostMappingEnabled = &value
		} else {
			config.Spec.DPUHostMappingEnabled = nil
		}
		return c.Update(ctx, config)
	})
	if err != nil {
		report("restore dpuHostMappingEnabled: %v", err)
		return false
	}
	if err := c.Delete(ctx, state); err != nil && !apierrors.IsNotFound(err) {
		report("delete state ConfigMap: %v", err)
		return false
	}
	return true
}

func lceEnsureMappingEnabled(t *testing.T, cfg lceConfig, c client.Client) {
	t.Helper()
	ctx := context.Background()
	config := &operatorv1alpha1.DPFHCPProvisionerConfig{}
	if err := c.Get(ctx, types.NamespacedName{Name: "default"}, config); err != nil {
		t.Fatalf("get DPFHCPProvisionerConfig/default: %v", err)
	}
	if config.Spec.DPUHostMappingEnabled != nil && *config.Spec.DPUHostMappingEnabled {
		return
	}
	patched := config.DeepCopy()
	config.Spec.DPUHostMappingEnabled = boolPtr(true)
	if err := c.Patch(ctx, config, client.MergeFrom(patched)); err != nil {
		t.Fatalf("enable host mapping: %v", err)
	}
}

func boolPtr(value bool) *bool {
	return &value
}
