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
	"fmt"

	dpfv1 "github.com/nvidia/doca-platform/api/provisioning/v1alpha1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/util/sets"
)

func allDPUsReady(node *dpfv1.DPUNode, dpus []dpfv1.DPU) (bool, string) {
	byDevice := make(map[string][]*dpfv1.DPU, len(node.Spec.DPUs))
	for i := range dpus {
		dpu := &dpus[i]
		if dpu.Namespace == node.Namespace && dpu.Spec.DPUNodeName == node.Name && dpu.DeletionTimestamp.IsZero() {
			device := dpu.Spec.DPUDeviceName
			byDevice[device] = append(byDevice[device], dpu)
		}
	}

	seen := sets.New[string]()
	for _, device := range node.Spec.DPUs {
		if device.Name == "" || seen.Has(device.Name) {
			return false, fmt.Sprintf("DPUNode %s/%s must list each expected card exactly once.", node.Namespace, node.Name)
		}
		seen.Insert(device.Name)
		matches := byDevice[device.Name]
		switch len(matches) {
		case 0:
			return false, fmt.Sprintf("Waiting for a DPU for device %s.", device.Name)
		case 1:
			dpu := matches[0]
			if !dpuReady(dpu) {
				return false, fmt.Sprintf("Waiting for DPU %s/%s to report Ready=True.", dpu.Namespace, dpu.Name)
			}
		default:
			return false, fmt.Sprintf("Multiple live DPUs reference device %s on DPUNode %s/%s.", device.Name, node.Namespace, node.Name)
		}
	}
	return true, ""
}

func dpuReady(dpu *dpfv1.DPU) bool {
	return meta.IsStatusConditionTrue(dpu.Status.Conditions, string(dpfv1.DPUCondReady))
}
