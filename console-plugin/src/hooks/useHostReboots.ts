import { useK8sWatchResource } from '@openshift-console/dynamic-plugin-sdk';
import type { K8sResourceCommon } from '@openshift-console/dynamic-plugin-sdk';
import { useMemo } from 'react';
import { rowFromMapping } from '../hostmap';
import type { DPUHostMapping, HostMapEntry } from '../hostmap';

// DPUHostMapping is the operator-projected row (provisioning.dpu.hcp.io/v1alpha1).
export const DPU_HOST_MAPPING_GVK = {
  group: 'provisioning.dpu.hcp.io',
  version: 'v1alpha1',
  kind: 'DPUHostMapping',
};

export type DPUHostMappingResource = K8sResourceCommon & DPUHostMapping;

export type HostReboots = {
  mapRows: HostMapEntry[];
  unattributedRows: HostMapEntry[];
  clusterNames: string[];
  loaded: boolean;
  error: Error | null;
};

export function useHostReboots(): HostReboots {
  // No namespace: the mappings live next to their cards, wherever DPF runs.
  // That makes this a cluster-wide list, which needs a cluster-scoped grant
  // (a ClusterRoleBinding to the chart's viewer role). It is not narrowed to
  // the namespaces a user may read: it either succeeds or is forbidden.
  const [items, loaded, error] = useK8sWatchResource<DPUHostMappingResource[]>({
    groupVersionKind: DPU_HOST_MAPPING_GVK,
    isList: true,
  });

  return useMemo(() => {
    const rows = (items ?? []).flatMap((item): HostMapEntry[] => {
      const row = rowFromMapping(item);
      return row ? [row] : [];
    });
    const mapRows = rows.filter((row) => row.cluster !== '');
    const unattributedRows = rows.filter((row) => row.cluster === '');
    const clusterNames = Array.from(
      new Set(mapRows.map((row) => row.cluster)),
    ).sort((a, b) => a.localeCompare(b));
    return {
      mapRows,
      unattributedRows,
      clusterNames,
      loaded,
      error: (error as Error | null) ?? null,
    };
  }, [items, loaded, error]);
}
