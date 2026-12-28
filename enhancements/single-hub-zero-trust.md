# Single-hub zero-trust OpenShift and BlueField deployment

**Status:** Proposed architecture.

Each x86 server joins its tenant’s **workload cluster**. All BlueField Arm nodes join one shared **DPU cluster** (`dpucluster`), even when their x86 hosts belong to different tenants. The hub administrator manages the DPU cluster and its networking services. HyperShift hosts the workload and DPU control planes on one OpenShift hub. The tenant cluster administrator manages the workload cluster, not the hub or the DPU cluster.

**The hub administrator must keep management interfaces out of reach even of a user with root access on an x86 server.** A worker can reach its published workload API without gaining access to the hub API, the server BMC or the BlueField management interfaces. This boundary applies even when there is only one tenant. It does not require workers in the same cluster to be isolated from one another, and it does not provide network isolation between tenants.

## Cluster layout

![The x86 server joins the workload cluster; the BlueField Arm joins the DPU cluster.](diagrams/cluster-layout-overview.png)

Each server has a **host BMC**, and each BlueField card has its own **DPU BMC**. Each BlueField Arm also has its own network interface, `oob_net0`, for management traffic. These interfaces may share an out-of-band (OOB) network; they are not part of the x86 worker network.

The two hosted clusters have separate APIs, etcd and Nodes, but **the hub is a shared administrative and failure domain**. It holds both control planes and the hardware management credentials. A single hub does not mean a single physical node; it means the clusters share a management system. For production, we recommend a highly available hub and highly available hosted control planes for both the DPU and workload clusters. Separate hubs are an alternative where independent management domains are required.

![The host joins a hosted workload cluster (an ACM ManagedCluster) or a standalone one (ACM registration optional); every BlueField Arm joins the shared DPU cluster, managed through DPF and not ACM. The hub belongs to the hub administrator.](diagrams/single-hub-cluster-layout.png)

### Who manages what

- **HyperShift and MCE** manage the hosted control planes and NodePools. **ACM** manages registered clusters and provides the management console.
- **DPF** discovers and provisions BlueFields through their DPU BMCs and deploys DPU services. The hub administrator manages the DPU independently of the tenant operating system and of ACM.
- **Metal3** uses the host BMC to power and boot the x86 server. **Assisted Installer and the Agent provider** discover the server, associate it with a workload-cluster Machine and install Red Hat Enterprise Linux CoreOS (RHCOS).
- **`dpf-hcp-provisioner-operator`** integrates DPF with the hosted DPU cluster. The related [DPU-to-host mapping design](dpu-host-mapping.md) explains how the hub administrator can identify the tenant Node associated with a DPU.

**Standalone workload cluster.** The workload control plane can instead run on tenant hardware. In that case workers use the standalone cluster's API, while the BlueField Arm nodes still join `dpucluster` on the hub. ACM registration is optional. If the cluster is registered, its ACM agent needs a connection to the hub Kubernetes API. The site must provide that management path without giving ordinary workers access to the hub API. Registration alone does not create the Assisted and Machine records used for host attribution.

## Network boundaries

