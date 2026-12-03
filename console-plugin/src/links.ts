import type { SourceRef } from './types';

const CLUSTER_NAMESPACE_PLACEHOLDER = '~managed-cluster';

export function resourceLink(path: string, ref?: SourceRef): string | undefined {
  if (!ref) {
    return undefined;
  }
  return `/k8s/ns/${ref.namespace}/${path}/${ref.name}`;
}

export const dpuLink = (ref: SourceRef) =>
  resourceLink('provisioning.dpu.nvidia.com~v1alpha1~DPU', ref);

export const dpuNodeLink = (ref: SourceRef) =>
  resourceLink('provisioning.dpu.nvidia.com~v1alpha1~DPUNode', ref);

export const bmhLink = (ref: SourceRef) =>
  resourceLink('metal3.io~v1alpha1~BareMetalHost', ref);

export const agentLink = (ref: SourceRef) =>
  resourceLink('agent-install.openshift.io~v1beta1~Agent', ref);

export const agentMachineLink = (ref: SourceRef) =>
  resourceLink(
    'capi-provider.agent-install.openshift.io~v1beta1~AgentMachine',
    ref,
  );

export const machineLink = (ref: SourceRef) =>
  resourceLink('cluster.x-k8s.io~v1beta2~Machine', ref);

export const clusterLink = (cluster: string) =>
  `/multicloud/infrastructure/clusters/details/${CLUSTER_NAMESPACE_PLACEHOLDER}/${cluster}/overview`;

export const nodeLink = (node: string) =>
  `/search?q=${encodeURIComponent(node)}`;
