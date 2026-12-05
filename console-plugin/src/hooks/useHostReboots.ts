import { useEffect, useMemo, useState } from 'react';
import {
  parseHostsResponse,
  type ClusterHostMap,
  type HostMapEntry,
  type HostsResponse,
} from '../hostmap';

// The console proxies this path to the operator's live host API with the
// logged-in user's token (ConsolePlugin.spec.proxy, authorization: UserToken).
export const HOSTS_API =
  '/api/proxy/plugin/dpu-host-reboot-plugin/hosts/v1/hosts';

const POLL_INTERVAL_MS = 15000;

export type HostReboots = {
  mapRows: HostMapEntry[];
  unattributedRows: HostMapEntry[];
  maps: ClusterHostMap[];
  clusterNames: string[];
  observedAt?: string;
  apiError: string | null;
  mapWarning: string | null;
  loaded: boolean;
};

type LiveState = {
  response?: HostsResponse;
  // error means the live map is unavailable; warning means it is displayed but
  // some entries were dropped. They must not share a field, or a partial
  // response would render as an outage.
  error: string | null;
  warning: string | null;
  loaded: boolean;
};

export function useHostReboots(): HostReboots {
  const [live, setLive] = useState<LiveState>({
    error: null,
    warning: null,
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
          // Keep the last good snapshot: one bad payload must not blank the
          // map for a whole poll interval.
          setLive((previous) => ({
            ...previous,
            error: parsed.error,
            warning: null,
            loaded: true,
          }));
          return;
        }
        setLive({
          response: parsed.response,
          error: null,
          warning: parsed.error,
          loaded: true,
        });
      } catch (err) {
        if (!cancelled) {
          // A transient failure keeps showing the previous snapshot with the
          // outage alert.
          setLive((previous) => ({
            ...previous,
            error: (err as Error).message,
            warning: null,
            loaded: true,
          }));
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
    const maps = live.response?.clusters ?? [];
    const mapRows: HostMapEntry[] = maps.flatMap((cluster) => cluster.dpus);
    const unattributedRows = live.response?.unattributed ?? [];
    const clusterNames = maps
      .map((cluster) => cluster.cluster)
      .sort((a, b) => a.localeCompare(b));
    return {
      mapRows,
      unattributedRows,
      maps,
      clusterNames,
      observedAt: live.response?.observedAt,
      apiError: live.error,
      mapWarning: live.warning,
    };
  }, [live]);

  return {
    ...derived,
    loaded: live.loaded,
  };
}
