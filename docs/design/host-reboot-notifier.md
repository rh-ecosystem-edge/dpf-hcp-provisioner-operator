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

## Notifier

`internal/controller/hostreboot` reconciles each `ManagedCluster`:

1. Lists live DPUNodes (external method plus the DPF reboot annotation; the
   pinned DPF does not set a DPUNode condition).
2. Resolves DPU → serial → BMH → Agent → tenant → AgentMachine → Machine → Node
   as above. A serial-less DPU on a node with a serial-bearing sibling is not
   attributed.
3. Groups rows into hosts by BMH, then Agent, then Node, and writes the
   `HostRebootRequired` condition on the ManagedCluster. Nothing else is written
   to the cluster.

The condition is the only stored signal: `True/HostRebootPending` with the host
count and at most five node names, `True/HostMappingInvalid` for live sources
that resolve to this cluster but lack an AgentMachine/Machine, and
`False/NoHostRebootRequired` otherwise. The detailed mapping, including `since`,
is served live by the host API and never stored.

## Live host API

The console page does not read a stored mapping. The operator serves
`GET /v1/hosts` on `:8082` over TLS (service-CA certificate) from the same
informer cache the reconciler uses. The console plugin chart's `ConsolePlugin`
declares a proxy to the operator Service with `authorization: UserToken`, so the
console forwards the
logged-in user's token; the API asks the API server what that user may see and
returns only that. The response is computed per request, so it is as fresh as
the watches and there is no snapshot to go stale, no size limit, and nothing to
patch.

Each cluster is returned as `{cluster, machineApiVersion,
agentMachineApiVersion, dpus[]}`; an entry carries the resolved DPU, DPUNode,
BMH, Agent, AgentMachine, Machine, node, status, reason and `since`.

The server waits for its serving certificate before it listens. The chart
mounts the service-CA secret as optional so the pod can start first; the API
server polls for `tls.crt`/`tls.key` and starts as soon as service-ca writes
them, instead of staying off until the next restart. With no certificate
directory configured (local runs) it serves plain HTTP, which the console
proxy cannot use; the chart always mounts the certificate.

### Binding model

The mapping is strict: the tenant comes only from an Agent
(`spec.clusterDeploymentName.name`). `DPU.spec.cluster.name` is the DPU
management cluster and is never used as a tenant.

One annotation on the DPUNode expresses a manual binding:

- `host.dpu.hcp.io/agent: <ns>/<agent>` — **user-owned override**. The operator
  never writes it. It is accepted only when the Agent's
  `agent-install.openshift.io/bmh` label and namespace match the host the serial
  chain found; otherwise the row is `Ambiguous` and no tenant is published. A
  manual Agent also resolves an otherwise ambiguous host (two Agents claiming
  the same BMH).

Precedence: manual agent > live serial → BMH → Agent. The manual override is
the only stored binding; there is no host evidence annotation. When the BMH
object is gone (for example during a reinstall) the serial chain cannot run, so
a live request is unattributed until the host is discoverable again.

The tenant comes only from `Agent.spec.clusterDeploymentName.name`. Its
`namespace` must equal the Agent's own namespace; a binding outside it is
`Invalid`, not a cross-namespace grant. The association is name-based:
Assisted's late binding means an Agent can be created unbound and bound later,
so creation timestamps cannot tell a recreated ManagedCluster apart from a
legitimate late bind. Full ClusterDeployment/ManagedCluster UID linkage is
deferred; until then a recreated cluster under the same name is indistinguishable
from the original (the namespace check and the reassignment of Agents during
provisioning bound the exposure).

The manual annotation is not a selector. The notifier enumerates live DPUNodes
and resolves each one from scratch; nothing filters DPUNodes by an annotation.
Phase 2 must act on the resolved BMH, Agent, Machine and Node references
(revalidated by UID), not on a static annotation.

