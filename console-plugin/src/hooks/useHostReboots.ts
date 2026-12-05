import { useK8sWatchResource } from '@openshift-console/dynamic-plugin-sdk';
import type { K8sResourceCommon } from '@openshift-console/dynamic-plugin-sdk';
import { useEffect, useMemo, useState } from 'react';
import { parseRecord, toHostRows, toInvalidRows } from '../record';
import {
  parseHostsResponse,
  type ClusterHostMap,
  type HostMapEntry,
  type HostsResponse,
} from '../hostmap';
import {
  REBOOT_ANNOTATION,
  type ClusterRecord,
  type HostRow,
  type InvalidRow,
} from '../types';

// The console proxies this path to the operator's live host API with the
// logged-in user's token (ConsolePlugin.spec.proxy, authorization: UserToken).
export const HOSTS_API =
  '/api/proxy/plugin/dpu-host-reboot-plugin/hosts/v1/hosts';

const POLL_INTERVAL_MS = 15000;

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
  unattributedRows: HostMapEntry[];
  maps: ClusterHostMap[];
  observedAt?: string;
  apiError: string | null;
  invalidRows: InvalidRow[];
  parseErrors: ParseError[];
  clusterNames: string[];
  loaded: boolean;
  error: Error | null;
};

type LiveState = {
  response?: HostsResponse;
  error: string | null;
  loaded: boolean;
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
  const [live, setLive] = useState<LiveState>({
    error: null,
    loaded: false,
  });

  useEffect(() => {
    let cancelled = false;
    const load = async () => {
      try {
        const response = await fetch(HOSTS_API, {
          headers: { Accept: 'application/json' },
          cache: 'no-store',
        });
        if (!response.ok) {
          throw new Error(`${response.status} ${response.statusText}`);
        }
        const parsed = parseHostsResponse(await response.json());
        if (cancelled) {
          return;
        }
        if (!parsed.response) {
          setLive({ error: parsed.error, loaded: true });
          return;
        }
        setLive({ response: parsed.response, error: parsed.error, loaded: true });
      } catch (err) {
        if (!cancelled) {
          setLive({ error: (err as Error).message, loaded: true });
        }
      }
    };
    void load();
    const timer = setInterval(load, POLL_INTERVAL_MS);
    return () => {
      cancelled = true;
      clearInterval(timer);
    };
  }, []);

  const derived = useMemo(() => {
    const parseErrors: ParseError[] = [];
    const clusterNames: string[] = [];
    const mappedClusters = new Set(
      live.response?.clusters.map((cluster) => cluster.cluster) ?? [],
    );
    const mapRows: HostMapEntry[] =
      live.response?.clusters.flatMap((cluster) => cluster.dpus) ?? [];
    const unattributedRows = live.response?.unattributed ?? [];
    const maps = live.response?.clusters ?? [];

    // The reboot record is always read for invalid sources and parse errors.
    // Its hosts are the fallback only for clusters the live API did not cover
    // (API failure, or a cluster the user may not see in the map).
    const allRecords: ClusterRecord[] = [];
    const fallbackRecords: ClusterRecord[] = [];
    for (const cluster of data ?? []) {
      const name = cluster.metadata?.name;
      if (!name) {
        continue;
      }
      clusterNames.push(name);
      const { record, error: parseError } = parseRecord(
        cluster.metadata?.annotations?.[REBOOT_ANNOTATION],
      );
      if (parseError) {
        parseErrors.push({ cluster: name, error: parseError });
      }
      if (record) {
        allRecords.push({ cluster: name, record });
        if (!live.response || !mappedClusters.has(name)) {
          fallbackRecords.push({ cluster: name, record });
        }
      }
    }

    clusterNames.sort((a, b) => a.localeCompare(b));
    return {
      rows: toHostRows(fallbackRecords),
      mapRows,
      unattributedRows,
      maps,
      observedAt: live.response?.observedAt,
      apiError: live.error,
      invalidRows: toInvalidRows(allRecords),
      parseErrors,
      clusterNames,
    };
  }, [data, live]);

  return {
    ...derived,
    loaded: loaded && live.loaded,
    error: (error as Error | null) ?? null,
  };
}
