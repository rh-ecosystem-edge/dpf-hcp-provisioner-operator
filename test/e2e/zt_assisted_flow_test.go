package e2e

import (
	"context"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	provisioningv1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	utilrand "k8s.io/apimachinery/pkg/util/rand"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	ztAssistedFlowBMHDPUNodeAnnotation = "host.dpu.hcp.io/dpu-node"
	ztAssistedFlowInfraEnvLabel        = "infraenvs.agent-install.openshift.io"
	ztAssistedFlowTestNamespacePrefix  = "dpf-zt-assisted-e2e"
	ztAssistedFlowTimeout              = 5 * time.Minute
	ztAssistedFlowInterval             = 2 * time.Second
	ztAssistedFlowRunIDLength          = 5
)

type ztAssistedFlowConfig struct {
	dpfNamespace  string
	testNamespace string
	timeout       time.Duration
	interval      time.Duration
	runID         string
}

func loadZTAssistedFlowConfig() ztAssistedFlowConfig {
	return ztAssistedFlowConfig{
		dpfNamespace:  dpfOperatorConfigNamespace,
		testNamespace: ztAssistedFlowTestNamespacePrefix,
		timeout:       ztAssistedFlowTimeout,
		interval:      ztAssistedFlowInterval,
		runID:         utilrand.String(ztAssistedFlowRunIDLength),
	}
}

var _ = Describe("ZT assisted flow", Label("host-mapping", "ocp-required"), Ordered, ContinueOnFailure, func() {
	var (
		testCfg ztAssistedFlowConfig
		c       client.Client
	)

	BeforeAll(func() {
		testCfg = loadZTAssistedFlowConfig()
		c = k8sClient

		DeferCleanup(func() {
			cleanupZTAssistedFlow(testCfg, c, true)
		})

		By("Checking the hub is ready for synthetic host-mapping tests")
		ztAssistedFlowPreflight(testCfg, c)
	})

	ztAssistedFlowExplicitAssociationSpecs(func() (ztAssistedFlowConfig, client.Client) {
		return testCfg, c
	})

	ztAssistedFlowFirmwareFallbackSpecs(func() (ztAssistedFlowConfig, client.Client) {
		return testCfg, c
	})

	ztAssistedFlowAttributionSpecs(func() (ztAssistedFlowConfig, client.Client) {
		return testCfg, c
	})

	ztAssistedFlowLifecycleSpecs(func() (ztAssistedFlowConfig, client.Client) {
		return testCfg, c
	})
})

func ztAssistedFlowCondition(obj *unstructured.Unstructured, conditionType string) (string, string, bool) {
	conditions, found, err := unstructured.NestedSlice(obj.Object, "status", "conditions")
	if err != nil || !found {
		return "", "", false
	}
	for _, raw := range conditions {
		condition, ok := raw.(map[string]any)
		if !ok || condition["type"] != conditionType {
			continue
		}
		status, _ := condition["status"].(string)
		reason, _ := condition["reason"].(string)
		return status, reason, true
	}
	return "", "", false
}

func ztAssistedFlowMappingName(device string) string {
	return device
}

func ztAssistedFlowLabels(runID string) map[string]string {
	return map[string]string{
		ztAssistedFlowSuiteLabel: ztAssistedFlowSuiteValue,
		ztAssistedFlowRunLabel:   runID,
	}
}

func ztAssistedFlowObjectKey(namespace, name string) types.NamespacedName {
	return types.NamespacedName{Namespace: namespace, Name: name}
}

const (
	ztAssistedFlowTestFinalizer       = "e2e.zt-assisted-flow.openshift.io/hold"
	ztAssistedFlowDanglingAnnotation  = "<dangling>"
	ztAssistedFlowInvalidAssociations = "rejects empty, whitespace, malformed, and dangling explicit " +
		"associations without firmware fallback"
)

// ztAssistedFlowExplicitAssociationSpecs covers the explicit
// host.dpu.hcp.io/dpu-node association and DPUNode membership resolution.
// The accessor returns the suite configuration and client at spec run time,
// after BeforeAll has initialized them.
func ztAssistedFlowExplicitAssociationSpecs(current func() (ztAssistedFlowConfig, client.Client)) {
	It("maps an explicitly associated BMH and follows annotation changes", func() {
		cfg, c := current()
		testExplicitBMHAssociation(cfg, c)
	})

	It("maps a valid explicit BMH without firmware or device readiness", func() {
		cfg, c := current()
		testExplicitBMHWithoutFirmwareOrDeviceReadiness(cfg, c)
	})

	DescribeTable(ztAssistedFlowInvalidAssociations,
		func(name, annotation string) {
			cfg, c := current()
			testInvalidExplicitAssociation(cfg, c, name, annotation)
		},
		Entry("empty", "empty", ""),
		Entry("whitespace", "whitespace", "   "),
		Entry("malformed", "malformed", "not-a-namespaced-name"),
		Entry("dangling", "dangling", ztAssistedFlowDanglingAnnotation),
	)

	It("reports Ambiguous when two BMHs explicitly claim one DPUNode", func() {
		cfg, c := current()
		testDuplicateExplicitClaims(cfg, c)
	})

	It("ignores a deleting explicit BMH", func() {
		cfg, c := current()
		testDeletingExplicitBMH(cfg, c)
	})

	It("prefers an explicit BMH over another BMH's firmware match", func() {
		cfg, c := current()
		testExplicitAssociationPrecedesFirmware(cfg, c)
	})

	// The DPF validating webhook rejects a second DPUNode that lists a
	// device already owned by another DPUNode. Where the webhook is absent,
	// the controller's defensive Ambiguous branch is exercised instead.
	It("handles a second DPUNode that lists one device with or without admission", func() {
		cfg, c := current()
		testSecondDPUNodeListingDevice(cfg, c)
	})

	It("treats duplicate device entries in one DPUNode as one", func() {
		cfg, c := current()
		testDuplicateDPUNodeDeviceEntries(cfg, c)
	})

	It("matches firmware without a DPUNode and leaves dpuNodeName empty", func() {
		cfg, c := current()
		testFirmwareMatchWithoutDPUNode(cfg, c)
	})
}

func testExplicitBMHAssociation(cfg ztAssistedFlowConfig, c client.Client) {
	GinkgoHelper()
	f := newZTAssistedFlowFixture(cfg, c)
	device := f.newDevice("dev-a", "E2E"+strings.ToUpper(cfg.runID)+"EXPA", true)
	node := f.newNode("node-a", device.Name)
	bmh := f.newBMH("host-a", map[string]string{
		ztAssistedFlowBMHDPUNodeAnnotation: cfg.dpfNamespace + "/" + node.Name,
	})
	agentMachine := f.prefix + "am-a"
	agent := f.newAgent("agent-a", bmh.GetName(), "tenant-a", agentMachine)
	f.newMachine("machine-a", agent.GetName(), agentMachine, "worker-a")

	f.expectMapping(device.Name, bmh.GetName(), "tenant-a", "worker-a", metav1.ConditionTrue, "Synced")

	By("Removing the explicit association")
	f.removeBMHAnnotation(bmh.GetName(), ztAssistedFlowBMHDPUNodeAnnotation)
	f.expectMapping(device.Name, "", "", "", metav1.ConditionFalse, "Unmapped")

	By("Restoring the explicit association")
	f.setBMHAnnotation(bmh.GetName(), ztAssistedFlowBMHDPUNodeAnnotation, cfg.dpfNamespace+"/"+node.Name)
	f.expectMapping(device.Name, bmh.GetName(), "tenant-a", "worker-a", metav1.ConditionTrue, "Synced")
}

// testExplicitBMHWithoutFirmwareOrDeviceReadiness proves that a valid explicit
// association does not depend on the DPUDevice becoming Ready with an observed
// serial or on a HostFirmwareComponents inventory.
func testExplicitBMHWithoutFirmwareOrDeviceReadiness(cfg ztAssistedFlowConfig, c client.Client) {
	GinkgoHelper()
	f := newZTAssistedFlowFixture(cfg, c)
	device := f.newDevice("dev-exp-ready", "E2E"+strings.ToUpper(cfg.runID)+"EXP0", false)
	node := f.newNode("node-exp-ready", device.Name)
	bmh := f.newBMH("host-exp-ready", map[string]string{
		ztAssistedFlowBMHDPUNodeAnnotation: cfg.dpfNamespace + "/" + node.Name,
	})
	agentMachine := f.prefix + "am-exp-ready"
	agent := f.newAgent("agent-exp-ready", bmh.GetName(), "tenant-exp", agentMachine)
	f.newMachine("machine-exp-ready", agent.GetName(), agentMachine, "worker-exp-ready")

	f.expectMapping(device.Name, bmh.GetName(), "tenant-exp", "worker-exp-ready", metav1.ConditionTrue, "Synced")
	f.expectMappingDPUNode(device.Name, node.Name)
}

