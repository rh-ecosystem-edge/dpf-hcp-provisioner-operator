# DPU host mapping

Phase 1 projects a DPF external host-reboot request into `DPUHostMapping` objects
that the console reads. It does not drain or reboot anything; phase 2 will.

## Mapping chain

The DPU and the host meet physically at PCIe. The one value both sides expose is
the DPU serial:

```
DPUNode  ←  DPU.spec.dpuNodeName  ←  DPU.spec.dpuDeviceName  ←  DPUDevice.spec.serialNumber
DPUDevice.serial  ↔  BareMetalHost  host.dpu.hcp.io/dpu-serials
BMH  ←  Agent label agent-install.openshift.io/bmh
Agent.spec.clusterDeploymentName  →  ManagedCluster
Agent label agentMachineRef + annotation agentMachineRefNamespace
  →  AgentMachine (capi-provider.agent-install.openshift.io, or the older
     infrastructure.cluster.x-k8s.io group)
  →  owner Machine.status.nodeRef  →  tenant Node
```

## BMH inventory resolver

`internal/controller/bmhinventory` is the only component that reads BMC secrets
and calls Redfish. It watches `BareMetalHost`s and `DPUDevice`s (the two halves
of the serial link) and:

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
4. Collects NVIDIA/Mellanox `SerialNumber` values, trims them, and keeps only
   the serials DPF actually manages (`DPUDevice.spec.serialNumber`). A ConnectX
   NIC on the same host is filtered out by that intersection.
5. Merge-patches `host.dpu.hcp.io/dpu-serials` on the BMH and removes
   `host.dpu.hcp.io/dpu-serials-error` on success.

No serial found → no annotation change, `DPUSerialNotFound` event, and any
previous error annotation is cleared. A scan that is confident the host has no
DPU at all (the NIC inventory is populated and contains no BlueField PCI
function) also clears `host.dpu.hcp.io/dpu-serials`, so a reused or moved BMH
cannot keep claiming a host. A scan whose inspection is still unknown leaves the
last good serials untouched. A BMC failure updates
`host.dpu.hcp.io/dpu-serials-error` with a stable reason
(`AuthenticationFailed`, `Unsupported`, `Unavailable`) and leaves the last good
serials untouched. Authentication and unsupported-configuration failures retry
at the 10-minute resync; transient network or 5xx failures retry after 30
seconds. Neither returns a reconcile error, so there is no error-backoff loop. Annotation
patches are optimistic-locked, so a BMH recreated under the same name cannot
receive a stale scan result.

The annotation links the BMH to DPF's `DPUDevice`s, so a device created,
deleted or re-serialized re-runs the affected hosts instead of waiting for the
resync. The fan-out is narrow: a new serial re-scans the hosts that do not
claim it yet and can still match (an inspected host reporting a DPU, or a host
whose inspection has not populated the NIC list), while a removed serial
re-scans only the hosts whose annotation claims it. Status-only `DPUDevice`
updates are ignored.

Every Redfish `@odata.id` is resolved against the configured BMC origin before
it is fetched. An absolute link to another host, a plain-HTTP link, or a link
with embedded credentials fails the scan as `Unsupported` rather than sending
the BMC credentials off-origin. Errors from optional sub-collections are ignored
only when they mean absent, unsupported, or forbidden (4xx); a 5xx or timeout on
any member makes the whole scan transient, so a half-ready BMC is retried
instead of being read as "no serial".

A BMC that answers but has not populated its inventory yet — the post-power-on
race fixed in openshift-dpf #545 — needs a retry that no Kubernetes watch can
provide: the inventory becoming ready changes no object. So when the scan finds
no DPU serial DPF manages but the BMH hardware reports a DPU (BlueField-2,
BlueField-3, BlueField-4, or the ConnectX-9 cards of a BlueField-4 CMX), the
resolver retries every 30 seconds with a stable `NotReady` reason and a
`BMCSerialNotReady` event. The retry is not bounded and keeps no state: the
decision is a pure function of the BMH. Nothing is timed or remembered — a host
whose inspection has not run yet waits for the resync, because inspection
completing is itself a BMH update that wakes the controller. A host whose NIC
inventory is populated with no DPU likewise waits for the 10-minute resync.
Last good serials are never cleared on the NotReady path. The controller ignores its own annotation
patches (the two `host.dpu.hcp.io/dpu-serials*` keys) in the BMH update
predicate, so patching the message cannot self-trigger the loop.

