# Live customer-flow tests

These tests exercise PR 429's mapping behavior and the customer's
annotation-driven host flow against a live hub. They are standard Go tests in
the `test/e2e` package. `make test-e2e-live` uses a `-run` filter so the
Ginkgo `TestE2E` suite and its Kind/OCP setup never execute. The live entry
point requires `LIVE_E2E_ENABLED=true`, and the all-runs cleanup entry point
requires `LIVE_E2E_CLEANUP_ENABLED=true`; the Make targets set the matching
variable. A plain `go test ./test/e2e` skips both live entry points, but it
still runs the Ginkgo `TestE2E` suite, which mutates the cluster. Use the
Make targets or an explicit `-run` filter.

## Safety model

The suite creates uniquely named objects and cleans them up:

- DPUDevices carry `provisioning.dpu.nvidia.com/skip-hw-provisioning=true`.
  The suite also refuses to create DPUNodes if any DPUSet has a nil, empty, or
  matching `dpuNodeSelector`, because such a DPUSet would create a DPU for the
  fake device.
- BMHs have no BMC, so BMO cannot power them.
- Agents and Machines are isolated stubs in the test namespace. They do not
  reference a real InfraEnv, ClusterDeployment, or NodePool.
- The suite never creates or modifies a DPU or DPUNodeMaintenance on the live
  hub. DPF reconciles those objects, so DPU/hold condition logic is covered by
  the unit tests in `internal/controller/dpuhostmapping` instead.
- The real DPU, BMH, Agent, Machine, DPUNode, and tenant Node are only read.

Cleanup runs through `t.Cleanup` on success and failure, including finalizer
removal for test objects. Object names use the `e2e-cust-<run>-` prefix, and
objects carry the `e2e-cust-suite=customer-flow` label. Startup and per-test
cleanup only touch the current run, so a second live invocation cannot delete
another active run's fixtures. The state ConfigMap records the owning run, and
a second live invocation refuses to start until that run finishes or the
cleanup-only target clears the state. The cleanup-only target removes all runs'
objects and restores the feature flag; run it only when no live test is active.

The original `DPFHCPProvisionerConfig/default` `dpuHostMappingEnabled` value is
stored in a labeled ConfigMap in the DPF namespace, so an interrupted run can
be restored by the cleanup target. A separate lock ConfigMap in `kube-system`
serializes the Ginkgo suite and live runs across the whole hub, including runs
with different DPF namespaces or the same run ID. If a run is interrupted, the
cleanup target atomically takes over the lock, restores the snapshot from the
namespace recorded in it, and releases the lock only after a successful
restore.

An interrupted run can leave objects behind because `t.Cleanup` does not run
when the test process is killed. To remove all runs' objects and restore the
feature flag without running the tests, first make sure no live test is active,
then run:

```bash
make test-e2e-live-cleanup
```

The cleanup entry point has its own `LIVE_E2E_CLEANUP_ENABLED` opt-in so a
shared `LIVE_E2E_ENABLED=true` cannot accidentally select all-runs cleanup.

## Running

```bash
export KUBECONFIG=/path/to/hub/kubeconfig
export GOTOOLCHAIN=go1.26.0   # if the host's default Go is older
make test-e2e-live
```

Optional environment variables:

| Variable | Default | Purpose |
|---|---|---|
| `LIVE_E2E_ENABLED` | unset | Must be `true` to run the live test entry point. Set by `make test-e2e-live`. |
| `LIVE_E2E_CLEANUP_ENABLED` | unset | Must be `true` to run the all-runs cleanup entry point. Set by `make test-e2e-live-cleanup`. |
| `LIVE_E2E_DPF_NAMESPACE` | `dpf-operator-system` | Namespace for DPUDevice, DPUNode, and DPUHostMapping |
| `LIVE_E2E_TEST_NAMESPACE` | `dpf-customer-e2e` | Prefix for per-test namespaces holding BMH, HFC, Agent, and Machine stubs |
| `LIVE_E2E_RUN_ID` | random | Unique suffix for object names |
| `LIVE_E2E_TIMEOUT` | `5m` | Eventual-check timeout. The Makefile's overall test timeout is `LIVE_E2E_SUITE_TIMEOUT` (20m). |
| `LIVE_E2E_INTERVAL` | `2s` | Eventual-check polling interval |
| `LIVE_E2E_REAL_DPU` | empty | Real DPU to wait for before the release step |
| `LIVE_E2E_REAL_DEVICE` | empty | Real mapping to check read-only |
| `LIVE_E2E_REAL_BMH` | empty | Expected BMH for the real mapping |
| `LIVE_E2E_REAL_CLUSTER` | empty | Expected tenant cluster for the real mapping |
| `LIVE_E2E_REAL_NODE` | empty | Expected tenant node for the real mapping |

Example against doca10 from srv44:

```bash
export KUBECONFIG=/root/sbx/ZT/sbx/dpf_zt/openshift-dpf-pr515/kubeconfig.doca10
export LIVE_E2E_REAL_DPU=dpu-node-worker-1-mt2437600n0p
export LIVE_E2E_REAL_DEVICE=mt2437600n0p
export LIVE_E2E_REAL_BMH=nvd-srv-22
export LIVE_E2E_REAL_CLUSTER=tenant
export LIVE_E2E_REAL_NODE=c4-70-bd-c2-c1-68
make test-e2e-live
```

The suite simulates DPF and Assisted state through their API objects. It does
not reprovision a real DPU or install a real tenant host. The InfraEnv release
step is performed by the test harness and asserted on the BMH; BMAC and
Assisted's reaction to that label is outside this suite.