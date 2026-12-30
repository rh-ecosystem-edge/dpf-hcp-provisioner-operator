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

package assisteddiscovery

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	dpfv1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/wait"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	controllerconfig "sigs.k8s.io/controller-runtime/pkg/config"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
)

const testInfraEnvName = "tenant-iso"

func TestAPIsServed(t *testing.T) {
	dpfVersion := dpfv1.GroupVersion
	mapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{dpfVersion, bmhGVK.GroupVersion()})
	for _, gvk := range []schema.GroupVersionKind{dpfVersion.WithKind("DPU"), dpfVersion.WithKind("DPUNode")} {
		mapper.Add(gvk, meta.RESTScopeNamespace)
	}
	if served, err := APIsServed(mapper); served || err != nil {
		t.Fatalf("missing BMH API: got served=%t, err=%v", served, err)
	}
	mapper.Add(bmhGVK, meta.RESTScopeNamespace)
	if served, err := APIsServed(mapper); !served || err != nil {
		t.Fatalf("installed APIs: got served=%t, err=%v", served, err)
	}
}

func TestDiscoveryHandoff(t *testing.T) {
	ctx := t.Context()
	scheme := runtime.NewScheme()
	mustSucceed(t, clientgoscheme.AddToScheme(scheme))
	mustSucceed(t, dpfv1.AddToScheme(scheme))
	crds := filepath.Join("..", "testdata", "crds")
	testEnv := &envtest.Environment{
		CRDs: []*apiextensionsv1.CustomResourceDefinition{bareMetalHostCRD()},
		CRDDirectoryPaths: []string{
			filepath.Join(crds, "provisioning.dpu.nvidia.com_dpus.yaml"),
			filepath.Join(crds, "provisioning.dpu.nvidia.com_dpunodes.yaml"),
		},
		ErrorIfCRDPathMissing: true,
	}
	cfg, err := testEnv.Start()
	mustSucceed(t, err)
	t.Cleanup(func() { mustSucceed(t, testEnv.Stop()) })

	admin, err := client.New(cfg, client.Options{Scheme: scheme})
	mustSucceed(t, err)
	helmConfig := asUser(cfg, "system:serviceaccount:dpf-hcp-provisioner-system:custom-operator")
	helmClient, err := client.New(helmConfig, client.Options{Scheme: scheme})
	mustSucceed(t, err)
	mustSucceed(t, EnsureLabelOwnership(ctx, helmClient))
	testLabelOwnership(t, admin, helmClient)

	// Reinstall the same policy as a Kustomize deployment would. The controller
	// gets its username from the API, independent of the deployed manifest name.
	managerConfig := asUser(cfg, "system:serviceaccount:dpf-hcp-provisioner-operator-system:dpf-hcp-provisioner-operator-controller-manager")
	managerClient, err := client.New(managerConfig, client.Options{Scheme: scheme})
	mustSucceed(t, err)
	mustSucceed(t, EnsureLabelOwnership(ctx, managerClient))
	waitForPolicyWriter(t, admin, managerClient)

	mgr, err := ctrl.NewManager(managerConfig, ctrl.Options{
		Scheme:                 scheme,
		HealthProbeBindAddress: "0",
		Metrics:                metricsserver.Options{BindAddress: "0"},
		// Each test run starts its own manager, including go test -count=N runs.
		Controller: controllerconfig.Controller{SkipNameValidation: ptr.To(true)},
	})
	mustSucceed(t, err)
	recorder := record.NewFakeRecorder(100)
	r := &Reconciler{Client: mgr.GetClient(), APIReader: mgr.GetAPIReader(), Recorder: recorder}
	mustSucceed(t, r.SetupWithManager(mgr))
	runCtx, cancel := context.WithCancel(ctx)
	managerDone := make(chan error, 1)
	go func() { managerDone <- mgr.Start(runCtx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-managerDone:
			mustSucceed(t, err)
		case <-time.After(10 * time.Second):
			t.Error("controller manager did not stop")
		}
	})

	node := testNode()
	first, second := testDPU("dpu-a", "card-a"), testDPU("dpu-b", "card-b")
	mustSucceed(t, admin.Create(ctx, node))
	mustSucceed(t, admin.Create(ctx, first))
	first.Status.Conditions = readyCondition(metav1.ConditionTrue)
	mustSucceed(t, admin.Status().Update(ctx, first))
	mustSucceed(t, admin.Create(ctx, second))
	second.Status.Phase = dpfv1.DPUReady
	second.Status.Conditions = readyCondition(metav1.ConditionFalse)
	mustSucceed(t, admin.Status().Update(ctx, second))

	host := enrolledHost("two-card-host")
	mustSucceed(t, admin.Create(ctx, host))
	key := client.ObjectKeyFromObject(host)
	eventCtx, stop := context.WithTimeout(ctx, 10*time.Second)
	defer stop()
	waiting := false
	for !waiting {
		select {
		case notification := <-recorder.Events:
			waiting = strings.Contains(notification, "WaitingForDPUs") && strings.Contains(notification, "dpu-b to report Ready=True")
		case <-eventCtx.Done():
			t.Fatal("controller did not observe the second card as not Ready")
		}
	}
	mustSucceed(t, admin.Get(ctx, key, host))
	if _, present := host.GetLabels()[infraEnvLabel]; present {
		t.Fatal("host received the InfraEnv label while one DPU reported Ready=False")
	}

	second.Status.Conditions = readyCondition(metav1.ConditionTrue)
	mustSucceed(t, admin.Status().Update(ctx, second))
	mustSucceed(t, wait.PollUntilContextTimeout(ctx, 50*time.Millisecond, 10*time.Second, true, func(ctx context.Context) (bool, error) {
		if err := admin.Get(ctx, key, host); err != nil {
			return false, err
		}
		return host.GetLabels()[infraEnvLabel] == testInfraEnvName &&
			host.GetAnnotations()[releasedAnnotation] == testInfraEnvName, nil
	}))
}

