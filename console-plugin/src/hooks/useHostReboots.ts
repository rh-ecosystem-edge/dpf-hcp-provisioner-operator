import { useK8sWatchResource } from '@openshift-console/dynamic-plugin-sdk';
import type { K8sResourceCommon } from '@openshift-console/dynamic-plugin-sdk';
import { useMemo } from 'react';
import { parseRecord, toHostRows, toInvalidRows } from '../record';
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

    for (const cluster of data ?? []) {
      const name = cluster.metadata?.name;
      if (!name) {
        continue;
      }
      clusterNames.push(name);
      const raw = cluster.metadata?.annotations?.[REBOOT_ANNOTATION];
      const { record, error: parseError } = parseRecord(raw);
      if (parseError) {
        parseErrors.push({ cluster: name, error: parseError });
      }
      if (record) {
        parsed.push({ cluster: name, record });
      }
    }

    clusterNames.sort((a, b) => a.localeCompare(b));
    return {
      rows: toHostRows(parsed),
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
