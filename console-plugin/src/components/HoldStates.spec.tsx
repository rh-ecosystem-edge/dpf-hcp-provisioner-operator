import { render, screen, within } from '@testing-library/react';
import type { ReactNode } from 'react';

jest.mock('../hooks/useHostReboots', () => ({
  useHostReboots: jest.fn(),
}));

jest.mock('@openshift-console/dynamic-plugin-sdk', () => ({
  DocumentTitle: ({ children }: { children: ReactNode }) => <>{children}</>,
  ListPageHeader: ({ title }: { title: string }) => <h1>{title}</h1>,
}));

import { useHostReboots } from '../hooks/useHostReboots';
import {
  isReleasable,
  rowFromMapping,
  rowState,
  STATE,
  type DPUHostMapping,
  type HostMapEntry,
  type MappingCondition,
} from '../hostmap';
import { holdReleaseCommand } from '../links';
import { HostMapTable } from './HostMapTable';
import { HostRebootsPage } from './HostRebootsPage';

const hook = useHostReboots as jest.Mock;
const NS = 'dpf-operator-system';

type Spec = {
  node: string;
  mapped?: [MappingCondition['status'], string];
  drain?: [MappingCondition['status'], string, string?];
  reboot?: boolean;
  outdated?: boolean;
  phase?: string;
};

// A DPUHostMapping as the operator writes it. Rows in these specs are always
// built from it through rowFromMapping, never by hand.
function mapping(spec: Spec): DPUHostMapping {
  const [mappedStatus, mappedReason] = spec.mapped ?? ['True', 'Synced'];
  const conditions: MappingCondition[] = [
    { type: 'Mapped', status: mappedStatus, reason: mappedReason, message: `mapping ${mappedReason}` },
    {
      type: 'RebootRequired',
      status: spec.reboot ? 'True' : 'False',
      reason: spec.reboot ? 'ExternalRebootRequested' : 'NoRebootRequested',
    },
    {
      type: 'ReprovisionPending',
      status: spec.outdated ? 'True' : 'False',
      reason: spec.outdated ? 'OutdatedBFB' : 'UpToDate',
      message: spec.outdated ? 'DPU template has changed.' : undefined,
    },
  ];
  if (spec.drain) {
    const [status, reason, message] = spec.drain;
    conditions.push({ type: 'DrainRequired', status, reason, message: message ?? `hold ${reason}` });
  } else {
    conditions.push({ type: 'DrainRequired', status: 'False', reason: 'NoHold' });
  }
  const synced = mappedReason === 'Synced';
  return {
    metadata: { namespace: NS, name: `${spec.node}-mt1` },
    spec: { dpuName: `${spec.node}-mt1`, dpuNodeName: spec.node },
    status: {
      cluster: synced ? 'tenant' : '',
      host: `host-${spec.node}`,
      node: synced ? `worker-${spec.node}` : undefined,
      dpuPhase: spec.phase ?? 'Ready',
      holdRef: spec.drain
        ? { apiVersion: 'provisioning.dpu.nvidia.com/v1alpha1', kind: 'DPUNodeMaintenance', namespace: NS, name: `${spec.node}-hold` }
        : undefined,
      conditions,
    },
  };
}

function row(spec: Spec): HostMapEntry {
  const built = rowFromMapping(mapping(spec));
  if (!built) {
    throw new Error('rowFromMapping dropped the mapping');
  }
  return built;
}

const cases: { name: string; spec: Spec; state: string | null; color?: string; command: boolean }[] = [
  { name: 'skipped', spec: { node: 'n1', drain: ['False', 'HoldSkipped'] }, state: STATE.holdSkipped, color: 'red', command: false },
  { name: 'error', spec: { node: 'n2', drain: ['True', 'HoldError'] }, state: STATE.holdError, color: 'red', command: true },
  { name: 'deleting', spec: { node: 'n3', drain: ['False', 'HoldDeleting'] }, state: STATE.holdDeleting, color: 'red', command: false },
  { name: 'armed', spec: { node: 'n4', drain: ['True', 'NodeEffectHold'] }, state: STATE.drain, color: 'blue', command: true },
  { name: 'reboot', spec: { node: 'n5', reboot: true }, state: STATE.reboot, color: 'orange', command: false },
  { name: 'outdated', spec: { node: 'n6', outdated: true }, state: STATE.reprovision, color: 'grey', command: false },
  { name: 'released', spec: { node: 'n7', drain: ['False', 'HoldReleased'] }, state: STATE.holdReleased, color: 'blue', command: false },
  { name: 'pending', spec: { node: 'n8', drain: ['False', 'HoldPending'] }, state: STATE.holdPending, color: 'grey', command: false },
  { name: 'no hold', spec: { node: 'n9' }, state: null, command: false },
];

