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
	"bytes"
	"context"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	dpuservicev1 "github.com/nvidia/doca-platform/api/dpuservice/v1alpha1"
	operatorv1 "github.com/nvidia/doca-platform/api/operator/v1alpha1"
	dpuprovisioningv1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	configv1 "github.com/openshift/api/config/v1"
	hyperv1 "github.com/openshift/hypershift/api/hypershift/v1beta1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	utilrand "k8s.io/apimachinery/pkg/util/rand"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/config"

	provisioningv1alpha1 "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/api/v1alpha1"
	"github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/test/utils"
)

var (
	k8sClient         client.WithWatch
	k8sConfig         *rest.Config
	runtimeScheme     *runtime.Scheme
	testingOnOCP      bool
	e2eReleaseHubLock = true
)

// imageRepository extracts the repository from a full image reference.
// Supports both tag format ("quay.io/org/image:tag") and digest format ("quay.io/org/image@sha256:...")
// e.g. "quay.io/org/image:tag" -> "quay.io/org/image"
// e.g. "quay.io/org/image@sha256:abc" -> "quay.io/org/image"
func imageRepository(image string) string {
	// Handle digest format: registry.io/repo/image@<algo>:<hash> -> registry.io/repo/image
	if idx := strings.Index(image, "@"); idx > 0 {
		return image[:idx]
	}

	// Handle tag format: registry.io/repo/image:tag -> registry.io/repo/image
	if i := strings.LastIndex(image, ":"); i > 0 {
		afterColon := image[i+1:]
		if !strings.Contains(afterColon, "/") {
			return image[:i]
		}
	}
	return image
}

// imageTag extracts the tag from a full image reference.
// e.g. "quay.io/org/image:tag" -> "tag"
// Returns empty string for digest-based images.
func imageTag(image string) string {
	// Digest format: return empty (digest will be used instead)
	if strings.Contains(image, "@") {
		return ""
	}

	// Tag format: extract tag
	if i := strings.LastIndex(image, ":"); i > 0 {
		afterColon := image[i+1:]
		if !strings.Contains(afterColon, "/") {
			return afterColon
		}
	}
	return "latest"
}

// imageDigest extracts the digest from a full image reference.
// e.g. "quay.io/org/image@sha256:abc123..." -> "sha256:abc123..."
// Returns empty string for tag-based images.
func imageDigest(image string) string {
	// Extract digest: registry.io/repo/image@sha256:abc -> sha256:abc
	if idx := strings.Index(image, "@"); idx > 0 {
		return image[idx+1:]
	}
	return ""
}

// e2ePinKubeconfig writes a self-contained kubeconfig for the current context.
// Subprocesses use it so a later `oc config use-context` on the shared file
// cannot redirect Helm or kubectl to a different, unlocked hub.
func e2ePinKubeconfig() string {
	GinkgoHelper()
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	if f := flag.Lookup(config.KubeconfigFlagName); f != nil && f.Value.String() != "" {
		rules.ExplicitPath = e2eAbsoluteKubeconfig(f.Value.String())
	}
	raw, err := rules.Load()
	Expect(err).NotTo(HaveOccurred(), "load kubeconfig for pinning")
	contextName := raw.CurrentContext
	Expect(contextName).NotTo(BeEmpty(), "kubeconfig has no current context")
	kubeContext := raw.Contexts[contextName]
	Expect(kubeContext).NotTo(BeNil(), "kubeconfig context %s is missing", contextName)

	pinned := clientcmdapi.NewConfig()
	pinned.CurrentContext = contextName
	pinned.Contexts[contextName] = kubeContext
	if cluster := raw.Clusters[kubeContext.Cluster]; cluster != nil {
		pinned.Clusters[kubeContext.Cluster] = cluster
	}
	if authInfo := raw.AuthInfos[kubeContext.AuthInfo]; authInfo != nil {
		pinned.AuthInfos[kubeContext.AuthInfo] = authInfo
	}
	file, err := os.CreateTemp("", "e2e-kubeconfig-*.yaml")
	Expect(err).NotTo(HaveOccurred(), "create pinned kubeconfig")
	path := file.Name()
	Expect(file.Close()).To(Succeed())
	Expect(clientcmd.WriteToFile(*pinned, path)).To(Succeed(), "write pinned kubeconfig")
	DeferCleanup(func() { _ = os.Remove(path) })
	return path
}

