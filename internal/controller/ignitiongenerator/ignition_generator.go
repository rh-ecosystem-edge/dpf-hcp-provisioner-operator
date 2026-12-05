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
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	igntypes "github.com/coreos/ignition/v2/config/v3_4/types"
	"github.com/google/go-containerregistry/pkg/name"
	dpuservicev1alpha1 "github.com/nvidia/doca-platform/api/dpuservice/v1alpha1"
	operatorv1alpha1 "github.com/nvidia/doca-platform/api/operator/v1alpha1"
	dpuprovisioningv1alpha1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	hyperv1 "github.com/openshift/hypershift/api/hypershift/v1beta1"
	provisioningv1alpha1 "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/api/v1alpha1"
	operatorcommon "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/common"
	bfocplookup "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/controller/bfocplookup"
	hostedclustermanager "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/controller/hostedcluster"
	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/ignition"
	igncontent "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/ignition/content"
	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/ignition/resources/common"
	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/ignition/resources/live"
	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/internal/ignition/resources/target"
)

const (
	httpClientTimeout                      = 30 * time.Second
	ignitionSecretName                     = "ignition-server-ca-cert"
	ignitionTokenPrefix                    = "token-"
	ignitionTokenKey                       = "token"
	tokenPullSecretHashKey                 = "pull-secret-hash"
	nodePoolCurrentConfigVersionAnnotation = "hypershift.openshift.io/nodePoolCurrentConfigVersion"
	ignitionSyncRequeueAfter               = 10 * time.Second
	configMapKeyName                       = "BF_CFG_TEMPLATE"
	configMapNamePrefix                    = "bfcfg"
	ignitionVersion                        = "3.4.0"

	// DPF provisioning label and annotation constants.
	// Copied from github.com/nvidia/doca-platform/internal/provisioning/controllers/util
	// (cannot be imported because it is internal)
	dpuProvisioningPrefix = "provisioning.dpu.nvidia.com/"
	// BfcfgTemplateLabel is the label on a bf.cfg template ConfigMap.
	BfcfgTemplateLabel = dpuProvisioningPrefix + "bfcfg-template"
	// BfcfgTemplateClusterNameAnnotation is the annotation specifying the target DPUCluster name.
	BfcfgTemplateClusterNameAnnotation = dpuProvisioningPrefix + "bfcfg-template-cluster-name"
	// BfcfgTemplateClusterNamespaceAnnotation is the annotation specifying the target DPUCluster namespace.
	BfcfgTemplateClusterNamespaceAnnotation = dpuProvisioningPrefix + "bfcfg-template-cluster-namespace"

	// BfcfgTemplateBFBNameAnnotation is the annotation specifying the target BFB name.
	BfcfgTemplateBFBNameAnnotation = dpuProvisioningPrefix + "bfcfg-template-bfb-name"
	// BfcfgTemplateBFBNamespaceAnnotation is the annotation specifying the target BFB namespace.
	BfcfgTemplateBFBNamespaceAnnotation = dpuProvisioningPrefix + "bfcfg-template-bfb-namespace"
	// BfcfgTemplateDPUFlavorNameAnnotation is the annotation specifying the target DPUFlavor name.
	BfcfgTemplateDPUFlavorNameAnnotation = dpuProvisioningPrefix + "bfcfg-template-dpuflavor-name"
	// BfcfgTemplateDPUFlavorNamespaceAnnotation is the annotation specifying the target DPUFlavor namespace.
	BfcfgTemplateDPUFlavorNamespaceAnnotation = dpuProvisioningPrefix + "bfcfg-template-dpuflavor-namespace"
	// bfcfgTemplateMachineOSURLAnnotation is the annotation specifying the machine OS image URL used in the ignition.
	bfcfgTemplateMachineOSURLAnnotation = operatorcommon.AnnotationPrefix + "bfcfg-template-machine-os-url"
)

var errIgnitionSyncPending = errors.New("HyperShift ignition credential sync is pending")

// hashPullSecret matches HyperShift's support/util.HashSimple for []byte inputs.
// HashSimple formats its input with %v before hashing, so preserve that exact
// representation when comparing against the pull-secret hash in token secrets.
func hashPullSecret(data []byte) string {
	hash := fnv.New32a()
	_, _ = fmt.Fprintf(hash, "%v", data)
	return fmt.Sprintf("%08x", hash.Sum32())
}

// ConfigMapName returns the expected ignition ConfigMap name for a given DPUCluster.
func ConfigMapName(dpuClusterName string) string {
	return fmt.Sprintf("%s-%s.cfg", configMapNamePrefix, dpuClusterName)
}

// BfcfgTemplateOCPReleaseImageAnnotation is the annotation specifying the OCP release image used for this ignition.
const BfcfgTemplateOCPReleaseImageAnnotation = operatorcommon.AnnotationPrefix + "bfcfg-template-ocp-release-image"

// IgnitionGenerator handles ignition configuration generation for DPF provisioning
type IgnitionGenerator struct {
	Client   client.Client
	Scheme   *runtime.Scheme
	Recorder record.EventRecorder
	// DigestResolver resolves tag-based image references to their digest.
	// Defaults to bfocplookup.RemoteImageChecker; overridable for tests.
	DigestResolver bfocplookup.DigestResolver
}

// NewIgnitionGenerator creates a new IgnitionGenerator
func NewIgnitionGenerator(c client.Client, s *runtime.Scheme, recorder record.EventRecorder) *IgnitionGenerator {
	return &IgnitionGenerator{
		Client:         c,
		Scheme:         s,
		Recorder:       recorder,
		DigestResolver: &bfocplookup.RemoteImageChecker{},
	}
}

