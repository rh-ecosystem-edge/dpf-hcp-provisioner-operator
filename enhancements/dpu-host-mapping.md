# DPU-to-host mapping

**Status:** Phase 1 proposed for review; phase 2 is a direction, not a commitment
**Component:** `dpf-hcp-provisioner-operator`
**Deployment model:** single provider-operated OpenShift hub running DPF, ACM/MCE, HyperShift, Assisted Installer and Metal3
**Part of:** [single-hub zero-trust design set](README.md) — [single-hub zero-trust deployment](single-hub-zero-trust.md)

## 1. Summary

For each DPU, the operator identifies the physical server that contains it and, when known, the tenant cluster and x86 Node running on that server. If a link is missing or conflicting, the mapping reports why. When DPF requests maintenance, the provider uses the same mapping to see which host and workloads are affected.

In a zero-trust deployment with a static HyperShift `DPUCluster`, the tenant drains the x86 Node before disruptive work on its BlueField DPU.

DPF's signal for that point is the **node-effect hold**. With `nodeEffect.hold: true`, DPF stops each DPU before any disruptive step. It waits until someone sets `provisioning.dpu.nvidia.com/wait-for-external-nodeeffect=false` on the `DPUNodeMaintenance` for that `DPUNode`. The external reboot request comes later, after disruptive work has started, so it is too late to drain on. The host reboot itself can be automated through `DPUNode.spec.nodeRebootMethod.script`.

DPF identifies the hold and the reboot request by `DPUNode`. The person who has to act needs to know the physical host, the Kubernetes Node it runs, and which cluster that Node belongs to. This design resolves each DPU to at most one `BareMetalHost` and one tenant cluster Node. It uses only objects that already exist on the hub: the DPU serial, the `BareMetalHost`, the Assisted `Agent`, the CAPI `AgentMachine` and `Machine`, and the ACM `ManagedCluster`.

Phase 1 projects the result into one namespaced `DPUHostMapping` object per DPU, next to the DPU, and the ACM console watches those objects. Each object reports three independent things:

- whether the mapping is proven
- whether DPF is holding the DPU for a drain
- whether DPF is waiting for an external reboot

The operator writes nothing to `ManagedCluster`s, serves no API of its own, does not drain, does not write to tenant clusters and does not write to DPF objects. The provider releases the hold. Phase 2 adds a drain approval that the tenant can see, and optionally a hold release once the drain is proven.

## 2. Problem and motivation

- **The DPF signal names the wrong thing for the person who acts.** DPF raises the node-effect hold and the external reboot request on a `DPUNode` in the DPU management cluster's namespace. Draining is done to a Node in a tenant cluster, and powering off is done to a physical host. Nothing in the DPF objects names either of them.
- **The reboot request is too late to drain on.** DPF asks for an external reboot only after disruptive work has begun. For a BFB install, the request comes after the BFB is written. For a NIC-to-DPU conversion, the mode change needs a power cycle right after the node effect. During a `RollingUpdate`, the old DPU's worker Node has already left the `DPUCluster`. The x86 Node must be drained at the node-effect hold, which is the last stop before any of this.
- **Two different administrators are involved.** The provider holds the hub, the `BareMetalHost` and the BMC credentials. The tenant cluster administrator owns the Node and decides when it is safe to drain. In the target deployment the same organization may play both roles, but the actions are still separate.
- **Converting existing hosts makes this routine.** The real deployment path is to convert existing hosts from NIC mode to DPU mode one Node at a time: drain, provision the DPU, reboot, rejoin. Every conversion and every later DPU operation that needs a reboot runs through this handoff.
- **Guessing is unsafe.** Without a mapping, the provider either guesses which Node to drain, which can drain or power off the wrong workload, or asks the tenant to search for it, which is slow and error-prone.

## 3. Goals and non-goals

### Goals

1. Attribute every DPU, and therefore every live drain hold and reboot request, to **at most one** host and **at most one** tenant cluster Node, or report why it cannot.
2. Show the drain request **before** DPF does anything disruptive, so the Node can be drained in time.
3. Never offer a drain target that the system cannot prove. Missing, conflicting or broken links are shown as such.
4. Keep mapping health separate from the hold and the reboot request. A broken mapping must never hide a pending drain or reboot, and a pending drain or reboot must never hide a broken mapping.
5. Publish the result on the hub as one `DPUHostMapping` object per row, recording when each hold or request started, so the console, `kubectl` and scripts read the same data.
6. Serve a live view through the ACM console without needing any tenant cluster credentials.
7. Respect hub RBAC. The objects live in the DPF namespace and need `list`/`watch` on `dpuhostmappings`, which is a provider-only role.
8. Need no manual inventory, spreadsheet or CI variable. The provider already has the `BareMetalHost` and its BMC credentials.

### Non-goals

- Draining, cordoning, or writing anything to a tenant cluster in phase 1.
- Writing to DPF objects, including releasing the node-effect hold or clearing the reboot request. The provider releases the hold.
- Powering hosts from this operator. DPF can run the host reboot itself through `nodeRebootMethod.script` (§8.6).
- Hard tenancy (network isolation between tenants). The workload cluster uses soft tenancy: namespaces and RBAC. Attribution does not change who may access a Node or the provider network.
- Tenant clusters that are not managed by ACM on the same hub, and hosts not installed through the hub's Assisted/Agent flow (see open question Q1).
- Generic host installation. The installation flow appears here only to explain where each object comes from.
- A per-host annotation, ConfigMap registry or other side table. The `DPUHostMapping` CRD is the published projection, not a side table.

## 4. Actors

| Actor | Responsibility in this design |
|---|---|
| **Provider operator** (hub administrator) | Registers hosts, runs DPU provisioning, reads the DPUs page, releases the node-effect hold after the drain, and either configures the reboot script or performs external reboots. |
| **Provider viewer** | A hub user with `list`/`watch` on `DPUHostMapping`. Sees every row, including tenant names. The viewer role is provider-only. |
| **Tenant cluster administrator** | Owns the tenant cluster and its Nodes. Drains manually in phase 1 and approves drains in phase 2. Has no hub access. |
| **DPF** | Discovers and provisions DPUs. Raises the node-effect hold and the external reboot request, and runs the reboot script. |
| **Metal3 / BMO** | Owns the `BareMetalHost`, its BMC credentials, inspection, and host power. |
| **Assisted Installer / Agent provider** | Owns the `Agent`, its binding to a cluster, and the `AgentMachine`. |
| **ACM** | Owns `ManagedCluster`. Provides the console, and in phase 2 the transport to the tenant cluster. |
| **This operator** | Discovers DPU serials on hosts, resolves the mapping, and projects it into `DPUHostMapping` objects. |

A **compute host** is the physical server the provider reboots. A **Node** is what the tenant administrator drains. **Tenant cluster** means the workload cluster that Node belongs to, not a separate hardware trust domain.

## 5. User stories

These stories cover only attribution and visibility. Each story has one actor.

**US-1: Link a discovered DPU to its host (provider operator).**
After DPF has discovered a DPU and I have registered the host's `BareMetalHost`, I want the host's DPU serial recorded on the BMH automatically, so that I don't maintain a DPU-to-host table by hand.
- Only serials that DPF manages (a `DPUDevice` exists) are recorded. A ConnectX or other NVIDIA serial that DPF does not manage is ignored.
- The order doesn't matter. Registering the BMH before DPF discovers the DPU is valid, and the serial appears when both exist.
- If the BMC can't be read, the BMH shows a classified error rather than an empty serial list.

**US-2: See the Node to drain when DPF holds a DPU (provider operator).**
When DPF stops a DPU at the node-effect hold, I want to see the host, the tenant cluster and the Node, and how long the hold has been waiting. Then I can have the right Node drained, and release the hold only after the drain.
- The DPUs page shows a "held at the node-effect hold" alert. For each held host it shows the operator's guidance: for a `Synced` row, the tenant cluster and x86 Node to drain; otherwise what the mapping reason implies (§7.3 step 2). The table row carries the BMH, DPU serial and hold object.
- The row's `DrainRequired` condition records when the hold started. It can be read with `kubectl`.
- After the release, the row shows that maintenance is still in progress until DPF finishes, so the Node stays cordoned.
- If the `DPUNode` uses the external reboot method, the row is also marked `Reboot required` when DPF later asks for the power action.
- None of this needs a tenant kubeconfig.

