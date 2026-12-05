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
import { filterMapRows } from '../filter';
import { formatSince } from '../format';
import { rowFallbackID, type HostMapEntry } from '../hostmap';
import { useHostReboots } from '../hooks/useHostReboots';
import type { SourceRef } from '../types';
import { HostMapTable } from './HostMapTable';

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
// physical machine. The Agent is the reference every attributed row carries,
// so it comes first; then Node, then BMH, then the host name, then the per-row
// fallback.
function hostKey(
  cluster: string,
  agent: SourceRef | undefined,
  bmh: SourceRef | undefined,
  host: string | undefined,
  node: string | undefined,
  fallback: string,
): string {
  if (agent?.name) {
    return `${cluster}|agent:${agent.namespace}/${agent.name}`;
  }
  if (node) {
    return `${cluster}|node:${node}`;
  }
  if (bmh?.name) {
    return `${cluster}|${bmh.namespace}/${bmh.name}`;
  }
  if (host) {
    return `${cluster}|host:${host}`;
  }
  return `${cluster}|${fallback}`;
}

export const HostRebootsPage = () => {
  const {
    mapRows,
    unattributedRows,
    maps,
    observedAt,
    apiError,
    mapWarning,
    clusterNames,
    loaded,
  } = useHostReboots();
  const [search, setSearch] = useState('');
  const [cluster, setCluster] = useState('');
  const [status, setStatus] = useState('');

  const filteredMap = useMemo(
    () => filterMapRows(mapRows, { search, cluster, status }),
    [mapRows, search, cluster, status],
  );
  // Unattributed rows have no tenant, so a cluster filter hides them all.
  const filteredUnattributed = useMemo(
    () =>
      cluster
        ? []
        : filterMapRows(unattributedRows, { search, cluster: '', status }),
    [unattributedRows, search, cluster, status],
  );

  const isRebootRequired = (row: HostMapEntry) => row.rebootRequired === true;

  const rebootHosts = useMemo(() => {
    const keys = new Map<string, string>();
    for (const row of mapRows) {
      if (isRebootRequired(row)) {
        keys.set(
          hostKey(
            row.cluster,
            row.agent,
            row.bmh,
            row.host,
            row.node,
            rowFallbackID(row),
          ),
          row.cluster,
        );
      }
    }
    for (const row of unattributedRows) {
      if (isRebootRequired(row)) {
        keys.set(
          hostKey('', row.agent, row.bmh, row.host, row.node, rowFallbackID(row)),
          '',
        );
      }
    }
    return keys;
  }, [mapRows, unattributedRows]);
  const rebootClusters = new Set(
    Array.from(rebootHosts.values()).filter(Boolean),
  ).size;
  const notAttributed = Array.from(rebootHosts.entries()).filter(
    ([, clusterName]) => clusterName === '',
  ).length;

  const statuses = useMemo(
    () =>
      Array.from(
        new Set([...mapRows, ...unattributedRows].map((row) => row.status)),
      ).sort(),
    [mapRows, unattributedRows],
  );
  const machineApiVersion = maps.find(
    (map) => map.machineApiVersion,
  )?.machineApiVersion;
  const agentMachineApiVersion = maps.find(
    (map) => map.agentMachineApiVersion,
  )?.agentMachineApiVersion;
  const hasRows = mapRows.length > 0 || unattributedRows.length > 0;

  return (
    <>
      <DocumentTitle>DPUs</DocumentTitle>
      <ListPageHeader title="DPUs" />
      <PageSection>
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
            {observedAt
              ? 'Showing the last successful snapshot.'
              : 'The mapping is computed live and is not stored.'}{' '}
            {apiError}
          </Alert>
        ) : null}
        {mapWarning ? (
          <Alert
            variant="warning"
            title="Some host map entries could not be read"
            isInline
          >
            {mapWarning}
          </Alert>
        ) : null}
        {observedAt ? (
          <Content component="small">
            Mapping updated {formatSince(observedAt)}
          </Content>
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

        {!loaded ? <Spinner aria-label="Loading host reboot data" /> : null}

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

        {loaded && !hasRows && !apiError ? (
          <EmptyState
            titleText="No hosts require a reboot"
            icon={CheckCircleIcon}
            variant={EmptyStateVariant.sm}
          />
        ) : null}
      </PageSection>
    </>
  );
};
