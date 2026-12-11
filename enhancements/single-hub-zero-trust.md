# Single-hub zero-trust OpenShift and BlueField deployment

**Status:** Proposed deployment architecture for review with the DPF team. It is not a qualification result or a support statement.

**Feature design:** [host reboot attribution and drain handoff](host-reboot-attribution.md) · **Diagrams:** [cluster layout](#cluster-layout) · [network and isolation map](#network-and-isolation-map) · [rack network map](#rack-network-map) · [fabric map](#single-hub-fabric-map)

## What zero trust means here

A **compute host** is the physical x86 server that runs workloads. Even an administrator with root access on that server must not be able to reach the provider's out-of-band (OOB) network. Workers still need their cluster API. They reach that API through a published listener, not through a route into the management network. Zero trust describes this deployment boundary. Sentry is an example of a service that runs on the DPU; it does not define the boundary.

The workload cluster uses **soft tenancy**: namespaces and RBAC separate teams within one cluster. **Hard tenancy** would also isolate tenants from one another at the network level. This design does not provide that separation. It does require full isolation of compute hosts from OOB, regardless of who owns the workloads.

Most hosts will already be running workloads when their BlueField changes from NIC mode to DPU mode. Before DPF starts disruptive work on a server's DPU, the tenant administrator needs to know which Node to drain and in which cluster. The first rollout leaves the drain, and the release of DPF's maintenance hold, in human hands. The host reboot can run through a DPF reboot script.

## Proposal

One provider-operated OpenShift hub runs DPF, ACM/MCE, HyperShift, Assisted Installer and Metal3. HyperShift hosts two control planes on that hub. Compute hosts join the tenant's workload cluster. DPF provisions their BlueField-3 cards, whose Arm nodes join `dpucluster` through its private API. The two hosted clusters have separate APIs, etcd and node membership. The tenant administers its own cluster, not the hub or `dpucluster`.

**The hub is a shared administrative and failure domain.** It holds the tenant control plane, the DPU control plane, the BMC credentials and the hardware controllers. A hub compromise or a hub outage affects all of them. This proposal does not claim containment between the two hosted clusters. A site that needs independent trust or failure domains can put DPU management and workload-cluster management on different provider-operated OpenShift hubs, each with its own management stack and credentials. A second hub means a second management cluster, not another tenant control plane. Using one here is a topology choice, not a software limitation.

All compute hosts in the workload cluster share **one worker VRF**. A host's PF0 stays in that VRF from discovery through normal operation. What changes after installation is its permission to reach the installer, not its network attachment.

## Tenant cluster model: hosted or standalone

The baseline hosts the tenant control plane on the hub. A **standalone tenant cluster** is an option for a tenant that needs its control plane independent of the hub, or that cannot use HyperShift. It changes where the tenant control plane runs and what the hub has to reach. It does not change the DPU side: `dpucluster` stays a hosted control plane on the hub, and the DPU Arm nodes join it through its private API.

| Dimension | Hosted control plane (baseline) | Standalone cluster |
|---|---|---|
| Control plane | HyperShift `HostedControlPlane` on the hub | Three control-plane nodes, or a compact three-node cluster, on tenant hardware |
| Hub outage | The tenant control plane is down with the hub | The tenant cluster keeps running; ACM management is down until the hub returns |
| Hardware cost | No tenant control-plane nodes | Three additional nodes per cluster |
| Tenant API path | Guest API VIP published through the hub service edge | Tenant-side API and ingress VIPs on the worker fabric |
| ACM | `ManagedCluster` for the hosted cluster | `ManagedCluster` registered by the tenant cluster |
| Hub API access | None from the tenant | The ACM klusterlet needs a scoped path to the hub API for registration, lease and work; this is a new allowed path that must be qualified and bounded |
| Reboot attribution | Hub-side Assisted `Agent` and `AgentMachine` objects | Works only if the cluster was installed through the hub's Assisted/Agent flow; an independently installed cluster has no hub-side Agent, so the serial → BMH → Agent chain cannot resolve |
| Upgrade | Control plane with the hub and MCE | Independent cluster upgrade |
| Trust | Hub holds the control plane and etcd | Hub holds an ACM kubeconfig for the cluster |

**Standalone implications to qualify:**

- **ACM klusterlet path.** It is the one tenant-originated path to the hub. Scope it to the registration, lease and work channels, not the whole hub API, and verify it from the tenant cluster.
- **Tenant API path.** The tenant API and ingress VIPs now live on the worker fabric. The service-edge allowlist changes from the guest API VIPs on the hub to the tenant cluster's own VIPs. The negative paths to the hub administration API, the BMCs and switch management stay the same.
- **Attribution.** The operator's chain depends on hub-side `Agent` and `AgentMachine` objects. If the standalone cluster is installed outside the hub's Assisted flow, the operator cannot map its Nodes. A BMH → Node path by `providerID` or hostname would be a separate design.
- **Trust position.** ACM stores a kubeconfig for the standalone cluster, so the hub has standing access to it. That is a different trade from hosting the control plane, not a stronger boundary.

The first drop keeps the hosted control plane. Standalone is a documented option and a separate qualification, not a second baseline.

## Ownership

| Component | Owns | Does not do |
|---|---|---|
| Metal3 / BMO / Ironic | Host BMC: inspection, virtual media, power | DPU provisioning |
| Assisted Installer | x86 discovery, `Agent` binding, RHCOS install | Day-2 host lifecycle |
| HyperShift / MCE | Hosted control planes, Agent NodePools | — |
| ACM | Managing and governing the registered clusters, the console | Neither BMC path. It does not provision DPUs or power hosts. |
| DPF | DPU discovery and provisioning, DPU services, the node-effect hold, host reboot requests or the reboot script Job | Draining the x86 Node; executing host power itself |
| `dpf-hcp-provisioner-operator` | Hosted DPU cluster integration, and DPU → host → Node attribution | Drain, tenant writes, DPF writes |

## Network requirements

Each compute host joins **either A (hosted) or B (standalone)**. The installer path is temporary, not another cluster choice. The provider manages the DPU over OOB in both cases.

```mermaid
flowchart LR
  subgraph Chassis[Server chassis]
    X86["Compute host · x86 worker"]
    HostBMC["Host BMC"]
    subgraph Card[BlueField-3 DPU]
      HBN["HBN forwarding · p0/p1"]
      Arm["DPU Arm · oob_net0"]
      DPUBMC["DPU BMC"]
    end
    X86 -->|PF0| HBN
  end
  HBN --> VRF["Shared worker VRF · all x86 workers"]
  VRF --> Edge["Named service VIPs · default deny"]
  VRF -->|B · standalone workload API only| Standalone["Standalone workload cluster · control plane on its own nodes"]
  subgraph Hub[One provider OpenShift hub]
    Guest["Hosted workload cluster · HyperShift control plane"]
    DPUAPI["dpucluster hosted control plane · private API and etcd"]
    Installer["Assisted + image service · InfraEnv and Agent"]
    Mgmt["Private hub API · ACM/MCE and HyperShift"]
    DPF["DPF controller"]
    BMO["Metal3/BMO/Ironic · BareMetalHost"]
  end
  Edge -->|A · published guest listeners only| Guest
  Edge -->|Enrollment window only| Installer
  Arm -->|Provider OOB| DPUAPI
  DPF -->|Redfish over OOB| DPUBMC
  BMO -->|Redfish over OOB| HostBMC
```

- **Provider OOB fabric:** Metal3 reaches the server BMC for host power and boot. DPF reaches the DPU BMC for provisioning. The BlueField Arm reaches the private `dpucluster` API over `oob_net0`. The host and DPU BMCs can share one management network. The [isolation map](#network-and-isolation-map) illustrates another layout: VLAN 110 for hub management, 120 for host BMCs and 130 for DPU management. Neither those VLAN IDs nor the split is required. In either layout only authorized provider components get the management paths they need.
- **Worker fabric:** a physically separate fabric with one worker VRF. The x86 data path is PF0 → BlueField HBN → dual leaves → worker VRF → service edge. No port or VRF change at handoff.
- **What workers may reach:** only named services: the approved tenant VIPs (guest API, Ignition when published, Konnectivity), the scoped Assisted VIPs during the enrollment window, and explicitly scoped support services such as DNS, NTP and image mirrors.
- **What workers must not reach:** the OOB fabric, either BMC, the hub administration API, the private `dpucluster` API, or switch management. On the host this includes local DPU management interfaces, not only network routes. Disable unused host links and apply the same boundary to every enabled address family.
- **Published services:** the service edge is where workers reach the approved VIPs and listeners. Publishing a tenant API on the hub does not expose the hub API. A shared `:443` listener that accepts any hostname is too broad. The provider network team chooses how to enforce the allowlist and must be able to verify it from the worker path on either leaf.
- **Inside the hub:** only provider controllers get the BMC secrets, hardware objects and permissions they need. Apply the supported HyperShift isolation policies to hosted control planes. Tenant-facing pods and the service edge must not reach BMCs or the private DPU API. Enforce that restriction on the actual network paths: pod NetworkPolicy alone may not cover host-network or node traffic, and allowing an entire shared node subnet grants access to more than the controller. Dedicated nodes can reduce that exposure, but the hub administrator still controls them.

## Getting hosts onto DPUs

A new server and an existing NIC-mode server take the same path. Most hosts already run workloads, so for most of the fleet the [maintenance handoff](#maintenance-handoff-and-reboot-attribution) drains a Node first; a new server has nothing to drain. The procedure is documented and manual, and runs one host at a time:

1. Register the server's `BareMetalHost` if it has none. Confirm that the discovered DPU serial belongs to that BMH. Stop if the match is uncertain.
2. Run the [maintenance handoff](#maintenance-handoff-and-reboot-attribution). If the host runs a Node, the tenant administrator drains it at the hold. A BlueField still in NIC mode is switched to DPU mode right after the release, and DPF asks for a host power cycle before the BFB install.
3. Verify the worker path. A Ready DPU alone does not establish policy.
4. If the host ran a Node, do not uncordon it when the DPU is `Ready`. Retire it from its cluster instead. For a hosted cluster using the Agent platform, follow [Scaling the NodePool object for a hosted cluster (OpenShift 4.22)](https://github.com/openshift/openshift-docs/blob/enterprise-4.22/modules/hcp-bm-scale-np.adoc): retire the drained worker through its NodePool, and confirm its Agent is unbound before restoring capacity.
5. Install RHCOS. The provider network team opens the [temporary installer rule](#temporary-installer-reachability) for this host. Metal3 asks the host BMC to boot the discovery ISO using Redfish virtual media; PXE is not used, and host-scoped iPXE is a fallback to qualify separately. Match the host's hardware and install disk before approving it for Assisted installation. Assisted installs RHCOS.
6. Wait for the Node to be `Ready` in the intended cluster. Before returning it to service, verify the current host → Agent → Machine → Node mapping, close installer access after the last required callback, and test that OOB remains unreachable.

Assisted is private by default. Before discovery, the provider network team opens a time-limited rule for this host's verified attachment and the named installer endpoints. After the last required callback, the team removes that rule, clears any remaining installer sessions and checks that the host can still reach the guest API but no longer reaches Assisted.

**Target the server, not just the replica count.** Scaling a shared NodePool does not by itself select which Machine leaves or which eligible Agent joins. If the provider cannot target the drained Machine and reserve the matching Agent, stop. Keep the `BareMetalHost` and its BMC Secret; removing the worker from the cluster is not the same as deregistering the hardware. This reinstall is part of moving a host onto its DPU, not routine DPU maintenance.

## Provisioning flow

1. **Prepare on the hub.** Set up the `dpucluster` hosted control plane with its private API. Create the tenant `HostedCluster`, Agent `NodePool`, and tenant-scoped `InfraEnv`. Publish only the approved tenant-facing service VIPs. Reserve the physical chassis, DPU serial, PF/leaf attachment, and install disk. Keep `BareMetalHost` and its BMC Secret on the provider hub with BMO/Ironic as the sole physical-host power executor.
2. **Commission DPU and enforce policy first.** DPF provisions BlueField out of band. Verify that the Arm nodes joined `dpucluster` via its private API, then check HBN/leaf state, shared worker VRF, and expected allowed and denied paths. Fence the new host from other workers until admission; scope its temporary install access to that host, not to the whole VRF. A Ready DPU alone does not establish policy.
3. **Boot discovery.** Use one-time Redfish virtual media: hub BMO/Ironic issues the boot operation to the host BMC over OOB; confirm which component serves the image, which component fetches it, and which endpoint the selected driver and firmware require. In the [lab setup](https://github.com/rh-ecosystem-edge/openshift-dpf/pull/515), iDRAC fetches the minimal ISO from Assisted Image Service. Do not grant the BMC broad access to shared hub ingress. The booted discovery agent calls Assisted through the temporary tenant-plane rule. If using BMAC, qualify same-namespace `BareMetalHost`/`InfraEnv` association and supported BMO watch scope for the chosen Agent platform release.
4. **Match, approve, install.** Corroborate the Agent against the provider's reservation, observed physical attachment and trusted chassis/DPU inventory; never authorize a disk write based on self-reported MAC alone. Confirm the install disk. The Agent provider claims an approved eligible Agent for the requested Machine; Assisted installs RHCOS. Verify boot returns to local disk without rediscovery.
5. **Join and close.** Kubelet registers with the guest API. Record the current tenant Node UID against the reservation; verify the expected Node, tunnel and workload networking. Close discovery-only access, leave the worker in the same VRF, and verify the deny policy again. ACM governs the guest through the supported local import and reviewed add-ons; it does not grant the guest hub administration.

## Candidate worker allowlist

These are example external ports for the documented Red Hat HCP publishing strategies, not rules to deploy unchanged. The provider network team owns these rules: it adds them, removes them and tests the result. For each deployment it records the allowed source, destination hostname and VIP, transport, port and when the rule expires. Deny everything else by default outside the tenant's separately approved workload policy.

- **Discovery/install only:** reserved host → scoped Assisted API and required image listener, typically HTTPS/TCP `443`; reserved host → approved release registry/mirror on its configured HTTPS port. Open before discovery. Close the Assisted/image access after the last required callback; remove existing sessions if necessary and verify it is closed from the installed host. With the proposed virtual-media boot, the x86 does not fetch the initial ISO over this path.
- **Bootstrap and future provisioning:** worker → tenant Ignition listener, typically `443/TCP` for `Route`. Permit during bootstrap/replacement and any release-specific update procedure that requires it. Qualify before permanently closing it.
- **Runtime:** kubelet and tenant platform components → tenant guest API VIP, typically `6443/TCP`; Konnectivity agent → its tenant-specific server, typically `443/TCP` with `Route`. A NodePort or load balancer can change the external port. Do not expose arbitrary host ports for control-plane access as a substitute for verifying the published tunnel path.
- **Support services:** assigned DNS resolvers `53/UDP` and `53/TCP`; approved NTP `123/UDP` where used; named image registries/mirrors on their configured HTTPS port; DHCP only if the tenant link requires it, scoped to the intended service or relay. Separately scope same-tenant worker/overlay, workload ingress and storage traffic to the selected services of this hosted cluster. Guest OAuth is for users and clients that need it; do not add it to worker rules merely because it is published. Leave optional ACM add-ons disabled until their actual placement, connectivity and permissions are reviewed.
- **Never from compute hosts or workload pods, including through alternate paths:** hub admin API or general hub ingress, DPU cluster API/bootstrapping, Arm management, either BMC, switch management, or any unpublished service. Allow stateful replies for approved connections, not general inbound access to the host.

## Temporary installer reachability

The x86 host must reach the Assisted API and any boot artifacts it fetches (for example, the root filesystem for a minimal discovery ISO) from discovery through the last required installer callback. After installation it must keep access to the hosted-cluster endpoints it needs and lose access to the installer. **Do not shut down hub Assisted.** The host BMC's virtual-media fetch is a separate provider-side connection to a named media endpoint; determine whether the selected path serves the ISO from Ironic or from Assisted Image Service. Never give the BMC general hub ingress access just to fetch media.

- **Recommended: reserved-host exception.** Keep PF0 on the shared worker VRF throughout. Before discovery, the provider network team opens the named installer endpoints at the service edge for the reserved host only. Bind the source to the verified attachment so another worker cannot use the exception. Once the provisioning operator confirms the last required callback, or if the install is abandoned, the network team removes the rule and clears that host's remaining installer sessions. Verify the guest API and Konnectivity still work and that installer access is closed. Set an expiry in case cleanup fails. An expired rule is not proof that installation succeeded.
- **Optional: isolated provisioning VRF.** Install on a staging VRF with only approved installer and any required guest bootstrap endpoints. Move PF0 to the shared worker VRF at a validated cutover, and remove the staging attachment. Verify addressing, routes, DNS and guest Ignition/API access for first boot; do not interrupt a required callback. If the release cannot safely sequence the move without losing required connectivity, use the rule-based baseline instead. Neither VRF can reach the hub admin API, DPU management or either BMC. The VRF is not a substitute for filtering.

## Maintenance handoff and reboot attribution

Every host uses the same DPF configuration and the same handoff, whether it is new, being converted, or being upgraded on day two. Every `DPUDeployment` that serves tenant hosts sets `spec.dpus.nodeEffect.hold: true` and `dpuSetStrategy.type: OnDelete`; a standalone `DPUSet` sets the equivalent `dpuTemplate.spec.nodeEffect.hold: true` and `strategy.type: OnDelete`. Every `DPUNode` uses a reboot script, or the external reboot method where a site wants a person to power the host. Each disruptive DPF operation then follows the provider's host maintenance runbook:

1. DPF stops the DPU at the node-effect hold before anything disruptive. The DPUs page lists the host as held, with the operator's guidance for it.
2. What to drain depends on the mapping. A fully mapped host names its Node and cluster, and the tenant administrator cordons and drains that Node. A host not bound to any tenant cluster (a new host with no OS) has nothing to drain; the provider confirms that out of band. A host whose mapping is broken or still joining may run a Node the page cannot name; the provider identifies and drains it out of band. An ambiguous mapping, or a blocked drain, stops planned work until it is resolved. Attribution never names a drain target it cannot prove, but an unresolved mapping does not prove that the host has nothing to drain.
3. The provider verifies that the switch-side worker policy permits the required services and blocks management access. The provider then releases the hold by setting `provisioning.dpu.nvidia.com/wait-for-external-nodeeffect=false` on the `DPUNodeMaintenance` named `<dpuNode>-hold`, and only once DPF has armed it: a `false` set before DPF arms the hold bypasses it, and deleting the object does not release it. Everything after this point can run without a person.
4. DPF does the work and asks for each host reboot it needs. BMO executes the chassis power action, triggered by DPF's reboot script or by the provider. With the external method, the provider power-cycles the host and then removes DPF's reboot annotation.
5. DPF finishes and the DPU is `Ready`. Verify the mapping and recovery, then uncordon. DPU recovery may interrupt tenant traffic but must not expose management.

A BFB upgrade recreates the DPU. Deleting the old `DPU` removes the DPU worker's Node from the `DPUCluster` before the replacement reaches the hold, so drain the x86 Node before deleting the old `DPU`, then release the replacement's hold. Before the delete, check whether the `<dpuNode>-hold` object is already applied (`NodeEffectApplied=True`): DPF keeps it while other requestors remain, and a replacement that joins it is not held at all, so the drain beforehand is the only protection. That is why the `DPUSet` uses `OnDelete`: under `RollingUpdate`, DPF deletes outdated DPUs on its own schedule, Ready ones up to `strategy.rollingUpdate.maxUnavailable` (unset means 1) and any not-Ready one, including one waiting at the hold, at once. Even under `OnDelete`, DPF deletes a DPU itself on cluster-selector drift, an unselected device, or a deleted `DPUSet` or `DPUNode`; treat those changes as disruptive.

A reboot script can run more than once for one request (Job retries, recreation, TTL cleanup), so it must be idempotent.

DPF's node-effect hold and reboot requests name a `DPUNode`, not a host or a Node. The operator resolves each DPU through this chain: DPU serial → `BareMetalHost` → Assisted `Agent` → tenant cluster → `Machine` → Node. The ACM console shows the host, cluster and Node, and the `DPUHostMapping` object records when the hold started. If the chain can't be proven, the host appears in an Unattributed section with a reason and no drain target.

- The Agent is the tenant authority. `DPU.spec.cluster.name` is the DPU management cluster and is not used for tenant attribution.
- The operator projects one namespaced `DPUHostMapping` object next to each DPU, which the console plugin watches; each row carries the BMH, tenant Node, Agent and DPU.
- Mapping health (the buckets `Mapped`, `Joining`, `Conflict`, `Unresolved`, with the internal reason) is separate from the drain-hold and reboot-request conditions. If the operator cannot resolve a unique host and cluster, it shows the reason and reason-specific release guidance instead of a drain target. Phase 1 still has a known gap: an old Agent can match a recreated BMH by name. Before acting on a recreated host, verify its hardware identity independently.
- This phase is visibility only: no drain, no tenant write and no DPF write. People drain the Node and release the hold, as in the steps above.
- Deleting the BMH breaks automatic attribution until the BMH exists again. The only override is the provider administrator's explicit `host.dpu.hcp.io/agent` annotation. Any later automated drain must revalidate the BMH, Agent and ManagedCluster UIDs and the live hold.

The mapping, the states, the failure modes and the phase-2 direction are specified in the [host reboot attribution enhancement](host-reboot-attribution.md).

## Alternatives and pilot gates

- **Published listeners** give the pilot a place to verify the worker allowlist. Sites choose how to implement them. **Direct hub attachment to the worker network** is not in the pilot. It would need separate qualification of the HCP release, service publishing, network attachment and policy. Separate hubs remain the alternative if independent containment of a hub compromise is mandatory.
- **Virtual media (recommended)** avoids a new PXE/DPU DHCP dependency. **Host-scoped iPXE** is the fallback design if virtual media cannot be qualified; limit DHCP/relay and boot services to the approved path in the shared worker VRF. DPU-local DHCP and cold-boot ordering are separate qualification tasks, not required for this pilot.
- **Prove one install end to end** on the selected OCP/MCE/ACM, DPF/HBN, BMC and switch versions. Verify the actual service publishing and BMO/Assisted behavior, node certificate bootstrap, logs or exec through Konnectivity, and local-disk restart. If adding to an existing guest, verify pod traffic with an existing worker.
- **Prove the boundary separately:** from the reserved x86 path and the installed worker, validate allowed services and negative management paths. From the tenant-serving hub and edge workloads, validate their effective egress restrictions. Observe DPU, switch and enforcement state through an install, installer closure, host reboot, DPU restart and leaf failover. On failed verification, keep the chassis fenced. Do not claim resistance to full hub-admin compromise: the hub owns both guest control planes and provider controllers, and its compromise expands the blast radius.

## Scope

**In scope for the baseline:**
- Single-hub topology.
- Hosted tenant control plane.
- One worker VRF.
- Getting hosts onto DPUs as a manual procedure, one host at a time.
- A pilot on one tenant cluster: a spare server fitted with a BlueField-3 first, then one non-critical existing Node. Converting existing Nodes is the path the fleet will actually take.
- Host-reboot attribution and the console view.

**Out of scope:**
- Hard tenancy between workload clusters.
- Automated drain or fleet migration.
- The OpenShift/DPF patch-upgrade sequence.
- Standalone tenant cluster qualification (a documented option, not in the first drop).
- BlueField-4 qualification.

## Qualification evidence

- One spare server and one existing Node taken through the same procedure end to end, on the selected OCP/MCE/ACM, DPF/HBN, BMC and switch versions.
- From the compute host, test the allowlist both during discovery and after the worker joins. During discovery, a second worker must not be able to use the installer's temporary rule. After closure, neither host can reach Assisted. Neither host can reach OOB or local DPU management interfaces at any point.
- The effective egress restrictions on tenant-facing hub workloads are recorded. A successful node join alone does not show isolation.
- DPU, switch and enforcement state is observed through install, installer closure, host reboot, DPU restart and leaf failover.

## Open questions

1. Were the existing hosts installed through the Agent platform on this hub, with `BareMetalHost` and `Agent` objects present? Attribution depends on it.
2. Is the DPF hub the same management cluster that already runs the hosted control planes?
3. Does DPF discovery find a BlueField-3 that is still in NIC mode?
4. After conversion, do hosts keep their hostname and IP on the DPU data path, or do the leaf and VRF changes renumber them?
5. What does "zero cost" mean in practice: no new licensed components, no new hardware, or both?
6. Which identity, if any, needs to be shared between the workload cluster and ACM, and for what operation?
7. On the selected MCE release, how will the pilot target the drained Machine in a shared NodePool and restrict the replacement to the reserved host's Agent?
8. Is a standalone tenant cluster required for the first rollout? If so, is it installed through the hub's Assisted/Agent flow, which the attribution chain requires, or independently?

## References

- [openshift-dpf PR #515](https://github.com/rh-ecosystem-edge/openshift-dpf/pull/515) is a lab provisioning reference for the single hub with separate tenant and DPU HostedClusters. It uses MCE Assisted, an Agent NodePool, and Metal3 virtual media (`InfraEnv` / `BareMetalHost` / `PreprovisioningImage`). Its lab guide documents direct iDRAC reachability and TLS trust for the discovery image URL. The PR does not implement or demonstrate the worker traffic-enforcement lifecycle or a provisioning-VRF cutover; those are separate network requirements in this design.
- [Red Hat OpenShift 4.22: HCP networking and bare-metal firewall requirements](https://docs.redhat.com/en/documentation/openshift_container_platform/4.22/html/hosted_control_planes/hcp-networking#hcp-bm-firewall-port-svc-reqs_hcp-networking), [HyperShift Agent platform](https://hypershift.pages.dev/how-to/agent/create-agent-cluster/), [Assisted BMAC documentation](https://github.com/openshift/assisted-service/blob/master/docs/hive-integration/baremetal-agent-controller.md), and [Metal3 live ISO](https://book.metal3.io/bmo/live-iso).
- [NVIDIA DPF Zero Trust](https://github.com/NVIDIA/doca-platform/blob/public-main/docs/public/user-guides/zero-trust/README.md) and [NVIDIA DPF 26.4 HBN PF example](https://networking-docs.nvidia.com/dpf/26.4.0/hbn-in-dpf-zero-trust). These references describe individual components; they do not qualify this combined topology.

## Diagrams

### Cluster layout

![An x86 host joins either the hosted or the standalone workload cluster. BlueField Arm joins dpucluster in both deployments.](diagrams/cluster-layout-overview.png)

### Network and isolation map

This site drawing illustrates one way to wire the rack, **not a set of firewall rules**. It shows two worker VLANs (210 and 220) and separate host and DPU BMC VLANs (120 and 130). The baseline uses one worker VRF; both BMC types can share a provider OOB network. The management arrows show which provider components need to communicate, not unrestricted routing between subnets.

The legend summarizes access by source and phase. See the [worker allowlist](#candidate-worker-allowlist) for the ports to qualify; a service being drawn on VLAN 110 does not make it reachable from workers.

![Example site wiring with separate BMC VLANs and two worker VLANs](diagrams/network-isolation-map.png)

### Rack network map

![Rack network map](diagrams/rack-network-map.png)

### Single-hub fabric map

![Single-hub fabric map](diagrams/single-hub-fabric-map.png)
