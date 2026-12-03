import type { HostRow } from './types';

export type RowFilter = { search: string; cluster: string };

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
