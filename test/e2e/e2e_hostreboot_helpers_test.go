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
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	dpuprovisioningv1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"
	clusterv1 "open-cluster-management.io/api/cluster/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	provisioningv1alpha1 "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/api/v1alpha1"
	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/test/utils"
)

const (
	// Namespaces. The tenant and DPF namespaces may be shared with other specs,
	// so only the dedicated BMC namespace is deleted on cleanup.
	hrTenantNS = "clusters-tenant"
	hrDPFNS    = dpfOperatorConfigNamespace
	hrBMCNS    = "dpf-e2e-bmc"

	hrSerial         = "MT2536600EMJ"
	hrClusterName    = "e2e-hr-tenant"
	hrBMHName        = "e2e-hr-host"
	hrBMCSecretName  = "e2e-hr-bmc-credentials"
	hrAgentName      = "e2e-hr-agent"
	hrAgentMachine   = "e2e-hr-agentmachine"
	hrMachineName    = "e2e-hr-machine"
	hrNodeName       = "e2e-hr-worker-0"
	hrDPUDeviceName  = "e2e-hr-dpudevice"
	hrDPUName        = "e2e-hr-dpu"
	hrDPUNodeName    = "e2e-hr-dpunode"
	hrDPUFlavorName  = "e2e-hr-dpuflavor"
	hrFakeBMCName    = "fake-bmc"
	hrFakeBMCConf    = "e2e-fake-bmc-conf"
	hrFakeBMCTLS     = "e2e-fake-bmc-tls"
	hrAPIReaderSA    = "e2e-hr-api-reader"
	hrAPIReaderCRB   = "e2e-hr-api-reader"
	hrDefaultBMCImg  = "docker.io/library/nginx:1.27-alpine"
	hrNICModelBF3    = "0x15b3 0xa2dc"
	hrConfigName     = "default"
	hrOperatorDeploy = "dpf-hcp-provisioner-operator"
	hrHostAPISvc     = "dpf-hcp-provisioner-operator-host-api"
	hrHostAPICert    = "dpf-hcp-provisioner-operator-host-api-cert"
	hrHostAPIPort    = "8082"

	hrSerialsAnnotation      = "host.dpu.hcp.io/dpu-serials"
	hrSerialsErrorAnnotation = "host.dpu.hcp.io/dpu-serials-error"
	hrRebootCondition        = "HostRebootRequired"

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

// hrHostsResponse mirrors the /v1/hosts payload (hostreboot.HostsResponse).
type hrHostsResponse struct {
	Clusters []struct {
		Cluster string           `json:"cluster"`
		DPUs    []map[string]any `json:"dpus"`
	} `json:"clusters"`
}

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

// hrCreateMachineChain creates ManagedCluster, Machine, AgentMachine and Agent
// for one host, with every back-reference the notifier verifies.
func hrCreateMachineChain() {
	ctx := context.Background()

	mc := &clusterv1.ManagedCluster{
		ObjectMeta: metav1.ObjectMeta{Name: hrClusterName},
		Spec:       clusterv1.ManagedClusterSpec{HubAcceptsClient: true},
	}
	ExpectWithOffset(1, k8sClient.Create(ctx, mc)).To(Succeed())

	machine := hrNewUnstructured(hrMachineGVK, hrTenantNS, hrMachineName)
	machine.Object["spec"] = map[string]any{"clusterName": hrClusterName}
	machine.Object["status"] = map[string]any{"nodeRef": map[string]any{"name": hrNodeName}}
	ExpectWithOffset(1, k8sClient.Create(ctx, machine)).To(Succeed())
	ExpectWithOffset(1, machine.GetUID()).NotTo(BeEmpty())

	agentMachine := hrNewUnstructured(hrAgentMachineGVK, hrTenantNS, hrAgentMachine)
	agentMachine.SetOwnerReferences([]metav1.OwnerReference{{
		APIVersion: hrMachineGVK.GroupVersion().String(),
		Kind:       "Machine",
		Name:       hrMachineName,
		UID:        machine.GetUID(),
	}})
	agentMachine.Object["spec"] = map[string]any{}
	agentMachine.Object["status"] = map[string]any{
		"agentRef": map[string]any{"name": hrAgentName, "namespace": hrTenantNS},
	}
	ExpectWithOffset(1, k8sClient.Create(ctx, agentMachine)).To(Succeed())

	agent := hrNewUnstructured(hrAgentGVK, hrTenantNS, hrAgentName)
	agent.SetLabels(map[string]string{
		"agent-install.openshift.io/bmh": hrBMHName,
		"agentMachineRef":                hrAgentMachine,
	})
	agent.SetAnnotations(map[string]string{"agentMachineRefNamespace": hrTenantNS})
	agent.Object["spec"] = map[string]any{
		"approved": true,
		"clusterDeploymentName": map[string]any{
			"name":      hrClusterName,
			"namespace": hrTenantNS,
		},
	}
	ExpectWithOffset(1, k8sClient.Create(ctx, agent)).To(Succeed())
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

func hrCreateDPUDevice() {
	device := &dpuprovisioningv1.DPUDevice{
		ObjectMeta: metav1.ObjectMeta{Name: hrDPUDeviceName, Namespace: hrDPFNS},
		Spec:       dpuprovisioningv1.DPUDeviceSpec{SerialNumber: hrSerial},
	}
	ExpectWithOffset(1, k8sClient.Create(context.Background(), device)).To(Succeed())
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

// hrSetHostRebootEnabled flips the operator feature flag. It must be a raw
// merge patch: a typed MergeFrom drops a false bool (omitempty) as null and
// the CRD default puts it back to true.
func hrSetHostRebootEnabled(enabled bool) error {
	cfg := &provisioningv1alpha1.DPFHCPProvisionerConfig{ObjectMeta: metav1.ObjectMeta{Name: hrConfigName}}
	patch := fmt.Sprintf(`{"spec":{"hostRebootEnabled":%t}}`, enabled)
	return k8sClient.Patch(context.Background(), cfg, client.RawPatch(types.MergePatchType, []byte(patch)))
}

// hrGetCondition returns the host reboot condition of the tenant ManagedCluster.
func hrGetCondition(g Gomega) *metav1.Condition {
	mc := &clusterv1.ManagedCluster{}
	g.Expect(k8sClient.Get(context.Background(), types.NamespacedName{Name: hrClusterName}, mc)).To(Succeed())
	return meta.FindStatusCondition(mc.Status.Conditions, hrRebootCondition)
}

// hrExpectHostPublished asserts the condition reports exactly our host.
func hrExpectHostPublished(g Gomega) {
	condition := hrGetCondition(g)
	g.Expect(condition).NotTo(BeNil(), "ManagedCluster has no %s condition", hrRebootCondition)
	g.Expect(condition.Status).To(Equal(metav1.ConditionTrue))
	g.Expect(condition.Reason).To(Equal("HostRebootPending"))
	g.Expect(condition.Message).To(ContainSubstring("1 host(s)"))
	g.Expect(condition.Message).To(ContainSubstring(hrNodeName))
}

// hrExpectNothingPublished asserts the condition reports no pending reboot.
func hrExpectNothingPublished(g Gomega) {
	condition := hrGetCondition(g)
	g.Expect(condition).NotTo(BeNil(), "ManagedCluster has no %s condition", hrRebootCondition)
	g.Expect(condition.Status).To(Equal(metav1.ConditionFalse))
	g.Expect(condition.Reason).To(Equal("NoHostRebootRequired"))
}

// hrCreateAPIReader creates a cluster-admin ServiceAccount and returns a
// short-lived token for it.
func hrCreateAPIReader() string {
	ctx := context.Background()
	sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: hrAPIReaderSA, Namespace: ciNamespace}}
	ExpectWithOffset(1, k8sClient.Create(ctx, sa)).To(Succeed())
	crb := &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: hrAPIReaderCRB},
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: "cluster-admin"},
		Subjects:   []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Name: hrAPIReaderSA, Namespace: ciNamespace}},
	}
	ExpectWithOffset(1, k8sClient.Create(ctx, crb)).To(Succeed())

	out, err := utils.Run(exec.Command("kubectl", "create", "token", hrAPIReaderSA,
		"-n", ciNamespace, "--duration=1h"))
	ExpectWithOffset(1, err).NotTo(HaveOccurred())
	lines := utils.GetNonEmptyLines(out)
	ExpectWithOffset(1, lines).NotTo(BeEmpty(), "kubectl create token returned nothing")
	return strings.TrimSpace(lines[len(lines)-1])
}

