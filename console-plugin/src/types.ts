export const REBOOT_ANNOTATION = 'host.dpu.hcp.io/reboot-required';
export const RECORD_VERSION = 1;

export type SourceRef = {
  namespace: string;
  name: string;
  uid?: string;
};

export type Entry = {
  bmh: SourceRef;
  node: string;
  agent: SourceRef;
  dpuNodes: SourceRef[];
  dpuDevices: string[];
  method?: string;
  since: string;
};

export type Record = {
  version: number;
  clusterUID?: string;
  hosts: Entry[];
  invalidSources: SourceRef[];
};

export type HostRow = Entry & { cluster: string };
export type InvalidRow = SourceRef & { cluster: string };

export type ClusterRecord = { cluster: string; record: Record };
