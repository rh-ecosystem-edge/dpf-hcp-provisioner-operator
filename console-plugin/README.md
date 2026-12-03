# DPUs console plugin

An OpenShift/ACM console dynamic plugin that shows, per managed cluster, how
each DPF `DPU` maps to its physical host — BareMetalHost, Agent, AgentMachine,
Machine and Node — together with a status, and which hosts currently require an
external reboot. It reads two annotations the `dpf-hcp-provisioner-operator`
publishes on each `ManagedCluster`:

- `host.dpu.hcp.io/dpu-map` — the versioned DPU-to-host snapshot.
- `host.dpu.hcp.io/reboot-required` — the smaller reboot record. It is used as
  the fallback for clusters whose operator does not publish a map.

The page appears under **Fleet management → Infrastructure → DPUs**.

Statuses: `Synced`, `RebootRequired`, `NodeJoining`, `Invalid`, `AgentMissing`,
`Ambiguous`, `Unmapped`, `Orphan`. The alert counts hosts, not DPUs, so two DPUs
on one BareMetalHost count once. If the map exceeds its annotation budget the
operator keeps the rows that need attention first and sets `truncated: true`;
the page shows an information alert.

## Prerequisites

- OpenShift 4.22 with MCE/ACM, which provides the `acm` console perspective.
- `cluster-admin` for the install: the chart creates a `ConsolePlugin`, a
  cluster-scoped patcher `ClusterRole`, and a hook Job that edits
  `consoles.operator.openshift.io/cluster.spec.plugins`.
- The `dpf-hcp-provisioner-operator` notifier running on the hub and publishing
  the annotations (otherwise the page shows the empty state).
- Console users need permission to get, list and watch `ManagedCluster`
  objects; the standard ACM roles provide it.

## Build and push the image

```bash
docker build --platform linux/amd64 \
  -t quay.io/itsoiref/dpf-hcp-provisioner-operator:console-plugin-<tag> console-plugin
docker push quay.io/itsoiref/dpf-hcp-provisioner-operator:console-plugin-<tag>
```

The plugin image shares the public operator repository. Update
`plugin.image.tag` in `values.yaml` (or pass `--set`) after a push; the chart
default is the last tested build.

## Install

```bash
helm upgrade --install dpu-host-reboot-console-plugin \
  helm/dpu-host-reboot-console-plugin \
  --namespace dpf-hcp-provisioner-system \
  --create-namespace \
  --reset-values \
  --set plugin.image.tag=console-plugin-<tag>
```

`--reset-values` matters on an upgrade: Helm otherwise reuses the values stored
in the release and ignores changes in `values.yaml`.

The post-install/post-upgrade Job appends `dpu-host-reboot-plugin` to the
console operator's plugin list, preserving the existing order. Reload the
console after the Job completes.

## Verify

```bash
oc get consoleplugin dpu-host-reboot-plugin
oc get consoles.operator.openshift.io cluster -o jsonpath='{.spec.plugins}'
oc -n dpf-hcp-provisioner-system get deploy,svc dpu-host-reboot-plugin
oc -n dpf-hcp-provisioner-system get job dpu-host-reboot-plugin-patcher

# The operator's snapshot for one cluster:
oc get managedcluster tenant \
  -o jsonpath='{.metadata.annotations.host\.dpu\.hcp\.io/dpu-map}' | jq .
```

Then open the console, switch to **Fleet management**, and select
**Infrastructure → DPUs**.

## Uninstall

Remove the plugin from the console operator before deleting the release so the
console does not keep a dangling plugin name:

```bash
current=$(oc get consoles.operator.openshift.io cluster -o json | jq -c '.spec.plugins // []')
remaining=$(jq -c --argjson c "${current}" -n '$c - ["dpu-host-reboot-plugin"]')
oc patch consoles.operator.openshift.io cluster --type=merge \
  --patch "{\"spec\":{\"plugins\":${remaining}}}"
helm uninstall dpu-host-reboot-console-plugin -n dpf-hcp-provisioner-system
```

## Development

```bash
cd console-plugin
npm install
npm test -- --runInBand
npm run typecheck
npm run build
```