The requirement is **which systems can communicate**, not how the site configures its switches. A worker VRF (a separate routing table) is one way to separate worker traffic from management traffic. **A VRF is not required.** The VLANs and routing domains in the [site diagrams](#example-site-layouts) are examples.

- **Management network:** DPF connects to each DPU BMC over Redfish. The DPU BMC must also reach DPF’s BFB registry over HTTPS to download the BlueField bundle. Metal3 and the host inventory controller connect to the server BMC. The BlueField Arm reaches the private DPU cluster API over `oob_net0`.
- **Workload network:** The x86 worker reaches its peers and the services its cluster needs through the BlueField data path. These include the workload cluster’s API, its published Ignition and Konnectivity endpoints, DNS, time services and image registries. Expose the workload endpoints without exposing unrelated hub routes. If multiple routes share one ingress address, allowing that address on port 443 alone does not enforce this boundary.
- **Installation:** With Redfish virtual media, the server BMC fetches the discovery image. Once booted, the x86 host needs access to Assisted Service and the image endpoints. If the discovery image runs the Ironic agent, the host also needs access to the Ironic API (TCP 6385 by default). Keep the hub Kubernetes API inaccessible to the host.

The x86 host uses the BlueField for workload traffic. This design requires BlueField Zero Trust mode with host-side RShim disabled. The x86 host must be unable to reach any BlueField or server BMC management interface, including local interfaces, during installation and normal operation.

Before installation, the hub administrator should disconnect or disable any unused x86 host network ports that could let traffic bypass the BlueField data path.

### IP addressing

- **DPU BMC:** The site assigns the BMC a management address through DHCP or static configuration before discovery. DPF discovers the BMC at that address; it does not assign it.
- **BlueField Arm:** `oob_net0` has its own management address. The [zero-trust network profile](../internal/ignition/resources/common/files/oob_net0_zt.nmconnection) uses DHCP for IPv4. Without DHCP, the Arm needs a separate static address.
- **x86 worker:** Host-Based Networking (HBN) is optional. If used, it forwards host traffic but does not assign the worker an IP address. The site must provide DHCP on the workload network, directly or through a relay, or supply static host settings for both Assisted discovery and the installed RHCOS system.

We’ll cover static IP configuration for the DPU BMCs, Arm nodes and x86 workers in a separate enhancement.

## Automatic DPU discovery

The hub administrator creates the [`bmc-shared-password` Secret](https://github.com/NVIDIA/doca-platform/blob/public-main/docs/public/advanced-configuration/per-dpu-bmc-credentials.md#auto-discovery-dpudiscovery) in the DPF namespace. DPF uses this shared password to authenticate to each new **DPU BMC** over Redfish.

Before creating any discovery resources, set `skipDPUNodeDiscovery: true` under `spec.provisioningController.installInterface.installViaRedfish` in `DPFOperatorConfig`. DPF then creates a `DPUDevice` for each card but leaves server grouping to the hub administrator.

Create one [`DPUDiscovery`](https://github.com/NVIDIA/doca-platform/blob/public-main/docs/public/developer-guides/api/dpudiscovery.md) per reachable DPU BMC IPv4 range. Keep each range small and contiguous to avoid scanning unrelated addresses. For large ranges, use `spec.workers` to limit concurrent requests.

### Server grouping

Match each card’s serial number to the server inventory. Create **one `DPUNode` per server** and list all its `DPUDevice` objects in `spec.dpus`, even for a single-card server. Verify the list before provisioning. DPF coordinates reboots per `DPUNode`. Splitting a server’s cards across two objects can restart the server while another card is still installing.

On the `BareMetalHost`, set `host.dpu.hcp.io/dpu-node` to the DPUNode’s `<namespace>/<name>` to record the verified grouping. The [mapping controller](dpu-host-mapping.md#finding-the-server) also supports matching an individual card through Metal3 firmware inventory when the BMH has no explicit association.

## Getting hosts onto DPUs

Metal3 powers on the server first. The proposed discovery gate delays Assisted discovery until DPF reports that all DPUs in the verified server group are `Ready`. The `InfraEnv` label on each `BareMetalHost` (BMH) controls when discovery starts.

```mermaid
---
config:
  sequence:
    actorFontSize: 18
    messageFontSize: 18
    noteFontSize: 18
    actorMargin: 18
    width: 130
    mirrorActors: false
---
sequenceDiagram
    participant Admin as Hub admin
    participant Metal as Metal3<br/>Ironic
    participant DPF
    participant Op as Provisioner<br/>operator
    participant AI as Assisted<br/>HyperShift

    Note over Admin,AI: 1. Register the server
    Admin->>Metal: Create BMH<br/>without InfraEnv label
    Metal->>Metal: Power on host

    Note over Admin,AI: 2. Provision the cards
    DPF-->>Admin: Discover one DPUDevice per card
    Admin->>DPF: Create one DPUNode per host<br/>and configure the reboot script
    Admin->>DPF: Apply DPUDeployment<br/>and release the initial hold when set
    DPF->>DPF: Provision cards
    opt DPF requests a power cycle
        DPF->>DPF: Run reboot script to verify Arm shutdown<br/>and cycle host power
    end

    rect rgba(80, 160, 220, 0.2)
        Note over Admin,AI: 3. Discovery gate — wait for stable readiness
        Metal-->>Op: BMH Available
        DPF-->>Op: All expected DPUs Ready<br/>No hold or reboot pending
        Op->>Metal: Add InfraEnv label to BMH
    end

    Note over Admin,AI: 4. Install the worker
    AI->>Metal: Provide discovery image
    Metal->>Metal: Boot image
    Note over Metal,AI: The host registers as an Agent
    AI->>AI: Match Agent<br/>to NodePool<br/>and install RHCOS
    Metal->>Metal: Boot RHCOS
    Note over Metal,AI: The worker joins the tenant cluster
```

Host installation and reprovisioning must not cut power to a running DPU. If a host power cycle is necessary, confirm that every Arm OS has shut down first. Do not automate discovery or reprovisioning until the site has verified that its boot process meets this requirement.

**If the hub’s OpenShift release includes the [proposed Ironic Redfish boot fix](https://review.opendev.org/c/openstack/ironic/+/1021561),** we recommend setting `spec.disablePowerOff: true` when creating the BMH and leaving it enabled. Ironic can then warm-restart the host into discovery and the installed OS while the DPUs keep running. The discovery checks below still apply.

1. **Register the server.** Create a `BareMetalHost` object on the hub with the server’s BMC address, credentials reference and boot MAC. Set `online: true`, `inspectionMode: disabled` and `automatedCleaningMode: disabled`. Set `host.dpu.hcp.io/infra-env` to the name of an `InfraEnv` in the BMH’s namespace. Set `host.dpu.hcp.io/dpu-node` to the DPUNode’s `<namespace>/<name>`. Leave the `infraenvs.agent-install.openshift.io` label off. Metal3 can power on the server without booting the discovery image.
2. **Provision the cards.** Verify the server’s `DPUDevice` list and configure `spec.nodeRebootMethod.script` on its `DPUNode` before applying the `DPUDeployment`. For a new, unused server, the hub administrator releases the initial hold once DPF sets it. DPF provisions the cards through their BMCs. The Arm nodes join `dpucluster`. Complete any [DPF-requested power cycle](#when-dpf-requests-a-power-cycle) before discovery.
3. **Start discovery for this server.** In the proposed flow, the `dpf-hcp-provisioner-operator` verifies that the BMH is `Available`, all DPUs in the verified server group are `Ready`, and no DPF hold or reboot is pending. It then adds the `InfraEnv` label to the BMH, triggering Assisted discovery. Sites that need DPU services such as HBN for installation must also establish that those services are ready. DPF supports an optional [service readiness gate](https://github.com/NVIDIA/doca-platform/blob/e16935f141536180db5a3a11e49de0924b24ceae/docs/public/advanced-configuration/service-readiness.md#choosing-a-gate) on the `DPUFlavor`.
4. **Install the worker.** Metal3 boots the server from the discovery image. The host registers as an `Agent`. A matching `NodePool` selects the approved Agent, and Assisted installs RHCOS. Keep disruptive DPU maintenance on hold from discovery until the worker joins the tenant cluster, including while the Agent waits for a `NodePool`.

**Power cycles during installation.** Without `disablePowerOff`, Ironic can cycle power to the DPUs twice: once to boot the discovery image and again to boot the installed RHCOS system. Each cycle interrupts the host’s network path while the DPUs restart. [PR #442](https://github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/pull/442) addresses the XFS corruption observed after power loss on reprovisioned BlueField-3 cards. It does not prevent these interruptions. A future release could avoid both cycles with the `disablePowerOff` fix described above. Alternatively, Ironic could shut down each DPU’s Arm OS and confirm that all have stopped before cutting host power.

Step 4 uses the standard Assisted installation flow. See [Adding hosts with Metal3 in the HyperShift Agent installation guide](https://github.com/openshift/hypershift/blob/main/docs/content/how-to/agent/create-agent-cluster.md#metal3) for the host setup and [Deploying hosted control planes on bare metal with the Agent platform](https://github.com/openshift/openshift-docs/blob/enterprise-4.22/hosted_control_planes/hcp-deploy/hcp-deploy-bm.adoc) for the OpenShift deployment guide.

**Server reuse.** Reassigning a server to another tenant does not require reprovisioning its DPUs. The hub administrator keeps the server out of the installation pool until the previous tenant’s access has been revoked, the host has been sanitized, and the new tenant’s network and storage settings have been verified.

### When DPF requests a power cycle

With `nodeRebootMethod.script`, DPF runs the [reboot script](dpu-host-mapping.md#reboots) as a Job. Before cycling the server through its BMC, the script must confirm that every Arm OS has shut down. If any shutdown times out, the Job must fail without cutting power. The Job reports success only after verifying that the requested cycle completed. Assisted discovery still waits for the readiness checks above.

Metal3 reconciles power for an `Available` BMH with `online: true`, including before Assisted discovery. It can restore power while the script is still waiting for the required off interval. A DPF `PowerCycle` request requires a physical cycle even when `disablePowerOff` is enabled for Ironic operations.

**Open validation item:** For initial enrollment, keep the `InfraEnv` label off and test a hub-admin handoff. Pause BMH reconciliation with `baremetalhost.metal3.io/paused`. Before releasing the DPF hold, confirm Ironic has no hardware operation in flight and that its power synchronization will leave the chassis alone during the cycle. Remove the pause after the Job verifies the full off interval and confirms the host is on. If the Job fails, check the chassis and Arm power states before retrying or resuming Metal3. Validate this handoff on the target OpenShift release before automating it.

## Example site layouts

These diagrams show one possible physical and network layout. Separate VLANs for the host and DPU BMCs, a dedicated worker VRF, and the VLAN numbers shown are site choices, not prerequisites.

### Network and isolation map

![Example management and worker connections](diagrams/network-isolation-map.png)

### Rack network map

![Example physical rack connections](diagrams/rack-network-map.png)

### Single-hub fabric map

![Example worker and management fabric connections](diagrams/single-hub-fabric-map.png)

## References

- [NVIDIA DPF Zero Trust](https://github.com/NVIDIA/doca-platform/blob/public-main/docs/public/user-guides/zero-trust/README.md) and [HBN in DPF Zero Trust](https://github.com/NVIDIA/doca-platform/blob/public-main/docs/public/user-guides/zero-trust/use-cases/hbn/README.md).
- [OpenShift hosted control plane networking requirements](https://github.com/openshift/openshift-docs/blob/enterprise-4.22/modules/hcp-bm-firewall-port-svc-reqs.adoc).
- [Assisted bare-metal host integration](https://github.com/openshift/assisted-service/blob/master/docs/hive-integration/baremetal-agent-controller.md) and [Metal3 live ISO boot](https://book.metal3.io/bmo/live-iso).
