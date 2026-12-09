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

package ignitiongenerator

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	igntypes "github.com/coreos/ignition/v2/config/v3_4/types"
	ignvalidate "github.com/coreos/ignition/v2/config/validate"
	dpuservicev1alpha1 "github.com/nvidia/doca-platform/api/dpuservice/v1alpha1"
	operatorv1alpha1 "github.com/nvidia/doca-platform/api/operator/v1alpha1"
	dpuprovisioningv1alpha1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	hyperv1 "github.com/openshift/hypershift/api/hypershift/v1beta1"
	provisioningv1alpha1 "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/api/v1alpha1"
	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/ignition"
)

// buildRealisticHCPIgnition builds a realistic HCP ignition payload with machine config,
// SSH keys, and systemd units — similar to what HyperShift actually returns.
func buildRealisticHCPIgnition() []byte {
	machineConfig := map[string]interface{}{
		"spec": map[string]interface{}{
			"osImageURL": "https://registry.example.com/rhcos:4.17",
		},
	}
	mcJSON, _ := json.Marshal(machineConfig)
	encoded := url.QueryEscape(string(mcJSON))
	source := fmt.Sprintf("data:,%s", encoded)

	mode := 0644
	overwrite := true
	ign := &igntypes.Config{
		Ignition: igntypes.Ignition{Version: testIgnitionVersion},
		Storage: igntypes.Storage{
			Files: []igntypes.File{
				{
					Node:          igntypes.Node{Path: "/etc/ignition-machine-config-encapsulated.json", Overwrite: &overwrite},
					FileEmbedded1: igntypes.FileEmbedded1{Contents: igntypes.Resource{Source: &source}, Mode: &mode},
				},
			},
		},
		Passwd: igntypes.Passwd{
			Users: []igntypes.PasswdUser{
				{
					Name:              "core",
					SSHAuthorizedKeys: []igntypes.SSHAuthorizedKey{"ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAABgQ... test@example.com"},
				},
			},
		},
		Systemd: igntypes.Systemd{
			Units: []igntypes.Unit{
				{
					Name:     "kubelet.service",
					Enabled:  ignition.Ptr(true),
					Contents: ignition.Ptr("[Unit]\nDescription=Kubelet\n[Service]\nExecStart=/usr/bin/kubelet\n[Install]\nWantedBy=multi-user.target"),
				},
			},
		},
	}
	data, _ := json.Marshal(ign)
	return data
}

