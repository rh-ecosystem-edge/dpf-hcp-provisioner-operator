package e2e

import (
	"context"
	"fmt"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	provisioningv1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	utilrand "k8s.io/apimachinery/pkg/util/rand"
	"k8s.io/client-go/util/retry"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	ztAssistedFlowSuiteLabel  = "e2e-zt-assisted-flow-suite"
	ztAssistedFlowSuiteValue  = "zt-assisted-flow"
	ztAssistedFlowRunLabel    = "e2e-zt-assisted-flow-run"
	ztAssistedFlowTrue        = "true"
	ztAssistedFlowReasonReady = "Ready"
)

// The operator CRDs are handled as unstructured objects so this suite does not
// depend on an unreleased operator module revision.
var (
	ztAssistedFlowBMHGVK = schema.GroupVersionKind{
		Group: "metal3.io", Version: "v1alpha1", Kind: "BareMetalHost",
	}
	ztAssistedFlowHFCGVK = schema.GroupVersionKind{
		Group: "metal3.io", Version: "v1alpha1", Kind: "HostFirmwareComponents",
	}
	ztAssistedFlowMappingGVK = schema.GroupVersionKind{
		Group: "provisioning.dpu.hcp.io", Version: "v1alpha1", Kind: "DPUHostMapping",
	}
	ztAssistedFlowConfigGVK = schema.GroupVersionKind{
		Group: "provisioning.dpu.hcp.io", Version: "v1alpha1", Kind: "DPFHCPProvisionerConfig",
	}
	ztAssistedFlowAgentGVK = schema.GroupVersionKind{
		Group: "agent-install.openshift.io", Version: "v1beta1", Kind: "Agent",
	}
	ztAssistedFlowMachineGVK = schema.GroupVersionKind{
		Group: "cluster.x-k8s.io", Version: "v1beta1", Kind: "Machine",
	}
	ztAssistedFlowAgentMachineGVK = schema.GroupVersionKind{
		Group: "capi-provider.agent-install.openshift.io", Version: "v1beta1", Kind: "AgentMachine",
	}
)

// ztAssistedFlowMappingFeatureEnabled reports whether DPU host mapping is
// enabled in the DPFHCPProvisionerConfig. The operator defaults the feature to
// enabled when spec.dpuHostMappingEnabled is unset.
func ztAssistedFlowMappingFeatureEnabled(config *unstructured.Unstructured) (bool, error) {
	enabled, found, err := unstructured.NestedBool(config.Object, "spec", "dpuHostMappingEnabled")
	if err != nil {
		return false, err
	}
	if !found {
		return true, nil
	}
	return enabled, nil
}

// ztAssistedFlowPreflight verifies that the hub can run the synthetic suite. It
// never changes shared configuration: the AWS job's operator install provides
// the DPUHostMapping CRD and enables the feature before the suite starts.
func ztAssistedFlowPreflight(cfg ztAssistedFlowConfig, c client.Client) {
	GinkgoHelper()
	ctx := context.Background()

	verifyHostMappingCRDs()

	config := &unstructured.Unstructured{}
	config.SetGroupVersionKind(ztAssistedFlowConfigGVK)
	err := c.Get(ctx, types.NamespacedName{Name: "default"}, config)
	if apierrors.IsNotFound(err) {
		// The operator defaults dpuHostMappingEnabled to true when the
		// DPFHCPProvisionerConfig does not exist.
	} else {
		Expect(err).NotTo(HaveOccurred(), "get DPFHCPProvisionerConfig/default")
		enabled, err := ztAssistedFlowMappingFeatureEnabled(config)
		Expect(err).NotTo(HaveOccurred(), "read spec.dpuHostMappingEnabled")
		Expect(enabled).To(BeTrue(),
			"DPU host mapping is disabled in DPFHCPProvisionerConfig/default; "+
				"set spec.dpuHostMappingEnabled to true before running the host-mapping suite")
	}

	mappings := &unstructured.UnstructuredList{}
	mappings.SetGroupVersionKind(ztAssistedFlowMappingGVK.GroupVersion().WithKind("DPUHostMappingList"))
	Expect(c.List(ctx, mappings, client.InNamespace(cfg.dpfNamespace))).To(Succeed(),
		"list DPUHostMappings; the DPUHostMapping CRD must be installed")
}

type ztAssistedFlowFixture struct {
	cfg               ztAssistedFlowConfig
	client            client.Client
	prefix            string
	namespace         string
	namespaceUID      types.UID
	createdNS         bool
	extraNamespaces   []string
	extraNamespaceUID map[string]types.UID
}

