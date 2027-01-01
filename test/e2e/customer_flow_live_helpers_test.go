package e2e

import (
	"context"
	"fmt"
	"testing"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	dpuprovisioningv1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	"github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	utilrand "k8s.io/apimachinery/pkg/util/rand"
	"k8s.io/client-go/util/retry"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	operatorv1alpha1 "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/api/v1alpha1"
)

const (
	lceBMHDPUNodeAnnotation = "host.dpu.hcp.io/dpu-node"
	lceInfraEnvLabel        = "infraenvs.agent-install.openshift.io"
	lceSuiteLabel           = "e2e-cust-suite"
	lceSuiteValue           = "customer-flow"
	lceRunLabel             = "e2e-cust-run"
	lceTrue                 = "true"
)

func (f *lceFixture) labels() map[string]string {
	return map[string]string{
		lceSuiteLabel: lceSuiteValue,
		lceRunLabel:   f.cfg.runID,
	}
}

var (
	lceAgentGVK = schema.GroupVersionKind{
		Group: "agent-install.openshift.io", Version: "v1beta1", Kind: "Agent",
	}
	lceMachineGVK = schema.GroupVersionKind{
		Group: "cluster.x-k8s.io", Version: "v1beta1", Kind: "Machine",
	}
	lceAgentMachineGVK = schema.GroupVersionKind{
		Group: "capi-provider.agent-install.openshift.io", Version: "v1beta1", Kind: "AgentMachine",
	}
)

type lceFixture struct {
	t            *testing.T
	g            *gomega.GomegaWithT
	cfg          lceConfig
	client       client.Client
	prefix       string
	createdNS    bool
	namespaceUID types.UID
}

func lceNewFixture(t *testing.T, cfg lceConfig, c client.Client) *lceFixture {
	t.Helper()
	f := &lceFixture{
		t:      t,
		g:      gomega.NewWithT(t),
		cfg:    cfg,
		client: c,
		prefix: fmt.Sprintf("e2e-cust-%s-", cfg.runID),
	}
	// Each subtest gets its own namespace so cleanup cannot race the next one.
	f.cfg.testNamespace = fmt.Sprintf("%s-%s", cfg.testNamespace, utilrand.String(5))
	t.Cleanup(f.cleanup)
	ctx := context.Background()

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
		Name:   f.cfg.testNamespace,
		Labels: f.labels(),
	}}
	if err := c.Create(ctx, ns); err != nil {
		if !apierrors.IsAlreadyExists(err) {
			t.Fatalf("create test namespace: %v", err)
		}
		existing := &corev1.Namespace{}
		if getErr := c.Get(ctx, types.NamespacedName{Name: f.cfg.testNamespace}, existing); getErr != nil {
			t.Fatalf("get existing test namespace: %v", getErr)
		}
		if existing.Labels[lceSuiteLabel] != lceSuiteValue || existing.Labels[lceRunLabel] != cfg.runID {
			t.Fatalf("namespace %s already exists and is not owned by this run", f.cfg.testNamespace)
		}
		f.namespaceUID = existing.UID
	} else {
		f.createdNS = true
		f.namespaceUID = ns.UID
	}

	lceEnsureMappingEnabled(t, cfg, c)
	return f
}

func (f *lceFixture) cleanup() {
	f.t.Helper()
	ctx := context.Background()
	report := func(format string, args ...any) { f.t.Logf(format, args...) }
	lceCleanupDPFObjects(f.t, ctx, f.client, f.cfg, false, report)
	if f.createdNS {
		lceCleanupNamespacedObjects(f.t, ctx, f.client, f.cfg.testNamespace, f.namespaceUID, report)
		lceDeleteNamespace(f.t, ctx, f.client, f.cfg.testNamespace, f.namespaceUID, report)
	}
}

func (f *lceFixture) newDevice(name, serial string, ready bool) *dpuprovisioningv1.DPUDevice {
	f.t.Helper()
	labels := f.labels()
	labels[dpuprovisioningv1.DPUDeviceLabelSkipHWProvisioning] = lceTrue
	device := &dpuprovisioningv1.DPUDevice{
		ObjectMeta: metav1.ObjectMeta{
			Name:      f.prefix + name,
			Namespace: f.cfg.dpfNamespace,
			Labels:    labels,
		},
		Spec: dpuprovisioningv1.DPUDeviceSpec{SerialNumber: serial},
	}
	f.g.Expect(f.client.Create(context.Background(), device)).To(gomega.Succeed())
	if ready {
		f.setDeviceReady(device, serial)
	}
	return device
}