func e2eAbsoluteKubeconfig(value string) string {
	parts := filepath.SplitList(value)
	for i, part := range parts {
		if part == "" {
			continue
		}
		if abs, err := filepath.Abs(part); err == nil {
			parts[i] = abs
		}
	}
	return strings.Join(parts, string(filepath.ListSeparator))
}

// e2eCommand runs a subprocess in its own process group and kills the whole
// group when the hub lock is lost, so make/kubectl/helm cannot keep mutating
// the cluster after the test process stops.
func e2eSplitMakeFlags(value string) []string {
	var fields []string
	var current strings.Builder
	escaped := false
	for _, r := range value {
		if escaped {
			current.WriteRune('\\')
			current.WriteRune(r)
			escaped = false
			continue
		}
		if r == '\\' {
			escaped = true
			continue
		}
		if unicode.IsSpace(r) {
			if current.Len() > 0 {
				fields = append(fields, current.String())
				current.Reset()
			}
			continue
		}
		current.WriteRune(r)
	}
	if escaped {
		current.WriteRune('\\')
	}
	if current.Len() > 0 {
		fields = append(fields, current.String())
	}
	return fields
}

func e2eUnescapeMakeToken(value string) string {
	var out strings.Builder
	escaped := false
	for _, r := range value {
		if escaped {
			out.WriteRune(r)
			escaped = false
			continue
		}
		if r == '\\' {
			escaped = true
			continue
		}
		out.WriteRune(r)
	}
	if escaped {
		out.WriteRune('\\')
	}
	return out.String()
}

func e2eIsMakeAssignment(field, name string) bool {
	normalized := e2eUnescapeMakeToken(field)
	idx := strings.Index(normalized, name)
	if idx < 0 {
		return false
	}
	suffix := strings.TrimSpace(normalized[idx+len(name):])
	return strings.HasPrefix(suffix, "=") || strings.HasPrefix(suffix, ":") ||
		strings.HasPrefix(suffix, "!=") || strings.HasPrefix(suffix, "+=") ||
		strings.HasPrefix(suffix, "?=")
}

func e2eStripMakeVariable(makeflags, name string) string {
	fields := e2eSplitMakeFlags(makeflags)
	out := fields[:0]
	for _, field := range fields {
		if e2eIsMakeAssignment(field, name) {
			continue
		}
		out = append(out, field)
	}
	return strings.Join(out, " ")
}

