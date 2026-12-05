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
import type { ClusterHostMap, HostMapEntry } from '../hostmap';
import type { HostRow, InvalidRow } from '../types';
import { HostRebootsPage } from './HostRebootsPage';

const hook = useHostReboots as jest.Mock;

const since = new Date(Date.now() - 2 * 60 * 60 * 1000).toISOString();

function hostRow(overrides: Partial<HostRow> = {}): HostRow {
  return {
    bmh: { namespace: 'clusters-tenant', name: 'nvd-srv-23' },
    node: 'worker-1',
    agent: { namespace: 'clusters-tenant', name: 'agent-1' },
    dpuNodes: [{ namespace: 'dpf-operator-system', name: 'dpu-node-worker-1' }],
    dpuDevices: ['dpu-1'],
    method: 'external',
    since,
    cluster: 'tenant',
    ...overrides,
  };
}

function setHook(overrides: {
  rows?: HostRow[];
  mapRows?: HostMapEntry[];
  unattributedRows?: HostMapEntry[];
  maps?: ClusterHostMap[];
  observedAt?: string;
  apiError?: string | null;
  invalidRows?: InvalidRow[];
  parseErrors?: Array<{ cluster: string; error: string }>;
  clusterNames?: string[];
  loaded?: boolean;
  error?: Error | null;
}) {
  hook.mockReturnValue({
    rows: [],
    mapRows: [],
    unattributedRows: [],
    maps: [],
    observedAt: undefined,
    apiError: null,
    invalidRows: [],
    parseErrors: [],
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
  bmh: { namespace: 'clusters-tenant', name: 'nvd-srv-23' },
  agent: { namespace: 'clusters-tenant', name: 'agent-1' },
  machine: { namespace: 'clusters-tenant', name: 'machine-1' },
  node: 'worker-1',
  cluster: 'tenant',
  status: 'Synced',
};

const mapReboot: HostMapEntry = {
  ...mapSynced,
  dpu: { namespace: 'dpf-operator-system', name: 'dpu-2' },
  dpuNode: { namespace: 'dpf-operator-system', name: 'dpu-node-worker-2' },
  bmh: { namespace: 'clusters-tenant', name: 'nvd-srv-24' },
  status: 'RebootRequired',
};

const twoRows = [
  hostRow(),
  hostRow({
    bmh: { namespace: 'clusters-tenant', name: 'nvd-srv-24' },
    node: 'worker-2',
    agent: { namespace: 'clusters-tenant', name: 'agent-2' },
    dpuNodes: [{ namespace: 'dpf-operator-system', name: 'dpu-node-worker-2' }],
  }),
];

describe('HostRebootsPage', () => {
  it('renders the host reboot table', () => {
    setHook({ rows: twoRows, clusterNames: ['tenant'] });
    render(<HostRebootsPage />);

    expect(screen.getByText('nvd-srv-23')).toBeInTheDocument();
    expect(screen.getByText('worker-1')).toBeInTheDocument();
    expect(screen.getByText('agent-1')).toBeInTheDocument();
    expect(screen.getByText('dpu-node-worker-1')).toBeInTheDocument();
    expect(screen.getAllByText('external')).toHaveLength(2);
    expect(screen.getAllByText('2 hours ago')).toHaveLength(2);
    expect(
      screen.getByText('2 hosts in 1 cluster require a reboot'),
    ).toBeInTheDocument();
  });

  it('shows the empty state when nothing requires a reboot', () => {
    setHook({});
    render(<HostRebootsPage />);
    expect(screen.getByText('No hosts require a reboot')).toBeInTheDocument();
  });

  it('shows the watch error', () => {
    setHook({ error: new Error('forbidden') });
    render(<HostRebootsPage />);
    expect(
      screen.getByText('Unable to load host reboot data'),
    ).toBeInTheDocument();
  });

  it('does not keep a spinner after the watch fails', () => {
    setHook({ error: new Error('forbidden'), loaded: false });
    render(<HostRebootsPage />);
    expect(
      screen.queryByLabelText('Loading host reboot data'),
    ).not.toBeInTheDocument();
  });

  it('links each cluster to the ACM cluster details page', () => {
    setHook({ rows: twoRows, clusterNames: ['tenant'] });
    render(<HostRebootsPage />);
    expect(
      screen.getAllByRole('link', { name: 'tenant' })[0],
    ).toHaveAttribute(
      'href',
      '/multicloud/infrastructure/clusters/details/~managed-cluster/tenant/overview',
    );
  });

  it('names clusters whose annotation could not be read', () => {
    setHook({
      parseErrors: [{ cluster: 'broken', error: 'invalid reboot record' }],
    });
    render(<HostRebootsPage />);
    expect(screen.getByText(/broken/)).toBeInTheDocument();
  });

  it('filters rows by search text', () => {
    setHook({ rows: twoRows, clusterNames: ['tenant'] });
    render(<HostRebootsPage />);

    fireEvent.change(screen.getByPlaceholderText('Search hosts'), {
      target: { value: 'nvd-srv-24' },
    });

    expect(screen.queryByText('nvd-srv-23')).not.toBeInTheDocument();
    expect(screen.getByText('nvd-srv-24')).toBeInTheDocument();
  });

  it('filters rows by cluster', () => {
    setHook({ rows: twoRows, clusterNames: ['other', 'tenant'] });
    render(<HostRebootsPage />);

    fireEvent.change(screen.getByLabelText('Filter by cluster'), {
      target: { value: 'other' },
    });

    expect(screen.getByText('No hosts match the current filters')).toBeInTheDocument();
  });

  it('renders the full DPU mapping with links and statuses', () => {
    setHook({ mapRows: [mapSynced, mapReboot], clusterNames: ['tenant'] });
    render(<HostRebootsPage />);

    const table = screen
      .getByRole('link', { name: 'dpu-1' })
      .closest('table') as HTMLElement;
    expect(within(table).getByText('Synced')).toBeInTheDocument();
    expect(within(table).getByText('RebootRequired')).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'dpu-1' })).toHaveAttribute(
      'href',
      '/k8s/ns/dpf-operator-system/provisioning.dpu.nvidia.com~v1alpha1~DPU/dpu-1',
    );
    expect(screen.getByRole('link', { name: 'nvd-srv-23' })).toHaveAttribute(
      'href',
      '/k8s/ns/clusters-tenant/metal3.io~v1alpha1~BareMetalHost/nvd-srv-23',
    );
    expect(
      screen.getByText('1 host in 1 cluster requires a reboot'),
    ).toBeInTheDocument();
  });

  it('filters mapping rows by status', () => {
    setHook({ mapRows: [mapSynced, mapReboot], clusterNames: ['tenant'] });
    render(<HostRebootsPage />);

    fireEvent.change(screen.getByLabelText('Filter by status'), {
      target: { value: 'RebootRequired' },
    });

    expect(screen.queryByText('dpu-1')).not.toBeInTheDocument();
    expect(screen.getByText('dpu-2')).toBeInTheDocument();
  });

  it('keeps reboot rows from clusters that have no map', () => {
    setHook({
      mapRows: [mapReboot],
      rows: [
        hostRow({
          cluster: 'other',
          bmh: { namespace: 'clusters-other', name: 'nvd-srv-99' },
          node: 'worker-9',
          agent: { namespace: 'clusters-other', name: 'agent-9' },
          dpuNodes: [{ namespace: 'other', name: 'dpu-node-worker-9' }],
        }),
      ],
      clusterNames: ['other', 'tenant'],
    });
    render(<HostRebootsPage />);

    expect(screen.getByText('nvd-srv-99')).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'dpu-2' })).toBeInTheDocument();
    expect(
      screen.getByText('2 hosts in 2 clusters require a reboot'),
    ).toBeInTheDocument();
  });

  it('counts two DPUs on one host once', () => {
    setHook({
      mapRows: [
        mapReboot,
        {
          ...mapReboot,
          dpu: { namespace: 'dpf-operator-system', name: 'dpu-3' },
          dpuNode: { namespace: 'dpf-operator-system', name: 'dpu-node-worker-3' },
        },
      ],
      clusterNames: ['tenant'],
    });
    render(<HostRebootsPage />);
    expect(
      screen.getByText('1 host in 1 cluster requires a reboot'),
    ).toBeInTheDocument();
  });

  it('warns when the live API is unavailable', () => {
    setHook({
      rows: [hostRow({ cluster: 'other' })],
      mapRows: [],
      apiError: '503 Service Unavailable',
      clusterNames: ['other'],
    });
    render(<HostRebootsPage />);
    expect(screen.getByText('Live mapping unavailable')).toBeInTheDocument();
    expect(screen.getByText(/503 Service Unavailable/)).toBeInTheDocument();
    // The fallback record is still rendered.
    expect(screen.getByText('nvd-srv-23')).toBeInTheDocument();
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
      status: 'AgentMissing',
      mappingStatus: 'AgentMissing',
      rebootRequired: true,
      reason: 'no Agent is linked to BareMetalHost',
    };
    setHook({ unattributedRows: [unattributed], clusterNames: ['tenant'] });
    render(<HostRebootsPage />);

    expect(screen.getByText('Unattributed DPUs')).toBeInTheDocument();
    expect(screen.getByText('nvd-srv-99')).toBeInTheDocument();
    expect(
      screen.getByText('1 host requires a reboot (1 not attributed)'),
    ).toBeInTheDocument();
  });

  it('counts two DPUNodes without a DPU as two hosts', () => {
    const nodeOnly = (name: string): HostMapEntry => ({
      ...mapSynced,
      dpu: undefined,
      dpuNode: { namespace: 'dpf-operator-system', name },
      serial: undefined,
      bmh: undefined,
      host: undefined,
      agent: undefined,
      machine: undefined,
      node: undefined,
      cluster: '',
      status: 'RebootRequired',
      mappingStatus: 'Unmapped',
      rebootRequired: true,
    });
    setHook({
      unattributedRows: [nodeOnly('dpu-node-a'), nodeOnly('dpu-node-b')],
      clusterNames: ['tenant'],
    });
    render(<HostRebootsPage />);

    expect(
      screen.getByText('2 hosts require a reboot (2 not attributed)'),
    ).toBeInTheDocument();
  });

  it('keeps a reboot visible when the mapping status is Synced', () => {
    const rebooted: HostMapEntry = {
      ...mapSynced,
      rebootRequired: true,
      status: 'Synced',
      mappingStatus: 'Synced',
    };
    setHook({ mapRows: [rebooted], clusterNames: ['tenant'] });
    render(<HostRebootsPage />);

    expect(
      screen.getByText('1 host in 1 cluster requires a reboot'),
    ).toBeInTheDocument();
    expect(screen.getByText('Reboot required')).toBeInTheDocument();
  });
});
