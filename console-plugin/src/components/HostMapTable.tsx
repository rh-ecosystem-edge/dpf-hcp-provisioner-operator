import { Button, Label, Popover } from '@patternfly/react-core';
import { Table, Tbody, Td, Th, Thead, Tr } from '@patternfly/react-table';
import type { FC } from 'react';
import {
  mappingProblem,
  rowFallbackID,
  rowState,
  type HostMapEntry,
  type MappedObjectReference,
  type StateColor,
} from '../hostmap';
import {
  clusterLink,
  dpuLink,
  dpuNodeLink,
  NODE_EFFECT_HOLD_ANNOTATION,
  nodeLink,
  objectLink,
} from '../links';

function RefLink({ href, name }: { href?: string; name?: string }) {
  if (!href || !name) {
    return <>—</>;
  }
  return <a href={href}>{name}</a>;
}

function phaseColor(phase: string): StateColor {
  switch (phase) {
    case 'Ready':
      return 'green';
    case 'Error':
      return 'red';
    default:
      return 'blue';
  }
}

// Status is DPF's phase for the DPU, always. When the mapping is not Synced,
// the mapping problem is a second, smaller line under the phase rather than a
// replacement for it: DPF's state stays true whatever attribution says.
function StatusCell({ row }: { row: HostMapEntry }) {
  const phase = row.dpuPhase ?? '';
  const problem = mappingProblem(row);
  return (
    <>
      {phase ? <Label color={phaseColor(phase)}>{phase}</Label> : '—'}
      {problem ? (
        <div>
          <small title={row.detail}>{problem}</small>
        </div>
      ) : null}
    </>
  );
}

// What DPF is waiting on, if anything: at most one State per row, chosen by
// rowState. The tooltip is the operator's message for that condition.
function StateLabel({ row }: { row: HostMapEntry }) {
  const state = rowState(row);
  if (!state) {
    return <>—</>;
  }
  return (
    <span title={state.detail}>
      <Label color={state.color}>{state.text}</Label>
    </span>
  );
}

// rowIdentity names the row for assistive technology: the DPU, otherwise
// the DPUNode.
function rowIdentity(row: HostMapEntry): string {
  return row.dpu?.name ?? row.dpuNode?.name ?? 'unknown DPU';
}

// With no cluster, the Agent is the row's only identity, and the reason says
// why it did not resolve. That is the row a person has to fix.
function ClusterCell({ row }: { row: HostMapEntry }) {
  if (row.cluster) {
    return <a href={clusterLink(row.cluster)}>{row.cluster}</a>;
  }
  if (row.agent) {
    return (
      <span>
        {refCell(row.agent)}{' '}
        {row.reason ? <small>({row.reason})</small> : null}
      </span>
    );
  }
  return <>—</>;
}

// The chain objects are debugging detail: they only matter when the mapping is
// wrong. They stay one click away instead of widening the table.
function Details({ row }: { row: HostMapEntry }) {
  return (
    <Popover
      headerContent="Mapping details"
      bodyContent={
        <dl>
          <dt>Agent</dt>
          <dd>{refCell(row.agent)}</dd>
          <dt>AgentMachine</dt>
          <dd>{refCell(row.agentMachine)}</dd>
          <dt>Machine</dt>
          <dd>{refCell(row.machine)}</dd>
          <dt>Reason</dt>
          <dd>
            {row.reason || '—'}
            {row.detail ? `: ${row.detail}` : ''}
          </dd>
        </dl>
      }
    >
      <Button
        variant="link"
        isInline
        aria-label={`Mapping details for ${rowIdentity(row)}`}
      >
        details
      </Button>
    </Popover>
  );
}

function refCell(ref?: MappedObjectReference) {
  return <RefLink href={objectLink(ref)} name={ref?.name} />;
}

type Props = {
  rows: HostMapEntry[];
};

export const HostMapTable: FC<Props> = ({ rows }) => (
  <Table aria-label="DPU host mapping">
    <Thead>
      <Tr>
        <Th>DPU</Th>
        <Th>DPUNode</Th>
        <Th>Serial</Th>
        <Th>Host</Th>
        {/* "Hold" is DPF jargon; name the object, and say what it is for. */}
        <Th
          info={{
            tooltip:
              'The DPUNodeMaintenance that carries DPF\'s node-effect hold. ' +
              `Set its ${NODE_EFFECT_HOLD_ANNOTATION} ` +
              'annotation to false to release DPF.',
          }}
        >
          Maintenance
        </Th>
        <Th>Node</Th>
        <Th>Cluster</Th>
        <Th>State</Th>
        <Th>Status</Th>
        <Th>Details</Th>
      </Tr>
    </Thead>
    <Tbody>
      {rows.map((row) => (
        <Tr key={rowFallbackID(row)}>
          <Td dataLabel="DPU">
            {row.dpu ? <RefLink href={dpuLink(row.dpu)} name={row.dpu.name} /> : '—'}
          </Td>
          <Td dataLabel="DPUNode">
            {row.dpuNode ? (
              <RefLink href={dpuNodeLink(row.dpuNode)} name={row.dpuNode.name} />
            ) : (
              '—'
            )}
          </Td>
          <Td dataLabel="Serial">{row.serial || '—'}</Td>
          <Td dataLabel="Host">
            {row.bmh ? refCell(row.bmh) : row.host || '—'}
          </Td>
          <Td dataLabel="Maintenance">
            {refCell(row.hold)}
          </Td>
          <Td dataLabel="Node">
            {row.node ? <a href={nodeLink(row.node)}>{row.node}</a> : '—'}
          </Td>
          <Td dataLabel="Cluster">
            <ClusterCell row={row} />
          </Td>
          <Td dataLabel="State">
            <StateLabel row={row} />
          </Td>
          <Td dataLabel="Status">
            <StatusCell row={row} />
          </Td>
          <Td dataLabel="Details">
            <Details row={row} />
          </Td>
        </Tr>
      ))}
    </Tbody>
  </Table>
);