func (f *lceFixture) setDeviceReady(device *dpuprovisioningv1.DPUDevice, serial string) {
	f.t.Helper()
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		latest := &dpuprovisioningv1.DPUDevice{}
		if err := f.client.Get(context.Background(), client.ObjectKeyFromObject(device), latest); err != nil {
			return err
		}
		if device.UID != "" && latest.UID != device.UID {
			return fmt.Errorf("DPUDevice %s was replaced", device.Name)
		}
		latest.Status.SerialNumber = ptr.To(serial)
		latest.Status.DPUMode = dpuprovisioningv1.DpuMode
		latest.Status.Conditions = []metav1.Condition{{
			Type:               string(dpuprovisioningv1.ConditionDpuDeviceReady),
			Status:             metav1.ConditionTrue,
			Reason:             "Ready",
			LastTransitionTime: metav1.Now(),
		}}
		return f.client.Status().Update(context.Background(), latest)
	})
	f.g.Expect(err).NotTo(gomega.HaveOccurred())
}

func (f *lceFixture) newNode(name string, devices ...string) *dpuprovisioningv1.DPUNode {
	f.t.Helper()
	lceAssertDPUSetSafety(f.t, f.cfg, f.client)
	node := &dpuprovisioningv1.DPUNode{
		ObjectMeta: metav1.ObjectMeta{
			Name:      f.prefix + name,
			Namespace: f.cfg.dpfNamespace,
			Labels:    f.labels(),
		},
		Spec: dpuprovisioningv1.DPUNodeSpec{},
	}
	for _, device := range devices {
		node.Spec.DPUs = append(node.Spec.DPUs, dpuprovisioningv1.DPURef{Name: device})
	}
	f.g.Expect(f.client.Create(context.Background(), node)).To(gomega.Succeed())
	return node
}

func (f *lceFixture) newBMH(name string, annotations map[string]string) *bmov1alpha1.BareMetalHost {
	f.t.Helper()
	bmh := &bmov1alpha1.BareMetalHost{
		ObjectMeta: metav1.ObjectMeta{
			Name:        f.prefix + name,
			Namespace:   f.cfg.testNamespace,
			Labels:      f.labels(),
			Annotations: annotations,
		},
	}
	f.g.Expect(f.client.Create(context.Background(), bmh)).To(gomega.Succeed())
	return bmh
}

func (f *lceFixture) newHFC(bmhName, serial string) *bmov1alpha1.HostFirmwareComponents {
	f.t.Helper()
	bmh := &bmov1alpha1.BareMetalHost{}
	f.g.Expect(f.client.Get(context.Background(),
		types.NamespacedName{Name: bmhName, Namespace: f.cfg.testNamespace}, bmh)).To(gomega.Succeed())
	hfc := &bmov1alpha1.HostFirmwareComponents{
		ObjectMeta: metav1.ObjectMeta{
			Name:      bmhName,
			Namespace: f.cfg.testNamespace,
			Labels:    f.labels(),
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: bmov1alpha1.GroupVersion.String(),
				Kind:       "BareMetalHost",
				Name:       bmhName,
				UID:        bmh.UID,
			}},
		},
		Spec: bmov1alpha1.HostFirmwareComponentsSpec{
			Updates: []bmov1alpha1.FirmwareUpdate{},
		},
	}
	f.g.Expect(f.client.Create(context.Background(), hfc)).To(gomega.Succeed())
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		latest := &bmov1alpha1.HostFirmwareComponents{}
		if err := f.client.Get(context.Background(), client.ObjectKeyFromObject(hfc), latest); err != nil {
			return err
		}
		latest.Status.Components = []bmov1alpha1.FirmwareComponentStatus{
			{Component: "bmc"},
			{Component: "bios"},
			{Component: "nic:" + serial},
		}
		return f.client.Status().Update(context.Background(), latest)
	})
	f.g.Expect(err).NotTo(gomega.HaveOccurred())
	return hfc
}