// testInvalidExplicitAssociation covers present-but-invalid annotation values.
// The HFC inventory first proves that firmware fallback maps the BMH. After the
// invalid annotation is present, DPUNodeClaim suppresses firmware fallback and
// the same mapping must become Unmapped.
func testInvalidExplicitAssociation(cfg ztAssistedFlowConfig, c client.Client, name, annotation string) {
	GinkgoHelper()
	f := newZTAssistedFlowFixture(cfg, c)
	if annotation == ztAssistedFlowDanglingAnnotation {
		annotation = cfg.dpfNamespace + "/" + f.prefix + "missing"
	}
	device := f.newDevice("dev-invalid-"+name, "E2E"+strings.ToUpper(cfg.runID)+"INV"+strings.ToUpper(name), true)
	node := f.newNode("node-invalid-"+name, device.Name)
	bmh := f.newBMH("host-invalid-"+name, nil)
	f.newHFC(bmh.GetName(), "E2E"+strings.ToUpper(cfg.runID)+"INV"+strings.ToUpper(name))

	By("Establishing the firmware-fallback baseline before adding the invalid annotation")
	f.expectMapping(device.Name, bmh.GetName(), "", "", metav1.ConditionFalse, "AgentMissing")
	f.expectMappingDPUNode(device.Name, node.Name)

	By("Applying the invalid explicit association")
	f.setBMHAnnotation(bmh.GetName(), ztAssistedFlowBMHDPUNodeAnnotation, annotation)
	f.expectMapping(device.Name, "", "", "", metav1.ConditionFalse, "Unmapped")
	f.expectMappingDPUNode(device.Name, node.Name)
}

func testDuplicateExplicitClaims(cfg ztAssistedFlowConfig, c client.Client) {
	GinkgoHelper()
	f := newZTAssistedFlowFixture(cfg, c)
	device := f.newDevice("dev-claims", "E2E"+strings.ToUpper(cfg.runID)+"CLM0", true)
	node := f.newNode("node-claims", device.Name)
	for _, name := range []string{"host-claims-a", "host-claims-b"} {
		f.newBMH(name, map[string]string{
			ztAssistedFlowBMHDPUNodeAnnotation: cfg.dpfNamespace + "/" + node.Name,
		})
	}

	f.expectMapping(device.Name, "", "", "", metav1.ConditionFalse, "Ambiguous")
	f.expectMappingDPUNode(device.Name, node.Name)
}

// testDeletingExplicitBMH keeps the explicitly associated BMH terminating with
// a test-owned finalizer. The controller must skip it and resolve the second
// BMH through firmware inventory.
func testDeletingExplicitBMH(cfg ztAssistedFlowConfig, c client.Client) {
	GinkgoHelper()
	f := newZTAssistedFlowFixture(cfg, c)
	serial := "E2E" + strings.ToUpper(cfg.runID) + "DEL0"
	device := f.newDevice("dev-deleting", serial, true)
	node := f.newNode("node-deleting", device.Name)

	explicit := f.newBMH("host-deleting-explicit", map[string]string{
		ztAssistedFlowBMHDPUNodeAnnotation: cfg.dpfNamespace + "/" + node.Name,
	})
	explicitMachine := f.prefix + "am-deleting-explicit"
	explicitAgent := f.newAgent("agent-deleting-explicit", explicit.GetName(), "tenant-del", explicitMachine)
	f.newMachine("machine-deleting-explicit", explicitAgent.GetName(), explicitMachine, "worker-deleting-explicit")

	firmware := f.newBMH("host-deleting-firmware", nil)
	f.newHFC(firmware.GetName(), serial)
	firmwareMachine := f.prefix + "am-deleting-firmware"
	firmwareAgent := f.newAgent("agent-deleting-firmware", firmware.GetName(), "tenant-del", firmwareMachine)
	f.newMachine("machine-deleting-firmware", firmwareAgent.GetName(), firmwareMachine, "worker-deleting-firmware")

	f.expectMapping(device.Name, explicit.GetName(), "tenant-del", "worker-deleting-explicit",
		metav1.ConditionTrue, "Synced")

	By("Deleting the explicitly associated BMH while it remains terminating")
	f.addBMHFinalizer(explicit.GetName(), ztAssistedFlowTestFinalizer)
	f.delete(explicit)
	f.expectBMHTerminating(explicit.GetName())

	f.expectMapping(device.Name, firmware.GetName(), "tenant-del", "worker-deleting-firmware",
		metav1.ConditionTrue, "Synced")
}

func testExplicitAssociationPrecedesFirmware(cfg ztAssistedFlowConfig, c client.Client) {
	GinkgoHelper()
	f := newZTAssistedFlowFixture(cfg, c)
	serial := "E2E" + strings.ToUpper(cfg.runID) + "PREF"
	device := f.newDevice("dev-precedence", serial, true)
	node := f.newNode("node-precedence", device.Name)

	explicit := f.newBMH("host-precedence-explicit", map[string]string{
		ztAssistedFlowBMHDPUNodeAnnotation: cfg.dpfNamespace + "/" + node.Name,
	})
	explicitMachine := f.prefix + "am-precedence-explicit"
	explicitAgent := f.newAgent("agent-precedence-explicit", explicit.GetName(), "tenant-pref", explicitMachine)
	f.newMachine("machine-precedence-explicit", explicitAgent.GetName(), explicitMachine, "worker-precedence-explicit")

	firmware := f.newBMH("host-precedence-firmware", nil)
	f.newHFC(firmware.GetName(), serial)
	firmwareMachine := f.prefix + "am-precedence-firmware"
	firmwareAgent := f.newAgent("agent-precedence-firmware", firmware.GetName(), "tenant-pref", firmwareMachine)
	f.newMachine("machine-precedence-firmware", firmwareAgent.GetName(), firmwareMachine, "worker-precedence-firmware")

	f.expectMapping(device.Name, explicit.GetName(), "tenant-pref", "worker-precedence-explicit",
		metav1.ConditionTrue, "Synced")

	By("Removing the explicit association to confirm the firmware BMH is a valid match")
	f.removeBMHAnnotation(explicit.GetName(), ztAssistedFlowBMHDPUNodeAnnotation)
	f.expectMapping(device.Name, firmware.GetName(), "tenant-pref", "worker-precedence-firmware",
		metav1.ConditionTrue, "Synced")

	By("Restoring the explicit association")
	f.setBMHAnnotation(explicit.GetName(), ztAssistedFlowBMHDPUNodeAnnotation, cfg.dpfNamespace+"/"+node.Name)
	f.expectMapping(device.Name, explicit.GetName(), "tenant-pref", "worker-precedence-explicit",
		metav1.ConditionTrue, "Synced")
}

// testSecondDPUNodeListingDevice verifies both sides of the DPF admission
// guard that keeps a device in at most one DPUNode. With the validating
// webhook, the duplicate is rejected and the existing mapping stays Synced.
// Without it (for example a direct Kind run), the controller's defensive
// Ambiguous result is verified, then the duplicate is removed and the mapping
// returns to Synced.
func testSecondDPUNodeListingDevice(cfg ztAssistedFlowConfig, c client.Client) {
	GinkgoHelper()
	f := newZTAssistedFlowFixture(cfg, c)
	device := f.newDevice("dev-two-nodes", "E2E"+strings.ToUpper(cfg.runID)+"TWO0", true)
	node := f.newNode("node-two-a", device.Name)
	bmh := f.newBMH("host-two-nodes", map[string]string{
		ztAssistedFlowBMHDPUNodeAnnotation: cfg.dpfNamespace + "/" + node.Name,
	})
	agentMachine := f.prefix + "am-two-nodes"
	agent := f.newAgent("agent-two-nodes", bmh.GetName(), "tenant-two", agentMachine)
	f.newMachine("machine-two-nodes", agent.GetName(), agentMachine, "worker-two-nodes")
	f.expectMapping(device.Name, bmh.GetName(), "tenant-two", "worker-two-nodes",
		metav1.ConditionTrue, "Synced")

	By("Creating a second DPUNode that lists the same device")
	assertZTAssistedFlowDPUSetSafety(cfg, c)
	duplicate := &provisioningv1.DPUNode{
		ObjectMeta: metav1.ObjectMeta{
			Name:      f.prefix + "node-two-b",
			Namespace: cfg.dpfNamespace,
			Labels:    f.labels(),
		},
		Spec: provisioningv1.DPUNodeSpec{
			DPUs: []provisioningv1.DPURef{{Name: device.Name}},
		},
	}
	err := f.client.Create(context.Background(), duplicate)
	if err != nil {
		Expect(apierrors.IsInvalid(err)).To(BeTrue(),
			"expected DPUNode admission to reject duplicate device, got %v", err)
		Expect(err.Error()).To(ContainSubstring("already in use by DPUNode"))

		By("Keeping the existing mapping Synced after the rejected duplicate")
		f.expectMapping(device.Name, bmh.GetName(), "tenant-two", "worker-two-nodes",
			metav1.ConditionTrue, "Synced")
		f.expectMappingDPUNode(device.Name, node.Name)
		return
	}

	By("Reporting Ambiguous while the duplicate DPUNode is persisted")
	f.expectMapping(device.Name, "", "", "", metav1.ConditionFalse, "Ambiguous")
	f.expectMappingDPUNode(device.Name, "")

	By("Returning to Synced after the duplicate DPUNode is deleted")
	f.delete(duplicate)
	f.expectMapping(device.Name, bmh.GetName(), "tenant-two", "worker-two-nodes",
		metav1.ConditionTrue, "Synced")
	f.expectMappingDPUNode(device.Name, node.Name)
}

