import {
  RECORD_VERSION,
  type ClusterRecord,
  type Entry,
  type HostRow,
  type InvalidRow,
  type Record,
  type SourceRef,
} from './types';

export function parseRecord(
  raw: string | undefined,
): { record: Record | null; error: string | null } {
  if (!raw) {
    return { record: null, error: null };
  }

  let value: unknown;
  try {
    value = JSON.parse(raw);
  } catch (err) {
    return {
      record: null,
      error: `invalid reboot record: ${(err as Error).message}`,
    };
  }

  if (typeof value !== 'object' || value === null || Array.isArray(value)) {
    return { record: null, error: 'invalid reboot record: not an object' };
  }

  const candidate = value as {
    version?: unknown;
    clusterUID?: unknown;
    hosts?: unknown;
    invalidSources?: unknown;
  };
  if (candidate.version !== RECORD_VERSION) {
    return {
      record: null,
      error: `unsupported reboot record version ${String(candidate.version)}`,
    };
  }

  const rawHosts = Array.isArray(candidate.hosts)
    ? (candidate.hosts as unknown[])
    : [];
  const hosts = rawHosts
    .map(parseEntry)
    .filter((entry): entry is Entry => entry !== null);

  const rawInvalid = Array.isArray(candidate.invalidSources)
    ? (candidate.invalidSources as unknown[])
    : [];
  const invalidSources = rawInvalid
    .map(parseSourceRef)
    .filter((ref): ref is SourceRef => ref !== null);

  const dropped = rawHosts.length - hosts.length + (rawInvalid.length - invalidSources.length);

  return {
    record: {
      version: RECORD_VERSION,
      clusterUID:
        typeof candidate.clusterUID === 'string'
          ? candidate.clusterUID
          : undefined,
      hosts,
      invalidSources,
    },
    error: dropped > 0 ? `invalid reboot record: dropped ${dropped} malformed entries` : null,
  };
}

function isObject(value: unknown): value is { [key: string]: unknown } {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

function asString(value: unknown): string {
  return typeof value === 'string' ? value : '';
}

function parseSourceRef(value: unknown): SourceRef | null {
  if (!isObject(value)) {
    return null;
  }
  const namespace = asString(value.namespace);
  const name = asString(value.name);
  if (!namespace || !name) {
    return null;
  }
  const ref: SourceRef = { namespace, name };
  if (typeof value.uid === 'string') {
    ref.uid = value.uid;
  }
  return ref;
}

function parseEntry(value: unknown): Entry | null {
  if (!isObject(value)) {
    return null;
  }
  const bmh = parseSourceRef(value.bmh);
  const agent = parseSourceRef(value.agent);
  if (!bmh || !agent) {
    return null;
  }
  return {
    bmh,
    node: asString(value.node),
    agent,
    dpuNodes: Array.isArray(value.dpuNodes)
      ? (value.dpuNodes as unknown[])
          .map(parseSourceRef)
          .filter((ref): ref is SourceRef => ref !== null)
      : [],
    dpuDevices: Array.isArray(value.dpuDevices)
      ? (value.dpuDevices as unknown[]).filter(
          (device): device is string => typeof device === 'string',
        )
      : [],
    method: typeof value.method === 'string' ? value.method : undefined,
    since: asString(value.since),
  };
}

export function toHostRows(input: ClusterRecord[]): HostRow[] {
  return input.flatMap(({ cluster, record }) =>
    record.hosts.map((host) => ({ ...host, cluster })),
  );
}

export function toInvalidRows(input: ClusterRecord[]): InvalidRow[] {
  return input.flatMap(({ cluster, record }) =>
    record.invalidSources.map((source) => ({ ...source, cluster })),
  );
}
