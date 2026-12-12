import { bucketOf, rowFallbackID, rowFromMapping } from './hostmap';
import type { DPUHostMapping, MappingCondition } from './hostmap';

describe('rowFallbackID', () => {
  it('prefers the DPU', () => {
    expect(
      rowFallbackID({
        dpu: { namespace: 'dpf', name: 'dpu-1' },
        dpuNode: { namespace: 'dpf', name: 'node-1' },
        cluster: '',
        bucket: 'Mapped',
      }),
    ).toBe('dpu:dpf/dpu-1');
  });

  it('falls back to the DPUNode', () => {
    expect(
      rowFallbackID({
        dpuNode: { namespace: 'dpf', name: 'node-1' },
        cluster: '',
        bucket: 'Unresolved',
      }),
    ).toBe('dpuNode:dpf/node-1');
  });

  it('returns empty when the row has no identity', () => {
    expect(rowFallbackID({ cluster: '', bucket: 'Mapped' })).toBe('');
  });
});

const synced: DPUHostMapping = {
  metadata: { namespace: 'dpf-operator-system', name: 'dpu-1' },
  spec: { dpuName: 'dpu-1', dpuNodeName: 'dpu-node-worker-1' },
  status: {
    cluster: 'tenant',
    serial: 'MT2536600EMJ',
    host: 'nvd-srv-23',
    node: 'worker-1',
    bareMetalHostRef: {
      apiVersion: 'metal3.io/v1alpha1',
      kind: 'BareMetalHost',
      namespace: 'clusters-tenant',
      name: 'nvd-srv-23',
    },
    agentMachineRef: {
      apiVersion: 'capi-provider.agent-install.openshift.io/v1beta1',
      kind: 'AgentMachine',
      namespace: 'clusters-tenant',
      name: 'machine-1',
    },
    machineRef: {
      apiVersion: 'cluster.x-k8s.io/v1beta1',
      kind: 'Machine',
      namespace: 'clusters-tenant',
      name: 'machine-1',
    },
    holdRef: {
      apiVersion: 'provisioning.dpu.nvidia.com/v1alpha1',
      kind: 'DPUNodeMaintenance',
      namespace: 'dpf-operator-system',
      name: 'dpu-node-worker-1-hold',
    },
    conditions: [
      { type: 'Mapped', status: 'True', reason: 'Synced', message: 'host nvd-srv-23 is node worker-1' },
      {
        type: 'RebootRequired',
        status: 'True',
        reason: 'ExternalRebootRequested',
        lastTransitionTime: '2026-12-02T10:00:00Z',
      },
      {
        type: 'DrainRequired',
        status: 'True',
        reason: 'NodeEffectHold',
        message: 'drain node worker-1',
        lastTransitionTime: '2026-12-09T09:00:00Z',
      },
      {
        type: 'ReprovisionPending',
        status: 'True',
        reason: 'OutdatedBFB',
        message: 'DPU template has changed',
      },
    ],
  },
};

describe('rowFromMapping', () => {
  it('reads the source from the spec and the namespace', () => {
    const row = rowFromMapping(synced);
    expect(row?.dpu).toEqual({ namespace: 'dpf-operator-system', name: 'dpu-1' });
    expect(row?.dpuNode).toEqual({ namespace: 'dpf-operator-system', name: 'dpu-node-worker-1' });
  });

  it('reads the hold object', () => {
    const row = rowFromMapping(synced);
    expect(row?.hold).toMatchObject({
      namespace: 'dpf-operator-system',
      name: 'dpu-node-worker-1-hold',
    });
  });

  it('reads the drain and reprovision signals', () => {
    const row = rowFromMapping(synced);
    expect(row).toMatchObject({
      drainRequired: true,
      drainReason: 'NodeEffectHold',
      drainDetail: 'drain node worker-1',
      reprovisionPending: true,
      reprovisionDetail: 'DPU template has changed',
    });
  });

  it('reads the resolution and the typed references', () => {
    const row = rowFromMapping(synced);
    expect(row).toMatchObject({
      cluster: 'tenant',
      host: 'nvd-srv-23',
      node: 'worker-1',
      bmh: { namespace: 'clusters-tenant', name: 'nvd-srv-23' },
      machine: {
        apiVersion: 'cluster.x-k8s.io/v1beta1',
        kind: 'Machine',
        namespace: 'clusters-tenant',
        name: 'machine-1',
      },
    });
  });

  it('takes the bucket, reason and detail from Mapped and the reboot from RebootRequired', () => {
    expect(rowFromMapping(synced)).toMatchObject({
      bucket: 'Mapped',
      reason: 'Synced',
      detail: 'host nvd-srv-23 is node worker-1',
      rebootRequired: true,
    });
  });

  it('reports no reboot while DPF asks for none', () => {
    const idle: DPUHostMapping = {
      ...synced,
      status: {
        ...synced.status,
        conditions: [
          { type: 'Mapped', status: 'True', reason: 'Synced' },
          {
            type: 'RebootRequired',
            status: 'False',
            reason: 'NoRebootRequested',
            lastTransitionTime: '2026-12-03T10:00:00Z',
          },
        ],
      },
    };
    expect(rowFromMapping(idle)).toMatchObject({ rebootRequired: false });
  });

  it('builds a DPUNode-only row', () => {
    const row = rowFromMapping({
      metadata: { namespace: 'dpf-operator-system', name: 'node-dpu-node-worker-1' },
      spec: { dpuNodeName: 'dpu-node-worker-1' },
    });
    expect(row?.dpu).toBeUndefined();
    expect(row?.dpuNode?.name).toBe('dpu-node-worker-1');
    expect(row?.cluster).toBe('');
  });

  it('drops an object with no source or no namespace', () => {
    expect(rowFromMapping({ metadata: { namespace: 'dpf' }, spec: {} })).toBeNull();
    expect(rowFromMapping({ spec: { dpuName: 'dpu-1' } })).toBeNull();
  });
});

describe('bucketOf', () => {
  const mapped = (status: MappingCondition['status'], reason: string): MappingCondition => ({
    type: 'Mapped',
    status,
    reason,
  });

  it.each([
    [mapped('True', 'Synced'), 'Mapped'],
    [mapped('Unknown', 'NodeJoining'), 'Joining'],
    [mapped('False', 'Ambiguous'), 'Conflict'],
    [mapped('False', 'AgentMissing'), 'Unresolved'],
    [undefined, 'Joining'],
  ])('maps %p to %s', (condition, bucket) => {
    expect(bucketOf(condition)).toBe(bucket);
  });
});