func testDuplicateDPUNodeDeviceEntries(cfg ztAssistedFlowConfig, c client.Client) {
	GinkgoHelper()
	f := newZTAssistedFlowFixture(cfg, c)
	device := f.newDevice("dev-duplicate-entry", "E2E"+strings.ToUpper(cfg.runID)+"DUP0", true)
	node := f.newNode("node-duplicate-entry", device.Name, device.Name)
	bmh := f.newBMH("host-duplicate-entry", map[string]string{
		ztAssistedFlowBMHDPUNodeAnnotation: cfg.dpfNamespace + "/" + node.Name,
	})
	agentMachine := f.prefix + "am-duplicate-entry"
	agent := f.newAgent("agent-duplicate-entry", bmh.GetName(), "tenant-dup", agentMachine)
	f.newMachine("machine-duplicate-entry", agent.GetName(), agentMachine, "worker-duplicate-entry")

	f.expectMapping(device.Name, bmh.GetName(), "tenant-dup", "worker-duplicate-entry", metav1.ConditionTrue, "Synced")
	f.expectMappingDPUNode(device.Name, node.Name)
}

func testFirmwareMatchWithoutDPUNode(cfg ztAssistedFlowConfig, c client.Client) {
	GinkgoHelper()
	f := newZTAssistedFlowFixture(cfg, c)
	serial := "E2E" + strings.ToUpper(cfg.runID) + "NONODE"
	device := f.newDevice("dev-no-node", serial, true)
	bmh := f.newBMH("host-no-node", nil)
	f.newHFC(bmh.GetName(), serial)
	agentMachine := f.prefix + "am-no-node"
	agent := f.newAgent("agent-no-node", bmh.GetName(), "tenant-no-node", agentMachine)
	f.newMachine("machine-no-node", agent.GetName(), agentMachine, "worker-no-node")

	f.expectMapping(device.Name, bmh.GetName(), "tenant-no-node", "worker-no-node", metav1.ConditionTrue, "Synced")
	f.expectMappingDPUNode(device.Name, "")
}

const ztAssistedFlowFirmwareSerial = "MT2437600N0P"

// ztAssistedFlowFirmwareFallbackSpecs covers the firmware-inventory evidence
// path: serial normalization, owner identity, deletion, and sibling
// consistency. The accessor returns the suite configuration and client at
// spec run time, after BeforeAll has initialized them.
func ztAssistedFlowFirmwareFallbackSpecs(current func() (ztAssistedFlowConfig, client.Client)) {
	Context("firmware evidence", func() {
		It("uses firmware serial fallback and rejects ambiguous matches", func() {
			cfg, c := current()
			testFirmwareFallbackAndAmbiguity(cfg, c)
		})

		DescribeTable("serial evidence",
			func(id, observedVariant string, componentVariants []string, wantMatch bool) {
				cfg, c := current()
				testFirmwareSerialEvidence(cfg, c, id, observedVariant, componentVariants, wantMatch)
			},
			Entry("lowercase observed serial", "lowerobs",
				"lower", []string{"canonical"}, true),
			Entry("padded observed serial", "padobs",
				"padded", []string{"canonical"}, true),
			Entry("lowercase NIC component", "lowercomp",
				"canonical", []string{"lower"}, true),
			Entry("padded NIC component", "padcomp",
				"canonical", []string{"padded"}, true),
			Entry("empty NIC suffix is ignored", "emptynic",
				"canonical", []string{"empty"}, false),
			Entry("non-NIC component does not match", "bioscomp",
				"canonical", []string{"bios"}, false),
			Entry("partial NIC serial does not match", "partial",
				"canonical", []string{"partial"}, false),
			Entry("resource ID does not match a DPU serial", "resourceid",
				"canonical", []string{"resourceID"}, false),
			Entry("resource ID matches an identical observed serial", "resourceidmatch",
				"resourceID", []string{"resourceID"}, true),
			Entry("duplicate NIC entries collapse", "duplicate",
				"canonical", []string{"canonical", "canonical"}, true),
		)

		It("waits for both device readiness and an observed serial", func() {
			cfg, c := current()
			testFirmwareRequiresReadyAndObservedSerial(cfg, c)
		})

		It("requires the HFC owner UID to match the current BMH", func() {
			cfg, c := current()
			testFirmwareOwnerUID(cfg, c)
		})

		It("ignores deleting HFC and BMH objects", func() {
			cfg, c := current()
			testFirmwareIgnoresDeletingObjects(cfg, c)
		})

		It("does not infer a sibling from a partial match", func() {
			cfg, c := current()
			testFirmwareSiblingPartialMatch(cfg, c)
		})

		It("reports Ambiguous when siblings resolve to different BMHs", func() {
			cfg, c := current()
			testFirmwareSiblingsDifferentBMHs(cfg, c)
		})

		It("reports Ambiguous for all affected cards when one sibling is ambiguous", func() {
			cfg, c := current()
			testFirmwareAmbiguousSiblingAffectsAll(cfg, c)
		})
	})
}

func testFirmwareFallbackAndAmbiguity(cfg ztAssistedFlowConfig, c client.Client) {
	GinkgoHelper()
	f := newZTAssistedFlowFixture(cfg, c)
	serial := "E2E" + strings.ToUpper(cfg.runID) + "FWA"
	device := f.newDevice("dev-b", serial, false)
	f.newNode("node-b", device.Name)
	bmh := f.newBMH("host-b", nil)
	f.newHFC(bmh.GetName(), serial)
	agentMachine := f.prefix + "am-b"
	agent := f.newAgent("agent-b", bmh.GetName(), "tenant-b", agentMachine)
	f.newMachine("machine-b", agent.GetName(), agentMachine, "worker-b")

	By("Waiting for the observed serial before using firmware fallback")
	f.expectMapping(device.Name, "", "", "", metav1.ConditionFalse, "Unmapped")
	f.setDeviceReady(device, serial)
	f.expectMapping(device.Name, bmh.GetName(), "tenant-b", "worker-b", metav1.ConditionTrue, "Synced")

	By("Making the firmware serial ambiguous")
	stale := f.newBMH("host-b-stale", nil)
	f.newHFC(stale.GetName(), serial)
	f.expectMapping(device.Name, "", "", "", metav1.ConditionFalse, "Ambiguous")

	By("Letting an explicit association override firmware ambiguity")
	f.setBMHAnnotation(bmh.GetName(), ztAssistedFlowBMHDPUNodeAnnotation, cfg.dpfNamespace+"/"+f.prefix+"node-b")
	f.expectMapping(device.Name, bmh.GetName(), "tenant-b", "worker-b", metav1.ConditionTrue, "Synced")

	By("Returning to the ambiguous firmware state")
	f.removeBMHAnnotation(bmh.GetName(), ztAssistedFlowBMHDPUNodeAnnotation)
	f.expectMapping(device.Name, "", "", "", metav1.ConditionFalse, "Ambiguous")

	By("Removing the stale host")
	f.delete(stale)
	f.expectMapping(device.Name, bmh.GetName(), "tenant-b", "worker-b", metav1.ConditionTrue, "Synced")
}

// firmwareObservedSerial and firmwareComponent build the serial variants
// from a run-scoped base. The base keeps the MT2437600N0P prefix from the
// test plan, but the run suffix keeps the synthetic inventory from colliding
// with the real BMH on the lab hub that publishes MT2437600N0P. The
// resourceID variant also carries that suffix so overlapping runs cannot
// collide on the same synthetic host.
func firmwareObservedSerial(base, variant string) string {
	switch variant {
	case "lower":
		return strings.ToLower(base)
	case "padded":
		return " " + base + " "
	case "resourceID":
		return "NIC.Integrated.1-1-1-" + base
	default:
		return base
	}
}

func firmwareComponent(base, variant string) string {
	switch variant {
	case "lower":
		return "nic:" + strings.ToLower(base)
	case "padded":
		return "nic: " + base + " "
	case "empty":
		return "nic:"
	case "bios":
		return "bios:" + base
	case "partial":
		return "nic:MT2437600N0"
	case "resourceID":
		return "nic:NIC.Integrated.1-1-1-" + base
	default:
		return "nic:" + base
	}
}

func firmwareHFCComponents(base string, variants []string) []any {
	components := make([]any, 0, 2+len(variants))
	components = append(components,
		map[string]any{"component": "bmc", "initialVersion": ""},
		map[string]any{"component": "bios", "initialVersion": ""},
	)
	for _, variant := range variants {
		components = append(components,
			map[string]any{"component": firmwareComponent(base, variant), "initialVersion": ""})
	}
	return components
}