**US-3: Identify the Node before converting a host (provider operator).**
Before I convert a host from NIC mode to DPU mode, I want to see which Node and cluster the host currently runs, so that the Node is drained before DPF changes anything.
- With `nodeEffect.hold: true`, DPF creates the `DPU` and stops it at the hold before any disruptive step. The row already exists at that point, so the hold covers the drain point for conversion (§8.2).
- Seeing a host before any `DPU` object exists (any host whose DPU is known to DPF and whose BMH carries the serial) remains useful for planning. It is no longer needed for a safe drain, and it is **not implemented in phase 1** (Q4).

**US-4: Never get a wrong drain target (provider operator).**
When the chain doesn't resolve to exactly one Node, I want the host shown without a drain target and with the reason, so that I don't drain or reboot the wrong Node.
- Each internal outcome in §9.3 has a visible reason, and the row shows its bucket.
- Rows with no tenant appear in a separate Unattributed section.

**US-5: Inspect the mapping without the console (provider operator).**
I want the same rows through `kubectl`, so I can script or debug.
- `kubectl get dhm -A` prints the cluster, host and Node, the `Mapped` status and reason, and the drain and reboot columns.
- `kubectl describe dhm` shows the resolved refs and each condition's message.
- Reading them needs `list`/`watch` on `dpuhostmappings`. The objects live in the DPF namespace and are not filtered per tenant.

**US-6: Approve a drain in my own cluster (tenant cluster administrator, phase 2).**
I want to see a drain request for a named Node in my cluster, with the reason, and approve or reject it, so that the provider can do the hardware work without credentials to my cluster.
- The request is visible with tenant cluster tools alone.
- A stale, cancelled or blocked request never leads to a hold release.

**US-7: Reboot without a manual step (provider operator).**
After the Node is drained and I release the hold, I want DPF to run each host power action itself, so a conversion or upgrade doesn't wait on me.
- `DPUNode.spec.nodeRebootMethod.script` runs a Job whenever DPF needs a host reboot, and passes the reboot method DPF requires (§8.6).
- The script needs a qualified power path to the host BMC (Q8).
- This is DPF configuration. This operator does not power hosts.

## 6. Object model and attribution chain

`DPUDevice` represents the physical card. `DPU` represents the installation on that card. During host discovery, the operator matches serials reported by the host BMC against known `DPUDevice` serials.

A `DPUHostMapping` answers “Which server contains this DPU?” A `DPUNode` groups the DPUs in that server. Two DPUs in one server have two mapping rows, but a host reboot affects both. **A mapped row identifies the host; it does not mean the host is ready for maintenance.**

If two rows on the same `DPUNode` identify different hosts, both become `Ambiguous`. If one DPU maps and the other has no identified tenant, the first row can remain mapped (§9.3). Any future automated reboot must check all DPUs on the host rather than treating one mapped row as permission to proceed.

```text
DPUNode            external reboot request (DPF)
  ├─ DPUNodeMaintenance <dpuNode>-hold   node-effect hold (DPF), spec.dpuNodeName → DPUNode
  └─ DPU           spec.dpuNodeName → DPUNode; spec.serialNumber
       └─ BareMetalHost   annotation host.dpu.hcp.io/dpu-serials (this operator)
            └─ Agent      label agent-install.openshift.io/bmh=<bmh name>, same namespace
                 └─ tenant cluster  Agent.spec.clusterDeploymentName (name; namespace = Agent's)
                 └─ AgentMachine    Agent label agentMachineRef + annotation agentMachineRefNamespace
                      └─ Machine    owner of the AgentMachine (group + UID checked)
                           └─ Node  Machine.status.nodeRef.name
```

| Hop | Source of truth | Who writes it | Notes |
|---|---|---|---|
| DPUNode → DPU | `DPU.spec.dpuNodeName` | DPF | A node can carry several DPUs, and they must all agree on the host. |
| DPU → serial | `DPU.spec.serialNumber` | DPF | The mapping uses the installation’s serial to find the `BareMetalHost` that claimed it. Serial matching ignores surrounding whitespace and letter case. |
| serial → BMH | `host.dpu.hcp.io/dpu-serials` on the BMH | This operator, from the host BMC | The only hardware-anchored link. DPUs have no BMH or Agent reference, the `DPUDevice` BMC is the DPU's own BMC and not the host's, and the Agent inventory does not include the DPU serial. |
| BMH → Agent | Agent label `agent-install.openshift.io/bmh` | Assisted | Matched by name and namespace. The label survives deletion of the BMH. BMC addresses are not compared. |
| Agent → cluster | `Agent.spec.clusterDeploymentName` | Agent provider | **The only source of the tenant.** `DPU.spec.cluster.name` is the DPU management cluster and is never used for attribution. |
| Agent → AgentMachine → Machine | label/annotation, owner reference | Agent provider, CAPI | Every back-reference is checked, including the Machine owner UID. |
| Machine → Node | `Machine.status.nodeRef.name` | CAPI | The Node UID can be empty. The Agent UID and `spec.providerID` (`agent://<uid>`) are the stable identity. |

Rules:

- The tenant comes only from the Agent. If there is no Agent, or the Agent is not bound to a cluster, the host has no tenant, even when the BMH is known.
- The cluster binding is a same-namespace reference. A binding with no namespace, or with a namespace other than the Agent's, is malformed and never attributes.
- Association is by name and namespace. Assisted late binding allows an Agent to exist before its `ManagedCluster`, so creation timestamps are not used to detect a recreated cluster. The tenant is the name from the Agent; phase 1 does not read the `ManagedCluster` object, and UID linkage is deferred to phase 2.
- The hold and the reboot request are per `DPUNode`. Every row on that `DPUNode` shows them.
- A live `DPUNode` with no `DPU` object still gets a row. It carries the DPUNode and its hold and reboot state, and resolves the host and tenant only through the manual Agent override.
- The chain requires hub-side `Agent` and `AgentMachine` objects. ACM registration alone does not create them. Without the hub-side chain the operator cannot identify a Node to drain (§7.6).
- Automatic mapping matches an Agent by its namespace and BMH name label, not by chassis identity. If a replacement server reuses a BMH name in the same namespace and only the old Agent matches, the row can name the previous server’s tenant and Node (§11).
- Serial discovery is read-only. It uses the BMH's own BMC address and credentials and does not create a second credential path.

## 7. Onboarding context

This section explains where the objects in §6 come from. It does not specify installation.

### 7.1 Order of operations

1. **The provider gives DPF the DPU BMCs, never a serial.** One `DPUDiscovery` names the DPU BMC IP range and the scan interval and uses the shared DPU BMC password Secret. The scan creates one `DPUDevice` per DPU it finds, with the serial, BMC address, type and current mode read from the DPU BMC. Checking that each DPU BMC answers Redfish before the first scan is the only per-DPU manual step.
2. **The provider groups the DPUs by host.** Zero-trust installs set `DPFOperatorConfig.spec.installViaRedfish.skipDPUNodeDiscovery: true`, so discovery does not create `DPUNode` objects. The provider, or the site automation, creates one `DPUNode` per host whose `spec.dpus` lists the `DPUDevice` names at that host's DPU BMC addresses, and sets `nodeRebootMethod`. The `DPUDevice` controller matches each listed name and labels the device with its `DPUNode`; a discovered device that no `DPUNode` lists is parked on a hostless `DPUNode` and is not provisioned.
3. **The BMH is independent.** The provider registers the host's `BareMetalHost` with host BMC credentials at any time. Serial discovery runs after BMO has validated the BMC credentials. It writes a serial only when that serial matches a `DPUDevice`, so a BMH created early gets its serial once DPF discovers the DPU. Nobody writes a serial by hand.
4. **DPF creates the `DPU` objects.** A `DPUDeployment`, with its BFB bundle, `DPUFlavor`, node effect, strategy and `dpuNodeSelector`, generates `DPUSet`s over the selected `DPUNodes`; each `DPUSet` creates one `DPU` per `DPUDevice` on those nodes, named `<dpuNode>-<serial>`. The provider never creates a `DPU`.
5. **The Agent and Machine appear through the normal Assisted/Agent flow** when the host is installed into, or already belongs to, a tenant cluster.
6. **The mode is not an input.** `DPUDevice.status.dpuMode` is discovered; zero-trust versus host-trusted is `DPFOperatorConfig.spec.deploymentMode`. `DPUFlavor.spec.dpuMode` is deprecated and unused.

The mapping can be complete only when the `DPU`, its `DPUNode`, the `BareMetalHost` and the Agent chain all exist. Until then the host appears with the state that describes the missing link (§9.3).

