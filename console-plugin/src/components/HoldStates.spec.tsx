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
  // ProvisioningOnHold: [status, reason, message?]. Absent means no hold
  // object and status False/NoHold.
  hold?: [MappingCondition['status'], string, string?];
  reboot?: boolean;
  outdated?: boolean;
  phase?: string;
  // A card with no DPU installation: no phase and no reprovision detail,
  // while the card and its mapping stay visible.
  bare?: boolean;
  mode?: string;
};

// A DPUHostMapping as the operator writes it: one per card, named after its
// DPUDevice. Rows in these specs are always built from it through
// rowFromMapping, never by hand.
function mapping(spec: Spec): DPUHostMapping {
  const [mappedStatus, mappedReason] = spec.mapped ?? ['True', 'Synced'];
  const hold: MappingCondition = spec.hold
    ? {
        type: 'ProvisioningOnHold',
        status: spec.hold[0],
        reason: spec.hold[1],
        message: spec.hold[2] ?? `hold ${spec.hold[1]}`,
      }
    : { type: 'ProvisioningOnHold', status: 'False', reason: 'NoHold' };
  const conditions: MappingCondition[] = [
    { type: 'Mapped', status: mappedStatus, reason: mappedReason, message: `mapping ${mappedReason}` },
    {
      type: 'RebootRequired',
      status: spec.reboot ? 'True' : 'False',
      reason: spec.reboot ? 'ExternalRebootRequested' : 'NoRebootRequested',
    },
    hold,
  ];
  if (!spec.bare) {
    conditions.push(
      spec.outdated
        ? { type: 'ReprovisionPending', status: 'True', reason: 'OutdatedBFB', message: 'DPU template has changed.' }
        : { type: 'ReprovisionPending', status: 'False', reason: 'UpToDate' },
    );
  }
  const synced = mappedReason === 'Synced';
  return {
    metadata: { namespace: NS, name: `${spec.node}-mt1` },
    spec: { dpuDeviceName: `${spec.node}-mt1` },
    status: {
      cluster: synced ? 'tenant' : '',
      serial: `MT-${spec.node}`,
      dpuMode: spec.mode,
      dpuNodeName: spec.node,
      dpuName: spec.bare ? undefined : `${spec.node}-dpu`,
      dpuPhase: spec.bare ? undefined : spec.phase ?? 'Ready',
      host: `host-${spec.node}`,
      tenantNodeName: synced ? `worker-${spec.node}` : undefined,
      // A Synced row always resolved the serial chain, so it carries a BMH
      // reference; an unresolved row does not.
      bareMetalHostRef: synced
        ? { apiVersion: 'metal3.io/v1alpha1', kind: 'BareMetalHost', namespace: 'clusters-tenant', name: `host-${spec.node}` }
        : undefined,
      holdRef: spec.hold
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
  { name: 'skipped', spec: { node: 'n1', hold: ['False', 'HoldSkipped'] }, state: STATE.holdSkipped, color: 'red', command: false },
  { name: 'malformed', spec: { node: 'n2', hold: ['Unknown', 'HoldError'] }, state: STATE.holdError, color: 'red', command: false },
  { name: 'deleting', spec: { node: 'n3', hold: ['False', 'HoldDeleting'] }, state: STATE.holdDeleting, color: 'red', command: false },
  { name: 'paused', spec: { node: 'n4', hold: ['True', 'NodeEffectHold'] }, state: STATE.holdPaused, color: 'blue', command: true },
  { name: 'reboot', spec: { node: 'n5', reboot: true }, state: STATE.reboot, color: 'orange', command: false },
  { name: 'outdated', spec: { node: 'n6', outdated: true }, state: STATE.reprovision, color: 'grey', command: false },
  { name: 'released', spec: { node: 'n7', hold: ['False', 'HoldReleased'] }, state: STATE.holdReleased, color: 'blue', command: false },
  { name: 'pending', spec: { node: 'n8', hold: ['False', 'HoldPending'] }, state: STATE.holdPending, color: 'grey', command: false },
  { name: 'no hold', spec: { node: 'n9' }, state: null, command: false },
];

describe('row State from DPUHostMapping', () => {
  it.each(cases)('$name shows $state', ({ spec, state, color, command }) => {
    const built = row(spec);
    expect(rowState(built)?.text ?? null).toBe(state);
    // The danger states are the red ones.
    expect(rowState(built)?.color).toBe(color);
    expect(isReleasable(built)).toBe(command);
  });

  it('keeps one State per row by precedence', () => {
    // A paused, outdated card that DPF also wants rebooted shows the pause;
    // a danger hold wins over everything.
    expect(rowState(row({ node: 'a', hold: ['True', 'NodeEffectHold'], reboot: true, outdated: true }))?.text).toBe(STATE.holdPaused);
    expect(rowState(row({ node: 'b', hold: ['False', 'HoldSkipped'], reboot: true }))?.text).toBe(STATE.holdSkipped);
    expect(rowState(row({ node: 'c', hold: ['Unknown', 'HoldError'], reboot: true }))?.text).toBe(STATE.holdError);
    expect(rowState(row({ node: 'd', hold: ['False', 'HoldReleased'], outdated: true }))?.text).toBe(STATE.reprovision);
  });

  it('renders every State in the table', () => {
    render(<HostMapTable rows={cases.map(({ spec }) => row(spec))} />);
    for (const { state } of cases) {
      if (state) {
        expect(screen.getByText(state)).toBeInTheDocument();
      }
    }
  });

  it('renders the mode next to the serial', () => {
    render(
      <HostMapTable
        rows={[
          row({ node: 'm1', mode: 'nic' }),
          row({ node: 'm2', mode: 'dpu' }),
          row({ node: 'm3' }),
        ]}
      />,
    );
    expect(screen.getByText('nic')).toBeInTheDocument();
    expect(screen.getByText('dpu')).toBeInTheDocument();
    const bare = screen.getByText('m3-mt1').closest('tr') as HTMLElement;
    expect(bare.querySelector('td[data-label="Mode"]')?.textContent).toBe('—');
  });

  it('renders a card without a DPU installation', () => {
    // The card appears before provisioning: no DPU link, no phase, but its
    // mapping problem still shows.
    render(<HostMapTable rows={[row({ node: 'b1', bare: true, mapped: ['False', 'Unmapped'] })]} />);
    const tr = screen.getByText('b1-mt1').closest('tr') as HTMLElement;
    expect(
      within(tr).getByRole('link', {
        name: 'b1-mt1',
        // The card links to its DPUDevice.
      }),
    ).toHaveAttribute(
      'href',
      `/k8s/ns/${NS}/provisioning.dpu.nvidia.com~v1alpha1~DPUDevice/b1-mt1`,
    );
    expect(tr.querySelector('td[data-label="DPU installation (hub)"]')?.textContent).toBe('—');
    expect(within(tr).queryByText('Ready')).not.toBeInTheDocument();
    expect(within(tr).getByText('Unresolved: Unmapped')).toBeInTheDocument();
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

  it('offers the release command only for a confirmed pause', () => {
    // A malformed hold is not a confirmed pause, so its command stays away
    // even though the operator's message names the annotation.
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

  it('counts only paused hosts as paused', () => {
    render(<HostRebootsPage />);
    const pausedAlert = screen
      .getByText('1 host is paused at the node-effect hold')
      .closest('.pf-v6-c-alert') as HTMLElement;
    expect(
      within(pausedAlert).getByText('host-n4: hold NodeEffectHold'),
    ).toBeInTheDocument();
    // A malformed hold is not a confirmed pause: it belongs to the danger
    // alert, not this one.
    expect(within(pausedAlert).queryByText(/host-n2/)).not.toBeInTheDocument();
  });

  it('raises a danger alert for skipped, deleting and malformed holds', () => {
    render(<HostRebootsPage />);
    expect(screen.getByText('3 hosts need attention on their node-effect hold')).toBeInTheDocument();
    expect(screen.getByText('host-n1: hold HoldSkipped')).toBeInTheDocument();
    expect(screen.getByText('host-n3: hold HoldDeleting')).toBeInTheDocument();
    expect(screen.getByText('host-n2: hold HoldError')).toBeInTheDocument();
    expect(screen.queryByText('host-n8: hold HoldPending')).not.toBeInTheDocument();
    // The danger alert offers no release command: a malformed hold is not a
    // confirmed pause, and skipped or deleting holds have nothing to release.
    const dangerAlert = screen
      .getByText('3 hosts need attention on their node-effect hold')
      .closest('.pf-v6-c-alert') as HTMLElement;
    expect(
      within(dangerAlert).queryByDisplayValue(/oc annotate dpunodemaintenance/),
    ).not.toBeInTheDocument();
  });
});
