# Single-hub zero-trust design set

Two documents, in order:

1. [Single-hub zero-trust deployment](single-hub-zero-trust.md) — deployment context, one-hub topology, ownership, network requirements, the provisioning flow, and getting hosts onto DPUs. About 10 minutes.
2. [Host reboot attribution and drain handoff](host-reboot-attribution.md) — the operator feature that maps DPF's node-effect hold and reboot requests to the tenant Node to drain: attribution chain, states, `DPUHostMapping` objects, console and phase 2. About 15 minutes.

## Diagrams

The diagrams are embedded in the design documents:

- [Cluster layout](diagrams/cluster-layout-overview.png)
- [Network and isolation map](diagrams/network-isolation-map.png)
- [Rack network map](diagrams/rack-network-map.png)
- [Single-hub fabric map](diagrams/single-hub-fabric-map.png)
- [DPU and host installation sequence](diagrams/dpu-install-sequence.png)
- [DPU reprovision sequence](diagrams/dpu-reprovision-sequence.png)

Editable `.drawio` sources and decks are kept outside this repository. The two sequence charts are generated as SVG (`diagrams/dpu-*-sequence.svg`) and exported to PNG.