### 7.2 DPF configuration (every host)

Every host that runs tenant workloads uses the same DPF configuration. Whether the host is new, already runs a Node, or is being upgraded changes only what is on the host when DPF stops, not how DPF is set up.

- A `DPUDeployment` that serves tenant hosts sets `spec.dpus.nodeEffect.hold: true`. From a standalone `DPUSet`, the equivalent is `spec.dpuTemplate.spec.nodeEffect.hold: true`. Either way every DPU stops at the node-effect hold before disruptive work (§8.1).
- The same object selects `OnDelete`: `DPUDeployment.spec.dpus.dpuSetStrategy.type`, or `DPUSet.spec.strategy.type` for a standalone set. The `DPUDeployment` API does not expose `applyOnLabelChange`; the generated `DPUSet` keeps it `false`. With `RollingUpdate`, DPF deletes outdated DPUs on its own schedule and tears down their workers before any hold (§8.3). The limit is `strategy.rollingUpdate.maxUnavailable` (unset means 1), and it applies only to Ready DPUs: an outdated DPU that is not Ready, including one waiting at the hold, is deleted at once.
- `OnDelete` does not mean only people delete DPUs. DPF still deletes a DPU itself when it no longer matches the `DPUSet`'s cluster selector, when its device is no longer selected, or when its `DPUSet` or `DPUNode` is deleted. Each of those deletes skips the hold for the old DPU just like a manual delete (§8.3).
- Every `DPUNode` sets `nodeRebootMethod.script` for automated power actions (§8.6), or `external` where a site wants a person to perform them.

Who enforces this configuration is open (Q15).

### 7.3 The maintenance handoff

Every disruptive DPF operation on a tenant host runs the same handoff: first provisioning of a new host, NIC-to-DPU conversion of a host that already runs a Node, and a BFB upgrade (§7.4).

1. **DPF stops.** DPF stops the DPU at the node-effect hold. Nothing disruptive has happened yet. The row shows `DrainRequired=True/NodeEffectHold`, and the page lists the host in the "held at the node-effect hold" alert with the guidance for its mapping (US-2).
2. **Drain.** What to drain depends on the `Mapped` reason, and the `DrainRequired` message says it for each row:
   - `Synced`: the tenant cluster administrator cordons and drains the named Node.
   - `AgentUnbound` means the Agent has no cluster binding. `Unmapped` means the operator could not link the DPU to a host. Neither identifies a tenant Node or proves the server is unused. Before releasing the hold, resolve the mapping and follow its drain guidance, independently identify and drain the affected Node, or confirm from provider records that the server is unused.
   - `Invalid`, `AgentMissing`, `NodeJoining` or `Orphan`: a tenant Node may run on the host (in the named cluster when one is known). The provider identifies it out of band and has it drained before the release.
   - `Ambiguous`: work stops until the conflict is resolved, or until the host is identified and drained out of band.

   Do not release the hold or reboot based on an unresolved row alone. This is guidance for the provider; the mapping operator does not block the power action.
3. **Release.** The provider confirms that the drain has completed and that the switch-side worker policy for this attachment allows only the approved services and blocks management access. The provider then releases the hold:
   ```sh
   oc annotate dpunodemaintenance -n <dpf-namespace> <dpuNode>-hold \
     provisioning.dpu.nvidia.com/wait-for-external-nodeeffect=false --overwrite
   ```
   Releasing the hold is the go signal for every later disruptive step. With the `script` method, nobody stops after this point.
4. **DPF works.** DPF continues and asks for each host power action it needs (§8.6). For a BlueField still in NIC mode, the first one is a power cycle right after the release, for the switch to DPU mode, before the BFB install. With the `script` method, each one runs automatically with the method DPF requests. With the `external` method, the row is marked `Reboot required`, and the provider power-cycles the host and then removes DPF's reboot annotation. If a site must check policy between the BFB install and the host reboot, use the `external` method for that host.
5. **Return to service.** DPF removes the node effect, deletes the `DPUNodeMaintenance` once no DPU on the `DPUNode` still needs it, and the DPU reaches `Ready`. The provider confirms the current mapping on the DPUs page, verifies the DPU-side policy, and verifies that OOB is still unreachable from the compute host. The tenant administrator then uncordons the verified Node. Releasing the hold is not a signal to uncordon.

When a host first moves onto its DPU, step 5 installs a Node instead of uncordoning one. A new host has no Node. An existing host's drained worker is retired from its cluster and RHCOS is reinstalled on the same server, as described in [getting hosts onto DPUs](single-hub-zero-trust.md#getting-hosts-onto-dpus). Metal3 boots the discovery image through the host BMC's Redfish virtual media, and Assisted installs RHCOS after Agent approval and binding. When the Node joins, the provider checks its mapping on the DPUs page. A reused hostname or IP is not proof of Node identity.

For a host that already runs a Node, the row names that Node only if the host was installed through the hub's Agent platform: it needs a hub BMH, and an Agent bound to its cluster with an AgentMachine and Machine (Q1, §7.6).

### 7.4 BFB upgrade

A BFB upgrade is the one operation where the drain comes before the hold. When the `DPUSet` template changes, DPF marks each existing DPU `status.outdated`, with a reason such as `OutdatedBFB`. A DPU is reprovisioned only when its `DPU` CR is deleted and recreated. Deleting it tears down the worker: DPF deletes the DPU's Kubernetes Node from the HyperShift `DPUCluster` guest cluster, and the host data path goes down. The replacement DPU reaches the hold only after that. For each host:

1. Find the outdated DPU and its Node on the DPUs page (`ReprovisionPending=True`, §10.2), or from `DPU.status.outdated`.
2. Check whether the `<dpuNode>-hold` `DPUNodeMaintenance` still exists with `NodeEffectApplied=True`. That object stays while any DPU on the `DPUNode` still requests it, and DPF no longer reads its annotation, so the replacement DPU would **not** stop at the hold. The `ReprovisionPending` message warns about this. In that case the drain in the next step is the only protection.
3. Drain as in §7.3 step 2.
4. The provider deletes the old `DPU` CR. DPF tears down the old worker, and the `DPUSet` creates the replacement.
5. The replacement stops at the hold, unless step 2 found an applied hold object. The Node is already drained, so continue from §7.3 step 3. If the row shows `HoldSkipped`, DPF did not hold the replacement; check the host now.

### 7.5 Ordering caveats

- A Ready DPU is not evidence that the worker-path policy is enforced. Verify the policy before the host boots onto the DPU path.
- `DPUDiscovery` needs DPU BMC credentials. The BMH needs host BMC credentials. Neither is reused for the other.
- Deleting a BMH also deletes its BMC Secret through its owner reference, and Assisted does not recreate a deleted BMH. Avoid deleting BMHs on attributed hosts (§11).

### 7.6 Standalone tenant clusters

The tenant cluster can be a hosted control plane on the hub (the baseline) or a standalone cluster with its own control-plane nodes. The mapping chain is unaffected by where the control plane runs. It depends on the `Agent` and `AgentMachine` objects being on the hub.

- For a standalone cluster, check what the install actually created on the hub: a bound Assisted `Agent` can identify the cluster, but naming a drain target also requires its `AgentMachine`, owning `Machine`, and `status.nodeRef.name`.
- An independent install (IPI/UPI or an Agent-based install outside the hub) does not supply that chain on the hub. Importing the cluster into ACM does not restore it. A BMH → Node path by `providerID` or hostname would be a separate design.
- The DPU side does not change: `dpucluster` remains a hosted control plane on the hub, and the DPU Arm nodes join it through its private API.

### 7.7 The two flows at a glance

Installing a DPU and its host, from the rack to serving a tenant. Orange steps are the provider's; the hold in step 10 is where DPF waits before anything disruptive:

![DPU and host installation sequence: prepare, DPF stops at the node-effect hold, you drain and release, DPF provisions, return to service](diagrams/dpu-install-sequence.png)

Reprovisioning a DPU under `OnDelete`, where the delete is the provider's decision and the hold protects the host around the replacement:

![DPU reprovision sequence: spot the outdated DPU, drain, delete it, replace, return to service](diagrams/dpu-reprovision-sequence.png)

## 8. Runtime signals

### 8.1 The node-effect hold (the drain signal)

