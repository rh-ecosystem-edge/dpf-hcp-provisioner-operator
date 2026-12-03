import { HOST_MAP_ANNOTATION, parseHostMap } from './hostmap';

const validEntry = {
  dpu: { namespace: 'dpf-operator-system', name: 'dpu-1' },
  dpuNode: { namespace: 'dpf-operator-system', name: 'dpu-node-worker-1' },
  serial: 'MT2536600EMJ',
  bmh: { namespace: 'clusters-tenant', name: 'nvd-srv-23' },
  agent: { namespace: 'clusters-tenant', name: 'agent-1' },
  machine: { namespace: 'clusters-tenant', name: 'machine-1' },
  node: 'worker-1',
  cluster: 'tenant',
  status: 'Synced',
};

describe('HOST_MAP_ANNOTATION', () => {
  it('matches the operator contract', () => {
    expect(HOST_MAP_ANNOTATION).toBe('host.dpu.hcp.io/dpu-map');
  });
});

describe('parseHostMap', () => {
  it('returns no map when the annotation is absent', () => {
    expect(parseHostMap(undefined)).toEqual({ map: null, error: null });
  });

  it('reports invalid JSON', () => {
    expect(parseHostMap('nope').error).toMatch(/invalid/i);
  });

  it('reports an unsupported version', () => {
    expect(parseHostMap('{"version":99,"dpus":[]}').error).toMatch(/version/i);
  });

  it('parses entries and defaults a missing array', () => {
    const result = parseHostMap(JSON.stringify({ version: 1, dpus: [validEntry] }));
    expect(result.error).toBeNull();
    expect(result.map?.dpus).toHaveLength(1);
    expect(result.map?.dpus[0].bmh?.name).toBe('nvd-srv-23');
  });

  it('drops malformed entries and keeps valid ones', () => {
    const result = parseHostMap(
      JSON.stringify({ version: 1, dpus: [{}, null, validEntry] }),
    );
    expect(result.map?.dpus).toHaveLength(1);
    expect(result.map?.dpus[0].dpu.name).toBe('dpu-1');
    expect(result.error).toMatch(/malformed/i);
  });

  it('defaults missing dpus to empty', () => {
    const result = parseHostMap(JSON.stringify({ version: 1 }));
    expect(result.map?.dpus).toEqual([]);
    expect(result.error).toBeNull();
  });
});
