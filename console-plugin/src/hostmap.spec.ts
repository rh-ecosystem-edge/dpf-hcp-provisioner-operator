import {
  bucketOf,
  hostGroups,
  isReleasable,
  isHoldUnsafe,
  rowFallbackID,
  rowFromMapping,
  rowState,
  STATE,
} from './hostmap';
import type { DPUHostMapping, HostMapEntry, MappingCondition } from './hostmap';

describe('rowFallbackID', () => {
  it('prefers the device', () => {
    expect(
      rowFallbackID({
        dpuDevice: { namespace: 'dpf', name: 'mt1' },
        dpu: { namespace: 'dpf', name: 'dpu-1' },
        dpuNode: { namespace: 'dpf', name: 'node-1' },
        cluster: '',
        bucket: 'Mapped',
      }),
    ).toBe('dpuDevice:dpf/mt1');
  });

  it('falls back to the DPU installation', () => {
    expect(
      rowFallbackID({
        dpu: { namespace: 'dpf', name: 'dpu-1' },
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

// The published example from enhancement #407: a card that needs an update.
const card: DPUHostMapping = {
  metadata: { namespace: 'dpf-operator-system', name: 'mt25066004c7' },
  spec: { dpuDeviceName: 'mt25066004c7' },
  status: {
    serial: 'MT25066004C7',
    dpuMode: 'dpu',
    dpuNodeName: 'dpu-node-7',
    dpuName: 'dpu-node-7-mt25066004c7',
    host: 'server-1',
    cluster: 'tenant-a',
    tenantNodeName: 'worker-3',
    bareMetalHostRef: {
      apiVersion: 'metal3.io/v1alpha1',
      kind: 'BareMetalHost',
      namespace: 'clusters-tenant-a',
      name: 'server-1',
    },
    conditions: [
      {
        type: 'Mapped',
        status: 'True',
        reason: 'Synced',
        message: 'host server-1 is node worker-3 in cluster tenant-a',
      },
      {
        type: 'ReprovisionPending',
        status: 'True',
        reason: 'OutdatedBFB',
        message: 'A new BlueField bundle is available',
      },
    ],
  },
};

const reboot = (required: boolean): MappingCondition => ({
  type: 'RebootRequired',
  status: required ? 'True' : 'False',
  reason: required ? 'ExternalRebootRequested' : 'NoRebootRequested',
});

const synced = (): MappingCondition => ({
  type: 'Mapped',
  status: 'True',
  reason: 'Synced',
  message: 'host server-1 is node worker-3 in cluster tenant-a',
});

// rowFromMapping can drop a malformed object; these tests assume it does not.
function built(mapping: DPUHostMapping): HostMapEntry {
  const row = rowFromMapping(mapping);
  if (!row) {
    throw new Error('rowFromMapping dropped the mapping');
  }
  return row;
}

describe('rowFromMapping', () => {
  it('shows a failed reboot in red only while DPF reports failure', () => {
    const state = (status: 'True' | 'False') => rowState(built({
      ...card,
      status: { conditions: [synced(), { type: 'RebootFailed', status, reason: 'RebootScriptFailed' }] },
    }));
    expect(state('True')).toEqual({ text: 'Reboot failed', color: 'red', detail: 'RebootScriptFailed' });
    expect(state('False')).toBeNull();
  });

  it('reads the card from the spec and the installation from the status', () => {
    const row = rowFromMapping(card);
    expect(row?.dpuDevice).toEqual({
      namespace: 'dpf-operator-system',
      name: 'mt25066004c7',
    });
    expect(row?.dpu).toEqual({
      namespace: 'dpf-operator-system',
      name: 'dpu-node-7-mt25066004c7',
    });
    expect(row?.dpuNode).toEqual({
      namespace: 'dpf-operator-system',
      name: 'dpu-node-7',
    });
  });

  it('reads the mode next to the serial', () => {
    const row = rowFromMapping(card);
    expect(row?.dpuMode).toBe('dpu');
    expect(row?.serial).toBe('MT25066004C7');
  });

  it('reads the resolution and the typed references', () => {
    const row = rowFromMapping(card);
    expect(row).toMatchObject({
      cluster: 'tenant-a',
      host: 'server-1',
      node: 'worker-3',
      bmh: { namespace: 'clusters-tenant-a', name: 'server-1' },
      bucket: 'Mapped',
      reason: 'Synced',
      detail: 'host server-1 is node worker-3 in cluster tenant-a',
      reprovisionPending: true,
      reprovisionDetail: 'A new BlueField bundle is available',
      rebootRequired: false,
    });
  });

  it('keeps a card visible before it has a DPU installation', () => {
    // The card appears on the page before provisioning, with its mode but no
    // installation, host or tenant.
    const row = rowFromMapping({
      ...card,
      status: { serial: 'MT25066004C7', dpuMode: 'nic' },
    });
    expect(row?.dpuDevice?.name).toBe('mt25066004c7');
    expect(row?.dpuMode).toBe('nic');
    expect(row?.dpu).toBeUndefined();
    expect(row?.dpuNode).toBeUndefined();
    expect(row?.dpuPhase).toBeUndefined();
    expect(row?.cluster).toBe('');
    expect(row?.bucket).toBe('Joining');
  });

  it('builds a DPUNode-only fallback row', () => {
    // A live DPUNode with no device mapping keeps its hold or reboot request
    // visible through a temporary node-<dpunode> row.
    const row = rowFromMapping({
      metadata: { namespace: 'dpf-operator-system', name: 'node-dpu-node-worker-1' },
      spec: { dpuNodeName: 'dpu-node-worker-1' },
      status: {
        dpuNodeName: 'dpu-node-worker-1',
        conditions: [
          { type: 'Mapped', status: 'False', reason: 'Unmapped' },
          reboot(true),
        ],
      },
    });
    expect(row?.dpuDevice).toBeUndefined();
    expect(row?.dpu).toBeUndefined();
    expect(row?.dpuNode?.name).toBe('dpu-node-worker-1');
    expect(row?.rebootRequired).toBe(true);
    expect(row?.bucket).toBe('Unresolved');
  });

  it.each(['a', 'b'])('identifies temporary row %s before status is written', (name) => {
    const row = rowFromMapping({
      metadata: { namespace: 'dpf', name: `node-${name}` },
      spec: { dpuNodeName: name },
    });
    expect(row && rowFallbackID(row)).toBe(`dpuNode:dpf/${name}`);
    expect(row?.bucket).toBe('Joining');
  });

  it.each<MappingCondition | undefined>([
    { type: 'Mapped', status: 'False', reason: 'Ambiguous' },
    { type: 'Mapped', status: 'False', reason: 'Orphan' },
    { type: 'Mapped', status: 'Unknown', reason: 'NodeJoining' },
    { type: 'Mapped', status: 'True', reason: 'Other' },
    undefined,
  ])('hides a stored Node without a True/Synced mapping (%p)', (mapped) => {
    const row = rowFromMapping({
      ...card,
      status: {
        ...card.status,
        conditions: mapped ? [mapped, reboot(false)] : [reboot(false)],
      },
    });
    expect(row?.cluster).toBe('tenant-a');
    expect(row?.node).toBeUndefined();
  });

  it('keeps the hold, reboot and reprovision signals when the mapping is broken', () => {
    // The three signals are independent of Mapped: a broken mapping never
    // hides a live request, and a live request never hides a broken mapping.
    const row = rowFromMapping({
      ...card,
      status: {
        ...card.status,
        conditions: [
          { type: 'Mapped', status: 'False', reason: 'Ambiguous', message: 'two hosts claim the serial' },
          { type: 'ProvisioningOnHold', status: 'True', reason: 'NodeEffectHold', message: 'paused at the hold' },
          reboot(true),
          {
            type: 'ReprovisionPending',
            status: 'True',
            reason: 'OutdatedBFB',
            message: 'A new BlueField bundle is available',
          },
        ],
      },
    });
    expect(row).toMatchObject({
      bucket: 'Conflict',
      reason: 'Ambiguous',
      holdStatus: 'True',
      holdReason: 'NodeEffectHold',
      holdDetail: 'paused at the hold',
      rebootRequired: true,
      reprovisionPending: true,
    });
    expect(row?.node).toBeUndefined();
  });

  it('reports a paused host from ProvisioningOnHold=True', () => {
    const row = built({
      ...card,
      status: {
        ...card.status,
        holdRef: {
          apiVersion: 'provisioning.dpu.nvidia.com/v1alpha1',
          kind: 'DPUNodeMaintenance',
          namespace: 'dpf-operator-system',
          name: 'dpu-node-7-hold',
        },
        conditions: [
          synced(),
          { type: 'ProvisioningOnHold', status: 'True', reason: 'NodeEffectHold', message: 'paused at the hold' },
          reboot(false),
        ],
      },
    });
    expect(rowState(row)?.text).toBe(STATE.holdPaused);
    expect(rowState(row)?.color).toBe('blue');
    expect(isReleasable(row)).toBe(true);
    expect(isHoldUnsafe(row)).toBe(false);
  });

  it('reports a malformed hold as an error, not a confirmed pause', () => {
    // Unknown/HoldError means the operator cannot read the hold: the host is
    // not confirmed paused, and a person must look.
    const row = built({
      ...card,
      status: {
        ...card.status,
        holdRef: {
          apiVersion: 'provisioning.dpu.nvidia.com/v1alpha1',
          kind: 'DPUNodeMaintenance',
          namespace: 'dpf-operator-system',
          name: 'dpu-node-7-hold',
        },
        conditions: [
          synced(),
          { type: 'ProvisioningOnHold', status: 'Unknown', reason: 'HoldError', message: 'cannot parse the hold annotation' },
          reboot(false),
        ],
      },
    });
    expect(row?.holdStatus).toBe('Unknown');
    expect(row?.holdReason).toBe('HoldError');
    expect(rowState(row)?.text).toBe(STATE.holdError);
    expect(rowState(row)?.color).toBe('red');
    expect(isHoldUnsafe(row)).toBe(true);
    // A malformed hold is not a confirmed pause, so no release command is
    // offered for it; the operator's message says what to check instead.
    expect(isReleasable(row)).toBe(false);
  });

  it('drops an object with no source or no namespace', () => {
    expect(rowFromMapping({ metadata: { namespace: 'dpf' }, spec: {} })).toBeNull();
    expect(rowFromMapping({ spec: { dpuDeviceName: 'mt1' } })).toBeNull();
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

// Rows for hostGroups: hand-built, since rowFromMapping is covered above.
const NS = 'dpf-operator-system';
const entry = (over: Partial<HostMapEntry>): HostMapEntry => ({
  cluster: '',
  bucket: 'Mapped',
  ...over,
});

const device = (name: string) => ({ namespace: NS, name });
const bmh = (name: string) => ({
  apiVersion: 'metal3.io/v1alpha1',
  kind: 'BareMetalHost',
  namespace: 'clusters-tenant-a',
  name,
});

describe('hostGroups', () => {
  it('groups two cards that resolve the same BMH across DPUNodes', () => {
    // Two cards in one server may use different DPUNode objects; the server
    // must not be double-counted.
    const rows = [
      entry({
        dpuDevice: device('mt1'),
        dpuNode: device('dpu-node-7'),
        bmh: bmh('server-1'),
        host: 'server-1',
        cluster: 'tenant-a',
      }),
      entry({
        dpuDevice: device('mt2'),
        dpuNode: device('dpu-node-8'),
        bmh: bmh('server-1'),
        host: 'server-1',
      }),
    ];
    expect(hostGroups(rows)).toHaveLength(1);
  });

  it('does not merge a resolved and an unresolved card on one DPUNode', () => {
    // Sharing a DPUNode is not evidence of sharing a server: the sibling
    // that did not resolve the BMH stands alone until it does.
    const rows = [
      entry({
        dpuDevice: device('mt1'),
        dpuNode: device('dpu-node-7'),
        bmh: bmh('server-1'),
        host: 'server-1',
        cluster: 'tenant-a',
      }),
      entry({
        dpuDevice: device('mt2'),
        dpuNode: device('dpu-node-7'),
      }),
    ];
    expect(hostGroups(rows)).toHaveLength(2);
  });

  it('does not merge two cards on one DPUNode that resolve distinct BMHs', () => {
    const rows = [
      entry({ dpuDevice: device('mt1'), dpuNode: device('dpu-node-7'), bmh: bmh('server-1') }),
      entry({ dpuDevice: device('mt2'), dpuNode: device('dpu-node-7'), bmh: bmh('server-2') }),
    ];
    expect(hostGroups(rows)).toHaveLength(2);
  });

  it('does not merge unknown hosts on different DPUNodes', () => {
    const rows = [
      entry({ dpuDevice: device('mt1'), dpuNode: device('dpu-node-7') }),
      entry({ dpuDevice: device('mt2'), dpuNode: device('dpu-node-8') }),
    ];
    expect(hostGroups(rows)).toHaveLength(2);
  });

  it('does not merge two BMHs in different namespaces with the same name', () => {
    // The BMH identity is namespaced: two clusters can reuse a host name.
    const rows = [
      entry({ dpuDevice: device('mt1'), bmh: { ...bmh('server-1'), namespace: 'clusters-a' } }),
      entry({ dpuDevice: device('mt2'), bmh: { ...bmh('server-1'), namespace: 'clusters-b' } }),
    ];
    expect(hostGroups(rows)).toHaveLength(2);
  });

  it('labels a known server by its host and an unknown one by its card', () => {
    const rows = [
      entry({ dpuDevice: device('mt1'), dpuNode: device('dpu-node-7') }),
      entry({
        dpuDevice: device('mt2'),
        dpuNode: device('dpu-node-7'),
        bmh: bmh('server-1'),
        host: 'server-1',
        cluster: 'tenant-a',
      }),
    ];
    const labels = hostGroups(rows).map((group) => group.label);
    expect(labels).toContain('server-1');
    expect(labels).toContain('device mt1');
  });

  it('labels a DPUNode-only row by its DPUNode, not as a known host', () => {
    const [group] = hostGroups([entry({ dpuNode: device('dpu-node-a') })]);
    expect(group.label).toBe('DPUNode dpu-node-a');
  });

  it('labels a known group without a host name by its BMH and takes the first tenant', () => {
    // One card in a server can resolve the Agent while a sibling cannot.
    const rows = [
      entry({ dpuDevice: device('mt1'), bmh: bmh('server-1') }),
      entry({ dpuDevice: device('mt2'), bmh: bmh('server-1'), cluster: 'tenant-a' }),
    ];
    const [group] = hostGroups(rows);
    expect(group.label).toBe('server-1');
    expect(group.cluster).toBe('tenant-a');
    expect(group.rows).toHaveLength(2);
  });

  it('keys each group distinctly, even two rows that keep the same host name', () => {
    // Two rows can keep the same host name from the Agent's BMH label
    // without resolving the BareMetalHost; nothing proves they are one
    // server, so they stay two groups, each labeled by its card.
    const rows = [
      entry({ dpuDevice: device('mt1'), dpuNode: device('dpu-node-7'), host: 'server-1' }),
      entry({ dpuDevice: device('mt2'), dpuNode: device('dpu-node-8'), host: 'server-1' }),
    ];
    const groups = hostGroups(rows);
    expect(groups).toHaveLength(2);
    expect(groups.map((group) => group.label)).toEqual(['device mt1', 'device mt2']);
    expect(new Set(groups.map((group) => group.key)).size).toBe(2);
  });
});
