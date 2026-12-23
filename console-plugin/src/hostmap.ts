export type SourceRef = {
  namespace: string;
  name: string;
};

// The coarse mapping health shown to users. The specific state is in
// `reason` and the human explanation in `detail`. The Status column always
// shows DPF's DPU phase; a bucket other than ready appears as a second line.
export const BUCKET = {
  // The mapping resolved. "Mapped" is a statement about attribution, not the
  // card, so it is never shown in place of the phase.
  ready: 'Mapped',
  // Waiting on the tenant (NodeJoining, AgentUnbound). Not "Pending", which
  // is a real DPF phase.
  pending: 'Joining',
  conflict: 'Conflict',
  unresolved: 'Unresolved',
} as const;

// HostMapEntry is the page's row model: one row per card (or per live DPUNode
// with no card yet), built from a DPUHostMapping by rowFromMapping.
export type HostMapEntry = {
  // The DPUDevice: the card the row is about, and its stable identity.
  dpuDevice?: SourceRef;
  // The DPU installation on the card. Absent before provisioning, and
  // cleared while the card's mapping survives a reinstallation.
  dpu?: SourceRef;
  dpuNode?: SourceRef;
  // The card's mode ("nic" or "dpu"), read from DPUDevice.status.dpuMode.
  // Mode does not affect host matching.
  dpuMode?: string;
  serial?: string;
  bmh?: MappedObjectReference;
  host?: string;
  agent?: MappedObjectReference;
  agentMachine?: MappedObjectReference;
  machine?: MappedObjectReference;
  // The DPUNodeMaintenance that carries DPF's node-effect hold.
  hold?: MappedObjectReference;
  node?: string;
  // DPF's phase for the DPU ("OS Installing", "Rebooting", "Ready"). Absent
  // for a card with no DPU installation.
  dpuPhase?: string;
  cluster: string;
  // bucket is the coarse mapping health (BUCKET).
  bucket: string;
  rebootRequired?: boolean;
  rebootFailureReason?: string;
  // ProvisioningOnHold: "True" means DPF is paused at the node-effect hold.
  // "False" does not mean a drain is unnecessary. "Unknown" means the
  // operator cannot read the hold (reason HoldError).
  holdStatus?: 'True' | 'False' | 'Unknown';
  holdReason?: string;
  holdDetail?: string;
  // The card is outdated and will be reprovisioned when its DPU is deleted.
  reprovisionPending?: boolean;
  reprovisionDetail?: string;
  reason?: string;
  detail?: string;
};

// Stable identity for a live row when there is no BMH or worker Node: the
// card when present, otherwise the DPU installation, otherwise the DPUNode.
// Kind-prefixed so same-named objects cannot collide.
export function rowFallbackID(entry: HostMapEntry): string {
  if (entry.dpuDevice) {
    return `dpuDevice:${entry.dpuDevice.namespace}/${entry.dpuDevice.name}`;
  }
  if (entry.dpu) {
    return `dpu:${entry.dpu.namespace}/${entry.dpu.name}`;
  }
  if (entry.dpuNode) {
    return `dpuNode:${entry.dpuNode.namespace}/${entry.dpuNode.name}`;
  }
  return '';
}

// MappedObjectReference is a typed reference in DPUHostMapping.status.
export type MappedObjectReference = SourceRef & {
  apiVersion?: string;
  kind?: string;
};

export type MappingCondition = {
  type: string;
  status: 'True' | 'False' | 'Unknown';
  reason?: string;
  message?: string;
  lastTransitionTime?: string;
};

// DPUHostMapping is the operator's object (provisioning.dpu.hcp.io/v1alpha1).
// One per card: its DPUDevice owns it and gives it name and namespace, so the
// card stays visible across reinstalls. spec names the card (or, as a
// fallback for a live DPUNode with no card, the DPUNode); status carries the
// resolution and the optional DPU installation.
export type DPUHostMapping = {
  metadata?: { name?: string; namespace?: string };
  spec?: { dpuDeviceName?: string; dpuNodeName?: string };
  status?: {
    cluster?: string;
    serial?: string;
    host?: string;
    tenantNodeName?: string;
    dpuName?: string;
    dpuNodeName?: string;
    dpuMode?: string;
    dpuPhase?: string;
    bareMetalHostRef?: MappedObjectReference;
    agentRef?: MappedObjectReference;
    agentMachineRef?: MappedObjectReference;
    machineRef?: MappedObjectReference;
    holdRef?: MappedObjectReference;
    conditions?: MappingCondition[];
  };
};

export const CONDITION_MAPPED = 'Mapped';
export const CONDITION_REBOOT_REQUIRED = 'RebootRequired';
export const CONDITION_REBOOT_FAILED = 'RebootFailed';
export const CONDITION_PROVISIONING_ON_HOLD = 'ProvisioningOnHold';
export const CONDITION_REPROVISION_PENDING = 'ReprovisionPending';
const REASON_AMBIGUOUS = 'Ambiguous';
const REASON_SYNCED = 'Synced';

