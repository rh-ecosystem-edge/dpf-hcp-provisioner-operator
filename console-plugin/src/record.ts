import {
  RECORD_VERSION,
  type ClusterRecord,
  type HostRow,
  type InvalidRow,
  type Record,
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

  const candidate = value as Partial<Record>;
  if (candidate.version !== RECORD_VERSION) {
    return {
      record: null,
      error: `unsupported reboot record version ${String(candidate.version)}`,
    };
  }

  return {
    record: {
      version: RECORD_VERSION,
      clusterUID: candidate.clusterUID,
      hosts: Array.isArray(candidate.hosts) ? candidate.hosts : [],
      invalidSources: Array.isArray(candidate.invalidSources)
        ? candidate.invalidSources
        : [],
    },
    error: null,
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
