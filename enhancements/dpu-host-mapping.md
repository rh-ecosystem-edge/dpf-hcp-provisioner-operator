# DPU-to-host mapping

**Proposal for the [single-hub zero-trust deployment](single-hub-zero-trust.md).**

A BlueField needs an update. Which server contains it, and which worker could lose network access? DPF identifies the card, but the tenant cluster administrator needs the cluster and Kubernetes Node names to drain the worker.

The hub administrator can look up the card on the ACM **DPUs** page or run `kubectl get dhm -A -o wide`. Both read the same `DPUHostMapping` objects on the hub.

## What the hub administrator sees

The operator creates one `DPUHostMapping` per physical card. Its `DPUDevice` owns the mapping and gives it its name and namespace. The card appears on the DPUs page before provisioning, and its mapping survives deletion and replacement of the `DPU` installation.

The **Mode** column shows whether the card is in NIC or DPU mode, even before provisioning. The operator copies `DPUDevice.status.dpuMode` (`nic` or `dpu`) into the optional `DPUHostMapping.status.dpuMode` field. Mode does not affect host matching.

Example of the proposed resource for a card that needs an update:

```yaml
apiVersion: provisioning.dpu.hcp.io/v1alpha1
kind: DPUHostMapping
metadata:
  namespace: dpf-operator-system
  name: mt25066004c7
spec:
  dpuDeviceName: mt25066004c7
status:
  serial: MT25066004C7
  dpuMode: dpu
  dpuNodeName: dpu-node-7
  dpuName: dpu-node-7-mt25066004c7
  host: server-1
  cluster: tenant-a
  node: worker-3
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
```

The card is in `server-1`. Before the update, the hub administrator asks the tenant cluster administrator to drain **`worker-3` in `tenant-a`**. `dpu-node-7` is the DPF object, not the worker to drain.

The mapping is informational. It does not affect NodePool selection, block provisioning, or authorize a reboot. The operator never drains workers, releases holds, or reboots servers.

## How the operator finds the worker

The operator resolves each `DPUDevice` independently. Automatic matching waits for `Ready=True` and a serial in `DPUDevice.status.serialNumber`. Until then, the card remains visible without an automatic drain target.

1. **Find the server.** The operator matches the device’s observed serial directly against the hardware inventory cached in each `BareMetalHost` (BMH) annotation `host.dpu.hcp.io/hardware-serials`. Exactly one BMH must match. Discovering a new `DPUDevice` does not trigger another BMC scan.
2. **Find the tenant.** The operator looks for one Assisted Installer `Agent` in the BMH’s namespace whose `agent-install.openshift.io/bmh` label names that BMH. `Agent.spec.clusterDeploymentName.name` gives the tenant name, regardless of the referenced namespace. `DPU.spec.cluster.name` identifies the DPU management cluster, not the tenant.
3. **Find the worker.** The operator follows the Agent’s reference to an `AgentMachine`, checks that it refers back to the Agent, and reads the owning Cluster API `Machine`. Its `status.nodeRef.name` names the x86 worker. ACM registration alone does not supply these records.

**Two cards in one server.** If both serials match `hardware/server-1`, both mappings identify that server, even if the cards use different `DPUNode` objects. If only one serial matches, the other card stays `Unmapped`. Sharing a `DPUNode` is not evidence that two cards share a server.

**Explicit Agent override.** The hub administrator can set `host.dpu.hcp.io/agent: <namespace>/<name>` on a `DPUNode`. For every device listed in `DPUNode.spec.dpus`, the operator uses that Agent without waiting for a serial or checking BMH inventory. It still checks the tenant and Machine links. A malformed value (`Invalid`) or missing Agent (`AgentMissing`) never falls back to automatic matching. The override leaves `bareMetalHostRef` empty and does not change the inventory.

## When the mapping is incomplete

The operator sets `status.node` only when `Mapped=True` with reason `Synced`. If the mapping breaks, it clears the previous Node name but keeps known references for troubleshooting. `kubectl describe dhm` shows which link failed.

- `Unmapped`: no BMH lists this serial. `Ambiguous`: multiple BMHs list it, or multiple Agents match the BMH. The operator does not choose between them.
- `AgentMissing` or `AgentUnbound`: no Agent was found or it has no cluster assignment. This is normal for a new server. The console lists cards with no tenant under **Unattributed DPUs**.
- `NodeJoining`: the Machine has no Node yet. `Invalid` indicates a broken reference or override.

