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
  dpuDeviceLink,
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

// rowIdentity names the row for assistive technology: the card, otherwise the
// DPU installation, otherwise the DPUNode.
function rowIdentity(row: HostMapEntry): string {
  return row.dpuDevice?.name ?? row.dpu?.name ?? row.dpuNode?.name ?? 'unknown device';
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
        Unknown · hub Agent {refCell(row.agent)}{' '}
        {row.reason ? <small>({row.reason})</small> : null}
      </span>
    );
  }
  return <>Unknown</>;
}

// The chain objects are debugging detail: they only matter when the mapping is
// wrong. They stay one click away instead of widening the table.
function Details({ row }: { row: HostMapEntry }) {
  return (
    <Popover
      headerContent="Hub records that identify the tenant worker"
      bodyContent={
        <dl>
          <dt>Server (BareMetalHost)</dt>
          <dd>{refCell(row.bmh)}</dd>
          <dt>Installation agent (Agent)</dt>
          <dd>{refCell(row.agent)}</dd>
          <dt>Agent-to-machine link (AgentMachine)</dt>
          <dd>{refCell(row.agentMachine)}</dd>
          <dt>Worker definition (Machine)</dt>
          <dd>{refCell(row.machine)}</dd>
          <dt>Worker mapping result</dt>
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
        {/* The card is the row's stable identity; the DPU installation on it
            comes and goes with reprovisioning. */}
        <Th info={{ tooltip: 'The DPUDevice identifies the physical card across installations.' }}>DPU card (hub)</Th>
        <Th info={{ tooltip: 'The DPU object represents the current installation on the card.' }}>DPU installation (hub)</Th>
        <Th info={{ tooltip: 'DPF groups cards here for maintenance. The tenant worker Node is the drain target.' }}>DPUNode (hub)</Th>
        <Th>Serial</Th>
        {/* The card's NIC/DPU mode. Mode does not affect host matching. */}
        <Th>Mode</Th>
        <Th info={{ tooltip: 'The BareMetalHost on the hub represents the physical server that contains the card.' }}>Server record (hub)</Th>
        {/* "Hold" is DPF jargon; name the object, and say what it is for. */}
        <Th
          info={{
            tooltip:
              'Confirm the tenant worker is drained before releasing a hold on the hub DPUNodeMaintenance. ' +
              `Set its ${NODE_EFFECT_HOLD_ANNOTATION} ` +
              'annotation to false to release DPF.',
          }}
        >
          Maintenance (hub)
        </Th>
        <Th info={{ tooltip: 'The worker to drain. If unknown, verify whether the server is in use.' }}>Tenant worker Node</Th>
        <Th>Tenant cluster</Th>
        <Th>Maintenance state</Th>
        <Th info={{ tooltip: 'Tenant mapping problems appear below the provisioning phase.' }}>DPU phase</Th>
        <Th>Details</Th>
      </Tr>
    </Thead>
    <Tbody>
      {rows.map((row) => (
        <Tr key={rowFallbackID(row)}>
          <Td dataLabel="DPU card (hub)">
            {row.dpuDevice ? (
              <RefLink href={dpuDeviceLink(row.dpuDevice)} name={row.dpuDevice.name} />
            ) : (
              '—'
            )}
          </Td>
          <Td dataLabel="DPU installation (hub)">
            {row.dpu ? <RefLink href={dpuLink(row.dpu)} name={row.dpu.name} /> : '—'}
          </Td>
          <Td dataLabel="DPUNode (hub)">
            {row.dpuNode ? (
              <RefLink href={dpuNodeLink(row.dpuNode)} name={row.dpuNode.name} />
            ) : (
              '—'
            )}
          </Td>
          <Td dataLabel="Serial">{row.serial || '—'}</Td>
          <Td dataLabel="Mode">{row.dpuMode || '—'}</Td>
          <Td dataLabel="Server record (hub)">
            {row.bmh ? refCell(row.bmh) : row.host || '—'}
          </Td>
          <Td dataLabel="Maintenance (hub)">
            {refCell(row.hold)}
          </Td>
          <Td dataLabel="Tenant worker Node">
            {row.node ? <a href={nodeLink(row.node)}>{row.node}</a> : 'Unknown'}
          </Td>
          <Td dataLabel="Tenant cluster">
            <ClusterCell row={row} />
          </Td>
          <Td dataLabel="Maintenance state">
            <StateLabel row={row} />
          </Td>
          <Td dataLabel="DPU phase">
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
