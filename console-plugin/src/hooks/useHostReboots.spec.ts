import { renderHook, waitFor } from '@testing-library/react';

jest.mock('@openshift-console/dynamic-plugin-sdk', () => ({
  useK8sWatchResource: jest.fn(),
}));

import { useK8sWatchResource } from '@openshift-console/dynamic-plugin-sdk';
import { HOSTS_API, useHostReboots } from './useHostReboots';

const watch = useK8sWatchResource as jest.Mock;
const fetchMock = jest.fn();

const validAnnotation = JSON.stringify({
  version: 1,
  hosts: [
    {
      bmh: { namespace: 'clusters-tenant', name: 'nvd-srv-23' },
      node: 'worker-1',
      agent: { namespace: 'clusters-tenant', name: 'agent-1' },
      dpuNodes: [{ namespace: 'dpf-operator-system', name: 'dpu-node-worker-1' }],
      dpuDevices: ['dpu-1'],
      method: 'external',
      since: '2026-12-03T10:00:00Z',
    },
  ],
  invalidSources: [],
});

function okResponse(clusters: unknown[]) {
  return {
    ok: true,
    status: 200,
    statusText: 'OK',
    json: async () => ({
      observedAt: '2026-12-04T00:00:00Z',
      clusters,
    }),
  };
}

function failedResponse() {
  return {
    ok: false,
    status: 503,
    statusText: 'Service Unavailable',
    json: async () => ({}),
  };
}

const liveCluster = {
  cluster: 'tenant',
  machineApiVersion: 'cluster.x-k8s.io/v1beta2',
  agentMachineApiVersion: 'capi-provider.agent-install.openshift.io/v1beta1',
  dpus: [
    {
      dpu: { namespace: 'dpf-operator-system', name: 'dpu-1' },
      bmh: { namespace: 'clusters-tenant', name: 'nvd-srv-23' },
      status: 'Synced',
    },
  ],
};

beforeEach(() => {
  fetchMock.mockReset();
  (global as { fetch: unknown }).fetch = fetchMock;
});