// hrEnsureHostAPICert creates the serving certificate the service-CA operator
// would create on OpenShift. It reports whether this spec created it.
func hrEnsureHostAPICert() bool {
	existing := &corev1.Secret{}
	err := k8sClient.Get(context.Background(), types.NamespacedName{Name: hrHostAPICert, Namespace: ciNamespace}, existing)
	if err == nil {
		return false
	}
	ExpectWithOffset(1, apierrors.IsNotFound(err)).To(BeTrue(), "get host API cert: %v", err)
	svcHost := hrHostAPISvc + "." + ciNamespace + ".svc"
	certPEM, keyPEM := hrSelfSignedTLS(svcHost, svcHost+".cluster.local")
	hrCreateTLSSecret(ciNamespace, hrHostAPICert, certPEM, keyPEM)
	return true
}

var hrPortForwardLine = regexp.MustCompile(`Forwarding from 127\.0\.0\.1:(\d+) ->`)

// hrHostAPI talks to the host API through a kubectl port-forward that is
// restarted after any transport error (for example after a pod restart).
type hrHostAPI struct {
	mu     sync.Mutex
	token  string
	cmd    *exec.Cmd
	port   string
	client *http.Client
}

func newHRHostAPI(token string) *hrHostAPI {
	return &hrHostAPI{
		token: token,
		client: &http.Client{
			Timeout: 15 * time.Second,
			Transport: &http.Transport{
				TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // self-signed e2e cert
			},
		},
	}
}

