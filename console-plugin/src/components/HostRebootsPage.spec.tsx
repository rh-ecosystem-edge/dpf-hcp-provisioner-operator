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

const mapSynced: HostMapEntry = {
  dpu: { namespace: 'dpf-operator-system', name: 'dpu-1' },
  dpuNode: { namespace: 'dpf-operator-system', name: 'dpu-node-worker-1' },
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
    namespace: 'dpf-operator-system',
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
  dpu: { namespace: 'dpf-operator-system', name: 'dpu-2' },
  dpuNode: { namespace: 'dpf-operator-system', name: 'dpu-node-worker-2' },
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

// A second DPU on mapReboot's DPUNode.
const mapRebootSibling: HostMapEntry = {
  ...mapReboot,
  dpu: { namespace: 'dpf-operator-system', name: 'dpu-3' },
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

// A live DPUNode with no DPU object.
const nodeOnly = (name: string): HostMapEntry => ({
  ...withoutAgent(mapReboot),
  dpu: undefined,
  dpuNode: { namespace: 'dpf-operator-system', name },
  serial: undefined,
});

// The first (attributed) table. Filter options repeat the State texts, so
// label assertions are scoped to the table.
const mapTable = () => within(screen.getAllByLabelText('DPU host mapping')[0]);

const RELEASE_WORKER_1 =
  'oc annotate dpunodemaintenance -n dpf-operator-system dpu-node-worker-1-hold ' +
  'provisioning.dpu.nvidia.com/wait-for-external-nodeeffect=false --overwrite';

describe('HostRebootsPage', () => {
  it('renders the host reboot table', () => {
    setHook({ mapRows: [mapSynced, mapReboot], clusterNames: ['tenant'] });
    render(<HostRebootsPage />);

    expect(screen.getByText('nvd-srv-23')).toBeInTheDocument();
    expect(screen.getByText('worker-1')).toBeInTheDocument();
    expect(screen.getByText('dpu-node-worker-1')).toBeInTheDocument();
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
      screen.getByRole('button', { name: 'Mapping details for dpu-1' }),
    );
    expect(await screen.findByText('Mapping details')).toBeInTheDocument();
    expect(screen.getByText('AgentMachine')).toBeInTheDocument();
    expect(screen.getByText('Machine')).toBeInTheDocument();
  });

  it('shows the empty state when nothing requires a reboot', () => {
    setHook({});
    render(<HostRebootsPage />);
    expect(screen.getByText('No hosts need a drain or a reboot')).toBeInTheDocument();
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
    expect(
      screen.queryByText('No hosts need a drain or a reboot'),
    ).not.toBeInTheDocument();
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

    expect(screen.queryByText('dpu-1')).not.toBeInTheDocument();
    expect(screen.getByText('dpu-2')).toBeInTheDocument();
  });

  it('filters rows by the displayed state', () => {
    setHook({ mapRows: [mapSynced, mapReboot], clusterNames: ['tenant'] });
    render(<HostRebootsPage />);

    fireEvent.change(screen.getByLabelText('Filter by state'), {
      target: { value: 'Reboot required' },
    });

    expect(screen.queryByText('dpu-1')).not.toBeInTheDocument();
    expect(screen.getByText('dpu-2')).toBeInTheDocument();
  });

  it('renders links for the DPU and the host', () => {
    setHook({ mapRows: [mapSynced], clusterNames: ['tenant'] });
    render(<HostRebootsPage />);

    const table = screen
      .getByRole('link', { name: 'dpu-1' })
      .closest('table') as HTMLElement;
    // One value per cell: the mapping bucket in Status, DPF's action in State.
    expect(within(table).getAllByText('Ready')).toHaveLength(1);
    expect(within(table).getByRole('columnheader', { name: 'State' })).toBeInTheDocument();
    expect(within(table).queryByText('Synced')).not.toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'dpu-1' })).toHaveAttribute(
      'href',
      '/k8s/ns/dpf-operator-system/provisioning.dpu.nvidia.com~v1alpha1~DPU/dpu-1',
    );
    expect(screen.getByRole('link', { name: 'nvd-srv-23' })).toHaveAttribute(
      'href',
      '/k8s/ns/clusters-tenant/metal3.io~v1alpha1~BareMetalHost/nvd-srv-23',
    );
  });

  // A reboot request belongs to the DPUNode, so every DPU row of it carries
  // the flag: the banner counts the DPUNode once. Rows without a DPUNode fall
  // back to the Agent, Node, BMH or host name they resolve.
  it.each<{
    name: string;
    mapRows?: HostMapEntry[];
    unattributedRows?: HostMapEntry[];
    banner: string;
  }>([
    {
      name: 'two DPUs on one DPUNode once',
      mapRows: [mapReboot, mapRebootSibling],
      banner: '1 host in 1 cluster requires a reboot',
    },
    {
      // The BMC reports one serial, so only one DPU resolves the Agent.
      name: 'a DPUNode once in its cluster when a sibling DPU is unattributed',
      mapRows: [mapReboot],
      unattributedRows: [withoutAgent(mapRebootSibling)],
      banner: '1 host in 1 cluster requires a reboot',
    },
    {
      name: 'an unattributed DPUNode with two DPUs once',
      unattributedRows: [
        withoutAgent(mapReboot),
        withoutAgent(mapRebootSibling),
      ],
      banner: '1 host requires a reboot (1 not attributed)',
    },
    {
      name: 'two DPUNodes without a DPU as two hosts',
      unattributedRows: [nodeOnly('dpu-node-a'), nodeOnly('dpu-node-b')],
      banner: '2 hosts require a reboot (2 not attributed)',
    },
  ])('counts $name', ({ mapRows = [], unattributedRows = [], banner }) => {
    setHook({ mapRows, unattributedRows, clusterNames: ['tenant'] });
    render(<HostRebootsPage />);
    expect(screen.getByText(banner)).toBeInTheDocument();
  });

  it('shows unattributed DPUs and counts them in the banner', () => {
    const unattributed: HostMapEntry = {
      ...mapSynced,
      dpu: { namespace: 'dpf-operator-system', name: 'dpu-9' },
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

    expect(screen.getByText('Unattributed DPUs')).toBeInTheDocument();
    expect(screen.getByText('nvd-srv-99')).toBeInTheDocument();
    expect(
      screen.getByText('1 host requires a reboot (1 not attributed)'),
    ).toBeInTheDocument();
  });

  it('lists the controller message for each held host', () => {
    const held: HostMapEntry = {
      ...mapSynced,
      drainRequired: true,
      drainReason: 'NodeEffectHold',
      drainDetail: 'Drain node worker-1 in cluster tenant, then release.',
    };
    setHook({ mapRows: [held], clusterNames: ['tenant'] });
    render(<HostRebootsPage />);

    expect(
      screen.getByText('1 host is held at the node-effect hold'),
    ).toBeInTheDocument();
    expect(
      screen.getByText('nvd-srv-23: Drain node worker-1 in cluster tenant, then release.'),
    ).toBeInTheDocument();
    expect(mapTable().getByText('Drain required')).toBeInTheDocument();
    expect(screen.getByDisplayValue(RELEASE_WORKER_1)).toBeInTheDocument();
  });

  it('does not compose its own drain target', () => {
    // The controller words the guidance for the mapping reason; the page
    // shows it verbatim and never names a Node itself.
    const message =
      'The host is not bound to a tenant cluster; a host with no OS has nothing to drain.';
    const held: HostMapEntry = {
      ...withoutAgent(mapReboot),
      host: 'nvd-srv-24',
      drainRequired: true,
      drainReason: 'NodeEffectHold',
      drainDetail: message,
    };
    setHook({ unattributedRows: [held], clusterNames: ['tenant'] });
    render(<HostRebootsPage />);

    expect(screen.getByText(`nvd-srv-24: ${message}`)).toBeInTheDocument();
    expect(screen.queryByText(/drain node/)).not.toBeInTheDocument();
  });

  it('shows the reprovision notice for an outdated DPU', () => {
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
      .getByRole('link', { name: 'dpu-1' })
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
});
