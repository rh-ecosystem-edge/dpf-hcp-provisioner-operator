# DPU Host Reboots console plugin

An OpenShift/ACM console dynamic plugin that shows which hosts in which managed
clusters currently require an external reboot. It reads the
`host.dpu.hcp.io/reboot-required` annotation published by the
`dpf-hcp-provisioner-operator` host reboot notifier on each `ManagedCluster`.

The page appears under **DPU → Hosts** in the administrator perspective. It
shows one row per host (BareMetalHost, cluster, node, agent, DPU nodes, method,
since) and a separate table for DPU nodes the operator could not map to a host.

## Prerequisites

- OpenShift 4.22 with the ACM console (`acm` plugin) installed.
- `cluster-admin` for the install: the chart creates a `ConsolePlugin`, a
  cluster-scoped patcher `ClusterRole`, and a hook Job that edits
  `consoles.operator.openshift.io/cluster.spec.plugins`.
- The `dpf-hcp-provisioner-operator` notifier running on the hub and writing
  reboot records (otherwise the page shows the empty state).
- Console users need permission to list `ManagedCluster` objects; the standard
  ACM roles provide it.

## Build and push the image

```bash
docker build --platform linux/amd64 \
  -t quay.io/itsoiref/dpf-hcp-provisioner-operator:console-plugin-<tag> console-plugin
docker push quay.io/itsoiref/dpf-hcp-provisioner-operator:console-plugin-<tag>
```

The plugin image shares the public operator repository. The chart defaults to
the tested `console-plugin-b17da8a3` tag.

## Install

```bash
helm upgrade --install dpu-host-reboot-console-plugin \
  helm/dpu-host-reboot-console-plugin \
  --namespace dpf-hcp-provisioner-system \
  --create-namespace \
  --set plugin.image.tag=console-plugin-<tag>
```

The post-install Job appends `dpu-host-reboot-plugin` to the console operator's
plugin list. Reload the console after the Job completes.

## Verify

```bash
oc get consoleplugin dpu-host-reboot-plugin
oc get consoles.operator.openshift.io cluster -o jsonpath='{.spec.plugins}'
oc -n dpf-hcp-provisioner-system get deploy,svc dpu-host-reboot-plugin
oc -n dpf-hcp-provisioner-system get job dpu-host-reboot-plugin-patcher
```

Then open the console, switch to the administrator perspective, and select
**DPU → Hosts**. With no pending external reboot the page shows
"No hosts require a reboot".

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