`nodeEffect.hold: true` in the DPU template (`DPUSet.spec.dpuTemplate.spec.nodeEffect`) makes each DPU stop in the `Node Effect` phase. DPF creates a `DPUNodeMaintenance` named `<dpuNode>-hold` in the DPU's namespace. Its `spec.dpuNodeName` names the `DPUNode`, and `spec.requestor` lists the DPUs that are waiting. Once DPF's `maxUnavailableDPUNodes` and `multiDPUOperationsSyncWaitTime` gates allow work on this `DPUNode`, DPF sets the annotation `provisioning.dpu.nvidia.com/wait-for-external-nodeeffect: "true"`. The DPU's `NodeEffectReady` condition stays `False` until the hold is released.

A `DPUNode` has a **live drain hold** while that annotation is `"true"`. The hold is DPF's last stop before disruptive work. The next phase, `InitializeInterface`, can switch a NIC-mode BlueField to DPU mode and request a host power cycle, and later phases install the BFB.

- The annotation value decides, not the object's existence. The object can exist before the gates arm the hold.
- DPF parses the value with `strconv.ParseBool`. `true`, `1`, `True` hold; `false`, `0`, `False` release. Any other value, such as `no`, is an error and DPF stops at the hold with it.
- DPF writes `"true"` only when the annotation is **absent**. A value that is already `false` when DPF first looks is never overwritten, so a `false` set before DPF arms the hold bypasses it entirely. Never pre-set the annotation. If the annotation is deleted, DPF writes `"true"` again.
- Once the maintenance has `NodeEffectApplied=True`, DPF returns before it reads the annotation at all. A DPU that joins the same `DPUNodeMaintenance` after that is not held.
- Deleting the `DPUNodeMaintenance` does not release the hold. While requestors remain, DPF parks the DPU with `NodeEffectReady=False/DPUNodeMaintenanceDeleting`, and it creates a new hold once the object is gone.
- After the release, the `DPUNodeMaintenance` stays until DPF's `Node Effect Removal` phase has removed every requesting DPU, and then DPF deletes it. Until then, maintenance is in progress and the Node stays cordoned.
- DPF records no time for the annotation. The `DrainRequired` transition time is when the operator first observed the state.

The operator reads the hold the way DPF evaluates it, in the same order: an applied node effect wins over a deletion, a deletion wins over the annotation, and only then does the annotation decide. A `DPUNodeMaintenance` that is being deleted after its node effect was applied is therefore not a stuck object — DPF finishes the deletion at `Node Effect Removal` — and the row reports `HoldReleased`, not `HoldDeleting`.

| Hold object | `DrainRequired` | Meaning |
|---|---|---|
| none | `False/NoHold` | No hold. |
| `NodeEffectApplied=True`, the row's DPU created after it (a few seconds of slack) | `False/HoldSkipped` | DPF did not hold this DPU. Its host may not have been drained. |
| `NodeEffectApplied=True`, otherwise (including while being deleted) | `False/HoldReleased` | Maintenance applied or in progress; the annotation is no longer read. Keep the Node cordoned until the DPU is Ready. |
| being deleted, not yet applied | `False/HoldDeleting` | Deleting does not release the hold; DPF parks the DPU while requestors remain. |
| annotation absent | `False/HoldPending` | DPF created the object but has not armed the hold. Do not set the annotation to `false`. |
| annotation does not parse | `True/HoldError` | Set it to `true` to hold, or to `false` to release after the drain. |
| annotation parses `true` | `True/NodeEffectHold` | Armed. Drain, then release. |
| annotation parses `false` | `False/HoldReleased` | Released; DPF is working. |

Only the object named exactly `<spec.dpuNodeName>-hold` counts. A custom node effect named `hold` creates `<dpuNode>-custom-action-hold`, which is not the hold.
- This operator reads the hold and never writes it. The provider releases it after the drain.

### 8.2 Why the drain keys on the hold

DPF asks for an external reboot only after provisioning has started. If the drain waited for the reboot request, a conversion would need a view of the host before DPF did anything, and phase 1 does not have one (US-3). The node-effect hold removes that need. It stops each DPU before anything disruptive, and the `DPU` object, and therefore its row, already exists at that point. With the `script` reboot method there is no reboot request at all, so the hold is the only step that needs a person.

The hold does not cover a DPU that is torn down without passing through it. That happens whenever an outdated DPU is deleted: by DPF under `RollingUpdate`, by DPF's own deletes under `OnDelete`, or by a person (§7.4, §8.3). It also does not cover a replacement DPU that joins a hold object whose node effect is already applied (§8.1).

### 8.3 Outdated DPUs (upgrades)

When a `DPUSet` template changes in a way that needs reprovisioning, such as a new BFB, DPUFlavor, secure-boot or BlueField software setting, the `DPUSet` controller sets `DPU.status.outdated`: `reason` (for example `OutdatedBFB`), `message` and `timeStamp`. Under `OnDelete`, the DPU stays outdated until someone deletes it, so the row can show which hosts need a drain before their DPU is deleted. DPF still deletes a DPU itself under `OnDelete` when it drifts from the `DPUSet`'s cluster selector, when its device is no longer selected, or when its `DPUSet` or `DPUNode` is deleted. Under `RollingUpdate`, DPF deletes outdated DPUs on its own schedule: Ready ones up to `strategy.rollingUpdate.maxUnavailable` at a time (unset means 1), and any that is not Ready, including one waiting at the hold, at once. The teardown can come before anyone drains the Node.

DPF keeps `timeStamp` while `reason` is unchanged and resets it when the reason changes. The operator keeps `ReprovisionPending`'s transition time while the condition stays `True`, so a new drift code does not look like a new event.

### 8.4 The external reboot request

With `nodeRebootMethod.external`, DPF later asks a person to reboot the host. This is not a drain signal: by the time it appears, disruptive work has already started. It tells the provider that DPF is waiting for a power action.

On DPF 30.1, a `DPUNode` has a **live request** when both of these are true:

- `spec.nodeRebootMethod.external` is set, and
- the annotation `provisioning.dpu.nvidia.com/dpunode-external-reboot-required` is present.

The annotation decides whether a request is live. DPF 30.1 also sets `DPUNodeRebootInProgress=True` with reason `WaitForExternalReboot` in the same step that adds the annotation, and again while it waits. That condition gives the request time (§8.5), but it is not required to detect the request. A `DPUNode` that is being deleted is never live.

The request ends when the annotation is removed. DPF's documented recovery is to power-cycle the host and then remove the annotation, so the request stays visible until someone removes it, even after the host has rebooted.

The operator currently vendors `doca-platform v0.0.0-20261010043538-e16935f14153`. Every field this feature reads is unchanged in DPF 30.1, which is the qualification target.

### 8.5 When the reboot request started

The `RebootRequired` transition time is DPF's request time: the `DPUNodeRebootInProgress` condition's `lastTransitionTime` when it is `True/WaitForExternalReboot`. Otherwise it is the time the operator first observed the annotation. The DPU `Rebooted` condition is not used, because it can carry a time from an earlier reboot cycle.

### 8.6 Automated reboot through a script

`DPUNode.spec.nodeRebootMethod.script` names a ConfigMap whose `pod-template` key holds a pod template. Whenever a DPU on the `DPUNode` enters `Rebooting`, DPF runs that template as a Job in the DPU's namespace. It passes the method it needs:

- `DPUNODE_REBOOT_METHOD`: one of `PowerCycle`, `SystemReboot`, `SystemLevelReset`, `FirmwareReset`, `DPUWarmReboot` or `NoAction`. It is `SystemLevelReset` when no DPU has reported a method yet.
- `DPUNODE_REBOOT_METHODS_PER_DPU`: the method for each DPU on the node.

The Job must perform the requested method on the host, not a generic reboot. A NIC-to-DPU mode change needs a full power cycle, for example. DPF tracks the Job. A failed Job marks the reboot `Failed` until someone deletes the Job, and then DPF recreates it.

DPF creates the Job with `backoffLimit: 3` and `ttlSecondsAfterFinished: 3600`, and recreates it when it is gone. One reboot request can therefore run the script several times: pod retries, a recreated failed Job, or a new Job after the TTL removes a finished one while DPF still waits. **The script MUST be idempotent.** It checks the host's current power state and the requested method before acting, and a second run for the same request must not power-cycle a host that has already come back.

DPF asks for a host reboot in these places:

- After the BFB install, on a new or existing DPU.
- For a BlueField still in NIC mode, earlier: right after the hold is released, when `InitializeInterface` switches the card to DPU mode.
- After a firmware update that needs one.

With the `script` method there is no external request, so `RebootRequired` stays `False`. The drain hold (§8.1) is the only step that needs a person. The Job runs on the hub and needs a power path to the host BMC (Q8).

