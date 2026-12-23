import { rowState, type HostMapEntry } from './hostmap';

// state matches the displayed State text; mapping matches the mapping bucket.
export type MapFilter = {
  search: string;
  cluster: string;
  state: string;
  mapping: string;
};

export function filterMapRows(
  rows: HostMapEntry[],
  filter: MapFilter,
): HostMapEntry[] {
  const search = filter.search.trim().toLowerCase();
  return rows.filter((row) => {
    if (filter.cluster && row.cluster !== filter.cluster) {
      return false;
    }
    const state = rowState(row);
    if (filter.state && state?.text !== filter.state) {
      return false;
    }
    if (filter.mapping && row.bucket !== filter.mapping) {
      return false;
    }
    if (!search) {
      return true;
    }
    const haystack = [
      row.dpuDevice?.name,
      row.dpu?.name,
      row.dpuNode?.name,
      row.serial,
      row.dpuMode,
      row.bmh?.name,
      row.host,
      row.agent?.name,
      row.machine?.name,
      row.node,
      row.cluster,
      row.bucket,
      row.dpuPhase,
      state?.text,
      row.reason,
      row.detail,
    ]
      .filter(Boolean)
      .join(' ')
      .toLowerCase();
    return haystack.includes(search);
  });
}