func testFirmwareSerialEvidence(
	cfg ztAssistedFlowConfig,
	c client.Client,
	id, observedVariant string,
	componentVariants []string,
	wantMatch bool,
) {
	GinkgoHelper()
	f := newZTAssistedFlowFixture(cfg, c)
	base := ztAssistedFlowFirmwareSerial + strings.ToUpper(cfg.runID)
	observed := firmwareObservedSerial(base, observedVariant)
	hfcComponents := firmwareHFCComponents(base, componentVariants)

	// The spec serial only has to be unique across DPUDevices. The observed
	// status serial and the HFC component carry the value under test.
	specSerial := "E2E" + strings.ToUpper(cfg.runID) + "SPEC" + strings.ToUpper(id)
	device := f.newDevice("dev-serial-"+id, specSerial, false)
	f.setDeviceObservedSerial(device, observed)
	f.setDeviceReadyCondition(device, metav1.ConditionTrue)

	bmh := f.newBMH("host-serial-"+id, nil)
	agentMachine := f.prefix + "am-serial-" + id
	agent := f.newAgent("agent-serial-"+id, bmh.GetName(), "tenant-serial", agentMachine)
	f.newMachine("machine-serial-"+id, agent.GetName(), agentMachine, "worker-serial-"+id)

	if !wantMatch {
		// A negative result is only meaningful after the controller has
		// processed a valid inventory for this BMH. Start from Synced, then
		// replace the components with the variant under test.
		f.newHFCWithComponents(bmh.GetName(), firmwareHFCComponents(observed, []string{"canonical"}))
		f.expectMapping(device.Name, bmh.GetName(), "tenant-serial", "worker-serial-"+id,
			metav1.ConditionTrue, "Synced")
		f.setHFCComponents(bmh.GetName(), hfcComponents)
		f.expectMapping(device.Name, "", "", "", metav1.ConditionFalse, "Unmapped")
		return
	}

	f.newHFCWithComponents(bmh.GetName(), hfcComponents)
	f.expectMapping(device.Name, bmh.GetName(), "tenant-serial", "worker-serial-"+id,
		metav1.ConditionTrue, "Synced")
}

func testFirmwareRequiresReadyAndObservedSerial(cfg ztAssistedFlowConfig, c client.Client) {
	GinkgoHelper()
	f := newZTAssistedFlowFixture(cfg, c)
	serial := "E2E" + strings.ToUpper(cfg.runID) + "WAIT"
	device := f.newDevice("dev-wait", serial, false)
	bmh := f.newBMH("host-wait", nil)
	f.newHFC(bmh.GetName(), serial)
	agentMachine := f.prefix + "am-wait"
	agent := f.newAgent("agent-wait", bmh.GetName(), "tenant-wait", agentMachine)
	f.newMachine("machine-wait", agent.GetName(), agentMachine, "worker-wait")
	f.setDeviceObservedSerial(device, serial)

	By("Establishing a Synced baseline with readiness and an observed serial")
	f.setDeviceReadyCondition(device, metav1.ConditionTrue)
	f.expectMapping(device.Name, bmh.GetName(), "tenant-wait", "worker-wait", metav1.ConditionTrue, "Synced")

	By("Requiring device readiness while the observed serial remains")
	f.setDeviceReadyCondition(device, metav1.ConditionFalse)
	f.expectMapping(device.Name, "", "", "", metav1.ConditionFalse, "Unmapped")

	By("Restoring readiness")
	f.setDeviceReadyCondition(device, metav1.ConditionTrue)
	f.expectMapping(device.Name, bmh.GetName(), "tenant-wait", "worker-wait", metav1.ConditionTrue, "Synced")

	By("Requiring an observed serial while the device stays Ready")
	f.clearDeviceObservedSerial(device)
	f.expectMapping(device.Name, "", "", "", metav1.ConditionFalse, "Unmapped")
}

func testFirmwareOwnerUID(cfg ztAssistedFlowConfig, c client.Client) {
	GinkgoHelper()
	f := newZTAssistedFlowFixture(cfg, c)
	serial := "E2E" + strings.ToUpper(cfg.runID) + "OWNER"
	device := f.newDevice("dev-owner", serial, true)
	bmh := f.newBMH("host-owner", nil)
	anchor := f.newBMH("owner-anchor", nil)
	agentMachine := f.prefix + "am-owner"
	agent := f.newAgent("agent-owner", bmh.GetName(), "tenant-owner", agentMachine)
	f.newMachine("machine-owner", agent.GetName(), agentMachine, "worker-owner")

	By("Establishing a Synced baseline with the current BMH owner UID")
	f.newHFC(bmh.GetName(), serial)
	f.expectMapping(device.Name, bmh.GetName(), "tenant-owner", "worker-owner", metav1.ConditionTrue, "Synced")

	// A stale owner UID is normally garbage-collected because no BMH with
	// that UID exists, and the collector also strips the dangling reference
	// when another owner is valid. The second owner keeps the HFC observable
	// while the controller rejects the owner mismatch.
	By("Rejecting firmware inventory owned by a previous BMH UID")
	staleUID := types.UID("stale-" + utilrand.String(8))
	f.setHFCOwnerReferences(bmh.GetName(), []metav1.OwnerReference{
		ztAssistedFlowBMHOwnerRef(bmh.GetName(), staleUID),
		ztAssistedFlowBMHOwnerRef(anchor.GetName(), anchor.GetUID()),
	})
	f.expectMapping(device.Name, "", "", "", metav1.ConditionFalse, "Unmapped")

	By("Accepting the inventory after the owner is repaired")
	f.setHFCOwnerReferences(bmh.GetName(), []metav1.OwnerReference{
		ztAssistedFlowBMHOwnerRef(bmh.GetName(), bmh.GetUID()),
	})
	f.expectMapping(device.Name, bmh.GetName(), "tenant-owner", "worker-owner", metav1.ConditionTrue, "Synced")
}

func testFirmwareIgnoresDeletingObjects(cfg ztAssistedFlowConfig, c client.Client) {
	GinkgoHelper()
	f := newZTAssistedFlowFixture(cfg, c)

	hfcSerial := "E2E" + strings.ToUpper(cfg.runID) + "DELHFC"
	hfcDevice := f.newDevice("dev-deleting-hfc", hfcSerial, true)
	f.newNode("node-deleting-hfc", hfcDevice.Name)
	hfcBMH := f.newBMH("host-deleting-hfc", nil)
	hfc := f.newHFC(hfcBMH.GetName(), hfcSerial)
	hfcAgentMachine := f.prefix + "am-deleting-hfc"
	hfcAgent := f.newAgent("agent-deleting-hfc", hfcBMH.GetName(), "tenant-del-hfc", hfcAgentMachine)
	f.newMachine("machine-deleting-hfc", hfcAgent.GetName(), hfcAgentMachine, "worker-deleting-hfc")

	bmhSerial := "E2E" + strings.ToUpper(cfg.runID) + "DELBMH"
	bmhDevice := f.newDevice("dev-deleting-bmh", bmhSerial, true)
	f.newNode("node-deleting-bmh", bmhDevice.Name)
	bmh := f.newBMH("host-deleting-bmh", nil)
	f.newHFC(bmh.GetName(), bmhSerial)
	bmhAgentMachine := f.prefix + "am-deleting-bmh"
	bmhAgent := f.newAgent("agent-deleting-bmh", bmh.GetName(), "tenant-del-bmh", bmhAgentMachine)
	f.newMachine("machine-deleting-bmh", bmhAgent.GetName(), bmhAgentMachine, "worker-deleting-bmh")

	f.expectMapping(hfcDevice.Name, hfcBMH.GetName(), "tenant-del-hfc", "worker-deleting-hfc",
		metav1.ConditionTrue, "Synced")
	f.expectMapping(bmhDevice.Name, bmh.GetName(), "tenant-del-bmh", "worker-deleting-bmh",
		metav1.ConditionTrue, "Synced")

	By("Ignoring a terminating HostFirmwareComponents")
	f.addHFCFinalizer(hfcBMH.GetName(), ztAssistedFlowTestFinalizer)
	f.delete(hfc)
	f.expectHFCTerminating(hfcBMH.GetName())
	f.expectMapping(hfcDevice.Name, "", "", "", metav1.ConditionFalse, "Unmapped")
	f.expectMapping(bmhDevice.Name, bmh.GetName(), "tenant-del-bmh", "worker-deleting-bmh",
		metav1.ConditionTrue, "Synced")

	By("Ignoring a terminating BareMetalHost")
	f.addBMHFinalizer(bmh.GetName(), ztAssistedFlowTestFinalizer)
	f.delete(bmh)
	f.expectBMHTerminating(bmh.GetName())
	f.expectMapping(bmhDevice.Name, "", "", "", metav1.ConditionFalse, "Unmapped")
}

