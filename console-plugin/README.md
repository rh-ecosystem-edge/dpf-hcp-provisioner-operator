# DPUs console plugin

An OpenShift/ACM console dynamic plugin that shows, per managed cluster, how
each `DPUDevice` maps to its physical host — BareMetalHost, Agent, AgentMachine,
Machine and Node — together with a status, and which hosts currently require an
external reboot.

The page **watches `DPUHostMapping` objects** (`dpuhostmappings.provisioning.dpu.hcp.io`)
projected by the operator; the console plugin SDK handles updates and RBAC. There
is no operator API, proxy or token forwarding: the objects are the durable
signal and the row detail in one place. A watch error (usually a missing
permission) shows the page alert.

Tenant attribution is strict: it comes only from an Agent. DPUs with no Agent
(or an Agent not bound to a cluster) appear in the **Unattributed** section with
their BMH when it is known. A hub administrator can set
`host.dpu.hcp.io/dpu-node: <dpu-node>` on a BMH to associate the server
explicitly. Without that annotation, the operator matches the card serial
against Metal3 firmware inventory. A BMH with the annotation is never used as
a firmware fallback.

The page appears under **Fleet management → Infrastructure → DPUs**.

Each card's `DPUHostMapping` shares its `DPUDevice` name and namespace and
survives replacement of the `DPU` installation. The Mode column shows `nic`
or `dpu` when reported. Only `Mapped=True` with reason `Synced` identifies a
worker. An unknown mapping appears as Joining.

`ProvisioningOnHold`, `ReprovisionPending`, `RebootRequired` and `RebootFailed`
remain visible independently of mapping status. A malformed hold is an error,
not a confirmed pause. A temporary mapping preserves a hold or external reboot
request when no card mapping covers the `DPUNode`.

Alerts group cards only when they reference the same BMH namespace and name.
Without a BMH reference each row counts separately.

## Prerequisites

- OpenShift 4.22 with MCE/ACM, which provides the `acm` console perspective.
- The `dpf-hcp-provisioner-operator` chart, which installs the `DPUHostMapping` CRD
  and projects the objects.
- `cluster-admin` for the install: the chart creates a `ConsolePlugin`, a
  cluster-scoped patcher `ClusterRole`, and a hook Job that edits
  `consoles.operator.openshift.io/cluster.spec.plugins`.
- Console users need `get`, `list` and `watch` on
  `dpuhostmappings.provisioning.dpu.hcp.io` across all namespaces; see
  [Grant access](#grant-access).
- A plugin image built from `console-plugin/Dockerfile`. CI does not build it
  and the chart has no default, so build and push it yourself.

## Build and push the image

```bash
IMG=quay.io/<org>/dpu-host-reboot-plugin
TAG=<tag>
docker build --platform linux/amd64 -t "${IMG}:${TAG}" console-plugin
docker push "${IMG}:${TAG}"
```

The plugin is a static bundle served by nginx; it is not the operator image.
The chart fails to render until `plugin.image.repository` and
`plugin.image.tag` are set.

## Install

```bash
helm upgrade --install dpu-host-reboot-console-plugin \
  helm/dpu-host-reboot-console-plugin \
  --namespace dpf-hcp-provisioner-system \
  --create-namespace \
  --reset-values \
  --set plugin.image.repository="${IMG}" \
  --set plugin.image.tag="${TAG}"
```

`--reset-values` matters on an upgrade: Helm otherwise reuses the values stored
in the release and ignores changes in `values.yaml`. It also drops the image
you passed last time, so pass both `--set` flags on every upgrade.

The post-install/post-upgrade Job appends `dpu-host-reboot-plugin` to the
console operator's plugin list, preserving the existing order. Reload the
console after the Job completes.

## Grant access

The page watches `DPUHostMapping` objects with no namespace, because they live
next to their DPUs wherever DPF runs. That is a cluster-wide list, and
Kubernetes does not narrow it to the namespaces a user may read: it either
succeeds or is forbidden. A RoleBinding in `dpf-operator-system` is therefore
not enough; the user gets a 403 and the page shows “Unable to load host reboot
data”.

The chart ships an unbound `dpu-host-reboot-plugin-viewer` ClusterRole
(`get`, `list`, `watch` on `dpuhostmappings`). Bind it cluster-wide for the hub
administrators who may read DPUs:

```bash
oc create clusterrolebinding dpu-host-mapping-viewers \
  --clusterrole=dpu-host-reboot-plugin-viewer --group=<admins>

# Check a user:
oc auth can-i list dpuhostmappings.provisioning.dpu.hcp.io --all-namespaces --as=<user>
```

The rows expose every tenant's host, node and Agent names, so do not aggregate
the role into `view`/`admin`.

## Verify

```bash
oc get consoleplugin dpu-host-reboot-plugin
oc get consoles.operator.openshift.io cluster -o jsonpath='{.spec.plugins}'
oc -n dpf-hcp-provisioner-system get deploy,svc dpu-host-reboot-plugin
oc get clusterrole dpu-host-reboot-plugin-viewer
oc -n dpf-hcp-provisioner-system get job dpu-host-reboot-plugin-patcher

# The projected rows, all tenants and one tenant:
oc get dpuhostmappings -A -o wide
oc get dhm -A -l host.dpu.hcp.io/cluster=<tenant>
oc -n dpf-operator-system get dhm <dpu-name> -o yaml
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