describe('useHostReboots', () => {
  it('returns empty arrays while loading', () => {
    watch.mockReturnValue([undefined, false, null]);
    fetchMock.mockReturnValue(new Promise(() => undefined));
    const { result } = renderHook(() => useHostReboots());
    expect(result.current.rows).toEqual([]);
    expect(result.current.mapRows).toEqual([]);
    expect(result.current.invalidRows).toEqual([]);
    expect(result.current.parseErrors).toEqual([]);
    expect(result.current.clusterNames).toEqual([]);
    expect(result.current.loaded).toBe(false);
  });

  it('falls back to reboot records when the live API fails', async () => {
    watch.mockReturnValue([
      [
        {
          metadata: {
            name: 'tenant',
            annotations: { 'host.dpu.hcp.io/reboot-required': validAnnotation },
          },
        },
        { metadata: { name: 'plain' } },
      ],
      true,
      null,
    ]);
    fetchMock.mockResolvedValue(failedResponse());
    const { result } = renderHook(() => useHostReboots());
    await waitFor(() => expect(result.current.loaded).toBe(true));

    expect(fetchMock).toHaveBeenCalledWith(HOSTS_API, expect.anything());
    expect(result.current.apiError).toMatch(/503/);
    expect(result.current.rows).toHaveLength(1);
    expect(result.current.rows[0]).toMatchObject({
      cluster: 'tenant',
      node: 'worker-1',
    });
    expect(result.current.clusterNames).toEqual(['plain', 'tenant']);
  });

  it('reports a malformed record without dropping other clusters', async () => {
    watch.mockReturnValue([
      [
        {
          metadata: {
            name: 'broken',
            annotations: { 'host.dpu.hcp.io/reboot-required': 'not json' },
          },
        },
        {
          metadata: {
            name: 'tenant',
            annotations: { 'host.dpu.hcp.io/reboot-required': validAnnotation },
          },
        },
      ],
      true,
      null,
    ]);
    fetchMock.mockResolvedValue(failedResponse());
    const { result } = renderHook(() => useHostReboots());
    await waitFor(() => expect(result.current.loaded).toBe(true));

    expect(result.current.parseErrors).toHaveLength(1);
    expect(result.current.parseErrors[0].cluster).toBe('broken');
    expect(result.current.rows).toHaveLength(1);
    expect(result.current.rows[0].cluster).toBe('tenant');
  });

  it('surfaces a watch error', () => {
    const error = new Error('forbidden');
    watch.mockReturnValue([[], false, error]);
    fetchMock.mockReturnValue(new Promise(() => undefined));
    const { result } = renderHook(() => useHostReboots());
    expect(result.current.error).toBe(error);
    expect(result.current.loaded).toBe(false);
  });

  it('reads the live host map from the operator API', async () => {
    watch.mockReturnValue([
      [
        {
          metadata: {
            name: 'tenant',
            annotations: { 'host.dpu.hcp.io/reboot-required': validAnnotation },
          },
        },
      ],
      true,
      null,
    ]);
    fetchMock.mockResolvedValue(okResponse([liveCluster]));
    const { result } = renderHook(() => useHostReboots());
    await waitFor(() => expect(result.current.mapRows).toHaveLength(1));

    expect(result.current.apiError).toBeNull();
    expect(result.current.mapRows[0].status).toBe('Synced');
    expect(result.current.mapRows[0].cluster).toBe('tenant');
    expect(result.current.maps[0].machineApiVersion).toBe(
      'cluster.x-k8s.io/v1beta2',
    );
    expect(result.current.observedAt).toBe('2026-12-04T00:00:00Z');
    // A cluster covered by the live map does not duplicate its record rows.
    expect(result.current.rows).toEqual([]);
  });

  it('keeps the record for a cluster the live map does not cover', async () => {
    watch.mockReturnValue([
      [
        { metadata: { name: 'tenant' } },
        {
          metadata: {
            name: 'legacy',
            annotations: { 'host.dpu.hcp.io/reboot-required': validAnnotation },
          },
        },
      ],
      true,
      null,
    ]);
    fetchMock.mockResolvedValue(okResponse([liveCluster]));
    const { result } = renderHook(() => useHostReboots());
    await waitFor(() => expect(result.current.mapRows).toHaveLength(1));

    expect(result.current.rows).toHaveLength(1);
    expect(result.current.rows[0].cluster).toBe('legacy');
  });

  it('returns unattributed entries from the live API', async () => {
    watch.mockReturnValue([[{ metadata: { name: 'tenant' } }], true, null]);
    fetchMock.mockResolvedValue({
      ok: true,
      status: 200,
      statusText: 'OK',
      json: async () => ({
        observedAt: '2026-12-04T00:00:00Z',
        clusters: [{ cluster: 'tenant', dpus: [] }],
        unattributed: [
          {
            dpu: { namespace: 'dpf-operator-system', name: 'dpu-9' },
            host: 'nvd-srv-99',
            status: 'AgentMissing',
            mappingStatus: 'AgentMissing',
            rebootRequired: true,
          },
        ],
      }),
    });
    const { result } = renderHook(() => useHostReboots());
    await waitFor(() => expect(result.current.unattributedRows).toHaveLength(1));
    expect(result.current.unattributedRows[0].host).toBe('nvd-srv-99');
    expect(result.current.unattributedRows[0].rebootRequired).toBe(true);
  });

  it('reports an invalid API payload', async () => {
    watch.mockReturnValue([[{ metadata: { name: 'tenant' } }], true, null]);
    fetchMock.mockResolvedValue({
      ok: true,
      status: 200,
      statusText: 'OK',
      json: async () => ({ nope: true }),
    });
    const { result } = renderHook(() => useHostReboots());
    await waitFor(() => expect(result.current.loaded).toBe(true));
    expect(result.current.apiError).toBeTruthy();
    expect(result.current.mapRows).toEqual([]);
  });
});