## 9. State model

### 9.1 Independent signals

- **Mapping health** (`Mapped`, which encodes the user-facing bucket and its reason) tells you whether the chain proves exactly one host, cluster and Node.
- **Drain hold** (`DrainRequired`) tells you whether DPF is waiting at the node-effect hold, before any disruptive work, for the Node to be drained (§8.1).
- **Reboot request** (`RebootRequired`) tells you whether DPF is waiting for an external power action (§8.4).
- **Reprovision pending** (`ReprovisionPending`) is advisory. The DPU is outdated and will be torn down when its `DPU` CR is deleted (§8.3).

They are never combined. A held DPU with a broken mapping is counted as needing a drain and also as unattributed. The page names no Node to drain for it; the `DrainRequired` message says what the mapping reason implies (§7.3 step 2). The same applies to a pending reboot.

### 9.2 Precedence for the binding

`manual Agent override` > `serial → BMH → Agent`.

If the provider sets an Agent override, start at that Agent (§9.4). Only if the annotation is absent does the projector use the serial to find a BMH and its Agent.

Phase 1 does not rank unresolved outcomes. An unresolved sibling on the same `DPUNode` does not force a resolvable sibling to `Conflict`; the resolvable row can remain `Mapped`. This is a known gap (§9.3, §11).

### 9.3 Mapping states

Mapping health has two layers:

- **Bucket** — what the operator should do. This is the user-facing state.
- **Internal outcome** — the precise reason. It is the `Mapped` condition's reason, and the condition's message gives the detail.

| Bucket | Internal outcomes | Meaning | Operator action | Drain target? |
|---|---|---|---|---|
| `Mapped` | `Synced` | The full chain resolves to a Node. | Drain when the DPU is held or about to be deleted. | Yes |
| `Joining` | `NodeJoining`, `AgentUnbound` | The chain is progressing: a Machine has no `nodeRef`, or the Agent is not bound to a cluster. | Wait. | No |
| `Conflict` | `Ambiguous` | Automatic discovery finds competing claims, or resolvable DPUs on one node disagree. | Remove the conflicting claim. | No |
| `Unresolved` | `Invalid`, `AgentMissing`, `Unmapped`, `Orphan` | A link is missing or broken. The reason names it. | Fix the named link. | No |

Internal outcomes, with the reason each one carries:

| Outcome | Meaning |
|---|---|
| `Synced` | The full chain resolves to a Node. |
| `NodeJoining` | The chain resolves to a Machine with no `nodeRef` yet. |
| `AgentUnbound` | The Agent exists and is not bound to a cluster. This is normal before install. |
| `Invalid` | A cluster is known, but the chain behind it is broken: the AgentMachine reference is missing, the AgentMachine or Machine is missing, a back-reference doesn't match, or the owner UID doesn't match. A binding whose namespace is missing or foreign has no known cluster; it is `Invalid` and unattributed. |
| `AgentMissing` | A BMH was found and no Agent carries its label, or the manual override names an Agent that does not exist. |
| `Ambiguous` | Automatic discovery finds multiple BMHs for one serial or multiple Agents for one BMH, or resolvable DPUs on one DPUNode disagree about the host or Agent. |
| `Unmapped` | The DPU has no serial, no BMH carries the serial, or a live DPUNode has no DPU object and no override. |
| `Orphan` | A DPU references a DPUNode that does not exist. |

The specific state is the first failing step in the chain order: serial → BMH → Agent → tenant → AgentMachine → Machine → Node. A missing DPUNode is `Orphan`; a healthy link without a Node is `NodeJoining`.

When two resolvable DPUs on one `DPUNode` point at different hosts or Agents, all their rows become `Ambiguous` and unattributed. Unresolved members do not take part in that agreement check. That means one good DPU and one unresolved DPU can leave the good row `Mapped`; the gap is tracked in §11.

Without an override, a serial claimed by two BMHs is `Ambiguous`. A stale claim and a transient scan error on the real owner look the same from the outside, so the operator never names one of them the owner; a wrong choice would name the wrong tenant and, on a held host, the wrong Node to drain. An administrator can correct the stale claim (§10.4) or explicitly select an Agent. Selecting an Agent bypasses discovery for the mapping; it does not repair the inventory.

### 9.4 Manual Agent override

- `host.dpu.hcp.io/agent: <namespace>/<agent>` on the `DPUNode`. It belongs to the provider operator, and this operator never writes it.
- The named Agent is the provider’s assertion for all DPUs on this `DPUNode`. The projector skips the BMH lookup, even if a different host or several hosts claim the serial. It still checks the Agent’s cluster binding and Machine chain.
- `status.host` comes from the Agent’s BMH label if present. `bareMetalHostRef` is unset because the projector did not select a BMH.
- A malformed override is `Invalid`; a missing Agent is `AgentMissing`. Neither falls back to a serial match. Remove the annotation to restore automatic mapping. The inventory controller continues to maintain BMH claims independently.
- Anyone who can annotate `DPUNode`s can redirect attribution, so write access must be limited to provider administrators.

## 10. Published outputs and console behavior

### 10.1 What the operator writes

| Output | Object | Content |
|---|---|---|
| `host.dpu.hcp.io/dpu-serials` | BareMetalHost | The DPF-managed DPU serials, comma-separated |
| `host.dpu.hcp.io/dpu-serials-error` | BareMetalHost | The last inventory failure, classified (§10.4) |
| `host.dpu.hcp.io/hardware-serials` | BareMetalHost | Every serial the BMC reported; evidence, never a claim |
| `host.dpu.hcp.io/hardware-serials-scan` | BareMetalHost | When, and with which inputs, the evidence was read (§10.4) |
| `DPUHostMapping` | namespaced object next to each DPU | One row per DPU or live DPUNode (§10.2) |
| Events | BareMetalHost | Inventory outcomes; no tenant data |

Nothing else is written. There is no `ManagedCluster` write, no condition and no HTTP API. The mapping objects are the only place the tenant names are published.

### 10.2 The `DPUHostMapping` object

The operator owns one namespaced object per row, in the DPU's namespace:

- For a DPU row, the object has the DPU's name and is owned by the DPU.
- For a live `DPUNode` with no `DPU` object, it is named `node-<dpuNode>` and is owned by the `DPUNode`.

The owner reference does not set `blockOwnerDeletion`, so deleting the DPU garbage-collects its row without the operator needing finalizer rights on DPF objects. `spec` (`dpuName`, `dpuNodeName`) is immutable. A row whose identity changes is deleted and recreated.

