import { Content, Label } from '@patternfly/react-core';
import { Table, Tbody, Td, Th, Thead, Tr } from '@patternfly/react-table';
import type { FC } from 'react';
import { formatSince } from '../format';
import type { HostRow } from '../types';

type Props = { rows: HostRow[] };

export const HostRebootsTable: FC<Props> = ({ rows }) => (
  <Table aria-label="Hosts that require a reboot">
    <Thead>
      <Tr>
        <Th>Host</Th>
        <Th>Cluster</Th>
        <Th>Node</Th>
        <Th>Agent</Th>
        <Th>DPUs</Th>
        <Th>Method</Th>
        <Th>Since</Th>
      </Tr>
    </Thead>
    <Tbody>
      {rows.map((row) => (
        <Tr key={`${row.cluster}/${row.bmh.namespace}/${row.bmh.name}`}>
          <Td dataLabel="Host">
            {row.bmh.name}
            <Content component="small">{row.bmh.namespace}</Content>
          </Td>
          <Td dataLabel="Cluster">
            <a
              href={`/multicloud/infrastructure/clusters/details/~managed-cluster/${row.cluster}/overview`}
            >
              {row.cluster}
            </a>
          </Td>
          <Td dataLabel="Node">{row.node || '—'}</Td>
          <Td dataLabel="Agent">{row.agent.name || '—'}</Td>
          <Td dataLabel="DPUs">
            {row.dpuNodes.map((node) => node.name).join(', ') || '—'}
          </Td>
          <Td dataLabel="Method">
            <Label color="blue">{row.method || 'external'}</Label>
          </Td>
          <Td dataLabel="Since">
            <span title={row.since}>{formatSince(row.since)}</span>
          </Td>
        </Tr>
      ))}
    </Tbody>
  </Table>
);
