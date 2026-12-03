import { useK8sWatchResource } from '@openshift-console/dynamic-plugin-sdk';
import type { K8sResourceCommon } from '@openshift-console/dynamic-plugin-sdk';
import { useMemo } from 'react';
import { parseRecord, toHostRows, toInvalidRows } from '../record';
import {
  HOST_MAP_ANNOTATION,
  parseHostMap,
  type HostMapEntry,
} from '../hostmap';
import {
  REBOOT_ANNOTATION,
  type ClusterRecord,
  type HostRow,
  type InvalidRow,
} from '../types';

export type ManagedClusterLike = K8sResourceCommon & {
  metadata?: {
    name?: string;
    annotations?: Record<string, string>;
  };
};

export type ParseError = { cluster: string; error: string };

export type HostReboots = {
  rows: HostRow[];
  mapRows: HostMapEntry[];
  invalidRows: InvalidRow[];
  parseErrors: ParseError[];
  clusterNames: string[];
  loaded: boolean;
  error: Error | null;
};

export function useHostReboots(): HostReboots {
  const [data, loaded, error] = useK8sWatchResource<ManagedClusterLike[]>({
    groupVersionKind: {
      group: 'cluster.open-cluster-management.io',
      version: 'v1',
      kind: 'ManagedCluster',
    },
    isList: true,
  });

  const derived = useMemo(() => {
    const parsed: ClusterRecord[] = [];
    const parseErrors: ParseError[] = [];
    const clusterNames: string[] = [];
    const mapRows: HostMapEntry[] = [];

    for (const cluster of data ?? []) {
      const name = cluster.metadata?.name;
      if (!name) {
        continue;
      }
      clusterNames.push(name);
      const annotations = cluster.metadata?.annotations;

      const raw = annotations?.[REBOOT_ANNOTATION];
      const { record, error: parseError } = parseRecord(raw);
      if (parseError) {
        parseErrors.push({ cluster: name, error: parseError });
      }
      if (record) {
        parsed.push({ cluster: name, record });
      }

      const { map, error: mapError } = parseHostMap(annotations?.[HOST_MAP_ANNOTATION]);
      if (mapError) {
        parseErrors.push({ cluster: name, error: mapError });
      }
      if (map) {
        mapRows.push(...map.dpus);
      }
    }

    clusterNames.sort((a, b) => a.localeCompare(b));
    return {
      rows: toHostRows(parsed),
      mapRows,
      invalidRows: toInvalidRows(parsed),
      parseErrors,
      clusterNames,
    };
  }, [data]);

  return {
    ...derived,
    loaded,
    error: (error as Error | null) ?? null,
  };
}