// ztAssistedFlowBMHObject builds the BareMetalHost shape written by
// metal3-io/baremetal-operator (apis/metal3.io/v1alpha1/baremetalhost_types.go).
// BMO keeps the desired power state in spec.online and the BMC endpoint plus
// its credential reference in spec.bmc.
func ztAssistedFlowBMHObject(
	namespace, name string, labelMap, annotations map[string]string,
) *unstructured.Unstructured {
	bmh := &unstructured.Unstructured{}
	bmh.SetGroupVersionKind(ztAssistedFlowBMHGVK)
	bmh.SetName(name)
	bmh.SetNamespace(namespace)
	bmh.SetLabels(labelMap)
	bmh.SetAnnotations(annotations)
	bmh.Object["spec"] = map[string]any{
		"online": false,
		"bmc": map[string]any{
			"address":         "",
			"credentialsName": "",
		},
	}
	return bmh
}

// ztAssistedFlowHFCObject builds HostFirmwareComponents as BMO writes it
// (metal3-io/baremetal-operator apis/metal3.io/v1alpha1/hostfirmwarecomponents_types.go).
// BMO's owner reference is a non-controller reference to the BareMetalHost.
func ztAssistedFlowHFCObject(
	bmh *unstructured.Unstructured, labelMap map[string]string, components []any,
) *unstructured.Unstructured {
	hfc := &unstructured.Unstructured{}
	hfc.SetGroupVersionKind(ztAssistedFlowHFCGVK)
	hfc.SetName(bmh.GetName())
	hfc.SetNamespace(bmh.GetNamespace())
	hfc.SetLabels(labelMap)
	hfc.SetOwnerReferences([]metav1.OwnerReference{{
		APIVersion: ztAssistedFlowBMHGVK.GroupVersion().String(),
		Kind:       ztAssistedFlowBMHGVK.Kind,
		Name:       bmh.GetName(),
		UID:        bmh.GetUID(),
	}})
	hfc.Object["spec"] = map[string]any{"updates": []any{}}
	if components != nil {
		hfc.Object["status"] = map[string]any{"components": components}
	}
	return hfc
}

func ztAssistedFlowBMHOwnerRef(bmhName string, uid types.UID) metav1.OwnerReference {
	return metav1.OwnerReference{
		APIVersion: ztAssistedFlowBMHGVK.GroupVersion().String(),
		Kind:       ztAssistedFlowBMHGVK.Kind,
		Name:       bmhName,
		UID:        uid,
	}
}

// ztAssistedFlowAgentObject builds the Agent shape written by
// openshift/assisted-service. The BMH and AgentMachine links live in labels
// and the agentMachineRefNamespace annotation; the tenant binding is
// spec.clusterDeploymentName.
func ztAssistedFlowAgentObject(
	namespace, name, bmhName, cluster, agentMachine string, labelMap map[string]string,
) *unstructured.Unstructured {
	agent := &unstructured.Unstructured{Object: map[string]any{}}
	agent.SetGroupVersionKind(ztAssistedFlowAgentGVK)
	agent.SetNamespace(namespace)
	agent.SetName(name)
	agentLabels := make(map[string]string, len(labelMap)+2)
	for key, value := range labelMap {
		agentLabels[key] = value
	}
	agentLabels["agent-install.openshift.io/bmh"] = bmhName
	agentLabels["agentMachineRef"] = agentMachine
	agent.SetLabels(agentLabels)
	agent.SetAnnotations(map[string]string{"agentMachineRefNamespace": namespace})
	agent.Object["spec"] = map[string]any{
		"approved": true,
		"role":     "worker",
		"clusterDeploymentName": map[string]any{
			"name":      cluster,
			"namespace": namespace,
		},
	}
	return agent
}

// ztAssistedFlowMachineObject builds the Machine shape written by
// openshift/cluster-api-provider-agent (cluster.x-k8s.io/v1beta1 Machine).
// providerID uses the agent:// scheme and infrastructureRef points at the
// AgentMachine. The optional node argument sets status.nodeRef for the
// synthetic tenant node.
func ztAssistedFlowMachineObject(
	namespace, name, agentName, agentMachine, providerID string, node ...string,
) *unstructured.Unstructured {
	machine := &unstructured.Unstructured{Object: map[string]any{}}
	machine.SetGroupVersionKind(ztAssistedFlowMachineGVK)
	machine.SetNamespace(namespace)
	machine.SetName(name)
	if providerID == "" {
		providerID = "agent://" + agentName
	}
	machine.Object["spec"] = map[string]any{
		"clusterName": "e2e-zt-assisted-cluster",
		"bootstrap":   map[string]any{},
		"providerID":  providerID,
		"infrastructureRef": map[string]any{
			"apiVersion": ztAssistedFlowAgentMachineGVK.GroupVersion().String(),
			"kind":       ztAssistedFlowAgentMachineGVK.Kind,
			"namespace":  namespace,
			"name":       agentMachine,
		},
	}
	if len(node) > 0 && node[0] != "" {
		machine.Object["status"] = map[string]any{
			"nodeRef": map[string]any{"name": node[0]},
		}
	}
	return machine
}

