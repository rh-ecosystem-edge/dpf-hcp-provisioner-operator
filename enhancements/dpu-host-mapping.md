# DPU-to-host mapping

Updating a BlueField can interrupt network access for the x86 worker that uses it. Before starting a disruptive update, the hub administrator identifies the affected server and asks the tenant administrator to drain the worker. DPF knows the card, but the tenant administrator needs the cluster and Node names.

In the [single-hub deployment](single-hub-zero-trust.md), the proposed `DPUHostMapping` connects those names. The hub administrator can look up a card on the ACM **DPUs** page or run `kubectl get dhm -A -o wide`. The mapping operator does not select workers for a NodePool, block provisioning, drain workers, release holds or reboot servers.

## Reading a mapping

The operator creates one `DPUHostMapping` per `DPUDevice`. The device owns the mapping and gives it its name and namespace. The **Mode** column shows `DPUDevice.status.dpuMode` (`nic` or `dpu`) even before provisioning. Mode does not affect matching.

In this example, a new BlueField bundle is available for a card in `server-1`. The tenant administrator must drain **`worker-3` in `tenant-a`**, not `dpu-node-7`.

```yaml
apiVersion: provisioning.dpu.hcp.io/v1alpha1
kind: DPUHostMapping
metadata:
  namespace: dpf-operator-system
  name: mt25066004c7
spec:
  dpuDeviceName: mt25066004c7
status:
  # Card and current installation
  serial: MT25066004C7
  dpuMode: dpu
  dpuNodeName: dpu-node-7
  dpuName: dpu-node-7-mt25066004c7
  dpuPhase: Ready
  # Server and tenant worker
  bareMetalHostRef:
    apiVersion: metal3.io/v1alpha1
    kind: BareMetalHost
    namespace: hardware
    name: server-1
  cluster: tenant-a
  tenantNodeName: worker-3
  conditions:
    - type: Mapped
      status: "True"
      reason: Synced
      message: host server-1 is node worker-3 in cluster tenant-a
      lastTransitionTime: "2026-06-01T12:00:00Z"
    - type: ReprovisionPending
      status: "True"
      reason: OutdatedBFB
      message: A new BlueField bundle is available
      lastTransitionTime: "2026-06-02T09:00:00Z"
    - type: ProvisioningOnHold
      status: "False"
      reason: NoHold
      message: ""
      lastTransitionTime: "2026-06-01T12:00:00Z"
    - type: RebootRequired
      status: "False"
      reason: NoRebootRequested
      message: ""
      lastTransitionTime: "2026-06-01T12:00:00Z"
```

`status.bareMetalHostRef` identifies the matched `BareMetalHost` (BMH) by namespace and name. `status.cluster` and `status.tenantNodeName` identify the tenant cluster and its x86 worker.

A `DPUDevice` represents the card. A `DPU` represents its current installation. Before installation and between deletion and replacement, `dpuName` and `dpuPhase` are absent. The mapping survives and the operator updates the installation details when the new `DPU` appears.

## Finding the server

