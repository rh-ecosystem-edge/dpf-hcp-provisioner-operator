/*
Copyright 2025.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package e2e

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"os"
	"os/exec"
	"strings"
	"time"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	dpuprovisioningv1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	provisioningv1alpha1 "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/api/v1alpha1"
	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/hostmapping"
	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/test/utils"
)

const (
	// Namespaces. The tenant and DPF namespaces may be shared with other specs,
	// so only the dedicated BMC namespace is deleted on cleanup.
	hrTenantNS = "clusters-tenant"
	hrDPFNS    = dpfOperatorConfigNamespace
	hrBMCNS    = "dpf-e2e-bmc"

	hrSerial        = "MT2536600EMJ"
	hrClusterName   = "e2e-hr-tenant"
	hrBMHName       = "e2e-hr-host"
	hrBMCSecretName = "e2e-hr-bmc-credentials"
	hrAgentName     = "e2e-hr-agent"
	hrAgentMachine  = "e2e-hr-agentmachine"
	hrMachineName   = "e2e-hr-machine"
	hrNodeName      = "e2e-hr-worker-0"
	hrDPUDeviceName = "e2e-hr-dpudevice"
	hrDPUName       = "e2e-hr-dpu"
	hrDPUNodeName   = "e2e-hr-dpunode"
	hrDPUFlavorName = "e2e-hr-dpuflavor"
	hrFakeBMCName   = "fake-bmc"
	hrFakeBMCConf   = "e2e-fake-bmc-conf"
	hrFakeBMCTLS    = "e2e-fake-bmc-tls"
	hrDefaultBMCImg = "docker.io/library/nginx:1.27-alpine"
	hrNICModelBF3   = "0x15b3 0xa2dc"

	// The stale claimant: a host that still carries the DPU serial but can no
	// longer own it, with a full Agent/Machine chain in a second tenant.
	hrStaleBMHName     = "e2e-hr-host-stale"
	hrStaleCluster     = "e2e-hr-tenant-2"
	hrStaleMachineName = "e2e-hr-machine-stale"
	hrStaleAgentMach   = "e2e-hr-agentmachine-stale"
	hrStaleAgentName   = "e2e-hr-agent-stale"
	hrStaleNodeName    = "e2e-hr-worker-1"
	hrStaleBMCSecret   = "e2e-hr-bmc-stale" // deliberately never created
	hrNICModelCX6      = "0x15b3 0x101b"    // a ConnectX-6 Dx, not a DPU

	// The mapping lives next to its DPUDevice under the device's name.
	hrProjectionName = hrDPUDeviceName

	hrTimeout  = 2 * time.Minute
	hrInterval = 3 * time.Second
)

var (
	hrAgentGVK        = schema.GroupVersionKind{Group: "agent-install.openshift.io", Version: "v1beta1", Kind: "Agent"}
	hrAgentMachineGVK = schema.GroupVersionKind{
		Group: "capi-provider.agent-install.openshift.io", Version: "v1beta1", Kind: "AgentMachine",
	}
	hrMachineGVK = schema.GroupVersionKind{Group: "cluster.x-k8s.io", Version: "v1beta2", Kind: "Machine"}
)

func hrNewUnstructured(gvk schema.GroupVersionKind, ns, name string) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{Object: map[string]any{}}
	obj.SetGroupVersionKind(gvk)
	obj.SetNamespace(ns)
	obj.SetName(name)
	return obj
}

// hrSelfSignedTLS returns a PEM certificate and key valid for the given DNS
// names plus localhost/127.0.0.1.
func hrSelfSignedTLS(dnsNames ...string) (certPEM, keyPEM []byte) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	ExpectWithOffset(1, err).NotTo(HaveOccurred())
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 62))
	ExpectWithOffset(1, err).NotTo(HaveOccurred())
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: dnsNames[0]},
		DNSNames:              append(dnsNames, "localhost"),
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	ExpectWithOffset(1, err).NotTo(HaveOccurred())
	keyDER, err := x509.MarshalECPrivateKey(key)
	ExpectWithOffset(1, err).NotTo(HaveOccurred())
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
}

func hrCreateTLSSecret(ns, name string, certPEM, keyPEM []byte) {
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		Type:       corev1.SecretTypeTLS,
		Data:       map[string][]byte{corev1.TLSCertKey: certPEM, corev1.TLSPrivateKeyKey: keyPEM},
	}
	ExpectWithOffset(1, k8sClient.Create(context.Background(), secret)).To(Succeed(), "create TLS secret %s/%s", ns, name)
}

// hrFakeBMCNginxConf answers exactly the Redfish paths the inventory client
// walks; everything else (for example .../NetworkAdapters) is a 404.
func hrFakeBMCNginxConf() string {
	routes := []struct{ path, body string }{
		{"/redfish/v1/Chassis", `{"Members":[{"@odata.id":"/redfish/v1/Chassis/1"}]}`},
		{"/redfish/v1/Chassis/1", `{"PCIeDevices":{"@odata.id":"/redfish/v1/Chassis/1/PCIeDevices"},"NetworkAdapters":null}`},
		{"/redfish/v1/Chassis/1/PCIeDevices", `{"Members":[{"@odata.id":"/redfish/v1/Chassis/1/PCIeDevices/1"}]}`},
		{"/redfish/v1/Chassis/1/PCIeDevices/1", `{"SerialNumber":"` + hrSerial + `","Manufacturer":"Mellanox Technologies"}`},
		{"/redfish/v1/Systems", `{"Members":[]}`},
	}
	var b strings.Builder
	b.WriteString("worker_processes 1;\nerror_log /dev/stderr info;\npid /tmp/nginx.pid;\n")
	b.WriteString("events { worker_connections 64; }\n")
	b.WriteString("http {\n  access_log /dev/stdout;\n  server {\n    listen 443 ssl;\n")
	b.WriteString("    ssl_certificate /tls/tls.crt;\n    ssl_certificate_key /tls/tls.key;\n")
	for _, r := range routes {
		fmt.Fprintf(&b, "    location = %s { default_type application/json; return 200 '%s'; }\n", r.path, r.body)
	}
	b.WriteString("    location / { return 404; }\n  }\n}\n")
	return b.String()
}

// hrDeployFakeBMC deploys an nginx Redfish stub behind Service fake-bmc:443.
func hrDeployFakeBMC() {
	ctx := context.Background()
	image := os.Getenv("E2E_FAKE_BMC_IMAGE")
	if image == "" {
		image = hrDefaultBMCImg
	}
	certPEM, keyPEM := hrSelfSignedTLS(hrFakeBMCName+"."+hrBMCNS+".svc", hrFakeBMCName+"."+hrBMCNS+".svc.cluster.local")
	hrCreateTLSSecret(hrBMCNS, hrFakeBMCTLS, certPEM, keyPEM)

	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: hrFakeBMCConf, Namespace: hrBMCNS},
		Data:       map[string]string{"nginx.conf": hrFakeBMCNginxConf()},
	}
	ExpectWithOffset(1, k8sClient.Create(ctx, cm)).To(Succeed())

	labels := map[string]string{"app": hrFakeBMCName}
	deploy := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: hrFakeBMCName, Namespace: hrBMCNS, Labels: labels},
		Spec: appsv1.DeploymentSpec{
			Replicas: ptr.To[int32](1),
			Selector: &metav1.LabelSelector{MatchLabels: labels},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{{
						Name:  "nginx",
						Image: image,
						Ports: []corev1.ContainerPort{{Name: "https", ContainerPort: 443}},
						ReadinessProbe: &corev1.Probe{
							ProbeHandler: corev1.ProbeHandler{
								TCPSocket: &corev1.TCPSocketAction{Port: intstr.FromInt32(443)},
							},
							PeriodSeconds: 2,
						},
						VolumeMounts: []corev1.VolumeMount{
							{Name: "conf", MountPath: "/etc/nginx/nginx.conf", SubPath: "nginx.conf", ReadOnly: true},
							{Name: "tls", MountPath: "/tls", ReadOnly: true},
						},
					}},
					Volumes: []corev1.Volume{
						{Name: "conf", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
							LocalObjectReference: corev1.LocalObjectReference{Name: hrFakeBMCConf},
						}}},
						{Name: "tls", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
							SecretName: hrFakeBMCTLS,
						}}},
					},
				},
			},
		},
	}
	ExpectWithOffset(1, k8sClient.Create(ctx, deploy)).To(Succeed())

	svc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: hrFakeBMCName, Namespace: hrBMCNS},
		Spec: corev1.ServiceSpec{
			Selector: labels,
			Ports:    []corev1.ServicePort{{Name: "https", Port: 443, TargetPort: intstr.FromInt32(443)}},
		},
	}
	ExpectWithOffset(1, k8sClient.Create(ctx, svc)).To(Succeed())

	_, err := utils.Run(exec.Command("kubectl", "rollout", "status", "deployment/"+hrFakeBMCName,
		"-n", hrBMCNS, "--timeout=3m"))
	ExpectWithOffset(1, err).NotTo(HaveOccurred(), "fake BMC did not become ready")
}

// hrHostChain names the four objects that bind a BareMetalHost to a tenant and
// a Node.
type hrHostChain struct {
	bmh, machine, agentMachine, agent, cluster, node string
}

// hrCreateHostChain creates the Machine, AgentMachine and Agent for one host,
// with every back-reference the projector verifies.
func hrCreateHostChain(c hrHostChain) {
	ctx := context.Background()

	machine := hrNewUnstructured(hrMachineGVK, hrTenantNS, c.machine)
	machine.Object["spec"] = map[string]any{"clusterName": c.cluster}
	machine.Object["status"] = map[string]any{"nodeRef": map[string]any{"name": c.node}}
	ExpectWithOffset(1, k8sClient.Create(ctx, machine)).To(Succeed())
	ExpectWithOffset(1, machine.GetUID()).NotTo(BeEmpty())

	agentMachine := hrNewUnstructured(hrAgentMachineGVK, hrTenantNS, c.agentMachine)
	agentMachine.SetOwnerReferences([]metav1.OwnerReference{{
		APIVersion: hrMachineGVK.GroupVersion().String(),
		Kind:       "Machine",
		Name:       c.machine,
		UID:        machine.GetUID(),
	}})
	agentMachine.Object["spec"] = map[string]any{}
	agentMachine.Object["status"] = map[string]any{
		"agentRef": map[string]any{"name": c.agent, "namespace": hrTenantNS},
	}
	ExpectWithOffset(1, k8sClient.Create(ctx, agentMachine)).To(Succeed())

	agent := hrNewUnstructured(hrAgentGVK, hrTenantNS, c.agent)
	agent.SetLabels(map[string]string{
		"agent-install.openshift.io/bmh": c.bmh,
		"agentMachineRef":                c.agentMachine,
	})
	agent.SetAnnotations(map[string]string{"agentMachineRefNamespace": hrTenantNS})
	agent.Object["spec"] = map[string]any{
		"approved": true,
		"clusterDeploymentName": map[string]any{
			"name":      c.cluster,
			"namespace": hrTenantNS,
		},
	}
	ExpectWithOffset(1, k8sClient.Create(ctx, agent)).To(Succeed())
}

func hrCreateMachineChain() {
	hrCreateHostChain(hrHostChain{
		bmh:          hrBMHName,
		machine:      hrMachineName,
		agentMachine: hrAgentMachine,
		agent:        hrAgentName,
		cluster:      hrClusterName,
		node:         hrNodeName,
	})
}

// hrCreateBMH creates the BMC credentials and a BMH whose status (no status
// subresource on the stub CRD) already carries BMO's goodCredentials and a
// BlueField-3 NIC, so the resolver scans it immediately.
func hrCreateBMH() {
	ctx := context.Background()
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: hrBMCSecretName, Namespace: hrTenantNS},
		Data:       map[string][]byte{"username": []byte("admin"), "password": []byte("e2e-password")},
	}
	ExpectWithOffset(1, k8sClient.Create(ctx, secret)).To(Succeed())

	bmh := &bmov1alpha1.BareMetalHost{
		ObjectMeta: metav1.ObjectMeta{Name: hrBMHName, Namespace: hrTenantNS},
		Spec: bmov1alpha1.BareMetalHostSpec{
			BMC: bmov1alpha1.BMCDetails{
				Address:                        fmt.Sprintf("redfish-virtualmedia+https://%s.%s.svc:443", hrFakeBMCName, hrBMCNS),
				CredentialsName:                hrBMCSecretName,
				DisableCertificateVerification: true,
			},
		},
		Status: bmov1alpha1.BareMetalHostStatus{
			GoodCredentials: bmov1alpha1.CredentialsStatus{
				Reference: &corev1.SecretReference{Name: hrBMCSecretName, Namespace: hrTenantNS},
				Version:   "1",
			},
			HardwareDetails: &bmov1alpha1.HardwareDetails{
				NIC: []bmov1alpha1.NIC{{Name: "ens1f0np0", Model: hrNICModelBF3, MAC: "02:00:00:00:00:01"}},
			},
		},
	}
	ExpectWithOffset(1, k8sClient.Create(ctx, bmh)).To(Succeed())
}

// hrCreateStaleClaimant creates a host that still carries the DPU serial but
// can no longer own it: its inventory shows a ConnectX NIC, not a DPU, and its
// BMC secret does not exist, so BMO never validates it and the resolver leaves
// the claim untouched. Its own tenant chain means a wrong tie-break would
// publish that tenant as the DPU's owner.
func hrCreateStaleClaimant() {
	hrCreateHostChain(hrHostChain{
		bmh:          hrStaleBMHName,
		machine:      hrStaleMachineName,
		agentMachine: hrStaleAgentMach,
		agent:        hrStaleAgentName,
		cluster:      hrStaleCluster,
		node:         hrStaleNodeName,
	})

	bmh := &bmov1alpha1.BareMetalHost{
		ObjectMeta: metav1.ObjectMeta{
			Name:        hrStaleBMHName,
			Namespace:   hrTenantNS,
			Annotations: map[string]string{hostmapping.BMHHardwareSerialsAnnotation: hrSerial},
		},
		Spec: bmov1alpha1.BareMetalHostSpec{
			BMC: bmov1alpha1.BMCDetails{
				Address:         "redfish-virtualmedia+https://192.0.2.1/redfish/v1/Systems/1",
				CredentialsName: hrStaleBMCSecret,
			},
		},
		Status: bmov1alpha1.BareMetalHostStatus{
			HardwareDetails: &bmov1alpha1.HardwareDetails{
				NIC: []bmov1alpha1.NIC{{Name: "ens2f0np0", Model: hrNICModelCX6, MAC: "02:00:00:00:00:02"}},
			},
		},
	}
	ExpectWithOffset(1, k8sClient.Create(context.Background(), bmh)).To(Succeed())
}

// hrSetBMCPort points the host's BMC at a port nothing listens on. The next
// scan fails the way a transient BMC outage does, and the last good serial
// stays in the annotation.
func hrSetBMCPort(port int) {
	address := fmt.Sprintf("redfish-virtualmedia+https://%s.%s.svc:%d", hrFakeBMCName, hrBMCNS, port)
	patch := fmt.Sprintf(`{"spec":{"bmc":{"address":%q}}}`, address)
	bmh := &bmov1alpha1.BareMetalHost{ObjectMeta: metav1.ObjectMeta{Name: hrBMHName, Namespace: hrTenantNS}}
	ExpectWithOffset(1, k8sClient.Patch(context.Background(), bmh,
		client.RawPatch(types.MergePatchType, []byte(patch)))).To(Succeed())
}

// hrCreateDPUDevice creates the card and records what DPF would observe on
// it: Ready, the card serial and the mode. Automatic matching waits for both.
func hrCreateDPUDevice() {
	ctx := context.Background()
	device := &dpuprovisioningv1.DPUDevice{
		ObjectMeta: metav1.ObjectMeta{Name: hrDPUDeviceName, Namespace: hrDPFNS},
		Spec:       dpuprovisioningv1.DPUDeviceSpec{SerialNumber: hrSerial},
	}
	ExpectWithOffset(1, k8sClient.Create(ctx, device)).To(Succeed())
	device.Status.SerialNumber = ptr.To(hrSerial)
	device.Status.DPUMode = dpuprovisioningv1.DpuMode
	device.Status.Conditions = []metav1.Condition{{
		Type:               string(dpuprovisioningv1.ConditionDpuDeviceReady),
		Status:             metav1.ConditionTrue,
		Reason:             "Ready",
		LastTransitionTime: metav1.Now(),
	}}
	ExpectWithOffset(1, k8sClient.Status().Update(ctx, device)).To(Succeed())
}

// hrCreateDPUAndNode creates a DPU and a DPUNode with the external reboot
// method and the live reboot-required annotation.
func hrCreateDPUAndNode() {
	ctx := context.Background()
	dpu := &dpuprovisioningv1.DPU{
		ObjectMeta: metav1.ObjectMeta{Name: hrDPUName, Namespace: hrDPFNS},
		Spec: dpuprovisioningv1.DPUSpec{
			DPUNodeName:   hrDPUNodeName,
			DPUDeviceName: hrDPUDeviceName,
			BFB:           ptr.To("e2e-bfb"),
			SerialNumber:  hrSerial,
			DPUFlavor:     hrDPUFlavorName,
			NodeEffect: dpuprovisioningv1.NodeEffect{
				Action: dpuprovisioningv1.Action{NoEffect: ptr.To(true)},
			},
		},
	}
	ExpectWithOffset(1, k8sClient.Create(ctx, dpu)).To(Succeed())

	node := &dpuprovisioningv1.DPUNode{
		ObjectMeta: metav1.ObjectMeta{
			Name:      hrDPUNodeName,
			Namespace: hrDPFNS,
			Annotations: map[string]string{
				dpuprovisioningv1.DPUNodeExternalRebootRequiredAnnotation: "",
			},
		},
		Spec: dpuprovisioningv1.DPUNodeSpec{
			NodeRebootMethod: &dpuprovisioningv1.NodeRebootMethod{External: &dpuprovisioningv1.External{}},
			DPUs:             []dpuprovisioningv1.DPURef{{Name: hrDPUDeviceName}},
		},
	}
	ExpectWithOffset(1, k8sClient.Create(ctx, node)).To(Succeed())
}

// hrSetRebootAnnotation adds or removes the live external-reboot annotation
// on the DPUNode with a raw merge patch.
func hrSetRebootAnnotation(present bool) {
	value := `null`
	if present {
		value = `""`
	}
	patch := fmt.Sprintf(`{"metadata":{"annotations":{%q:%s}}}`,
		dpuprovisioningv1.DPUNodeExternalRebootRequiredAnnotation, value)
	node := &dpuprovisioningv1.DPUNode{ObjectMeta: metav1.ObjectMeta{Name: hrDPUNodeName, Namespace: hrDPFNS}}
	ExpectWithOffset(1, k8sClient.Patch(context.Background(), node,
		client.RawPatch(types.MergePatchType, []byte(patch)))).To(Succeed())
}

// hrSetHostMappingEnabled flips the operator mapping feature flag. It must be a raw
// merge patch: a typed MergeFrom drops a false bool (omitempty) as null and
// the CRD default puts it back to true.
func hrSetHostMappingEnabled(enabled bool) error {
	cfg := &provisioningv1alpha1.DPFHCPProvisionerConfig{
		ObjectMeta: metav1.ObjectMeta{Name: provisioningv1alpha1.DefaultConfigName},
	}
	patch := fmt.Sprintf(`{"spec":{"dpuHostMappingEnabled":%t}}`, enabled)
	return k8sClient.Patch(context.Background(), cfg, client.RawPatch(types.MergePatchType, []byte(patch)))
}

// hrGetProjection returns the DPUHostMapping object for the e2e DPU.
func hrGetProjection(g Gomega) *provisioningv1alpha1.DPUHostMapping {
	var obj provisioningv1alpha1.DPUHostMapping
	key := types.NamespacedName{Namespace: hrDPFNS, Name: hrProjectionName}
	g.Expect(k8sClient.Get(context.Background(), key, &obj)).To(Succeed())
	return &obj
}

// hrExpectProjectionMapped asserts the card row exists, is attributed to the
// tenant and is Mapped=True/Synced, and returns its RebootRequired condition.
func hrExpectProjectionMapped(g Gomega) *metav1.Condition {
	obj := hrGetProjection(g)
	g.Expect(obj.Status.Cluster).To(Equal(hrClusterName))
	g.Expect(obj.Status.Host).To(Equal(hrBMHName))
	g.Expect(obj.Status.Node).To(Equal(hrNodeName))
	g.Expect(obj.Spec).To(Equal(provisioningv1alpha1.DPUHostMappingSpec{DPUDeviceName: hrDPUDeviceName}))
	g.Expect(obj.Status.DPUNodeName).To(Equal(hrDPUNodeName))
	g.Expect(obj.Status.DPUName).To(Equal(hrDPUName))
	g.Expect(obj.Status.DPUMode).To(Equal("dpu"))
	g.Expect(obj.OwnerReferences).To(HaveLen(1))
	g.Expect(obj.OwnerReferences[0].Kind).To(Equal(dpuprovisioningv1.DPUDeviceKind))

	mapped := meta.FindStatusCondition(obj.Status.Conditions, provisioningv1alpha1.DPUHostMappingConditionMapped)
	g.Expect(mapped).NotTo(BeNil())
	g.Expect(mapped.Status).To(Equal(metav1.ConditionTrue))
	g.Expect(mapped.Reason).To(Equal("Synced"))
	reboot := meta.FindStatusCondition(obj.Status.Conditions, provisioningv1alpha1.DPUHostMappingConditionRebootRequired)
	g.Expect(reboot).NotTo(BeNil())
	return reboot
}

// hrExpectProjectionReboot asserts the row is attributed and asks for a reboot.
func hrExpectProjectionReboot(g Gomega) {
	reboot := hrExpectProjectionMapped(g)
	g.Expect(reboot.Status).To(Equal(metav1.ConditionTrue))
	g.Expect(reboot.Reason).To(Equal(provisioningv1alpha1.DPUHostMappingReasonExternalRebootRequested))
}

// hrExpectProjectionNoReboot asserts the row is attributed and asks for no
// reboot. The projector keeps a row for every card, requested or not.
func hrExpectProjectionNoReboot(g Gomega) {
	reboot := hrExpectProjectionMapped(g)
	g.Expect(reboot.Status).To(Equal(metav1.ConditionFalse))
	g.Expect(reboot.Reason).To(Equal(provisioningv1alpha1.DPUHostMappingReasonNoRebootRequested))
}

// hrExpectNoProjections asserts the operator removed every managed object.
func hrExpectNoProjections(g Gomega) {
	var list provisioningv1alpha1.DPUHostMappingList
	g.Expect(k8sClient.List(context.Background(), &list)).To(Succeed())
	g.Expect(list.Items).To(BeEmpty())
}

// hrExpectBMHScanFailed asserts the host kept its last good serial and the
// resolver recorded the failed scan that a BMC outage produces.
func hrExpectBMHScanFailed(g Gomega) {
	bmh := &bmov1alpha1.BareMetalHost{}
	g.Expect(k8sClient.Get(context.Background(),
		types.NamespacedName{Name: hrBMHName, Namespace: hrTenantNS}, bmh)).To(Succeed())
	g.Expect(bmh.Annotations).To(HaveKeyWithValue(hostmapping.BMHHardwareSerialsAnnotation, hrSerial))
	g.Expect(bmh.Annotations[hostmapping.BMHSerialsErrorAnnotation]).To(HavePrefix("Unavailable"))
}

// hrExpectProjectionAmbiguous asserts the projector refuses to choose between
// two hosts whose inventory lists the same serial: no tenant and no host is
// published.
func hrExpectProjectionAmbiguous(g Gomega) {
	obj := hrGetProjection(g)
	g.Expect(obj.Status.Cluster).To(BeEmpty(), "a contested serial must not be attributed to a tenant")
	g.Expect(obj.Status.Host).To(BeEmpty(), "a contested serial must not pick a host")
	mapped := meta.FindStatusCondition(obj.Status.Conditions, provisioningv1alpha1.DPUHostMappingConditionMapped)
	g.Expect(mapped).NotTo(BeNil())
	g.Expect(mapped.Status).To(Equal(metav1.ConditionFalse))
	g.Expect(mapped.Reason).To(Equal("Ambiguous"))
}

// hrDeleteIgnoringNotFound deletes obj and waits until it is gone.
func hrDeleteIgnoringNotFound(obj client.Object) {
	ctx := context.Background()
	if err := k8sClient.Delete(ctx, obj); err != nil && !apierrors.IsNotFound(err) && !meta.IsNoMatchError(err) {
		warnError("failed to delete %T %s/%s: %v", obj, obj.GetNamespace(), obj.GetName(), err)
		return
	}
	Eventually(func() bool {
		err := k8sClient.Get(ctx, client.ObjectKeyFromObject(obj), obj)
		return apierrors.IsNotFound(err) || meta.IsNoMatchError(err)
	}, time.Minute, time.Second).Should(BeTrue(), "%T %s/%s was not deleted", obj, obj.GetNamespace(), obj.GetName())
}

// hrCleanup deletes only the objects this spec creates. The BMC namespace is
// dedicated to this spec; the tenant and DPF namespaces are left in place.
func hrCleanup() {
	objs := []client.Object{
		&dpuprovisioningv1.DPUNode{ObjectMeta: metav1.ObjectMeta{Name: hrDPUNodeName, Namespace: hrDPFNS}},
		&dpuprovisioningv1.DPU{ObjectMeta: metav1.ObjectMeta{Name: hrDPUName, Namespace: hrDPFNS}},
		&dpuprovisioningv1.DPUDevice{ObjectMeta: metav1.ObjectMeta{Name: hrDPUDeviceName, Namespace: hrDPFNS}},
		hrNewUnstructured(hrAgentGVK, hrTenantNS, hrAgentName),
		hrNewUnstructured(hrAgentMachineGVK, hrTenantNS, hrAgentMachine),
		hrNewUnstructured(hrMachineGVK, hrTenantNS, hrMachineName),
		&bmov1alpha1.BareMetalHost{ObjectMeta: metav1.ObjectMeta{Name: hrBMHName, Namespace: hrTenantNS}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: hrBMCSecretName, Namespace: hrTenantNS}},
		// The stale claimant and its chain, in case the conflict spec failed
		// before it removed them.
		hrNewUnstructured(hrAgentGVK, hrTenantNS, hrStaleAgentName),
		hrNewUnstructured(hrAgentMachineGVK, hrTenantNS, hrStaleAgentMach),
		hrNewUnstructured(hrMachineGVK, hrTenantNS, hrStaleMachineName),
		&bmov1alpha1.BareMetalHost{ObjectMeta: metav1.ObjectMeta{Name: hrStaleBMHName, Namespace: hrTenantNS}},
	}
	for _, obj := range objs {
		hrDeleteIgnoringNotFound(obj)
	}

	// Safety net: the projector removes these when the sources go away.
	var list provisioningv1alpha1.DPUHostMappingList
	if err := k8sClient.List(context.Background(), &list); err == nil {
		for i := range list.Items {
			hrDeleteIgnoringNotFound(&list.Items[i])
		}
	}

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: hrBMCNS}}
	if err := k8sClient.Delete(context.Background(), ns); err != nil && !apierrors.IsNotFound(err) {
		warnError("failed to delete namespace %s: %v", hrBMCNS, err)
	}
}