func newZTAssistedFlowFixture(cfg ztAssistedFlowConfig, c client.Client) *ztAssistedFlowFixture {
	GinkgoHelper()
	f := &ztAssistedFlowFixture{
		cfg:               cfg,
		client:            c,
		prefix:            fmt.Sprintf("e2e-zt-%s-", cfg.runID),
		namespace:         fmt.Sprintf("%s-%s", cfg.testNamespace, utilrand.String(5)),
		extraNamespaceUID: make(map[string]types.UID),
	}

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
		Name:   f.namespace,
		Labels: ztAssistedFlowLabels(cfg.runID),
	}}
	err := c.Create(context.Background(), ns)
	if apierrors.IsAlreadyExists(err) {
		existing := &corev1.Namespace{}
		Expect(c.Get(context.Background(), types.NamespacedName{Name: f.namespace}, existing)).To(Succeed())
		Expect(existing.Labels[ztAssistedFlowSuiteLabel]).To(Equal(ztAssistedFlowSuiteValue),
			"namespace %s already exists and is not owned by this suite", f.namespace)
		Expect(existing.Labels[ztAssistedFlowRunLabel]).To(Equal(cfg.runID),
			"namespace %s already exists and is not owned by this run", f.namespace)
		f.namespaceUID = existing.UID
	} else {
		Expect(err).NotTo(HaveOccurred(), "create test namespace")
		f.createdNS = true
		f.namespaceUID = ns.UID
	}

	DeferCleanup(f.cleanup)
	return f
}

func (f *ztAssistedFlowFixture) labels() map[string]string {
	return ztAssistedFlowLabels(f.cfg.runID)
}

// newExtraNamespace creates a namespace owned by this suite and records it so
// fixture cleanup deletes it. The name is prefixed like the other synthetic
// resources so it stays unique to this run.
func (f *ztAssistedFlowFixture) newExtraNamespace(name string) string {
	GinkgoHelper()
	ctx := context.Background()
	namespace := f.prefix + name
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
		Name:   namespace,
		Labels: f.labels(),
	}}
	err := f.client.Create(ctx, ns)
	if apierrors.IsAlreadyExists(err) {
		existing := &corev1.Namespace{}
		Expect(f.client.Get(ctx, types.NamespacedName{Name: namespace}, existing)).To(Succeed())
		Expect(existing.Labels[ztAssistedFlowSuiteLabel]).To(Equal(ztAssistedFlowSuiteValue),
			"namespace %s already exists and is not owned by this suite", namespace)
		Expect(existing.Labels[ztAssistedFlowRunLabel]).To(Equal(f.cfg.runID),
			"namespace %s already exists and is not owned by this run", namespace)
		f.extraNamespaceUID[namespace] = existing.UID
	} else {
		Expect(err).NotTo(HaveOccurred(), "create extra namespace")
		f.extraNamespaceUID[namespace] = ns.UID
	}
	f.extraNamespaces = append(f.extraNamespaces, namespace)
	return namespace
}

func (f *ztAssistedFlowFixture) cleanup() {
	GinkgoHelper()
	ctx := context.Background()
	var errs []string
	report := func(format string, args ...any) {
		errs = append(errs, fmt.Sprintf(format, args...))
	}

	cleanupZTAssistedFlowDPFObjects(f.cfg, ctx, f.client, report)
	cleanupZTAssistedFlowNamespacedObjects(ctx, f.client, f.namespace, f.namespaceUID, report)
	if f.createdNS {
		deleteZTAssistedFlowNamespace(ctx, f.client, f.namespace, f.namespaceUID, report)
	}
	for _, namespace := range f.extraNamespaces {
		uid := f.extraNamespaceUID[namespace]
		cleanupZTAssistedFlowNamespacedObjects(ctx, f.client, namespace, uid, report)
		deleteZTAssistedFlowNamespace(ctx, f.client, namespace, uid, report)
	}
	for _, err := range errs {
		GinkgoWriter.Printf("zt-assisted-flow cleanup: %s\n", err)
	}
}

