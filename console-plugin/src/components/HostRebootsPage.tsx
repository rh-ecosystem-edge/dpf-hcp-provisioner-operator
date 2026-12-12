import {
  Alert,
  ClipboardCopy,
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
import {
  BUCKET,
  isHoldUnsafe,
  isReleasable,
  rowFallbackID,
  rowState,
  STATE,
  type HostMapEntry,
} from '../hostmap';
import { useHostReboots } from '../hooks/useHostReboots';
import { holdReleaseCommand } from '../links';
import { HostMapTable } from './HostMapTable';

function summary(count: number, clusters: number, action: string): string {
  const hosts = count === 1 ? '1 host' : `${count} hosts`;
  const verb = count === 1 ? 'requires' : 'require';
  if (clusters === 0) {
    return `${hosts} ${verb} ${action}`;
  }
  const clusterText = clusters === 1 ? '1 cluster' : `${clusters} clusters`;
  return `${hosts} in ${clusterText} ${verb} ${action}`;
}

// Hosts with rows that set the flag, keyed by host, with the first non-empty
// cluster seen. A request belongs to the DPUNode, so every DPU row of the node
// carries it.
function hostsWith(
  rows: HostMapEntry[],
  flag: (row: HostMapEntry) => boolean | undefined,
): Map<string, string> {
  const clusters = new Map<string, string>();
  for (const row of rows) {
    const key = hostKey(row);
    if (flag(row) && !clusters.get(key)) {
      clusters.set(key, row.cluster);
    }
  }
  return clusters;
}

function hostsTitle(count: number, singular: string, plural: string): string {
  return count === 1 ? `1 host ${singular}` : `${count} hosts ${plural}`;
}

// The exact command that releases each held host's hold, built from the
// linked DPUNodeMaintenance. Only an armed or broken hold gets one: a pending
// hold must not be pre-released, and a row without the link gets nothing,
// since guessing the object name would be wrong more often than right.
function releaseCommandsFor(rows: HostMapEntry[]): string[] {
  const commands = new Set<string>();
  for (const row of rows) {
    if (isReleasable(row)) {
      commands.add(holdReleaseCommand(row.hold));
    }
  }
  return Array.from(commands);
}

// One line per host whose rows match, using the operator's message for the
// hold. The operator knows the mapping reason and words the guidance for it;
// the page does not compose its own drain advice.
function holdLines(
  rows: HostMapEntry[],
  match: (row: HostMapEntry) => boolean,
): string[] {
  const seen = new Set<string>();
  const lines: string[] = [];
  for (const row of rows) {
    if (!match(row)) {
      continue;
    }
    const key = hostKey(row);
    if (seen.has(key)) {
      continue;
    }
    seen.add(key);
    const host = row.host || row.bmh?.name || row.dpuNode?.name || 'unknown host';
    lines.push(`${host}: ${row.drainDetail || 'no message from the operator'}`);
  }
  return lines;
}

// Reboots are counted per host, not per DPU. A reboot request belongs to the
// DPUNode, and every DPU row of that DPUNode carries it, so the DPUNode is the
// host even when only some of its DPUs resolve.
function hostKey(row: HostMapEntry): string {
  if (row.dpuNode) {
    return `dpuNode:${row.dpuNode.namespace}/${row.dpuNode.name}`;
  }
  return rowFallbackID(row);
}

export const HostRebootsPage = () => {
  const { mapRows, unattributedRows, clusterNames, loaded, error } =
    useHostReboots();
  const [search, setSearch] = useState('');
  const [cluster, setCluster] = useState('');
  const [state, setState] = useState('');
  const [mapping, setMapping] = useState('');

  const filteredMap = useMemo(
    () => filterMapRows(mapRows, { search, cluster, state, mapping }),
    [mapRows, search, cluster, state, mapping],
  );
  // Unattributed rows have no tenant, so a cluster filter hides them all.
  const filteredUnattributed = useMemo(
    () =>
      cluster
        ? []
        : filterMapRows(unattributedRows, {
            search,
            cluster: '',
            state,
            mapping,
          }),
    [unattributedRows, search, cluster, state, mapping],
  );

  // Host key -> cluster. Only DrainRequired=True (armed or broken) counts as
  // needing a drain; pending, deleting and skipped holds have their own state
  // and, for the unsafe ones, their own alert. A host's cluster is the first non-empty one among its
  // rows: one DPU can resolve the Agent while a sibling does not.
  const allRows = useMemo(
    () => [...mapRows, ...unattributedRows],
    [mapRows, unattributedRows],
  );
  const rebootHosts = useMemo(
    () => hostsWith(allRows, (row) => row.rebootRequired),
    [allRows],
  );
  const drainLines = useMemo(
    () => holdLines(allRows, (row) => !!row.drainRequired),
    [allRows],
  );
  const unsafeLines = useMemo(
    () => holdLines(allRows, isHoldUnsafe),
    [allRows],
  );
  const releaseCommands = useMemo(
    () => releaseCommandsFor(allRows),
    [allRows],
  );
  const reprovisionHosts = useMemo(
    () => hostsWith(allRows, (row) => row.reprovisionPending),
    [allRows],
  );
  const rebootClusters = new Set(
    Array.from(rebootHosts.values()).filter(Boolean),
  ).size;
  const notAttributed = Array.from(rebootHosts.entries()).filter(
    ([, clusterName]) => clusterName === '',
  ).length;

  // The State options keep rowState's precedence order; mapping options are
  // the buckets present.
  const states = useMemo(() => {
    const present = new Set(allRows.map((row) => rowState(row)?.text));
    const options = Object.values(STATE).filter((text) => present.has(text));
    // The row can leave the selected state while the filter stays set.
    if (state && !(options as string[]).includes(state)) {
      (options as string[]).push(state);
    }
    return options;
  }, [allRows, state]);
  const mappings = useMemo(() => {
    const present = new Set(allRows.map((row) => row.bucket));
    return Object.values(BUCKET).filter((bucket) => present.has(bucket));
  }, [allRows]);
  const hasRows = mapRows.length > 0 || unattributedRows.length > 0;

  return (
    <>
      <DocumentTitle>DPUs</DocumentTitle>
      <ListPageHeader title="DPUs" />
      <PageSection>
        {error ? (
          <Alert
            variant="danger"
            title="Unable to load DPU host data"
            isInline
          >
            {error.message}
          </Alert>
        ) : null}
        {unsafeLines.length > 0 ? (
          <Alert
            variant="danger"
            isInline
            title={hostsTitle(
              unsafeLines.length,
              'needs attention on its node-effect hold',
              'need attention on their node-effect hold',
            )}
          >
            <ul>
              {unsafeLines.map((line) => (
                <li key={line}>{line}</li>
              ))}
            </ul>
          </Alert>
        ) : null}
        {drainLines.length > 0 ? (
          <Alert
            variant="warning"
            isInline
            title={hostsTitle(
              drainLines.length,
              'is held at the node-effect hold',
              'are held at the node-effect hold',
            )}
          >
            <Content component="p">
              Follow the guidance for each host, then release DPF's hold by
              setting the annotation to <code>false</code> on its{' '}
              <code>DPUNodeMaintenance</code>.
            </Content>
            <ul>
              {drainLines.map((line) => (
                <li key={line}>{line}</li>
              ))}
            </ul>
            {releaseCommands.map((command) => (
              <ClipboardCopy key={command} isReadOnly hoverTip="Copy" clickTip="Copied">
                {command}
              </ClipboardCopy>
            ))}
          </Alert>
        ) : null}
        {rebootHosts.size > 0 ? (
          <Alert
            variant="warning"
            title={`${summary(rebootHosts.size, rebootClusters, 'a reboot')}${
              notAttributed > 0 ? ` (${notAttributed} not attributed)` : ''
            }`}
            isInline
          />
        ) : null}
        {reprovisionHosts.size > 0 ? (
          <Alert
            variant="info"
            isInline
            title={summary(
              reprovisionHosts.size,
              new Set(
                Array.from(reprovisionHosts.values()).filter(Boolean),
              ).size,
              'an outdated DPU; drain before the DPU is deleted',
            )}
          />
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
            {hasRows ? (
              <>
                <ToolbarItem>
                  <FormSelect
                    aria-label="Filter by state"
                    value={state}
                    onChange={(_event, value) => setState(value)}
                  >
                    <FormSelectOption value="" label="All states" />
                    {states.map((name) => (
                      <FormSelectOption key={name} value={name} label={name} />
                    ))}
                  </FormSelect>
                </ToolbarItem>
                <ToolbarItem>
                  <FormSelect
                    aria-label="Filter by mapping"
                    value={mapping}
                    onChange={(_event, value) => setMapping(value)}
                  >
                    <FormSelectOption value="" label="All mappings" />
                    {mappings.map((name) => (
                      <FormSelectOption key={name} value={name} label={name} />
                    ))}
                  </FormSelect>
                </ToolbarItem>
              </>
            ) : null}
          </ToolbarContent>
        </Toolbar>

        {!loaded ? <Spinner aria-label="Loading DPU host data" /> : null}

        {loaded && mapRows.length > 0 && filteredMap.length > 0 ? (
          <HostMapTable rows={filteredMap} />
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
              <HostMapTable rows={filteredUnattributed} />
            ) : (
              <EmptyState
                titleText="No unattributed DPUs match the current filters"
                variant={EmptyStateVariant.sm}
              />
            )}
          </>
        ) : null}

        {loaded && !hasRows && !error ? (
          <EmptyState
            titleText="No hosts need a drain or a reboot"
            icon={CheckCircleIcon}
            variant={EmptyStateVariant.sm}
          />
        ) : null}
      </PageSection>
    </>
  );
};