// GenerateIgnition performs the complete ignition generation workflow
func (ig *IgnitionGenerator) GenerateIgnition(ctx context.Context, cr *provisioningv1alpha1.DPFHCPProvisioner) (ctrl.Result, error) {
	log := logf.FromContext(ctx).WithValues("feature", "ignition-generation")

	// Execute ignition generation workflow
	if err := ig.generateIgnition(ctx, cr); err != nil {
		if errors.Is(err, errIgnitionSyncPending) {
			log.Info("Waiting for HyperShift to sync the current ignition configuration", "reason", err)
			meta.SetStatusCondition(&cr.Status.Conditions, metav1.Condition{
				Type:               provisioningv1alpha1.IgnitionConfigured,
				Status:             metav1.ConditionFalse,
				Reason:             provisioningv1alpha1.ReasonIgnitionCredentialSyncPending,
				Message:            err.Error(),
				ObservedGeneration: cr.Generation,
			})
			meta.SetStatusCondition(&cr.Status.Conditions, metav1.Condition{
				Type:               provisioningv1alpha1.Ready,
				Status:             metav1.ConditionFalse,
				Reason:             "IgnitionNotConfigured",
				Message:            "Waiting for HyperShift to sync the current ignition configuration",
				ObservedGeneration: cr.Generation,
			})
			if updateErr := ig.Client.Status().Update(ctx, cr); updateErr != nil {
				return ctrl.Result{}, fmt.Errorf("failed to update status while waiting for ignition sync: %w", updateErr)
			}
			return ctrl.Result{RequeueAfter: ignitionSyncRequeueAfter}, nil
		}

		log.Error(err, "Ignition generation failed")

		// Set error condition and persist immediately — this is an early-return error path
		meta.SetStatusCondition(&cr.Status.Conditions, metav1.Condition{
			Type:               provisioningv1alpha1.IgnitionConfigured,
			Status:             metav1.ConditionFalse,
			Reason:             provisioningv1alpha1.ReasonIgnitionGenerationFailed,
			Message:            fmt.Sprintf("Failed to generate ignition: %v", err),
			ObservedGeneration: cr.Generation,
		})
		if updateErr := ig.Client.Status().Update(ctx, cr); updateErr != nil {
			return ctrl.Result{}, fmt.Errorf("failed to update status after ignition error: %w", updateErr)
		}

		ig.Recorder.Event(cr, corev1.EventTypeWarning, "IgnitionGenerationFailed", err.Error())
		// Use RequeueAfter instead of returning error to avoid tight retry loop
		// (returning error + status update watch would both trigger immediate reconciles)
		return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
	}

	// Success - extract version for status message
	cmName := ConfigMapName(cr.Spec.DPUClusterRef.Name)

	meta.SetStatusCondition(&cr.Status.Conditions, metav1.Condition{
		Type:               provisioningv1alpha1.IgnitionConfigured,
		Status:             metav1.ConditionTrue,
		Reason:             provisioningv1alpha1.ReasonIgnitionGenerated,
		Message:            fmt.Sprintf("Ignition ConfigMap %s created successfully", cmName),
		ObservedGeneration: cr.Generation,
	})

	// Persist status changes
	if err := ig.Client.Status().Update(ctx, cr); err != nil {
		log.Error(err, "Failed to update status after successful ignition generation")
		return ctrl.Result{}, err
	}

	ig.Recorder.Event(cr, corev1.EventTypeNormal, "IgnitionConfigured",
		fmt.Sprintf("Ignition ConfigMap %s configured successfully", cmName))

	log.Info("Ignition generation completed successfully")
	return ctrl.Result{}, nil
}

