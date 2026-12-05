import type { SourceRef } from './types';

export const STATUS = {
  synced: 'Synced',
  rebootRequired: 'RebootRequired',
  unmapped: 'Unmapped',
  ambiguous: 'Ambiguous',
  agentMissing: 'AgentMissing',
  agentUnbound: 'AgentUnbound',
  invalid: 'Invalid',
  nodeJoining: 'NodeJoining',
  orphan: 'Orphan',
} as const;

export type HostMapEntry = {
  // Absent for a live DPUNode that has no DPU object yet.
  dpu?: SourceRef;
  dpuNode?: SourceRef;
  serial?: string;
  bmh?: SourceRef;
  host?: string;
  agent?: SourceRef;
  agentMachine?: SourceRef;
  machine?: SourceRef;
  node?: string;
  cluster: string;
  status: string;
  mappingStatus?: string;
  rebootRequired?: boolean;
  reason?: string;
  since?: string | null;
};

export type ClusterHostMap = {
  cluster: string;
  machineApiVersion?: string;
  agentMachineApiVersion?: string;
  dpus: HostMapEntry[];
};

export type HostsResponse = {
  observedAt?: string;
  clusters: ClusterHostMap[];
  unattributed?: HostMapEntry[];
};

// Stable identity for a live row when there is no BMH or worker Node: the DPU
// when present, otherwise the DPUNode. Kind-prefixed so a DPU and a same-named
// DPUNode cannot collide.
export function rowFallbackID(entry: HostMapEntry): string {
  if (entry.dpu) {
    return `dpu:${entry.dpu.namespace}/${entry.dpu.name}`;
  }
  if (entry.dpuNode) {
    return `dpuNode:${entry.dpuNode.namespace}/${entry.dpuNode.name}`;
  }
  return '';
}

// parseHostsResponse validates the live API response and drops malformed
// entries without discarding the rest of the page.
export function parseHostsResponse(value: unknown): {
  response: HostsResponse | null;
  error: string | null;
} {
  if (!isObject(value) || !Array.isArray(value.clusters)) {
    return { response: null, error: 'invalid host response: not an object' };
  }
  const clusters: ClusterHostMap[] = [];
  let dropped = 0;
  for (const raw of value.clusters) {
    if (!isObject(raw) || typeof raw.cluster !== 'string') {
      dropped++;
      continue;
    }
    const cluster = raw.cluster;
    const rawEntries = Array.isArray(raw.dpus) ? (raw.dpus as unknown[]) : [];
    const dpus = rawEntries
      .map((entry) => parseEntry(entry, cluster))
      .filter((entry): entry is HostMapEntry => entry !== null);
    dropped += rawEntries.length - dpus.length;
    clusters.push({
      cluster,
      machineApiVersion:
        typeof raw.machineApiVersion === 'string'
          ? raw.machineApiVersion
          : undefined,
      agentMachineApiVersion:
        typeof raw.agentMachineApiVersion === 'string'
          ? raw.agentMachineApiVersion
          : undefined,
      dpus,
    });
  }

  const rawUnattributed = Array.isArray(value.unattributed)
    ? (value.unattributed as unknown[])
    : [];
  const unattributed = rawUnattributed
    .map((entry) => parseEntry(entry, ''))
    .filter((entry): entry is HostMapEntry => entry !== null);
  dropped += rawUnattributed.length - unattributed.length;

  return {
    response: {
      observedAt:
        typeof value.observedAt === 'string' ? value.observedAt : undefined,
      clusters,
      unattributed,
    },
    error:
      dropped > 0 ? `invalid host response: dropped ${dropped} malformed entries` : null,
  };
}

function isObject(value: unknown): value is { [key: string]: unknown } {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

function parseRef(value: unknown): SourceRef | null {
  if (!isObject(value)) {
    return null;
  }
  const namespace = typeof value.namespace === 'string' ? value.namespace : '';
  const name = typeof value.name === 'string' ? value.name : '';
  if (!name) {
    return null;
  }
  const ref: SourceRef = { namespace, name };
  if (typeof value.uid === 'string') {
    ref.uid = value.uid;
  }
  return ref;
}

function optionalRef(value: unknown): SourceRef | undefined | null {
  if (value === undefined || value === null) {
    return undefined;
  }
  // A present but malformed ref makes the row untrustworthy: drop it rather
  // than render a row with a silently missing link.
  return parseRef(value);
}

function parseEntry(value: unknown, cluster: string): HostMapEntry | null {
  if (!isObject(value)) {
    return null;
  }
  const dpu = optionalRef(value.dpu);
  if (dpu === null || typeof value.status !== 'string') {
    return null;
  }
  const dpuNode = optionalRef(value.dpuNode);
  // A row must identify at least one DPU-side object; otherwise two malformed
  // rows could share a key or inflate the reboot count.
  if (!dpu && !dpuNode) {
    return null;
  }
  const bmh = optionalRef(value.bmh);
  const agent = optionalRef(value.agent);
  const agentMachine = optionalRef(value.agentMachine);
  const machine = optionalRef(value.machine);
  if (
    dpuNode === null ||
    bmh === null ||
    agent === null ||
    agentMachine === null ||
    machine === null
  ) {
    return null;
  }
  return {
    dpu,
    dpuNode,
    serial: typeof value.serial === 'string' ? value.serial : undefined,
    bmh,
    host: typeof value.host === 'string' ? value.host : undefined,
    agent,
    agentMachine,
    machine,
    node: typeof value.node === 'string' ? value.node : undefined,
    cluster,
    status: value.status,
    mappingStatus:
      typeof value.mappingStatus === 'string' ? value.mappingStatus : undefined,
    rebootRequired:
      typeof value.rebootRequired === 'boolean'
        ? value.rebootRequired
        : undefined,
    reason: typeof value.reason === 'string' ? value.reason : undefined,
    since: typeof value.since === 'string' ? value.since : undefined,
  };
}