// e2eConfigureProcess runs the command behind a shell supervisor in its own
// process group. The supervisor kills the whole group if the test process
// exits or the lease deadline passes, so make/kubectl/helm cannot outlive the
// run that owns the hub lock.
func e2eConfigureProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	script := `
E2E_PGID=$$
export E2E_PGID
(
  while kill -0 "$E2E_TEST_PID" 2>/dev/null; do
    if [ -f "$E2E_DONE_FILE" ]; then exit 0; fi
    if [ -z "$E2E_LEASE_FILE" ] || [ ! -s "$E2E_LEASE_FILE" ]; then
      kill -KILL -"$E2E_PGID" 2>/dev/null
      exit 0
    fi
    deadline=$(cat "$E2E_LEASE_FILE" 2>/dev/null)
    now=$(date +%s)
    case "$deadline" in
      ''|*[!0-9]*)
        kill -KILL -"$E2E_PGID" 2>/dev/null
        exit 0
        ;;
    esac
    case "$now" in
      ''|*[!0-9]*)
        kill -KILL -"$E2E_PGID" 2>/dev/null
        exit 0
        ;;
    esac
    if [ "$now" -lt "$deadline" ] 2>/dev/null; then
      :
    else
      kill -KILL -"$E2E_PGID" 2>/dev/null
      exit 0
    fi
    sleep 1
  done
  kill -KILL -"$E2E_PGID" 2>/dev/null
) &
watchdog=$!
if [ -z "$watchdog" ]; then exit 1; fi
trap 'kill "$watchdog" 2>/dev/null' EXIT
status=0
trap 'exit $status' TERM INT
"$@" &
child=$!
wait "$child"
status=$?
# Terminate descendants that outlive the primary command. The killer
# subshell ignores TERM so stubborn descendants still die from SIGKILL.
(trap '' TERM; sleep 1; kill -KILL -"$E2E_PGID" 2>/dev/null) &
kill -TERM -"$E2E_PGID" 2>/dev/null
wait "$child" 2>/dev/null
exit "$status"
`
	shell, err := exec.LookPath("sh")
	if err != nil {
		shell = "/bin/sh"
	}
	cmd.Path = shell
	cmd.Args = append([]string{"sh", "-c", script, "sh"}, cmd.Args...)
}

// e2eRun runs a setup command with the lease-aware supervisor. The command's
// environment carries the test PID, a completion marker, and the lease file.
func e2eRun(cmd *exec.Cmd) (string, error) {
	dir, _ := utils.GetProjectDir()
	cmd.Dir = dir
	doneFile, err := os.CreateTemp("", "e2e-cmd-done-*")
	if err != nil {
		return "", err
	}
	donePath := doneFile.Name()
	_ = doneFile.Close()
	_ = os.Remove(donePath)
	defer func() { _ = os.Remove(donePath) }()

	cmd.Env = append(os.Environ(),
		"GO111MODULE=on",
		"E2E_TEST_PID="+strconv.Itoa(os.Getpid()),
		"E2E_DONE_FILE="+donePath,
		"E2E_LEASE_FILE="+e2eLeaseFilePath,
	)
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	command := strings.Join(cmd.Args, " ")
	_, _ = fmt.Fprintf(GinkgoWriter, "running: %q\n", command)
	if err := cmd.Start(); err != nil {
		return output.String(), err
	}
	cmdErr := cmd.Wait()
	_ = os.WriteFile(donePath, []byte("done"), 0o600)
	if cmdErr != nil {
		return output.String(), fmt.Errorf("%q failed: %w", command, cmdErr)
	}
	return output.String(), nil
}

func e2eCommand(name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(e2eCommandContext(), name, args...)
	e2eConfigureProcess(cmd)
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	return cmd
}

func acquireGinkgoHubLock(c client.WithWatch) (types.UID, string, func()) {
	GinkgoHelper()
	e2eLockLost.Store(false)
	e2eLeaseExpired.Store(false)
	acquiredAt := time.Now().Truncate(time.Second)
	e2eLastRenew.Store(acquiredAt.UnixNano())
	e2eResetCommandContext()
	runID := "ginkgo-" + utilrand.String(5)
	owner := runID + "-" + utilrand.String(8)
	now := acquiredAt.UTC().Format(time.RFC3339)
	lock := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      lceLockConfigMap,
			Namespace: lceLockNamespace,
			Labels:    map[string]string{lceSuiteLabel: lceSuiteValue},
		},
		Data: map[string]string{
			lceRunLabel:            runID,
			lceStateNamespaceKey:   dpfOperatorConfigNamespace,
			lceLockAcquiredDataKey: now,
			lceLockRenewKey:        now,
			lceLockOwnerKey:        owner,
		},
	}
	if err := c.Create(context.Background(), lock); err != nil {
		if apierrors.IsAlreadyExists(err) {
			existing := &corev1.ConfigMap{}
			Expect(c.Get(context.Background(), types.NamespacedName{
				Name: lceLockConfigMap, Namespace: lceLockNamespace,
			}, existing)).To(Succeed())
			Fail(fmt.Sprintf("another E2E run (%s) is active; run make test-e2e-live-cleanup after it finishes",
				existing.Data[lceRunLabel]))
		}
		Expect(err).NotTo(HaveOccurred(), "acquire E2E hub lock")
	}
	e2eWriteLeaseDeadline(acquiredAt.Add(lceLockLease))
	return lock.UID, owner, lceStartLockHeartbeat(c, lock.UID, owner)
}

