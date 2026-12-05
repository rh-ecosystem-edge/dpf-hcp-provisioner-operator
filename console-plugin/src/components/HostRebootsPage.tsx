import {
  Alert,
  Content,
  EmptyState,
  EmptyStateVariant,
  FormSelect,
  FormSelectOption,
  PageSection,
  SearchInput,
  Spinner,
  Toolbar,
  ToolbarContent,
  ToolbarItem,
} from '@patternfly/react-core';
import { CheckCircleIcon } from '@patternfly/react-icons';
import {
  DocumentTitle,
  ListPageHeader,
} from '@openshift-console/dynamic-plugin-sdk';
import { useMemo, useState } from 'react';
import { filterMapRows, filterRows } from '../filter';
import { formatSince } from '../format';
import { STATUS, type HostMapEntry } from '../hostmap';
import { useHostReboots } from '../hooks/useHostReboots';
import type { SourceRef } from '../types';
import { HostMapTable } from './HostMapTable';
import { HostRebootsTable } from './HostRebootsTable';
import { UnmappedTable } from './UnmappedTable';

function summary(count: number, clusters: number): string {
  const hosts = count === 1 ? '1 host' : `${count} hosts`;
  const verb = count === 1 ? 'requires' : 'require';
  if (clusters === 0) {
    return `${hosts} ${verb} a reboot`;
  }
  const clusterText = clusters === 1 ? '1 cluster' : `${clusters} clusters`;
  return `${hosts} in ${clusterText} ${verb} a reboot`;
}

// Reboots are counted per host, not per DPU: two DPUs on one BMH are one
// physical machine. Map rows and legacy rows can describe the same host, so
// the key is the BMH (falling back to the node) within the cluster.
function hostKey(
  cluster: string,
  bmh: SourceRef | undefined,
  node: string | undefined,
  fallback: string,
): string {
  if (bmh?.name) {
    return `${cluster}|${bmh.namespace}/${bmh.name}`;
  }
  return `${cluster}|node:${node ?? ''}|${fallback}`;
}

// Identifies the row when it has no BMH or worker Node. Two DPUNodes without a
// DPU must not collapse into one host count, and a DPU must not collide with a
// same-named DPUNode of a different kind.
function rowFallbackID(row: HostMapEntry): string {
  if (row.dpu) {
    return `dpu:${row.dpu.namespace}/${row.dpu.name}`;
  }
  if (row.dpuNode) {
    return `dpuNode:${row.dpuNode.namespace}/${row.dpuNode.name}`;
  }
  return '';
}

