package e2e

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	bmov1alpha1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	dpuprovisioningv1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	utilrand "k8s.io/apimachinery/pkg/util/rand"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/config"

	operatorv1alpha1 "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/api/v1alpha1"
)

type lceConfig struct {
	dpfNamespace  string
	testNamespace string
	timeout       time.Duration
	interval      time.Duration
	runID         string
	realDPU       string
	realDevice    string
	realBMH       string
	realCluster   string
	realNode      string
}

func lceLoadConfig(t *testing.T) lceConfig {
	t.Helper()
	cfg := lceConfig{
		dpfNamespace:  lceEnvOrDefault("LIVE_E2E_DPF_NAMESPACE", "dpf-operator-system"),
		testNamespace: lceEnvOrDefault("LIVE_E2E_TEST_NAMESPACE", "dpf-customer-e2e"),
		timeout:       5 * time.Minute,
		interval:      2 * time.Second,
		runID:         lceSanitizeRunID(lceEnvOrDefault("LIVE_E2E_RUN_ID", utilrand.String(5))),
		realDPU:       os.Getenv("LIVE_E2E_REAL_DPU"),
		realDevice:    os.Getenv("LIVE_E2E_REAL_DEVICE"),
		realBMH:       os.Getenv("LIVE_E2E_REAL_BMH"),
		realCluster:   os.Getenv("LIVE_E2E_REAL_CLUSTER"),
		realNode:      os.Getenv("LIVE_E2E_REAL_NODE"),
	}
	if value := os.Getenv("LIVE_E2E_TIMEOUT"); value != "" {
		parsed, err := time.ParseDuration(value)
		if err != nil {
			t.Fatalf("invalid LIVE_E2E_TIMEOUT %q: %v", value, err)
		}
		cfg.timeout = parsed
	}
	if value := os.Getenv("LIVE_E2E_INTERVAL"); value != "" {
		parsed, err := time.ParseDuration(value)
		if err != nil {
			t.Fatalf("invalid LIVE_E2E_INTERVAL %q: %v", value, err)
		}
		cfg.interval = parsed
	}
	return cfg
}

func lceEnvOrDefault(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func lceSanitizeRunID(value string) string {
	var out strings.Builder
	for _, r := range value {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			out.WriteRune(r)
		}
	}
	if out.Len() == 0 {
		return utilrand.String(5)
	}
	result := strings.ToLower(out.String())
	if len(result) > 16 {
		result = result[:16]
	}
	return result
}

func lceNewClient(t *testing.T) client.WithWatch {
	t.Helper()
	scheme := runtime.NewScheme()
	for name, add := range map[string]func(*runtime.Scheme) error{
		"client-go": clientgoscheme.AddToScheme,
		"metal3":    bmov1alpha1.AddToScheme,
		"dpf":       dpuprovisioningv1.AddToScheme,
		"operator":  operatorv1alpha1.AddToScheme,
	} {
		if err := add(scheme); err != nil {
			t.Fatalf("add %s scheme: %v", name, err)
		}
	}
	cfg, err := config.GetConfig()
	if err != nil {
		t.Fatalf("load kubeconfig: %v", err)
	}
	c, err := client.NewWithWatch(cfg, client.Options{Scheme: scheme})
	if err != nil {
		t.Fatalf("create client: %v", err)
	}
	return c
}

func lceRequireOptIn(t *testing.T) {
	t.Helper()
	if os.Getenv("LIVE_E2E_ENABLED") != lceTrue {
		t.Skip("set LIVE_E2E_ENABLED=true to run the live-hub customer-flow tests")
	}
}

func lceRequireCleanupOptIn(t *testing.T) {
	t.Helper()
	if os.Getenv("LIVE_E2E_CLEANUP_ENABLED") != lceTrue {
		t.Skip("set LIVE_E2E_CLEANUP_ENABLED=true to remove all live-hub test runs")
	}
}

