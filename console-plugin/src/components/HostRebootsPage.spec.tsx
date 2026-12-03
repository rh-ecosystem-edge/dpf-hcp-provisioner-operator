import { render, screen, fireEvent } from '@testing-library/react';
import type { ReactNode } from 'react';

jest.mock('../hooks/useHostReboots', () => ({
  useHostReboots: jest.fn(),
}));

jest.mock('@openshift-console/dynamic-plugin-sdk', () => ({
  DocumentTitle: ({ children }: { children: ReactNode }) => <>{children}</>,
  ListPageHeader: ({ title }: { title: string }) => <h1>{title}</h1>,
}));

import { useHostReboots } from '../hooks/useHostReboots';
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
  invalidRows?: InvalidRow[];
  parseErrors?: Array<{ cluster: string; error: string }>;
  clusterNames?: string[];
  loaded?: boolean;
  error?: Error | null;
}) {
  hook.mockReturnValue({
    rows: [],
    invalidRows: [],
    parseErrors: [],
    clusterNames: [],
    loaded: true,
    error: null,
    ...overrides,
  });
}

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
});