export const HostRebootsPage = () => {
  const {
    rows,
    mapRows,
    unattributedRows,
    maps,
    observedAt,
    apiError,
    invalidRows,
    parseErrors,
    clusterNames,
    loaded,
    error,
  } = useHostReboots();
  const [search, setSearch] = useState('');
  const [cluster, setCluster] = useState('');
  const [status, setStatus] = useState('');

  const filteredMap = useMemo(
    () => filterMapRows(mapRows, { search, cluster, status }),
    [mapRows, search, cluster, status],
  );
  const filteredHosts = useMemo(
    () => filterRows(rows, { search, cluster }),
    [rows, search, cluster],
  );
  // Unattributed rows have no tenant, so a cluster filter hides them all.
  const filteredUnattributed = useMemo(
    () =>
      cluster
        ? []
        : filterMapRows(unattributedRows, { search, cluster: '', status }),
    [unattributedRows, search, cluster, status],
  );

  const isRebootRequired = (row: HostMapEntry) =>
    row.rebootRequired === true || row.status === STATUS.rebootRequired;

  const rebootHosts = useMemo(() => {
    const keys = new Map<string, string>();
    for (const row of mapRows) {
      if (isRebootRequired(row)) {
        keys.set(
          hostKey(row.cluster, row.bmh, row.node, rowFallbackID(row)),
          row.cluster,
        );
      }
    }
    for (const row of unattributedRows) {
      if (isRebootRequired(row)) {
        keys.set(hostKey('', row.bmh, row.node, rowFallbackID(row)), '');
      }
    }
    for (const row of rows) {
      keys.set(hostKey(row.cluster, row.bmh, row.node, ''), row.cluster);
    }
    return keys;
  }, [mapRows, unattributedRows, rows]);
  const rebootClusters = new Set(
    Array.from(rebootHosts.values()).filter(Boolean),
  ).size;
  const notAttributed = Array.from(rebootHosts.entries()).filter(
    ([, clusterName]) => clusterName === '',
  ).length;

  const statuses = useMemo(
    () =>
      Array.from(
        new Set(
          [...mapRows, ...unattributedRows].map(
            (row) => row.mappingStatus ?? row.status,
          ),
        ),
      ).sort(),
    [mapRows, unattributedRows],
  );
  const machineApiVersion = maps.find(
    (map) => map.machineApiVersion,
  )?.machineApiVersion;
  const agentMachineApiVersion = maps.find(
    (map) => map.agentMachineApiVersion,
  )?.agentMachineApiVersion;
  const hasRows =
    mapRows.length > 0 || unattributedRows.length > 0 || rows.length > 0;

  return (
    <>
      <DocumentTitle>DPUs</DocumentTitle>
      <ListPageHeader title="DPUs" />
      <PageSection>
        {error ? (
          <Alert
            variant="danger"
            title="Unable to load host reboot data"
            isInline
          >
            {error.message}
          </Alert>
        ) : null}
        {rebootHosts.size > 0 ? (
          <Alert
            variant="warning"
            title={`${summary(rebootHosts.size, rebootClusters)}${
              notAttributed > 0 ? ` (${notAttributed} not attributed)` : ''
            }`}
            isInline
          />
        ) : null}
        {apiError ? (
          <Alert
            variant="warning"
            title="Live mapping unavailable"
            isInline
          >
            Showing reboot records only. {apiError}
          </Alert>
        ) : null}
        {observedAt ? (
          <Content component="small">
            Mapping updated {formatSince(observedAt)}
          </Content>
        ) : null}
        {parseErrors.length > 0 ? (
          <Alert
            variant="warning"
            title="Some clusters have unreadable host data"
            isInline
          >
            {parseErrors
              .map((entry) => `${entry.cluster}: ${entry.error}`)
              .join('; ')}
          </Alert>
        ) : null}

        <Toolbar>
          <ToolbarContent>
            <ToolbarItem>
              <SearchInput
                placeholder="Search hosts"
                aria-label="Search hosts"
                value={search}
                onChange={(_event, value) => setSearch(value)}
              />
            </ToolbarItem>
            <ToolbarItem>
              <FormSelect
                aria-label="Filter by cluster"
                value={cluster}
                onChange={(_event, value) => setCluster(value)}
              >
                <FormSelectOption value="" label="All clusters" />
                {clusterNames.map((name) => (
                  <FormSelectOption key={name} value={name} label={name} />
                ))}
              </FormSelect>
            </ToolbarItem>
            {mapRows.length > 0 ? (
              <ToolbarItem>
                <FormSelect
                  aria-label="Filter by status"
                  value={status}
                  onChange={(_event, value) => setStatus(value)}
                >
                  <FormSelectOption value="" label="All statuses" />
                  {statuses.map((name) => (
                    <FormSelectOption key={name} value={name} label={name} />
                  ))}
                </FormSelect>
              </ToolbarItem>
            ) : null}
          </ToolbarContent>
        </Toolbar>

        {!loaded && !error ? (
          <Spinner aria-label="Loading host reboot data" />
        ) : null}

        {/* Clusters without a usable map keep their reboot rows. */}
        {loaded && rows.length > 0 && filteredHosts.length > 0 ? (
          <HostRebootsTable rows={filteredHosts} />
        ) : null}
        {loaded && rows.length > 0 && filteredHosts.length === 0 ? (
          <EmptyState
            titleText="No hosts match the current filters"
            variant={EmptyStateVariant.sm}
          />
        ) : null}

        {loaded && mapRows.length > 0 && filteredMap.length > 0 ? (
          <HostMapTable
            rows={filteredMap}
            machineApiVersion={machineApiVersion}
            agentMachineApiVersion={agentMachineApiVersion}
          />
        ) : null}
        {loaded && mapRows.length > 0 && filteredMap.length === 0 ? (
          <EmptyState
            titleText="No DPUs match the current filters"
            variant={EmptyStateVariant.sm}
          />
        ) : null}

        {loaded && !cluster && unattributedRows.length > 0 ? (
          <>
            <Content component="h3">Unattributed DPUs</Content>
            {filteredUnattributed.length > 0 ? (
              <HostMapTable
                rows={filteredUnattributed}
                machineApiVersion={machineApiVersion}
                agentMachineApiVersion={agentMachineApiVersion}
              />
            ) : (
              <EmptyState
                titleText="No unattributed DPUs match the current filters"
                variant={EmptyStateVariant.sm}
              />
            )}
          </>
        ) : null}

        {loaded && !hasRows && !error && !apiError ? (
          <EmptyState
            titleText="No hosts require a reboot"
            icon={CheckCircleIcon}
            variant={EmptyStateVariant.sm}
          />
        ) : null}

        {invalidRows.length > 0 ? <UnmappedTable rows={invalidRows} /> : null}
      </PageSection>
    </>
  );
};
