# Host reboot notifier

Phase 1 surfaces a DPF external host-reboot request on the tenant cluster's ACM
`ManagedCluster`. It does not drain or reboot anything; phase 2 will.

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
and calls Redfish. It watches `BareMetalHost`s and:

1. Reads `spec.bmc.address`, `spec.bmc.credentialsName`, and
   `spec.bmc.disableCertificateVerification`.
2. Reads the credentials Secret (`username`/`password`); credentials are never
   logged.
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
at the 10-minute resync; transient network or 5xx failures retry after a minute.
Neither returns a reconcile error, so there is no error-backoff loop. Annotation
patches are optimistic-locked, so a BMH recreated under the same name cannot
receive a stale scan result.

Every Redfish `@odata.id` is resolved against the configured BMC origin before
it is fetched. An absolute link to another host, a plain-HTTP link, or a link
with embedded credentials fails the scan as `Unsupported` rather than sending
the BMC credentials off-origin. Errors from optional sub-collections are ignored
only when they mean absent, unsupported, or forbidden (4xx); a 5xx or timeout on
any member makes the whole scan transient, so a half-ready BMC is retried
instead of being read as "no serial".

A BMC that answers but has not populated its inventory yet — the post-power-on
race fixed in openshift-dpf #545 — is handled separately. When the scan finds no
DPU serial DPF manages and the BMH hardware reports a DPU (BlueField-2,
BlueField-3, BlueField-4, or the ConnectX-9 cards of a BlueField-4 CMX), or the
NIC inventory is still empty while the BMH is registering/preparing/provisioning
or recorded an operation in the last 15 minutes, the resolver retries every 10
seconds for two minutes with a stable `NotReady` reason and a
`BMCSerialNotReady` event, then gives up to the resync. The window is time-based
per BMH, not attempt-counted, so a spurious reconcile cannot consume it; a
reason change (for example inspection completing and reporting a BlueField) or
a BMH spec change (for example a new BMC address or credentials name) starts a
fresh window, and a successful match clears the state. An in-place change to the
credentials Secret data does not bump the BMH generation, so it is picked up at
the next resync rather than restarting the fast window. A host whose NIC
inventory is populated with no DPU settles immediately. Last good serials are
never cleared on the NotReady path. The controller ignores its own annotation
patches (the two `host.dpu.hcp.io/dpu-serials*` keys) in the BMH update
predicate, so patching the message cannot self-trigger the loop.

## Notifier

`internal/controller/hostreboot` reconciles each `ManagedCluster`:

1. Lists live DPUNodes (external method plus the DPF reboot annotation; the
   pinned DPF does not set a DPUNode condition). `since` comes from the DPU's
   `Rebooted` condition with reason `WaitingForManualPowerCycleOrReboot`.
2. Resolves DPU → serial → BMH → Agent → cluster/Node as above.
3. Groups hosts by BMH and writes `host.dpu.hcp.io/reboot-required` on the
   ManagedCluster plus the `HostRebootRequired` condition.
4. Serves the full live mapping from the same informer cache over the host API
   (see below). Nothing about the mapping is stored on the cluster.

The annotation is the machine-readable reboot snapshot:

```json
{
  "version": 1,
  "clusterUID": "c3137fec-...",
  "hosts": [
    {
      "bmh": {"namespace": "clusters-tenant", "name": "nvd-srv-23"},
      "node": "e8-9e-49-91-b1-3e",
      "agent": {"namespace": "clusters-tenant", "name": "827ceea8-..."},
      "dpuNodes": [{"namespace": "dpf-operator-system", "name": "dpu-node-worker-1"}],
      "dpuDevices": ["mt2536600emj"],
      "method": "",
      "since": "2026-12-02T10:00:00Z"
    }
  ],
  "invalidSources": []
}
```