`status` carries the tenant `cluster` (the `ClusterDeployment` name the Agent records; ACM also uses it as the `ManagedCluster` name), the `serial`, the `host`, the `node`, `dpuPhase` (DPF's phase for the DPU, empty for a row with no DPU), the resolved refs (`bareMetalHostRef`, `agentRef`, `agentMachineRef`, `machineRef`, each with its API version and kind), and `holdRef`: the `<dpuNode>-hold` `DPUNodeMaintenance`, set in every hold state while the object exists. `holdRef` is not part of the attribution chain. It also carries these conditions:

| Condition | `True` | `False` | `Unknown` |
|---|---|---|---|
| `Mapped` | `Synced` | `Ambiguous` (Conflict); `Invalid`, `AgentMissing`, `Unmapped`, `Orphan` (Unresolved) | `NodeJoining`, `AgentUnbound` (Joining) |
| `DrainRequired` | `NodeEffectHold` (armed); `HoldError` (the annotation does not parse) | `NoHold`, `HoldPending`, `HoldReleased`, `HoldDeleting`, `HoldSkipped` (§8.1) | — |
| `ReprovisionPending` | DPF's drift code: `OutdatedBFB`, `OutdatedDPUFlavor`, `OutdatedSecureBoot`, `OutdatedBlueFieldSoftware`; `Outdated` for any other value | `UpToDate` | — |
| `RebootRequired` | `ExternalRebootRequested` | `NoRebootRequested` | — |

An empty `cluster` means unattributed. Each condition's message explains its state:

- `DrainRequired=True` names the `DPUNodeMaintenance` and the annotation to set, with guidance that depends on the `Mapped` reason (§7.3 step 2). Only a `Synced` row names a Node.
- `HoldPending` warns not to pre-set the annotation; `HoldDeleting` and `HoldSkipped` say the hold does not protect the host.
- `ReprovisionPending=True` carries DPF's drift message. When the hold object already has `NodeEffectApplied=True` **and** another requestor keeps it alive, it adds that deleting the DPU now lets the replacement skip the hold. A warning for `DPUSet`s that use `RollingUpdate` is not implemented yet (Q15).

The operator reads `dpunodemaintenances` and watches them, so a release by a person is reflected without waiting for another event. A `DPUNode` with no `DPU` object also gets its `node-<dpuNode>` row while its hold is armed, broken or being deleted.

Labels:

- `host.dpu.hcp.io/cluster` — the tenant name, or `unattributed`.
- `host.dpu.hcp.io/dpu-node` — the owning `DPUNode`.

The operator sets and removes only these two keys. Other labels, such as Argo CD tracking labels, are left alone.

The printer columns are Cluster, Host, Node, Mapped, Reason, Reboot, Drain and Age, plus DrainReason, Reprovision, Phase, DPUNode and Serial with `-o wide`.

The reconciler rebuilds the whole row set from the informer cache and diffs it into the objects. The full-set diff is the garbage collector: objects that are no longer desired are deleted.

The feature is behind `DPFHCPProvisionerConfig.spec.dpuHostMappingEnabled` (default `true`). Setting it to `false` deletes every projection and stops the inventory resolver; a missing config means enabled. The chart ships the CRD without `helm.sh/resource-policy: keep`, so `helm uninstall` removes the CRD and its objects.

The projector enumerates every `DPU` and every live `DPUNode` without a `DPU`. Rows exist whether or not a hold or request is live. `RebootRequired` is set only by the external method. With the `script` method, DPF runs the reboot itself and there is nothing to request, so `RebootRequired` stays `False`. `DrainRequired` is the step that needs a person.

### 10.3 Visibility

The objects live in the DPF namespace. Anyone who may `list`/`watch` `dpuhostmappings` there sees every row, including tenant, Node and Agent names and the unattributed messages. There is no per-tenant filtering by cluster.

The console chart ships a `dpuhostmappings-viewer` ClusterRole for this. The console watches all namespaces, so the role is bound with a ClusterRoleBinding. It is meant for provider administrators and is deliberately not aggregated into `view` or `admin`.

### 10.4 BMH serial discovery behavior

- The operator reads the BMH's BMC address, its credentials Secret and its certificate-verification setting. It walks the Redfish chassis and systems, including PCIe devices and network adapters where present, and stores every serial the BMC reports in `host.dpu.hcp.io/hardware-serials`. The claim `host.dpu.hcp.io/dpu-serials` keeps only the serials that match a `DPUDevice`; a serial DPF does not manage stays in the evidence and never becomes a claim.
- Each successful read also records `host.dpu.hcp.io/hardware-serials-scan`: when it ran and a fingerprint of its inputs (BMC address, credentials version, certificate setting and inspected NIC list). Evidence and claim are written in one optimistic-locked patch.
- **When it reads the BMC.** A scan runs when an input changed, when the host has no record, or when the host's sweep is due. The sweep is one hour plus a per-host jitter, so no host is read more often than once per hour and a restart spreads the fleet instead of walking every BMC at once. A `DPUDevice` create asks only the hosts whose stored evidence already contains the serial to confirm it with one read; a delete or rename is resolved locally, without a scan. There is no fleet-wide poll for an unclaimed device: a serial no host has seen waits for the sweep.
- A claim is only ever created by a scan. A local pass only drops the serials of `DPUDevice`s that no longer exist, so evidence that predates a device cannot resurrect a claim an administrator removed.
- Every link is resolved against the configured BMC origin. An absolute link to another host, a plain-HTTP link, or embedded credentials fails the scan as `Unsupported`, and credentials are never sent off-origin.
- Error classes are `Unavailable` (network or 5xx, retried for this host every 30 seconds for five minutes and then every ten minutes until it succeeds), `Unsupported` and authentication errors (they don't clear without a change, so they wait for the next sweep), and `NotReady` (below).
- A missing BMC Secret or unreadable credentials emits an event; it does not write the error annotation.
- **BMC readiness race.** A BMC can answer Redfish before it has filled in its PCIe and NIC data. If the hardware inventory reports a DPU and the scan either does not report a serial the host claims or returns no serials at all, the result is `NotReady`: the host keeps its last good claim, retries every 30 seconds for five minutes, then waits for the sweep. If the inventory lists NICs and none of them is a DPU, the result settles as not found and the claim is cleared.
- **A DPU that moved.** The host that lost it keeps the serial because it still lists DPU-class hardware, so automatic mapping stays `Ambiguous` if both hosts claim the serial. The operator does not poll for a move and never picks a claimant. An administrator removes `host.dpu.hcp.io/dpu-serials` from the host that no longer owns the DPU; the row updates at once, and the stored evidence does not restore the claim. A later scan writes the claim from what the BMC reports: it narrows to the DPUs still present, clears when the host no longer reports DPU hardware, and keeps the claim as `NotReady` when the host still reports DPU hardware but no managed serial. If the BMC still reports the moved serial, the scan writes it again — that is the hardware speaking, not a guess. Deleting a `DPUDevice` that no longer exists clears the claim the same way.
- **A future source.** The evidence annotation is source-agnostic. Today the host BMC fills it. If the Assisted Agent inventory can carry PCIe serials, the same annotation can be filled from the Agent on its inventory events, and the BMC sweep can become a fallback. That needs the serial to exist host-side (PCI VPD or vendor tooling) and an assisted-service API field; neither is assumed here.

### 10.5 ACM console

- A **DPUs** page served by a dynamic plugin. It watches the `DPUHostMapping` list with the user's own token through the console, so it needs `list`/`watch` on the objects. There is no separate API to reach.
- Alerts come first. A danger alert lists hosts whose hold does not protect them (`HoldSkipped`, `HoldDeleting`), one line per host with the operator's message. A **held at the node-effect hold** alert lists each host with `DrainRequired=True`, one line per host with the `DrainRequired` message, so the guidance matches the mapping reason. It shows a copyable release command only for an armed or broken hold (`NodeEffectHold`, `HoldError`) with a `holdRef`. A pending hold never gets one. Pending, deleting and skipped holds are not counted as hosts that need a drain.
- A banner shows the number of hosts with a pending external reboot and "(N not attributed)". An info banner counts hosts with an outdated DPU.
- The main table lists the attributed rows: DPU, DPUNode, Serial, Host, Maintenance (a link to the `DPUNodeMaintenance`, with a tooltip that names the hold annotation), Node, Cluster, State, Status and a details button.
  - **State** shows at most one label, in this order: `Hold skipped`, `Hold error`, `Hold deleting` (red), `Drain required`, `Reboot required`, `Reprovision pending`, `Hold released` (`HoldReleased`, blue), `Hold pending` (grey). Its tooltip is the condition message.
  - **Status** always shows DPF's phase (`dpuPhase`). When the mapping is not `Synced`, a second small line shows the mapping bucket and reason, for example `Unresolved: AgentMissing`.
  - With no cluster, the Cluster cell shows the Agent and the reason.
  - **Details** opens a popover with the Agent, AgentMachine, Machine and the mapping reason. Its button is named after the row.
- Filters: search, cluster, State and mapping bucket.
- The objects record when each hold and request started, which `kubectl` shows. The page does not show it yet.
- An **Unattributed DPUs** section lists the rows with no cluster. The cluster filter hides it.
- If the watch fails, the page shows an "Unable to load DPU host data" alert. There is no stored fallback; the objects are the only source.
- The page is read-only. It does not drain, release the hold or reboot, and it names no Node to drain for a row that is not `Synced`.

## 11. Failure modes and lifecycle breaks

Across all of these, the system shows what it can prove, hides nothing about a live request, and **never guesses a drain target.**

| Event | What the user sees | Recovery |
|---|---|---|
| BMC unreadable or not ready | BMH error annotation or event. The DPU row is `Unmapped` if it had no serial before. | The scan retries. Last good serials are kept on transient errors. |
| BMH deleted (for example to reinstall) | The serial chain stops, and the row is `Unmapped` and unattributed. The BMC Secret is also deleted. | Recreate the BMH and Secret. Until then, the manual override on the DPUNode is the only way to attribute it. |
| BMH reused for different hardware | A stale serial is dropped once inspection shows no DPU. A competing claim is resolved by the rule in §9.3, or is `Ambiguous`. | Correct the BMH. Do not hand-edit serials. |
| BMH recreated under the same name | A stale Agent still carries the BMH label, so the name-based match can attribute the new host to the old cluster and Node. | Verify which Agent belongs to the replacement server. Remove the stale label or explicitly select the verified Agent on the DPUNode (§9.4). |
| Agent deleted | `AgentMissing`. The host stays visible with no tenant. | A new Agent bound to the BMH restores the mapping. |
| Two Agents claim the BMH | `Ambiguous`. | Remove the stale Agent, or set the override. |
| Agent rebound to another cluster | Attribution follows the Agent at once. | Phase 2 approvals tied to the old Agent or cluster UID are invalid. |
| AgentMachine or Machine missing, or back-references broken | `Invalid`. No Node is shown. A malformed cluster binding is unattributed. | CAPI or the Agent provider repairs it. Do not guess the Node. |
| Machine without a `nodeRef` | `NodeJoining`. Not a drain target. | Resolves when the Node registers. |
| One good and one unresolved DPU on a DPUNode | The good row can stay `Mapped`; the unresolved row explains itself. | Known gap: the good row is not forced to `Conflict`. Fix the unresolved link before acting. |
| Resolvable DPUs on one DPUNode disagree | `Ambiguous`. Not published to any cluster. | Fix the BMH serials or the hardware record. |
| `ManagedCluster` deleted | The row keeps the cluster name from the Agent; the projector does not read `ManagedCluster`. The console's cluster link has no target until it is recreated. | Recreate the cluster or correct the Agent binding. |
| `ManagedCluster` recreated under the same name | Attribution is by name, so rows reappear under the new cluster. Phase 1 does not distinguish a recreated cluster. | Phase 2 approvals bind to the cluster UID captured at request time. |
| Node replaced during conversion (new hostname or IP) | The old Machine and Node give way to new ones. `NodeJoining` until the new Node registers. | Re-check on the page before uncordoning. |
| Hold released before the drain finished | DPF continues at once, and the host loses its data path with workloads still running. | An operating error that this design cannot detect. Release only after the drain is verified; phase 2 adds that check. |
| Hold annotation deleted instead of set to `"false"` | DPF writes `"true"` again, and the DPU stays held. | Set the annotation to `"false"`. |
| Hold annotation set to `false` before DPF armed it | DPF never writes `"true"` over it, so the hold is bypassed and DPF continues. The row showed `HoldPending` before. | Do not pre-set the annotation. Release only an armed hold. |
| Hold annotation not a boolean (for example `no`) | `DrainRequired=True/HoldError`; DPF stops with an error. | Set it to `true` to keep holding, or to `false` after the drain. |
| `DPUNodeMaintenance` deleted to release the hold | `HoldDeleting`. DPF parks the DPU while requestors remain and creates a new hold once the object is gone. A maintenance that already has `NodeEffectApplied=True` is the exception: its deletion finishes on its own at `Node Effect Removal`, and the row reads `HoldReleased`. | Release by setting the annotation to `false` after the drain, not by deleting the object. |
| Held DPU with a broken mapping | `DrainRequired=True`, `Mapped` not `True`. The alert names no Node; the message gives the guidance for the reason. | `AgentUnbound` or `Unmapped`: no tenant Node was identified. Before release, resolve the mapping and follow its drain guidance, independently identify and drain the affected Node, or confirm from provider records that the server is unused (§7.3). `Invalid`, `AgentMissing`, `NodeJoining`, `Orphan`: a Node may run there; identify and drain it out of band, then release. `Ambiguous`: stop until the conflict is resolved or the host is drained out of band. Attribution never names a drain target, but it does not prove there is nothing to drain. |
| Outdated DPU deleted while its hold object is already applied (stale release) | The `<dpuNode>-hold` object stays while other requestors remain, with `NodeEffectApplied=True`. The replacement DPU is not held and shows `HoldSkipped`; its host may lose its data path undrained. `ReprovisionPending` warns before the delete. | Before deleting an outdated DPU, check the hold object (§7.4 step 2). If it is applied, drain first. If the row already shows `HoldSkipped`, check the host now. |
| Outdated DPU under `RollingUpdate` | DPF deletes the DPU and tears down its worker before any hold, so the host loses its data path undrained. A not-Ready DPU at the hold is deleted at once, outside `maxUnavailable`. | Use `OnDelete` for `DPUSet`s that serve tenant hosts (§7.2). |
| DPF deletes a DPU under `OnDelete` | Cluster-selector drift, an unselected device, or a deleted `DPUSet` or `DPUNode` deletes the DPU without the hold. | Treat those changes as disruptive: drain the affected hosts before making them. |
| Reboot script Job fails | DPF marks the reboot `Failed`, and the DPU waits. The Node is still drained. | Fix the script or the power path, then delete the failed Job. DPF recreates it. |
| Reboot script runs more than once for one request | Pod retries (`backoffLimit: 3`), a recreated Job, or a new Job after the 3600-second TTL run the script again. A non-idempotent script power-cycles the host again. | The script must be idempotent (§8.6). |
| Reboot annotation removed before the power-cycle | The request disappears, and DPF treats the reboot as done. | This is a DPF operating error, not something this design can detect. |
| Operator restart | The objects persist and are rebuilt from hub objects; the full-set diff removes stale rows. | No stored state to lose. |
| Feature flag set to `false` | The projections are deleted and the inventory resolver stops. | Set it back to `true`. |
| Required APIs not served (BMO, Agent, CAPI, DPF) | The feature stays off; a startup cleanup removes leftovers. | Install the missing component and restart the operator. |

## 12. Phase 2: drain approval visible to the tenant (direction)

Phase 1 is visibility only. The tenant cluster administrator drains by hand after being told about it outside the system, and the provider releases the hold by hand. Phase 2 makes the request and the approval explicit.

### 12.1 Flow

1. A live drain hold, or an outdated DPU under `OnDelete` that the provider has scheduled, resolves to a host whose bucket is `Mapped`.
2. A **drain request** is created for the Node. It carries an identity snapshot captured live at request time: BMH UID, Agent UID, `ManagedCluster` UID, Node name, the Node UID or `providerID`, DPUNode UIDs, and the `DPUNodeMaintenance` UID (or the outdated DPU's UID). The `DPUHostMapping` object itself stores only namespace/name refs, so the snapshot is taken from the live objects.
3. The tenant cluster administrator sees the request in the tenant cluster and approves or rejects it.
4. The drain runs in the tenant cluster.
5. The provider sees completion from the hub through ACM, for example with `ManagedClusterView` or search.
6. **Revalidate** immediately before releasing the hold or deleting the outdated DPU. The hold or the outdated DPU must still exist, and every identity in the snapshot must still resolve to the same objects. If any of them has changed, cancel.
7. Release the hold by setting the annotation to `"false"`, or delete the outdated `DPU` CR. DPF continues, and each reboot runs through the script (US-7) or as an external request.
8. After the DPU is `Ready`, verify that the Node rejoins. The tenant uncordons. The system never uncordons automatically.

### 12.2 Rules

- **Stale approval.** An approval is bound to the identity snapshot and the hold it was issued for. It expires after a bounded lifetime. A new hold, a changed UID, a deleted or recreated cluster, or a rebound Agent invalidates it.
- **Blocked drain.** A PDB that blocks eviction, a timeout, a cancellation, or a Node already cordoned by someone else stops the operation. The host is not rebooted and is not uncordoned. The state is reported.
- **Proof of drain.** `ManifestWork` `Applied`/`Available` shows only that an object was delivered. It is not proof of drain. A reboot is not proof that the drain succeeded. Completion must be recorded explicitly (Q6).
- **Host or cluster gone mid-operation.** Cancel, and never release the hold.
- **Releasing the hold is a DPF write.** In phase 2 it would be this operator's only DPF write and needs `patch` on `dpunodemaintenances`.
- **Automatic power action.** The reboot script needs a qualified power path. BMO can reboot a host only while it is managing it, and Assisted marks installed BMHs as detached (Q8).
- **No static binding.** Phase 2 must act on the resolved BMH, Agent, Machine and Node from the live chain, not on an annotation or a stored copy.

## 13. Security and trust boundary

- **Phase 1 reads only the hub.** It reads DPF objects (including `DPUNodeMaintenance`), and BMO, Assisted, CAPI and ACM objects on the hub. It never releases a hold. It writes its serial annotations on BMHs and projects `DPUHostMapping` objects. It holds no tenant kubeconfig and calls no tenant API.
- **BMC access.** Serial discovery uses the credentials already stored for the BMH. It sends Redfish GETs only, to the configured origin only, and honors the BMH's TLS verification setting. The operator's service account can therefore read BMC Secrets in BMH namespaces, and must be reviewed as a provider-only component.
- **The reboot script is a provider component.** It runs on the hub with whatever credentials it needs to power the host. It needs the same review as the operator's access to BMC Secrets.
- **Visibility follows hub RBAC.** Reading the mapping needs `list`/`watch` on `dpuhostmappings`. The objects live in the DPF namespace; there is no per-cluster filtering, and the viewer role is provider-only. Anyone with that access sees tenant names and the unattributed messages.
- **No new surface reachable by tenants.** There is no provider API or service. The console plugin reads objects through the console with the user's token and the user's RBAC. Compute hosts have no route to the provider console.
- **The shared hub is a shared trust domain.** In this topology the hub hosts the tenant control planes and holds the BMC credentials. Keeping tenant credentials out of the provider's hands is a governance boundary, not technical containment. This design assumes a shared trust domain; a hub compromise is not contained. It adds nothing that changes that.
- **If a bridge to the tenant cluster is added in phase 2,** the boundary changes, and the bridge needs its own review. Options, from least to most change:
  - **ACM delivery (`ManifestWork` plus `ManagedClusterView`).** Uses the ACM agent that already exists. It adds hub-to-tenant writes of one object type, which should be limited to that type.
  - **A tenant-side controller watching a provider object.** Adds a path from the tenant to the hub, which is a new exposure.
  - **A tenant kubeconfig held by the provider.** Rejected, because it gives the provider standing write access to the tenant cluster.

## 14. Alternatives considered

- **A ConfigMap or other side-table registry.** It drifts from the objects and has no owner. Rejected.
- **A full host-map snapshot on `ManagedCluster`.** It goes stale, runs into the annotation size limit, and exposes host identity through an object with its own readers. Rejected; the `DPUHostMapping` objects are the projection.
- **A live HTTP API.** It duplicates the Kubernetes API, needs its own authentication and certificate, and the console can watch objects instead. Rejected for phase 1.
- **Keying the drain on the external reboot request.** DPF asks for the reboot only after disruptive work has started, and with the `script` method it never asks. Rejected in favor of the node-effect hold (§8.2).
- **`RollingUpdate` for `DPUSet`s that serve tenant hosts.** It deletes outdated DPUs, and tears down their workers, before any hold. Rejected; use `OnDelete` (§7.2).
- **Per-cluster filtering in the CRD.** Kubernetes RBAC cannot filter by field or label, so the objects are either visible or not. A per-tenant view would need objects in per-tenant namespaces, or an API. Rejected for phase 1; the viewer role is provider-only.
- **Taking the tenant from `DPU.spec.cluster.name`.** That field is the DPU management cluster. Rejected.
- **Matching by MAC or BMC address.** Host-side and DPU-side MACs differ, and addresses are reassigned. The serial is the hardware anchor.
- **Automatic drain from the hub in phase 1.** It has no tenant approval and a large blast radius. Deferred to phase 2.
- **The tenant polling a provider endpoint.** It is a new exposure and cannot prove a safe eviction. Rejected.

## 15. Test and qualification plan

**Unit.**
- Redfish parsing across iDRAC layouts, serial normalization, and ignoring serials DPF doesn't manage.
- Off-origin link rejection, each error class, the readiness race, and idempotent patches.
- Every internal outcome, its bucket and its reason in §9.3, the serial tie-break, and conflicting DPUs on one DPUNode.
- A provider-selected Agent bypasses serial claims; a malformed override or missing Agent never falls back. Cover a cluster binding with a foreign namespace separately.
- Projection naming, labels, full-set garbage collection, the feature flag deleting every object, and the startup cleanup when APIs are missing.
- `DrainRequired` from the hold annotation (`"true"`, `"false"`, the object missing, the object present before the hold is armed) on every row of the `DPUNode`. `ReprovisionPending` from `DPU.status.outdated`.

**envtest.** BMO, Assisted, AgentMachine and Machine CRDs with a fake Redfish. Seed the full chain. Then cover: project, clear, hold set and released, remap after an Agent rebinds, BMH removal and restore, a cluster name that has no `ManagedCluster` object, and the feature staying off when APIs are missing.

**Lab (live hub, using only the hub kubeconfig).**
- Set and clear the hold and reboot annotations on objects DPF does not manage. Never change them on a real `DPUNodeMaintenance` or `DPUNode`, because DPF acts on both.
- Transient and permanent BMC failures.
- Ambiguity with a duplicate BMH.
- `kubectl get`/`describe dpuhostmapping` with a scoped service account.
- Operator restart.
- Console watch failure showing the error alert.
- Do not delete Agents, Machines or `ManagedCluster`s on a lab hub, because CAPI and ACM will repair or tear down the cluster. Those paths are covered by envtest.

**Qualification on hardware (a spare chassis, then one non-critical existing Node).**
- On the spare chassis, the hold appears with no drain target. After the release the host is installed, and its row maps to the new Node.
- DPF discovers the BlueField-3 while it is in NIC mode, and the host BMC reports the same serial (Q3).
- Convert the existing Node through the handoff (§7.3) with `nodeEffect.hold: true`. The page lists the host as held, with the correct Node, before any disruptive step.
- After the release, the mode-change power cycle and the post-BFB reboot run through the script with the requested method. The Node stays cordoned until the DPU is `Ready`.
- After reinstallation the reserved host maps to the replacement Node in the intended cluster; its hostname or IP is not used as proof.
- The negative management paths still hold after conversion.
- Day two: run one BFB upgrade with `OnDelete` as in §7.4. The DPU's worker Node leaves the `DPUCluster` only after the x86 Node is drained.

**Phase 2 (when designed).** The approval lifecycle, a stale approval, a blocked drain, BMH deletion mid-operation, cluster recreation mid-operation, and rejection of the automatic power action.

## 16. Open questions

1. **Existing hosts.** Do the existing hosts have hub `BareMetalHost`, `Agent`, `AgentMachine` and `Machine` objects, that is, were they installed through the Agent platform on this hub? If not, the chain cannot resolve, and a different path to the Node is needed (for example BMH to a Node by `providerID` or hostname). That path would need its own design.
2. **Same hub.** Is the DPF hub the management cluster that already hosts the control planes, or are those clusters imported into ACM from elsewhere? The design assumes they are on the same hub.
3. **Discovery in NIC mode.** Does `DPUDiscovery` find a BlueField-3 that is still in NIC mode, and does every host BMC model in the fleet expose its serial?
4. **Visibility before any `DPU` object exists.** With the node-effect hold, US-3 is no longer needed for a safe drain. Is it still wanted for planning?
5. **Phase 2 timing.** Manual drain and a manual hold release are the first-release assumption, and the reboot can already be automated through the script (US-7). Is phase 2 wanted for a later drop?
6. **Approval object and proof.** Which object represents the request and the approval (for example `NodeMaintenance`), who creates it, and what counts as "drained": Node conditions, eviction evidence, tenant acknowledgement, or all of them?
7. **Approval lifetime.** How long is an approval valid?
8. **Power path.** The zero-trust design keeps BMO/Ironic as the only executor of host power. How does the reboot script ask BMO to perform the requested method? BMO reboots only hosts it manages, and Assisted marks installed BMHs as detached. If BMO cannot do it, is Redfish with the BMH's BMC credentials an acceptable exception?
9. **Start times in the console.** The objects record when each hold and request started. Should the page show those times in the table, or is `kubectl` enough for phase 1?
10. **Copyable command.** Should the console offer a copyable drain command, or only the Node and cluster identity?
11. **Approval identity.** If ACM carries a drain approval, how will the provider verify which tenant administrator approved it and for which Node?
12. **Standalone tenant clusters.** Is a standalone tenant cluster in scope? If so, is it installed through the hub's Assisted/Agent flow, which this chain needs? An independent install needs a separate BMH → Node path.
13. **Hold coverage.** Does every DPF operation that disrupts the host pass through the node effect? This design relies on it for DPU creation. A metadata-only node-effect rerun (`applyOnLabelChange`) is DPF-side configuration that `DPUDeployment` does not expose, so it is out of scope here. In-place reconfiguration and DPU recovery need checking. Anything that bypasses the hold needs its own drain point.
14. **Who sets the guard rails.** Which component sets `nodeEffect.hold: true` and `strategy.type: OnDelete` on the `DPUSet`s that serve tenant hosts? Should this operator warn when one of them uses `RollingUpdate` or has no hold?
