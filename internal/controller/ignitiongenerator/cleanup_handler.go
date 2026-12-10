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

	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	provisioningv1alpha1 "github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/api/v1alpha1"
)

// CleanupHandler deletes a DPFHCPProvisioner's ignition ConfigMaps. They live
// in the DPFOperatorConfig namespace, so owner refs can't do it.
type CleanupHandler struct {
	client client.Client
}

// NewCleanupHandler creates a new ignition ConfigMap cleanup handler.
func NewCleanupHandler(c client.Client) *CleanupHandler {
	return &CleanupHandler{client: c}
}

// Name returns the handler name for logging.
func (h *CleanupHandler) Name() string {
	return "ignition-configmaps"
}

// Cleanup deletes every ignition ConfigMap the CR made.
func (h *CleanupHandler) Cleanup(ctx context.Context, cr *provisioningv1alpha1.DPFHCPProvisioner) (ctrl.Result, error) {
	deleted, err := DeleteOwnedConfigMaps(ctx, h.client, cr)
	if err != nil {
		return ctrl.Result{}, err
	}
	logf.FromContext(ctx).Info("Deleted ignition ConfigMaps", "handler", h.Name(), "count", deleted)
	return ctrl.Result{}, nil
}