func testFirmwareSiblingPartialMatch(cfg ztAssistedFlowConfig, c client.Client) {
	GinkgoHelper()
	f := newZTAssistedFlowFixture(cfg, c)
	serialA := "E2E" + strings.ToUpper(cfg.runID) + "PARTA"
	serialB := "E2E" + strings.ToUpper(cfg.runID) + "PARTB"
	deviceA := f.newDevice("dev-partial-a", serialA, true)
	node := f.newNode("node-partial", deviceA.Name)
	bmhA := f.newBMH("host-partial-a", nil)
	f.newHFC(bmhA.GetName(), serialA)
	agentMachineA := f.prefix + "am-partial-a"
	agentA := f.newAgent("agent-partial-a", bmhA.GetName(), "tenant-partial", agentMachineA)
	f.newMachine("machine-partial-a", agentA.GetName(), agentMachineA, "worker-partial-a")
	f.expectMapping(deviceA.Name, bmhA.GetName(), "tenant-partial", "worker-partial-a",
		metav1.ConditionTrue, "Synced")

	// Establish that the sibling's inventory resolves before replacing it
	// with a partial serial, so the negative result cannot pass on the
	// pre-HFC state.
	deviceB := f.newDevice("dev-partial-b", serialB, true)
	bmhB := f.newBMH("host-partial-b", nil)
	f.newHFC(bmhB.GetName(), serialB)
	agentMachineB := f.prefix + "am-partial-b"
	agentB := f.newAgent("agent-partial-b", bmhB.GetName(), "tenant-partial", agentMachineB)
	f.newMachine("machine-partial-b", agentB.GetName(), agentMachineB, "worker-partial-b")
	f.expectMapping(deviceB.Name, bmhB.GetName(), "tenant-partial", "worker-partial-b",
		metav1.ConditionTrue, "Synced")

	// The sibling's inventory holds a prefix of its observed serial. Exact
	// matching must leave the sibling unmapped and must not disturb the
	// matched card.
	partial := serialB[:len(serialB)-1]
	f.setHFCComponents(bmhB.GetName(), []any{
		map[string]any{"component": "bmc", "initialVersion": ""},
		map[string]any{"component": "bios", "initialVersion": ""},
		map[string]any{"component": "nic:" + partial, "initialVersion": ""},
	})
	f.expectMapping(deviceB.Name, "", "", "", metav1.ConditionFalse, "Unmapped")

	By("Adding the partially matched sibling to the DPUNode")
	f.addNodeDevice(node, deviceB.Name)
	f.expectMapping(deviceA.Name, bmhA.GetName(), "tenant-partial", "worker-partial-a",
		metav1.ConditionTrue, "Synced")
	f.expectMappingDPUNode(deviceA.Name, node.Name)
	f.expectMapping(deviceB.Name, "", "", "", metav1.ConditionFalse, "Unmapped")
	f.expectMappingDPUNode(deviceB.Name, node.Name)
}

func testFirmwareSiblingsDifferentBMHs(cfg ztAssistedFlowConfig, c client.Client) {
	GinkgoHelper()
	f := newZTAssistedFlowFixture(cfg, c)
	serialA := "E2E" + strings.ToUpper(cfg.runID) + "DIFFA"
	serialB := "E2E" + strings.ToUpper(cfg.runID) + "DIFFB"

	deviceA := f.newDevice("dev-different-a", serialA, true)
	node := f.newNode("node-different", deviceA.Name)
	bmhA := f.newBMH("host-different-a", nil)
	f.newHFC(bmhA.GetName(), serialA)
	agentMachineA := f.prefix + "am-different-a"
	agentA := f.newAgent("agent-different-a", bmhA.GetName(), "tenant-different", agentMachineA)
	f.newMachine("machine-different-a", agentA.GetName(), agentMachineA, "worker-different-a")
	f.expectMapping(deviceA.Name, bmhA.GetName(), "tenant-different", "worker-different-a",
		metav1.ConditionTrue, "Synced")

	// The second card resolves to its own host while it is not on the node.
	deviceB := f.newDevice("dev-different-b", serialB, true)
	bmhB := f.newBMH("host-different-b", nil)
	f.newHFC(bmhB.GetName(), serialB)
	agentMachineB := f.prefix + "am-different-b"
	agentB := f.newAgent("agent-different-b", bmhB.GetName(), "tenant-different", agentMachineB)
	f.newMachine("machine-different-b", agentB.GetName(), agentMachineB, "worker-different-b")
	f.expectMapping(deviceB.Name, bmhB.GetName(), "tenant-different", "worker-different-b",
		metav1.ConditionTrue, "Synced")
	f.expectMappingDPUNode(deviceB.Name, "")

	By("Putting both cards on one DPUNode")
	f.addNodeDevice(node, deviceB.Name)
	f.expectMapping(deviceA.Name, "", "", "", metav1.ConditionFalse, "Ambiguous")
	f.expectMappingDPUNode(deviceA.Name, node.Name)
	f.expectMapping(deviceB.Name, "", "", "", metav1.ConditionFalse, "Ambiguous")
	f.expectMappingDPUNode(deviceB.Name, node.Name)
}

func testFirmwareAmbiguousSiblingAffectsAll(cfg ztAssistedFlowConfig, c client.Client) {
	GinkgoHelper()
	f := newZTAssistedFlowFixture(cfg, c)
	serialA := "E2E" + strings.ToUpper(cfg.runID) + "AMBA"
	serialB := "E2E" + strings.ToUpper(cfg.runID) + "AMBB"

	deviceA := f.newDevice("dev-ambiguous-a", serialA, true)
	node := f.newNode("node-ambiguous", deviceA.Name)
	bmhA := f.newBMH("host-ambiguous-a", nil)
	f.newHFC(bmhA.GetName(), serialA)
	agentMachineA := f.prefix + "am-ambiguous-a"
	agentA := f.newAgent("agent-ambiguous-a", bmhA.GetName(), "tenant-ambiguous", agentMachineA)
	f.newMachine("machine-ambiguous-a", agentA.GetName(), agentMachineA, "worker-ambiguous-a")
	f.expectMapping(deviceA.Name, bmhA.GetName(), "tenant-ambiguous", "worker-ambiguous-a",
		metav1.ConditionTrue, "Synced")

	// The sibling has no unique host: two BMHs publish its serial, so the
	// sibling is Ambiguous even before it joins the DPUNode.
	deviceB := f.newDevice("dev-ambiguous-b", serialB, true)
	for _, name := range []string{"host-ambiguous-b1", "host-ambiguous-b2"} {
		bmh := f.newBMH(name, nil)
		f.newHFC(bmh.GetName(), serialB)
	}
	f.expectMapping(deviceB.Name, "", "", "", metav1.ConditionFalse, "Ambiguous")
	f.expectMappingDPUNode(deviceB.Name, "")
	f.expectMapping(deviceA.Name, bmhA.GetName(), "tenant-ambiguous", "worker-ambiguous-a",
		metav1.ConditionTrue, "Synced")

	By("Adding the ambiguous sibling to the DPUNode")
	f.addNodeDevice(node, deviceB.Name)
	f.expectMapping(deviceA.Name, "", "", "", metav1.ConditionFalse, "Ambiguous")
	f.expectMappingDPUNode(deviceA.Name, node.Name)
	f.expectMapping(deviceB.Name, "", "", "", metav1.ConditionFalse, "Ambiguous")
	f.expectMappingDPUNode(deviceB.Name, node.Name)
}

// ztAssistedFlowAttributionSpecs covers the Agent -> AgentMachine -> Machine
// chain. The accessor returns the suite configuration and client at spec run
// time, after BeforeAll has initialized them.
func ztAssistedFlowAttributionSpecs(current func() (ztAssistedFlowConfig, client.Client)) {
	Context("tenant attribution", func() {
		It("follows the ZT assisted release and tenant attribution flow", func() {
			cfg, c := current()
			testZTAssistedReleaseAndTenantAttribution(cfg, c)
		})

		It("reports Ambiguous when two Agents link to one BMH", func() {
			cfg, c := current()
			testTwoAgentsOneBMH(cfg, c)
		})

		It("reports Invalid when the Agent lacks an agentMachineRef label or namespace annotation", func() {
			cfg, c := current()
			testAgentMissingMachineRef(cfg, c)
		})

		It("reports Ambiguous when another Agent shares the AgentMachine reference", func() {
			cfg, c := current()
			testSharedAgentMachineRef(cfg, c)
		})

		It("reports Invalid when no Machine references the AgentMachine", func() {
			cfg, c := current()
			testNoMachineForAgentMachine(cfg, c)
		})

		It("reports Invalid when the Machine providerID does not match the Agent", func() {
			cfg, c := current()
			testMachineProviderIDMismatch(cfg, c)
		})

		It("reports Ambiguous when multiple Machines reference the AgentMachine", func() {
			cfg, c := current()
			testMultipleMachinesForAgentMachine(cfg, c)
		})

		It("reports AgentMissing when the Agent BMH label is removed", func() {
			cfg, c := current()
			testAgentBMHLabelRemoval(cfg, c)
		})

		It("excludes a terminating Agent from matching", func() {
			cfg, c := current()
			testTerminatingAgentExcluded(cfg, c)
		})

		It("resolves Agent, AgentMachine, and Machine in a second namespace", func() {
			cfg, c := current()
			testAttributionSecondNamespace(cfg, c)
		})

		It("clears tenant Node and stale Machine and cluster fields from Synced "+
			"through AgentUnbound to AgentMissing", func() {
			cfg, c := current()
			testAttributionClearsStaleFields(cfg, c)
		})
	})
}