func testLabelOwnership(t *testing.T, admin, writer client.Client) {
	t.Helper()
	ctx := t.Context()
	waitForPolicyWriter(t, admin, writer)

	legacy := newBareMetalHost()
	legacy.SetNamespace("default")
	legacy.SetName("legacy")
	legacy.SetLabels(map[string]string{infraEnvLabel: "existing"})
	mustSucceed(t, admin.Create(ctx, legacy))
	legacy.SetAnnotations(map[string]string{infraEnvAnnotation: "existing"})
	if err := admin.Update(ctx, legacy); err == nil || !strings.Contains(err.Error(), "enroll an unlabeled") {
		t.Fatalf("expected enrollment of an already labeled host to be denied, got %v", err)
	}

	enrolled := enrolledHost("policy-host")
	mustSucceed(t, admin.Create(ctx, enrolled))
	enrolled.SetLabels(map[string]string{infraEnvLabel: testInfraEnvName})
	annotations := enrolled.GetAnnotations()
	annotations[releasedAnnotation] = testInfraEnvName
	enrolled.SetAnnotations(annotations)
	if err := admin.Update(ctx, enrolled, client.DryRunAll); err == nil || !strings.Contains(err.Error(), "provisioner owns") {
		t.Fatalf("expected the policy to deny the unrelated writer, got %v", err)
	}
	missingMarker := enrolled.DeepCopy()
	annotations = missingMarker.GetAnnotations()
	delete(annotations, releasedAnnotation)
	missingMarker.SetAnnotations(annotations)
	if err := writer.Update(ctx, missingMarker, client.DryRunAll); err == nil || !strings.Contains(err.Error(), "provisioner owns") {
		t.Fatalf("expected even the controller to need the marker, got %v", err)
	}
	mustSucceed(t, writer.Update(ctx, enrolled))

	// A BMAC metadata, spec or status update must remain possible after release.
	enrolled.SetFinalizers([]string{"test.example/finalizer"})
	mustSucceed(t, unstructured.SetNestedField(enrolled.Object, "assisted", "spec", "customDeploy", "method"))
	mustSucceed(t, admin.Update(ctx, enrolled))
	mustSucceed(t, unstructured.SetNestedField(enrolled.Object, "provisioning", "status", "provisioning", "state"))
	mustSucceed(t, admin.Status().Update(ctx, enrolled))

	retarget := enrolled.DeepCopy()
	annotations = retarget.GetAnnotations()
	annotations[dpuNodeAnnotation] = "default/another-server"
	retarget.SetAnnotations(annotations)
	if err := admin.Update(ctx, retarget); err == nil || !strings.Contains(err.Error(), "fixed after Assisted discovery") {
		t.Fatalf("expected a change of identity after release to be denied, got %v", err)
	}

	mustSucceed(t, admin.Delete(ctx, enrolled))
	key := client.ObjectKeyFromObject(enrolled)
	mustSucceed(t, admin.Get(ctx, key, enrolled))
	enrolled.SetFinalizers(nil)
	mustSucceed(t, admin.Update(ctx, enrolled))
	if err := admin.Get(ctx, key, enrolled); !apierrors.IsNotFound(err) {
		t.Fatalf("expected normal deletion after finalizer removal, got %v", err)
	}

	cancelled := enrolledHost("cancelled")
	mustSucceed(t, admin.Create(ctx, cancelled))
	cancelled.SetAnnotations(nil)
	mustSucceed(t, admin.Update(ctx, cancelled))
}

