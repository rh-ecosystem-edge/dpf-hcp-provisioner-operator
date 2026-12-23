import { render, screen, fireEvent, within } from '@testing-library/react';
import type { ReactNode } from 'react';

jest.mock('../hooks/useHostReboots', () => ({
  useHostReboots: jest.fn(),
}));

jest.mock('@openshift-console/dynamic-plugin-sdk', () => ({
  DocumentTitle: ({ children }: { children: ReactNode }) => <>{children}</>,
  ListPageHeader: ({ title }: { title: string }) => <h1>{title}</h1>,
}));

import { useHostReboots } from '../hooks/useHostReboots';
import type { HostMapEntry } from '../hostmap';
import { HostRebootsPage } from './HostRebootsPage';

const hook = useHostReboots as jest.Mock;

type HookState = {
  mapRows?: HostMapEntry[];
  unattributedRows?: HostMapEntry[];
  clusterNames?: string[];
  loaded?: boolean;
  error?: Error | null;
};

function setHook(overrides: HookState) {
  hook.mockReturnValue({
    mapRows: [],
    unattributedRows: [],
    clusterNames: [],
    loaded: true,
    error: null,
    ...overrides,
  });
}

const NS = 'dpf-operator-system';

const mapSynced: HostMapEntry = {
  dpuDevice: { namespace: NS, name: 'mt1' },
  dpu: { namespace: NS, name: 'dpu-1' },
  dpuNode: { namespace: NS, name: 'dpu-node-worker-1' },
  dpuMode: 'dpu',
  serial: 'MT2536600EMJ',
  bmh: {
    apiVersion: 'metal3.io/v1alpha1',
    kind: 'BareMetalHost',
    namespace: 'clusters-tenant',
    name: 'nvd-srv-23',
  },
  hold: {
    apiVersion: 'provisioning.dpu.nvidia.com/v1alpha1',
    kind: 'DPUNodeMaintenance',
    namespace: NS,
    name: 'dpu-node-worker-1-hold',
  },
  agent: {
    apiVersion: 'agent-install.openshift.io/v1beta1',
    kind: 'Agent',
    namespace: 'clusters-tenant',
    name: 'agent-1',
  },
  machine: {
    apiVersion: 'cluster.x-k8s.io/v1beta1',
    kind: 'Machine',
    namespace: 'clusters-tenant',
    name: 'machine-1',
  },
  node: 'worker-1',
  dpuPhase: 'Ready',
  cluster: 'tenant',
  bucket: 'Mapped',
  reason: 'Synced',
};

const mapReboot: HostMapEntry = {
  ...mapSynced,
  dpuDevice: { namespace: NS, name: 'mt2' },
  dpu: { namespace: NS, name: 'dpu-2' },
  dpuNode: { namespace: NS, name: 'dpu-node-worker-2' },
  serial: 'MT2536600EMK',
  bmh: {
    apiVersion: 'metal3.io/v1alpha1',
    kind: 'BareMetalHost',
    namespace: 'clusters-tenant',
    name: 'nvd-srv-24',
  },
  agent: {
    apiVersion: 'agent-install.openshift.io/v1beta1',
    kind: 'Agent',
    namespace: 'clusters-tenant',
    name: 'agent-2',
  },
  node: 'worker-2',
  dpuPhase: 'Rebooting',
  bucket: 'Mapped',
  rebootRequired: true,
};

const mapUnmapped: HostMapEntry = {
  ...mapReboot,
  bucket: 'Unresolved',
  reason: 'Unmapped',
  rebootRequired: false,
};

// A second card on mapReboot's DPUNode.
const mapRebootSibling: HostMapEntry = {
  ...mapReboot,
  dpuDevice: { namespace: NS, name: 'mt3' },
  dpu: { namespace: NS, name: 'dpu-3' },
};