// generateIgnition executes the complete ignition generation workflow
func (ig *IgnitionGenerator) generateIgnition(ctx context.Context, cr *provisioningv1alpha1.DPFHCPProvisioner) error {
	log := logf.FromContext(ctx)

	// Download HCP ignition
	log.V(1).Info("Downloading HCP ignition")
	hcpIgnitionBytes, err := ig.downloadHCPIgnition(ctx, cr)
	if err != nil {
		return fmt.Errorf("failed to download HCP ignition: %w", err)
	}

	dpfOperatorConfig, err := operatorcommon.GetSingletonDPFOperatorConfig(ctx, ig.Client)
	if err != nil {
		return fmt.Errorf("failed to get DPFOperatorConfig: %w", err)
	}

	// Retrieve DPU Flavor configuration (needed for flavor content and 26.4 dpuMode fallback)
	log.V(1).Info("Retrieving DPU Flavor configuration")
	dpuFlavor, err := ig.retrieveDPUFlavor(ctx, cr)
	if err != nil {
		return fmt.Errorf("failed to retrieve DPU Flavor: %w", err)
	}
	if dpuFlavor == nil {
		return fmt.Errorf("retrieved DPU Flavor is nil")
	}

	zeroTrust, dpuMode, err := isZeroTrustMode(dpfOperatorConfig, dpuFlavor)
	if err != nil {
		log.Error(err, "Failed to detect DPU mode for ignition")
		return fmt.Errorf("failed to detect DPU mode: %w", err)
	}
	log.Info("DPU mode detected for ignition",
		"mode", dpuMode,
		"deploymentMode", dpfOperatorConfig.Spec.DeploymentMode,
		"dpuFlavorDpuMode", dpuFlavor.Spec.DpuMode,
		"description", dpuModeDescription(dpuMode),
		"zeroTrust", zeroTrust)

	// Temporary gates: DPF newer than 26.4 changed the dpu-agent interface —
	// it loads the DPUFlavor from the Kubernetes API (deprecating --dpuflavor)
	// and supports --bootstrap-kubeconfig in every mode; 26.4 and older keep
	// the legacy flags.
	dpfVersion := ptr.Deref(dpfOperatorConfig.Status.Version, "")
	dpfNewerThan26x4 := operatorcommon.DPFVersionGreaterThan(dpfVersion, "26.4")
	bootstrapKubeconfig := zeroTrust || dpfNewerThan26x4
	dpuFlavorFlag := !dpfNewerThan26x4
	skipNodeLabeling := dpfNewerThan26x4

	// Build target ignition (HCP + DPF modifications)
	log.V(1).Info("Building target ignition")

	var mtu = uint16(*dpfOperatorConfig.Spec.Networking.ControlPlaneMTU)

	// Use spec.machineOSURL if set, otherwise fall back to status.blueFieldOCPLayerImage (from OCP layer lookup)
	machineOSURL := cr.Spec.MachineOSURL
	if machineOSURL == "" {
		machineOSURL = cr.Status.BlueFieldOCPLayerImage
	}
	if machineOSURL == "" {
		meta.SetStatusCondition(&cr.Status.Conditions, metav1.Condition{
			Type:               provisioningv1alpha1.IgnitionConfigured,
			Status:             metav1.ConditionFalse,
			Reason:             provisioningv1alpha1.ReasonMachineOSURLMissing,
			Message:            "No machine OS URL available: status.cachedMachineOSURL, spec.machineOSURL, and status.blueFieldOCPLayerImage are all empty",
			ObservedGeneration: cr.Generation,
		})
		return fmt.Errorf("no machine OS URL available: spec.machineOSURL is empty and status.blueFieldOCPLayerImage is not set")
	}

	// Pin tags to a digest so the installed image matches what MCD compares on first boot
	pinnedURL, err := ig.pinMachineOSURLDigest(ctx, cr, machineOSURL)
	if err != nil {
		return fmt.Errorf("failed to resolve machineOSURL to a digest: %w", err)
	}
	if pinnedURL != machineOSURL {
		log.Info("Resolved machineOSURL to digest-pinned reference", "from", machineOSURL, "to", pinnedURL)
		machineOSURL = pinnedURL
	}

	// Legacy path for DPF 26.4 and older (zero-trust mode): the operator
	// resolves the bfb-registry URL and embeds it as a target environment
	// file. DPF newer than 26.4 consumes the BFBRegistryURL template
	// parameter instead (see the live ignition gate below).
	var bfbRegistryURL string
	if zeroTrust && !dpfNewerThan26x4 {
		bfbRegistryURL, err = ig.resolveBFBRegistryURL(ctx, dpfOperatorConfig)
		if err != nil {
			return fmt.Errorf("failed to resolve bfb-registry URL for zero-trust mode: %w", err)
		}
		log.Info("Resolved bfb-registry URL for zero-trust mode", "url", bfbRegistryURL)
	}

	targetIgnition, err := ig.buildTargetIgnition(hcpIgnitionBytes, dpuFlavor, machineOSURL, mtu, zeroTrust, bootstrapKubeconfig, dpuFlavorFlag, skipNodeLabeling, bfbRegistryURL)
	if err != nil {
		return fmt.Errorf("failed to build target ignition: %w", err)
	}

	// Validate target ignition before compression
	log.V(1).Info("Validating target ignition")
	if err := ignition.ValidateConfig(targetIgnition); err != nil {
		return fmt.Errorf("target ignition validation failed: %w", err)
	}

	// Gzip-compress all uncompressed files in target ignition
	if err := ignition.GzipIgnitionFiles(targetIgnition); err != nil {
		return fmt.Errorf("failed to gzip target ignition files: %w", err)
	}

	// Build live ignition (embed target)
	log.V(1).Info("Building live ignition")
	// We are adding DPU Flavor in JSON format for early setup tasks, such as nvconfig parameters setup.
	// JSON is easier to parse with the tooling we have in Live RHCOS install media.
	// Temporary gate: include the BFBRegistryURL template parameter only when
	// DPF populates it — Redfish installs on DPF newer than 26.4. Older
	// versions leave the parameter unresolved.
	bfbRegistryURLTemplate := isRedfishInstall(dpfOperatorConfig) && dpfNewerThan26x4
	// CATrustBundle is unavailable on DPF 26.4 and older, regardless of transport.
	caTrustBundleTemplate := dpfNewerThan26x4
	liveIgnition, err := ig.buildLiveIgnition(targetIgnition, hcpIgnitionBytes, dpuFlavor, zeroTrust, bootstrapKubeconfig, bfbRegistryURLTemplate, caTrustBundleTemplate, machineOSURL)
	if err != nil {
		return fmt.Errorf("failed to build live ignition: %w", err)
	}

	// NOTE: Live ignition is intentionally NOT validated here. It contains Go template
	// placeholders (e.g. {{.DPUHostName}}) in data URIs that are substituted later by the
	// DPF provisioning controller. These placeholders use curly braces which are invalid
	// in RFC 2397 data URIs, so the ignition validator would reject them. The target
	// ignition (validated above) is the structurally important config — it's what actually
	// boots the DPU. The live ignition is just a delivery wrapper with templates.

	// Create/Update ConfigMap
	log.V(1).Info("Creating/Updating ConfigMap")
	if err := ig.createOrUpdateConfigMap(ctx, cr, liveIgnition, machineOSURL); err != nil {
		return fmt.Errorf("failed to create/update ConfigMap: %w", err)
	}

	return nil
}

// controlPlaneNamespace returns the HyperShift control plane namespace for this CR.
// HyperShift creates it as "<hostedcluster-namespace>-<hostedcluster-name>".
func (ig *IgnitionGenerator) controlPlaneNamespace(cr *provisioningv1alpha1.DPFHCPProvisioner) string {
	return cr.Status.HostedClusterRef.Namespace + "-" + cr.Status.HostedClusterRef.Name
}

// getIgnitionCACert reads the ignition server's TLS CA certificate from the control plane namespace.
func (ig *IgnitionGenerator) getIgnitionCACert(ctx context.Context, cr *provisioningv1alpha1.DPFHCPProvisioner) ([]byte, error) {
	caSecret := &corev1.Secret{}
	key := types.NamespacedName{
		Name:      ignitionSecretName,
		Namespace: ig.controlPlaneNamespace(cr),
	}
	if err := ig.Client.Get(ctx, key, caSecret); err != nil {
		return nil, fmt.Errorf("failed to get ignition CA cert secret: %w", err)
	}

	caCert, ok := caSecret.Data["tls.crt"]
	if !ok {
		return nil, fmt.Errorf("tls.crt not found in secret %s", ignitionSecretName)
	}
	return caCert, nil
}

