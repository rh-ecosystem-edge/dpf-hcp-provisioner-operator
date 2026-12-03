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
import { filterRows } from '../filter';
import { useHostReboots } from '../hooks/useHostReboots';
import { HostRebootsTable } from './HostRebootsTable';
import { UnmappedTable } from './UnmappedTable';

function summary(count: number, clusters: number): string {
  const hosts = count === 1 ? '1 host' : `${count} hosts`;
  const clusterText = clusters === 1 ? '1 cluster' : `${clusters} clusters`;
  const verb = count === 1 ? 'requires' : 'require';
  return `${hosts} in ${clusterText} ${verb} a reboot`;
}

export const HostRebootsPage = () => {
  const { rows, invalidRows, parseErrors, clusterNames, loaded, error } =
    useHostReboots();
  const [search, setSearch] = useState('');
  const [cluster, setCluster] = useState('');

  const filtered = useMemo(
    () => filterRows(rows, { search, cluster }),
    [rows, search, cluster],
  );
  const clusterCount = useMemo(
    () => new Set(rows.map((row) => row.cluster)).size,
    [rows],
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
        {rows.length > 0 ? (
          <Alert
            variant="warning"
            title={summary(rows.length, clusterCount)}
            isInline
          />
        ) : null}
        {parseErrors.length > 0 ? (
          <Alert
            variant="warning"
            title="Some clusters have unreadable reboot data"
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
          </ToolbarContent>
        </Toolbar>

        {!loaded && !error ? (
          <Spinner aria-label="Loading host reboot data" />
        ) : null}
        {loaded && rows.length === 0 && !error ? (
          <EmptyState
            titleText="No hosts require a reboot"
            icon={CheckCircleIcon}
            variant={EmptyStateVariant.sm}
          />
        ) : null}
        {loaded && rows.length > 0 && filtered.length === 0 ? (
          <EmptyState
            titleText="No hosts match the current filters"
            variant={EmptyStateVariant.sm}
          />
        ) : null}
        {loaded && filtered.length > 0 ? (
          <HostRebootsTable rows={filtered} />
        ) : null}
        {invalidRows.length > 0 ? <UnmappedTable rows={invalidRows} /> : null}
      </PageSection>
    </>
  );
};
