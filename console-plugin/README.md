# DPUs console plugin

An OpenShift/ACM console dynamic plugin that shows, per managed cluster, how
each DPF `DPU` maps to its physical host — BareMetalHost, Agent, AgentMachine,
Machine and Node — together with a status, and which hosts currently require an
external reboot.

The mapping is **live**: the page calls the operator's host API through the
console plugin proxy
(`/api/proxy/plugin/dpu-host-reboot-plugin/hosts/v1/hosts`), which is served
from the operator's informer cache and authenticated with the logged-in user's
token (`ConsolePlugin.spec.proxy` with `authorization: UserToken`). Nothing is
stored on the cluster, so there is no snapshot to go stale.

The small `host.dpu.hcp.io/reboot-required` annotation on each ManagedCluster
remains as the machine-readable reboot record and as the fallback for clusters
whose operator does not serve the API. The page says so when it is running from
that fallback.

Tenant attribution is strict: it comes only from an Agent. DPUs with no Agent
(or an Agent not bound to a cluster) appear in the **Unattributed** section with
their BMH when it is known. The operator records
`host.dpu.hcp.io/bmh: <ns>/<bmh>` on the DPUNode automatically as last-known
host evidence (the tenant is still recomputed from the Agent); a user can set
`host.dpu.hcp.io/agent: <ns>/<agent>` to override the binding.

The page appears under **Fleet management → Infrastructure → DPUs**.

Statuses: `Synced`, `NodeJoining`, `AgentUnbound`, `Invalid`, `AgentMissing`,
`Ambiguous`, `Unmapped`, `Orphan`. Reboot state is a separate flag, so a live
request is counted even when the mapping is incomplete. The alert counts hosts,
not DPUs, with an “N not attributed” qualifier.

## Prerequisites

- OpenShift 4.22 with MCE/ACM, which provides the `acm` console perspective.
- The `dpf-hcp-provisioner-operator` chart installed with `hostAPI.enabled=true`
  (the default). It serves `:8082` over a service-CA certificate and creates the
  `dpf-hcp-provisioner-operator-host-api` Service.
- `cluster-admin` for the install: the chart creates a `ConsolePlugin`, a
  cluster-scoped patcher `ClusterRole`, and a hook Job that edits
  `consoles.operator.openshift.io/cluster.spec.plugins`.
- Console users need permission to get, list and watch `ManagedCluster`
  objects; the standard ACM roles provide it. The host API returns exactly the
  clusters the caller can list.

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
oc -n dpf-hcp-provisioner-system get svc dpf-hcp-provisioner-operator-host-api
oc get consoleplugin dpu-host-reboot-plugin -o jsonpath='{.spec.proxy}' | jq .
oc -n dpf-hcp-provisioner-system get job dpu-host-reboot-plugin-patcher

# The operator's live mapping for one cluster (through the console proxy this
# carries the user's token; here we use the operator's own service account):
oc -n dpf-hcp-provisioner-system port-forward svc/dpf-hcp-provisioner-operator-host-api 18082:8082 &
curl -sk https://127.0.0.1:18082/v1/hosts?cluster=tenant | jq .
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