describe('row State from DPUHostMapping', () => {
  it.each(cases)('$name shows $state', ({ spec, state, color, command }) => {
    const built = row(spec);
    expect(rowState(built)?.text ?? null).toBe(state);
    // The unsafe hold states are the red ones.
    expect(rowState(built)?.color).toBe(color);
    expect(isReleasable(built)).toBe(command);
  });

  it('keeps one State per row by precedence', () => {
    // An armed hold on an outdated DPU that DPF also wants rebooted shows the
    // hold; a danger hold wins over everything.
    expect(rowState(row({ node: 'a', drain: ['True', 'NodeEffectHold'], reboot: true, outdated: true }))?.text).toBe(STATE.drain);
    expect(rowState(row({ node: 'b', drain: ['False', 'HoldSkipped'], reboot: true }))?.text).toBe(STATE.holdSkipped);
    expect(rowState(row({ node: 'c', drain: ['False', 'HoldReleased'], outdated: true }))?.text).toBe(STATE.reprovision);
  });

  it('renders every State in the table', () => {
    render(<HostMapTable rows={cases.map(({ spec }) => row(spec))} />);
    for (const { state } of cases) {
      if (state) {
        expect(screen.getByText(state)).toBeInTheDocument();
      }
    }
  });

  it('renders the mapping problem as a second line under the phase', () => {
    render(
      <HostMapTable
        rows={[
          row({ node: 'joining', mapped: ['Unknown', 'NodeJoining'], phase: 'OS Installing' }),
          row({ node: 'broken', mapped: ['False', 'Invalid'], phase: 'Ready' }),
          row({ node: 'ok', phase: 'Rebooting' }),
        ]}
      />,
    );
    const cell = (text: string) => screen.getByText(text).closest('td') as HTMLElement;
    expect(within(cell('OS Installing')).getByText('Joining: NodeJoining')).toBeInTheDocument();
    expect(within(cell('Ready')).getByText('Unresolved: Invalid')).toBeInTheDocument();
    expect(within(cell('Rebooting')).queryByText(/:/)).not.toBeInTheDocument();
    // "Pending" is DPF's phase name; the mapping bucket must not reuse it.
    expect(screen.queryByText(/^Pending/)).not.toBeInTheDocument();
  });

  it('names each row in the details button', () => {
    render(<HostMapTable rows={[row({ node: 'n1' })]} />);
    expect(screen.getByRole('button', { name: 'Mapping details for n1-mt1' })).toBeInTheDocument();
  });
});

describe('HostRebootsPage hold alerts', () => {
  const rows = cases.map(({ spec }) => row(spec));
  beforeEach(() => {
    hook.mockReturnValue({
      mapRows: rows.filter((r) => r.cluster),
      unattributedRows: rows.filter((r) => !r.cluster),
      clusterNames: ['tenant'],
      loaded: true,
      error: null,
    });
  });

  it('offers the release command only for armed and broken holds', () => {
    render(<HostRebootsPage />);
    for (const { spec, command } of cases) {
      const text = holdReleaseCommand({ namespace: NS, name: `${spec.node}-hold` });
      if (command) {
        expect(screen.getByDisplayValue(text)).toBeInTheDocument();
      } else {
        expect(screen.queryByDisplayValue(text)).not.toBeInTheDocument();
      }
    }
  });

  it('counts only armed and broken holds as needing a drain', () => {
    render(<HostRebootsPage />);
    expect(screen.getByText('2 hosts are held at the node-effect hold')).toBeInTheDocument();
    expect(screen.getByText('host-n4: hold NodeEffectHold')).toBeInTheDocument();
    expect(screen.getByText('host-n2: hold HoldError')).toBeInTheDocument();
  });

  it('raises a danger alert for skipped and deleting holds', () => {
    render(<HostRebootsPage />);
    expect(screen.getByText('2 hosts need attention on their node-effect hold')).toBeInTheDocument();
    expect(screen.getByText('host-n1: hold HoldSkipped')).toBeInTheDocument();
    expect(screen.getByText('host-n3: hold HoldDeleting')).toBeInTheDocument();
    expect(screen.queryByText('host-n8: hold HoldPending')).not.toBeInTheDocument();
  });
});