func TestCustomerFlowLive(t *testing.T) {
	lceRequireOptIn(t)
	cfg := lceLoadConfig(t)
	rawClient := lceNewClient(t)
	// The lock is hub-wide because dpuHostMappingEnabled is cluster-scoped.
	// Acquire it before any cleanup so a second invocation cannot touch the
	// active run's fixtures or state.
	lockUID, lockOwner, stopHeartbeat := lceAcquireLock(t, cfg, rawClient)
	c := e2eGuardedClient(rawClient)
	initialized := false
	t.Cleanup(func() {
		defer stopHeartbeat()
		if !initialized {
			stopHeartbeat()
			lceReleaseLock(t, rawClient, lockUID, lockOwner, false)
			return
		}
		// Restore the snapshot and clean fixtures while the heartbeat still
		// holds the lease. Stop renewal only after the last protected write.
		if lceRestoreState(t, cfg, c, true, false) {
			lceCleanupStale(t, cfg, c, false, false)
			stopHeartbeat()
			lceReleaseLock(t, rawClient, lockUID, lockOwner, false)
		} else {
			stopHeartbeat()
		}
	})
	// Only touch this run's objects. A second live invocation must not delete
	// another active run's fixtures; use the explicit cleanup target for that.
	lceCleanupStale(t, cfg, c, false, false)
	lceInitState(t, cfg, c)
	initialized = true

	t.Run("ExplicitBMHAssociation", func(t *testing.T) {
		lceTestExplicitBMHAssociation(t, cfg, c)
	})
	t.Run("FirmwareFallbackAndAmbiguity", func(t *testing.T) {
		lceTestFirmwareFallbackAndAmbiguity(t, cfg, c)
	})
	t.Run("CustomerReleaseAndTenantAttribution", func(t *testing.T) {
		lceTestCustomerReleaseAndTenantAttribution(t, cfg, c)
	})
	t.Run("RealMappingReadOnly", func(t *testing.T) {
		lceTestRealMappingReadOnly(t, cfg, c)
	})
}

func lceAssertDPUSetSafety(t *testing.T, cfg lceConfig, c client.Client) {
	t.Helper()
	sets := &dpuprovisioningv1.DPUSetList{}
	if err := c.List(context.Background(), sets, client.InNamespace(cfg.dpfNamespace)); err != nil {
		t.Fatalf("list DPUSets: %v", err)
	}
	testLabels := labels.Set{lceSuiteLabel: lceSuiteValue, lceRunLabel: cfg.runID}
	for _, set := range sets.Items {
		if set.Spec.DPUNodeSelector == nil {
			t.Fatalf("DPUSet %s selects every DPUNode; refusing to create test DPUNodes", set.Name)
		}
		selector, err := metav1.LabelSelectorAsSelector(set.Spec.DPUNodeSelector)
		if err != nil {
			t.Fatalf("DPUSet %s has an invalid DPUNodeSelector: %v", set.Name, err)
		}
		if selector.Empty() {
			t.Fatalf("DPUSet %s has an empty DPUNodeSelector; refusing to create test DPUNodes", set.Name)
		}
		if selector.Matches(testLabels) {
			t.Fatalf("DPUSet %s would select the test DPUNodes; refusing to create them", set.Name)
		}
		requirements, _ := selector.Requirements()
		for _, requirement := range requirements {
			if requirement.Key() == "operator.dpu.nvidia.com/dpf-version" {
				t.Fatalf("DPUSet %s selects on the DPF-managed version label; refusing to create test DPUNodes", set.Name)
			}
		}
	}
}

func lceMappingName(device string) string {
	return device
}

func lceCondition(obj *operatorv1alpha1.DPUHostMapping, conditionType string) *metav1.Condition {
	for i := range obj.Status.Conditions {
		if obj.Status.Conditions[i].Type == conditionType {
			return &obj.Status.Conditions[i]
		}
	}
	return nil
}
