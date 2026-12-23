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
  hostGroups,
  isHoldUnsafe,
  isReleasable,
  rowState,
  STATE,
  type HostGroup,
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

// The exact command that releases a held host's hold, built from the linked
// DPUNodeMaintenance. Only a confirmed pause (ProvisioningOnHold=True) gets
// one: a malformed hold is not a confirmed pause, a pending hold must not be
// pre-released, and a row without the link gets nothing, since guessing the
// object name would be wrong more often than right.
function releaseCommandsFor(rows: HostMapEntry[]): string[] {
  const commands = new Set<string>();
  for (const row of rows) {
    if (isReleasable(row)) {
      commands.add(holdReleaseCommand(row.hold));
    }
  }
  return Array.from(commands);
}

const clustersOf = (groups: HostGroup[]): number =>
  new Set(groups.map((group) => group.cluster).filter(Boolean)).size;

// One line per host and distinct operator message. The banner selected the
// rows before grouping, so every row carries its condition; the operator
// knows the mapping reason and words the guidance for it, and the page does
// not compose its own drain advice. Each line carries its group's key and
// message index: two hosts can produce the same text.
function groupLines(groups: HostGroup[]): { key: string; text: string }[] {
  const lines: { key: string; text: string }[] = [];
  for (const group of groups) {
    const seen = new Set<string>();
    for (const row of group.rows) {
      const message = row.holdDetail || 'no message from the operator';
      if (seen.has(message)) {
        continue;
      }
      seen.add(message);
      lines.push({
        key: `${group.key}#${seen.size}`,
        text: `${group.label}: ${message}`,
      });
    }
  }
  return lines;
}

function hostsTitle(count: number, singular: string, plural: string): string {
  return count === 1 ? `1 host ${singular}` : `${count} hosts ${plural}`;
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

  // Banners count servers, not cards. Each banner first selects the rows it
  // is about, then groups them by the BareMetalHost they resolve, so a
  // banner's messages and commands never leak into another banner. A
  // malformed (Unknown) hold is not a confirmed pause: it goes to the danger
  // alert, which offers no release command.
  const allRows = useMemo(
    () => [...mapRows, ...unattributedRows],
    [mapRows, unattributedRows],
  );
  const pausedGroups = useMemo(
    () => hostGroups(allRows.filter((row) => row.holdStatus === 'True')),
    [allRows],
  );
  const unsafeGroups = useMemo(
    () => hostGroups(allRows.filter(isHoldUnsafe)),
    [allRows],
  );
  const rebootGroups = useMemo(
    () => hostGroups(allRows.filter((row) => row.rebootRequired)),
    [allRows],
  );
  const reprovisionGroups = useMemo(
    () => hostGroups(allRows.filter((row) => row.reprovisionPending)),
    [allRows],
  );
  const notAttributed = rebootGroups.filter((group) => !group.cluster).length;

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
    const options = Object.values(BUCKET).filter((bucket) => present.has(bucket));
    // The row can leave the selected bucket while the filter stays set.
    if (mapping && !(options as string[]).includes(mapping)) {
      (options as string[]).push(mapping);
    }
    return options;
  }, [allRows, mapping]);
  const clusters = useMemo(() => {
    if (cluster && !clusterNames.includes(cluster)) {
      return [...clusterNames, cluster];
    }
    return clusterNames;
  }, [clusterNames, cluster]);
  const hasRows = mapRows.length > 0 || unattributedRows.length > 0;

  return (
    <>
      <DocumentTitle>DPUs</DocumentTitle>
      <ListPageHeader title="DPUs" />
      <PageSection>
        <Content component="p">
          Each row shows a DPUHostMapping from a DPF namespace on the hub.
          Use the tenant cluster and worker Node names to arrange a drain with the tenant administrator.
        </Content>
        {error ? (
          <Alert
            variant="danger"
            title="Unable to load DPU host data"
            isInline
          >
            {error.message}
          </Alert>
        ) : null}
        {unsafeGroups.length > 0 ? (
          <Alert
            variant="danger"
            isInline
            title={hostsTitle(
              unsafeGroups.length,
              'needs attention on its node-effect hold',
              'need attention on their node-effect hold',
            )}
          >
            <Content component="p">
              These holds do not protect their hosts the way a person would
              expect. Check the hold annotation on each host's{' '}
              <code>DPUNodeMaintenance</code> before any disruptive work: the
              operator's message says what it found. A malformed hold is not
              a confirmed pause, so no release command is offered here.
            </Content>
            <ul>
              {groupLines(unsafeGroups).map(({ key, text }) => (
                <li key={key}>{text}</li>
              ))}
            </ul>
          </Alert>
        ) : null}
        {pausedGroups.length > 0 ? (
          <Alert
            variant="warning"
            isInline
            title={hostsTitle(
              pausedGroups.length,
              'is paused at the node-effect hold',
              'are paused at the node-effect hold',
            )}
          >
            <Content component="p">
              Confirm the drain for each host before releasing DPF's hold by
              setting the annotation to <code>false</code> on its{' '}
              <code>DPUNodeMaintenance</code>. A host that is not paused can
              still need a drain.
            </Content>
            <ul>
              {groupLines(pausedGroups).map(({ key, text }) => (
                <li key={key}>{text}</li>
              ))}
            </ul>
            {releaseCommandsFor(pausedGroups.flatMap((group) => group.rows)).map(
              (command) => (
                <ClipboardCopy key={command} isReadOnly hoverTip="Copy" clickTip="Copied">
                  {command}
                </ClipboardCopy>
              ),
            )}
          </Alert>
        ) : null}
        {rebootGroups.length > 0 ? (
          <Alert
            variant="warning"
            title={`${summary(rebootGroups.length, clustersOf(rebootGroups), 'a reboot')}${
              notAttributed > 0 ? ` (${notAttributed} not attributed)` : ''
            }`}
            isInline
          />
        ) : null}
        {reprovisionGroups.length > 0 ? (
          <Alert
            variant="info"
            isInline
            title={summary(
              reprovisionGroups.length,
              clustersOf(reprovisionGroups),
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
                <FormSelectOption value="" label="All tenant clusters" />
                {clusters.map((name) => (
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

        {loaded && mapRows.length > 0 ? <Content component="h3">DPUs with a known tenant cluster</Content> : null}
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
            <Content component="h3">DPUs with an unknown tenant cluster</Content>
            {filteredUnattributed.length > 0 ? (
              <HostMapTable rows={filteredUnattributed} />
            ) : (
              <EmptyState
                titleText="No DPUs match the current filters"
                variant={EmptyStateVariant.sm}
              />
            )}
          </>
        ) : null}

        {loaded && !hasRows && !error ? (
          <EmptyState
            titleText="No DPU host mappings found on the hub"
            icon={CheckCircleIcon}
            variant={EmptyStateVariant.sm}
          />
        ) : null}
      </PageSection>
    </>
  );
};
