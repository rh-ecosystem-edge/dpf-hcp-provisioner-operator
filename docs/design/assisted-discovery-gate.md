# Gate Assisted discovery on DPU readiness

The provisioner adds the Assisted InfraEnv label to an enrolled BareMetalHost after every DPU listed on its DPUNode reports the `Ready=True` condition. Assisted then stages the image for that host through its normal flow.

## Enroll a host

Verify that the DPUNode's `spec.dpus` lists every BlueField card in the server. Add these annotations to the server's BareMetalHost. The InfraEnv name belongs to the BareMetalHost's namespace. The DPUNode reference includes its namespace.

```yaml
metadata:
  annotations:
    host.dpu.hcp.io/infra-env: tenant-discovery
    host.dpu.hcp.io/dpu-node: dpf-operator-system/server-1
```

For SiteConfig, select a custom node template that emits these annotations and omits the standard `infraenvs.agent-install.openshift.io` label. Keep the controller-owned label and release marker out of the GitOps field set. Use the upstream guide to customize the node template. [SiteConfig custom node bundles](https://github.com/stolostron/siteconfig/blob/6cc0aa0b55c222d51f68ca5f68329bb717106208/config/samples/assisted-installer/custom-node-network/README.md#L16-L56)

## Readiness and handoff

The controller resolves each entry in `DPUNode.spec.dpus` to a single live DPU whose `spec.dpuNodeName` and `spec.dpuDeviceName` match. An empty list, a missing DPU, or an ambiguous match leaves the host waiting. The only readiness signal for each matching DPU is the `Ready=True` condition in `status.conditions`. Assisted handles InfraEnv and image readiness.

Use `kubectl describe baremetalhost <name> -n <namespace>` to see `WaitingForDPUs` or `DiscoveryReleased` events. The release writes the standard label and the `host.dpu.hcp.io/discovery-released` marker together. A Kubernetes admission policy reserves both fields for the operator's service account on enrolled hosts.

The provisioner checks for the BareMetalHost and DPF APIs at startup. If the APIs are installed later, restart the operator. Before enrolling hosts through GitOps, verify that the `dpf-hcp-provisioner-assisted-discovery` policy and binding are present and that an ordinary writer's dry-run attempt to enroll a labeled BareMetalHost is denied.

## Cancellation and reuse

Before handoff, cancel enrollment by removing `host.dpu.hcp.io/infra-env`. After handoff, leave the label in place for Assisted and Metal3 to finish their normal lifecycle. To reuse the server, complete deprovisioning, retire the old Assisted and Machine records, verify the server is sanitized, and enroll a fresh BareMetalHost. Use a target OpenShift and Ironic build whose host boot and power behavior has been verified for the server's DPUs. [Single-hub Zero Trust design](https://github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/pull/407)