The condition is the human summary: `True/HostRebootPending` with a count and at
most five host names, `True/HostMappingInvalid` for live sources that resolve to
this cluster but lack an AgentMachine/Machine, `True/HostRebootRecordTooLarge`
above 200 KiB, and `False/NoHostRebootRequired` otherwise.

## Live host API

The console page does not read a stored mapping. The operator serves
`GET /v1/hosts` on `:8082` over TLS (service-CA certificate) from the same
informer cache the reconciler uses. The `ConsolePlugin` declares a proxy to the
operator Service with `authorization: UserToken`, so the console forwards the
logged-in user's token; the API lists ManagedClusters with that token and only
returns clusters the user may see. The response is computed per request, so it
is as fresh as the watches and there is no snapshot to go stale, no size limit,
and nothing to patch.

Each cluster is returned as `{cluster, machineApiVersion,
agentMachineApiVersion, dpus[]}`; an entry carries the resolved DPU, DPUNode,
BMH, Agent, AgentMachine, Machine, node, status, reason and `since`.

### Binding model

The mapping is strict: the tenant comes only from an Agent
(`spec.clusterDeploymentName.name`). `DPU.spec.cluster.name` is the DPU
management cluster and is never used as a tenant.

Two annotations on the DPUNode express the binding:

- `host.dpu.hcp.io/agent: <ns>/<agent>` — **user-owned override**. The operator
  never writes it.
- `host.dpu.hcp.io/bmh: <ns>/<bmh>` — **operator-owned host evidence**, written
  as soon as the serial resolves to exactly one BMH, even before an Agent
  exists. It is **last-known evidence, not a binding**: the authoritative
  attribution is always recomputed from the Agent, and the annotation is read
  only when the live serial chain is missing (for example, when the BMH object
  was deleted). It never grants a tenant on its own.
- `host.dpu.hcp.io/bmh-uid` — the evidenced BMH's UID, also operator-owned.
  A BMH deleted and recreated under the same name gets a new UID; if the live
  object no longer matches the recorded UID, the evidence is ignored, so a
  reused host name cannot re-attribute an old request to the host's next
  tenant. Evidence written before this annotation existed is still trusted.

Precedence: manual agent > operator BMH evidence (resolve the Agent by its
`agent-install.openshift.io/bmh` label) > live serial → BMH → Agent. Live
discovery wins over stale evidence: the annotation is consulted only when the
serial chain found no BMH (and did not report ambiguity), or when it names the
BMH discovery just found. A manual Agent override is cross-checked against the
discovered host — its BMH label must match and its BMC address must not
contradict the BMH, or the row becomes `Ambiguous`. A manual vs discovered Agent
mismatch is a conflict: the effective tenant is unknown, the row is unattributed,
and both refs are surfaced. No tenant record is published for a conflict.

The `LinkWriter` records the discovered host as last-known evidence and keeps
it while the remembered BMH still claims one of the node's serials. When the
node's serials move to a different BMH and the remembered host no longer claims
them, the evidence is refreshed; while both hosts claim the serial the old value
is kept (ambiguity blocks publication).

The tenant comes only from `Agent.spec.clusterDeploymentName.name`. Its
`namespace` must equal the Agent's own namespace; a binding outside it is
`Invalid`, not a cross-namespace grant. The association is name-based:
Assisted's late binding means an Agent can be created unbound and bound later,
so creation timestamps cannot tell a recreated ManagedCluster apart from a
legitimate late bind. Full ClusterDeployment/ManagedCluster UID linkage is
deferred; until then a recreated cluster under the same name is indistinguishable
from the original (the namespace check and the reassignment of Agents during
provisioning bound the exposure).

The evidence annotation is not a selector. The notifier enumerates live
DPUNodes and resolves each one from scratch; nothing filters DPUNodes with
`-l host.dpu.hcp.io/bmh=...`. Phase 2 must act on the resolved BMH, Agent,
Machine and Node references (revalidated by UID), not on a selection made from
the evidence annotation.

