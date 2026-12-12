export type SourceRef = {
  namespace: string;
  name: string;
};

// The coarse mapping health shown to users. The specific state is in
// `reason` and the human explanation in `detail`. The Status column always
// shows DPF's DPU phase; a bucket other than ready appears as a second line.
export const BUCKET = {
  // The mapping resolved. "Mapped" is a statement about attribution, not the
  // DPU, so it is never shown in place of the phase.
  ready: 'Mapped',
  // Waiting on the tenant (NodeJoining, AgentUnbound). Not "Pending", which
  // is a real DPF phase.
  pending: 'Joining',
  conflict: 'Conflict',
  unresolved: 'Unresolved',
} as const;

// HostMapEntry is the page's row model: one row per DPU (or per live DPUNode
// with no DPU object), built from a DPUHostMapping by rowFromMapping.
export type HostMapEntry = {
  // Absent for a live DPUNode that has no DPU object yet.
  dpu?: SourceRef;
  dpuNode?: SourceRef;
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
  // for a row with no DPU object.
  dpuPhase?: string;
  cluster: string;
  // bucket is the coarse mapping health (BUCKET).
  bucket: string;
  rebootRequired?: boolean;
  // DrainRequired is True: the hold is armed or its annotation is broken.
  drainRequired?: boolean;
  drainReason?: string;
  drainDetail?: string;
  // The DPU is outdated and will be reprovisioned when its DPU is deleted.
  reprovisionPending?: boolean;
  reprovisionDetail?: string;
  reason?: string;
  detail?: string;
};

// Stable identity for a live row when there is no BMH or worker Node: the DPU
// when present, otherwise the DPUNode. Kind-prefixed so a DPU and a same-named
// DPUNode cannot collide.
export function rowFallbackID(entry: HostMapEntry): string {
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
// It lives next to its DPU; spec names the source and status the resolution.
export type DPUHostMapping = {
  metadata?: { name?: string; namespace?: string };
  spec?: { dpuName?: string; dpuNodeName?: string };
  status?: {
    cluster?: string;
    serial?: string;
    host?: string;
    node?: string;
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
export const CONDITION_DRAIN_REQUIRED = 'DrainRequired';
export const CONDITION_REPROVISION_PENDING = 'ReprovisionPending';
const REASON_AMBIGUOUS = 'Ambiguous';

// DrainRequired reasons, as the operator publishes them.
export const HOLD_REASON = {
  armed: 'NodeEffectHold',
  error: 'HoldError',
  pending: 'HoldPending',
  released: 'HoldReleased',
  deleting: 'HoldDeleting',
  skipped: 'HoldSkipped',
} as const;

// The single State a row shows, highest precedence first. Danger states mean
// the hold does not protect the host the way a person would expect.
export const STATE = {
  holdSkipped: 'Hold skipped',
  holdError: 'Hold error',
  holdDeleting: 'Hold deleting',
  drain: 'Drain required',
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

// rowState picks at most one State per row:
// HoldSkipped/HoldError/HoldDeleting (danger) -> Drain required (armed) ->
// Reboot required -> Reprovision pending -> Hold released -> Hold pending.
export function rowState(row: HostMapEntry): RowState | null {
  const drain = row.drainDetail;
  switch (row.drainReason) {
    case HOLD_REASON.skipped:
      return { text: STATE.holdSkipped, color: 'red', detail: drain };
    case HOLD_REASON.error:
      return { text: STATE.holdError, color: 'red', detail: drain };
    case HOLD_REASON.deleting:
      return { text: STATE.holdDeleting, color: 'red', detail: drain };
  }
  if (row.drainRequired) {
    return { text: STATE.drain, color: 'blue', detail: drain };
  }
  if (row.rebootRequired) {
    return { text: STATE.reboot, color: 'orange' };
  }
  if (row.reprovisionPending) {
    return { text: STATE.reprovision, color: 'grey', detail: row.reprovisionDetail };
  }
  if (row.drainReason === HOLD_REASON.released) {
    return { text: STATE.holdReleased, color: 'blue', detail: drain };
  }
  if (row.drainReason === HOLD_REASON.pending) {
    return { text: STATE.holdPending, color: 'grey', detail: drain };
  }
  return null;
}

// isReleasable: the release command is offered only while DrainRequired=True,
// which the operator sets exactly for an armed hold or a broken annotation.
// The hold object must be linked to build the command. A pending hold must not
// be pre-released (a pre-set false bypasses it); a deleting, skipped or
// released hold has nothing to release.
export function isReleasable(
  row: HostMapEntry,
): row is HostMapEntry & { hold: MappedObjectReference } {
  return !!row.drainRequired && !!row.hold;
}

// isHoldUnsafe: the hold does not protect the host and a person must look.
export function isHoldUnsafe(row: HostMapEntry): boolean {
  return (
    row.drainReason === HOLD_REASON.skipped ||
    row.drainReason === HOLD_REASON.deleting
  );
}
const NOT_RESOLVED_YET = 'The operator has not resolved this DPU yet.';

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
// neither a DPU nor a DPUNode has no identity and is dropped.
export function rowFromMapping(mapping: DPUHostMapping): HostMapEntry | null {
  const namespace = mapping.metadata?.namespace;
  const { dpuName, dpuNodeName } = mapping.spec ?? {};
  if (!namespace || (!dpuName && !dpuNodeName)) {
    return null;
  }
  const status = mapping.status ?? {};
  const mapped = findCondition(mapping, CONDITION_MAPPED);
  const reboot = findCondition(mapping, CONDITION_REBOOT_REQUIRED);
  const rebootRequired = reboot?.status === 'True';
  const drain = findCondition(mapping, CONDITION_DRAIN_REQUIRED);
  const drainRequired = drain?.status === 'True';
  const reprovision = findCondition(mapping, CONDITION_REPROVISION_PENDING);
  const reprovisionPending = reprovision?.status === 'True';
  const row: HostMapEntry = {
    dpu: dpuName ? { namespace, name: dpuName } : undefined,
    dpuNode: dpuNodeName ? { namespace, name: dpuNodeName } : undefined,
    serial: status.serial,
    bmh: status.bareMetalHostRef,
    host: status.host,
    agent: status.agentRef,
    agentMachine: status.agentMachineRef,
    machine: status.machineRef,
    hold: status.holdRef,
    node: status.node,
    dpuPhase: status.dpuPhase,
    cluster: status.cluster ?? '',
    bucket: bucketOf(mapped),
    reason: mapped?.reason,
    detail: mapped ? mapped.message : NOT_RESOLVED_YET,
    rebootRequired,
    drainRequired,
    drainReason: drain?.reason,
    drainDetail: drain?.message,
    reprovisionPending,
    reprovisionDetail: reprovision?.message,
  };
  return row;
}