// newAttributionHost creates a DPUDevice, a DPUNode that lists it, and a BMH
// explicitly associated with that DPUNode. The explicit claim makes the
// attribution specs independent of firmware inventory and device readiness.
func newAttributionHost(f *ztAssistedFlowFixture, suffix string) (string, *unstructured.Unstructured) {
	GinkgoHelper()
	device := f.newDevice(
		"dev-attr-"+suffix,
		"E2E"+strings.ToUpper(f.cfg.runID)+"ATTR"+strings.ToUpper(suffix),
		false,
	)
	node := f.newNode("node-attr-"+suffix, device.Name)
	bmh := f.newBMH("host-attr-"+suffix, map[string]string{
		ztAssistedFlowBMHDPUNodeAnnotation: f.cfg.dpfNamespace + "/" + node.Name,
	})
	return device.Name, bmh
}

func attributionRef(namespace, name string) *types.NamespacedName {
	return &types.NamespacedName{Namespace: namespace, Name: name}
}

// expectMappingRefs asserts the resolved Agent, AgentMachine, and Machine
// references. A nil reference must be absent from status, which is how the
// controller clears stale chain fields.
func (f *ztAssistedFlowFixture) expectMappingRefs(
	device string,
	agent, agentMachine, machine *types.NamespacedName,
) {
	GinkgoHelper()
	Eventually(func(g Gomega) {
		obj := f.mapping(g, device)
		for _, ref := range []struct {
			field string
			label string
			want  *types.NamespacedName
		}{
			{field: "agentRef", label: "Agent", want: agent},
			{field: "agentMachineRef", label: "AgentMachine", want: agentMachine},
			{field: "machineRef", label: "Machine", want: machine},
		} {
			if ref.want == nil {
				_, found, err := unstructured.NestedMap(obj.Object, "status", ref.field)
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(found).To(BeFalse(), "%s ref should be cleared", ref.label)
				continue
			}
			namespace, _, _ := unstructured.NestedString(obj.Object, "status", ref.field, "namespace")
			name, _, _ := unstructured.NestedString(obj.Object, "status", ref.field, "name")
			g.Expect(namespace).To(Equal(ref.want.Namespace), "%s ref namespace", ref.label)
			g.Expect(name).To(Equal(ref.want.Name), "%s ref name", ref.label)
		}
	}).WithTimeout(f.cfg.timeout).WithPolling(f.cfg.interval).Should(Succeed())
}

func testZTAssistedReleaseAndTenantAttribution(cfg ztAssistedFlowConfig, c client.Client) {
	GinkgoHelper()
	f := newZTAssistedFlowFixture(cfg, c)
	serial := "E2E" + strings.ToUpper(cfg.runID) + "CFA"
	device := f.newDevice("dev-c", serial, true)
	node := f.newNode("node-c", device.Name)
	bmh := f.newBMH("host-c", map[string]string{
		ztAssistedFlowBMHDPUNodeAnnotation: cfg.dpfNamespace + "/" + node.Name,
	})
	f.newHFC(bmh.GetName(), serial)

	By("Waiting for Assisted registration before the ZT assisted releases the host")
	f.expectMapping(device.Name, bmh.GetName(), "", "", metav1.ConditionFalse, "AgentMissing")

	By("Releasing the host to Assisted with the InfraEnv label")
	f.addInfraEnvLabel(bmh.GetName(), "e2e-infraenv")
	f.expectBMHLabel(bmh.GetName(), ztAssistedFlowInfraEnvLabel, "e2e-infraenv")

	agentMachine := f.prefix + "am-c"
	agent := f.newAgent("agent-c", bmh.GetName(), "tenant-c", agentMachine)
	machine := f.newMachine("machine-c", agent.GetName(), agentMachine, "worker-c")
	f.expectMapping(device.Name, bmh.GetName(), "tenant-c", "worker-c", metav1.ConditionTrue, "Synced")

	By("Removing the Agent cluster binding")
	f.setAgentCluster(agent, "")
	f.expectMapping(device.Name, bmh.GetName(), "", "", metav1.ConditionUnknown, "AgentUnbound")

	By("Restoring the Agent cluster binding")
	f.setAgentCluster(agent, "tenant-c")
	f.expectMapping(device.Name, bmh.GetName(), "tenant-c", "worker-c", metav1.ConditionTrue, "Synced")

	By("Removing the tenant Node reference")
	f.setMachineNode(machine, "")
	f.expectMapping(device.Name, bmh.GetName(), "tenant-c", "", metav1.ConditionUnknown, "NodeJoining")

	By("Restoring the tenant Node reference")
	f.setMachineNode(machine, "worker-c")
	f.expectMapping(device.Name, bmh.GetName(), "tenant-c", "worker-c", metav1.ConditionTrue, "Synced")
}

func testTwoAgentsOneBMH(cfg ztAssistedFlowConfig, c client.Client) {
	GinkgoHelper()
	f := newZTAssistedFlowFixture(cfg, c)
	device, bmh := newAttributionHost(f, "agents")
	f.newAgent("agent-attr-agents-a", bmh.GetName(), "tenant-attr", f.prefix+"am-attr-agents-a")
	f.newAgent("agent-attr-agents-b", bmh.GetName(), "tenant-attr", f.prefix+"am-attr-agents-b")

	f.expectMapping(device, bmh.GetName(), "", "", metav1.ConditionFalse, "Ambiguous")
	f.expectMappingRefs(device, nil, nil, nil)
}

func testAgentMissingMachineRef(cfg ztAssistedFlowConfig, c client.Client) {
	GinkgoHelper()
	f := newZTAssistedFlowFixture(cfg, c)
	device, bmh := newAttributionHost(f, "ref")
	agentMachine := f.prefix + "am-attr-ref"
	agent := f.newAgent("agent-attr-ref", bmh.GetName(), "tenant-attr-ref", agentMachine)
	f.newMachine("machine-attr-ref", agent.GetName(), agentMachine, "worker-attr-ref")
	f.expectMapping(device, bmh.GetName(), "tenant-attr-ref", "worker-attr-ref", metav1.ConditionTrue, "Synced")
	agentRef := attributionRef(f.namespace, agent.GetName())

	By("Removing the agentMachineRef label")
	f.setAgentMachineRef(agent, "", f.namespace)
	f.expectMapping(device, bmh.GetName(), "tenant-attr-ref", "", metav1.ConditionFalse, "Invalid")
	f.expectMappingRefs(device, agentRef, nil, nil)

	By("Restoring the agentMachineRef label")
	f.setAgentMachineRef(agent, agentMachine, f.namespace)
	f.expectMapping(device, bmh.GetName(), "tenant-attr-ref", "worker-attr-ref", metav1.ConditionTrue, "Synced")

	By("Removing the agentMachineRef namespace annotation")
	f.setAgentMachineRef(agent, agentMachine, "")
	f.expectMapping(device, bmh.GetName(), "tenant-attr-ref", "", metav1.ConditionFalse, "Invalid")
	f.expectMappingRefs(device, agentRef, nil, nil)
}

func testSharedAgentMachineRef(cfg ztAssistedFlowConfig, c client.Client) {
	GinkgoHelper()
	f := newZTAssistedFlowFixture(cfg, c)
	device, bmh := newAttributionHost(f, "shared")
	agentMachine := f.prefix + "am-attr-shared"
	agent := f.newAgent("agent-attr-shared", bmh.GetName(), "tenant-attr-shared", agentMachine)
	f.newMachine("machine-attr-shared", agent.GetName(), agentMachine, "worker-attr-shared")
	f.expectMapping(device, bmh.GetName(), "tenant-attr-shared", "worker-attr-shared", metav1.ConditionTrue, "Synced")

	By("Linking a second Agent to the same AgentMachine reference")
	otherBMH := f.newBMH("host-attr-shared-other", nil)
	f.newAgent("agent-attr-shared-other", otherBMH.GetName(), "tenant-other", agentMachine)

	f.expectMapping(device, bmh.GetName(), "tenant-attr-shared", "", metav1.ConditionFalse, "Ambiguous")
	f.expectMappingRefs(device, attributionRef(f.namespace, agent.GetName()), nil, nil)
}

func testNoMachineForAgentMachine(cfg ztAssistedFlowConfig, c client.Client) {
	GinkgoHelper()
	f := newZTAssistedFlowFixture(cfg, c)
	device, bmh := newAttributionHost(f, "nomachine")
	agent := f.newAgent("agent-attr-nomachine", bmh.GetName(), "tenant-attr-nomachine", f.prefix+"am-attr-nomachine")

	f.expectMapping(device, bmh.GetName(), "tenant-attr-nomachine", "", metav1.ConditionFalse, "Invalid")
	f.expectMappingRefs(device, attributionRef(f.namespace, agent.GetName()), nil, nil)
}

