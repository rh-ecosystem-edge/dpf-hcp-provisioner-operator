import { act, renderHook, waitFor } from '@testing-library/react';

import { HOSTS_API, useHostReboots } from './useHostReboots';

const fetchMock = jest.fn();

const liveCluster = {
  cluster: 'tenant',
  machineApiVersion: 'cluster.x-k8s.io/v1beta2',
  agentMachineApiVersion: 'capi-provider.agent-install.openshift.io/v1beta1',
  dpus: [
    {
      dpu: { namespace: 'dpf-operator-system', name: 'dpu-1' },
      bmh: { namespace: 'clusters-tenant', name: 'nvd-srv-23' },
      status: 'Ready',
      reason: 'Synced',
    },
  ],
};

function okResponse(clusters: unknown[], unattributed?: unknown[]) {
  return {
    ok: true,
    status: 200,
    statusText: 'OK',
    json: async () => ({
      observedAt: '2026-12-04T00:00:00Z',
      clusters,
      unattributed,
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

beforeEach(() => {
  fetchMock.mockReset();
  (global as { fetch: unknown }).fetch = fetchMock;
});

describe('useHostReboots', () => {
  it('returns empty arrays while loading', () => {
    fetchMock.mockReturnValue(new Promise(() => undefined));
    const { result } = renderHook(() => useHostReboots());
    expect(result.current.mapRows).toEqual([]);
    expect(result.current.unattributedRows).toEqual([]);
    expect(result.current.clusterNames).toEqual([]);
    expect(result.current.loaded).toBe(false);
  });

  it('reads the live map from the operator API', async () => {
    fetchMock.mockResolvedValue(okResponse([liveCluster]));
    const { result } = renderHook(() => useHostReboots());
    await waitFor(() => expect(result.current.mapRows).toHaveLength(1));

    expect(fetchMock).toHaveBeenCalledWith(HOSTS_API, expect.anything());
    expect(result.current.apiError).toBeNull();
    expect(result.current.mapRows[0].status).toBe('Ready');
    expect(result.current.mapRows[0].cluster).toBe('tenant');
    expect(result.current.maps[0].machineApiVersion).toBe(
      'cluster.x-k8s.io/v1beta2',
    );
    expect(result.current.observedAt).toBe('2026-12-04T00:00:00Z');
    expect(result.current.clusterNames).toEqual(['tenant']);
  });

  it('derives sorted cluster names from the response', async () => {
    fetchMock.mockResolvedValue(
      okResponse([
        { cluster: 'zeta', dpus: [] },
        { cluster: 'alpha', dpus: [] },
      ]),
    );
    const { result } = renderHook(() => useHostReboots());
    await waitFor(() => expect(result.current.loaded).toBe(true));
    expect(result.current.clusterNames).toEqual(['alpha', 'zeta']);
  });

  it('reports an unavailable API on the first load', async () => {
    fetchMock.mockResolvedValue(failedResponse());
    const { result } = renderHook(() => useHostReboots());
    await waitFor(() => expect(result.current.loaded).toBe(true));
    expect(result.current.apiError).toMatch(/503/);
    expect(result.current.mapRows).toEqual([]);
  });

  it('keeps the last good snapshot when a later poll fails', async () => {
    jest.useFakeTimers();
    try {
      fetchMock.mockResolvedValueOnce(okResponse([liveCluster]));
      const { result } = renderHook(() => useHostReboots());
      await act(async () => {
        await Promise.resolve();
        await Promise.resolve();
      });
      expect(result.current.mapRows).toHaveLength(1);

      fetchMock.mockResolvedValue(failedResponse());
      await act(async () => {
        jest.advanceTimersByTime(15000);
        await Promise.resolve();
        await Promise.resolve();
      });

      expect(result.current.apiError).toMatch(/503/);
      expect(result.current.mapRows).toHaveLength(1);
    } finally {
      jest.useRealTimers();
    }
  });

  it('reports an invalid API payload', async () => {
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

  it('reports a partially valid payload as a warning, not an outage', async () => {
    fetchMock.mockResolvedValue({
      ok: true,
      status: 200,
      statusText: 'OK',
      json: async () => ({
        observedAt: '2026-12-04T00:00:00Z',
        clusters: [{ cluster: 'tenant', dpus: [liveCluster.dpus[0], {}] }],
      }),
    });
    const { result } = renderHook(() => useHostReboots());
    await waitFor(() => expect(result.current.mapRows).toHaveLength(1));

    // The map is displayed, so this is not the "live mapping unavailable" state.
    expect(result.current.apiError).toBeNull();
    expect(result.current.mapWarning).toMatch(/malformed/i);
  });

  it('returns unattributed entries from the live API', async () => {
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
            status: 'Unresolved',
            reason: 'AgentMissing',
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
});