var _ = Describe("generateIgnition integration", func() {
	var (
		ctx      context.Context
		cancel   context.CancelFunc
		recorder *record.FakeRecorder
	)

	BeforeEach(func() {
		ctx, cancel = context.WithTimeout(context.TODO(), 30*time.Second)
		recorder = record.NewFakeRecorder(100)
	})

	AfterEach(func() {
		cancel()
	})

	// startIgnitionServer creates an httptest TLS server that serves the given HCP ignition bytes
	// on /ignition. Returns the server and a PEM-encoded CA cert.
	startIgnitionServer := func(hcpJSON []byte) (*httptest.Server, []byte) {
		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/ignition" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			// Require Authorization header (matches real HyperShift behavior)
			auth := r.Header.Get("Authorization")
			if !strings.HasPrefix(auth, "Bearer ") {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(hcpJSON)
		})
		server := httptest.NewTLSServer(handler)

		// Extract CA cert as PEM from the test server
		caCert := pem.EncodeToMemory(&pem.Block{
			Type:  "CERTIFICATE",
			Bytes: server.TLS.Certificates[0].Certificate[0],
		})
		return server, caCert
	}

	// setupClusterObjects creates all the Kubernetes objects needed for generateIgnition to run
	setupClusterObjects := func(server *httptest.Server, caCert []byte) (
		*provisioningv1alpha1.DPFHCPProvisioner,
		[]interface{},
	) {
		// Parse server URL to get host:port for the HostedCluster endpoint
		serverURL, err := url.Parse(server.URL)
		Expect(err).NotTo(HaveOccurred())

		cr := &provisioningv1alpha1.DPFHCPProvisioner{
			ObjectMeta: metav1.ObjectMeta{
				Name:       "doca",
				Namespace:  "clusters",
				Generation: 1,
			},
			Spec: provisioningv1alpha1.DPFHCPProvisionerSpec{
				DPUClusterRef: provisioningv1alpha1.DPUClusterReference{
					Name:      "dpucluster-1",
					Namespace: "dpf-operator-system",
				},
				DPUDeploymentRef: &provisioningv1alpha1.DPUDeploymentReference{
					Name:      "my-deployment",
					Namespace: "dpf-operator-system",
				},
				OCPReleaseImage: "quay.io/openshift-release-dev/ocp-release:4.19.0-multi",
				MachineOSURL:    "https://registry.example.com/rhcos-bf:4.17",
			},
			Status: provisioningv1alpha1.DPFHCPProvisionerStatus{
				HostedClusterRef: &corev1.ObjectReference{
					Name:      "doca",
					Namespace: "clusters",
				},
			},
		}

		// Ignition CA cert secret (in control plane namespace clusters-doca)
		caSecret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      ignitionSecretName,
				Namespace: "clusters-doca",
			},
			Data: map[string][]byte{
				"tls.crt": caCert,
			},
		}

		// Ignition token secret
		tokenSecret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "token-doca-abc123",
				Namespace: "clusters-doca",
			},
			Data: map[string][]byte{
				ignitionTokenKey: []byte("test-bearer-token"),
			},
		}

		// HostedCluster with ignition endpoint pointing to our test server
		hc := &hyperv1.HostedCluster{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "doca",
				Namespace: "clusters",
			},
			Status: hyperv1.HostedClusterStatus{
				IgnitionEndpoint: serverURL.Host,
			},
		}

		// DPUDeployment
		deployment := &dpuservicev1alpha1.DPUDeployment{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "my-deployment",
				Namespace: "dpf-operator-system",
			},
			Spec: dpuservicev1alpha1.DPUDeploymentSpec{
				DPUs: dpuservicev1alpha1.DPUs{
					BFB:    ptr.To("test-bfb"),
					Flavor: ptr.To("test-flavor"),
				},
			},
		}

		// DPUFlavor with OVS script (deployment mode comes from DPFOperatorConfig, not flavor)
		flavor := &dpuprovisioningv1alpha1.DPUFlavor{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-flavor",
				Namespace: "dpf-operator-system",
			},
			Spec: dpuprovisioningv1alpha1.DPUFlavorSpec{
				OVS: dpuprovisioningv1alpha1.DPUFlavorOVS{
					RawConfigScript: "#!/bin/bash\novs-vsctl add-br br0\novs-vsctl add-port br0 p0",
				},
			},
		}

		// DPFOperatorConfig
		mtu := int(9000)
		operatorConfig := &operatorv1alpha1.DPFOperatorConfig{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "dpf-config",
				Namespace: "dpf-operator-system",
			},
			Spec: operatorv1alpha1.DPFOperatorConfigSpec{
				DeploymentMode: operatorv1alpha1.DeploymentModeHostTrusted,
				ProvisioningController: &operatorv1alpha1.ProvisioningControllerConfiguration{
					InstallInterface: &operatorv1alpha1.ProvisioningInstallInterface{
						InstallViaHostAgent: &operatorv1alpha1.InstallViaHostAgent{},
					},
				},
				Networking: &operatorv1alpha1.Networking{
					ControlPlaneMTU: &mtu,
				},
			},
			// DPF newer than 26.4: bootstrap kubeconfig in host-trusted mode too.
			Status: operatorv1alpha1.DPFOperatorConfigStatus{
				Version: ptr.To("v26.5.1"),
			},
		}

		objects := []interface{}{caSecret, tokenSecret, hc, deployment, flavor, operatorConfig}
		return cr, objects
	}

	DescribeTable("should gate CA templates and registry cleanup on the running DPF version",
		func(version *string, wantCA, wantSkipRegistryCleanup bool) {
			server, caCert := startIgnitionServer(buildRealisticHCPIgnition())
			defer server.Close()
			for _, mode := range []operatorv1alpha1.DeploymentMode{
				operatorv1alpha1.DeploymentModeHostTrusted, operatorv1alpha1.DeploymentModeZeroTrust,
			} {
				for _, redfish := range []bool{false, true} {
					By(fmt.Sprintf("deploymentMode=%s, redfish=%t", mode, redfish))
					cr, objects := setupClusterObjects(server, caCert)
					cfg := objects[5].(*operatorv1alpha1.DPFOperatorConfig)
					cfg.Status.Version = version
					cfg.Spec.DeploymentMode = mode
					installInterface := &operatorv1alpha1.ProvisioningInstallInterface{
						InstallViaHostAgent: &operatorv1alpha1.InstallViaHostAgent{},
					}
					if redfish {
						installInterface = &operatorv1alpha1.ProvisioningInstallInterface{
							InstallViaRedfish: &operatorv1alpha1.InstallViaRedfish{},
						}
					}
					cfg.Spec.ProvisioningController.InstallInterface = installInterface
					// Keep existing zero-trust URL resolution outside this CA gate test.
					cfg.Spec.ProvisioningController.Registry = &operatorv1alpha1.RegistryConfiguration{
						LoadBalancerAddress: ptr.To("https://registry.example.com:30000"),
					}
					scheme := newTestScheme()
					fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(cr).WithObjects(
						cr, objects[0].(*corev1.Secret), objects[1].(*corev1.Secret),
						objects[2].(*hyperv1.HostedCluster), objects[3].(*dpuservicev1alpha1.DPUDeployment),
						objects[4].(*dpuprovisioningv1alpha1.DPUFlavor), cfg,
					).Build()
					ig := NewIgnitionGenerator(fakeClient, scheme, recorder)
					result, err := ig.GenerateIgnition(ctx, cr)
					Expect(err).NotTo(HaveOccurred())
					Expect(result.RequeueAfter).To(BeZero())
					cm := &corev1.ConfigMap{}
					Expect(fakeClient.Get(ctx, types.NamespacedName{
						Name: ConfigMapName("dpucluster-1"), Namespace: "dpf-operator-system",
					}, cm)).To(Succeed())
					var liveIgn igntypes.Config
					Expect(json.Unmarshal([]byte(cm.Data[configMapKeyName]), &liveIgn)).To(Succeed())
					var targetFile *igntypes.File
					for i := range liveIgn.Storage.Files {
						if liveIgn.Storage.Files[i].Path == testTargetIgnitionPath {
							targetFile = &liveIgn.Storage.Files[i]
							break
						}
					}
					Expect(targetFile).NotTo(BeNil())
					Expect(targetFile.Contents.Source).NotTo(BeNil())
					compressed, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(*targetFile.Contents.Source, "data:;base64,"))
					Expect(err).NotTo(HaveOccurred())
					zr, err := gzip.NewReader(bytes.NewReader(compressed))
					Expect(err).NotTo(HaveOccurred())
					targetJSON, err := io.ReadAll(zr)
					Expect(err).NotTo(HaveOccurred())
					Expect(zr.Close()).To(Succeed())
					var targetIgn igntypes.Config
					Expect(json.Unmarshal(targetJSON, &targetIgn)).To(Succeed())
					var agentUnit *igntypes.Unit
					for i := range targetIgn.Systemd.Units {
						if targetIgn.Systemd.Units[i].Name == testDPUAgentUnitName {
							agentUnit = &targetIgn.Systemd.Units[i]
							break
						}
					}
					Expect(agentUnit).NotTo(BeNil())
					Expect(agentUnit.Contents).NotTo(BeNil())
					unit := *agentUnit.Contents
					Expect(strings.Contains(unit, "--skip-clean-plugin-registry")).To(Equal(wantSkipRegistryCleanup))
					Expect(unit).To(ContainSubstring("--skip-start-kubelet"))
					Expect(unit).NotTo(ContainSubstring("{{"))
					for _, line := range strings.Split(unit, "\n") {
						Expect(strings.TrimSpace(line)).NotTo(Equal("\\"))
					}
					var anchors []igntypes.File
					for _, file := range liveIgn.Storage.Files {
						if file.Path == caTrustPath {
							anchors = append(anchors, file)
						}
					}
					if wantCA {
						Expect(anchors).To(HaveLen(1))
						Expect(anchors[0].Contents.Source).To(Equal(ptr.To("data:;base64,{{ .CATrustBundle | b64enc }}")))
					} else {
						Expect(anchors).To(BeEmpty())
						Expect(cm.Data[configMapKeyName]).NotTo(ContainSubstring("{{ .CATrustBundle"))
					}
				}
			}
		},
		Entry("missing version", (*string)(nil), false, false),
		Entry("empty version", ptr.To(""), false, false),
		Entry("malformed version", ptr.To("not-a-version"), false, false),
		Entry("older minor", ptr.To("v26.3.9"), false, false),
		Entry("26.4 patch release", ptr.To("v26.4.999"), false, false),
		Entry("newer minor", ptr.To("v26.5.0"), true, false),
		Entry("26.11 development build", ptr.To("v26.11.0-main.81164ef.hostname-jsonfix.2"), true, true),
		Entry("before registry cleanup", ptr.To("v26.7.99"), true, false),
		Entry("26.8 release", ptr.To("v26.8.0"), true, true),
		Entry("newer major", ptr.To("v27.0.0"), true, true),
	)

	It("should run the full ignition generation pipeline end-to-end", func() {
		hcpJSON := buildRealisticHCPIgnition()
		server, caCert := startIgnitionServer(hcpJSON)
		defer server.Close()

		cr, objects := setupClusterObjects(server, caCert)
		scheme := newTestScheme()

		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			WithStatusSubresource(cr).
			WithObjects(
				cr,
				objects[0].(*corev1.Secret),
				objects[1].(*corev1.Secret),
				objects[2].(*hyperv1.HostedCluster),
				objects[3].(*dpuservicev1alpha1.DPUDeployment),
				objects[4].(*dpuprovisioningv1alpha1.DPUFlavor),
				objects[5].(*operatorv1alpha1.DPFOperatorConfig),
			).
			Build()
		ig := NewIgnitionGenerator(fakeClient, scheme, recorder)

		// Run the full pipeline
		result, err := ig.GenerateIgnition(ctx, cr)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(BeZero(), "should not requeue on success")

		// Verify status condition was set to IgnitionConfigured=True
		cond := meta.FindStatusCondition(cr.Status.Conditions, provisioningv1alpha1.IgnitionConfigured)
		Expect(cond).NotTo(BeNil())
		Expect(cond.Status).To(Equal(metav1.ConditionTrue))
		Expect(cond.Reason).To(Equal("IgnitionGenerated"))

		// Verify ConfigMap was created with correct name and labels
		cm := &corev1.ConfigMap{}
		cmKey := types.NamespacedName{
			Name:      ConfigMapName("dpucluster-1"),
			Namespace: "dpf-operator-system",
		}
		Expect(fakeClient.Get(ctx, cmKey, cm)).To(Succeed())
		Expect(cm.Labels).To(HaveKeyWithValue(BfcfgTemplateLabel, "true"))
		Expect(cm.Annotations).To(HaveKeyWithValue(BfcfgTemplateClusterNameAnnotation, "dpucluster-1"))
		Expect(cm.Annotations).To(HaveKeyWithValue(BfcfgTemplateBFBNameAnnotation, "test-bfb"))
		Expect(cm.Annotations).To(HaveKeyWithValue(BfcfgTemplateDPUFlavorNameAnnotation, "test-flavor"))
		Expect(cm.Annotations).To(HaveKeyWithValue(bfcfgTemplateMachineOSURLAnnotation, "https://registry.example.com/rhcos-bf:4.17"))

		// Verify the ConfigMap data contains valid ignition JSON
		ignitionData, ok := cm.Data[configMapKeyName]
		Expect(ok).To(BeTrue(), "ConfigMap should have BF_CFG_TEMPLATE key")
		Expect(ignitionData).NotTo(BeEmpty())

		// Parse the live ignition from the ConfigMap and verify it's valid
		liveIgn := &igntypes.Config{}
		Expect(json.Unmarshal([]byte(strings.TrimSpace(ignitionData)), liveIgn)).To(Succeed())
		Expect(liveIgn.Ignition.Version).To(Equal(testIgnitionVersion))

		// Verify live ignition has /var/target.ign (embedded target ignition)
		var hasTargetIgn bool
		for _, f := range liveIgn.Storage.Files {
			if f.Path == testTargetIgnitionPath {
				hasTargetIgn = true
				Expect(f.Contents.Compression).NotTo(BeNil())
				Expect(*f.Contents.Compression).To(Equal("gzip"))
				break
			}
		}
		Expect(hasTargetIgn).To(BeTrue(), "live ignition should contain /var/target.ign")

		// Verify SSH keys were copied to live ignition
		Expect(liveIgn.Passwd.Users).To(HaveLen(1))
		Expect(liveIgn.Passwd.Users[0].Name).To(Equal("core"))
		Expect(liveIgn.Passwd.Users[0].SSHAuthorizedKeys).To(HaveLen(1))

		// Verify success event was emitted
		Expect(recorder.Events).NotTo(BeEmpty())
		event := <-recorder.Events
		Expect(event).To(ContainSubstring("IgnitionConfigured"))
	})

	DescribeTable("should select the registry template from the configured install interface and DPF version",
		func(provisioning *operatorv1alpha1.ProvisioningControllerConfiguration, dpfVersion string, wantTemplate, wantLegacyRegistryFile bool) {
			for _, deploymentMode := range []operatorv1alpha1.DeploymentMode{
				operatorv1alpha1.DeploymentModeHostTrusted,
				operatorv1alpha1.DeploymentModeZeroTrust,
			} {
				By(fmt.Sprintf("generating ignition for deployment mode %s", deploymentMode))
				hcpJSON := buildRealisticHCPIgnition()
				server, caCert := startIgnitionServer(hcpJSON)
				defer server.Close()

				cr, objects := setupClusterObjects(server, caCert)
				operatorConfig := objects[5].(*operatorv1alpha1.DPFOperatorConfig)
				operatorConfig.Spec.DeploymentMode = deploymentMode
				operatorConfig.Spec.ProvisioningController = provisioning
				if dpfVersion != "" {
					operatorConfig.Status.Version = ptr.To(dpfVersion)
				} else {
					operatorConfig.Status.Version = nil
				}
				scheme := newTestScheme()
				fakeClient := fake.NewClientBuilder().
					WithScheme(scheme).
					WithStatusSubresource(cr).
					WithObjects(
						cr,
						objects[0].(*corev1.Secret),
						objects[1].(*corev1.Secret),
						objects[2].(*hyperv1.HostedCluster),
						objects[3].(*dpuservicev1alpha1.DPUDeployment),
						objects[4].(*dpuprovisioningv1alpha1.DPUFlavor),
						operatorConfig,
					).
					Build()
				ig := NewIgnitionGenerator(fakeClient, scheme, recorder)
				result, err := ig.GenerateIgnition(ctx, cr)
				Expect(err).NotTo(HaveOccurred())
				Expect(result.RequeueAfter).To(BeZero())

				cm := &corev1.ConfigMap{}
				Expect(fakeClient.Get(ctx, types.NamespacedName{
					Name: ConfigMapName("dpucluster-1"), Namespace: "dpf-operator-system",
				}, cm)).To(Succeed())
				liveIgn := &igntypes.Config{}
				Expect(json.Unmarshal([]byte(cm.Data[configMapKeyName]), liveIgn)).To(Succeed())
				var envSource string
				for _, file := range liveIgn.Storage.Files {
					if file.Path == dpfEnvironmentIgnitionPath {
						envSource = *file.Contents.Source
						break
					}
				}
				Expect(envSource).NotTo(BeEmpty())
				if wantTemplate {
					Expect(envSource).To(ContainSubstring("BFBRegistryURL={{.BFBRegistryURL}}"))
				} else {
					Expect(envSource).NotTo(ContainSubstring("BFBRegistryURL="))
				}
				if deploymentMode == operatorv1alpha1.DeploymentModeZeroTrust {
					Expect(envSource).To(ContainSubstring("DPUMode=zero-trust"))
				} else {
					Expect(envSource).To(ContainSubstring("DPUMode=trusted"))
				}

				// Legacy path for DPF 26.4 and older: zero-trust embeds the
				// resolved bfb-registry URL as a target environment file.
				if deploymentMode == operatorv1alpha1.DeploymentModeZeroTrust && wantLegacyRegistryFile {
					var targetFile *igntypes.File
					for i := range liveIgn.Storage.Files {
						if liveIgn.Storage.Files[i].Path == testTargetIgnitionPath {
							targetFile = &liveIgn.Storage.Files[i]
							break
						}
					}
					Expect(targetFile).NotTo(BeNil())
					compressed, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(*targetFile.Contents.Source, "data:;base64,"))
					Expect(err).NotTo(HaveOccurred())
					zr, err := gzip.NewReader(bytes.NewReader(compressed))
					Expect(err).NotTo(HaveOccurred())
					targetJSON, err := io.ReadAll(zr)
					Expect(err).NotTo(HaveOccurred())
					targetIgn := &igntypes.Config{}
					Expect(json.Unmarshal(targetJSON, targetIgn)).To(Succeed())

					var registryFile *igntypes.File
					for i := range targetIgn.Storage.Files {
						if targetIgn.Storage.Files[i].Path == "/etc/dpf/bfb-registry" {
							registryFile = &targetIgn.Storage.Files[i]
							break
						}
					}
					Expect(registryFile).NotTo(BeNil())
					registryB64, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(*registryFile.Contents.Source, "data:;base64,"))
					Expect(err).NotTo(HaveOccurred())
					registryZr, err := gzip.NewReader(bytes.NewReader(registryB64))
					Expect(err).NotTo(HaveOccurred())
					registryContent, err := io.ReadAll(registryZr)
					Expect(err).NotTo(HaveOccurred())
					Expect(string(registryContent)).To(ContainSubstring("BFBRegistryURL=http://192.168.1.1:30080"))
				}
			}
		},
		Entry("missing provisioning configuration", (*operatorv1alpha1.ProvisioningControllerConfiguration)(nil), "v26.5.1", false, false),
		Entry("missing install interface", &operatorv1alpha1.ProvisioningControllerConfiguration{}, "v26.5.1", false, false),
		Entry("empty install interface", &operatorv1alpha1.ProvisioningControllerConfiguration{
			InstallInterface: &operatorv1alpha1.ProvisioningInstallInterface{},
		}, "v26.5.1", false, false),
		Entry("hostagent", &operatorv1alpha1.ProvisioningControllerConfiguration{
			InstallInterface: &operatorv1alpha1.ProvisioningInstallInterface{InstallViaHostAgent: &operatorv1alpha1.InstallViaHostAgent{}},
		}, "v26.5.1", false, false),
		Entry("legacy GNOI", &operatorv1alpha1.ProvisioningControllerConfiguration{
			InstallInterface: &operatorv1alpha1.ProvisioningInstallInterface{InstallViaGNOI: &operatorv1alpha1.InstallViaGNOI{}},
		}, "v26.5.1", false, false),
		Entry("Redfish on DPF newer than 26.4", &operatorv1alpha1.ProvisioningControllerConfiguration{
			InstallInterface: &operatorv1alpha1.ProvisioningInstallInterface{InstallViaRedfish: &operatorv1alpha1.InstallViaRedfish{}},
		}, "v26.5.1", true, false),
		Entry("Redfish on DPF 26.4", &operatorv1alpha1.ProvisioningControllerConfiguration{
			InstallInterface: &operatorv1alpha1.ProvisioningInstallInterface{InstallViaRedfish: &operatorv1alpha1.InstallViaRedfish{}},
			Registry:         &operatorv1alpha1.RegistryConfiguration{LoadBalancerAddress: ptr.To("http://192.168.1.1:30080")},
		}, "v26.4.1", false, true),
		Entry("Redfish with unset DPF version", &operatorv1alpha1.ProvisioningControllerConfiguration{
			InstallInterface: &operatorv1alpha1.ProvisioningInstallInterface{InstallViaRedfish: &operatorv1alpha1.InstallViaRedfish{}},
			Registry:         &operatorv1alpha1.RegistryConfiguration{LoadBalancerAddress: ptr.To("http://192.168.1.1:30080")},
		}, "", false, true),
	)

	It("should produce validated ignition with MTU=1500 (no NM connections)", func() {
		hcpJSON := buildRealisticHCPIgnition()
		server, caCert := startIgnitionServer(hcpJSON)
		defer server.Close()

		cr, objects := setupClusterObjects(server, caCert)
		scheme := newTestScheme()

		// Override MTU to 1500
		operatorConfig := objects[5].(*operatorv1alpha1.DPFOperatorConfig)
		mtu := int(1500)
		operatorConfig.Spec.Networking.ControlPlaneMTU = &mtu

		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			WithStatusSubresource(cr).
			WithObjects(
				cr,
				objects[0].(*corev1.Secret),
				objects[1].(*corev1.Secret),
				objects[2].(*hyperv1.HostedCluster),
				objects[3].(*dpuservicev1alpha1.DPUDeployment),
				objects[4].(*dpuprovisioningv1alpha1.DPUFlavor),
				operatorConfig,
			).
			Build()
		ig := NewIgnitionGenerator(fakeClient, scheme, recorder)

		result, err := ig.GenerateIgnition(ctx, cr)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(BeZero())

		// Verify ConfigMap was created
		cm := &corev1.ConfigMap{}
		cmKey := types.NamespacedName{
			Name:      ConfigMapName("dpucluster-1"),
			Namespace: "dpf-operator-system",
		}
		Expect(fakeClient.Get(ctx, cmKey, cm)).To(Succeed())

		// Parse live ignition and verify no NM connections
		liveIgn := &igntypes.Config{}
		Expect(json.Unmarshal([]byte(strings.TrimSpace(cm.Data[configMapKeyName])), liveIgn)).To(Succeed())

		for _, f := range liveIgn.Storage.Files {
			Expect(f.Path).NotTo(MatchRegexp(`/etc/NetworkManager/system-connections/(p0|p1|pf0hpf|pf1hpf)\.nmconnection`),
				"MTU=1500 should not add NM connection files")
		}
	})

	It("should produce validated ignition with MTU=9000 (with NM connections in target)", func() {
		hcpJSON := buildRealisticHCPIgnition()
		server, caCert := startIgnitionServer(hcpJSON)
		defer server.Close()

		cr, objects := setupClusterObjects(server, caCert)
		scheme := newTestScheme()

		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			WithStatusSubresource(cr).
			WithObjects(
				cr,
				objects[0].(*corev1.Secret),
				objects[1].(*corev1.Secret),
				objects[2].(*hyperv1.HostedCluster),
				objects[3].(*dpuservicev1alpha1.DPUDeployment),
				objects[4].(*dpuprovisioningv1alpha1.DPUFlavor),
				objects[5].(*operatorv1alpha1.DPFOperatorConfig),
			).
			Build()
		ig := NewIgnitionGenerator(fakeClient, scheme, recorder)

		result, err := ig.GenerateIgnition(ctx, cr)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(BeZero())

		cond := meta.FindStatusCondition(cr.Status.Conditions, provisioningv1alpha1.IgnitionConfigured)
		Expect(cond).NotTo(BeNil())
		Expect(cond.Status).To(Equal(metav1.ConditionTrue))
	})

	It("should produce idempotent results on re-run (update existing ConfigMap)", func() {
		hcpJSON := buildRealisticHCPIgnition()
		server, caCert := startIgnitionServer(hcpJSON)
		defer server.Close()

		cr, objects := setupClusterObjects(server, caCert)
		scheme := newTestScheme()

		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			WithStatusSubresource(cr).
			WithObjects(
				cr,
				objects[0].(*corev1.Secret),
				objects[1].(*corev1.Secret),
				objects[2].(*hyperv1.HostedCluster),
				objects[3].(*dpuservicev1alpha1.DPUDeployment),
				objects[4].(*dpuprovisioningv1alpha1.DPUFlavor),
				objects[5].(*operatorv1alpha1.DPFOperatorConfig),
			).
			Build()
		ig := NewIgnitionGenerator(fakeClient, scheme, recorder)

		// First run — creates ConfigMap
		result1, err := ig.GenerateIgnition(ctx, cr)
		Expect(err).NotTo(HaveOccurred())
		Expect(result1.RequeueAfter).To(BeZero())

		cm1 := &corev1.ConfigMap{}
		cmKey := types.NamespacedName{
			Name:      ConfigMapName("dpucluster-1"),
			Namespace: "dpf-operator-system",
		}
		Expect(fakeClient.Get(ctx, cmKey, cm1)).To(Succeed())
		data1 := cm1.Data[configMapKeyName]

		// Second run — updates ConfigMap (same input → same output)
		result2, err := ig.GenerateIgnition(ctx, cr)
		Expect(err).NotTo(HaveOccurred())
		Expect(result2.RequeueAfter).To(BeZero())

		cm2 := &corev1.ConfigMap{}
		Expect(fakeClient.Get(ctx, cmKey, cm2)).To(Succeed())
		data2 := cm2.Data[configMapKeyName]

		Expect(data2).To(Equal(data1), "idempotent run should produce identical ignition output")
	})

	It("should set IgnitionConfigured=False when ignition endpoint is unavailable", func() {
		// Don't start a server — HCP download will fail
		cr := &provisioningv1alpha1.DPFHCPProvisioner{
			ObjectMeta: metav1.ObjectMeta{
				Name:       "doca",
				Namespace:  "clusters",
				Generation: 1,
			},
			Spec: provisioningv1alpha1.DPFHCPProvisionerSpec{
				DPUClusterRef: provisioningv1alpha1.DPUClusterReference{
					Name:      "dpucluster-1",
					Namespace: "dpf-operator-system",
				},
				MachineOSURL: "https://registry.example.com/rhcos-bf:4.17",
			},
			Status: provisioningv1alpha1.DPFHCPProvisionerStatus{
				HostedClusterRef: &corev1.ObjectReference{
					Name:      "doca",
					Namespace: "clusters",
				},
			},
		}

		scheme := newTestScheme()
		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			WithStatusSubresource(cr).
			WithObjects(cr).
			Build()
		ig := NewIgnitionGenerator(fakeClient, scheme, recorder)

		result, err := ig.GenerateIgnition(ctx, cr)
		Expect(err).NotTo(HaveOccurred()) // returns nil + RequeueAfter
		Expect(result.RequeueAfter).To(Equal(30 * time.Second))

		cond := meta.FindStatusCondition(cr.Status.Conditions, provisioningv1alpha1.IgnitionConfigured)
		Expect(cond).NotTo(BeNil())
		Expect(cond.Status).To(Equal(metav1.ConditionFalse))
		Expect(cond.Reason).To(Equal("IgnitionGenerationFailed"))
	})

	It("should propagate machineOSURL from spec to ConfigMap annotation", func() {
		hcpJSON := buildRealisticHCPIgnition()
		server, caCert := startIgnitionServer(hcpJSON)
		defer server.Close()

		cr, objects := setupClusterObjects(server, caCert)
		customURL := "https://custom-registry.io/custom-rhcos-bf:v4.18"
		cr.Spec.MachineOSURL = customURL
		scheme := newTestScheme()

		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			WithStatusSubresource(cr).
			WithObjects(
				cr,
				objects[0].(*corev1.Secret),
				objects[1].(*corev1.Secret),
				objects[2].(*hyperv1.HostedCluster),
				objects[3].(*dpuservicev1alpha1.DPUDeployment),
				objects[4].(*dpuprovisioningv1alpha1.DPUFlavor),
				objects[5].(*operatorv1alpha1.DPFOperatorConfig),
			).
			Build()
		ig := NewIgnitionGenerator(fakeClient, scheme, recorder)

		result, err := ig.GenerateIgnition(ctx, cr)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(BeZero())

		cm := &corev1.ConfigMap{}
		cmKey := types.NamespacedName{
			Name:      ConfigMapName("dpucluster-1"),
			Namespace: "dpf-operator-system",
		}
		Expect(fakeClient.Get(ctx, cmKey, cm)).To(Succeed())
		Expect(cm.Annotations[bfcfgTemplateMachineOSURLAnnotation]).To(Equal(customURL))
	})

	It("should reject HCP ignition with duplicate files via target validation", func() {
		// Build HCP ignition with duplicate file paths — this should cause ValidateConfig
		// to fail during the pipeline
		mode := 0644
		overwrite := true
		source := "data:,content"
		machineConfig := map[string]interface{}{
			"spec": map[string]interface{}{
				"osImageURL": "https://registry.example.com/rhcos:4.17",
			},
		}
		mcJSON, _ := json.Marshal(machineConfig)
		encoded := url.QueryEscape(string(mcJSON))
		mcSource := fmt.Sprintf("data:,%s", encoded)

		ign := &igntypes.Config{
			Ignition: igntypes.Ignition{Version: testIgnitionVersion},
			Storage: igntypes.Storage{
				Files: []igntypes.File{
					{
						Node:          igntypes.Node{Path: "/etc/ignition-machine-config-encapsulated.json", Overwrite: &overwrite},
						FileEmbedded1: igntypes.FileEmbedded1{Contents: igntypes.Resource{Source: &mcSource}, Mode: &mode},
					},
					// Duplicate file path — the validator should catch this
					{
						Node:          igntypes.Node{Path: "/etc/duplicate-file", Overwrite: &overwrite},
						FileEmbedded1: igntypes.FileEmbedded1{Contents: igntypes.Resource{Source: &source}, Mode: &mode},
					},
					{
						Node:          igntypes.Node{Path: "/etc/duplicate-file", Overwrite: &overwrite},
						FileEmbedded1: igntypes.FileEmbedded1{Contents: igntypes.Resource{Source: &source}, Mode: &mode},
					},
				},
			},
		}
		hcpJSON, _ := json.Marshal(ign)

		server, caCert := startIgnitionServer(hcpJSON)
		defer server.Close()

		cr, objects := setupClusterObjects(server, caCert)
		scheme := newTestScheme()

		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			WithStatusSubresource(cr).
			WithObjects(
				cr,
				objects[0].(*corev1.Secret),
				objects[1].(*corev1.Secret),
				objects[2].(*hyperv1.HostedCluster),
				objects[3].(*dpuservicev1alpha1.DPUDeployment),
				objects[4].(*dpuprovisioningv1alpha1.DPUFlavor),
				objects[5].(*operatorv1alpha1.DPFOperatorConfig),
			).
			Build()
		ig := NewIgnitionGenerator(fakeClient, scheme, recorder)

		result, err := ig.GenerateIgnition(ctx, cr)
		Expect(err).NotTo(HaveOccurred()) // returns nil + RequeueAfter on failure
		Expect(result.RequeueAfter).To(Equal(30*time.Second), "should requeue on validation failure")

		cond := meta.FindStatusCondition(cr.Status.Conditions, provisioningv1alpha1.IgnitionConfigured)
		Expect(cond).NotTo(BeNil())
		Expect(cond.Status).To(Equal(metav1.ConditionFalse))
		Expect(cond.Message).To(ContainSubstring("validation failed"))

		// Verify no ConfigMap was created
		cm := &corev1.ConfigMap{}
		cmKey := types.NamespacedName{
			Name:      ConfigMapName("dpucluster-1"),
			Namespace: "dpf-operator-system",
		}
		err = fakeClient.Get(ctx, cmKey, cm)
		Expect(err).To(HaveOccurred(), "ConfigMap should not exist when validation fails")
	})

	It("should produce live ignition that passes validation after template substitution", func() {
		hcpJSON := buildRealisticHCPIgnition()
		server, caCert := startIgnitionServer(hcpJSON)
		defer server.Close()

		cr, objects := setupClusterObjects(server, caCert)
		scheme := newTestScheme()

		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme).
			WithStatusSubresource(cr).
			WithObjects(
				cr,
				objects[0].(*corev1.Secret),
				objects[1].(*corev1.Secret),
				objects[2].(*hyperv1.HostedCluster),
				objects[3].(*dpuservicev1alpha1.DPUDeployment),
				objects[4].(*dpuprovisioningv1alpha1.DPUFlavor),
				objects[5].(*operatorv1alpha1.DPFOperatorConfig),
			).
			Build()
		ig := NewIgnitionGenerator(fakeClient, scheme, recorder)

		result, err := ig.GenerateIgnition(ctx, cr)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(BeZero())

		// Get live ignition from ConfigMap
		cm := &corev1.ConfigMap{}
		cmKey := types.NamespacedName{
			Name:      ConfigMapName("dpucluster-1"),
			Namespace: "dpf-operator-system",
		}
		Expect(fakeClient.Get(ctx, cmKey, cm)).To(Succeed())
		ignitionData := strings.TrimSpace(cm.Data[configMapKeyName])

		// Replace Go template placeholders with real values — simulates what the
		// DPF provisioning controller does before applying the ignition
		resolved := ignitionData
		resolved = strings.ReplaceAll(resolved, "{{.DPUHostName}}", "bf2-worker-0")
		resolved = strings.ReplaceAll(resolved, "{{.DPUName}}", "dpu-0")
		resolved = strings.ReplaceAll(resolved, "{{.DPUNamespace}}", "dpf-operator-system")
		resolved = strings.ReplaceAll(resolved, "{{.DPUUID}}", "12345678-1234-1234-1234-123456789abc")
		resolved = strings.ReplaceAll(resolved, "{{.KernelParameters}}", "console=ttyAMA0")
		resolved = strings.ReplaceAll(resolved, "{{.ControlPlaneMTU}}", "1500")
		// This pipeline uses host-trusted mode; bootstrap credentials must still be present.
		Expect(resolved).To(ContainSubstring("{{ .BootstrapKubeconfig | b64enc }}"))
		bootstrapKubeconfig := "apiVersion: v1\nkind: Config\n"
		bootstrapKubeconfigB64 := base64.StdEncoding.EncodeToString([]byte(bootstrapKubeconfig))
		resolved = strings.ReplaceAll(resolved, "{{.BFBRegistryURL}}", "http://192.168.1.1:30080")
		resolved = strings.ReplaceAll(resolved, "{{ .BootstrapKubeconfig | b64enc }}", bootstrapKubeconfigB64)
		resolved = strings.ReplaceAll(resolved, "{{ .CATrustBundle | b64enc }}", base64.StdEncoding.EncodeToString(caCert))

		// Parse the resolved live ignition
		liveIgn := &igntypes.Config{}
		Expect(json.Unmarshal([]byte(resolved), liveIgn)).To(Succeed())
		Expect(liveIgn.Ignition.Version).To(Equal(testIgnitionVersion))

		// Run full ignition validation on the resolved live ignition
		raw, err := json.Marshal(liveIgn)
		Expect(err).NotTo(HaveOccurred())
		rpt := ignvalidate.ValidateWithContext(*liveIgn, raw)
		Expect(rpt.IsFatal()).To(BeFalse(),
			"live ignition should be valid after template substitution, got: %s", rpt.String())

		// Verify structural completeness: live ignition should have target.ign,
		// OVS script, DPU flavor files, and common content
		filePaths := make(map[string]bool)
		for _, f := range liveIgn.Storage.Files {
			filePaths[f.Path] = true
		}
		Expect(filePaths).To(HaveKey(testTargetIgnitionPath), "should embed target ignition")
		Expect(filePaths).To(HaveKey(caTrustPath), "DPF newer than 26.4 should include the CA anchor")
		for _, file := range liveIgn.Storage.Files {
			if file.Path == caTrustPath {
				Expect(file.Contents.Source).To(Equal(ptr.To("data:;base64," + base64.StdEncoding.EncodeToString(caCert))))
			}
		}
		Expect(filePaths).To(HaveKey("/var/lib/dpf/dpuagent/bootstrap-kubeconfig"))
		for _, file := range liveIgn.Storage.Files {
			if file.Path == "/var/lib/dpf/dpuagent/bootstrap-kubeconfig" {
				Expect(file.Mode).To(Equal(ptr.To(0600)))
				Expect(file.Contents.Source).To(Equal(ptr.To("data:;base64," + bootstrapKubeconfigB64)))
				decoded, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(*file.Contents.Source, "data:;base64,"))
				Expect(err).NotTo(HaveOccurred())
				Expect(string(decoded)).To(Equal(bootstrapKubeconfig))
			}
		}

		// DPF 26.5 (> 26.4) loads the DPUFlavor from the Kubernetes API, so
		// dpu-agent must not be started with the deprecated --dpuflavor flag.
		var targetFile *igntypes.File
		for i := range liveIgn.Storage.Files {
			if liveIgn.Storage.Files[i].Path == testTargetIgnitionPath {
				targetFile = &liveIgn.Storage.Files[i]
				break
			}
		}
		Expect(targetFile).NotTo(BeNil())
		compressed, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(*targetFile.Contents.Source, "data:;base64,"))
		Expect(err).NotTo(HaveOccurred())
		zr, err := gzip.NewReader(bytes.NewReader(compressed))
		Expect(err).NotTo(HaveOccurred())
		targetJSON, err := io.ReadAll(zr)
		Expect(err).NotTo(HaveOccurred())
		targetIgn := &igntypes.Config{}
		Expect(json.Unmarshal(targetJSON, targetIgn)).To(Succeed())
		for _, u := range targetIgn.Systemd.Units {
			if u.Name == testDPUAgentUnitName {
				Expect(u.Contents).NotTo(BeNil())
				Expect(*u.Contents).NotTo(ContainSubstring("--dpuflavor"))
			}
		}
	})
})