func (f *lceFixture) newAgent(name, bmhName, cluster, agentMachine string) *unstructured.Unstructured {
	f.t.Helper()
	agent := &unstructured.Unstructured{Object: map[string]any{}}
	agent.SetGroupVersionKind(lceAgentGVK)
	agent.SetNamespace(f.cfg.testNamespace)
	agent.SetName(f.prefix + name)
	agentLabels := f.labels()
	agentLabels["agent-install.openshift.io/bmh"] = bmhName
	agentLabels["agentMachineRef"] = agentMachine
	agent.SetLabels(agentLabels)
	agent.SetAnnotations(map[string]string{"agentMachineRefNamespace": f.cfg.testNamespace})
	agent.Object["spec"] = map[string]any{
		"approved": true,
		"role":     "worker",
		"clusterDeploymentName": map[string]any{
			"name":      cluster,
			"namespace": f.cfg.testNamespace,
		},
	}
	f.g.Expect(f.client.Create(context.Background(), agent)).To(gomega.Succeed())
	return agent
}

func (f *lceFixture) newMachine(name, agentName, agentMachine, node string) *unstructured.Unstructured {
	f.t.Helper()
	machine := &unstructured.Unstructured{Object: map[string]any{}}
	machine.SetGroupVersionKind(lceMachineGVK)
	machine.SetNamespace(f.cfg.testNamespace)
	machine.SetName(f.prefix + name)
	machine.SetLabels(f.labels())
	machine.Object["spec"] = map[string]any{
		"clusterName": "e2e-customer-cluster",
		"bootstrap":   map[string]any{},
		"providerID":  "agent://" + agentName,
		"infrastructureRef": map[string]any{
			"apiVersion": lceAgentMachineGVK.GroupVersion().String(),
			"kind":       lceAgentMachineGVK.Kind,
			"namespace":  f.cfg.testNamespace,
			"name":       agentMachine,
		},
	}
	f.g.Expect(f.client.Create(context.Background(), machine)).To(gomega.Succeed())
	f.setMachineNode(machine, node)
	return machine
}

func (f *lceFixture) setAgentCluster(agent *unstructured.Unstructured, cluster string) {
	f.t.Helper()
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		latest := &unstructured.Unstructured{Object: map[string]any{}}
		latest.SetGroupVersionKind(lceAgentGVK)
		if err := f.client.Get(context.Background(), client.ObjectKeyFromObject(agent), latest); err != nil {
			return err
		}
		if cluster == "" {
			unstructured.RemoveNestedField(latest.Object, "spec", "clusterDeploymentName", "name")
		} else if err := unstructured.SetNestedField(
			latest.Object, cluster, "spec", "clusterDeploymentName", "name",
		); err != nil {
			return err
		}
		return f.client.Update(context.Background(), latest)
	})
	f.g.Expect(err).NotTo(gomega.HaveOccurred())
}

func (f *lceFixture) setMachineNode(machine *unstructured.Unstructured, node string) {
	f.t.Helper()
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		latest := &unstructured.Unstructured{Object: map[string]any{}}
		latest.SetGroupVersionKind(lceMachineGVK)
		if err := f.client.Get(context.Background(), client.ObjectKeyFromObject(machine), latest); err != nil {
			return err
		}
		if node == "" {
			unstructured.RemoveNestedField(latest.Object, "status", "nodeRef")
		} else if err := unstructured.SetNestedField(latest.Object, node, "status", "nodeRef", "name"); err != nil {
			return err
		}
		return f.client.Status().Update(context.Background(), latest)
	})
	f.g.Expect(err).NotTo(gomega.HaveOccurred())
}

func (f *lceFixture) setBMHAnnotation(bmhName, key, value string) {
	f.t.Helper()
	patch := fmt.Sprintf(`{"metadata":{"annotations":{%q:%q}}}`, key, value)
	bmh := &bmov1alpha1.BareMetalHost{ObjectMeta: metav1.ObjectMeta{
		Name: bmhName, Namespace: f.cfg.testNamespace,
	}}
	f.g.Expect(f.client.Patch(context.Background(), bmh,
		client.RawPatch(types.MergePatchType, []byte(patch)))).To(gomega.Succeed())
}

func (f *lceFixture) removeBMHAnnotation(bmhName, key string) {
	f.t.Helper()
	patch := fmt.Sprintf(`{"metadata":{"annotations":{%q:null}}}`, key)
	bmh := &bmov1alpha1.BareMetalHost{ObjectMeta: metav1.ObjectMeta{
		Name: bmhName, Namespace: f.cfg.testNamespace,
	}}
	f.g.Expect(f.client.Patch(context.Background(), bmh,
		client.RawPatch(types.MergePatchType, []byte(patch)))).To(gomega.Succeed())
}

