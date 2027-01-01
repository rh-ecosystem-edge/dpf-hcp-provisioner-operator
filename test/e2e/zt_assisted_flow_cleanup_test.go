package e2e

import (
	"context"
	"fmt"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	provisioningv1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// ztAssistedFlowStaleAge is longer than the AWS job timeout. Cross-run
// cleanup only removes suite objects older than this, so a second local
// invocation cannot delete another active run's fixtures.
const ztAssistedFlowStaleAge = 2 * time.Hour

// ztAssistedFlowStateConfigMap is the name of the ConfigMap written by older
// suite versions that saved and restored dpuHostMappingEnabled. Current runs
// never create it, but cleanup still removes it when it carries the suite
// label so interrupted older runs do not leak state.
const ztAssistedFlowStateConfigMap = "e2e-zt-assisted-flow-state"

func cleanupZTAssistedFlow(cfg ztAssistedFlowConfig, c client.Client, allRuns, fail bool) {
	GinkgoHelper()
	ctx := context.Background()
	var errs []string
	report := func(format string, args ...any) {
		msg := fmt.Sprintf(format, args...)
		errs = append(errs, msg)
		GinkgoWriter.Printf("%s\n", msg)
	}
	cleanupZTAssistedFlowDPFObjects(cfg, ctx, c, allRuns, report)
	cleanupZTAssistedFlowTestNamespaces(ctx, c, cfg, allRuns, report)
	if fail {
		Expect(errs).To(BeEmpty(), "zt-assisted-flow cleanup failures:\n%s", joinZTAssistedFlowErrors(errs))
	}
}

func ztAssistedFlowIsSuiteObject(labels map[string]string, cfg ztAssistedFlowConfig, allRuns bool) bool {
	if labels[ztAssistedFlowSuiteLabel] != ztAssistedFlowSuiteValue {
		return false
	}
	return allRuns || labels[ztAssistedFlowRunLabel] == cfg.runID
}

// ztAssistedFlowObjectInScope selects the current run unconditionally. Objects
// from other runs are selected only by the explicit cross-run cleanup and only
// after they are older than the stale threshold.
func ztAssistedFlowObjectInScope(
	obj client.Object,
	cfg ztAssistedFlowConfig,
	allRuns bool,
	staleBefore time.Time,
) bool {
	if !ztAssistedFlowIsSuiteObject(obj.GetLabels(), cfg, allRuns) {
		return false
	}
	if !allRuns || obj.GetLabels()[ztAssistedFlowRunLabel] == cfg.runID {
		return true
	}
	created := obj.GetCreationTimestamp().Time
	return !created.IsZero() && created.Before(staleBefore)
}

// ztAssistedFlowShouldDeleteMapping requires positive suite ownership. The
// operator creates mappings without suite labels, so an unlabeled mapping is
// removed only when its name or DPUDevice owner reference belongs to a
// synthetic DPUDevice selected by this cleanup. A missing owner reference or a
// reserved-looking name is not enough.
func ztAssistedFlowShouldDeleteMapping(
	obj *unstructured.Unstructured,
	cfg ztAssistedFlowConfig,
	allRuns bool,
	staleBefore time.Time,
	deviceListOK bool,
	suiteDeviceNames map[string]bool,
	suiteDeviceUIDs map[types.UID]bool,
) bool {
	if obj.GetLabels()[ztAssistedFlowSuiteLabel] == ztAssistedFlowSuiteValue {
		return ztAssistedFlowObjectInScope(obj, cfg, allRuns, staleBefore)
	}
	if !deviceListOK {
		return false
	}
	if suiteDeviceNames[obj.GetName()] {
		return true
	}
	for _, ref := range obj.GetOwnerReferences() {
		if ref.APIVersion != provisioningv1.DPUDeviceGroupVersionKind.GroupVersion().String() ||
			ref.Kind != provisioningv1.DPUDeviceGroupVersionKind.Kind {
			continue
		}
		if suiteDeviceUIDs[ref.UID] {
			return true
		}
	}
	return false
}

func stripAndDeleteZTAssistedFlowObject(
	ctx context.Context,
	c client.Client,
	obj client.Object,
	report func(string, ...any),
) {
	GinkgoHelper()
	uid := obj.GetUID()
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
	}
	var deleteOpts []client.DeleteOption
	if uid != "" {
		deleteOpts = append(deleteOpts, client.Preconditions{UID: &uid})
	}
	if err := c.Delete(ctx, obj, deleteOpts...); err != nil && !apierrors.IsNotFound(err) {
		report("delete %T %s: %v", obj, obj.GetName(), err)
	}
}