## Projection

`internal/controller/dpuhostmapping` runs one projector. Every relevant change (DPU,
DPUNode, BareMetalHost, Agent, AgentMachine, Machine, the operator config, and the
projector's own objects) enqueues a single work item; the reconciler rebuilds the
row set from the informer cache and reconciles it into `DPUHostMapping` objects.

- One namespaced `DPUHostMapping` per row, next to its source: a DPU's row has
  the DPU's namespace and name and an owner reference to the DPU, so deleting
  the DPU garbage-collects it. A live DPUNode with no DPU object gets
  `node-<dpuNode>`, owned by the DPUNode. DPF names DPUs `<dpuNode>-<serial>`, so
  the prefix keeps the two apart. The owner references set no
  `blockOwnerDeletion`, which would need update on the DPU's finalizers.
- `spec` names the source (`dpuName`, `dpuNodeName`) and is immutable (CEL
  `self == oldSelf`). A changed identity is a delete and a recreate.
- `status` is written through the status subresource. It carries the tenant
  (`cluster`), `serial`, `host`, `node`, typed references (`bareMetalHostRef`,
  `agentRef`, `agentMachineRef`, `machineRef`, each with `apiVersion` and `kind`
  so the console can link the served version), and two conditions:
  - `Mapped`: the reason is the mapping state and decides the status: `True`
    for `Synced`, `Unknown` for `NodeJoining` and `AgentUnbound`, `False` for
    every other reason. The message explains it.
  - `RebootRequired`: `True` (`ExternalRebootRequested`) while DPF waits for an
    external reboot, `False` (`NoRebootRequested`) otherwise. While `True`, its
    `lastTransitionTime` is DPF's own request time when DPF records one, and
    otherwise when the operator first observed the request (see
    [Request time](#request-time)).
  A condition whose status does not change keeps its `lastTransitionTime`, so an
  unchanged row is never rewritten.
- The full-set diff is the garbage collector: objects that are no longer desired
  are deleted. Disabling `dpuHostMappingEnabled` deletes every projection. The chart
  ships the CRD without `helm.sh/resource-policy: keep`, so `helm uninstall`
  removes the CRD and its objects.
- The whole type is the projector's output: every `DPUHostMapping` that is not a
  current row is deleted, so the object set always equals the row set. No
  ownership label is needed for that; the API type is the boundary. A failure
  on one row does not stop the others; the errors are returned together and the
  run is retried.
- Labels for selection: `host.dpu.hcp.io/cluster` (tenant or `unattributed`) and
  `host.dpu.hcp.io/dpu-node`. `oc get dhm -A -l host.dpu.hcp.io/cluster=<tenant>`
  lists one tenant's hosts.
- No events and no ManagedCluster writes. `kubectl describe dpuhostmapping` shows the
  same conditions the page renders.

### Binding model

The mapping is strict: the tenant comes only from an Agent
(`spec.clusterDeploymentName.name`). `DPU.spec.cluster.name` is the DPU
management cluster and is never used as a tenant.

One annotation on the DPUNode expresses a manual binding:

- `host.dpu.hcp.io/agent: <ns>/<agent>` — **user-owned override**. The operator
  never writes it. When present, lookup starts at the named Agent and skips BMH
  claims entirely. The host name, if available, comes from the Agent's BMH label;
  `bareMetalHostRef` is unset. Tenant binding and Machine checks still apply.
  A malformed reference is `Invalid`; a missing Agent is `AgentMissing`. Neither
  falls back to automatic mapping.

Without the annotation, the projector follows serial → BMH → Agent. Removing
an override restores that automatic path; inventory discovery is independent.

The tenant comes only from `Agent.spec.clusterDeploymentName.name`, the
ClusterDeployment name; its `namespace` is not checked. On HyperShift the Agents
live in `HostedCluster.spec.platform.agent.agentNamespace`, often a shared
hardware namespace, while cluster-api-provider-agent copies the ClusterDeployment
reference from the AgentCluster in the hosted control-plane namespace, so the
binding normally names another namespace. The AgentMachine is looked up in the
namespace of the Agent's `agentMachineRefNamespace` annotation for the same
reason. The association is name-based: Assisted's
late binding means an Agent can be created unbound and bound later, so creation
timestamps cannot tell a recreated ManagedCluster apart from a legitimate late
bind. Full ClusterDeployment/ManagedCluster UID linkage is deferred.

The manual annotation is not a selector. The projector enumerates every DPU (and
every live DPUNode without a DPU) and resolves each one from scratch; nothing
filters by an annotation. Phase 2 must act on the resolved BMH, Agent, Machine
and Node references, not on a static annotation.

### Status

The `Mapped` reason is the mapping state, and the status follows from the reason
alone: `Synced` is `True`; `NodeJoining` and `AgentUnbound` (waiting on the
tenant) are `Unknown`; `Ambiguous`, `Invalid`, `AgentMissing`, `Unmapped` and
`Orphan` are `False`. The message explains the reason. The operator publishes no
coarser grouping; the console derives its own from status and reason. The state
is the first failing step in the chain order (serial → BMH → Agent → tenant →
AgentMachine → Machine → Node); a missing DPUNode is `Orphan`, a healthy link
without a node is `NodeJoining`, and conflicting DPUs on one node are
`Ambiguous`. The `RebootRequired` condition is independent of `Mapped`.

When two resolvable DPUs on one DPUNode point at different hosts or Agents, all
their rows are `Ambiguous` and unattributed. Unresolved members do not take part
in that agreement check.

Automatic mapping reports `Ambiguous` when multiple BareMetalHosts claim the
same serial. A provider-selected Agent bypasses that lookup; it neither verifies
nor clears the competing inventory claims.

A live DPUNode whose DPU object is missing still gets a row: it carries the
DPUNode and the reboot flag, no serial or DPU, and resolves the host and tenant
only through the manual Agent annotation; without it the row is unattributed.

### Visibility

The mappings are hub-admin data: they name every tenant's hosts, nodes and
Agents. Tenants are a grouping (the `host.dpu.hcp.io/cluster` label), not an
access boundary. The rows live in the DPF namespace next to the DPUs, but the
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
- Projector: `BareMetalHost`, `Agent`, `AgentMachine` (one of the served groups),
  `Machine` (preferred served version), `DPU`, `DPUNode`.

Installing those APIs later requires an operator restart. Rows left by an
earlier run are owned by their DPU or DPUNode, so they are garbage-collected
with it.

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

- No BMH / no Agent: the row is `Unmapped`/`AgentMissing`; no event is written.
- Two BMHs claim the same serial, or two Agents claim one BMH: `Ambiguous`.
- Missing AgentMachine/Machine: `Invalid`, with the failing reference in the `Mapped` message.
- Machine has no `status.nodeRef`: `NodeJoining`, and the reboot flag stays.
- Agent deleted: the row falls back to `AgentMissing` on the next reconcile.
- BMC vendor that does not expose the serial: fall back to an inventory-written
  `host.dpu.hcp.io/dpu-serials` annotation.
- A resolution error (API unavailable) fails the reconcile and retries; the
  previous objects stay in place.

## Identity for phase 2

`Machine.status.nodeRef.uid` is empty in this deployment. Object refs are
namespace/name pairs. Phase 2 must resolve the target from the live DPU/DPUNode
and Agent/Machine chain, re-read each BMH, Agent and Machine before acting on it,
and verify the Node through ACM; a vanished cluster or host cancels the
operation. It must never rely on a static annotation.
