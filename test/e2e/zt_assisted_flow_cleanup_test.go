package e2e

import (
	"context"
	"fmt"
	"strings"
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

// ztAssistedFlowMappingNamePrefix is reserved for synthetic DPUDevices and the
// mappings created by the lifecycle specs. Real DPF mappings are named after
// real DPUDevices and never use this prefix.
const ztAssistedFlowMappingNamePrefix = "e2e-zt-"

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

// The operator creates DPUHostMappings without suite labels, so match their
// names. Other DPF objects must carry the suite label. Lifecycle mappings use
// the same synthetic prefix, either because the operator names them after a
// synthetic DPUDevice or because the spec sets the prefix explicitly.
func ztAssistedFlowIsMappingObject(labels map[string]string, name string, cfg ztAssistedFlowConfig, allRuns bool) bool {
	return ztAssistedFlowIsSuiteObject(labels, cfg, allRuns) ||
		ztAssistedFlowIsMappingName(name, cfg, allRuns)
}

func ztAssistedFlowIsMappingName(name string, cfg ztAssistedFlowConfig, allRuns bool) bool {
	if allRuns {
		return strings.HasPrefix(name, ztAssistedFlowMappingNamePrefix)
	}
	return strings.HasPrefix(name, ztAssistedFlowMappingNamePrefix+cfg.runID+"-")
}

// ztAssistedFlowShouldDeleteMapping decides whether cleanup may delete a mapping.
// Suite-labeled mappings are always safe to remove. A name-only match is safe
// only when the DPUDevice list succeeded: without it the real-device owner
// guard has no data and would fail open, so prefix-matched mappings are left
// alone instead.
func ztAssistedFlowShouldDeleteMapping(
	obj *unstructured.Unstructured,
	cfg ztAssistedFlowConfig,
	allRuns, deviceListOK bool,
	deviceOwners map[types.UID]bool,
) bool {
	if ztAssistedFlowIsSuiteObject(obj.GetLabels(), cfg, allRuns) {
		return true
	}
	if !ztAssistedFlowIsMappingName(obj.GetName(), cfg, allRuns) {
		return false
	}
	if !deviceListOK {
		return false
	}
	return !ztAssistedFlowMappingOwnedByRealDevice(obj, deviceOwners)
}

// ztAssistedFlowMappingOwnedByRealDevice reports whether a mapping is owned by a
// DPUDevice that exists and is outside this cleanup's scope. Such a mapping is
// real, even if its name happens to share the synthetic prefix, and must not
// be deleted. A stale owner UID whose DPUDevice is already gone is not real,
// so the name-based cleanup can still remove the orphaned mapping.
func ztAssistedFlowMappingOwnedByRealDevice(
	obj *unstructured.Unstructured,
	deviceOwners map[types.UID]bool,
) bool {
	for _, ref := range obj.GetOwnerReferences() {
		if ref.APIVersion != provisioningv1.DPUDeviceGroupVersionKind.GroupVersion().String() ||
			ref.Kind != provisioningv1.DPUDeviceGroupVersionKind.Kind {
			continue
		}
		if suiteOwned, known := deviceOwners[ref.UID]; known && !suiteOwned {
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
	if len(obj.GetFinalizers()) > 0 {
		patched := obj.DeepCopyObject().(client.Object)
		patched.SetFinalizers(nil)
		if err := c.Patch(ctx, patched, client.MergeFrom(obj)); err != nil && !apierrors.IsNotFound(err) {
			report("strip finalizers from %T %s: %v", obj, obj.GetName(), err)
		}
		obj = patched
	}
	if err := c.Delete(ctx, obj); err != nil && !apierrors.IsNotFound(err) {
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

	devices := &provisioningv1.DPUDeviceList{}
	deviceOwners := make(map[types.UID]bool)
	deviceListOK := false
	if err := c.List(ctx, devices, client.InNamespace(namespace)); err != nil {
		report("list DPUDevices: %v", err)
	} else {
		deviceListOK = true
		for i := range devices.Items {
			obj := &devices.Items[i]
			deviceOwners[obj.UID] = ztAssistedFlowIsSuiteObject(obj.Labels, cfg, allRuns)
			if ztAssistedFlowIsSuiteObject(obj.Labels, cfg, allRuns) {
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
			if ztAssistedFlowIsSuiteObject(obj.Labels, cfg, allRuns) {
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
			if ztAssistedFlowShouldDeleteMapping(obj, cfg, allRuns, deviceListOK, deviceOwners) {
				stripAndDeleteZTAssistedFlowObject(ctx, c, obj, report)
			}
		}
	}

	cleanupZTAssistedFlowLegacyState(cfg, ctx, c, report)
}

// cleanupZTAssistedFlowLegacyState deletes the state ConfigMap left by older
// suite versions. It only touches the well-known name when the suite label
// matches, so an unrelated ConfigMap with the same name is left alone.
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
	if state.Labels[ztAssistedFlowSuiteLabel] != ztAssistedFlowSuiteValue {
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
	namespaces := &corev1.NamespaceList{}
	if err := c.List(ctx, namespaces); err != nil {
		report("list namespaces: %v", err)
		return
	}
	for i := range namespaces.Items {
		ns := &namespaces.Items[i]
		if ns.Labels[ztAssistedFlowSuiteLabel] != ztAssistedFlowSuiteValue {
			continue
		}
		if !allRuns && ns.Labels[ztAssistedFlowRunLabel] != cfg.runID {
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
			if latest.Status.Phase != corev1.NamespaceTerminating {
				report("namespace %s is still %s after 60s", name, latest.Status.Phase)
				return
			}
			// Give the namespace controller time to remove contents first.
			// Only force-finalize a namespace that is still stuck after that.
			cleanupZTAssistedFlowNamespacedObjects(ctx, c, name, report)
			latest.Spec.Finalizers = nil
			if err := c.SubResource("finalize").Update(ctx, latest); err != nil && !apierrors.IsNotFound(err) {
				report("finalize namespace %s: %v", name, err)
			}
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