func releaseGinkgoHubLock(c client.WithWatch, uid types.UID, owner string) {
	GinkgoHelper()
	if uid == "" {
		return
	}
	ctx := context.Background()
	lock := &corev1.ConfigMap{}
	err := c.Get(ctx, types.NamespacedName{
		Name: lceLockConfigMap, Namespace: lceLockNamespace,
	}, lock)
	if apierrors.IsNotFound(err) {
		return
	}
	Expect(err).NotTo(HaveOccurred(), "get E2E hub lock")
	if lock.UID != uid || lock.Data[lceLockOwnerKey] != owner {
		return
	}
	rv := lock.ResourceVersion
	e2eStopCommandWatchdog()
	e2eRemoveLeaseFile()
	Expect(c.Delete(ctx, lock, client.Preconditions{
		UID: &uid, ResourceVersion: &rv,
	})).To(Succeed(), "release E2E hub lock")
}

func verifyHostMappingCRDs() {
	GinkgoHelper()
	verifyHostMappingCRDsWithOwnership(false)
}

func verifyHostMappingCRDsOwned() {
	GinkgoHelper()
	verifyHostMappingCRDsWithOwnership(true)
}

func verifyHostMappingCRDsWithOwnership(requireTestOwned bool) {
	GinkgoHelper()
	verifyHostMappingCRD("baremetalhosts.metal3.io", ztAssistedFlowBMHGVK, false, requireTestOwned)
	verifyHostMappingCRD("hostfirmwarecomponents.metal3.io", ztAssistedFlowHFCGVK, true, requireTestOwned)
	verifyHostMappingCRD("agents.agent-install.openshift.io", ztAssistedFlowAgentGVK, false, requireTestOwned)
	verifyHostMappingCRD("machines.cluster.x-k8s.io", ztAssistedFlowMachineGVK, true, requireTestOwned)
}

// verifyHostMappingCRD checks the served version and, for CRDs whose status the
// suite writes, the status subresource. Existing OCP CRDs are never modified,
// so an incompatible pre-existing CRD must fail before the operator starts.
func verifyHostMappingCRD(
	name string, gvk schema.GroupVersionKind, requireStatus, requireTestOwned bool,
) {
	GinkgoHelper()
	crd := &unstructured.Unstructured{}
	crd.SetGroupVersionKind(schema.GroupVersionKind{
		Group: "apiextensions.k8s.io", Version: "v1", Kind: "CustomResourceDefinition",
	})
	Expect(k8sClient.Get(context.Background(), client.ObjectKey{Name: name}, crd)).To(
		Succeed(), "get CRD %s", name)
	if requireTestOwned {
		Expect(crd.GetLabels()["e2e-test-owned"]).To(Equal(ztAssistedFlowTrue),
			"CRD %s is not owned by the e2e suite", name)
	}

	versions, found, err := unstructured.NestedSlice(crd.Object, "spec", "versions")
	Expect(err).NotTo(HaveOccurred(), "read CRD %s versions", name)
	Expect(found).To(BeTrue(), "CRD %s has no versions", name)
	for _, raw := range versions {
		version, ok := raw.(map[string]any)
		if !ok || version["name"] != gvk.Version {
			continue
		}
		served, _ := version["served"].(bool)
		Expect(served).To(BeTrue(), "CRD %s does not serve %s", name, gvk.GroupVersion())
		if requireStatus {
			subresources, _ := version["subresources"].(map[string]any)
			_, hasStatus := subresources["status"]
			Expect(hasStatus).To(BeTrue(), "CRD %s has no status subresource for %s", name, gvk.GroupVersion())
		}
		return
	}
	Fail(fmt.Sprintf("CRD %s does not serve %s", name, gvk.GroupVersion()))
}

