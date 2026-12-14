# DPU host mapping

The operator projects one `DPUHostMapping` per physical card (`DPUDevice`) so the
hub administrator can see which server holds the card and which tenant worker to
drain. The mapping is informational: the operator never drains workers, releases
holds or reboots servers, and a mapping never authorizes any of those.

## Mapping chain

The card and the host meet physically at PCIe. The one value both sides expose
is the card serial:

```
DPUDevice.status.serialNumber (Ready=True)  ↔  BareMetalHost  host.dpu.hcp.io/hardware-serials
BMH  ←  Agent label agent-install.openshift.io/bmh
Agent.spec.clusterDeploymentName  →  ManagedCluster
Agent label agentMachineRef + annotation agentMachineRefNamespace
  →  AgentMachine (capi-provider.agent-install.openshift.io, or the older
     infrastructure.cluster.x-k8s.io group)
  →  owner Machine.status.nodeRef  →  tenant Node

DPUNode.spec.dpus  →  DPUDevice        (override, holds, reboot requests)
DPU.spec.dpuDeviceName  →  DPUDevice   (phase, outdated state)
```

## BMH inventory resolver

`internal/controller/bmhinventory` is the only component that reads BMC secrets
and calls Redfish. It watches `BareMetalHost` objects and:

1. Reads `spec.bmc.address`, `spec.bmc.credentialsName`, and
   `spec.bmc.disableCertificateVerification`.
2. Reads the credentials Secret (`username`/`password`); credentials are never
   logged. The scan only runs after BMO has validated the BMC credentials
   (`status.goodCredentials`): a host whose BMC has never answered is BMO's
   problem first, and its status update wakes the resolver when it changes.
3. Walks `/redfish/v1/Chassis` and `/redfish/v1/Systems`, following
   `PCIeDevices` and `NetworkAdapters` where present. It accepts a collection
   reference, an inline device array, or an inline link array. On iDRAC the
   BlueField appears under `Chassis/System.Embedded.1/PCIeDevices` and
   `NetworkAdapters/NIC.Slot.7`.
4. Stores the sanitized hardware serials in `host.dpu.hcp.io/hardware-serials`
   and the scan time and input fingerprint in `host.dpu.hcp.io/hardware-serials-scan`.
   The mapping controller matches devices against this inventory without another BMC scan.

Registration, changes to BMC settings or validated credentials, and completed
Metal3 inspections trigger scans. To refresh manually, the hub administrator
removes the scan annotation. After moving a card, refresh both servers.

Every Redfish `@odata.id` is resolved against the configured BMC origin before
it is fetched. An absolute link to another host, a plain-HTTP link, or a link
with embedded credentials fails the scan as `Unsupported` rather than sending
the BMC credentials off-origin. Errors from optional sub-collections are ignored
only when they mean absent, unsupported, or forbidden (4xx); a 5xx or timeout on
any member makes the whole scan transient, so a half-ready BMC is retried
instead of being read as "no serial".

A temporarily empty inventory reports `NotReady` and retains the last known
serials while DPU hardware remains plausible. A failed BMC read also preserves
the last known serials. If inspection confirms no DPU hardware, the resolver
stops using the old serials.

## Projection

