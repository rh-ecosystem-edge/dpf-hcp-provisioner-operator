import { renderHook } from '@testing-library/react';

jest.mock('@openshift-console/dynamic-plugin-sdk', () => ({
  useK8sWatchResource: jest.fn(),
}));

import { useK8sWatchResource } from '@openshift-console/dynamic-plugin-sdk';
import { useHostReboots } from './useHostReboots';

const watch = useK8sWatchResource as jest.Mock;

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

describe('useHostReboots', () => {
  it('returns empty arrays while loading', () => {
    watch.mockReturnValue([undefined, false, null]);
    const { result } = renderHook(() => useHostReboots());
    expect(result.current.rows).toEqual([]);
    expect(result.current.invalidRows).toEqual([]);
    expect(result.current.parseErrors).toEqual([]);
    expect(result.current.clusterNames).toEqual([]);
    expect(result.current.loaded).toBe(false);
  });

  it('reads records and skips clusters without the annotation', () => {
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
    const { result } = renderHook(() => useHostReboots());
    expect(result.current.rows).toHaveLength(1);
    expect(result.current.rows[0]).toMatchObject({
      cluster: 'tenant',
      node: 'worker-1',
    });
    expect(result.current.parseErrors).toEqual([]);
    expect(result.current.clusterNames).toEqual(['plain', 'tenant']);
    expect(result.current.loaded).toBe(true);
  });

  it('reports a malformed annotation without dropping other clusters', () => {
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
    const { result } = renderHook(() => useHostReboots());
    expect(result.current.parseErrors).toHaveLength(1);
    expect(result.current.parseErrors[0].cluster).toBe('broken');
    expect(result.current.rows).toHaveLength(1);
    expect(result.current.rows[0].cluster).toBe('tenant');
  });

  it('surfaces a watch error', () => {
    const error = new Error('forbidden');
    watch.mockReturnValue([[], false, error]);
    const { result } = renderHook(() => useHostReboots());
    expect(result.current.error).toBe(error);
    expect(result.current.loaded).toBe(false);
  });

  it('reads the host map annotation', () => {
    const hostMap = JSON.stringify({
      version: 1,
      dpus: [
        {
          dpu: { namespace: 'dpf-operator-system', name: 'dpu-1' },
          status: 'Synced',
        },
      ],
    });
    watch.mockReturnValue([
      [
        {
          metadata: {
            name: 'tenant',
            annotations: { 'host.dpu.hcp.io/dpu-map': hostMap },
          },
        },
      ],
      true,
      null,
    ]);
    const { result } = renderHook(() => useHostReboots());
    expect(result.current.mapRows).toHaveLength(1);
    expect(result.current.mapRows[0].status).toBe('Synced');
    expect(result.current.mapRows[0].cluster).toBe('tenant');
  });

  it('keeps the record for a cluster whose operator publishes no map', () => {
    const hostMap = JSON.stringify({
      version: 1,
      dpus: [
        {
          dpu: { namespace: 'dpf-operator-system', name: 'dpu-1' },
          status: 'Synced',
        },
      ],
    });
    watch.mockReturnValue([
      [
        {
          metadata: {
            name: 'tenant',
            annotations: { 'host.dpu.hcp.io/dpu-map': hostMap },
          },
        },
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
    const { result } = renderHook(() => useHostReboots());
    expect(result.current.mapRows).toHaveLength(1);
    expect(result.current.rows).toHaveLength(1);
    expect(result.current.rows[0].cluster).toBe('legacy');
  });

  it('ignores a snapshot left by a recreated cluster and uses the record', () => {
    const hostMap = JSON.stringify({
      version: 1,
      clusterUID: 'uid-old',
      dpus: [
        {
          dpu: { namespace: 'dpf-operator-system', name: 'dpu-1' },
          status: 'Synced',
        },
      ],
    });
    watch.mockReturnValue([
      [
        {
          metadata: {
            name: 'tenant',
            uid: 'uid-new',
            annotations: {
              'host.dpu.hcp.io/dpu-map': hostMap,
              'host.dpu.hcp.io/reboot-required': validAnnotation,
            },
          },
        },
      ],
      true,
      null,
    ]);
    const { result } = renderHook(() => useHostReboots());
    expect(result.current.mapRows).toEqual([]);
    expect(result.current.rows).toHaveLength(1);
    expect(result.current.parseErrors[0].error).toMatch(/stale/i);
  });

  it('keeps valid hosts when an entry is malformed', () => {
    const annotation = JSON.stringify({
      version: 1,
      hosts: [{}, JSON.parse(validAnnotation).hosts[0]],
    });
    watch.mockReturnValue([
      [
        {
          metadata: {
            name: 'tenant',
            annotations: { 'host.dpu.hcp.io/reboot-required': annotation },
          },
        },
      ],
      true,
      null,
    ]);
    const { result } = renderHook(() => useHostReboots());
    expect(result.current.rows).toHaveLength(1);
    expect(result.current.rows[0].node).toBe('worker-1');
    expect(result.current.parseErrors[0].cluster).toBe('tenant');
  });
});