// getIgnitionTokens returns token candidates for legacy objects that do not have credential
// references. Valid DPFHCPProvisioners use getSynchronizedIgnitionToken to select the token for
// the NodePool's current config and verify its pull-secret hash.
func (ig *IgnitionGenerator) getIgnitionTokens(ctx context.Context, cr *provisioningv1alpha1.DPFHCPProvisioner) ([]string, error) {
	ns := ig.controlPlaneNamespace(cr)
	prefix := ignitionTokenPrefix + cr.Status.HostedClusterRef.Name + "-"

	secretList := &corev1.SecretList{}
	if err := ig.Client.List(ctx, secretList, client.InNamespace(ns)); err != nil {
		return nil, fmt.Errorf("failed to list secrets in %s: %w", ns, err)
	}

	var candidates []corev1.Secret
	for i := range secretList.Items {
		if strings.HasPrefix(secretList.Items[i].Name, prefix) {
			candidates = append(candidates, secretList.Items[i])
		}
	}
	if len(candidates) == 0 {
		return nil, fmt.Errorf("no token secret with prefix %q found in namespace %s", prefix, ns)
	}

	// Newest first — usually the right answer after a forward rotation.
	sort.Slice(candidates, func(i, j int) bool {
		return candidates[j].CreationTimestamp.Before(&candidates[i].CreationTimestamp)
	})

	var tokens []string
	for _, c := range candidates {
		tokenBytes, ok := c.Data[ignitionTokenKey]
		if !ok {
			continue
		}
		tokens = append(tokens, base64.StdEncoding.EncodeToString(tokenBytes))
	}
	if len(tokens) == 0 {
		return nil, fmt.Errorf("no usable token data in secrets with prefix %q in namespace %s", prefix, ns)
	}
	return tokens, nil
}

// getSynchronizedIgnitionToken returns the token for the NodePool's current config only after
// HyperShift has created it with the pull-secret hash that matches the current HostedCluster
// pull secret. It also returns the current SSH public key so the downloaded ignition can be
// checked for propagation of SSHKey changes, which do not affect the pull-secret hash.
func (ig *IgnitionGenerator) getSynchronizedIgnitionToken(ctx context.Context, cr *provisioningv1alpha1.DPFHCPProvisioner) (string, []byte, error) {
	if cr.Status.HostedClusterRef == nil {
		return "", nil, fmt.Errorf("%w: HostedCluster reference is not available", errIgnitionSyncPending)
	}
	if cr.Spec.PullSecretRef.Name == "" || cr.Spec.SSHKeySecretRef.Name == "" {
		return "", nil, fmt.Errorf("%w: pull-secret and SSH-key references must both be set", errIgnitionSyncPending)
	}

	hc := &hyperv1.HostedCluster{}
	hcKey := types.NamespacedName{
		Name:      cr.Status.HostedClusterRef.Name,
		Namespace: cr.Status.HostedClusterRef.Namespace,
	}
	if err := ig.Client.Get(ctx, hcKey, hc); err != nil {
		if apierrors.IsNotFound(err) {
			return "", nil, fmt.Errorf("%w: HostedCluster %s is not available yet", errIgnitionSyncPending, hcKey)
		}
		return "", nil, fmt.Errorf("failed to get HostedCluster %s: %w", hcKey, err)
	}

	expectedPullSecretName := hostedclustermanager.PullSecretCopyName(cr)
	if hc.Spec.PullSecret.Name != expectedPullSecretName {
		return "", nil, fmt.Errorf("%w: HostedCluster pull-secret reference is %q, waiting for %q", errIgnitionSyncPending, hc.Spec.PullSecret.Name, expectedPullSecretName)
	}
	expectedSSHKeyName := hostedclustermanager.SSHKeyCopyName(cr)
	if hc.Spec.SSHKey.Name != expectedSSHKeyName {
		return "", nil, fmt.Errorf("%w: HostedCluster SSH-key reference is %q, waiting for %q", errIgnitionSyncPending, hc.Spec.SSHKey.Name, expectedSSHKeyName)
	}

	pullSecret := &corev1.Secret{}
	pullSecretKey := types.NamespacedName{Name: hc.Spec.PullSecret.Name, Namespace: hc.Namespace}
	if err := ig.Client.Get(ctx, pullSecretKey, pullSecret); err != nil {
		if apierrors.IsNotFound(err) {
			return "", nil, fmt.Errorf("%w: pull secret %s is not available yet", errIgnitionSyncPending, pullSecretKey)
		}
		return "", nil, fmt.Errorf("failed to get pull secret %s: %w", pullSecretKey, err)
	}
	pullSecretData, ok := pullSecret.Data[corev1.DockerConfigJsonKey]
	if !ok {
		return "", nil, fmt.Errorf("pull secret %s is missing %q", pullSecretKey, corev1.DockerConfigJsonKey)
	}
	expectedPullSecretHash := hashPullSecret(pullSecretData)

	nodePool := &hyperv1.NodePool{}
	nodePoolKey := types.NamespacedName{Name: hc.Name, Namespace: hc.Namespace}
	if err := ig.Client.Get(ctx, nodePoolKey, nodePool); err != nil {
		if apierrors.IsNotFound(err) {
			return "", nil, fmt.Errorf("%w: NodePool %s is not available yet", errIgnitionSyncPending, nodePoolKey)
		}
		return "", nil, fmt.Errorf("failed to get NodePool %s: %w", nodePoolKey, err)
	}

	currentConfigVersion := nodePool.Annotations[nodePoolCurrentConfigVersionAnnotation]
	if currentConfigVersion == "" {
		return "", nil, fmt.Errorf("%w: NodePool %s has not published its current config version", errIgnitionSyncPending, nodePoolKey)
	}

	tokenSecretKey := types.NamespacedName{
		Name:      ignitionTokenPrefix + nodePool.Name + "-" + currentConfigVersion,
		Namespace: ig.controlPlaneNamespace(cr),
	}
	tokenSecret := &corev1.Secret{}
	if err := ig.Client.Get(ctx, tokenSecretKey, tokenSecret); err != nil {
		if apierrors.IsNotFound(err) {
			return "", nil, fmt.Errorf("%w: current token secret %s is not available yet", errIgnitionSyncPending, tokenSecretKey)
		}
		return "", nil, fmt.Errorf("failed to get current token secret %s: %w", tokenSecretKey, err)
	}
	token, ok := tokenSecret.Data[ignitionTokenKey]
	if !ok {
		return "", nil, fmt.Errorf("%w: current token secret %s has no token yet", errIgnitionSyncPending, tokenSecretKey)
	}
	if tokenPullSecretHash := string(tokenSecret.Data[tokenPullSecretHashKey]); tokenPullSecretHash != expectedPullSecretHash {
		return "", nil, fmt.Errorf("%w: current token secret pull-secret hash does not match HostedCluster pull secret", errIgnitionSyncPending)
	}

	sshKeySecretKey := types.NamespacedName{Name: hc.Spec.SSHKey.Name, Namespace: hc.Namespace}
	sshKeySecret := &corev1.Secret{}
	if err := ig.Client.Get(ctx, sshKeySecretKey, sshKeySecret); err != nil {
		if apierrors.IsNotFound(err) {
			return "", nil, fmt.Errorf("%w: SSH-key secret %s is not available yet", errIgnitionSyncPending, sshKeySecretKey)
		}
		return "", nil, fmt.Errorf("failed to get SSH-key secret %s: %w", sshKeySecretKey, err)
	}
	sshKey, ok := sshKeySecret.Data["id_rsa.pub"]
	if !ok || strings.TrimSpace(string(sshKey)) == "" {
		return "", nil, fmt.Errorf("SSH-key secret %s is missing a non-empty id_rsa.pub key", sshKeySecretKey)
	}

	return base64.StdEncoding.EncodeToString(token), sshKey, nil
}