func (a *hrHostAPI) start() error {
	cmd := exec.Command("kubectl", "port-forward", "-n", ciNamespace,
		"svc/"+hrHostAPISvc, ":"+hrHostAPIPort)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	cmd.Stderr = GinkgoWriter
	if err := cmd.Start(); err != nil {
		return err
	}
	portCh := make(chan string, 1)
	go func() {
		scanner := bufio.NewScanner(stdout)
		sent := false
		for scanner.Scan() {
			line := scanner.Text()
			_, _ = fmt.Fprintln(GinkgoWriter, "port-forward:", line)
			if m := hrPortForwardLine.FindStringSubmatch(line); m != nil && !sent {
				portCh <- m[1]
				sent = true
			}
		}
		_, _ = io.Copy(io.Discard, stdout)
	}()
	select {
	case port := <-portCh:
		a.cmd, a.port = cmd, port
		return nil
	case <-time.After(20 * time.Second):
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return fmt.Errorf("kubectl port-forward to %s did not start", hrHostAPISvc)
	}
}

func (a *hrHostAPI) stopLocked() {
	if a.cmd != nil && a.cmd.Process != nil {
		_ = a.cmd.Process.Kill()
		_ = a.cmd.Wait()
	}
	a.cmd, a.port = nil, ""
}

// Stop terminates the port-forward.
func (a *hrHostAPI) Stop() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.stopLocked()
}

// Get performs an authenticated GET and returns the HTTP status and body.
func (a *hrHostAPI) Get(path string) (int, []byte, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cmd == nil {
		if err := a.start(); err != nil {
			return 0, nil, err
		}
	}
	req, err := http.NewRequest(http.MethodGet, "https://127.0.0.1:"+a.port+path, nil)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+a.token)
	resp, err := a.client.Do(req)
	if err != nil {
		// The forwarded pod may be gone; reconnect on the next call.
		a.stopLocked()
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	return resp.StatusCode, body, err
}