// A second card on the same server, in another DPUNode: both cards resolve
// the same BMH.
const mapRebootSplit: HostMapEntry = {
  ...mapReboot,
  dpuDevice: { namespace: NS, name: 'mt4' },
  dpu: { namespace: NS, name: 'dpu-4' },
  dpuNode: { namespace: NS, name: 'dpu-node-worker-4' },
};

// The same row when it resolves no Agent, so it has no tenant.
const withoutAgent = (row: HostMapEntry): HostMapEntry => ({
  ...row,
  bmh: undefined,
  host: undefined,
  agent: undefined,
  machine: undefined,
  node: undefined,
  cluster: '',
  bucket: 'Unresolved',
  reason: 'Unmapped',
});

// A live DPUNode with no card.
const nodeOnly = (name: string): HostMapEntry => ({
  ...withoutAgent(mapReboot),
  dpuDevice: undefined,
  dpu: undefined,
  dpuNode: { namespace: NS, name },
  serial: undefined,
  dpuMode: undefined,
});

// The first (attributed) table. Filter options repeat the State texts, so
// label assertions are scoped to the table.
const mapTable = () => within(screen.getAllByLabelText('DPU host mapping')[0]);

const RELEASE_WORKER_1 =
  `oc annotate dpunodemaintenance -n ${NS} dpu-node-worker-1-hold ` +
  'provisioning.dpu.nvidia.com/wait-for-external-nodeeffect=false --overwrite';