func (f *ztAssistedFlowFixture) newDevice(name, serial string, ready bool) *provisioningv1.DPUDevice {
	GinkgoHelper()
	deviceLabels := f.labels()
	deviceLabels[provisioningv1.DPUDeviceLabelSkipHWProvisioning] = ztAssistedFlowTrue
	device := &provisioningv1.DPUDevice{
		ObjectMeta: metav1.ObjectMeta{
			Name:      f.prefix + name,
			Namespace: f.cfg.dpfNamespace,
			Labels:    deviceLabels,
		},
		Spec: provisioningv1.DPUDeviceSpec{SerialNumber: serial},
	}
	Expect(f.client.Create(context.Background(), device)).To(Succeed())
	if ready {
		f.setDeviceReady(device, serial)
	}
	return device
}

func (f *ztAssistedFlowFixture) updateDeviceStatus(
	device *provisioningv1.DPUDevice,
	mutate func(*provisioningv1.DPUDeviceStatus),
) {
	GinkgoHelper()
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		latest := &provisioningv1.DPUDevice{}
		if err := f.client.Get(context.Background(), client.ObjectKeyFromObject(device), latest); err != nil {
			return err
		}
		if device.UID != "" && latest.UID != device.UID {
			return fmt.Errorf("DPUDevice %s was replaced", device.Name)
		}
		mutate(&latest.Status)
		return f.client.Status().Update(context.Background(), latest)
	})
	Expect(err).NotTo(HaveOccurred(), "update DPUDevice %s status", device.Name)
}

func (f *ztAssistedFlowFixture) setDeviceReady(device *provisioningv1.DPUDevice, serial string) {
	GinkgoHelper()
	f.updateDeviceStatus(device, func(status *provisioningv1.DPUDeviceStatus) {
		status.SerialNumber = ptr.To(serial)
		status.DPUMode = provisioningv1.DpuMode
		status.Conditions = []metav1.Condition{{
			Type:               string(provisioningv1.ConditionDpuDeviceReady),
			Status:             metav1.ConditionTrue,
			Reason:             ztAssistedFlowReasonReady,
			LastTransitionTime: metav1.Now(),
		}}
	})
}

func (f *ztAssistedFlowFixture) setDeviceObservedSerial(device *provisioningv1.DPUDevice, serial string) {
	GinkgoHelper()
	f.updateDeviceStatus(device, func(status *provisioningv1.DPUDeviceStatus) {
		status.SerialNumber = ptr.To(serial)
	})
}

func (f *ztAssistedFlowFixture) clearDeviceObservedSerial(device *provisioningv1.DPUDevice) {
	GinkgoHelper()
	f.updateDeviceStatus(device, func(status *provisioningv1.DPUDeviceStatus) {
		status.SerialNumber = nil
	})
}

// setDeviceReadyCondition sets the Ready condition without changing the
// observed serial, so readiness and serial evidence can be tested apart.
func (f *ztAssistedFlowFixture) setDeviceReadyCondition(
	device *provisioningv1.DPUDevice,
	status metav1.ConditionStatus,
) {
	GinkgoHelper()
	reason := "NotReady"
	if status == metav1.ConditionTrue {
		reason = ztAssistedFlowReasonReady
	}
	f.updateDeviceStatus(device, func(deviceStatus *provisioningv1.DPUDeviceStatus) {
		deviceStatus.DPUMode = provisioningv1.DpuMode
		deviceStatus.Conditions = []metav1.Condition{{
			Type:               string(provisioningv1.ConditionDpuDeviceReady),
			Status:             status,
			Reason:             reason,
			LastTransitionTime: metav1.Now(),
		}}
	})
}

func (f *ztAssistedFlowFixture) newNode(name string, devices ...string) *provisioningv1.DPUNode {
	GinkgoHelper()
	assertZTAssistedFlowDPUSetSafety(f.cfg, f.client)
	node := &provisioningv1.DPUNode{
		ObjectMeta: metav1.ObjectMeta{
			Name:      f.prefix + name,
			Namespace: f.cfg.dpfNamespace,
			Labels:    f.labels(),
		},
	}
	for _, device := range devices {
		node.Spec.DPUs = append(node.Spec.DPUs, provisioningv1.DPURef{Name: device})
	}
	Expect(f.client.Create(context.Background(), node)).To(Succeed())
	return node
}

func (f *ztAssistedFlowFixture) addNodeDevice(node *provisioningv1.DPUNode, device string) {
	GinkgoHelper()
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		latest := &provisioningv1.DPUNode{}
		if err := f.client.Get(context.Background(), client.ObjectKeyFromObject(node), latest); err != nil {
			return err
		}
		for _, ref := range latest.Spec.DPUs {
			if ref.Name == device {
				return nil
			}
		}
		latest.Spec.DPUs = append(latest.Spec.DPUs, provisioningv1.DPURef{Name: device})
		return f.client.Update(context.Background(), latest)
	})
	Expect(err).NotTo(HaveOccurred(), "add device %s to DPUNode %s", device, node.Name)
}

