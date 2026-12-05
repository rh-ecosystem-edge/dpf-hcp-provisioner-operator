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
import { HostRebootsPage } from './HostRebootsPage';

const hook = useHostReboots as jest.Mock;

type HookState = {
  mapRows?: HostMapEntry[];
  unattributedRows?: HostMapEntry[];
  maps?: ClusterHostMap[];
  clusterNames?: string[];
  observedAt?: string;
  apiError?: string | null;
  mapWarning?: string | null;
  loaded?: boolean;
};

function setHook(overrides: HookState) {
  hook.mockReturnValue({
    mapRows: [],
    unattributedRows: [],
    maps: [],
    clusterNames: [],
    observedAt: undefined,
    apiError: null,
    mapWarning: null,
    loaded: true,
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
  status: 'Ready',
  reason: 'Synced',
};

const mapReboot: HostMapEntry = {
  ...mapSynced,
  dpu: { namespace: 'dpf-operator-system', name: 'dpu-2' },
  dpuNode: { namespace: 'dpf-operator-system', name: 'dpu-node-worker-2' },
  bmh: { namespace: 'clusters-tenant', name: 'nvd-srv-24' },
  agent: { namespace: 'clusters-tenant', name: 'agent-2' },
  node: 'worker-2',
  status: 'Ready',
  rebootRequired: true,
};

const mapUnmapped: HostMapEntry = {
  ...mapReboot,
  status: 'Unresolved',
  reason: 'Unmapped',
  rebootRequired: false,
};

describe('HostRebootsPage', () => {
  it('renders the host reboot table', () => {
    setHook({ mapRows: [mapSynced, mapReboot], clusterNames: ['tenant'] });
    render(<HostRebootsPage />);

    expect(screen.getByText('nvd-srv-23')).toBeInTheDocument();
    expect(screen.getByText('worker-1')).toBeInTheDocument();
    expect(screen.getByText('agent-1')).toBeInTheDocument();
    expect(screen.getByText('dpu-node-worker-1')).toBeInTheDocument();
    expect(screen.getByText('Reboot required')).toBeInTheDocument();
    expect(
      screen.getByText('1 host in 1 cluster requires a reboot'),
    ).toBeInTheDocument();
  });

  it('shows the empty state when nothing requires a reboot', () => {
    setHook({});
    render(<HostRebootsPage />);
    expect(screen.getByText('No hosts require a reboot')).toBeInTheDocument();
  });

  it('shows a spinner while loading', () => {
    setHook({ loaded: false });
    render(<HostRebootsPage />);
    expect(
      screen.getByLabelText('Loading host reboot data'),
    ).toBeInTheDocument();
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

  it('filters mapping rows by status', () => {
    setHook({ mapRows: [mapSynced, mapUnmapped], clusterNames: ['tenant'] });
    render(<HostRebootsPage />);

    fireEvent.change(screen.getByLabelText('Filter by status'), {
      target: { value: 'Unresolved' },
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
    expect(within(table).getAllByText('Ready')).toHaveLength(1);
    // The specific state is shown under the bucket.
    expect(within(table).getByText('Synced')).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'dpu-1' })).toHaveAttribute(
      'href',
      '/k8s/ns/dpf-operator-system/provisioning.dpu.nvidia.com~v1alpha1~DPU/dpu-1',
    );
    expect(screen.getByRole('link', { name: 'nvd-srv-23' })).toHaveAttribute(
      'href',
      '/k8s/ns/clusters-tenant/metal3.io~v1alpha1~BareMetalHost/nvd-srv-23',
    );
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

  it('warns when the live API is unavailable and shows no stale rows', () => {
    setHook({
      apiError: '503 Service Unavailable',
      clusterNames: ['other'],
    });
    render(<HostRebootsPage />);
    expect(screen.getByText('Live mapping unavailable')).toBeInTheDocument();
    expect(screen.getByText(/503 Service Unavailable/)).toBeInTheDocument();
    expect(screen.queryByText('nvd-srv-23')).not.toBeInTheDocument();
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
      status: 'Unresolved',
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
      status: 'Unmapped',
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

  it('keeps a reboot visible when the mapping is Ready', () => {
    const rebooted: HostMapEntry = {
      ...mapSynced,
      rebootRequired: true,
    };
    setHook({ mapRows: [rebooted], clusterNames: ['tenant'] });
    render(<HostRebootsPage />);

    expect(
      screen.getByText('1 host in 1 cluster requires a reboot'),
    ).toBeInTheDocument();
    expect(screen.getByText('Reboot required')).toBeInTheDocument();
  });

  it('counts two DPUs on one host once when the BMH is gone but the Node is known', () => {
    const withoutBMH = (name: string): HostMapEntry => ({
      ...mapReboot,
      dpu: { namespace: 'dpf-operator-system', name },
      bmh: undefined,
      host: 'nvd-srv-24',
      node: 'worker-2',
    });
    setHook({
      mapRows: [withoutBMH('dpu-2'), withoutBMH('dpu-3')],
      clusterNames: ['tenant'],
    });
    render(<HostRebootsPage />);

    expect(
      screen.getByText('1 host in 1 cluster requires a reboot'),
    ).toBeInTheDocument();
  });

  it('counts two DPUs on one host once when only the host name is known', () => {
    const withoutBMH = (name: string): HostMapEntry => ({
      ...mapReboot,
      dpu: { namespace: 'dpf-operator-system', name },
      bmh: undefined,
      host: 'nvd-srv-24',
      node: undefined,
    });
    setHook({
      mapRows: [withoutBMH('dpu-2'), withoutBMH('dpu-3')],
      clusterNames: ['tenant'],
    });
    render(<HostRebootsPage />);

    expect(
      screen.getByText('1 host in 1 cluster requires a reboot'),
    ).toBeInTheDocument();
  });

  it('warns about dropped map entries without claiming the map is unavailable', () => {
    setHook({
      mapRows: [mapSynced],
      mapWarning: 'invalid hosts response: dropped 1 malformed entry',
      clusterNames: ['tenant'],
    });
    render(<HostRebootsPage />);

    expect(
      screen.getByText('Some host map entries could not be read'),
    ).toBeInTheDocument();
    expect(
      screen.queryByText('Live mapping unavailable'),
    ).not.toBeInTheDocument();
  });
});
