# Single-hub zero-trust OpenShift and BlueField deployment

**Status:** Proposed architecture.

Each x86 server joins its tenant’s **workload cluster**. All BlueField Arm nodes join one shared **DPU cluster** (`dpucluster`), even when their x86 hosts belong to different tenants. The hub administrator manages the DPU cluster and its networking services. HyperShift hosts the workload and DPU control planes on one OpenShift hub. The tenant cluster administrator manages the workload cluster, not the hub or the DPU cluster.

**The hub administrator must keep management interfaces out of reach even of a user with root access on an x86 server.** A worker can reach its published workload API without gaining access to the hub API, the server BMC or the BlueField management interfaces. This boundary applies even when there is only one tenant. It does not require workers in the same cluster to be isolated from one another, and it does not provide network isolation between tenants.

## Cluster layout

![The x86 server joins the workload cluster; the BlueField Arm joins the DPU cluster.](diagrams/cluster-layout-overview.png)

Each server has two distinct management controllers: the **host BMC** manages the physical server, and the **DPU BMC** manages its BlueField card. The BlueField Arm also has its own network interface, `oob_net0`, for management traffic. These interfaces may share an out-of-band (OOB) network; they are not part of the x86 worker network.

The two hosted clusters have separate APIs, etcd and Nodes, but **the hub is a shared administrative and failure domain**. It holds both control planes and the hardware management credentials. A single hub does not mean a single physical node; it means the clusters share a management system. Separate hubs are an alternative where independent management domains are required.

![The host joins a hosted workload cluster (an ACM ManagedCluster) or a standalone one (ACM registration optional); every BlueField Arm joins the shared DPU cluster, managed through DPF and not ACM. The hub belongs to the hub administrator.](diagrams/single-hub-cluster-layout.png)

### Who manages what

- **HyperShift and MCE** manage the hosted control planes and NodePools. **ACM** manages registered clusters and provides the management console.
- **DPF** discovers and provisions BlueFields through their DPU BMCs and deploys DPU services. The hub administrator manages the DPU independently of the tenant operating system and of ACM.
- **Metal3** uses the host BMC to power and boot the x86 server. **Assisted Installer and the Agent provider** discover the server, associate it with a workload-cluster Machine and install Red Hat Enterprise Linux CoreOS (RHCOS).
- **`dpf-hcp-provisioner-operator`** integrates DPF with the hosted DPU cluster. The related [DPU-to-host mapping design](dpu-host-mapping.md) explains how the hub administrator can identify the tenant Node associated with a DPU.

**Standalone workload cluster.** The workload control plane can instead run on tenant hardware. In that case workers use the standalone cluster's API, while the BlueField Arm nodes still join `dpucluster` on the hub. ACM registration is optional. If the cluster is registered, its ACM agent needs a connection to the hub Kubernetes API. The site must provide that management path without giving ordinary workers access to the hub API. Registration alone does not create the Assisted and Machine records used for host attribution.

## Network boundaries