// ignitionContainsSSHKey reports whether an ignition payload includes the expected public key.
func ignitionContainsSSHKey(ignitionBytes, expectedSSHKey []byte) (bool, error) {
	var config igntypes.Config
	if err := json.Unmarshal(ignitionBytes, &config); err != nil {
		return false, fmt.Errorf("failed to decode ignition while checking SSH-key sync: %w", err)
	}

	expected := strings.TrimSpace(string(expectedSSHKey))
	for _, user := range config.Passwd.Users {
		for _, authorizedKey := range user.SSHAuthorizedKeys {
			if strings.TrimSpace(string(authorizedKey)) == expected {
				return true, nil
			}
		}
	}
	return false, nil
}

// getIgnitionEndpoint reads the ignition endpoint URL from the HostedCluster status.
func (ig *IgnitionGenerator) getIgnitionEndpoint(ctx context.Context, cr *provisioningv1alpha1.DPFHCPProvisioner) (string, error) {
	hc := &hyperv1.HostedCluster{}
	key := types.NamespacedName{
		Name:      cr.Status.HostedClusterRef.Name,
		Namespace: cr.Status.HostedClusterRef.Namespace,
	}
	if err := ig.Client.Get(ctx, key, hc); err != nil {
		return "", fmt.Errorf("failed to get HostedCluster: %w", err)
	}
	if hc.Status.IgnitionEndpoint == "" {
		return "", fmt.Errorf("ignition endpoint not available in HostedCluster status")
	}
	return hc.Status.IgnitionEndpoint, nil
}

// downloadHCPIgnition downloads ignition from the HostedCluster endpoint. For valid provisioners,
// it uses only the token for the NodePool's current config and verifies that the response contains
// the current SSH key before allowing the caller to publish the ConfigMap.
func (ig *IgnitionGenerator) downloadHCPIgnition(ctx context.Context, cr *provisioningv1alpha1.DPFHCPProvisioner) ([]byte, error) {
	log := logf.FromContext(ctx)
	strictCredentialSync := cr.Spec.PullSecretRef.Name != "" || cr.Spec.SSHKeySecretRef.Name != ""

	caCert, err := ig.getIgnitionCACert(ctx, cr)
	if err != nil {
		return nil, err
	}

	var tokens []string
	var expectedSSHKey []byte
	if strictCredentialSync {
		currentToken, sshKey, err := ig.getSynchronizedIgnitionToken(ctx, cr)
		if err != nil {
			return nil, err
		}
		tokens = []string{currentToken}
		expectedSSHKey = sshKey
	} else {
		// Compatibility fallback for incomplete legacy objects (and test fixtures) with both
		// required refs empty. This probes tokens by HTTP acceptance but cannot prove the
		// ignition matches the current refs; valid DPFHCPProvisioners must use the strict path.
		tokens, err = ig.getIgnitionTokens(ctx, cr)
		if err != nil {
			return nil, err
		}
	}

	endpoint, err := ig.getIgnitionEndpoint(ctx, cr)
	if err != nil {
		return nil, err
	}

	// Build HTTPS client with the ignition server's CA
	certPool := x509.NewCertPool()
	if !certPool.AppendCertsFromPEM(caCert) {
		return nil, fmt.Errorf("failed to parse CA certificate")
	}
	httpClient := &http.Client{
		Timeout: httpClientTimeout,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{
				RootCAs:    certPool,
				MinVersion: tls.VersionTLS12,
			},
		},
	}

	ignitionURL := fmt.Sprintf("https://%s/ignition", endpoint)
	log.Info("Downloading ignition from HCP", "url", ignitionURL, "token_candidates", len(tokens))

	// Try each token; the correct one for the current HC spec returns 200.
	// Wrong tokens (stale pull-secret-hash) return a non-200 status — skip them.
	for i, token := range tokens {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, ignitionURL, nil)
		if err != nil {
			return nil, fmt.Errorf("failed to create HTTP request: %w", err)
		}
		req.Header.Set("Authorization", fmt.Sprintf("Bearer %s", token))

		resp, err := httpClient.Do(req)
		if err != nil {
			if strictCredentialSync {
				return nil, fmt.Errorf("%w: ignition endpoint is not ready for the current token: %v", errIgnitionSyncPending, err)
			}
			return nil, fmt.Errorf("HTTP request failed: %w", err)
		}

		if resp.StatusCode == http.StatusOK {
			defer resp.Body.Close()
			// fall through to read body below
			body, readErr := io.ReadAll(resp.Body)
			if readErr != nil {
				return nil, fmt.Errorf("failed to read ignition response body: %w", readErr)
			}
			if strictCredentialSync {
				containsSSHKey, checkErr := ignitionContainsSSHKey(body, expectedSSHKey)
				if checkErr != nil {
					return nil, checkErr
				}
				if !containsSSHKey {
					return nil, fmt.Errorf("%w: ignition endpoint has not propagated the current SSH key", errIgnitionSyncPending)
				}
			}
			log.Info("Ignition downloaded successfully", "token_index", i)
			return body, nil
		}

		resp.Body.Close()
		if strictCredentialSync {
			return nil, fmt.Errorf("%w: current ignition token was rejected with HTTP status %d", errIgnitionSyncPending, resp.StatusCode)
		}
		log.V(1).Info("Ignition token rejected, trying next",
			"token_index", i, "status", resp.StatusCode, "remaining", len(tokens)-i-1)
	}

	return nil, fmt.Errorf("all %d token candidate(s) rejected by ignition server at %s", len(tokens), ignitionURL)
}

