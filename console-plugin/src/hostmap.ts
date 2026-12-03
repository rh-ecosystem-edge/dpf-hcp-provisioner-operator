import type { SourceRef } from './types';

export const HOST_MAP_ANNOTATION = 'host.dpu.hcp.io/dpu-map';
export const HOST_MAP_VERSION = 1;

export const STATUS = {
  synced: 'Synced',
  rebootRequired: 'RebootRequired',
  unmapped: 'Unmapped',
  ambiguous: 'Ambiguous',
  agentMissing: 'AgentMissing',
  invalid: 'Invalid',
  nodeJoining: 'NodeJoining',
  orphan: 'Orphan',
} as const;

export type HostMapEntry = {
  dpu: SourceRef;
  dpuNode?: SourceRef;
  serial?: string;
  bmh?: SourceRef;
  agent?: SourceRef;
  agentMachine?: SourceRef;
  machine?: SourceRef;
  node?: string;
  cluster: string;
  status: string;
  reason?: string;
  since?: string | null;
};

export type HostMap = {
  version: number;
  clusterUID?: string;
  machineApiVersion?: string;
  agentMachineApiVersion?: string;
  truncated?: boolean;
  dpus: HostMapEntry[];
  cluster: string;
};

export function parseHostMap(
  raw: string | undefined,
  cluster: string,
): { map: HostMap | null; error: string | null } {
  if (!raw) {
    return { map: null, error: null };
  }

  let value: unknown;
  try {
    value = JSON.parse(raw);
  } catch (err) {
    return { map: null, error: `invalid host map: ${(err as Error).message}` };
  }
  if (!isObject(value)) {
    return { map: null, error: 'invalid host map: not an object' };
  }
  if (value.version !== HOST_MAP_VERSION) {
    return {
      map: null,
      error: `unsupported host map version ${String(value.version)}`,
    };
  }

  const rawEntries = Array.isArray(value.dpus) ? (value.dpus as unknown[]) : [];
  const dpus = rawEntries
    .map((entry) => parseEntry(entry, cluster))
    .filter((entry): entry is HostMapEntry => entry !== null);
  const dropped = rawEntries.length - dpus.length;

  return {
    map: {
      version: HOST_MAP_VERSION,
      clusterUID:
        typeof value.clusterUID === 'string' ? value.clusterUID : undefined,
      machineApiVersion:
        typeof value.machineApiVersion === 'string'
          ? value.machineApiVersion
          : undefined,
      agentMachineApiVersion:
        typeof value.agentMachineApiVersion === 'string'
          ? value.agentMachineApiVersion
          : undefined,
      truncated: value.truncated === true,
      cluster,
      dpus,
    },
    error:
      dropped > 0
        ? `invalid host map: dropped ${dropped} malformed entries`
        : null,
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
  const dpu = parseRef(value.dpu);
  if (!dpu || typeof value.status !== 'string') {
    return null;
  }
  const dpuNode = optionalRef(value.dpuNode);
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
    agent,
    agentMachine,
    machine,
    node: typeof value.node === 'string' ? value.node : undefined,
    cluster,
    status: value.status,
    reason: typeof value.reason === 'string' ? value.reason : undefined,
    since: typeof value.since === 'string' ? value.since : undefined,
  };
}