// hrWaitForHostAPI waits for the host API to answer over TLS. The server
// polls for the optional certificate volume; if kubelet does not populate it
// in time, restart the operator once so the volume mounts at pod start.
func hrWaitForHostAPI(api *hrHostAPI) {
	answers := func(timeout time.Duration) bool {
		deadline := time.Now().Add(timeout)
		for time.Now().Before(deadline) {
			if code, _, err := api.Get("/healthz"); err == nil && code == http.StatusOK {
				return true
			} else if err != nil {
				_, _ = fmt.Fprintf(GinkgoWriter, "host API not reachable yet: %v\n", err)
			}
			time.Sleep(5 * time.Second)
		}
		return false
	}
	if answers(90 * time.Second) {
		return
	}
	By("restarting the operator so it mounts the host API certificate")
	api.Stop()
	_, err := utils.Run(exec.Command("kubectl", "rollout", "restart", "deployment/"+hrOperatorDeploy, "-n", ciNamespace))
	ExpectWithOffset(1, err).NotTo(HaveOccurred())
	_, err = utils.Run(exec.Command("kubectl", "rollout", "status", "deployment/"+hrOperatorDeploy,
		"-n", ciNamespace, "--timeout=3m"))
	ExpectWithOffset(1, err).NotTo(HaveOccurred())
	ExpectWithOffset(1, answers(hrTimeout)).To(BeTrue(), "host API never answered on :%s", hrHostAPIPort)
}

// hrFindHostRow returns the /v1/hosts row for our DPU serial in our cluster.
func hrFindHostRow(g Gomega, body []byte) map[string]any {
	var resp hrHostsResponse
	g.Expect(json.Unmarshal(body, &resp)).To(Succeed(), "host API body is not JSON: %s", string(body))
	for _, cluster := range resp.Clusters {
		if cluster.Cluster != hrClusterName {
			continue
		}
		for _, row := range cluster.DPUs {
			if row["serial"] == hrSerial {
				return row
			}
		}
	}
	g.Expect(false).To(BeTrue(), "no /v1/hosts row for serial %s in cluster %s: %s", hrSerial, hrClusterName, string(body))
	return nil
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
func hrCleanup(deleteHostAPICert bool) {
	objs := []client.Object{
		&dpuprovisioningv1.DPUNode{ObjectMeta: metav1.ObjectMeta{Name: hrDPUNodeName, Namespace: hrDPFNS}},
		&dpuprovisioningv1.DPU{ObjectMeta: metav1.ObjectMeta{Name: hrDPUName, Namespace: hrDPFNS}},
		&dpuprovisioningv1.DPUDevice{ObjectMeta: metav1.ObjectMeta{Name: hrDPUDeviceName, Namespace: hrDPFNS}},
		hrNewUnstructured(hrAgentGVK, hrTenantNS, hrAgentName),
		hrNewUnstructured(hrAgentMachineGVK, hrTenantNS, hrAgentMachine),
		hrNewUnstructured(hrMachineGVK, hrTenantNS, hrMachineName),
		&bmov1alpha1.BareMetalHost{ObjectMeta: metav1.ObjectMeta{Name: hrBMHName, Namespace: hrTenantNS}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: hrBMCSecretName, Namespace: hrTenantNS}},
		&clusterv1.ManagedCluster{ObjectMeta: metav1.ObjectMeta{Name: hrClusterName}},
		&rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: hrAPIReaderCRB}},
		&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: hrAPIReaderSA, Namespace: ciNamespace}},
	}
	if deleteHostAPICert {
		objs = append(objs, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: hrHostAPICert, Namespace: ciNamespace}})
	}
	for _, obj := range objs {
		hrDeleteIgnoringNotFound(obj)
	}
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: hrBMCNS}}
	if err := k8sClient.Delete(context.Background(), ns); err != nil && !apierrors.IsNotFound(err) {
		warnError("failed to delete namespace %s: %v", hrBMCNS, err)
	}
}