describe('HostRebootsPage', () => {
  it('renders the host map table', () => {
    setHook({ mapRows: [mapSynced, mapReboot], clusterNames: ['tenant'] });
    render(<HostRebootsPage />);

    expect(screen.getByText('nvd-srv-23')).toBeInTheDocument();
    expect(screen.getByText('worker-1')).toBeInTheDocument();
    expect(screen.getByText('dpu-node-worker-1')).toBeInTheDocument();
    expect(screen.getByText('MT2536600EMJ')).toBeInTheDocument();
    // Both cards are in DPU mode: the Mode column shows it.
    expect(mapTable().getAllByText('dpu')).toHaveLength(2);
    expect(mapTable().getByText('Reboot required')).toBeInTheDocument();
    expect(
      screen.getByText('1 host in 1 cluster requires a reboot'),
    ).toBeInTheDocument();
  });

  it('shows the Agent and the reason when a row has no cluster', () => {
    // An unbound Agent is the row a person has to fix, so it stays in the
    // Cluster cell instead of the details popover.
    const unbound: HostMapEntry = {
      ...mapSynced,
      cluster: '',
      bucket: 'Joining',
      reason: 'AgentUnbound',
      detail: 'the Agent is not bound to a cluster',
    };
    setHook({ unattributedRows: [unbound], clusterNames: [] });
    render(<HostRebootsPage />);

    expect(screen.getByText('agent-1')).toBeInTheDocument();
    expect(screen.getByText('(AgentUnbound)')).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'agent-1' })).toHaveAttribute(
      'href',
      '/k8s/ns/clusters-tenant/agent-install.openshift.io~v1beta1~Agent/agent-1',
    );
  });

  it('keeps the chain objects in a details popover', async () => {
    setHook({ mapRows: [mapSynced], clusterNames: ['tenant'] });
    render(<HostRebootsPage />);

    fireEvent.click(
      screen.getByRole('button', { name: 'Mapping details for mt1' }),
    );
    expect(await screen.findByText('Hub records that identify the tenant worker')).toBeInTheDocument();
    expect(screen.getByText('Agent-to-machine link (AgentMachine)')).toBeInTheDocument();
    expect(screen.getByText('Worker definition (Machine)')).toBeInTheDocument();
  });

  it('shows the empty state when there are no cards', () => {
    setHook({});
    render(<HostRebootsPage />);
    expect(screen.getByText('No DPU host mappings found on the hub')).toBeInTheDocument();
  });

  it('shows a spinner while loading', () => {
    setHook({ loaded: false });
    render(<HostRebootsPage />);
    expect(
      screen.getByLabelText('Loading DPU host data'),
    ).toBeInTheDocument();
  });

  it('shows a watch error', () => {
    setHook({ error: new Error('dpuhostmappings.provisioning.dpu.hcp.io is forbidden') });
    render(<HostRebootsPage />);
    expect(
      screen.getByText('Unable to load DPU host data'),
    ).toBeInTheDocument();
    expect(screen.queryByText('No DPU host mappings found on the hub')).not.toBeInTheDocument();
  });

  it('links each cluster to the ACM cluster details page', () => {
    setHook({ mapRows: [mapSynced], clusterNames: ['tenant'] });
    render(<HostRebootsPage />);
    expect(screen.getByRole('link', { name: 'tenant' })).toHaveAttribute(
      'href',
      '/multicloud/infrastructure/clusters/details/~managed-cluster/tenant/overview',
    );
  });

  it('filters rows by search text', () => {
    setHook({
      mapRows: [mapSynced, mapReboot],
      clusterNames: ['tenant'],
    });
    render(<HostRebootsPage />);

    fireEvent.change(screen.getByPlaceholderText('Search hosts'), {
      target: { value: 'nvd-srv-24' },
    });

    expect(screen.queryByText('nvd-srv-23')).not.toBeInTheDocument();
    expect(screen.getByText('nvd-srv-24')).toBeInTheDocument();
  });

  it('filters rows by cluster', () => {
    setHook({
      mapRows: [mapSynced],
      clusterNames: ['other', 'tenant'],
    });
    render(<HostRebootsPage />);

    fireEvent.change(screen.getByLabelText('Filter by cluster'), {
      target: { value: 'other' },
    });

    expect(
      screen.getByText('No DPUs match the current filters'),
    ).toBeInTheDocument();
  });

  it('filters rows by mapping bucket', () => {
    setHook({ mapRows: [mapSynced, mapUnmapped], clusterNames: ['tenant'] });
    render(<HostRebootsPage />);

    fireEvent.change(screen.getByLabelText('Filter by mapping'), {
      target: { value: 'Unresolved' },
    });

    expect(screen.queryByText('mt1')).not.toBeInTheDocument();
    expect(screen.getByText('mt2')).toBeInTheDocument();
  });

  it('keeps the selected mapping filter when its bucket disappears', () => {
    setHook({ mapRows: [mapSynced], clusterNames: ['tenant'] });
    const { rerender } = render(<HostRebootsPage />);

    fireEvent.change(screen.getByLabelText('Filter by mapping'), {
      target: { value: 'Mapped' },
    });
    expect(screen.getByLabelText('Filter by mapping')).toHaveValue('Mapped');

    // The last Mapped card becomes Unresolved. The select must keep showing
    // the selected bucket, not fall back to the "All mappings" label while
    // the React filter still hides the row.
    setHook({ mapRows: [mapUnmapped], clusterNames: ['tenant'] });
    rerender(<HostRebootsPage />);

    expect(screen.getByLabelText('Filter by mapping')).toHaveValue('Mapped');
    expect(screen.getByRole('option', { name: 'Mapped' })).toBeInTheDocument();
    expect(screen.getByText('No DPUs match the current filters')).toBeInTheDocument();
  });

  it('keeps the selected cluster filter when the cluster disappears', () => {
    setHook({ mapRows: [mapSynced], clusterNames: ['tenant'] });
    const { rerender } = render(<HostRebootsPage />);

    fireEvent.change(screen.getByLabelText('Filter by cluster'), {
      target: { value: 'tenant' },
    });
    expect(screen.getByLabelText('Filter by cluster')).toHaveValue('tenant');

    setHook({
      mapRows: [{ ...mapSynced, cluster: 'other' }],
      clusterNames: ['other'],
    });
    rerender(<HostRebootsPage />);

    expect(screen.getByLabelText('Filter by cluster')).toHaveValue('tenant');
    expect(screen.getByRole('option', { name: 'tenant' })).toBeInTheDocument();
    expect(screen.getByText('No DPUs match the current filters')).toBeInTheDocument();
  });

  it('filters rows by the displayed state', () => {
    setHook({ mapRows: [mapSynced, mapReboot], clusterNames: ['tenant'] });
    render(<HostRebootsPage />);

    fireEvent.change(screen.getByLabelText('Filter by state'), {
      target: { value: 'Reboot required' },
    });

    expect(screen.queryByText('mt1')).not.toBeInTheDocument();
    expect(screen.getByText('mt2')).toBeInTheDocument();
  });

  it('renders links for the card, the DPU and the host', () => {
    setHook({ mapRows: [mapSynced], clusterNames: ['tenant'] });
    render(<HostRebootsPage />);

    const table = screen
      .getByRole('link', { name: 'mt1' })
      .closest('table') as HTMLElement;
    // One value per cell: the mapping bucket in Status, DPF's action in State.
    expect(within(table).getAllByText('Ready')).toHaveLength(1);
    expect(within(table).getByRole('columnheader', { name: 'Maintenance state' })).toBeInTheDocument();
    expect(within(table).queryByText('Synced')).not.toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'mt1' })).toHaveAttribute(
      'href',
      `/k8s/ns/${NS}/provisioning.dpu.nvidia.com~v1alpha1~DPUDevice/mt1`,
    );
    expect(screen.getByRole('link', { name: 'dpu-1' })).toHaveAttribute(
      'href',
      `/k8s/ns/${NS}/provisioning.dpu.nvidia.com~v1alpha1~DPU/dpu-1`,
    );
    expect(screen.getByRole('link', { name: 'nvd-srv-23' })).toHaveAttribute(
      'href',
      '/k8s/ns/clusters-tenant/metal3.io~v1alpha1~BareMetalHost/nvd-srv-23',
    );
  });

  // The banners count servers, not cards. Two cards describe the same server
  // only when they resolve the same BareMetalHost (namespaced: two clusters
  // can reuse a host name). Sharing a DPUNode alone never merges them, and a
  // reboot request appears on every card of its DPUNode.
  it.each<{
    name: string;
    mapRows?: HostMapEntry[];
    unattributedRows?: HostMapEntry[];
    clusterNames?: string[];
    banner: string;
  }>([
    {
      name: 'two cards on one DPUNode once',
      mapRows: [mapReboot, mapRebootSibling],
      banner: '1 host in 1 cluster requires a reboot',
    },
    {
      name: 'one server once across two DPUNodes that resolve the same BMH',
      mapRows: [mapReboot, mapRebootSplit],
      banner: '1 host in 1 cluster requires a reboot',
    },
    {
      // The BMC reports one serial, so only one card resolves the Agent; the
      // unattributed sibling did not resolve the BMH and stands alone.
      name: 'an unattributed sibling card on the same DPUNode as its own host',
      mapRows: [mapReboot],
      unattributedRows: [withoutAgent(mapRebootSibling)],
      banner: '2 hosts in 1 cluster require a reboot (1 not attributed)',
    },
    {
      name: 'two cards on one DPUNode that resolve distinct BMHs as two hosts',
      mapRows: [
        mapReboot,
        {
          ...mapReboot,
          dpuDevice: { namespace: NS, name: 'mt5' },
          dpu: { namespace: NS, name: 'dpu-5' },
          bmh: { ...mapReboot.bmh!, name: 'nvd-srv-25' },
        },
      ],
      banner: '2 hosts in 1 cluster require a reboot',
    },
    {
      name: 'an unattributed DPUNode with two cards as two hosts',
      unattributedRows: [
        withoutAgent(mapReboot),
        withoutAgent(mapRebootSibling),
      ],
      banner: '2 hosts require a reboot (2 not attributed)',
    },
    {
      name: 'two DPUNodes without a card as two hosts',
      unattributedRows: [nodeOnly('dpu-node-a'), nodeOnly('dpu-node-b')],
      banner: '2 hosts require a reboot (2 not attributed)',
    },
    {
      name: 'two servers that reuse a host name in different clusters as two hosts',
      mapRows: [
        mapReboot,
        {
          ...mapRebootSplit,
          bmh: { ...mapRebootSplit.bmh!, namespace: 'clusters-other' },
          cluster: 'other',
        },
      ],
      clusterNames: ['other', 'tenant'],
      banner: '2 hosts in 2 clusters require a reboot',
    },
  ])('counts $name', ({ mapRows = [], unattributedRows = [], clusterNames = ['tenant'], banner }) => {
    setHook({ mapRows, unattributedRows, clusterNames });
    render(<HostRebootsPage />);
    expect(screen.getByText(banner)).toBeInTheDocument();
  });

  it('shows unattributed DPUs and counts them in the banner', () => {
    const unattributed: HostMapEntry = {
      ...mapSynced,
      dpuDevice: { namespace: NS, name: 'mt9' },
      dpu: { namespace: NS, name: 'dpu-9' },
      dpuNode: undefined,
      bmh: undefined,
      host: 'nvd-srv-99',
      agent: undefined,
      machine: undefined,
      node: undefined,
      cluster: '',
      bucket: 'Unresolved',
      reason: 'AgentMissing',
      detail: 'no Agent is linked to BareMetalHost',
      rebootRequired: true,
    };
    setHook({ unattributedRows: [unattributed], clusterNames: ['tenant'] });
    render(<HostRebootsPage />);

    expect(screen.getByText('DPUs with an unknown tenant cluster')).toBeInTheDocument();
    expect(screen.getByText('nvd-srv-99')).toBeInTheDocument();
    expect(
      screen.getByText('1 host requires a reboot (1 not attributed)'),
    ).toBeInTheDocument();
  });

  it('lists the operator message for each paused host', () => {
    const held: HostMapEntry = {
      ...mapSynced,
      holdStatus: 'True',
      holdReason: 'NodeEffectHold',
      holdDetail: 'Drain node worker-1 in cluster tenant, then release.',
    };
    setHook({ mapRows: [held], clusterNames: ['tenant'] });
    render(<HostRebootsPage />);

    expect(
      screen.getByText('1 host is paused at the node-effect hold'),
    ).toBeInTheDocument();
    expect(
      screen.getByText('nvd-srv-23: Drain node worker-1 in cluster tenant, then release.'),
    ).toBeInTheDocument();
    expect(mapTable().getByText('Provisioning on hold')).toBeInTheDocument();
    expect(screen.getByDisplayValue(RELEASE_WORKER_1)).toBeInTheDocument();
  });

  it('shows a malformed hold in the danger alert, not as a pause', () => {
    const malformed: HostMapEntry = {
      ...mapSynced,
      holdStatus: 'Unknown',
      holdReason: 'HoldError',
      holdDetail: 'cannot parse the hold annotation',
    };
    setHook({ mapRows: [malformed], clusterNames: ['tenant'] });
    render(<HostRebootsPage />);

    expect(
      screen.getByText('1 host needs attention on its node-effect hold'),
    ).toBeInTheDocument();
    expect(
      screen.getByText('nvd-srv-23: cannot parse the hold annotation'),
    ).toBeInTheDocument();
    expect(mapTable().getByText('Hold error')).toBeInTheDocument();
    expect(
      screen.queryByText(/is paused at the node-effect hold/),
    ).not.toBeInTheDocument();
  });

  it('lists each distinct hold message for one host, and repeats none', () => {
    // Three cards resolve the same BMH. Two sit on one DPUNode and share
    // its DPUNodeMaintenance; the third is on another DPUNode with its own.
    // Every distinct message shows once, identical guidance is not repeated.
    const drain1 = 'Drain node worker-1 in cluster tenant, then release.';
    const drain2 = 'Drain node worker-2 in cluster tenant, then release.';
    const held1: HostMapEntry = {
      ...mapSynced,
      holdStatus: 'True',
      holdReason: 'NodeEffectHold',
      holdDetail: drain1,
    };
    const held2: HostMapEntry = {
      ...mapSynced,
      dpuDevice: { namespace: NS, name: 'mt2' },
      dpu: { namespace: NS, name: 'dpu-2' },
      dpuNode: { namespace: NS, name: 'dpu-node-worker-2' },
      hold: { ...mapSynced.hold!, name: 'dpu-node-worker-2-hold' },
      holdStatus: 'True',
      holdReason: 'NodeEffectHold',
      holdDetail: drain2,
    };
    const held3: HostMapEntry = {
      ...held2,
      dpuDevice: { namespace: NS, name: 'mt3' },
      dpu: { namespace: NS, name: 'dpu-3' },
    };
    setHook({ mapRows: [held1, held2, held3], clusterNames: ['tenant'] });
    render(<HostRebootsPage />);

    expect(
      screen.getByText('1 host is paused at the node-effect hold'),
    ).toBeInTheDocument();
    expect(screen.getAllByText(`nvd-srv-23: ${drain1}`)).toHaveLength(1);
    expect(screen.getAllByText(`nvd-srv-23: ${drain2}`)).toHaveLength(1);
    // Both hold objects are linked, so both release commands are offered.
    expect(screen.getByDisplayValue(RELEASE_WORKER_1)).toBeInTheDocument();
    expect(
      screen.getByDisplayValue(
        `oc annotate dpunodemaintenance -n ${NS} dpu-node-worker-2-hold ` +
        'provisioning.dpu.nvidia.com/wait-for-external-nodeeffect=false --overwrite',
      ),
    ).toBeInTheDocument();
  });

  it('keeps the paused and danger banners apart when one host has both holds', () => {
    // Two cards resolve the same BMH: one is paused at its hold, the other's
    // hold annotation is malformed. Each banner lists only its own rows, so
    // the malformed hold never borrows the paused banner, and the pause
    // never leaks into the danger banner.
    const drain1 = 'Drain node worker-1 in cluster tenant, then release.';
    const paused: HostMapEntry = {
      ...mapSynced,
      holdStatus: 'True',
      holdReason: 'NodeEffectHold',
      holdDetail: drain1,
    };
    const malformed: HostMapEntry = {
      ...mapSynced,
      dpuDevice: { namespace: NS, name: 'mt2' },
      dpu: { namespace: NS, name: 'dpu-2' },
      dpuNode: { namespace: NS, name: 'dpu-node-worker-2' },
      hold: { ...mapSynced.hold!, name: 'dpu-node-worker-2-hold' },
      holdStatus: 'Unknown',
      holdReason: 'HoldError',
      holdDetail: 'cannot parse the hold annotation',
    };
    const RELEASE_WORKER_2 =
      `oc annotate dpunodemaintenance -n ${NS} dpu-node-worker-2-hold ` +
      'provisioning.dpu.nvidia.com/wait-for-external-nodeeffect=false --overwrite';
    setHook({ mapRows: [paused, malformed], clusterNames: ['tenant'] });
    render(<HostRebootsPage />);

    const pausedAlert = screen
      .getByText('1 host is paused at the node-effect hold')
      .closest('.pf-v6-c-alert') as HTMLElement;
    expect(
      within(pausedAlert).getByText(`nvd-srv-23: ${drain1}`),
    ).toBeInTheDocument();
    expect(within(pausedAlert).getByDisplayValue(RELEASE_WORKER_1)).toBeInTheDocument();
    expect(within(pausedAlert).queryByText(/cannot parse/)).not.toBeInTheDocument();
    // Only the paused row's hold gets a release command.
    expect(within(pausedAlert).queryByDisplayValue(RELEASE_WORKER_2)).not.toBeInTheDocument();

    const dangerAlert = screen
      .getByText('1 host needs attention on its node-effect hold')
      .closest('.pf-v6-c-alert') as HTMLElement;
    expect(
      within(dangerAlert).getByText('nvd-srv-23: cannot parse the hold annotation'),
    ).toBeInTheDocument();
    expect(within(dangerAlert).queryByText(drain1)).not.toBeInTheDocument();
    // A malformed hold is not a confirmed pause: no release command here.
    expect(within(dangerAlert).queryByDisplayValue(RELEASE_WORKER_1)).not.toBeInTheDocument();
    expect(within(dangerAlert).queryByDisplayValue(RELEASE_WORKER_2)).not.toBeInTheDocument();
  });

  it('does not compose its own drain target', () => {
    // The operator words the guidance for the mapping reason; the page
    // shows it verbatim and never names a Node itself.
    const message =
      'The host is not bound to a tenant cluster; a host with no OS has nothing to drain.';
    const held: HostMapEntry = {
      ...withoutAgent(mapReboot),
      host: 'nvd-srv-24',
      holdStatus: 'True',
      holdReason: 'NodeEffectHold',
      holdDetail: message,
    };
    setHook({ unattributedRows: [held], clusterNames: ['tenant'] });
    render(<HostRebootsPage />);

    // The row resolved no BMH, so it is not labeled as a known host.
    expect(screen.getByText(`device mt2: ${message}`)).toBeInTheDocument();
    expect(screen.queryByText(/drain node/)).not.toBeInTheDocument();
  });

  it('shows the reprovision notice for an outdated card', () => {
    const outdated: HostMapEntry = { ...mapSynced, reprovisionPending: true };
    setHook({ mapRows: [outdated], clusterNames: ['tenant'] });
    render(<HostRebootsPage />);

    expect(
      screen.getByText('1 host in 1 cluster requires an outdated DPU; drain before the DPU is deleted'),
    ).toBeInTheDocument();
    expect(mapTable().getByText('Reprovision pending')).toBeInTheDocument();
  });

  it('shows the DPU phase as the status', () => {
    const installing: HostMapEntry = { ...mapSynced, dpuPhase: 'OS Installing' };
    setHook({ mapRows: [installing], clusterNames: ['tenant'] });
    render(<HostRebootsPage />);

    const table = screen
      .getByRole('link', { name: 'mt1' })
      .closest('table') as HTMLElement;
    expect(within(table).getByText('OS Installing')).toBeInTheDocument();
    expect(within(table).queryByText('Mapped')).not.toBeInTheDocument();
  });

  it('keeps the phase and adds the mapping problem as a second line', () => {
    // DPF's state stays true whatever attribution says; the mapping problem
    // is what has to be fixed and sits under it.
    const broken: HostMapEntry = {
      ...mapSynced,
      bucket: 'Unresolved',
      reason: 'AgentMissing',
    };
    setHook({ mapRows: [broken], clusterNames: ['tenant'] });
    render(<HostRebootsPage />);

    expect(mapTable().getByText('Ready')).toBeInTheDocument();
    expect(mapTable().getByText('Unresolved: AgentMissing')).toBeInTheDocument();
  });

  it('keeps a reboot visible when the mapping is Ready', () => {
    const rebooted: HostMapEntry = { ...mapSynced, rebootRequired: true };
    setHook({ mapRows: [rebooted], clusterNames: ['tenant'] });
    render(<HostRebootsPage />);

    expect(
      screen.getByText('1 host in 1 cluster requires a reboot'),
    ).toBeInTheDocument();
    expect(mapTable().getByText('Reboot required')).toBeInTheDocument();
  });

  it('keeps a reboot visible when the mapping is broken', () => {
    // A reboot request on an unresolved row still shows: the signals are
    // independent.
    const rebooted: HostMapEntry = {
      ...withoutAgent(mapReboot),
      rebootRequired: true,
    };
    setHook({ unattributedRows: [rebooted], clusterNames: [] });
    render(<HostRebootsPage />);

    expect(
      screen.getByText('1 host requires a reboot (1 not attributed)'),
    ).toBeInTheDocument();
    expect(mapTable().getByText('Reboot required')).toBeInTheDocument();
  });
});