The API exposes a coarse `status` bucket users act on — `Ready`, `Pending`,
`Conflict`, `Unresolved` — with the specific state in `reason` (`Synced`;
`NodeJoining`/`AgentUnbound`; `Ambiguous`; `Invalid`/`AgentMissing`/`Unmapped`/
`Orphan`) and a human `detail`. The specific state is the first failing step in
the chain order (serial → BMH → Agent → tenant → AgentMachine → Machine →
Node); a missing DPUNode is `Orphan`, a healthy link without a node is
`NodeJoining`, and conflicting DPUs on one node are `Ambiguous`.
`rebootRequired` + `since` are orthogonal and independent of it.

Authorization is per object, using only the caller's token. A tenant's rows are
returned when the caller may `get` that `ManagedCluster`; an entry in
`unattributed` is returned when the caller may `get` its `DPUNode` or `DPU`.
The token is validated even when the caller has no visible rows. Decisions are
cached for 30 seconds per token, so a revoked permission stops showing within
that window. The page shows one alert with the total host count and an
"N not attributed" qualifier.

The per-user client is built from a minimal config carrying only the caller's
bearer token, the API host, and its CA trust. Client certificates,
impersonation, basic auth, exec/auth providers and transport wrappers from the
manager config are never reused, and the client speaks JSON so the review does
not depend on protobuf support.

When two resolvable DPUs on one DPUNode point at different hosts or Agents, the
live API marks all their rows `Ambiguous` and unattributed, matching the
notifier, which refuses to publish either. Unresolved members do not take part
in that agreement check.

A serial claimed by more than one BareMetalHost stays `Ambiguous` unless
exactly one claimant has both a clean scan (no `dpu-serials-error`) and DPU
hardware in its inventory. A failing scan may be transient (one 5xx is
enough), and a host with inspection disabled can never disprove a stale
claim, so neither condition alone is sufficient; the pair stays ambiguous
rather than guessing.

A live DPUNode whose DPU object is missing is still returned: the entry carries
the DPUNode and the reboot flag, no serial or DPU, and resolves the host and
tenant only through the manual Agent annotation; without it the row is
unattributed. Object refs are namespace/name pairs and must be re-read before
they are acted on.

An `Invalid` mapping that cannot be attributed to a tenant is never written to
any ManagedCluster condition (it would leak host identity across tenants); it is
reported as a DPUNode event and appears only in the API's `unattributed` array.

The condition is the durable contract for alerts, `oc` and ACM search. It is the
only thing written to the ManagedCluster; the console reads the live API and
keeps its last good response in memory across transient failures.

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

The whole feature is behind `DPFHCPProvisionerConfig.spec.hostRebootEnabled`
(default `true`). Setting it to `false` stops scans and condition updates and
makes the host API return 503; the controllers watch the config, so the change
applies without a restart. An existing condition is left in place. A missing
config CR means enabled — only an explicit `false` disables the feature.

The CAPI `Machine` version and the AgentMachine group are chosen once at
startup from the served APIs: `cluster.x-k8s.io/v1beta2` is preferred over
`v1beta1`, and `capi-provider.agent-install.openshift.io` is preferred over
`infrastructure.cluster.x-k8s.io`. The same clusters are supported either way.

## Failure modes

- No BMH / no Agent: `HostNotBound` event, no condition change; the DPUNode
  condition remains the provider-side signal.
- Two BMHs claim the same serial, or two Agents claim one BMH: event, no
  condition change.
- Missing AgentMachine/Machine: `True/HostMappingInvalid` with the DPUNode count;
  the node is not published under a tenant.
- Machine has no `status.nodeRef`: the host still counts in the condition, so a
  live reboot never disappears while the host is joining.
- Agent deleted: the host drops from the condition on the next reconcile.
- BMC vendor that does not expose the serial: fall back to an inventory-written
  `host.dpu.hcp.io/dpu-serials` annotation.

## Identity for phase 2

`Machine.status.nodeRef.uid` is empty in this deployment. Object refs are
namespace/name pairs. Phase 2 must resolve the target from the live DPU/DPUNode
and Agent/Machine chain, re-read each BMH, Agent and Machine before acting on it,
and verify the Node through ACM; a vanished cluster or host cancels the
operation. It must never rely on a static annotation.
