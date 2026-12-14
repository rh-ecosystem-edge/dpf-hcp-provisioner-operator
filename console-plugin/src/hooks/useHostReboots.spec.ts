import { renderHook } from '@testing-library/react';

jest.mock('@openshift-console/dynamic-plugin-sdk', () => ({
  useK8sWatchResource: jest.fn(),
}));

import { useK8sWatchResource } from '@openshift-console/dynamic-plugin-sdk';
import { DPU_HOST_MAPPING_GVK, useHostReboots } from './useHostReboots';

const watch = useK8sWatchResource as jest.Mock;

function mapping(deviceName: string, cluster?: string) {
  return {
    metadata: { namespace: 'dpf-operator-system', name: deviceName },
    spec: { dpuDeviceName: deviceName },
    status: {
      cluster,
      dpuName: `dpu-node-worker-1-${deviceName}`,
      dpuNodeName: 'dpu-node-worker-1',
      host: 'nvd-srv-23',
      bareMetalHostRef: {
        apiVersion: 'metal3.io/v1alpha1',
        kind: 'BareMetalHost',
        namespace: 'clusters-tenant',
        name: 'nvd-srv-23',
      },
      conditions: [
        { type: 'Mapped', status: 'True', reason: 'Synced' },
        { type: 'RebootRequired', status: 'False', reason: 'NoRebootRequested' },
      ],
    },
  };
}

describe('useHostReboots', () => {
  it('watches the DPUHostMapping list', () => {
    watch.mockReturnValue([[], true, null]);
    renderHook(() => useHostReboots());
    expect(watch).toHaveBeenCalledWith(
      expect.objectContaining({
        groupVersionKind: DPU_HOST_MAPPING_GVK,
        isList: true,
      }),
    );
  });

  it('splits rows and sorts cluster names', () => {
    watch.mockReturnValue([
      [
        mapping('mt1', 'zeta'),
        mapping('mt2', 'alpha'),
        mapping('mt9', ''),
      ],
      true,
      null,
    ]);
    const { result } = renderHook(() => useHostReboots());

    expect(result.current.mapRows).toHaveLength(2);
    expect(result.current.unattributedRows).toHaveLength(1);
    expect(result.current.clusterNames).toEqual(['alpha', 'zeta']);
    expect(result.current.loaded).toBe(true);
    expect(result.current.error).toBeNull();
  });

  it('treats a missing cluster key as unattributed', () => {
    watch.mockReturnValue([[mapping('mt9')], true, null]);
    const { result } = renderHook(() => useHostReboots());
    expect(result.current.unattributedRows).toHaveLength(1);
    expect(result.current.mapRows).toHaveLength(0);
    expect(result.current.clusterNames).toEqual([]);
  });

  it('drops objects that name no card or DPUNode', () => {
    watch.mockReturnValue([[mapping('mt1', 'tenant'), {}], true, null]);
    const { result } = renderHook(() => useHostReboots());
    expect(result.current.mapRows).toHaveLength(1);
    expect(result.current.unattributedRows).toHaveLength(0);
  });

  it('keeps an object whose status is not written yet as pending', () => {
    const fresh = { ...mapping('mt3'), status: undefined };
    watch.mockReturnValue([[fresh], true, null]);
    const { result } = renderHook(() => useHostReboots());
    expect(result.current.unattributedRows).toHaveLength(1);
    expect(result.current.unattributedRows[0].bucket).toBe('Joining');
  });

  it('returns empty arrays while loading', () => {
    watch.mockReturnValue([undefined, false, null]);
    const { result } = renderHook(() => useHostReboots());
    expect(result.current.mapRows).toEqual([]);
    expect(result.current.unattributedRows).toEqual([]);
    expect(result.current.clusterNames).toEqual([]);
    expect(result.current.loaded).toBe(false);
  });

  it('surfaces a watch error', () => {
    const error = new Error('dpuhostmappings.provisioning.dpu.hcp.io is forbidden');
    watch.mockReturnValue([[], true, error]);
    const { result } = renderHook(() => useHostReboots());
    expect(result.current.error).toBe(error);
  });
});