func testMachineProviderIDMismatch(cfg ztAssistedFlowConfig, c client.Client) {
	GinkgoHelper()
	f := newZTAssistedFlowFixture(cfg, c)
	device, bmh := newAttributionHost(f, "provider")
	agentMachine := f.prefix + "am-attr-provider"
	agent := f.newAgent("agent-attr-provider", bmh.GetName(), "tenant-attr-provider", agentMachine)
	machine := f.newMachine("machine-attr-provider", agent.GetName(), agentMachine, "worker-attr-provider")
	f.expectMapping(device, bmh.GetName(), "tenant-attr-provider", "worker-attr-provider", metav1.ConditionTrue, "Synced")
	agentRef := attributionRef(f.namespace, agent.GetName())

	By("Pointing the Machine providerID at another Agent")
	f.setMachineProviderID(machine, "agent://another-agent")
	f.expectMapping(device, bmh.GetName(), "tenant-attr-provider", "", metav1.ConditionFalse, "Invalid")
	f.expectMappingRefs(device, agentRef, nil, nil)

	By("Restoring the Machine providerID")
	f.setMachineProviderID(machine, "agent://"+agent.GetName())
	f.expectMapping(device, bmh.GetName(), "tenant-attr-provider", "worker-attr-provider", metav1.ConditionTrue, "Synced")
}

func testMultipleMachinesForAgentMachine(cfg ztAssistedFlowConfig, c client.Client) {
	GinkgoHelper()
	f := newZTAssistedFlowFixture(cfg, c)
	device, bmh := newAttributionHost(f, "multimachine")
	agentMachine := f.prefix + "am-attr-multimachine"
	agent := f.newAgent("agent-attr-multimachine", bmh.GetName(), "tenant-attr-multimachine", agentMachine)
	f.newMachine("machine-attr-multimachine-a", agent.GetName(), agentMachine, "worker-attr-multimachine-a")
	f.expectMapping(device, bmh.GetName(), "tenant-attr-multimachine", "worker-attr-multimachine-a",
		metav1.ConditionTrue, "Synced")

	By("Adding a second Machine with the same infrastructure reference")
	f.newMachine("machine-attr-multimachine-b", agent.GetName(), agentMachine, "worker-attr-multimachine-b")

	f.expectMapping(device, bmh.GetName(), "tenant-attr-multimachine", "", metav1.ConditionFalse, "Ambiguous")
	f.expectMappingRefs(device, attributionRef(f.namespace, agent.GetName()), nil, nil)
}

func testAgentBMHLabelRemoval(cfg ztAssistedFlowConfig, c client.Client) {
	GinkgoHelper()
	f := newZTAssistedFlowFixture(cfg, c)
	device, bmh := newAttributionHost(f, "bmhlabel")
	agentMachine := f.prefix + "am-attr-bmhlabel"
	agent := f.newAgent("agent-attr-bmhlabel", bmh.GetName(), "tenant-attr-bmhlabel", agentMachine)
	f.newMachine("machine-attr-bmhlabel", agent.GetName(), agentMachine, "worker-attr-bmhlabel")
	f.expectMapping(device, bmh.GetName(), "tenant-attr-bmhlabel", "worker-attr-bmhlabel", metav1.ConditionTrue, "Synced")

	By("Removing the Agent BMH label")
	f.setAgentBMH(agent, "")
	f.expectMapping(device, bmh.GetName(), "", "", metav1.ConditionFalse, "AgentMissing")
	f.expectMappingRefs(device, nil, nil, nil)

	By("Restoring the Agent BMH label")
	f.setAgentBMH(agent, bmh.GetName())
	f.expectMapping(device, bmh.GetName(), "tenant-attr-bmhlabel", "worker-attr-bmhlabel", metav1.ConditionTrue, "Synced")
}

func testTerminatingAgentExcluded(cfg ztAssistedFlowConfig, c client.Client) {
	GinkgoHelper()
	f := newZTAssistedFlowFixture(cfg, c)
	device, bmh := newAttributionHost(f, "terminating")
	keepMachine := f.prefix + "am-attr-terminating-keep"
	keep := f.newAgent("agent-attr-terminating-keep", bmh.GetName(), "tenant-attr-terminating", keepMachine)
	f.newMachine("machine-attr-terminating-keep", keep.GetName(), keepMachine, "worker-attr-terminating")
	otherMachine := f.prefix + "am-attr-terminating-other"
	other := f.newAgent("agent-attr-terminating-other", bmh.GetName(), "tenant-other", otherMachine)
	f.newMachine("machine-attr-terminating-other", other.GetName(), otherMachine, "worker-other")

	f.expectMapping(device, bmh.GetName(), "", "", metav1.ConditionFalse, "Ambiguous")

	By("Terminating the second Agent while it remains observable")
	f.addAgentFinalizer(other.GetName(), ztAssistedFlowTestFinalizer)
	f.delete(other)
	f.expectAgentTerminating(other.GetName())

	f.expectMapping(device, bmh.GetName(), "tenant-attr-terminating", "worker-attr-terminating",
		metav1.ConditionTrue, "Synced")
	f.expectMappingRefs(device,
		attributionRef(f.namespace, keep.GetName()),
		attributionRef(f.namespace, keepMachine),
		attributionRef(f.namespace, f.prefix+"machine-attr-terminating-keep"),
	)
}

func testAttributionSecondNamespace(cfg ztAssistedFlowConfig, c client.Client) {
	GinkgoHelper()
	f := newZTAssistedFlowFixture(cfg, c)
	machineNamespace := f.newExtraNamespace("machine-ns")
	device, bmh := newAttributionHost(f, "secondns")
	agentMachine := f.prefix + "am-attr-secondns"
	agent := f.newAgent("agent-attr-secondns", bmh.GetName(), "tenant-attr-secondns", agentMachine)
	f.setAgentMachineRef(agent, agentMachine, machineNamespace)
	machine := f.newMachineInNamespace(
		machineNamespace, "machine-attr-secondns", agent.GetName(), agentMachine, "worker-attr-secondns",
	)

	f.expectMapping(device, bmh.GetName(), "tenant-attr-secondns", "worker-attr-secondns", metav1.ConditionTrue, "Synced")
	f.expectMappingRefs(device,
		attributionRef(f.namespace, agent.GetName()),
		attributionRef(machineNamespace, agentMachine),
		attributionRef(machineNamespace, machine.GetName()),
	)
}

func testAttributionClearsStaleFields(cfg ztAssistedFlowConfig, c client.Client) {
	GinkgoHelper()
	f := newZTAssistedFlowFixture(cfg, c)
	device, bmh := newAttributionHost(f, "stale")
	agentMachine := f.prefix + "am-attr-stale"
	agent := f.newAgent("agent-attr-stale", bmh.GetName(), "tenant-attr-stale", agentMachine)
	machine := f.newMachine("machine-attr-stale", agent.GetName(), agentMachine, "worker-attr-stale")
	f.expectMapping(device, bmh.GetName(), "tenant-attr-stale", "worker-attr-stale", metav1.ConditionTrue, "Synced")
	agentRef := attributionRef(f.namespace, agent.GetName())
	agentMachineRef := attributionRef(f.namespace, agentMachine)
	machineRef := attributionRef(f.namespace, machine.GetName())
	f.expectMappingRefs(device, agentRef, agentMachineRef, machineRef)

	By("Clearing the Agent cluster binding")
	f.setAgentCluster(agent, "")
	f.expectMapping(device, bmh.GetName(), "", "", metav1.ConditionUnknown, "AgentUnbound")
	f.expectMappingRefs(device, agentRef, nil, nil)

	By("Removing the Agent BMH label")
	f.setAgentBMH(agent, "")
	f.expectMapping(device, bmh.GetName(), "", "", metav1.ConditionFalse, "AgentMissing")
	f.expectMappingRefs(device, nil, nil, nil)
}

// ztAssistedFlowLifecycleSpecs covers the DPUHostMapping object lifecycle: the
// operator recreates a deleted mapping, leaves a same-name object with a
// different immutable spec alone, repairs its owner reference, and removes
// mappings whose DPUDevice is gone. The accessor returns the suite
// configuration and client at spec run time, after BeforeAll has initialized
// them.
func ztAssistedFlowLifecycleSpecs(current func() (ztAssistedFlowConfig, client.Client)) {
	Context("mapping lifecycle", func() {
		It("recreates a mapping deleted externally with the same device identity", func() {
			cfg, c := current()
			testMappingDeletedExternally(cfg, c)
		})

		It("leaves a same-name mapping with a different immutable device identity untouched", func() {
			cfg, c := current()
			testConflictingMappingUntouched(cfg, c)
		})

		It("repairs a removed mapping owner reference", func() {
			cfg, c := current()
			testMappingOwnerReferenceRepaired(cfg, c)
		})

		It("deletes an orphan mapping that has no DPUDevice", func() {
			cfg, c := current()
			testOrphanMappingDeleted(cfg, c)
		})

		It("deletes the mapping when its DPUDevice is deleted", func() {
			cfg, c := current()
			testMappingDeletedWithDevice(cfg, c)
		})
	})
}

// ztAssistedFlowMappingObject builds the DPUHostMapping shape the operator
// writes (api/v1alpha1/dpuhostmapping_types.go). The spec is immutable and
// names one DPUDevice in the mapping's namespace.
func ztAssistedFlowMappingObject(
	namespace, name string,
	labels map[string]string,
	dpuDeviceName string,
) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{Object: map[string]any{}}
	obj.SetGroupVersionKind(ztAssistedFlowMappingGVK)
	obj.SetNamespace(namespace)
	obj.SetName(name)
	obj.SetLabels(labels)
	obj.Object["spec"] = map[string]any{"dpuDeviceName": dpuDeviceName}
	return obj
}