// ProvisioningOnHold reasons the console branches on, as the operator
// publishes them. True is reason NodeEffectHold and Unknown is HoldError;
// both are read from holdStatus instead of the reason.
export const HOLD_REASON = {
  pending: 'HoldPending',
  released: 'HoldReleased',
  deleting: 'HoldDeleting',
  skipped: 'HoldSkipped',
} as const;

// The single State a row shows, highest precedence first.
export const STATE = {
  rebootFailed: 'Reboot failed',
  holdSkipped: 'Hold skipped',
  holdError: 'Hold error',
  holdDeleting: 'Hold deleting',
  holdPaused: 'Provisioning on hold',
  reboot: 'Reboot required',
  reprovision: 'Reprovision pending',
  holdReleased: 'Hold released',
  holdPending: 'Hold pending',
} as const;

export type StateColor = 'green' | 'orange' | 'red' | 'blue' | 'grey';

export type RowState = {
  text: string;
  color: StateColor;
  // detail is the operator's message for the condition behind the state.
  detail?: string;
};

// rowState picks at most one State per row, with reboot failure first:
// HoldSkipped/HoldDeleting/HoldError (danger) -> Provisioning on hold ->
// Reboot required -> Reprovision pending -> Hold released -> Hold pending.
export function rowState(row: HostMapEntry): RowState | null {
  if (row.rebootFailureReason) {
    return { text: STATE.rebootFailed, color: 'red', detail: row.rebootFailureReason };
  }
  const hold = row.holdDetail;
  switch (row.holdReason) {
    case HOLD_REASON.skipped:
      return { text: STATE.holdSkipped, color: 'red', detail: hold };
    case HOLD_REASON.deleting:
      return { text: STATE.holdDeleting, color: 'red', detail: hold };
  }
  // Unknown is a malformed hold annotation: not a confirmed pause.
  if (row.holdStatus === 'Unknown') {
    return { text: STATE.holdError, color: 'red', detail: hold };
  }
  if (row.holdStatus === 'True') {
    return { text: STATE.holdPaused, color: 'blue', detail: hold };
  }
  if (row.rebootRequired) {
    return { text: STATE.reboot, color: 'orange' };
  }
  if (row.reprovisionPending) {
    return { text: STATE.reprovision, color: 'grey', detail: row.reprovisionDetail };
  }
  if (row.holdReason === HOLD_REASON.released) {
    return { text: STATE.holdReleased, color: 'blue', detail: hold };
  }
  if (row.holdReason === HOLD_REASON.pending) {
    return { text: STATE.holdPending, color: 'grey', detail: hold };
  }
  return null;
}

// isReleasable: the release command is offered only for a confirmed pause
// (ProvisioningOnHold=True), and the hold object must be linked to build the
// command. A malformed hold (Unknown) is not a confirmed pause and gets
// diagnostic guidance instead; a pending hold must not be pre-released (a
// pre-set false bypasses it); a deleting, skipped or released hold has
// nothing to release.
export function isReleasable(
  row: HostMapEntry,
): row is HostMapEntry & { hold: MappedObjectReference } {
  return row.holdStatus === 'True' && !!row.hold;
}

// isHoldUnsafe: the hold does not protect the host and a person must look:
// the node effect was never held (skipped), is going away (deleting), or the
// operator cannot read the hold at all (Unknown).
export function isHoldUnsafe(row: HostMapEntry): boolean {
  return (
    row.holdStatus === 'Unknown' ||
    row.holdReason === HOLD_REASON.skipped ||
    row.holdReason === HOLD_REASON.deleting
  );
}
const NOT_RESOLVED_YET = 'The operator has not resolved this card yet.';

const findCondition = (mapping: DPUHostMapping, type: string) =>
  mapping.status?.conditions?.find((condition) => condition.type === type);

// The Mapped condition carries the bucket: True is Mapped, Unknown is Joining,
// False is Conflict when the reason is Ambiguous and Unresolved otherwise.
export function bucketOf(mapped?: MappingCondition): string {
  switch (mapped?.status) {
    case 'True':
      return BUCKET.ready;
    case 'False':
      return mapped.reason === REASON_AMBIGUOUS
        ? BUCKET.conflict
        : BUCKET.unresolved;
    default:
      // Unknown, or no status yet: the operator writes status right after it
      // creates the object.
      return BUCKET.pending;
  }
}

// mappingProblem is the second Status line for a row whose mapping is not
// Synced: the bucket and the specific reason. Empty for a resolved row.
export function mappingProblem(row: HostMapEntry): string {
  if (row.bucket === BUCKET.ready) {
    return '';
  }
  return row.reason ? `${row.bucket}: ${row.reason}` : row.bucket;
}