func (f *lceFixture) addInfraEnvLabel(bmhName, infraEnv string) {
	f.t.Helper()
	f.waitForRealDPU()
	patch := fmt.Sprintf(`{"metadata":{"labels":{%q:%q}}}`, lceInfraEnvLabel, infraEnv)
	bmh := &bmov1alpha1.BareMetalHost{ObjectMeta: metav1.ObjectMeta{
		Name: bmhName, Namespace: f.cfg.testNamespace,
	}}
	f.g.Expect(f.client.Patch(context.Background(), bmh,
		client.RawPatch(types.MergePatchType, []byte(patch)))).To(gomega.Succeed())
}

func (f *lceFixture) expectBMHLabel(bmhName, key, value string) {
	f.t.Helper()
	f.g.Eventually(func(g gomega.Gomega) {
		bmh := &bmov1alpha1.BareMetalHost{}
		g.Expect(f.client.Get(context.Background(),
			types.NamespacedName{Name: bmhName, Namespace: f.cfg.testNamespace}, bmh)).To(gomega.Succeed())
		g.Expect(bmh.Labels).To(gomega.HaveKeyWithValue(key, value))
	}, f.cfg.timeout, f.cfg.interval).Should(gomega.Succeed())
}

func (f *lceFixture) delete(obj client.Object) {
	f.t.Helper()
	ctx := context.Background()
	originalUID := obj.GetUID()
	latest := obj.DeepCopyObject().(client.Object)
	if err := f.client.Get(ctx, client.ObjectKeyFromObject(obj), latest); err != nil {
		if apierrors.IsNotFound(err) {
			return
		}
		f.t.Fatalf("get %T %s before delete: %v", obj, obj.GetName(), err)
	}
	if originalUID != "" && latest.GetUID() != originalUID {
		f.t.Fatalf("%T %s was replaced before delete", obj, obj.GetName())
	}
	uid, resourceVersion := latest.GetUID(), latest.GetResourceVersion()
	if err := f.client.Delete(ctx, latest, client.Preconditions{
		UID: &uid, ResourceVersion: &resourceVersion,
	}); err != nil && !apierrors.IsNotFound(err) {
		f.t.Fatalf("delete %T %s: %v", obj, obj.GetName(), err)
	}
}

func (f *lceFixture) mapping(g gomega.Gomega, device string) *operatorv1alpha1.DPUHostMapping {
	f.t.Helper()
	obj := &operatorv1alpha1.DPUHostMapping{}
	g.Expect(f.client.Get(context.Background(),
		types.NamespacedName{Name: lceMappingName(device), Namespace: f.cfg.dpfNamespace}, obj)).To(gomega.Succeed())
	return obj
}

func (f *lceFixture) expectMapping(device, bmh, cluster, node string, status metav1.ConditionStatus, reason string) {
	f.t.Helper()
	f.g.Eventually(func(g gomega.Gomega) {
		obj := f.mapping(g, device)
		mapped := lceCondition(obj, operatorv1alpha1.DPUHostMappingConditionMapped)
		g.Expect(mapped).NotTo(gomega.BeNil())
		g.Expect(mapped.Status).To(gomega.Equal(status))
		g.Expect(mapped.Reason).To(gomega.Equal(reason))
		if bmh == "" {
			g.Expect(obj.Status.BareMetalHostRef).To(gomega.BeNil())
		} else {
			g.Expect(obj.Status.BareMetalHostRef).NotTo(gomega.BeNil())
			g.Expect(obj.Status.BareMetalHostRef.Name).To(gomega.Equal(bmh))
		}
		g.Expect(obj.Status.Cluster).To(gomega.Equal(cluster))
		g.Expect(obj.Status.TenantNodeName).To(gomega.Equal(node))
	}, f.cfg.timeout, f.cfg.interval).Should(gomega.Succeed())
}

func (f *lceFixture) waitForRealDPU() {
	f.t.Helper()
	if f.cfg.realDPU == "" {
		return
	}
	f.g.Eventually(func(g gomega.Gomega) {
		dpu := &dpuprovisioningv1.DPU{}
		g.Expect(f.client.Get(context.Background(),
			types.NamespacedName{Name: f.cfg.realDPU, Namespace: f.cfg.dpfNamespace}, dpu)).To(gomega.Succeed())
		g.Expect(dpu.Status.Phase).To(gomega.Equal(dpuprovisioningv1.DPUReady))
	}, f.cfg.timeout, f.cfg.interval).Should(gomega.Succeed())
}
