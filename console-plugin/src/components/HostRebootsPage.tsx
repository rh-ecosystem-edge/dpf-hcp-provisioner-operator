import {
  Alert,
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
import { STATUS } from '../hostmap';
import { useHostReboots } from '../hooks/useHostReboots';
import { HostMapTable } from './HostMapTable';
import { HostRebootsTable } from './HostRebootsTable';
import { UnmappedTable } from './UnmappedTable';

function summary(count: number, clusters: number): string {
  const hosts = count === 1 ? '1 host' : `${count} hosts`;
  const clusterText = clusters === 1 ? '1 cluster' : `${clusters} clusters`;
  const verb = count === 1 ? 'requires' : 'require';
  return `${hosts} in ${clusterText} ${verb} a reboot`;
}

export const HostRebootsPage = () => {
  const { rows, mapRows, invalidRows, parseErrors, clusterNames, loaded, error } =
    useHostReboots();
  const [search, setSearch] = useState('');
  const [cluster, setCluster] = useState('');
  const [status, setStatus] = useState('');

  const usingMap = mapRows.length > 0;
  const filteredMap = useMemo(
    () => filterMapRows(mapRows, { search, cluster, status }),
    [mapRows, search, cluster, status],
  );
  const filteredHosts = useMemo(
    () => filterRows(rows, { search, cluster }),
    [rows, search, cluster],
  );

  const rebootRows = usingMap
    ? mapRows.filter((row) => row.status === STATUS.rebootRequired)
    : [];
  const rebootCount = usingMap ? rebootRows.length : rows.length;
  const rebootClusters = new Set(
    (usingMap ? rebootRows : rows).map((row) => row.cluster),
  ).size;
  const statuses = useMemo(
    () => Array.from(new Set(mapRows.map((row) => row.status))).sort(),
    [mapRows],
  );

  return (
    <>
      <DocumentTitle>DPU hosts</DocumentTitle>
      <ListPageHeader title="DPU hosts" />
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
        {rebootCount > 0 ? (
          <Alert
            variant="warning"
            title={summary(rebootCount, rebootClusters)}
            isInline
          />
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
            {usingMap ? (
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
        {loaded && usingMap && filteredMap.length > 0 ? (
          <HostMapTable rows={filteredMap} />
        ) : null}
        {loaded && usingMap && filteredMap.length === 0 ? (
          <EmptyState
            titleText="No DPUs match the current filters"
            variant={EmptyStateVariant.sm}
          />
        ) : null}
        {loaded && !usingMap && rows.length === 0 && !error ? (
          <EmptyState
            titleText="No hosts require a reboot"
            icon={CheckCircleIcon}
            variant={EmptyStateVariant.sm}
          />
        ) : null}
        {loaded && !usingMap && rows.length > 0 && filteredHosts.length === 0 ? (
          <EmptyState
            titleText="No hosts match the current filters"
            variant={EmptyStateVariant.sm}
          />
        ) : null}
        {loaded && !usingMap && filteredHosts.length > 0 ? (
          <HostRebootsTable rows={filteredHosts} />
        ) : null}
        {invalidRows.length > 0 ? <UnmappedTable rows={invalidRows} /> : null}
      </PageSection>
    </>
  );
};