The mapping controller uses the same server association as [provisioning](single-hub-zero-trust.md#server-grouping). It reads Metal3 resources from the hub using the controller’s Kubernetes credentials.

1. **Use the explicit association first.** For a card listed in `DPUNode.spec.dpus`, look for a BMH whose `host.dpu.hcp.io/dpu-node` annotation is the `<namespace>/<name>` of that node. For example, `hardware/server-1` can specify `host.dpu.hcp.io/dpu-node: dpf-operator-system/dpu-node-7`. Use that BMH for every listed card, even before serial numbers or firmware inventory are available. Never override it with an inventory match.
2. **Otherwise match the card by serial.** The `DPUDevice` must be `Ready` and report a serial in `status.serialNumber`. Consider only BMHs without the annotation. Read the Metal3 `HostFirmwareComponents` (HFC) with the same name and namespace as each BMH and verify that its owner UID matches the current BMH. Compare the card’s serial with the suffix of each `nic:` entry in `status.components[].component`. Trim whitespace and compare the entire serial case-insensitively. For example, `nic:MT25066004C7` matches the card above. Ironic can substitute a resource ID when a serial is missing, so require a full match against the serial DPF observed on the card. Exactly one BMH must match.

A BMH with an empty annotation or a reference to a missing node is ineligible for serial matching until the administrator corrects or removes the annotation. If two BMHs claim one node, two nodes claim one card, or inventory points to multiple servers for the same node, the controller reports `Ambiguous` and clears the affected host and worker references. With inventory alone, each card needs its own match. Verify the group against the physical server before any chassis-wide action.

Metal3 publishes Ironic’s cached firmware inventory during registration when components are available. Reconcile when the BMH, HFC, `DPUNode` or `DPUDevice` changes. If the inventory is missing or incomplete, verify the card grouping and set the BMH annotation explicitly.

## Moving or replacing a card

The hub administrator maintains the card grouping after a hardware change. Ironic can retain a removed card’s serial in its firmware cache. Rereading HFC or removing a BMH annotation does not refresh that cache. If both eligible hosts report the serial, the mapping becomes `Ambiguous`. If only the old host reports it, the mapping can still show `Synced` for the wrong worker.

1. Follow the [drain procedure](#when-to-drain) for affected workers before moving or replacing the card.
2. After the change, verify the installed cards on each affected server and update `DPUNode.spec.dpus`. Keep the BMH annotation if the server still corresponds to the same DPUNode.
3. Check `HFC.status.components` on both hosts. A moved card’s serial should appear only on the new host. For a replacement, check that the new serial has replaced the old one.
4. Correct or remove obsolete BMH annotations. Removing `host.dpu.hcp.io/dpu-node` makes that BMH eligible for serial matching again. If inventory is stale, explicitly annotate the verified host for each affected DPUNode.
5. Run `kubectl get dhm -A -o wide` and verify the host, cluster and worker for each affected card before using the mapping to plan further maintenance.

## How the operator finds the worker

After either lookup identifies a BMH, the remaining steps are the same.

1. **Tenant.** The operator finds one Assisted Installer `Agent` in the BMH’s namespace with the label `agent-install.openshift.io/bmh=<BMH name>`. `Agent.spec.clusterDeploymentName.name` gives the tenant cluster name. `DPU.spec.cluster.name` identifies the DPU management cluster instead.
2. **Worker.** The Agent’s `agentMachineRef` label and `agentMachineRefNamespace` annotation identify the same AgentMachine as the Cluster API Machine’s `spec.infrastructureRef`. The operator matches these references by namespace and name. It reads the worker name from `Machine.status.nodeRef.name`. Exactly one active Agent and one active Machine must share the reference. If the Machine has a provider ID, it must match `agent://<Agent name>`.

The mapping is informational. The operator matches the AgentMachine reference without fetching the object. During reassignment, the Agent and Machine can temporarily show an old association. When replacing or reusing a BMH, retire stale installation records and confirm the current tenant and worker before using the mapping for maintenance.

The controller indexes the cached references and reconciles each affected card separately. A change to a shared reference can affect more than one host. Feature toggles and recovery from cache lookup errors can trigger a full pass.

## When the mapping is incomplete

`Mapped=True` (`Synced`) means the operator found the tenant cluster and worker through the links above. A server can have a known BMH and no tenant yet. If the worker link breaks, the operator clears `status.tenantNodeName` and retains known references. Run `kubectl describe dhm` to see the reason on the `Mapped` condition:

- `Mapped=False`, reason `Unmapped`: there is no explicit association and no usable serial match.
- Other `Mapped=False` reasons are `Ambiguous` (conflicting host, card, Agent or Machine associations), `AgentMissing` (no matching Agent) and `Invalid` (a broken reference).
- `Mapped=Unknown` means the Agent has no cluster assignment (`AgentUnbound`) or the Machine has no Node yet (`NodeJoining`).

The console groups cards without a tenant under **Unattributed DPUs**. An empty Node does not mean the server is unused. Before disruptive work, identify the worker another way and arrange a drain, or independently confirm that the server is unused.

## When to drain

In zero-trust mode, DPF cannot drain the tenant’s worker. This deployment uses `OnDelete` and `nodeEffect.hold: true`.

- **Reprovisioning.** `ReprovisionPending=True` means the installation is outdated. The tenant administrator drains the worker **before the hub administrator deletes the `DPU`**. Deletion can interrupt traffic before the replacement reaches a hold.
- **Disruptive service update.** The tenant administrator drains the worker before the hub administrator applies a `DPUDeployment` change that can interrupt traffic. DPF can put the update on hold without deleting the `DPU`.

`ProvisioningOnHold=True` means DPF is waiting at the node-effect hold. The hub administrator confirms the drain before releasing the hold on the linked `DPUNodeMaintenance`. `False` does not mean a drain is unnecessary. A malformed hold annotation gives `Unknown` with reason `HoldError`.

Holds and external reboot requests belong to the `DPUNode`. They remain visible on its device mappings even when the tenant is unknown. A `DPUNode` with no `DPUDevice` has no mapping.

## Reboots

This design uses `spec.nodeRebootMethod.script` on the `DPUNode`. DPF distinguishes between two ways to handle a host reboot here:

- **External (`external`):** The hub administrator or separate automation performs the reboot. `RebootRequired=True` means DPF is waiting for the operation in `DPUNode.status.rebootMethod`. Acknowledge it only after verifying completion. Do not wait for this request to drain the worker.
- **Scripted (`script`):** DPF runs the configured script automatically. Before cycling chassis power, the script must confirm that every Arm OS on the server has shut down, including those on cards that are not being updated.

The [proposed Ironic change](single-hub-zero-trust.md#getting-hosts-onto-dpus) would allow routine host restarts without interrupting DPU power. A DPF `PowerCycle` still requires a physical power cycle. For an example of how to shut down the Arms before a chassis power cycle, see [openshift-dpf #529](https://github.com/rh-ecosystem-edge/openshift-dpf/pull/529).

`RebootFailed=True` reports DPF's `status.rebootStatus.phase: Failed` on the card's DPU. It clears when DPF retries the reboot.

The tenant administrator uncordons the worker only after maintenance is complete, all affected cards are ready and the worker’s network path has been verified.

## Hub access

The hub must serve the DPF, Metal3, Assisted Agent and Cluster API Machine resources when the mapping controller starts. The `HostFirmwareComponents` API is required at startup and supplies the serial fallback. The operator uses hub credentials. If a required API disappears, verify the current association independently before acting on an existing mapping.

The console watches mappings across namespaces. The hub administrator grants the plugin’s viewer role with a `ClusterRoleBinding`. Readers can see all tenants. Restrict writes to the BMH association and `DPUNode.spec.dpus` because both affect worker attribution.
