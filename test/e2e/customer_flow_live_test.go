package e2e

import (
	"context"
	"strings"
	"testing"

	"github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	operatorv1alpha1 "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/api/v1alpha1"
)

func lceTestCustomerReleaseAndTenantAttribution(t *testing.T, cfg lceConfig, c client.Client) {
	f := lceNewFixture(t, cfg, c)
	serial := "E2E" + strings.ToUpper(cfg.runID) + "CFA"
	device := f.newDevice("dev-c", serial, true)
	node := f.newNode("node-c", device.Name)
	bmh := f.newBMH("host-c", map[string]string{
		lceBMHDPUNodeAnnotation: cfg.dpfNamespace + "/" + node.Name,
	})
	f.newHFC(bmh.Name, serial)

	// The host is associated, but Assisted has not registered an Agent yet.
	f.expectMapping(device.Name, bmh.Name, "", "", metav1.ConditionFalse, "AgentMissing")

	// This is the customer release step. On doca10 the harness waits for the
	// real DPU to be Ready before making the host visible to Assisted.
	f.waitForRealDPU()
	f.addInfraEnvLabel(bmh.Name, "e2e-infraenv")
	f.expectBMHLabel(bmh.Name, lceInfraEnvLabel, "e2e-infraenv")

	agentMachine := f.prefix + "am-c"
	agent := f.newAgent("agent-c", bmh.Name, "tenant-c", agentMachine)
	machine := f.newMachine("machine-c", agent.GetName(), agentMachine, "worker-c")
	f.expectMapping(device.Name, bmh.Name, "tenant-c", "worker-c", metav1.ConditionTrue, "Synced")

	f.setAgentCluster(agent, "")
	f.expectMapping(device.Name, bmh.Name, "", "", metav1.ConditionUnknown, "AgentUnbound")

	f.setAgentCluster(agent, "tenant-c")
	f.expectMapping(device.Name, bmh.Name, "tenant-c", "worker-c", metav1.ConditionTrue, "Synced")

	f.setMachineNode(machine, "")
	f.expectMapping(device.Name, bmh.Name, "tenant-c", "", metav1.ConditionUnknown, "NodeJoining")

	f.setMachineNode(machine, "worker-c")
	f.expectMapping(device.Name, bmh.Name, "tenant-c", "worker-c", metav1.ConditionTrue, "Synced")
}

func lceTestRealMappingReadOnly(t *testing.T, cfg lceConfig, c client.Client) {
	if cfg.realDevice == "" || cfg.realBMH == "" || cfg.realCluster == "" || cfg.realNode == "" {
		t.Skip("set LIVE_E2E_REAL_DEVICE, LIVE_E2E_REAL_BMH, " +
			"LIVE_E2E_REAL_CLUSTER and LIVE_E2E_REAL_NODE for the read-only check")
	}
	g := gomega.NewWithT(t)
	g.Eventually(func(g gomega.Gomega) {
		obj := &operatorv1alpha1.DPUHostMapping{}
		g.Expect(c.Get(context.Background(), types.NamespacedName{
			Name: cfg.realDevice, Namespace: cfg.dpfNamespace,
		}, obj)).To(gomega.Succeed())
		mapped := lceCondition(obj, operatorv1alpha1.DPUHostMappingConditionMapped)
		g.Expect(mapped).NotTo(gomega.BeNil())
		g.Expect(mapped.Status).To(gomega.Equal(metav1.ConditionTrue))
		g.Expect(mapped.Reason).To(gomega.Equal("Synced"))
		g.Expect(obj.Status.BareMetalHostRef).NotTo(gomega.BeNil())
		g.Expect(obj.Status.BareMetalHostRef.Name).To(gomega.Equal(cfg.realBMH))
		g.Expect(obj.Status.Cluster).To(gomega.Equal(cfg.realCluster))
		g.Expect(obj.Status.TenantNodeName).To(gomega.Equal(cfg.realNode))
		if cfg.realDPU != "" {
			g.Expect(obj.Status.DPUName).To(gomega.Equal(cfg.realDPU))
			g.Expect(obj.Status.DPUPhase).NotTo(gomega.BeEmpty())
		}
		for _, conditionType := range []string{
			operatorv1alpha1.DPUHostMappingConditionReprovisionPending,
			operatorv1alpha1.DPUHostMappingConditionProvisioningOnHold,
			operatorv1alpha1.DPUHostMappingConditionRebootRequired,
		} {
			g.Expect(lceCondition(obj, conditionType)).NotTo(gomega.BeNil(), conditionType)
		}
	}, cfg.timeout, cfg.interval).Should(gomega.Succeed())
}