func TestE2E(t *testing.T) {
	RegisterFailHandler(Fail)
	_, _ = fmt.Fprintf(GinkgoWriter, "Starting dpf-hcp-provisioner-operator e2e test suite\n")
	RunSpecs(t, "e2e suite")
}

var _ = BeforeSuite(func() {
	testingOnOCP = os.Getenv("KIND_ONLY_TESTS") != "true"

	By("initializing Kubernetes client")
	// Make subprocesses (make, helm, kubectl) use the same kubeconfig as the
	// Go client when --kubeconfig was passed on the test command line.
	if f := flag.Lookup(config.KubeconfigFlagName); f != nil && f.Value.String() != "" {
		ExpectWithOffset(1, os.Setenv("KUBECONFIG", e2eAbsoluteKubeconfig(f.Value.String()))).To(Succeed())
	} else if value := os.Getenv("KUBECONFIG"); value != "" {
		ExpectWithOffset(1, os.Setenv("KUBECONFIG", e2eAbsoluteKubeconfig(value))).To(Succeed())
	}
	// Pin the current context first, then load the Go client from that same
	// snapshot so the lock and every subprocess target one hub.
	pinnedKubeconfig := e2ePinKubeconfig()
	ExpectWithOffset(1, os.Setenv("KUBECONFIG", pinnedKubeconfig)).To(Succeed())
	var err error
	k8sConfig, err = clientcmd.BuildConfigFromFlags("", pinnedKubeconfig)
	ExpectWithOffset(1, err).NotTo(HaveOccurred(), "Failed to get kubeconfig")
	// Helm must use the same current context as the Go client. A different
	// Helm endpoint or context would mutate a hub that does not hold our lock.
	for _, name := range []string{
		"HELM_KUBECONTEXT", "HELM_KUBEAPISERVER", "HELM_KUBETOKEN", "HELM_KUBECAFILE",
		"HELM_KUBEINSECURE", "HELM_KUBETLS_SERVER_NAME", "HELM_KUBEASUSER", "HELM_KUBEASGROUPS",
	} {
		ExpectWithOffset(1, os.Unsetenv(name)).To(Succeed())
	}
	// Command-line KUBECONFIG and KUBECTL from the outer make are propagated
	// through MAKEFLAGS and would override the pinned values in nested make
	// calls. Remove them so the environment wins.
	for _, variable := range []string{"KUBECONFIG", "KUBECTL"} {
		for _, name := range []string{"MAKEFLAGS", "GNUMAKEFLAGS"} {
			if value := os.Getenv(name); value != "" {
				ExpectWithOffset(1, os.Setenv(name, e2eStripMakeVariable(value, variable))).To(Succeed())
			}
		}
	}
	ExpectWithOffset(1, os.Setenv("KUBECTL", "kubectl")).To(Succeed())

	// Initialize scheme with all required types
	runtimeScheme = runtime.NewScheme()
	err = scheme.AddToScheme(runtimeScheme)
	ExpectWithOffset(1, err).NotTo(HaveOccurred(), "Failed to add core types to scheme")
	err = provisioningv1alpha1.AddToScheme(runtimeScheme)
	ExpectWithOffset(1, err).NotTo(HaveOccurred(), "Failed to add DPFHCPProvisioner types to scheme")
	err = hyperv1.AddToScheme(runtimeScheme)
	ExpectWithOffset(1, err).NotTo(HaveOccurred(), "Failed to add HyperShift types to scheme")
	err = dpuprovisioningv1.AddToScheme(runtimeScheme)
	ExpectWithOffset(1, err).NotTo(HaveOccurred(), "Failed to add NVIDIA DPU provisioning types to scheme")
	err = dpuservicev1.AddToScheme(runtimeScheme)
	ExpectWithOffset(1, err).NotTo(HaveOccurred(), "Failed to add NVIDIA DPU service types to scheme")
	err = operatorv1.AddToScheme(runtimeScheme)
	ExpectWithOffset(1, err).NotTo(HaveOccurred(), "Failed to add NVIDIA DPF operator types to scheme")
	err = configv1.Install(runtimeScheme)
	ExpectWithOffset(1, err).NotTo(HaveOccurred(), "Failed to add OpenShift config types to scheme")
	err = bmov1alpha1.AddToScheme(runtimeScheme)
	ExpectWithOffset(1, err).NotTo(HaveOccurred(), "Failed to add Metal3 BareMetalHost types to scheme")

	k8sClient, err = client.NewWithWatch(k8sConfig, client.Options{Scheme: runtimeScheme})
	ExpectWithOffset(1, err).NotTo(HaveOccurred(), "Failed to create controller-runtime client")

	// The suite mutates cluster-scoped resources (Helm release, CRDs, feature
	// flag), so serialize it with every other E2E run on this hub.
	rawClient := k8sClient
	suiteLockUID, suiteLockOwner, stopHeartbeat := acquireGinkgoHubLock(rawClient)
	k8sClient = e2eGuardedClient(rawClient)
	e2eReleaseHubLock = true
	DeferCleanup(func() {
		stopHeartbeat()
		if e2eReleaseHubLock {
			releaseGinkgoHubLock(rawClient, suiteLockUID, suiteLockOwner)
		}
	})

	if testingOnOCP {
		By("deploying HyperShift operator on management cluster")
		cmd := e2eCommand("make", "e2e-deploy-hypershift")
		_, err = e2eRun(cmd)
		ExpectWithOffset(1, err).NotTo(HaveOccurred(), "Failed to deploy HyperShift operator")
	}

	By("installing external CRDs")
	cmd := e2eCommand("make", "apply-crds-for-e2e")
	_, err = e2eRun(cmd)
	ExpectWithOffset(1, err).NotTo(HaveOccurred(), "Failed to install external CRDs")

	// Stub CRDs for the synthetic host-mapping suite. Installed before Helm so
	// the operator discovers these APIs at startup and starts the mapping
	// controller. Kind refreshes only test-owned CRDs, and OCP creates each CRD
	// only when it is missing, so real BMH/HFC/Agent/Machine CRDs are never
	// overwritten. A foreign CRD makes the installer refuse to continue; that
	// must not block unrelated focused suites, so the suites that need these
	// APIs verify them in their own setup.
	By("installing host-mapping stub CRDs when missing")
	cmd = e2eCommand("make", "apply-host-reboot-crds-for-e2e")
	stubOutput, stubErr := e2eRun(cmd)
	if stubErr != nil {
		_, _ = fmt.Fprintf(GinkgoWriter,
			"host-mapping stub setup did not complete: %v\n%s\n", stubErr, stubOutput)
	}

	// Determine operator image and chart.
	// In CI, IMAGE_DPF_HCP_PROVISIONER_OPERATOR_CI is injected automatically via the
	// workflow dependencies block. For local testing, set it manually:
	//   export IMAGE_DPF_HCP_PROVISIONER_OPERATOR_CI=quay.io/your-org/your-image:tag
	operatorImage := os.Getenv("IMAGE_DPF_HCP_PROVISIONER_OPERATOR_CI")
	ExpectWithOffset(1, operatorImage).NotTo(BeEmpty(),
		"IMAGE_DPF_HCP_PROVISIONER_OPERATOR_CI must be set. "+
			"In CI this is injected automatically. "+
			"For local testing, export it with your operator image.")

	operatorChart := os.Getenv("OPERATOR_HELM_CHART")
	if operatorChart == "" {
		operatorChart = "helm/dpf-hcp-provisioner-operator"
	}
	_, _ = fmt.Fprintf(GinkgoWriter, "Using operator image: %s\n", operatorImage)
	_, _ = fmt.Fprintf(GinkgoWriter, "Using helm chart: %s\n", operatorChart)

	By("uninstalling any previous operator helm release")
	// Uninstall previous helm release (if exists) to ensure clean slate.
	uninstallCmd := e2eCommand("helm", "uninstall", "dpf-hcp-provisioner-operator",
		"--namespace", "dpf-hcp-provisioner-system", "--ignore-not-found", "--timeout=2m")
	_, _ = e2eRun(uninstallCmd) // Ignore errors - might not exist on first run

	// Wait for operator pods to be fully terminated
	By("waiting for operator pods to terminate")
	Eventually(func(g Gomega) {
		podList := &corev1.PodList{}
		err := k8sClient.List(context.Background(), podList,
			client.InNamespace("dpf-hcp-provisioner-system"),
			client.MatchingLabels{"app.kubernetes.io/name": "dpf-hcp-provisioner-operator"})

		// not found means cleanup completed
		if apierrors.IsNotFound(err) {
			return
		}
		g.Expect(err).NotTo(HaveOccurred(), "Failed to list operator pods")
		g.Expect(podList.Items).To(BeEmpty(), "Operator pods should be terminated")
	}, 30*time.Second, 1*time.Second).Should(Succeed())

	By("ensuring namespaces required by helm chart and tests exist")
	// The helm chart creates a Role in openshift-config — on OCP this namespace
	// exists, on kind we need to create it.
	for _, ns := range []string{"openshift-config", dpfOperatorConfigNamespace} {
		nsObj := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}
		if err := k8sClient.Create(context.Background(), nsObj); err != nil && !apierrors.IsAlreadyExists(err) {
			ExpectWithOffset(1, err).NotTo(HaveOccurred(), "Failed to create namespace %s", ns)
		}
	}

	By("deploying the operator via helm chart")
	helmArgs := []string{"upgrade", "--install",
		"dpf-hcp-provisioner-operator", operatorChart,
		"--create-namespace",
		"--namespace", "dpf-hcp-provisioner-system",
		"--set", fmt.Sprintf("image.repository=%s", imageRepository(operatorImage)),
	}

	// Use digest if available (CI), otherwise use tag (local dev)
	if digest := imageDigest(operatorImage); digest != "" {
		helmArgs = append(helmArgs, "--set", fmt.Sprintf("image.digest=%s", digest))
	} else {
		helmArgs = append(helmArgs, "--set", fmt.Sprintf("image.tag=%s", imageTag(operatorImage)))
	}

	helmArgs = append(helmArgs,
		"--set", "logLevel=debug",
		"--set", "provisionerConfig.disableMetalLB=true",
		"--wait", "--timeout", "5m",
	)

	// On kind, nodes have control-plane role, not master. Remove nodeSelector.
	if !testingOnOCP {
		helmArgs = append(helmArgs, "--set", "placement.target=custom")
	}

	cmd = e2eCommand("helm", helmArgs...)
	_, err = e2eRun(cmd)
	ExpectWithOffset(1, err).NotTo(HaveOccurred(), "Failed to deploy operator via helm")
})

var _ = AfterSuite(func() {
	// Don't undeploy the operator - leave resources for must-gather collection.
	// The AWS cluster will be deprovisioned anyway, so cleanup is not needed.
	// Resources are cleaned up between individual tests in AfterEach/AfterAll hooks.
	By("skipping operator cleanup to preserve resources for must-gather")
})
