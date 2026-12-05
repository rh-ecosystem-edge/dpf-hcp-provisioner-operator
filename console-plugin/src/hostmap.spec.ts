import { parseHostsResponse } from './hostmap';

const validEntry = {
  dpu: { namespace: 'dpf-operator-system', name: 'dpu-1' },
  dpuNode: { namespace: 'dpf-operator-system', name: 'dpu-node-worker-1' },
  serial: 'MT2536600EMJ',
  bmh: { namespace: 'clusters-tenant', name: 'nvd-srv-23' },
  agent: { namespace: 'clusters-tenant', name: 'agent-1' },
  machine: { namespace: 'clusters-tenant', name: 'machine-1' },
  node: 'worker-1',
  status: 'Ready',
  reason: 'Synced',
};

describe('parseHostsResponse', () => {
  it('rejects a non-object response', () => {
    expect(parseHostsResponse('nope').response).toBeNull();
  });

  it('parses clusters and stamps the cluster on each entry', () => {
    const result = parseHostsResponse({
      observedAt: '2026-12-04T00:00:00Z',
      clusters: [
        {
          cluster: 'tenant',
          machineApiVersion: 'cluster.x-k8s.io/v1beta2',
          agentMachineApiVersion:
            'capi-provider.agent-install.openshift.io/v1beta1',
          dpus: [validEntry],
        },
      ],
    });
    expect(result.error).toBeNull();
    expect(result.response?.observedAt).toBe('2026-12-04T00:00:00Z');
    expect(result.response?.clusters).toHaveLength(1);
    expect(result.response?.clusters[0].dpus[0].cluster).toBe('tenant');
    expect(result.response?.clusters[0].dpus[0].bmh?.name).toBe('nvd-srv-23');
    expect(result.response?.clusters[0].machineApiVersion).toBe(
      'cluster.x-k8s.io/v1beta2',
    );
  });

  it('drops malformed entries and keeps valid ones', () => {
    const result = parseHostsResponse({
      clusters: [{ cluster: 'tenant', dpus: [{}, null, validEntry] }],
    });
    expect(result.response?.clusters[0].dpus).toHaveLength(1);
    expect(result.error).toMatch(/malformed/i);
  });

  it('drops an entry whose optional ref is malformed', () => {
    const result = parseHostsResponse({
      clusters: [
        { cluster: 'tenant', dpus: [{ ...validEntry, bmh: 'not-a-ref' }] },
      ],
    });
    expect(result.response?.clusters[0].dpus).toEqual([]);
    expect(result.error).toMatch(/malformed/i);
  });

  it('parses unattributed entries without a tenant', () => {
    const result = parseHostsResponse({
      clusters: [],
      unattributed: [
        {
          ...validEntry,
          status: 'Unresolved',
          reason: 'AgentMissing',
          detail: 'referenced Agent missing',
          rebootRequired: true,
        },
      ],
    });
    expect(result.error).toBeNull();
    expect(result.response?.unattributed).toHaveLength(1);
    expect(result.response?.unattributed?.[0].cluster).toBe('');
    expect(result.response?.unattributed?.[0].reason).toBe('AgentMissing');
    expect(result.response?.unattributed?.[0].detail).toBe(
      'referenced Agent missing',
    );
    expect(result.response?.unattributed?.[0].rebootRequired).toBe(true);
  });

  it('keeps a live DPUNode reported before its DPU exists', () => {
    const { dpu: _dpu, serial: _serial, ...nodeOnly } = validEntry;
    const result = parseHostsResponse({
      clusters: [
        { cluster: 'tenant', dpus: [{ ...nodeOnly, rebootRequired: true }] },
      ],
    });
    expect(result.error).toBeNull();
    expect(result.response?.clusters[0].dpus).toHaveLength(1);
    expect(result.response?.clusters[0].dpus[0].dpu).toBeUndefined();
    expect(result.response?.clusters[0].dpus[0].dpuNode?.name).toBe(
      'dpu-node-worker-1',
    );
  });

  it('drops an entry with neither a DPU nor a DPUNode', () => {
    const { dpu: _dpu, dpuNode: _dpuNode, ...noIdentity } = validEntry;
    const result = parseHostsResponse({
      clusters: [{ cluster: 'tenant', dpus: [noIdentity] }],
    });
    expect(result.response?.clusters[0].dpus).toEqual([]);
    expect(result.error).toMatch(/malformed/i);
  });

  it('defaults a missing dpus array to empty', () => {
    const result = parseHostsResponse({ clusters: [{ cluster: 'tenant' }] });
    expect(result.response?.clusters[0].dpus).toEqual([]);
    expect(result.error).toBeNull();
  });
});
