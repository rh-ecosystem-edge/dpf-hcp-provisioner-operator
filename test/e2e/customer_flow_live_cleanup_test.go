package e2e

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	dpuprovisioningv1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	operatorv1alpha1 "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/api/v1alpha1"
)

const lceStateConfigMap = "e2e-cust-state"

type lceOriginalState struct {
	wasSet bool
	value  bool
}

func TestCustomerFlowCleanup(t *testing.T) {
	lceRequireOptIn(t)
	cfg := lceLoadConfig(t)
	c := lceNewClient(t)
	// Restore the feature flag first so a cleanup timeout cannot leave it changed.
	lceRestoreState(t, cfg, c, true)
	lceCleanupStale(t, cfg, c, true, true)
}

func lceReport(t *testing.T, fail bool) func(string, ...any) {
	t.Helper()
	if fail {
		return func(format string, args ...any) { t.Errorf(format, args...) }
	}
	return func(format string, args ...any) { t.Logf(format, args...) }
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

// The operator creates DPUHostMappings without our labels, so match their
// names. Other DPF objects must carry the suite label.
func lceIsMappingObject(labels map[string]string, name string, cfg lceConfig, allRuns bool) bool {
	if lceIsSuiteObject(labels, cfg, allRuns) {
		return true
	}
	if allRuns {
		return strings.HasPrefix(name, "e2e-cust-")
	}
	return strings.HasPrefix(name, "e2e-cust-"+cfg.runID+"-")
}

func lceStripAndDelete(
	t *testing.T, ctx context.Context, c client.Client, obj client.Object,
	report func(string, ...any),
) {
	t.Helper()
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

func lceCleanupDPFObjects(
	t *testing.T, ctx context.Context, c client.Client, cfg lceConfig, allRuns bool,
	report func(string, ...any),
) {
	t.Helper()
	namespace := cfg.dpfNamespace
	devices := &dpuprovisioningv1.DPUDeviceList{}
	if err := c.List(ctx, devices, client.InNamespace(namespace)); err != nil {
		report("list DPUDevices: %v", err)
	} else {
		for i := range devices.Items {
			obj := &devices.Items[i]
			if lceIsSuiteObject(obj.Labels, cfg, allRuns) {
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
	dpus := &dpuprovisioningv1.DPUList{}
	if err := c.List(ctx, dpus, client.InNamespace(namespace)); err != nil {
		report("list DPUs: %v", err)
	} else {
		for i := range dpus.Items {
			obj := &dpus.Items[i]
			if lceIsSuiteObject(obj.Labels, cfg, allRuns) {
				lceStripAndDelete(t, ctx, c, obj, report)
			}
		}
	}
	maintenance := &dpuprovisioningv1.DPUNodeMaintenanceList{}
	if err := c.List(ctx, maintenance, client.InNamespace(namespace)); err != nil {
		report("list DPUNodeMaintenances: %v", err)
	} else {
		for i := range maintenance.Items {
			obj := &maintenance.Items[i]
			if lceIsSuiteObject(obj.Labels, cfg, allRuns) {
				lceStripAndDelete(t, ctx, c, obj, report)
			}
		}
	}
	mappings := &operatorv1alpha1.DPUHostMappingList{}
	if err := c.List(ctx, mappings, client.InNamespace(namespace)); err != nil {
		report("list DPUHostMappings: %v", err)
	} else {
		for i := range mappings.Items {
			obj := &mappings.Items[i]
			if lceIsMappingObject(obj.Labels, obj.Name, cfg, allRuns) {
				lceStripAndDelete(t, ctx, c, obj, report)
			}
		}
	}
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
		lceCleanupNamespacedObjects(t, ctx, c, ns.Name, report)
		lceDeleteNamespace(t, ctx, c, ns.Name, report)
	}
}

func lceDeleteNamespace(t *testing.T, ctx context.Context, c client.Client, name string, report func(string, ...any)) {
	t.Helper()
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
			// Give the namespace controller time to remove the contents first.
			// Only force-finalize a namespace that is still stuck after that.
			lceCleanupNamespacedObjects(t, ctx, c, name, report)
			latest.Spec.Finalizers = nil
			if err := c.SubResource("finalize").Update(ctx, latest); err != nil && !apierrors.IsNotFound(err) {
				report("finalize namespace %s: %v", name, err)
			}
			return
		}
		time.Sleep(2 * time.Second)
	}
}

func lceCleanupNamespacedObjects(
	t *testing.T, ctx context.Context, c client.Client, namespace string,
	report func(string, ...any),
) {
	t.Helper()
	bmhs := &bmov1alpha1.BareMetalHostList{}
	if err := c.List(ctx, bmhs, client.InNamespace(namespace)); err != nil {
		report("list BMHs in %s: %v", namespace, err)
	} else {
		for i := range bmhs.Items {
			lceStripAndDelete(t, ctx, c, &bmhs.Items[i], report)
		}
	}
	hfcs := &bmov1alpha1.HostFirmwareComponentsList{}
	if err := c.List(ctx, hfcs, client.InNamespace(namespace)); err != nil {
		report("list HFCs in %s: %v", namespace, err)
	} else {
		for i := range hfcs.Items {
			lceStripAndDelete(t, ctx, c, &hfcs.Items[i], report)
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
			lceStripAndDelete(t, ctx, c, &list.Items[i], report)
		}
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
			Labels:    map[string]string{lceSuiteLabel: lceSuiteValue},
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

func lceRestoreState(t *testing.T, cfg lceConfig, c client.Client, fail bool) {
	t.Helper()
	report := lceReport(t, fail)
	ctx := context.Background()
	state := &corev1.ConfigMap{}
	if err := c.Get(ctx, types.NamespacedName{Name: lceStateConfigMap, Namespace: cfg.dpfNamespace}, state); err != nil {
		if !apierrors.IsNotFound(err) {
			report("get state ConfigMap: %v", err)
		}
		return
	}
	if state.Labels[lceSuiteLabel] != lceSuiteValue {
		report("state ConfigMap %s is not owned by this suite", lceStateConfigMap)
		return
	}
	wasSet, err := strconv.ParseBool(state.Data["wasSet"])
	if err != nil {
		report("parse state wasSet: %v", err)
		return
	}
	value, err := strconv.ParseBool(state.Data["value"])
	if err != nil {
		report("parse state value: %v", err)
		return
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
		return
	}
	if err := c.Delete(ctx, state); err != nil && !apierrors.IsNotFound(err) {
		report("delete state ConfigMap: %v", err)
	}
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
