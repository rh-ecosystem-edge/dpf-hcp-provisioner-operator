# Single-hub zero-trust design set

Two documents, in order:

1. [Single-hub zero-trust deployment](single-hub-zero-trust.md) — deployment context, one-hub topology, ownership, network requirements, the provisioning flow, and getting hosts onto DPUs. About 10 minutes.
2. [DPU-to-host mapping](dpu-host-mapping.md) — how the operator links a DPU to its physical host and tenant Node, how it reports missing or conflicting links, and how the provider uses the mapping during maintenance. About 15 minutes.

## Diagrams

The diagrams are embedded in the design documents:

- [Cluster layout](diagrams/cluster-layout-overview.png)
- [Network and isolation map](diagrams/network-isolation-map.png)
- [Rack network map](diagrams/rack-network-map.png)
- [Single-hub fabric map](diagrams/single-hub-fabric-map.png)
- [DPU and host installation sequence](diagrams/dpu-install-sequence.png)
- [DPU reprovision sequence](diagrams/dpu-reprovision-sequence.png)

Editable `.drawio` sources and decks are kept outside this repository. The two sequence charts are generated as SVG (`diagrams/dpu-*-sequence.svg`) and exported to PNG.
