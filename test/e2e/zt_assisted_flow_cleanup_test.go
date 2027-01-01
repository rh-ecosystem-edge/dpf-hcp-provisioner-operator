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

// ztAssistedFlowStateConfigMap is the name of the ConfigMap written by older
// suite versions that saved and restored dpuHostMappingEnabled. Current runs
// never create it. Cleanup removes it only when it carries this run's labels;
// older state is left for explicit administrative cleanup.
const ztAssistedFlowStateConfigMap = "e2e-zt-assisted-flow-state"

func cleanupZTAssistedFlow(cfg ztAssistedFlowConfig, c client.Client, fail bool) {
	GinkgoHelper()
	ctx := context.Background()
	var errs []string
	report := func(format string, args ...any) {
		msg := fmt.Sprintf(format, args...)
		errs = append(errs, msg)
		GinkgoWriter.Printf("%s\n", msg)
	}
	cleanupZTAssistedFlowDPFObjects(cfg, ctx, c, report)
	cleanupZTAssistedFlowTestNamespaces(ctx, c, cfg, report)
	if fail {
		Expect(errs).To(BeEmpty(), "zt-assisted-flow cleanup failures:\n%s", joinZTAssistedFlowErrors(errs))
	}
}

func ztAssistedFlowIsSuiteObject(labels map[string]string, cfg ztAssistedFlowConfig) bool {
	return labels[ztAssistedFlowSuiteLabel] == ztAssistedFlowSuiteValue &&
		labels[ztAssistedFlowRunLabel] == cfg.runID
}

// ztAssistedFlowShouldDeleteMapping requires positive suite ownership. The
// operator creates mappings without suite labels, so an unlabeled mapping is
// removed only when its name and immutable spec.dpuDeviceName match a synthetic
// DPUDevice selected by this cleanup and its owner reference still carries that
// device's UID. A recreated device with the same name does not make the old
// mapping ours.
func ztAssistedFlowShouldDeleteMapping(
	obj *unstructured.Unstructured,
	cfg ztAssistedFlowConfig,
	deviceListOK bool,
	suiteDevices map[string]types.UID,
) bool {
	if obj.GetLabels()[ztAssistedFlowSuiteLabel] == ztAssistedFlowSuiteValue {
		return ztAssistedFlowIsSuiteObject(obj.GetLabels(), cfg)
	}
	if !deviceListOK {
		return false
	}
	uid, selected := suiteDevices[obj.GetName()]
	if !selected {
		return false
	}
	deviceName, _, _ := unstructured.NestedString(obj.Object, "spec", "dpuDeviceName")
	if deviceName != obj.GetName() {
		return false
	}
	for _, ref := range obj.GetOwnerReferences() {
		if ref.APIVersion == provisioningv1.DPUDeviceGroupVersionKind.GroupVersion().String() &&
			ref.Kind == provisioningv1.DPUDeviceGroupVersionKind.Kind && ref.UID == uid {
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

func cleanupZTAssistedFlowDPFObjects(
	cfg ztAssistedFlowConfig,
	ctx context.Context,
	c client.Client,
	report func(string, ...any),
) {
	GinkgoHelper()
	namespace := cfg.dpfNamespace

	devices := &provisioningv1.DPUDeviceList{}
	suiteDevices := make(map[string]types.UID)
	deviceListOK := false
	if err := c.List(ctx, devices, client.InNamespace(namespace)); err != nil {
		report("list DPUDevices: %v", err)
	} else {
		deviceListOK = true
		for i := range devices.Items {
			obj := &devices.Items[i]
			if ztAssistedFlowIsSuiteObject(obj.Labels, cfg) {
				suiteDevices[obj.Name] = obj.UID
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
			if ztAssistedFlowIsSuiteObject(obj.Labels, cfg) {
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
			if ztAssistedFlowShouldDeleteMapping(obj, cfg, deviceListOK, suiteDevices) {
				stripAndDeleteZTAssistedFlowObject(ctx, c, obj, report)
			}
		}
	}

	cleanupZTAssistedFlowLegacyState(cfg, ctx, c, report)
}

// cleanupZTAssistedFlowLegacyState deletes the state ConfigMap left by older
// suite versions only when it belongs to this run, so an unrelated or active
// ConfigMap with the same name is left alone.
func cleanupZTAssistedFlowLegacyState(
	cfg ztAssistedFlowConfig,
	ctx context.Context,
	c client.Client,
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
	if !ztAssistedFlowIsSuiteObject(state.Labels, cfg) {
		return
	}
	if err := c.Delete(ctx, state); err != nil && !apierrors.IsNotFound(err) {
		report("delete legacy state ConfigMap: %v", err)
	}
}

func ztAssistedFlowNamespaceMatches(
	ctx context.Context,
	c client.Client,
	name string,
	uid types.UID,
	report func(string, ...any),
) bool {
	GinkgoHelper()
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

func cleanupZTAssistedFlowTestNamespaces(
	ctx context.Context,
	c client.Client,
	cfg ztAssistedFlowConfig,
	report func(string, ...any),
) {
	GinkgoHelper()
	namespaces := &corev1.NamespaceList{}
	if err := c.List(ctx, namespaces); err != nil {
		report("list namespaces: %v", err)
		return
	}
	for i := range namespaces.Items {
		ns := &namespaces.Items[i]
		if !ztAssistedFlowIsSuiteObject(ns.Labels, cfg) {
			continue
		}
		if !ztAssistedFlowNamespaceMatches(ctx, c, ns.Name, ns.UID, report) {
			continue
		}
		cleanupZTAssistedFlowNamespacedObjects(ctx, c, ns.Name, ns.UID, report)
		deleteZTAssistedFlowNamespace(ctx, c, ns.Name, ns.UID, report)
	}
}

func deleteZTAssistedFlowNamespace(
	ctx context.Context,
	c client.Client,
	name string,
	uid types.UID,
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

func cleanupZTAssistedFlowNamespacedObjects(
	ctx context.Context,
	c client.Client,
	namespace string,
	namespaceUID types.UID,
	report func(string, ...any),
) {
	GinkgoHelper()
	if !ztAssistedFlowNamespaceMatches(ctx, c, namespace, namespaceUID, report) {
		return
	}
	var objects []client.Object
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
			objects = append(objects, &list.Items[i])
		}
	}
	// The namespace may have been replaced while the child lists were read.
	// Recheck before deleting anything from the replacement namespace.
	if !ztAssistedFlowNamespaceMatches(ctx, c, namespace, namespaceUID, report) {
		return
	}
	for _, obj := range objects {
		stripAndDeleteZTAssistedFlowObject(ctx, c, obj, report)
	}
}