func ztAssistedFlowMappingDeviceName(obj *unstructured.Unstructured) string {
	name, _, _ := unstructured.NestedString(obj.Object, "spec", "dpuDeviceName")
	return name
}

func (f *ztAssistedFlowFixture) getMapping(name string) (*unstructured.Unstructured, error) {
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(ztAssistedFlowMappingGVK)
	err := f.client.Get(context.Background(),
		ztAssistedFlowObjectKey(f.cfg.dpfNamespace, name), obj)
	return obj, err
}

func (f *ztAssistedFlowFixture) waitForMapping(name string) *unstructured.Unstructured {
	GinkgoHelper()
	var obj *unstructured.Unstructured
	Eventually(func(g Gomega) {
		var err error
		obj, err = f.getMapping(name)
		g.Expect(err).NotTo(HaveOccurred(), "get mapping %s", name)
	}).WithTimeout(f.cfg.timeout).WithPolling(f.cfg.interval).Should(Succeed())
	return obj
}

func (f *ztAssistedFlowFixture) expectMappingGone(name string) {
	GinkgoHelper()
	Eventually(func(g Gomega) {
		_, err := f.getMapping(name)
		g.Expect(apierrors.IsNotFound(err)).To(BeTrue(),
			"mapping %s still exists or the get failed: %v", name, err)
	}).WithTimeout(f.cfg.timeout).WithPolling(f.cfg.interval).Should(Succeed())
}

// createConflictingMapping creates a mapping with the DPUDevice's name but a
// different immutable spec. The operator may win the race and create the
// correct mapping first, so delete any occupant and retry until the
// conflicting object exists.
func (f *ztAssistedFlowFixture) createConflictingMapping(
	name, dpuDeviceName string,
) *unstructured.Unstructured {
	GinkgoHelper()
	ctx := context.Background()
	var created *unstructured.Unstructured
	Eventually(func(g Gomega) {
		existing, err := f.getMapping(name)
		if err == nil {
			g.Expect(ztAssistedFlowMappingDeviceName(existing)).To(Equal(name),
				"refusing to delete mapping %s owned by a different device", name)
			device := &provisioningv1.DPUDevice{}
			g.Expect(f.client.Get(ctx, ztAssistedFlowObjectKey(f.cfg.dpfNamespace, name), device)).To(Succeed())
			owned := false
			for _, ref := range existing.GetOwnerReferences() {
				if ref.UID == device.UID {
					owned = true
					break
				}
			}
			g.Expect(owned).To(BeTrue(),
				"refusing to delete mapping %s not owned by fixture device %s", name, device.UID)
			uid := existing.GetUID()
			rv := existing.GetResourceVersion()
			g.Expect(client.IgnoreNotFound(f.client.Delete(ctx, existing,
				client.Preconditions{UID: &uid, ResourceVersion: &rv}))).To(Succeed())
		} else {
			g.Expect(apierrors.IsNotFound(err)).To(BeTrue(),
				"get mapping %s: %v", name, err)
		}
		candidate := ztAssistedFlowMappingObject(f.cfg.dpfNamespace, name, f.labels(), dpuDeviceName)
		g.Expect(f.client.Create(ctx, candidate)).To(Succeed())
		created = candidate
	}).WithTimeout(f.cfg.timeout).WithPolling(f.cfg.interval).Should(Succeed())
	return created
}

// expectMappingUntouched verifies that reconciliation leaves the conflicting
// object in place, with the same UID and immutable spec.
func (f *ztAssistedFlowFixture) expectMappingUntouched(
	name, dpuDeviceName string,
	uid types.UID,
) {
	GinkgoHelper()
	Consistently(func(g Gomega) {
		obj, err := f.getMapping(name)
		g.Expect(err).NotTo(HaveOccurred(), "get mapping %s", name)
		g.Expect(obj.GetUID()).To(Equal(uid), "conflicting mapping was replaced")
		g.Expect(obj.GetDeletionTimestamp().IsZero()).To(BeTrue(),
			"conflicting mapping is being deleted")
		g.Expect(ztAssistedFlowMappingDeviceName(obj)).To(Equal(dpuDeviceName),
			"conflicting mapping spec was modified")
	}).WithTimeout(10 * time.Second).WithPolling(time.Second).Should(Succeed())
}

func testMappingDeletedExternally(cfg ztAssistedFlowConfig, c client.Client) {
	GinkgoHelper()
	f := newZTAssistedFlowFixture(cfg, c)
	device := f.newDevice("life-recreate", "E2E"+strings.ToUpper(cfg.runID)+"LRC0", false)

	original := f.waitForMapping(device.Name)
	Expect(ztAssistedFlowMappingDeviceName(original)).To(Equal(device.Name))
	originalUID := original.GetUID()

	By("Deleting the mapping outside the operator")
	f.delete(original)

	Eventually(func(g Gomega) {
		recreated, err := f.getMapping(device.Name)
		g.Expect(err).NotTo(HaveOccurred(), "get recreated mapping")
		g.Expect(recreated.GetUID()).NotTo(Equal(originalUID),
			"mapping was not recreated")
		g.Expect(ztAssistedFlowMappingDeviceName(recreated)).To(Equal(device.Name))
	}).WithTimeout(cfg.timeout).WithPolling(cfg.interval).Should(Succeed())
}

func testConflictingMappingUntouched(cfg ztAssistedFlowConfig, c client.Client) {
	GinkgoHelper()
	f := newZTAssistedFlowFixture(cfg, c)
	serial := "E2E" + strings.ToUpper(cfg.runID) + "LCF0"
	device := f.newDevice("life-conflict", serial, false)
	otherDevice := f.prefix + "life-conflict-other"
	f.newDevice("life-conflict-other", "E2E"+strings.ToUpper(cfg.runID)+"LCF1", false)

	By("Creating a same-name mapping with a different immutable spec")
	conflict := f.createConflictingMapping(device.Name, otherDevice)
	f.expectMappingUntouched(device.Name, otherDevice, conflict.GetUID())

	By("Forcing a device-driven reconcile")
	f.setDeviceReady(device, serial)
	f.expectMappingUntouched(device.Name, otherDevice, conflict.GetUID())

	By("Deleting the conflicting mapping")
	f.delete(conflict)

	Eventually(func(g Gomega) {
		recreated, err := f.getMapping(device.Name)
		g.Expect(err).NotTo(HaveOccurred(), "get recreated mapping")
		g.Expect(recreated.GetUID()).NotTo(Equal(conflict.GetUID()))
		g.Expect(ztAssistedFlowMappingDeviceName(recreated)).To(Equal(device.Name))
	}).WithTimeout(cfg.timeout).WithPolling(cfg.interval).Should(Succeed())
}

func testMappingOwnerReferenceRepaired(cfg ztAssistedFlowConfig, c client.Client) {
	GinkgoHelper()
	f := newZTAssistedFlowFixture(cfg, c)
	device := f.newDevice("life-owner", "E2E"+strings.ToUpper(cfg.runID)+"LOW0", false)

	mapping := f.waitForMapping(device.Name)
	Expect(mapping.GetOwnerReferences()).To(HaveLen(1))
	Expect(mapping.GetOwnerReferences()[0].UID).To(Equal(device.UID))

	By("Removing the mapping owner reference")
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		latest, err := f.getMapping(device.Name)
		if err != nil {
			return err
		}
		latest.SetOwnerReferences(nil)
		return f.client.Update(context.Background(), latest)
	})
	Expect(err).NotTo(HaveOccurred(), "remove mapping owner reference")

	Eventually(func(g Gomega) {
		repaired := f.waitForMapping(device.Name)
		refs := repaired.GetOwnerReferences()
		g.Expect(refs).To(HaveLen(1))
		g.Expect(refs[0].Name).To(Equal(device.Name))
		g.Expect(refs[0].UID).To(Equal(device.UID))
	}).WithTimeout(cfg.timeout).WithPolling(cfg.interval).Should(Succeed())
}

func testOrphanMappingDeleted(cfg ztAssistedFlowConfig, c client.Client) {
	GinkgoHelper()
	f := newZTAssistedFlowFixture(cfg, c)
	name := f.prefix + "life-orphan"
	orphan := ztAssistedFlowMappingObject(
		cfg.dpfNamespace, name, f.labels(), f.prefix+"life-orphan-missing-device",
	)

	By("Creating a mapping with no DPUDevice")
	Expect(c.Create(context.Background(), orphan)).To(Succeed())

	// The mapping event routes to the reconciler's per-device sync, which is
	// also what the full sync calls for every known key. With no DPUDevice for
	// the key, the mapping is deleted.
	f.expectMappingGone(name)
}

func testMappingDeletedWithDevice(cfg ztAssistedFlowConfig, c client.Client) {
	GinkgoHelper()
	f := newZTAssistedFlowFixture(cfg, c)
	device := f.newDevice("life-device-gone", "E2E"+strings.ToUpper(cfg.runID)+"LDG0", false)
	f.waitForMapping(device.Name)

	By("Deleting the DPUDevice")
	f.delete(device)
	f.expectMappingGone(device.Name)
}