func (f *ztAssistedFlowFixture) newBMH(name string, annotations map[string]string) *unstructured.Unstructured {
	GinkgoHelper()
	bmh := ztAssistedFlowBMHObject(f.namespace, f.prefix+name, f.labels(), annotations)
	Expect(f.client.Create(context.Background(), bmh)).To(Succeed())
	return bmh
}

func ztAssistedFlowNICComponents(serial string) []any {
	return []any{
		map[string]any{"component": "bmc", "initialVersion": ""},
		map[string]any{"component": "bios", "initialVersion": ""},
		map[string]any{"component": "nic:" + serial, "initialVersion": ""},
	}
}

func (f *ztAssistedFlowFixture) newHFC(bmhName, serial string) *unstructured.Unstructured {
	GinkgoHelper()
	return f.newHFCWithComponents(bmhName, ztAssistedFlowNICComponents(serial))
}

func (f *ztAssistedFlowFixture) newHFCWithComponents(
	bmhName string,
	components []any,
) *unstructured.Unstructured {
	GinkgoHelper()
	return f.newHFCWithOwnerReferences(bmhName, nil, components)
}

// newHFCWithOwnerReferences builds the HFC with explicit owner references.
// A nil slice keeps BMO's owner reference to the current BMH UID.
func (f *ztAssistedFlowFixture) newHFCWithOwnerReferences(
	bmhName string,
	ownerReferences []metav1.OwnerReference,
	components []any,
) *unstructured.Unstructured {
	GinkgoHelper()
	bmh := &unstructured.Unstructured{}
	bmh.SetGroupVersionKind(ztAssistedFlowBMHGVK)
	Expect(f.client.Get(context.Background(),
		ztAssistedFlowObjectKey(f.namespace, bmhName), bmh)).To(Succeed())

	hfc := ztAssistedFlowHFCObject(bmh, f.labels(), components)
	if ownerReferences != nil {
		hfc.SetOwnerReferences(ownerReferences)
	}
	Expect(f.client.Create(context.Background(), hfc)).To(Succeed())
	f.setHFCComponents(hfc.GetName(), components)
	return hfc
}

// setHFCComponents replaces status.components, which is the inventory the
// mapping controller indexes.
func (f *ztAssistedFlowFixture) setHFCComponents(hfcName string, components []any) {
	GinkgoHelper()
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		latest := &unstructured.Unstructured{}
		latest.SetGroupVersionKind(ztAssistedFlowHFCGVK)
		if err := f.client.Get(context.Background(),
			ztAssistedFlowObjectKey(f.namespace, hfcName), latest); err != nil {
			return err
		}
		if err := unstructured.SetNestedSlice(latest.Object, components, "status", "components"); err != nil {
			return err
		}
		return f.client.Status().Update(context.Background(), latest)
	})
	Expect(err).NotTo(HaveOccurred(), "publish firmware inventory for %s", hfcName)
}

// setHFCOwnerReferences replaces the HFC owner references. The live garbage
// collector removes a dangling stale UID reference when another owner is
// valid, so repairing the UID in place is not reliable.
func (f *ztAssistedFlowFixture) setHFCOwnerReferences(
	hfcName string,
	ownerReferences []metav1.OwnerReference,
) {
	GinkgoHelper()
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		hfc := &unstructured.Unstructured{}
		hfc.SetGroupVersionKind(ztAssistedFlowHFCGVK)
		if err := f.client.Get(context.Background(),
			ztAssistedFlowObjectKey(f.namespace, hfcName), hfc); err != nil {
			return err
		}
		hfc.SetOwnerReferences(ownerReferences)
		return f.client.Update(context.Background(), hfc)
	})
	Expect(err).NotTo(HaveOccurred(), "update HostFirmwareComponents %s owner references", hfcName)
}

func (f *ztAssistedFlowFixture) newAgent(name, bmhName, cluster, agentMachine string) *unstructured.Unstructured {
	GinkgoHelper()
	agent := ztAssistedFlowAgentObject(f.namespace, f.prefix+name, bmhName, cluster, agentMachine, f.labels())
	Expect(f.client.Create(context.Background(), agent)).To(Succeed())
	return agent
}

func (f *ztAssistedFlowFixture) newMachine(name, agentName, agentMachine, node string) *unstructured.Unstructured {
	GinkgoHelper()
	return f.newMachineInNamespace(f.namespace, name, agentName, agentMachine, node)
}

