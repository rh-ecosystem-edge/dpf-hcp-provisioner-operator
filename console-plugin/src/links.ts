import type { MappedObjectReference, SourceRef } from './hostmap';

const CLUSTER_NAMESPACE_PLACEHOLDER = '~managed-cluster';

export function resourceLink(path: string, ref?: SourceRef): string | undefined {
  if (!ref) {
    return undefined;
  }
  return `/k8s/ns/${ref.namespace}/${path}/${ref.name}`;
}

// objectLink builds the console URL from the reference the operator published:
// the console resource path is "group~version~Kind". Every reference the
// operator writes carries both fields, so there is nothing to fall back to.
export function objectLink(
  ref?: MappedObjectReference,
): string | undefined {
  if (!ref?.apiVersion || !ref.kind) {
    return undefined;
  }
  // apiVersion is "<group>/<version>", or just "<version>" for the core group.
  const [group, version] = ref.apiVersion.includes('/')
    ? ref.apiVersion.split('/', 2)
    : ['', ref.apiVersion];
  const path = group
    ? `${group}~${version}~${ref.kind}`
    : `${version}~${ref.kind}`;
  return resourceLink(path, ref);
}

export const dpuDeviceLink = (ref: SourceRef) =>
  resourceLink('provisioning.dpu.nvidia.com~v1alpha1~DPUDevice', ref);

export const dpuLink = (ref: SourceRef) =>
  resourceLink('provisioning.dpu.nvidia.com~v1alpha1~DPU', ref);

export const dpuNodeLink = (ref: SourceRef) =>
  resourceLink('provisioning.dpu.nvidia.com~v1alpha1~DPUNode', ref);

export const NODE_EFFECT_HOLD_ANNOTATION =
  'provisioning.dpu.nvidia.com/wait-for-external-nodeeffect';

// holdReleaseCommand releases DPF's node-effect hold on the linked
// DPUNodeMaintenance. Offer it only when isReleasable(row) holds.
export const holdReleaseCommand = (ref: SourceRef) =>
  `oc annotate dpunodemaintenance -n ${ref.namespace} ${ref.name} ` +
  `${NODE_EFFECT_HOLD_ANNOTATION}=false --overwrite`;

export const clusterLink = (cluster: string) =>
  `/multicloud/infrastructure/clusters/details/${CLUSTER_NAMESPACE_PLACEHOLDER}/${cluster}/overview`;

export const nodeLink = (node: string) =>
  `/search?q=${encodeURIComponent(node)}`;
