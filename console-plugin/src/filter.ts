import type { HostMapEntry } from './hostmap';
import type { HostRow } from './types';

export type RowFilter = { search: string; cluster: string };
export type MapFilter = RowFilter & { status: string };

export function filterRows(rows: HostRow[], filter: RowFilter): HostRow[] {
  const search = filter.search.trim().toLowerCase();
  return rows.filter((row) => {
    if (filter.cluster && row.cluster !== filter.cluster) {
      return false;
    }
    if (!search) {
      return true;
    }
    const haystack = [
      row.bmh.name,
      row.bmh.namespace,
      row.node,
      row.agent.name,
      ...row.dpuNodes.map((node) => node.name),
      ...row.dpuDevices,
    ]
      .join(' ')
      .toLowerCase();
    return haystack.includes(search);
  });
}

export function filterMapRows(
  rows: HostMapEntry[],
  filter: MapFilter,
): HostMapEntry[] {
  const search = filter.search.trim().toLowerCase();
  return rows.filter((row) => {
    if (filter.cluster && row.cluster !== filter.cluster) {
      return false;
    }
    if (filter.status && (row.mappingStatus ?? row.status) !== filter.status) {
      return false;
    }
    if (!search) {
      return true;
    }
    const haystack = [
      row.dpu?.name,
      row.dpuNode?.name,
      row.serial,
      row.bmh?.name,
      row.host,
      row.agent?.name,
      row.machine?.name,
      row.node,
      row.cluster,
    ]
      .filter(Boolean)
      .join(' ')
      .toLowerCase();
    return haystack.includes(search);
  });
}