func waitForPolicyWriter(t *testing.T, admin, writer client.Client) {
	t.Helper()
	ctx := t.Context()
	// Admission caches policy and binding changes asynchronously.
	mustSucceed(t, wait.PollUntilContextTimeout(ctx, 100*time.Millisecond, 10*time.Second, true, func(ctx context.Context) (bool, error) {
		early := enrolledHost("early")
		early.SetLabels(map[string]string{infraEnvLabel: testInfraEnvName})
		if err := admin.Create(ctx, early, client.DryRunAll); err == nil || !strings.Contains(err.Error(), "enroll an unlabeled") {
			return false, nil
		}
		const probeName = "policy-probe"
		probe := enrolledHost(probeName)
		err := admin.Get(ctx, client.ObjectKeyFromObject(probe), probe)
		if apierrors.IsNotFound(err) {
			mustSucceed(t, admin.Create(ctx, enrolledHost(probeName)))
			return false, nil
		}
		if err != nil {
			return false, err
		}
		probe.SetLabels(map[string]string{infraEnvLabel: testInfraEnvName})
		annotations := probe.GetAnnotations()
		annotations[releasedAnnotation] = testInfraEnvName
		probe.SetAnnotations(annotations)
		return writer.Update(ctx, probe, client.DryRunAll) == nil, nil
	}))
}

func enrolledHost(name string) *unstructured.Unstructured {
	host := newBareMetalHost()
	host.SetNamespace("default")
	host.SetName(name)
	host.SetAnnotations(map[string]string{infraEnvAnnotation: testInfraEnvName, dpuNodeAnnotation: "default/server"})
	return host
}

func asUser(cfg *rest.Config, username string) *rest.Config {
	config := rest.CopyConfig(cfg)
	// RBAC is intentionally permissive here so the test exercises admission
	// decisions based on the username with identical permissions.
	config.Impersonate = rest.ImpersonationConfig{
		UserName: username,
		Groups:   []string{"system:authenticated", "system:masters"},
	}
	return config
}

func bareMetalHostCRD() *apiextensionsv1.CustomResourceDefinition {
	preserve := apiextensionsv1.JSONSchemaProps{Type: "object", XPreserveUnknownFields: ptr.To(true)}
	return &apiextensionsv1.CustomResourceDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("baremetalhosts.%s", bmhGVK.Group)},
		Spec: apiextensionsv1.CustomResourceDefinitionSpec{
			Group: bmhGVK.Group,
			Scope: apiextensionsv1.NamespaceScoped,
			Names: apiextensionsv1.CustomResourceDefinitionNames{Plural: "baremetalhosts", Kind: bmhGVK.Kind},
			Versions: []apiextensionsv1.CustomResourceDefinitionVersion{{
				Name: bmhGVK.Version, Served: true, Storage: true,
				Subresources: &apiextensionsv1.CustomResourceSubresources{Status: &apiextensionsv1.CustomResourceSubresourceStatus{}},
				Schema: &apiextensionsv1.CustomResourceValidation{OpenAPIV3Schema: &apiextensionsv1.JSONSchemaProps{
					Type: "object", Properties: map[string]apiextensionsv1.JSONSchemaProps{"spec": preserve, "status": preserve},
				}},
			}},
		},
	}
}

func mustSucceed(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