func cleanupZTAssistedFlowDPFObjects(
	cfg ztAssistedFlowConfig,
	ctx context.Context,
	c client.Client,
	allRuns bool,
	report func(string, ...any),
) {
	GinkgoHelper()
	namespace := cfg.dpfNamespace
	staleBefore := time.Now().Add(-ztAssistedFlowStaleAge)

	devices := &provisioningv1.DPUDeviceList{}
	suiteDeviceNames := make(map[string]bool)
	suiteDeviceUIDs := make(map[types.UID]bool)
	deviceListOK := false
	if err := c.List(ctx, devices, client.InNamespace(namespace)); err != nil {
		report("list DPUDevices: %v", err)
	} else {
		deviceListOK = true
		for i := range devices.Items {
			obj := &devices.Items[i]
			if ztAssistedFlowObjectInScope(obj, cfg, allRuns, staleBefore) {
				suiteDeviceNames[obj.Name] = true
				suiteDeviceUIDs[obj.UID] = true
				stripAndDeleteZTAssistedFlowObject(ctx, c, obj, report)
			}
		}
	}

	nodes := &provisioningv1.DPUNodeList{}
	if err := c.List(ctx, nodes, client.InNamespace(namespace)); err != nil {
		report("list DPUNodes: %v", err)
	} else {
		for i := range nodes.Items {
			obj := &nodes.Items[i]
			if ztAssistedFlowObjectInScope(obj, cfg, allRuns, staleBefore) {
				stripAndDeleteZTAssistedFlowObject(ctx, c, obj, report)
			}
		}
	}

	// DPU and DPUNodeMaintenance objects are owned by DPF on a live hub.
	// The synthetic suite never creates, modifies, or deletes them, including
	// during cleanup.

	mappings := &unstructured.UnstructuredList{}
	mappings.SetGroupVersionKind(ztAssistedFlowMappingGVK.GroupVersion().WithKind("DPUHostMappingList"))
	if err := c.List(ctx, mappings, client.InNamespace(namespace)); err != nil {
		report("list DPUHostMappings: %v", err)
	} else {
		for i := range mappings.Items {
			obj := &mappings.Items[i]
			if ztAssistedFlowShouldDeleteMapping(
				obj, cfg, allRuns, staleBefore, deviceListOK, suiteDeviceNames, suiteDeviceUIDs,
			) {
				stripAndDeleteZTAssistedFlowObject(ctx, c, obj, report)
			}
		}
	}

	cleanupZTAssistedFlowLegacyState(cfg, ctx, c, allRuns, staleBefore, report)
}

// cleanupZTAssistedFlowLegacyState deletes the state ConfigMap left by older
// suite versions. It only touches the well-known name when the suite label
// matches and the object is in this cleanup's scope, so an unrelated or active
// ConfigMap with the same name is left alone.
func cleanupZTAssistedFlowLegacyState(
	cfg ztAssistedFlowConfig,
	ctx context.Context,
	c client.Client,
	allRuns bool,
	staleBefore time.Time,
	report func(string, ...any),
) {
	GinkgoHelper()
	state := &corev1.ConfigMap{}
	err := c.Get(ctx, types.NamespacedName{
		Name: ztAssistedFlowStateConfigMap, Namespace: cfg.dpfNamespace,
	}, state)
	if apierrors.IsNotFound(err) {
		return
	}
	if err != nil {
		report("get legacy state ConfigMap: %v", err)
		return
	}
	if !ztAssistedFlowObjectInScope(state, cfg, allRuns, staleBefore) {
		return
	}
	if err := c.Delete(ctx, state); err != nil && !apierrors.IsNotFound(err) {
		report("delete legacy state ConfigMap: %v", err)
	}
}

func cleanupZTAssistedFlowTestNamespaces(
	ctx context.Context,
	c client.Client,
	cfg ztAssistedFlowConfig,
	allRuns bool,
	report func(string, ...any),
) {
	GinkgoHelper()
	staleBefore := time.Now().Add(-ztAssistedFlowStaleAge)
	namespaces := &corev1.NamespaceList{}
	if err := c.List(ctx, namespaces); err != nil {
		report("list namespaces: %v", err)
		return
	}
	for i := range namespaces.Items {
		ns := &namespaces.Items[i]
		if !ztAssistedFlowObjectInScope(ns, cfg, allRuns, staleBefore) {
			continue
		}
		cleanupZTAssistedFlowNamespacedObjects(ctx, c, ns.Name, report)
		deleteZTAssistedFlowNamespace(ctx, c, ns.Name, report)
	}
}

func deleteZTAssistedFlowNamespace(
	ctx context.Context,
	c client.Client,
	name string,
	report func(string, ...any),
) {
	GinkgoHelper()
	ns := &corev1.Namespace{}
	if err := c.Get(ctx, types.NamespacedName{Name: name}, ns); err != nil {
		if !apierrors.IsNotFound(err) {
			report("get namespace %s: %v", name, err)
		}
		return
	}
	if err := c.Delete(ctx, ns); err != nil && !apierrors.IsNotFound(err) {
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

func cleanupZTAssistedFlowNamespacedObjects(
	ctx context.Context,
	c client.Client,
	namespace string,
	report func(string, ...any),
) {
	GinkgoHelper()
	for _, gvk := range []schema.GroupVersionKind{
		ztAssistedFlowBMHGVK,
		ztAssistedFlowHFCGVK,
		ztAssistedFlowAgentGVK,
		ztAssistedFlowMachineGVK,
	} {
		list := &unstructured.UnstructuredList{}
		list.SetGroupVersionKind(gvk.GroupVersion().WithKind(gvk.Kind + "List"))
		if err := c.List(ctx, list, client.InNamespace(namespace)); err != nil {
			report("list %s in %s: %v", gvk.Kind, namespace, err)
			continue
		}
		for i := range list.Items {
			stripAndDeleteZTAssistedFlowObject(ctx, c, &list.Items[i], report)
		}
	}
}
