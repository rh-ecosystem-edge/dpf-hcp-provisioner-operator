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
    expect(parseHostMap(undefined, 'tenant')).toEqual({
      map: null,
      error: null,
    });
  });

  it('reports invalid JSON', () => {
    expect(parseHostMap('nope', 'tenant').error).toMatch(/invalid/i);
  });

  it('reports an unsupported version', () => {
    expect(
      parseHostMap('{"version":99,"dpus":[]}', 'tenant').error,
    ).toMatch(/version/i);
  });

  it('parses entries and stamps the cluster from the annotation owner', () => {
    const entry = { ...validEntry };
    delete (entry as { cluster?: string }).cluster;
    const result = parseHostMap(
      JSON.stringify({ version: 1, dpus: [entry] }),
      'tenant',
    );
    expect(result.error).toBeNull();
    expect(result.map?.dpus).toHaveLength(1);
    expect(result.map?.dpus[0].bmh?.name).toBe('nvd-srv-23');
    expect(result.map?.dpus[0].cluster).toBe('tenant');
    expect(result.map?.cluster).toBe('tenant');
  });

  it('reads truncation and the served API versions', () => {
    const result = parseHostMap(
      JSON.stringify({
        version: 1,
        truncated: true,
        machineApiVersion: 'cluster.x-k8s.io/v1beta1',
        agentMachineApiVersion:
          'infrastructure.cluster.x-k8s.io/v1beta1',
        dpus: [validEntry],
      }),
      'tenant',
    );
    expect(result.map?.truncated).toBe(true);
    expect(result.map?.machineApiVersion).toBe('cluster.x-k8s.io/v1beta1');
    expect(result.map?.agentMachineApiVersion).toBe(
      'infrastructure.cluster.x-k8s.io/v1beta1',
    );
  });

  it('drops malformed entries and keeps valid ones', () => {
    const result = parseHostMap(
      JSON.stringify({ version: 1, dpus: [{}, null, validEntry] }),
      'tenant',
    );
    expect(result.map?.dpus).toHaveLength(1);
    expect(result.map?.dpus[0].dpu.name).toBe('dpu-1');
    expect(result.error).toMatch(/malformed/i);
  });

  it('drops an entry whose optional ref is malformed', () => {
    const result = parseHostMap(
      JSON.stringify({
        version: 1,
        dpus: [{ ...validEntry, bmh: 'not-a-ref' }],
      }),
      'tenant',
    );
    expect(result.map?.dpus).toEqual([]);
    expect(result.error).toMatch(/malformed/i);
  });

  it('defaults missing dpus to empty', () => {
    const result = parseHostMap(JSON.stringify({ version: 1 }), 'tenant');
    expect(result.map?.dpus).toEqual([]);
    expect(result.error).toBeNull();
  });
});