// newMachineInNamespace creates a Machine in the namespace that holds the
// AgentMachine reference. CAPA keeps Machines local to the infrastructure
// reference namespace, which can differ from the Agent's namespace.
func (f *ztAssistedFlowFixture) newMachineInNamespace(
	namespace, name, agentName, agentMachine, node string,
) *unstructured.Unstructured {
	GinkgoHelper()
	machine := ztAssistedFlowMachineObject(
		namespace, f.prefix+name, agentName, agentMachine, "agent://"+agentName, node,
	)
	machine.SetLabels(f.labels())
	Expect(f.client.Create(context.Background(), machine)).To(Succeed())
	f.setMachineNode(machine, node)
	return machine
}

func (f *ztAssistedFlowFixture) setAgentCluster(agent *unstructured.Unstructured, cluster string) {
	GinkgoHelper()
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		latest := &unstructured.Unstructured{}
		latest.SetGroupVersionKind(ztAssistedFlowAgentGVK)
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
	Expect(err).NotTo(HaveOccurred(), "update Agent %s cluster", agent.GetName())
}

// setAgentMachineRef updates the Agent label and annotation that point at the
// AgentMachine. Empty values remove the corresponding metadata.
func (f *ztAssistedFlowFixture) setAgentMachineRef(
	agent *unstructured.Unstructured,
	name, namespace string,
) {
	GinkgoHelper()
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		latest := &unstructured.Unstructured{}
		latest.SetGroupVersionKind(ztAssistedFlowAgentGVK)
		if err := f.client.Get(context.Background(), client.ObjectKeyFromObject(agent), latest); err != nil {
			return err
		}
		labelMap := latest.GetLabels()
		if labelMap == nil {
			labelMap = map[string]string{}
		}
		if name == "" {
			delete(labelMap, "agentMachineRef")
		} else {
			labelMap["agentMachineRef"] = name
		}
		latest.SetLabels(labelMap)
		annotations := latest.GetAnnotations()
		if annotations == nil {
			annotations = map[string]string{}
		}
		if namespace == "" {
			delete(annotations, "agentMachineRefNamespace")
		} else {
			annotations["agentMachineRefNamespace"] = namespace
		}
		latest.SetAnnotations(annotations)
		return f.client.Update(context.Background(), latest)
	})
	Expect(err).NotTo(HaveOccurred(), "update Agent %s agentMachineRef", agent.GetName())
}

// setAgentBMH updates the Agent label that links it to a BareMetalHost. An
// empty value removes the link.
func (f *ztAssistedFlowFixture) setAgentBMH(agent *unstructured.Unstructured, bmh string) {
	GinkgoHelper()
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		latest := &unstructured.Unstructured{}
		latest.SetGroupVersionKind(ztAssistedFlowAgentGVK)
		if err := f.client.Get(context.Background(), client.ObjectKeyFromObject(agent), latest); err != nil {
			return err
		}
		labelMap := latest.GetLabels()
		if labelMap == nil {
			labelMap = map[string]string{}
		}
		if bmh == "" {
			delete(labelMap, "agent-install.openshift.io/bmh")
		} else {
			labelMap["agent-install.openshift.io/bmh"] = bmh
		}
		latest.SetLabels(labelMap)
		return f.client.Update(context.Background(), latest)
	})
	Expect(err).NotTo(HaveOccurred(), "update Agent %s BMH label", agent.GetName())
}

func (f *ztAssistedFlowFixture) setMachineProviderID(
	machine *unstructured.Unstructured,
	providerID string,
) {
	GinkgoHelper()
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		latest := &unstructured.Unstructured{}
		latest.SetGroupVersionKind(ztAssistedFlowMachineGVK)
		if err := f.client.Get(context.Background(), client.ObjectKeyFromObject(machine), latest); err != nil {
			return err
		}
		if providerID == "" {
			unstructured.RemoveNestedField(latest.Object, "spec", "providerID")
		} else if err := unstructured.SetNestedField(
			latest.Object, providerID, "spec", "providerID",
		); err != nil {
			return err
		}
		return f.client.Update(context.Background(), latest)
	})
	Expect(err).NotTo(HaveOccurred(), "update Machine %s providerID", machine.GetName())
}

func (f *ztAssistedFlowFixture) setMachineNode(machine *unstructured.Unstructured, node string) {
	GinkgoHelper()
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		latest := &unstructured.Unstructured{}
		latest.SetGroupVersionKind(ztAssistedFlowMachineGVK)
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
	Expect(err).NotTo(HaveOccurred(), "update Machine %s node", machine.GetName())
}

func (f *ztAssistedFlowFixture) setBMHAnnotation(bmhName, key, value string) {
	GinkgoHelper()
	patch := fmt.Sprintf(`{"metadata":{"annotations":{%q:%q}}}`, key, value)
	f.patchBMH(bmhName, patch)
}

