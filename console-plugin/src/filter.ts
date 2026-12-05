import type { HostMapEntry } from './hostmap';

export type MapFilter = { search: string; cluster: string; status: string };

export function filterMapRows(
  rows: HostMapEntry[],
  filter: MapFilter,
): HostMapEntry[] {
  const search = filter.search.trim().toLowerCase();
  return rows.filter((row) => {
    if (filter.cluster && row.cluster !== filter.cluster) {
      return false;
    }
    if (filter.status && row.status !== filter.status) {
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
      row.status,
      row.reason,
      row.detail,
    ]
      .filter(Boolean)
      .join(' ')
      .toLowerCase();
    return haystack.includes(search);
  });
}