Mapping statuses are `Synced`, `NodeJoining`, `AgentUnbound`, `Invalid`,
`AgentMissing`, `Ambiguous`, `Unmapped`, `Orphan`. `RebootRequired` is an
orthogonal boolean (`rebootRequired` + `since`), not a mapping status. The
legacy `status` field keeps the RebootRequired projection for old plugins;
`mappingStatus` carries the real health.

DPUs with no tenant are returned in `unattributed`; the API only includes that
array when the caller's unfiltered `list managedclusters` succeeds. A named
`?cluster=` request never includes unattributed rows. This is the phase-1 trust
boundary: a successful cluster-scoped LIST is treated as permission to see
hardware with no tenant. The page shows one alert with the total host count and
an "N not attributed" qualifier; a stricter SubjectAccessReview gate is a
follow-up decision.

The per-user client is built from a minimal config carrying only the caller's
bearer token, the API host, and its CA trust. Client certificates,
impersonation, basic auth, exec/auth providers and transport wrappers from the
manager config are never reused.

When two resolvable DPUs on one DPUNode point at different hosts or Agents, the
live API marks all their rows `Ambiguous` and unattributed, matching the
notifier, which refuses to publish either. Unresolved members do not take part
in that agreement check.

A live DPUNode whose DPU object is missing is still returned: the entry carries
the DPUNode and the reboot flag, no serial or DPU, and resolves the host and
tenant through the evidence/manual annotations. Object refs include the object
UID so phase 2 can revalidate them.

An `Invalid` mapping that cannot be attributed to a tenant is never written to
any ManagedCluster record (it would leak host identity across tenants); it is
reported as a DPUNode event and appears only in the API's `unattributed` array.

The `reboot-required` annotation and the condition remain as the
machine-readable contract for alerts, `oc`, and clusters whose operator does not
serve the API; the plugin falls back to them when the API is unavailable.

## Trigger

Only the DPF external hold publishes. The `script` path also sets
`DPUNodeRebootInProgress=True`, but only after creating the reboot Job, so it
cannot distinguish "please reboot" from "I already rebooted". The lab's current
`custom-reboot-script` DPUNode is therefore ignored; switch the DPUNode to
`external` for the pre-reboot notification.

## Activation

Each controller registers only when its APIs exist:

- Resolver: `metal3.io/v1alpha1 BareMetalHost`.
- Notifier: `ManagedCluster`, `BareMetalHost`, `Agent`, `AgentMachine`,
  `Machine`.

Installing those APIs later requires an operator restart.

The CAPI `Machine` version and the AgentMachine group are chosen once at
startup from the served APIs: `cluster.x-k8s.io/v1beta2` is preferred over
`v1beta1`, and `capi-provider.agent-install.openshift.io` is preferred over
`infrastructure.cluster.x-k8s.io`. The same clusters are supported either way.

## Failure modes

- No BMH / no Agent: `HostNotBound` event, no record; the DPUNode condition
  remains the provider-side signal.
- Two BMHs claim the same serial, or two Agents claim one BMH: event, no record.
- Missing AgentMachine/Machine: `HostMappingInvalid`, the DPUNode is listed in
  `invalidSources`.
- Machine has no `status.nodeRef`: the host is still published with an empty
  node, so a live reboot never disappears while the host is joining.
- Agent deleted: the entry drops on the next reconcile.
- BMC vendor that does not expose the serial: fall back to an inventory-written
  `host.dpu.hcp.io/dpu-serials` annotation.

## Identity for phase 2

`Machine.status.nodeRef.uid` is empty in this deployment. The record carries the
Agent UID (`clusterUID` for the cluster). Phase 2 must revalidate the BMH, Agent
and ManagedCluster UIDs and verify the Node through ACM before draining; a
vanished cluster or host cancels the operation. It must resolve the target from
the live DPU/DPUNode and Agent/Machine chain, never from the
`host.dpu.hcp.io/bmh` annotation alone.