func (f *ztAssistedFlowFixture) removeBMHAnnotation(bmhName, key string) {
	GinkgoHelper()
	patch := fmt.Sprintf(`{"metadata":{"annotations":{%q:null}}}`, key)
	f.patchBMH(bmhName, patch)
}

func (f *ztAssistedFlowFixture) addInfraEnvLabel(bmhName, infraEnv string) {
	GinkgoHelper()
	patch := fmt.Sprintf(`{"metadata":{"labels":{%q:%q}}}`, ztAssistedFlowInfraEnvLabel, infraEnv)
	f.patchBMH(bmhName, patch)
}

func (f *ztAssistedFlowFixture) patchBMH(bmhName, patch string) {
	GinkgoHelper()
	bmh := &unstructured.Unstructured{}
	bmh.SetGroupVersionKind(ztAssistedFlowBMHGVK)
	bmh.SetName(bmhName)
	bmh.SetNamespace(f.namespace)
	Expect(f.client.Patch(context.Background(), bmh,
		client.RawPatch(types.MergePatchType, []byte(patch)))).To(Succeed())
}

func (f *ztAssistedFlowFixture) expectBMHLabel(bmhName, key, value string) {
	GinkgoHelper()
	Eventually(func(g Gomega) {
		bmh := &unstructured.Unstructured{}
		bmh.SetGroupVersionKind(ztAssistedFlowBMHGVK)
		g.Expect(f.client.Get(context.Background(),
			ztAssistedFlowObjectKey(f.namespace, bmhName), bmh)).To(Succeed())
		g.Expect(bmh.GetLabels()).To(HaveKeyWithValue(key, value))
	}).WithTimeout(f.cfg.timeout).WithPolling(f.cfg.interval).Should(Succeed())
}

func (f *ztAssistedFlowFixture) delete(obj client.Object) {
	GinkgoHelper()
	ctx := context.Background()
	originalUID := obj.GetUID()
	latest := obj.DeepCopyObject().(client.Object)
	if err := f.client.Get(ctx, client.ObjectKeyFromObject(obj), latest); err != nil {
		if apierrors.IsNotFound(err) {
			return
		}
		Fail(fmt.Sprintf("get %T %s before delete: %v", obj, obj.GetName(), err))
	}
	if originalUID != "" && latest.GetUID() != originalUID {
		Fail(fmt.Sprintf("%T %s was replaced before delete", obj, obj.GetName()))
	}
	uid, resourceVersion := latest.GetUID(), latest.GetResourceVersion()
	if err := f.client.Delete(ctx, latest, client.Preconditions{
		UID: &uid, ResourceVersion: &resourceVersion,
	}); err != nil && !apierrors.IsNotFound(err) {
		Fail(fmt.Sprintf("delete %T %s: %v", obj, obj.GetName(), err))
	}
}

// addFinalizer adds a test-owned finalizer so the object remains observable
// after deletion. Fixture cleanup strips it before deleting the namespace.
func (f *ztAssistedFlowFixture) addFinalizer(gvk schema.GroupVersionKind, name, finalizer string) {
	GinkgoHelper()
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		obj := &unstructured.Unstructured{}
		obj.SetGroupVersionKind(gvk)
		if err := f.client.Get(context.Background(),
			ztAssistedFlowObjectKey(f.namespace, name), obj); err != nil {
			return err
		}
		for _, existing := range obj.GetFinalizers() {
			if existing == finalizer {
				return nil
			}
		}
		obj.SetFinalizers(append(obj.GetFinalizers(), finalizer))
		return f.client.Update(context.Background(), obj)
	})
	Expect(err).NotTo(HaveOccurred(), "add finalizer to %s %s", gvk.Kind, name)
}

func (f *ztAssistedFlowFixture) expectTerminating(gvk schema.GroupVersionKind, name string) {
	GinkgoHelper()
	Eventually(func(g Gomega) {
		obj := &unstructured.Unstructured{}
		obj.SetGroupVersionKind(gvk)
		g.Expect(f.client.Get(context.Background(),
			ztAssistedFlowObjectKey(f.namespace, name), obj)).To(Succeed())
		g.Expect(obj.GetDeletionTimestamp().IsZero()).To(BeFalse(),
			"%s %s is not terminating", gvk.Kind, name)
	}).WithTimeout(f.cfg.timeout).WithPolling(f.cfg.interval).Should(Succeed())
}

func (f *ztAssistedFlowFixture) addBMHFinalizer(bmhName, finalizer string) {
	GinkgoHelper()
	f.addFinalizer(ztAssistedFlowBMHGVK, bmhName, finalizer)
}

func (f *ztAssistedFlowFixture) expectBMHTerminating(bmhName string) {
	GinkgoHelper()
	f.expectTerminating(ztAssistedFlowBMHGVK, bmhName)
}