`internal/controller/dpuhostmapping` runs one projector. Every relevant change
(DPUDevice, DPU, DPUNode, DPUNodeMaintenance, BareMetalHost, Agent, AgentMachine,
Machine, the operator config, and the projector's own objects) enqueues a single
work item; the reconciler rebuilds the row set from the informer cache and
reconciles it into `DPUHostMapping` objects.

- One namespaced `DPUHostMapping` per card: it has the `DPUDevice`'s namespace
  and name and an owner reference to the device. Deleting or replacing the
  card's `DPU` keeps the mapping; deleting the device garbage-collects it. The
  card is visible before provisioning, in NIC or DPU mode.
- A DPUNode whose hold or external reboot request no card row shows gets a
  temporary mapping owned by the DPUNode. Its name is `node-<dpuNode>` or,
  if a card already uses that name, `node-<hash>`. This can happen when no
  device exists or multiple DPUNodes list the same device.
  The owner references set no `blockOwnerDeletion`, which would need
  update on the source's finalizers.
- `spec` names exactly one source (`dpuDeviceName`, or `dpuNodeName` on a
  temporary mapping) and is immutable (CEL `self == oldSelf`). A changed
  identity is a delete and a recreate.
- `status` is written through the status subresource. It carries the tenant
  (`cluster`), `serial`, `dpuMode` (`nic` or `dpu`, copied from
  `DPUDevice.status.dpuMode`), `dpuNodeName`, `dpuName`, `dpuPhase`, `host`,
  `node`, typed references (`bareMetalHostRef`, `agentRef`, `agentMachineRef`,
  `machineRef`, `holdRef`, each with `apiVersion` and `kind` so the console can
  link the served version), and four independent conditions: `Mapped`,
  `ProvisioningOnHold`, `ReprovisionPending` and `RebootRequired`.
- `status.node` is set only while `Mapped` is `True` with reason `Synced`. A
  broken mapping clears it but keeps the references it still resolves.
- A condition whose status does not change keeps its `lastTransitionTime`, so an
  unchanged row is never rewritten.
- The whole type is the projector's output: every `DPUHostMapping` that is not a
  current row is deleted, so the object set always equals the row set.
  Disabling `dpuHostMappingEnabled` deletes every projection. A failure on one
  row does not stop the others; the errors are returned together and the run is
  retried. The chart ships the CRD without `helm.sh/resource-policy: keep`, so
  `helm uninstall` removes the CRD and its objects.
- Labels for selection: `host.dpu.hcp.io/cluster` (tenant or `unattributed`) and
  `host.dpu.hcp.io/dpu-node`. `oc get dhm -A -l host.dpu.hcp.io/cluster=<tenant>`
  lists one tenant's cards.
- No events and no ManagedCluster writes. `kubectl describe dhm` shows which
  link failed.

### Binding model

Each card is resolved on its own. Automatic matching waits for the device to be
`Ready=True` with an observed serial in `DPUDevice.status.serialNumber`; the spec
serial is not evidence. Exactly one BareMetalHost must list that serial in its
`host.dpu.hcp.io/hardware-serials` inventory. The projector reads only that
inventory and never asks for a BMC scan.

The tenant comes only from an Agent (`spec.clusterDeploymentName.name`).
`DPU.spec.cluster.name` is the DPU management cluster and is never used as a
tenant.

One annotation on the DPUNode expresses a manual binding:

- `host.dpu.hcp.io/agent: <ns>/<agent>` — **user-owned override**. The operator
  never writes it. It applies to every card the DPUNode lists: lookup starts at
  the named Agent, without waiting for a serial and without reading BMH
  inventory. The host name, if available, comes from the Agent's BMH label;
  `bareMetalHostRef` is unset. Tenant binding and Machine checks still apply.
  A malformed reference is `Invalid`; a missing Agent is `AgentMissing`. An
  override on a card that more than one DPUNode lists is `Invalid`. None of
  these falls back to automatic mapping.

The tenant comes only from `Agent.spec.clusterDeploymentName.name`, the
ClusterDeployment name; its `namespace` is not checked. On HyperShift the Agents
live in `HostedCluster.spec.platform.agent.agentNamespace`, often a shared
hardware namespace, while cluster-api-provider-agent copies the ClusterDeployment
reference from the AgentCluster in the hosted control-plane namespace, so the
binding normally names another namespace. The AgentMachine is looked up in the
namespace of the Agent's `agentMachineRefNamespace` annotation for the same
reason. The association is name-based: Assisted's late binding means an Agent
can be created unbound and bound later, so creation timestamps cannot tell a
recreated ManagedCluster apart from a legitimate late bind.

### Status

The `Mapped` reason is the mapping state, and the status follows from the reason
alone: `Synced` is `True`; `NodeJoining` and `AgentUnbound` (waiting on the
tenant) are `Unknown`; `Ambiguous`, `Invalid`, `AgentMissing` and `Unmapped` are
`False`. The state is the first failing step in the chain order (serial → BMH →
Agent → tenant → AgentMachine → Machine → Node).

- `Unmapped`: the device is not `Ready` with an observed serial yet, or no BMH
  inventory lists the serial. `Ambiguous`: more than one BMH inventory lists the
  serial, or more than one Agent names the BMH. The operator never chooses.
- Sharing a DPUNode is not evidence that two cards share a server. Two cards on
  one DPUNode resolve independently; if only one serial matches, the other card
  stays `Unmapped`.

The DPUNode is the one that lists the card in `spec.dpus`. A card no DPUNode
lists still resolves through its serial and carries no DPUNode signals. A card
listed by more than one DPUNode has no `dpuNodeName`; each DPUNode's signals stay
on its temporary mapping instead of being merged.

`ProvisioningOnHold` reads DPF's node-effect hold on the card's DPUNode
(`<dpuNode>-hold` DPUNodeMaintenance) the way DPF evaluates it: `True`
(`NodeEffectHold`) while DPF is paused at the hold, `Unknown` (`HoldError`) when
the annotation cannot be parsed, and `False` with its own reason otherwise.
`False` does not mean a drain is unnecessary. `ReprovisionPending` comes from the
card's `DPU`, when one exists. `RebootRequired` comes from the card's DPUNode.

### Visibility

The mappings are hub-admin data: they name every tenant's hosts, nodes and
Agents. Tenants are a grouping (the `host.dpu.hcp.io/cluster` label), not an
access boundary. The rows live in the DPF namespace next to the devices, but the
console plugin watches `DPUHostMapping`s across all namespaces, which is a
cluster-wide LIST: a RoleBinding in the DPF namespace is not enough and the
page gets a 403. Hub admins are granted the `dpuhostmappings-viewer` ClusterRole
with a ClusterRoleBinding. The role is deliberately not aggregated into
`view`/`admin`, because every row exposes a tenant's host, node and Agent
names.

## Trigger

Only the DPF external hold publishes. The `script` path also sets
`DPUNodeRebootInProgress=True`, but only after creating the reboot Job, so it
cannot distinguish "please reboot" from "I already rebooted". The lab's current
`custom-reboot-script` DPUNode is therefore ignored; switch the DPUNode to
`external` for the pre-reboot notification.

### Request time

Only a newer DPF records when it asked: it sets `RebootInProgress=True` with
reason `WaitForExternalReboot` on the DPUNode, and that condition's
`lastTransitionTime` becomes the `RebootRequired` transition time. The pinned
DPF sets only the annotation, so the transition time is when the operator first
observed the request; it stays put while the request stands. The DPU's
`Rebooted=False` condition with reason `WaitingForManualPowerCycleOrReboot` is
not used: it stays on a DPU that is already `Ready`, and its
`lastTransitionTime` does not move when DPF asks again, so a new request would
show the old time.

## Activation

The projector registers only when its APIs exist:

- Resolver: `metal3.io/v1alpha1 BareMetalHost`.
- Projector: `BareMetalHost`, `Agent`, `AgentMachine` (one of the served groups)
  and `Machine` (preferred served version).

The DPF `DPUDevice`, `DPU`, `DPUNode` and `DPUNodeMaintenance` APIs are an
operator prerequisite and are not checked here.

Installing those APIs later requires an operator restart. Rows left by an
earlier run are owned by their DPUDevice or DPUNode, so they are
garbage-collected with it. Upgrading from the DPU-keyed shape deletes the old
rows (their spec names `dpuName`) and creates one per device.

The whole feature is behind `DPFHCPProvisionerConfig.spec.dpuHostMappingEnabled`
(default `true`). Setting it to `false` deletes every projection and stops the
inventory resolver; the controllers watch the config, so the change applies
without a restart. A missing config CR means enabled — only an explicit `false`
disables the feature.

The CAPI `Machine` version and the AgentMachine group are chosen once at
startup from the served APIs: `cluster.x-k8s.io/v1beta2` is preferred over
`v1beta1`, and `capi-provider.agent-install.openshift.io` is preferred over
`infrastructure.cluster.x-k8s.io`. The same clusters are supported either way.

## Failure modes

- Device not `Ready` or no observed serial, or no BMH inventory lists it:
  `Unmapped`; no event is written.
- Two BMH inventories list the same serial, or two Agents name one BMH:
  `Ambiguous`. After moving a card, refresh the inventory on both hosts.
- No Agent or an unbound Agent: `AgentMissing`/`AgentUnbound`.
- Missing AgentMachine/Machine, or a broken override: `Invalid`, with the
  failing reference in the `Mapped` message.
- Machine has no `status.nodeRef`: `NodeJoining`; the signals stay.
- A resolution error (API unavailable) fails the reconcile and retries; the
  previous objects stay in place.

An empty `node` does not mean the server is unused. Before disruptive work,
identify the worker another way and arrange a drain, or confirm independently
that the server is unused. Object refs are namespace/name pairs; anything that
acts on a host must re-resolve it from the live objects, never from a mapping.
