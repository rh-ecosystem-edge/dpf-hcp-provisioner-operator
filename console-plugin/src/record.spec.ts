import { parseRecord, toHostRows, toInvalidRows } from './record';

const validEntry = {
  bmh: { namespace: 'clusters-tenant', name: 'nvd-srv-23', uid: 'bmh-uid' },
  node: 'worker-1',
  agent: { namespace: 'clusters-tenant', name: 'agent-1', uid: 'agent-uid' },
  dpuNodes: [{ namespace: 'dpf-operator-system', name: 'dpu-node-worker-1' }],
  dpuDevices: ['dpu-1'],
  method: 'external',
  since: '2026-12-03T10:00:00Z',
};

describe('parseRecord', () => {
  it('returns no record and no error when the annotation is absent', () => {
    expect(parseRecord(undefined)).toEqual({ record: null, error: null });
  });

  it('reports invalid JSON', () => {
    const result = parseRecord('not json');
    expect(result.record).toBeNull();
    expect(result.error).toMatch(/invalid/i);
  });

  it('reports an unsupported version', () => {
    const result = parseRecord('{"version":99,"hosts":[]}');
    expect(result.record).toBeNull();
    expect(result.error).toMatch(/version/i);
  });

  it('parses a version 1 record and defaults missing arrays', () => {
    const result = parseRecord(
      JSON.stringify({ version: 1, hosts: [validEntry] }),
    );
    expect(result.error).toBeNull();
    expect(result.record?.version).toBe(1);
    expect(result.record?.hosts[0].bmh.name).toBe('nvd-srv-23');
    expect(result.record?.invalidSources).toEqual([]);
  });

  it('drops malformed entries and reports them', () => {
    const result = parseRecord(
      JSON.stringify({
        version: 1,
        hosts: [{}, null, validEntry],
        invalidSources: [null, { namespace: 'ns', name: 'dpu-ok' }],
      }),
    );
    expect(result.record?.hosts).toHaveLength(1);
    expect(result.record?.hosts[0].bmh.name).toBe('nvd-srv-23');
    expect(result.record?.invalidSources).toEqual([
      { namespace: 'ns', name: 'dpu-ok' },
    ]);
    expect(result.error).toMatch(/malformed/i);
  });

  it('defaults null DPU arrays to empty', () => {
    const result = parseRecord(
      JSON.stringify({
        version: 1,
        hosts: [{ ...validEntry, dpuNodes: null, dpuDevices: null }],
      }),
    );
    expect(result.record?.hosts[0].dpuNodes).toEqual([]);
    expect(result.record?.hosts[0].dpuDevices).toEqual([]);
  });
});

describe('row flattening', () => {
  const record = {
    version: 1,
    hosts: [validEntry],
    invalidSources: [{ namespace: 'dpf-operator-system', name: 'dpu-node-2' }],
  };

  it('attaches the cluster to host rows', () => {
    const rows = toHostRows([{ cluster: 'tenant', record }]);
    expect(rows).toHaveLength(1);
    expect(rows[0]).toMatchObject({
      cluster: 'tenant',
      node: 'worker-1',
      method: 'external',
      since: '2026-12-03T10:00:00Z',
    });
  });

  it('attaches the cluster to invalid source rows', () => {
    const rows = toInvalidRows([{ cluster: 'tenant', record }]);
    expect(rows).toEqual([
      { namespace: 'dpf-operator-system', name: 'dpu-node-2', cluster: 'tenant' },
    ]);
  });
});