// getDPUDeployment fetches the DPUDeployment CR referenced by the provisioner
func (ig *IgnitionGenerator) getDPUDeployment(ctx context.Context, cr *provisioningv1alpha1.DPFHCPProvisioner) (*dpuservicev1alpha1.DPUDeployment, error) {
	dpuDeployment := &dpuservicev1alpha1.DPUDeployment{}
	deploymentKey := types.NamespacedName{
		Name:      cr.Spec.DPUDeploymentRef.Name,
		Namespace: cr.Spec.DPUDeploymentRef.Namespace,
	}
	if err := ig.Client.Get(ctx, deploymentKey, dpuDeployment); err != nil {
		return nil, fmt.Errorf("failed to get DPUDeployment: %w", err)
	}
	return dpuDeployment, nil
}

// retrieveDPUFlavor retrieves the DPU Flavor configuration from DPUDeployment
func (ig *IgnitionGenerator) retrieveDPUFlavor(ctx context.Context, cr *provisioningv1alpha1.DPFHCPProvisioner) (*dpuprovisioningv1alpha1.DPUFlavor, error) {
	dpuDeployment, err := ig.getDPUDeployment(ctx, cr)
	if err != nil {
		return nil, err
	}

	flavorName := ptr.Deref(dpuDeployment.Spec.DPUs.Flavor, "")
	if flavorName == "" {
		return nil, fmt.Errorf("DPUDeployment.Spec.DPUs.Flavor is empty")
	}

	// Get DPUFlavor from DPUDeployment's namespace
	dpuFlavor := &dpuprovisioningv1alpha1.DPUFlavor{}
	flavorKey := types.NamespacedName{
		Name:      flavorName,
		Namespace: cr.Spec.DPUDeploymentRef.Namespace,
	}
	if err := ig.Client.Get(ctx, flavorKey, dpuFlavor); err != nil {
		return nil, fmt.Errorf("failed to get DPUFlavor %s: %w", flavorName, err)
	}

	return dpuFlavor, nil
}

// buildTargetIgnition builds the target ignition with HCP ignition + DPF modifications
func (ig *IgnitionGenerator) buildTargetIgnition(hcpIgnitionBytes []byte, dpuFlavor *dpuprovisioningv1alpha1.DPUFlavor, machineOSURL string, mtu uint16, zeroTrust, bootstrapKubeconfig, dpuFlavorFlag, skipNodeLabeling bool, bfbRegistryURL string) (*igntypes.Config, error) {
	// Parse HCP ignition
	targetIgnition := &igntypes.Config{}
	if err := json.Unmarshal(hcpIgnitionBytes, targetIgnition); err != nil {
		return nil, fmt.Errorf("failed to parse HCP ignition: %w", err)
	}

	// Replace machine OS URL
	if err := ignition.ReplaceMachineOSURL(targetIgnition, machineOSURL); err != nil {
		return nil, fmt.Errorf("failed to replace machine OS URL: %w", err)
	}

	// Add target content files and systemd units
	targetProvider := target.NewProvider(zeroTrust)
	if err := igncontent.AddContent(targetIgnition, targetProvider); err != nil {
		return nil, fmt.Errorf("failed to add target content: %w", err)
	}

	// Add templated dpu-agent.service unit (ZT mode adds --zero-trust-mode)
	unitName, unitContents, err := target.RenderDPUAgentServiceUnit(zeroTrust, bootstrapKubeconfig, dpuFlavorFlag, skipNodeLabeling)
	if err != nil {
		return nil, fmt.Errorf("failed to render dpu-agent.service: %w", err)
	}
	targetIgnition.Systemd.Units = append(targetIgnition.Systemd.Units, igntypes.Unit{
		Name:     unitName,
		Enabled:  ignition.Ptr(true),
		Contents: &unitContents,
	})

	// Add common content files and systemd units
	commonProvider := common.NewProvider(zeroTrust)
	if err := igncontent.AddContent(targetIgnition, commonProvider); err != nil {
		return nil, fmt.Errorf("failed to add common content: %w", err)
	}

	// Add flavor OVS script
	ignition.AddFlavorOVSScript(targetIgnition, &dpuFlavor.Spec)

	// Merge DPUFlavor config files into the target ignition.
	if err := ignition.MergeFlavorConfigFiles(targetIgnition, &dpuFlavor.Spec); err != nil {
		return nil, fmt.Errorf("failed to merge flavor config files: %w", err)
	}

	// Add DPU flavor YAML
	if err := ignition.AddDPUFlavorYAML(targetIgnition, dpuFlavor); err != nil {
		return nil, fmt.Errorf("failed to add DPU flavor YAML: %w", err)
	}

	if mtu != 1500 {
		ignition.EnableMTU(targetIgnition, mtu)
	}

	// Legacy path for DPF 26.4 and older: bfb-registry URL as a target
	// environment file consumed by install-dpu-agent.service.
	if bfbRegistryURL != "" {
		source := fmt.Sprintf("data:,BFBRegistryURL=%s%%0A", bfbRegistryURL)
		targetIgnition.Storage.Files = append(targetIgnition.Storage.Files, igntypes.File{
			Node: igntypes.Node{
				Path:      "/etc/dpf/bfb-registry",
				Overwrite: ignition.Ptr(true),
			},
			FileEmbedded1: igntypes.FileEmbedded1{
				Mode: ignition.Ptr(0644),
				Contents: igntypes.Resource{
					Source: &source,
				},
			},
		})
	}

	return targetIgnition, nil
}