**An empty Node does not mean the server is unused.** Before disruptive work, the hub administrator must identify the worker another way and arrange a drain, or independently confirm that the server is unused.

## When to drain

In zero-trust mode, DPF cannot drain the tenant’s worker. The hub administrator configures the `DPUDeployment` with `nodeEffect.hold: true` and the `OnDelete` strategy. Three conditions remain visible even if the mapping is incomplete:

- **Provisioning — `ProvisioningOnHold`.** `True` means DPF is paused at the node-effect hold. The hub administrator confirms the drain before releasing the hold on the linked `DPUNodeMaintenance`. `False` does not mean a drain is unnecessary. A malformed hold annotation gives `Unknown` with reason `HoldError`.
- **Upgrade — `ReprovisionPending`.** An outdated DPU does not enter a hold just because a new bundle or configuration is available. Drain **before deleting the existing `DPU`**. Deletion can interrupt traffic before the replacement reaches a hold. Likewise, drain before starting a service update that could interrupt traffic.
- **External reboot — `RebootRequired`.** DPF is waiting for the hub administrator to perform the requested power action. Do not wait for this signal to drain: disruption may already have started.

When a `DPU` references the card through `spec.dpuDeviceName`, it supplies the provisioning phase and outdated status. Deleting it clears those details, not the card’s mapping.

Holds and external reboot requests belong to a `DPUNode` and appear on each listed device’s mapping, even without a `DPU`. If no device mapping exists for that `DPUNode`, a temporary `node-<dpuNode>` mapping keeps the request or hold visible. Only an explicit Agent override can identify the worker in that case.

A reboot affects the whole server. The hub administrator checks all affected cards, including those on other `DPUNode` objects. The tenant cluster administrator uncordons the worker only after maintenance is complete, the affected cards are ready, and the worker’s network path has been verified.

## Reboots

The hub administrator chooses one of two reboot methods on the `DPUNode`:

- **Manual (`external`):** The mapping shows `RebootRequired` while DPF waits. The hub administrator uses the site's tools to perform the operation specified in `DPUNode.status.rebootMethod`, then acknowledges completion to DPF.
- **Scripted (`script`):** DPF runs the configured reboot script automatically. This project will provide a reference Redfish script that the hub administrator can adapt to the site's infrastructure.

In both cases, the tenant cluster administrator drains the worker before disruptive maintenance begins. The mapping operator does not perform or authorize reboots.

## Hub access

The operator needs no tenant credentials. The hub must serve the DPF, Metal3, Assisted, AgentMachine and Cluster API Machine resources. If a required API disappears, existing mappings may be stale.

The console watches mappings across namespaces. The hub administrator grants the plugin’s viewer role with a `ClusterRoleBinding`. Readers can see all tenants. Restrict write access to `DPUNode` annotations because an override can redirect a mapping.

## Refreshing hardware inventory

The operator reads the host BMC over Redfish using the BMH credentials. It caches the reported serials in `host.dpu.hcp.io/hardware-serials` and records the scan time and inputs in `host.dpu.hcp.io/hardware-serials-scan`.

- **Automatic:** The operator scans the host on registration, when BMC settings change, and whenever Metal3 finishes an inspection or re-inspection.
- **On demand:** The hub administrator removes `host.dpu.hcp.io/hardware-serials-scan` from the BMH. This triggers a read-only BMC scan without starting Metal3 inspection, rebooting the server, or reinstalling the OS. After moving a card, request this refresh on **both the old and new hosts**.

A temporarily empty scan retains the last known serials and reports `NotReady` as a Warning event on the `BareMetalHost` if DPU hardware may still be present. A failed BMC read is reported there too, once per distinct reason. Neither writes an error annotation: a failed read leaves the stored inventory untouched, and an empty read only refreshes the scan record. If inspection confirms no DPU hardware, the operator stops using the old serials for matching. An unreported move or a stale Agent label after BMH name reuse can identify the wrong worker.

When replacing a server and its DPUs, the hub administrator removes the obsolete `DPUNode` and `DPUDevice` objects. Deleting a `DPUDevice` also removes its mapping.
