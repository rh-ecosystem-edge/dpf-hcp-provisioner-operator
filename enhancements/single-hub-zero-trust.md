# Single-hub zero-trust OpenShift and BlueField deployment

**Status:** Proposed architecture.

One provider-operated OpenShift hub manages two clusters with different jobs. The x86 servers run tenant workloads and join the **workload cluster**. The BlueField cards in those servers run provider networking services; their Arm nodes join a separate **DPU cluster** (`dpucluster`). HyperShift hosts both control planes on the hub. The tenant administers the workload cluster, not the hub or the DPU cluster.

**Zero trust here means that even a user with root access on an x86 server cannot reach provider management interfaces.** A worker can reach its published workload API without gaining access to the hub API, the server BMC or the BlueField management interfaces. This boundary applies even when there is only one tenant. It does not require workers in the same cluster to be isolated from one another, and it does not provide network isolation between tenants.

## Cluster layout

![The x86 server joins the workload cluster; the BlueField Arm joins the provider's DPU cluster.](diagrams/cluster-layout-overview.png)

Each server has two distinct management controllers: the **host BMC** manages the physical server, and the **DPU BMC** manages its BlueField card. The BlueField Arm also has its own network interface, `oob_net0`, for provider management traffic. These interfaces may share an out-of-band (OOB) network; they are not part of the x86 worker network.

The two hosted clusters have separate APIs, etcd and Nodes, but **the hub is a shared administrative and failure domain**. It holds both control planes and the provider's hardware credentials. A single hub does not mean a single physical node; it means the clusters share a management system. Separate provider hubs are an alternative where independent management domains are required.

### Who manages what

- **HyperShift and MCE** manage the hosted control planes and NodePools. **ACM** manages registered clusters and provides the management console.
- **DPF** discovers and provisions BlueFields through their DPU BMCs and deploys DPU services. The provider manages the DPU independently of the tenant operating system.
- **Metal3** uses the host BMC to inspect and boot the x86 server. **Assisted Installer and the Agent provider** discover the server, associate it with a workload-cluster Machine and install Red Hat Enterprise Linux CoreOS (RHCOS).
- **`dpf-hcp-provisioner-operator`** integrates DPF with the hosted DPU cluster. The related [host attribution design](host-reboot-attribution.md) explains how the provider can identify the tenant Node associated with a DPU.

**Standalone workload cluster.** The workload control plane can instead run on tenant hardware. In that case workers use the standalone cluster's API, while the BlueField Arm nodes still join `dpucluster` on the provider hub. If the tenant registers its cluster with ACM, the ACM agent also needs connectivity to the hub. Registration alone does not create the Assisted and Machine records used for host attribution.

## Network boundaries

The requirement is **which systems can communicate**, not how the site configures its switches. A worker VRF (a separate routing table) is one way to separate worker traffic from management traffic. **A VRF is not required.** The VLANs and routing domains in the [site diagrams](#example-site-layouts) are examples.

- **Provider management:** DPF reaches the DPU BMC; Metal3 reaches the host BMC; the BlueField Arm reaches the private DPU cluster API over `oob_net0`. The proposed host attribution controller also reads inventory from the host BMC. These management paths and credentials belong to provider components, not to tenant workloads.
- **Workload network:** The x86 worker reaches its peers and the services its cluster needs through the BlueField data path. These include the workload API, published bootstrap and Konnectivity endpoints, DNS, time services and image registries. Publishing a workload endpoint on the hub does not expose the hub administration API or grant general access to hub ingress.
- **Installation:** The x86 discovery agent must reach Assisted Service and the image endpoints it uses. With Redfish virtual media, the host BMC also needs a path to fetch the discovery image; that is separate from the x86 agent's connection. If site policy blocks installer traffic, allow the required endpoints for installation. Whether that access remains available afterward is site policy, not an Assisted or DPF requirement of this architecture.

The management boundary applies throughout discovery, installation and normal operation. Neither the worker network nor a host-local DPU interface should give the x86 host access to the private DPU API, either BMC, the Arm management interface or switch management. Tenant-facing services on the hub must not provide an indirect path to those interfaces either.

**Sites without DHCP:** A separate enhancement will describe static addressing for the host and management interfaces, including discovery and the installed operating system.

## Getting hosts onto DPUs

Two deployments take place on the same physical server. DPF deploys the **DPU**; the standard OpenShift Agent platform installs the **x86 worker**.

1. **Register the server.** The provider creates a `BareMetalHost` on the hub with the **server's** BMC address and credentials. This tells Metal3 which server to boot. DPF discovers the BlueField using the **card's** BMC, not the server BMC.
2. **Deploy the DPU.** DPF provisions the BlueField and its networking services. Its Arm node joins `dpucluster`. The server's workload traffic uses the BlueField data path; the card's management traffic stays on the provider network.
3. **Install the x86 worker.** Metal3 boots the server with the Assisted discovery image for an `InfraEnv`. The host appears on the hub as an `Agent`. The Agent provider selects an approved, eligible Agent for a Machine requested by the tenant's `NodePool`. Assisted installs RHCOS, and the x86 server joins the workload cluster as a worker.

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

- [NVIDIA DPF Zero Trust](https://github.com/NVIDIA/doca-platform/blob/public-main/docs/public/user-guides/zero-trust/README.md) and [HBN forwarding on a BlueField physical function](https://networking-docs.nvidia.com/dpf/26.4.0/hbn-in-dpf-zero-trust).
- [OpenShift hosted control plane networking requirements](https://docs.redhat.com/en/documentation/openshift_container_platform/4.22/html/hosted_control_planes/hcp-networking#hcp-bm-firewall-port-svc-reqs_hcp-networking).
- [Assisted bare-metal host integration](https://github.com/openshift/assisted-service/blob/master/docs/hive-integration/baremetal-agent-controller.md) and [Metal3 live ISO boot](https://book.metal3.io/bmo/live-iso).
