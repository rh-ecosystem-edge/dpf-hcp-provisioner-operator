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
  host: server-1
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

`status.host` is the server’s display name. `status.bareMetalHostRef` identifies the matched `BareMetalHost` (BMH) by namespace and name. `status.cluster` and `status.tenantNodeName` identify the tenant cluster and its x86 worker.

A `DPUDevice` represents the card. A `DPU` represents its current installation. Before installation and between deletion and replacement, `dpuName` and `dpuPhase` are absent. The mapping survives and the operator updates the installation details when the new `DPU` appears.

## How the operator finds the worker

1. **Server.** Once the `DPUDevice` is `Ready`, the operator matches `status.serialNumber` against the serials recorded on each BMH. Exactly one BMH must match. Discovering a card does not trigger a BMC scan.
2. **Tenant.** The operator finds one Assisted Installer `Agent` in the BMH’s namespace with the label `agent-install.openshift.io/bmh=<BMH name>`. `Agent.spec.clusterDeploymentName.name` gives the tenant cluster name. `DPU.spec.cluster.name` identifies the DPU management cluster instead.
3. **Worker.** The operator follows the Agent’s reference to an `AgentMachine`, checks that it refers back to the Agent, and reads the owning Cluster API `Machine`. Its `status.nodeRef.name` identifies the worker. ACM registration alone does not supply these records.

**Multiple cards.** Each card must match by its own serial. If only one of two serials appears in the inventory, only that card matches the server. If both match but belong to different `DPUNode` objects, both mappings still identify the server. Correct the grouping before maintenance: DPF needs all the server’s cards on one `DPUNode` to coordinate a reboot.

**Agent override.** The hub administrator can set `host.dpu.hcp.io/agent: <namespace>/<name>` on a `DPUNode`. The operator uses that Agent for every device in `spec.dpus`, bypassing the serial lookup but still checking the tenant and Machine links. `host` can come from the Agent’s BMH label, but `bareMetalHostRef` stays empty. An invalid override or missing Agent does not fall back to automatic matching.

## When the mapping is incomplete

`Mapped=True` (`Synced`) means the operator found the tenant cluster and worker through the links above or the Agent override. A server can have a known BMH and no tenant yet. If the worker link breaks, the operator clears `status.tenantNodeName` and retains known references. Run `kubectl describe dhm` to see the reason on the `Mapped` condition:

- `Mapped=False`, reason `Unmapped`: automatic matching requires a `DPUDevice` with `Ready=True`, a serial in `status.serialNumber`, and a BMH that lists that serial. If any of these is missing, the operator reports `Unmapped`.
- Other `Mapped=False` reasons are `Ambiguous` (multiple matching hosts or Agents), `AgentMissing` (no matching Agent) and `Invalid` (a broken reference or invalid override).
- `Mapped=Unknown` means the Agent has no cluster assignment (`AgentUnbound`) or the Machine has no Node yet (`NodeJoining`).

The console groups cards without a tenant under **Unattributed DPUs**. An empty Node does not mean the server is unused. Before disruptive work, identify the worker another way and arrange a drain, or independently confirm that the server is unused.

## When to drain

In zero-trust mode, DPF cannot drain the tenant’s worker. This deployment uses `OnDelete` and `nodeEffect.hold: true`.

- **Reprovisioning.** `ReprovisionPending=True` means the installation is outdated. The tenant administrator drains the worker **before the hub administrator deletes the `DPU`**. Deletion can interrupt traffic before the replacement reaches a hold.
- **Disruptive service update.** The tenant administrator drains the worker before the hub administrator applies a `DPUDeployment` change that can interrupt traffic. DPF can put the update on hold without deleting the `DPU`.

`ProvisioningOnHold=True` means DPF is waiting at the node-effect hold. The hub administrator confirms the drain before releasing the hold on the linked `DPUNodeMaintenance`. `False` does not mean a drain is unnecessary. A malformed hold annotation gives `Unknown` with reason `HoldError`.

Holds and external reboot requests belong to the `DPUNode`. They remain visible on its device mappings even when the tenant is unknown. If none of the listed devices exists, or every device is also listed by another `DPUNode`, a temporary `node-<dpuNode>` mapping shows any outstanding request or hold that needs attention. Only an explicit Agent override can identify the worker in that case.

## Reboots

This design uses `spec.nodeRebootMethod.script` on the `DPUNode`. DPF distinguishes between two ways to handle a host reboot here:

- **External (`external`):** The hub administrator or separate automation performs the reboot. `RebootRequired=True` means DPF is waiting for the operation in `DPUNode.status.rebootMethod`. Acknowledge it only after verifying completion. Do not wait for this request to drain the worker.
- **Scripted (`script`):** DPF runs the configured script automatically. Before cycling chassis power, the script must confirm that every Arm OS on the server has shut down, including those on cards that are not being updated.

The [proposed Ironic change](single-hub-zero-trust.md#getting-hosts-onto-dpus) would allow routine host restarts without interrupting DPU power. A DPF `PowerCycle` still requires a physical power cycle. For an example of how to shut down the Arms before a chassis power cycle, see [openshift-dpf #529](https://github.com/rh-ecosystem-edge/openshift-dpf/pull/529).

The tenant administrator uncordons the worker only after maintenance is complete, all affected cards are ready and the worker’s network path has been verified.

## Hub access

The operator needs no tenant credentials. The hub must serve the DPF, Metal3, Assisted, AgentMachine and Cluster API Machine resources. If a required API disappears, existing mappings may be stale.

The console watches mappings across namespaces. The hub administrator grants the plugin’s viewer role with a `ClusterRoleBinding`. Readers can see all tenants. Restrict write access to `DPUNode` annotations because an override can redirect a mapping.

## Refreshing hardware inventory

The proposed inventory controller reads the server BMC over Redfish using the BMH credentials. It writes two new BMH annotations: `host.dpu.hcp.io/hardware-serials` lists the serials, and `host.dpu.hcp.io/hardware-serials-scan` records the scan time and inputs.

The controller scans on registration, when BMC settings change and when Metal3 finishes an inspection. **Powering the server back on does not trigger a scan.** To refresh the inventory without rebooting or inspecting the host, remove the scan annotation:

```sh
oc annotate baremetalhost -n hardware server-1 host.dpu.hcp.io/hardware-serials-scan-
```

- **Replace a card.** After the BMC reports the new card, refresh the BMH as above. Register the replacement `DPUDevice`, update the server’s `DPUNode` to list the new device instead of the old one, and verify that the new serial matches the server. Retire the old device. If moving a card, refresh both servers.
- **Replace a server and its cards.** Retire the old `DPUNode` and `DPUDevice` objects. Each device’s mapping is deleted with it. [Register the replacement server and its cards](single-hub-zero-trust.md#automatic-dpu-discovery). If reusing a BMH name, check for stale Agent labels before trusting the new mapping.

A failed BMC read leaves the inventory unchanged. If a scan returns no serials but DPU hardware may still be present, the controller retains the last serials and reports a `BMCSerialNotReady` warning event on the BMH. If inspection confirms no DPU hardware, the operator stops using the old serials for matching.