The requirement is **which systems can communicate**, not how the site configures its switches. A worker VRF (a separate routing table) is one way to separate worker traffic from management traffic. **A VRF is not required.** The VLANs and routing domains in the [site diagrams](#example-site-layouts) are examples.

- **Management network:** DPF reaches the DPU BMC; Metal3 reaches the host BMC; the BlueField Arm reaches the private DPU cluster API over `oob_net0`. The proposed host attribution controller also reads inventory from the host BMC. These management paths and credentials belong to management components, not to tenant workloads.
- **Workload network:** The x86 worker reaches its peers and the services its cluster needs through the BlueField data path. These include the workload cluster’s API, its published Ignition and Konnectivity endpoints, DNS, time services and image registries. Expose the workload endpoints without exposing unrelated hub routes. If multiple routes share one ingress address, allowing that address on port 443 alone does not enforce this boundary.
- **Installation:** The [Assisted Installer discovery agent](https://github.com/openshift/assisted-installer-agent#contents) on the x86 host communicates with Assisted Service, not directly with the hub Kubernetes API. During installation, the hub administrator must make the required Assisted Service and image endpoints reachable from the host while keeping the hub Kubernetes API inaccessible to it. With Redfish virtual media, the host BMC fetches the discovery image over a separate connection. The site decides whether to keep installer endpoints accessible afterward.

The x86 host uses the BlueField for workload traffic. It must not be able to manage the BlueField or the server’s BMC, either over the network or through a local management interface. This applies during installation and normal operation.

Before installation, the hub administrator should disconnect or disable any unused x86 host network ports that could let traffic bypass the BlueField data path.

### IP addressing

- **DPU BMC:** The site assigns the BMC a management address through DHCP or static configuration before discovery. DPF discovers the BMC at that address; it does not assign it.
- **BlueField Arm:** `oob_net0` has its own management address. The [zero-trust network profile](../internal/ignition/resources/common/files/oob_net0_zt.nmconnection) uses DHCP for IPv4. Without DHCP, the Arm needs a separate static address.
- **x86 worker:** Host-Based Networking (HBN) on the DPU forwards traffic from the host’s high-speed interface. Enabling HBN alone does not assign the host an IP address. The site must provide DHCP on the workload network, directly or through a relay, or supply static host settings for both Assisted discovery and the installed RHCOS system.

A separate enhancement will describe how to configure static addressing at sites without DHCP.

## Automatic DPU discovery

The hub administrator creates the [`bmc-shared-password` Secret](https://github.com/NVIDIA/doca-platform/blob/public-main/docs/public/advanced-configuration/per-dpu-bmc-credentials.md#auto-discovery-dpudiscovery) in the DPF namespace. DPF uses this shared password to authenticate to each new **DPU BMC** over Redfish.

Create one [`DPUDiscovery`](https://github.com/NVIDIA/doca-platform/blob/public-main/docs/public/developer-guides/api/dpudiscovery.md) per reachable DPU BMC IPv4 range. Keep each range small and contiguous to avoid scanning unrelated addresses. For large ranges, use `spec.workers` to limit concurrent requests.

DPF creates a `DPUDevice` for each discovered card. To have DPF also create `DPUNode` objects, set `skipDPUNodeDiscovery: false` in `DPFOperatorConfig`.

Automatic discovery can create a separate `DPUNode` for each card. For servers with multiple cards, the hub administrator should group the server’s `DPUDevice` objects under one `DPUNode` so DPF can coordinate host reboots.

## Getting hosts onto DPUs

Two deployments take place on the same physical server. DPF deploys the **DPU**; the standard OpenShift Agent platform installs the **x86 worker**.

1. **Register the server.** The hub administrator creates a `BareMetalHost` on the hub with the **server's** BMC address and credentials. This tells Metal3 which server it manages. Defer booting the Assisted discovery image until the DPU data path and management boundary are in place. DPF can still request host power cycles while provisioning the card.
2. **Deploy the DPU.** DPF provisions the BlueField through the **card's** BMC and deploys its networking services. The hub administrator handles DPF's requests for host power actions manually or configures DPF to run a reboot script. The Arm node joins `dpucluster`. The server's workload traffic uses the BlueField data path; the card's management traffic stays on the management network.
3. **Install the hosted cluster’s x86 worker.** Metal3 boots the server with the Assisted discovery image for an `InfraEnv`. The host appears on the hub as an `Agent`. The Agent provider selects an approved, eligible Agent for a Machine requested by the workload cluster’s `NodePool` on the hub. Assisted installs RHCOS, and the x86 server joins the workload cluster as a worker.

Step 3 is the standard Assisted installation flow, not a new DPF procedure. See [Adding hosts with Metal3 in the HyperShift Agent installation guide](https://github.com/openshift/hypershift/blob/main/docs/content/how-to/agent/create-agent-cluster.md#metal3) for the host setup and [Deploying hosted control planes on bare metal with the Agent platform](https://github.com/openshift/openshift-docs/blob/enterprise-4.22/hosted_control_planes/hcp-deploy/hcp-deploy-bm.adoc) for the OpenShift deployment guide.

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
