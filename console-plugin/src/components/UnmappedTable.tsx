import { Table, Tbody, Td, Th, Thead, Tr } from '@patternfly/react-table';
import type { FC } from 'react';
import type { InvalidRow } from '../types';

type Props = { rows: InvalidRow[] };

export const UnmappedTable: FC<Props> = ({ rows }) => (
  <>
    <h2>Unmapped DPU nodes</h2>
    <Table aria-label="Unmapped DPU nodes">
      <Thead>
        <Tr>
          <Th>Source</Th>
          <Th>Namespace</Th>
          <Th>Cluster</Th>
        </Tr>
      </Thead>
      <Tbody>
        {rows.map((row) => (
          <Tr key={`${row.cluster}/${row.namespace}/${row.name}`}>
            <Td dataLabel="Source">{row.name}</Td>
            <Td dataLabel="Namespace">{row.namespace || '—'}</Td>
            <Td dataLabel="Cluster">{row.cluster}</Td>
          </Tr>
        ))}
      </Tbody>
    </Table>
  </>
);