// rowFromMapping turns a DPUHostMapping into a page row. An object that names
// neither a card (spec.dpuDeviceName) nor a DPUNode (spec.dpuNodeName, the
// temporary fallback for a live DPUNode with no card) has no identity and is
// dropped.
export function rowFromMapping(mapping: DPUHostMapping): HostMapEntry | null {
  const namespace = mapping.metadata?.namespace;
  const { dpuDeviceName, dpuNodeName } = mapping.spec ?? {};
  if (!namespace || (!dpuDeviceName && !dpuNodeName)) {
    return null;
  }
  const status = mapping.status ?? {};
  // Temporary mappings have an identity before the first status update.
  const nodeName = dpuNodeName ?? status.dpuNodeName;
  const mapped = findCondition(mapping, CONDITION_MAPPED);
  const reboot = findCondition(mapping, CONDITION_REBOOT_REQUIRED);
  const rebootRequired = reboot?.status === 'True';
  const failure = findCondition(mapping, CONDITION_REBOOT_FAILED);
  const hold = findCondition(mapping, CONDITION_PROVISIONING_ON_HOLD);
  const reprovision = findCondition(mapping, CONDITION_REPROVISION_PENDING);
  const reprovisionPending = reprovision?.status === 'True';
  const row: HostMapEntry = {
    dpuDevice: dpuDeviceName ? { namespace, name: dpuDeviceName } : undefined,
    dpu: status.dpuName ? { namespace, name: status.dpuName } : undefined,
    dpuNode: nodeName ? { namespace, name: nodeName } : undefined,
    dpuMode: status.dpuMode,
    serial: status.serial,
    bmh: status.bareMetalHostRef,
    host: status.host,
    agent: status.agentRef,
    agentMachine: status.agentMachineRef,
    machine: status.machineRef,
    hold: status.holdRef,
    // Only a True/Synced mapping exposes the Node: an older controller can
    // leave a stale Node name on an unresolved row.
    node:
      mapped?.status === 'True' && mapped.reason === REASON_SYNCED
        ? status.tenantNodeName
        : undefined,
    dpuPhase: status.dpuPhase,
    cluster: status.cluster ?? '',
    bucket: bucketOf(mapped),
    reason: mapped?.reason,
    detail: mapped ? mapped.message : NOT_RESOLVED_YET,
    rebootRequired,
    rebootFailureReason: failure?.status === 'True' ? failure.reason || 'RebootFailed' : undefined,
    holdStatus: hold?.status,
    holdReason: hold?.reason,
    holdDetail: hold?.message,
    reprovisionPending,
    reprovisionDetail: reprovision?.message,
  };
  return row;
}

// HostGroup is one server: the rows of every card in it.
export type HostGroup = {
  // A stable identity for the group, distinct even when the label is not.
  key: string;
  rows: HostMapEntry[];
  // The server's display name when the group resolved a BareMetalHost;
  // otherwise the card or DPUNode the group is about, never a host it did
  // not resolve.
  label: string;
  // The first non-empty tenant among the rows: one card can resolve the
  // Agent while a sibling does not.
  cluster: string;
};

// hostGroups groups rows that describe the same server. Only a resolved
// BareMetalHost proves a shared server: cards that resolve the same BMH —
// namespaced, since two clusters can reuse a host name — are one server,
// whatever DPUNodes they sit on. Sharing a DPUNode alone never merges rows,
// and a row that resolves no BMH stands alone under its own device (or
// fallback) identity, labeled by that card or DPUNode rather than as a
// known host.
export function hostGroups(rows: HostMapEntry[]): HostGroup[] {
  const grouped = new Map<string, HostMapEntry[]>();
  rows.forEach((row, index) => {
    const key = row.bmh
      ? `bmh:${row.bmh.namespace}/${row.bmh.name}`
      : rowFallbackID(row) || `row:${index}`;
    const group = grouped.get(key) ?? [];
    group.push(row);
    grouped.set(key, group);
  });
  return Array.from(grouped.entries()).map(([key, groupRows]) => {
    const pick = (get: (row: HostMapEntry) => string | undefined): string =>
      groupRows.map(get).find(Boolean) ?? '';
    const label = groupRows[0].bmh
      ? pick((row) => row.host) || pick((row) => row.bmh?.name)
      : pick((row) => (row.dpuDevice ? `device ${row.dpuDevice.name}` : undefined)) ||
        pick((row) => (row.dpuNode ? `DPUNode ${row.dpuNode.name}` : undefined)) ||
        'unknown card';
    return {
      key,
      rows: groupRows,
      label,
      cluster: groupRows.find((row) => row.cluster)?.cluster ?? '',
    };
  });
}