// buildLiveIgnition builds the live ignition with embedded target ignition
func (ig *IgnitionGenerator) buildLiveIgnition(targetIgnition *igntypes.Config, hcpIgnitionBytes []byte, dpuFlavor *dpuprovisioningv1alpha1.DPUFlavor, zeroTrust, bootstrapKubeconfig, bfbRegistryURLTemplate, caTrustBundleTemplate bool, machineOSURL string) (*igntypes.Config, error) {
	// Parse HCP to extract passwd
	hcpIgnition := &igntypes.Config{}
	if err := json.Unmarshal(hcpIgnitionBytes, hcpIgnition); err != nil {
		return nil, fmt.Errorf("failed to parse HCP ignition for passwd: %w", err)
	}

	// Create empty live ignition
	liveIgnition := ignition.NewEmptyIgnition(ignitionVersion)

	// Copy passwd from HCP ignition
	if len(hcpIgnition.Passwd.Users) > 0 || len(hcpIgnition.Passwd.Groups) > 0 {
		liveIgnition.Passwd = hcpIgnition.Passwd
	}

	// Add live content files and systemd units
	liveProvider := live.NewProvider(zeroTrust, bootstrapKubeconfig, bfbRegistryURLTemplate, caTrustBundleTemplate, machineOSURL)
	if err := igncontent.AddContent(liveIgnition, liveProvider); err != nil {
		return nil, fmt.Errorf("failed to add live content: %w", err)
	}

	// Add common content files and systemd units
	commonProvider := common.NewProvider(zeroTrust)
	if err := igncontent.AddContent(liveIgnition, commonProvider); err != nil {
		return nil, fmt.Errorf("failed to add common content: %w", err)
	}

	// Add DPU flavor JSON
	if err := ignition.AddDPUFlavorJSON(liveIgnition, dpuFlavor); err != nil {
		return nil, fmt.Errorf("failed to add DPU flavor JSON: %w", err)
	}

	// Encode target ignition (gzip + base64)
	encodedTarget, err := ignition.EncodeIgnition(targetIgnition)
	if err != nil {
		return nil, fmt.Errorf("failed to encode target ignition: %w", err)
	}

	// Embed encoded target as file at /var/target.ign
	source := fmt.Sprintf("data:;base64,%s", encodedTarget)
	compression := "gzip"
	targetFile := igntypes.File{
		Node: igntypes.Node{
			Path:      "/var/target.ign",
			Overwrite: ignition.Ptr(true),
		},
		FileEmbedded1: igntypes.FileEmbedded1{
			Mode: ignition.Ptr(0644),
			Contents: igntypes.Resource{
				Source:      &source,
				Compression: &compression,
			},
		},
	}
	liveIgnition.Storage.Files = append(liveIgnition.Storage.Files, targetFile)

	return liveIgnition, nil
}

// createOrUpdateConfigMap creates or updates the ignition ConfigMap in DPUCluster namespace
func (ig *IgnitionGenerator) createOrUpdateConfigMap(ctx context.Context, cr *provisioningv1alpha1.DPFHCPProvisioner, liveIgnition *igntypes.Config, machineOSURL string) error {
	log := logf.FromContext(ctx)

	// Marshal live ignition to JSON
	ignitionJSON, err := ignition.MarshalJSON(liveIgnition)
	if err != nil {
		return fmt.Errorf("failed to marshal live ignition: %w", err)
	}

	cmName := ConfigMapName(cr.Spec.DPUClusterRef.Name)
	cmNamespace := cr.Spec.DPUClusterRef.Namespace

	// Build labels and annotations required by the DPF provisioning controller
	labels := map[string]string{
		BfcfgTemplateLabel: "true",
	}
	annotations := map[string]string{
		BfcfgTemplateClusterNameAnnotation:      cr.Spec.DPUClusterRef.Name,
		BfcfgTemplateClusterNamespaceAnnotation: cr.Spec.DPUClusterRef.Namespace,
		bfcfgTemplateMachineOSURLAnnotation:     machineOSURL,
		BfcfgTemplateOCPReleaseImageAnnotation:  cr.Spec.OCPReleaseImage,
	}
	if cr.Spec.DPUDeploymentRef != nil {
		dpuDeployment, err := ig.getDPUDeployment(ctx, cr)
		if err != nil {
			return fmt.Errorf("failed to get DPUDeployment for BFB name: %w", err)
		}
		if bfbName := ptr.Deref(dpuDeployment.Spec.DPUs.BFB, ""); bfbName != "" {
			annotations[BfcfgTemplateBFBNameAnnotation] = bfbName
		}
		annotations[BfcfgTemplateBFBNamespaceAnnotation] = cr.Spec.DPUDeploymentRef.Namespace
		if flavorName := ptr.Deref(dpuDeployment.Spec.DPUs.Flavor, ""); flavorName != "" {
			annotations[BfcfgTemplateDPUFlavorNameAnnotation] = flavorName
		}
		annotations[BfcfgTemplateDPUFlavorNamespaceAnnotation] = cr.Spec.DPUDeploymentRef.Namespace
	}

	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:        cmName,
			Namespace:   cmNamespace,
			Labels:      labels,
			Annotations: annotations,
		},
		Data: map[string]string{
			configMapKeyName: string(ignitionJSON) + "\n",
		},
	}

	// Set owner reference if same namespace (cross-namespace owner refs not supported)
	if cr.Namespace == cmNamespace {
		if err := controllerutil.SetControllerReference(cr, cm, ig.Scheme); err != nil {
			log.V(1).Info("Cannot set owner reference", "error", err)
		}
	}

	// Create or update
	existingCM := &corev1.ConfigMap{}
	cmKey := types.NamespacedName{Name: cmName, Namespace: cmNamespace}
	err = ig.Client.Get(ctx, cmKey, existingCM)

	if err != nil {
		if apierrors.IsNotFound(err) {
			// Create new ConfigMap
			if err := ig.Client.Create(ctx, cm); err != nil {
				return fmt.Errorf("failed to create ConfigMap: %w", err)
			}
			log.Info("Created ignition ConfigMap", "name", cmName, "namespace", cmNamespace)
			return nil
		}
		return fmt.Errorf("failed to get ConfigMap: %w", err)
	}

	// Update existing ConfigMap
	existingCM.Labels = cm.Labels
	existingCM.Annotations = cm.Annotations
	existingCM.Data = cm.Data
	if err := ig.Client.Update(ctx, existingCM); err != nil {
		return fmt.Errorf("failed to update ConfigMap: %w", err)
	}

	log.Info("Updated ignition ConfigMap", "name", cmName, "namespace", cmNamespace)
	return nil
}

