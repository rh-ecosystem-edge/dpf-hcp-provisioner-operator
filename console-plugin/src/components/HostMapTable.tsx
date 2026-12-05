import { Content, Label } from '@patternfly/react-core';
import { Table, Tbody, Td, Th, Thead, Tr } from '@patternfly/react-table';
import type { FC } from 'react';
import { BUCKET, rowFallbackID, type HostMapEntry } from '../hostmap';
import {
  agentLink,
  agentMachineLink,
  bmhLink,
  clusterLink,
  dpuLink,
  dpuNodeLink,
  machineLink,
  nodeLink,
} from '../links';
import type { SourceRef } from '../types';

const colors: Record<string, 'green' | 'orange' | 'red' | 'blue' | 'grey'> = {
  [BUCKET.ready]: 'green',
  [BUCKET.pending]: 'blue',
  [BUCKET.conflict]: 'orange',
  [BUCKET.unresolved]: 'red',
};

function RefLink({ href, name }: { href?: string; name?: string }) {
  if (!href || !name) {
    return <>—</>;
  }
  return <a href={href}>{name}</a>;
}

function refCell(
  ref: SourceRef | undefined,
  link: (r: SourceRef) => string | undefined,
) {
  return <RefLink href={ref ? link(ref) : undefined} name={ref?.name} />;
}

type Props = {
  rows: HostMapEntry[];
  machineApiVersion?: string;
  agentMachineApiVersion?: string;
};

export const HostMapTable: FC<Props> = ({
  rows,
  machineApiVersion,
  agentMachineApiVersion,
}) => (
  <Table aria-label="DPU host mapping">
    <Thead>
      <Tr>
        <Th>DPU</Th>
        <Th>DPUNode</Th>
        <Th>Serial</Th>
        <Th>Host</Th>
        <Th>Agent</Th>
        <Th>AgentMachine</Th>
        <Th>Machine</Th>
        <Th>Node</Th>
        <Th>Cluster</Th>
        <Th>Status</Th>
      </Tr>
    </Thead>
    <Tbody>
      {rows.map((row) => (
        <Tr key={rowFallbackID(row)}>
          <Td dataLabel="DPU">{refCell(row.dpu, dpuLink)}</Td>
          <Td dataLabel="DPUNode">{refCell(row.dpuNode, dpuNodeLink)}</Td>
          <Td dataLabel="Serial">{row.serial || '—'}</Td>
          <Td dataLabel="Host">
            {row.bmh ? refCell(row.bmh, bmhLink) : row.host || '—'}
          </Td>
          <Td dataLabel="Agent">{refCell(row.agent, agentLink)}</Td>
          <Td dataLabel="AgentMachine">
            {refCell(row.agentMachine, (ref) =>
              agentMachineLink(ref, agentMachineApiVersion),
            )}
          </Td>
          <Td dataLabel="Machine">
            {refCell(row.machine, (ref) =>
              machineLink(ref, machineApiVersion),
            )}
          </Td>
          <Td dataLabel="Node">
            {row.node ? <a href={nodeLink(row.node)}>{row.node}</a> : '—'}
          </Td>
          <Td dataLabel="Cluster">
            {row.cluster ? (
              <a href={clusterLink(row.cluster)}>{row.cluster}</a>
            ) : (
              '—'
            )}
          </Td>
          <Td dataLabel="Status">
            <span title={row.detail}>
              <Label color={colors[row.status] ?? 'grey'}>{row.status}</Label>
              {row.rebootRequired ? (
                <Label color="orange" isCompact>
                  Reboot required
                </Label>
              ) : null}
            </span>
            {row.reason ? <Content component="small">{row.reason}</Content> : null}
          </Td>
        </Tr>
      ))}
    </Tbody>
  </Table>
);