func (f *ztAssistedFlowFixture) addHFCFinalizer(bmhName, finalizer string) {
	GinkgoHelper()
	f.addFinalizer(ztAssistedFlowHFCGVK, bmhName, finalizer)
}

func (f *ztAssistedFlowFixture) expectHFCTerminating(bmhName string) {
	GinkgoHelper()
	f.expectTerminating(ztAssistedFlowHFCGVK, bmhName)
}

func (f *ztAssistedFlowFixture) addAgentFinalizer(agentName, finalizer string) {
	GinkgoHelper()
	f.addFinalizer(ztAssistedFlowAgentGVK, agentName, finalizer)
}

func (f *ztAssistedFlowFixture) expectAgentTerminating(agentName string) {
	GinkgoHelper()
	f.expectTerminating(ztAssistedFlowAgentGVK, agentName)
}

func (f *ztAssistedFlowFixture) mapping(g Gomega, device string) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(ztAssistedFlowMappingGVK)
	g.Expect(f.client.Get(context.Background(),
		ztAssistedFlowObjectKey(f.cfg.dpfNamespace, ztAssistedFlowMappingName(device)), obj)).To(Succeed())
	return obj
}

func (f *ztAssistedFlowFixture) expectMapping(
	device, bmh, cluster, node string,
	status metav1.ConditionStatus,
	reason string,
) {
	GinkgoHelper()
	Eventually(func(g Gomega) {
		obj := f.mapping(g, device)
		mappedStatus, mappedReason, found := ztAssistedFlowCondition(obj, "Mapped")
		g.Expect(found).To(BeTrue(), "mapping %s has no Mapped condition", obj.GetName())
		g.Expect(mappedStatus).To(Equal(string(status)))
		g.Expect(mappedReason).To(Equal(reason))

		bmhName, _, _ := unstructured.NestedString(obj.Object, "status", "bareMetalHostRef", "name")
		actualCluster, _, _ := unstructured.NestedString(obj.Object, "status", "cluster")
		actualNode, _, _ := unstructured.NestedString(obj.Object, "status", "tenantNodeName")
		g.Expect(bmhName).To(Equal(bmh))
		g.Expect(actualCluster).To(Equal(cluster))
		g.Expect(actualNode).To(Equal(node))
	}).WithTimeout(f.cfg.timeout).WithPolling(f.cfg.interval).Should(Succeed())
}

func (f *ztAssistedFlowFixture) expectMappingDPUNode(device, dpuNode string) {
	GinkgoHelper()
	Eventually(func(g Gomega) {
		obj := f.mapping(g, device)
		actual, _, _ := unstructured.NestedString(obj.Object, "status", "dpuNodeName")
		g.Expect(actual).To(Equal(dpuNode))
	}).WithTimeout(f.cfg.timeout).WithPolling(f.cfg.interval).Should(Succeed())
}

func assertZTAssistedFlowDPUSetSafety(cfg ztAssistedFlowConfig, c client.Client) {
	GinkgoHelper()
	sets := &provisioningv1.DPUSetList{}
	Expect(c.List(context.Background(), sets, client.InNamespace(cfg.dpfNamespace))).To(Succeed())
	testLabels := map[string]string{
		ztAssistedFlowSuiteLabel: ztAssistedFlowSuiteValue,
		ztAssistedFlowRunLabel:   cfg.runID,
	}
	for _, set := range sets.Items {
		Expect(set.Spec.DPUNodeSelector).NotTo(BeNil(),
			"DPUSet %s selects every DPUNode; refusing to create test DPUNodes", set.Name)
		selector, err := metav1.LabelSelectorAsSelector(set.Spec.DPUNodeSelector)
		Expect(err).NotTo(HaveOccurred(), "DPUSet %s has an invalid DPUNodeSelector", set.Name)
		Expect(selector.Empty()).To(BeFalse(),
			"DPUSet %s has an empty DPUNodeSelector; refusing to create test DPUNodes", set.Name)
		Expect(selector.Matches(labels.Set(testLabels))).To(BeFalse(),
			"DPUSet %s would select the test DPUNodes; refusing to create them", set.Name)
		requirements, _ := selector.Requirements()
		for _, requirement := range requirements {
			Expect(requirement.Key()).NotTo(Equal("operator.dpu.nvidia.com/dpf-version"),
				"DPUSet %s selects on the DPF-managed version label; refusing to create test DPUNodes", set.Name)
		}
	}
}

func joinZTAssistedFlowErrors(errs []string) string {
	result := ""
	for i, err := range errs {
		if i > 0 {
			result += "\n"
		}
		result += err
	}
	return result
}
