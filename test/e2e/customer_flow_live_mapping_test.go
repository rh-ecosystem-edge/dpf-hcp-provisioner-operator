package e2e

import (
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func lceTestExplicitBMHAssociation(t *testing.T, cfg lceConfig, c client.Client) {
	f := lceNewFixture(t, cfg, c)
	device := f.newDevice("dev-a", "E2E"+strings.ToUpper(cfg.runID)+"EXPA", true)
	node := f.newNode("node-a", device.Name)
	bmh := f.newBMH("host-a", map[string]string{
		lceBMHDPUNodeAnnotation: cfg.dpfNamespace + "/" + node.Name,
	})
	agentMachine := f.prefix + "am-a"
	agent := f.newAgent("agent-a", bmh.Name, "tenant-a", agentMachine)
	f.newMachine("machine-a", agent.GetName(), agentMachine, "worker-a")

	f.expectMapping(device.Name, bmh.Name, "tenant-a", "worker-a", metav1.ConditionTrue, "Synced")

	f.removeBMHAnnotation(bmh.Name, lceBMHDPUNodeAnnotation)
	f.expectMapping(device.Name, "", "", "", metav1.ConditionFalse, "Unmapped")

	f.setBMHAnnotation(bmh.Name, lceBMHDPUNodeAnnotation, cfg.dpfNamespace+"/"+node.Name)
	f.expectMapping(device.Name, bmh.Name, "tenant-a", "worker-a", metav1.ConditionTrue, "Synced")
}

func lceTestFirmwareFallbackAndAmbiguity(t *testing.T, cfg lceConfig, c client.Client) {
	f := lceNewFixture(t, cfg, c)
	serial := "E2E" + strings.ToUpper(cfg.runID) + "FWA"
	device := f.newDevice("dev-b", serial, false)
	f.newNode("node-b", device.Name)
	bmh := f.newBMH("host-b", nil)
	f.newHFC(bmh.Name, serial)
	agentMachine := f.prefix + "am-b"
	agent := f.newAgent("agent-b", bmh.Name, "tenant-b", agentMachine)
	f.newMachine("machine-b", agent.GetName(), agentMachine, "worker-b")

	// Firmware fallback waits for DPF to report the device Ready and observed
	// serial. The explicit path does not.
	f.expectMapping(device.Name, "", "", "", metav1.ConditionFalse, "Unmapped")
	f.setDeviceReady(device, serial)
	f.expectMapping(device.Name, bmh.Name, "tenant-b", "worker-b", metav1.ConditionTrue, "Synced")

	stale := f.newBMH("host-b-stale", nil)
	f.newHFC(stale.Name, serial)
	f.expectMapping(device.Name, "", "", "", metav1.ConditionFalse, "Ambiguous")

	f.setBMHAnnotation(bmh.Name, lceBMHDPUNodeAnnotation, cfg.dpfNamespace+"/"+f.prefix+"node-b")
	f.expectMapping(device.Name, bmh.Name, "tenant-b", "worker-b", metav1.ConditionTrue, "Synced")

	f.removeBMHAnnotation(bmh.Name, lceBMHDPUNodeAnnotation)
	f.expectMapping(device.Name, "", "", "", metav1.ConditionFalse, "Ambiguous")

	f.delete(stale)
	f.expectMapping(device.Name, bmh.Name, "tenant-b", "worker-b", metav1.ConditionTrue, "Synced")
}