// pinMachineOSURLDigest resolves a tag-based machineOSURL to a digest-pinned
// reference (repository@sha256:...), authenticating to the registry with the
// CR's pull secret. URLs that already carry a digest, or that are not valid
// OCI references (e.g. plain https:// download URLs), are returned unchanged.
func (ig *IgnitionGenerator) pinMachineOSURLDigest(ctx context.Context, cr *provisioningv1alpha1.DPFHCPProvisioner, machineOSURL string) (string, error) {
	if strings.Contains(machineOSURL, "@") {
		// Already digest-pinned
		return machineOSURL, nil
	}
	if strings.Contains(machineOSURL, "://") {
		// Direct download URL (e.g. https://), not an OCI reference — use as-is
		logf.FromContext(ctx).V(1).Info("machineOSURL is a direct download URL, using as-is", "url", machineOSURL)
		return machineOSURL, nil
	}

	ref, err := name.ParseReference(machineOSURL)
	if err != nil {
		// Not an OCI reference — assume a direct download URL and use it as-is
		logf.FromContext(ctx).V(1).Info("machineOSURL is not an OCI reference, using as-is", "url", machineOSURL)
		return machineOSURL, nil
	}

	keychain, err := operatorcommon.KeychainFromPullSecret(ctx, ig.Client, cr.Spec.PullSecretRef.Name, cr.Namespace)
	if err != nil {
		return "", fmt.Errorf("failed to get registry credentials from pull secret: %w", err)
	}

	resolver := ig.DigestResolver
	if resolver == nil {
		resolver = &bfocplookup.RemoteImageChecker{}
	}

	digest, err := resolver.ResolveDigest(ctx, ref, keychain)
	if err != nil {
		return "", fmt.Errorf("registry lookup failed for %s: %w", machineOSURL, err)
	}
	if digest == "" {
		return "", fmt.Errorf("registry returned an empty digest for %s", machineOSURL)
	}

	return fmt.Sprintf("%s@%s", ref.Context().Name(), digest), nil
}

// resolveBFBRegistryURL resolves the bfb-registry URL for zero-trust mode on
// DPF 26.4 and older. It checks the DPFOperatorConfig registry configuration
// first, then falls back to discovering the bfb-registry NodePort service.
func (ig *IgnitionGenerator) resolveBFBRegistryURL(ctx context.Context, dpfOperatorConfig *operatorv1alpha1.DPFOperatorConfig) (string, error) {
	log := logf.FromContext(ctx)

	if reg := dpfOperatorConfig.Spec.ProvisioningController.Registry; reg != nil {
		if reg.LoadBalancerAddress != nil && *reg.LoadBalancerAddress != "" {
			log.V(1).Info("Using LoadBalancerAddress from DPFOperatorConfig", "address", *reg.LoadBalancerAddress)
			return strings.TrimRight(*reg.LoadBalancerAddress, "/"), nil
		}
		if reg.Address != nil && *reg.Address != "" {
			log.V(1).Info("Using Address from DPFOperatorConfig", "address", *reg.Address)
			return strings.TrimRight(*reg.Address, "/"), nil
		}
	}

	log.V(1).Info("No registry address configured, discovering bfb-registry NodePort service")

	svc := &corev1.Service{}
	svcKey := types.NamespacedName{
		Name:      operatorv1alpha1.BFBRegistryName.String(),
		Namespace: dpfOperatorConfig.Namespace,
	}
	if err := ig.Client.Get(ctx, svcKey, svc); err != nil {
		return "", fmt.Errorf("failed to get bfb-registry service %s: %w", svcKey, err)
	}

	var nodePort int32
	for _, port := range svc.Spec.Ports {
		if port.NodePort != 0 {
			nodePort = port.NodePort
			break
		}
	}
	if nodePort == 0 {
		return "", fmt.Errorf("bfb-registry service %s has no NodePort", svcKey)
	}

	nodeList := &corev1.NodeList{}
	if err := ig.Client.List(ctx, nodeList); err != nil {
		return "", fmt.Errorf("failed to list nodes: %w", err)
	}

	var nodeIP string
	for i := range nodeList.Items {
		for _, addr := range nodeList.Items[i].Status.Addresses {
			if addr.Type == corev1.NodeInternalIP {
				nodeIP = addr.Address
				break
			}
		}
		if nodeIP != "" {
			break
		}
	}
	if nodeIP == "" {
		return "", fmt.Errorf("no node with InternalIP found")
	}

	url := fmt.Sprintf("http://%s:%d", nodeIP, nodePort)
	log.Info("Discovered bfb-registry via NodePort", "url", url, "service", svcKey)
	return url, nil
}
