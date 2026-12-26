package main

import (
	"testing"

	provisioningv1alpha1 "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/api/v1alpha1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestSetHostMapping(t *testing.T) {
	ctx := t.Context()
	c := fake.NewClientBuilder().WithScheme(scheme).Build()
	if err := setHostMapping(ctx, c, false); !apierrors.IsNotFound(err) {
		t.Fatalf("expected missing config to be reported, got %v", err)
	}

	cfg := &provisioningv1alpha1.DPFHCPProvisionerConfig{}
	cfg.Name = provisioningv1alpha1.DefaultConfigName
	cfg.Spec.DisableMetalLB = true
	cfg.Spec.BlueFieldOCPLayerRepo = "example.org/custom"
	if err := c.Create(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	for _, enabled := range []bool{false, true} {
		if err := setHostMapping(ctx, c, enabled); err != nil {
			t.Fatal(err)
		}
		var got provisioningv1alpha1.DPFHCPProvisionerConfig
		if err := c.Get(ctx, client.ObjectKeyFromObject(cfg), &got); err != nil {
			t.Fatal(err)
		}
		if flag := got.Spec.DPUHostMappingEnabled; flag == nil || *flag != enabled {
			t.Fatalf("expected mapping enabled=%t, got %+v", enabled, got.Spec)
		}
		if !got.Spec.DisableMetalLB || got.Spec.BlueFieldOCPLayerRepo != cfg.Spec.BlueFieldOCPLayerRepo {
			t.Fatalf("unrelated settings changed: %+v", got.Spec)
		}
	}
}
