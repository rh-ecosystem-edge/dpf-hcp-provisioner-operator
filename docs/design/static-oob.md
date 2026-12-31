# Static OOB management network for zero-trust DPUs

**Status:** Proposed
**Date:** 2026-12-28
**PR:** [#432](https://github.com/rh-ecosystem-edge/dpf-hcp-provisioner-operator/pull/432) (keyfile + `coreos-installer --copy-network`)

## Summary

Zero-trust DPUs need a stable OOB address on `oob_net0` that survives both the live provisioning environment and the installed RHCOS. The DPU has no other management path when HBN is absent, so DHCP cannot be assumed. This design delivers a per-DPU static address as a single NetworkManager keyfile from a `DPUFlavorTemplate`, installs it before NetworkManager starts in the live environment, and copies that same file to the installed OS with `coreos-installer --copy-network`.

## Context

The common ignition sets the `oob_net0` NetworkManager profile to DHCPv4 in zero-trust mode and disables both address families in trusted mode. It also includes `10-oob-net0.conf`, which excludes initramfs-generated connections on `oob_net0`. Both live and target ignition include these files.

## Goals

* Configure static OOB per DPU through a shared flavor template.
* Block provisioning when the flavor supplies duplicate OOB overrides, mixed override and append entries, or an OOB override with missing or blank content.
* Install the supplied keyfile before NetworkManager starts in both live and target.
* Keep DHCPv4 available for zero-trust DPUs that omit static OOB values.
* Use the same mechanism for IPv4, IPv6, and dual-stack.

## Non-goals

* Managing the OOB VLAN or switch configuration.
* Replacing the common DHCP fallback for DPUs that do not opt in.
* Validating keyfile syntax in Python. NetworkManager owns that validation.

## Design

```
DPUDevice.spec.values.oobNetwork.static
        |
        v
DPUFlavorTemplate.spec.template (go template)
        |  DPF renders per DPU
        v
DPUFlavor.spec.configFiles[ path = /etc/NetworkManager/system-connections/oob_net0.nmconnection ]
        |  embedded as /etc/dpf/dpuflavor.yaml in bf.cfg
        v
live ignition (bf.cfg)
  prepare-oob-nmconnection.py  --Before--> NetworkManager.service
        | writes /etc/NetworkManager/system-connections/oob_net0.nmconnection
        | and stages /etc/dpf/network/oob_net0.nmconnection
        v
install-rhcos-dpf.sh:  coreos-installer install --copy-network --network-dir /etc/dpf/network --append-karg coreos.force_persist_ip=1
        |
        v
target RHCOS first boot:
  coreos-installer first-boot network handoff
    -> /run/NetworkManager/system-connections
    -> /etc/NetworkManager/system-connections/oob_net0.nmconnection
```

### Live side

`dpf-oob-nmconnection.service` is `After=dbus.service`, `Before=NetworkManager.service network-online.target NetworkManager-wait-online.service install-rhcos-dpf.service` and `RequiredBy=NetworkManager.service install-rhcos-dpf.service` with `ConditionPathExists=/etc/dpf/dpuflavor.yaml`. It runs `prepare-oob-nmconnection.py` as `Type=oneshot RemainAfterExit=no`, so restarting the installer reruns preparation and refreshes the staged profile.

The script selects a `cloud-init` entry in `spec.configFiles` whose normalized path is `/etc/NetworkManager/system-connections/oob_net0.nmconnection` and whose operation is not `append`. Append entries are fragments for the normal cloud-init path, not complete keyfiles. A matching entry with nonblank `raw` is written atomically with mode `0600` to the NetworkManager and staging directories. When the flavor omits a matching override, the script removes any stale staged copy and restores the common DHCPv4 profile from `/etc/dpf/oob_net0.dhcp.nmconnection`. If NetworkManager is already running, the script reloads and activates the keyfile by filename on `oob_net0`, so a same-boot retry uses the new address and duplicate connection IDs cannot select the wrong profile. The status probe runs with `LC_ALL=C`. A pending-activation marker in `/run/dpf` is written before the keyfiles, so a staging or activation failure is retried even when the files are unchanged. Keyfile comparisons preserve line endings, so an unchanged CRLF profile does not trigger reactivation. If NetworkManager status cannot be determined while activation is pending, including a missing `nmcli`, a missing D-Bus socket, or another D-Bus error, preparation fails closed. See [Failure examples](#failure-examples) for malformed or duplicate entries.

### Installer side

`install-rhcos-dpf.sh` adds `--copy-network --network-dir /etc/dpf/network --append-karg coreos.force_persist_ip=1` when the staged OOB keyfile exists. The dedicated directory limits the installer copy to the staged profile.

`coreos.force_persist_ip=1` tells CoreOS to propagate initramfs network profiles even when target ignition already supplied profiles in the real root. The installer places that flag before the flavor arguments so a long command line cannot truncate it. Static OOB flavors must not set `coreos.no_persist_ip` or `coreos.force_persist_ip`; the installer rejects any occurrence of either flag because kernel truncation can change a value or expose a flag hidden in quoted text. Kernel parameters containing NUL, line breaks, or unbalanced double quotes are also rejected, and the installer stops if the helper cannot run. Otherwise propagation would be skipped and the target could fall back to DHCP. [CoreOS initramfs teardown](https://github.com/coreos/fedora-coreos-config/blob/testing-devel/overlay.d/05core/usr/lib/dracut/modules.d/35coreos-ignition/coreos-teardown-initramfs.sh#L97)

### Target side

In zero-trust mode, `update_ignition.py` skips the OOB override when adding flavor files to target ignition. Trusted mode and `append` entries keep the normal ignition path. `coreos-installer --copy-network` places the profile in the first-boot network handoff. The handoff location depends on the installer version; for example, [coreos-installer v0.26.0](https://github.com/coreos/coreos-installer/blob/v0.26.0/src/install.rs#L678) writes `coreos-firstboot-network` on the boot partition. CoreOS first-boot networking loads the profile into `/run/NetworkManager/system-connections`, and initramfs teardown propagates it to the real root, replacing the DHCPv4 profile at the same path. [CoreOS firstboot copy](https://github.com/coreos/fedora-coreos-config/blob/testing-devel/overlay.d/05core/usr/lib/dracut/modules.d/35coreos-network/coreos-copy-firstboot-network.sh)

## Behavior

### Without a static configFile

Devices with omitted or empty `oobNetwork.static` values render the base flavor. Both live and target use the common DHCPv4 profile, and the installer uses its default networking arguments.

### With a static configFile

Live and target both use the supplied keyfile. The address, routes, and DNS settings come from the profile for each configured address family.

## The template must contain the full flavor

`DPUDeployment` requires exactly one of `spec.dpus.flavor` and `spec.dpus.flavorTemplate`. DPF uses the rendered template as the complete `DPUFlavor`, so it needs the base `bfcfgParameters`, `configFiles`, `grub`, `nvconfig`, and `ovs` in addition to the conditional OOB entry.

The full example uses the openshift-dpf zero-trust flavor, including its `skip-bfcfg-size-check` annotation. Before applying the template, set `<NUM_VFS>` and `<DPU_HUGEPAGES_2MI>` to the values used by `scripts/post-install.sh`. For SNAP, replace each SNAP marker with the corresponding lines from that script and indent every inserted line to the marker column. For deployments without SNAP, leave the markers as comments. [Full template sample](../../config/samples/dpf-zt-static-oob-flavortemplate.yaml) · [OpenShift DPF source flavor](https://github.com/rh-ecosystem-edge/openshift-dpf/blob/main/manifests/post-installation/zero-trust/dpuflavor.yaml)

## Examples

Use the OOB entry from the relevant example inside the full sample's `configFiles` list. DPF supplies the generated flavor's name and namespace.

Set the values on each `DPUDevice`:

```yaml
spec:
  values:
    oobNetwork:
      static:
        ip: 192.0.2.150
        prefixLength: 24
        gateway: 192.0.2.1
        nameservers:
          addresses: [192.0.2.53]
```

Replace `spec.dpus.flavor` with the chosen template's name in `spec.dpus.flavorTemplate`. For the IPv4 sample, the deployment fragment is:

```yaml
spec:
  dpus:
    flavorTemplate: flavor-zt-static-oob
```

Each example emits the OOB entry when `oobNetwork.static` is a nonempty map. The nested `with index` expressions skip a missing optional block. DPF's `missingkey=error` mode reports missing fields referenced inside the block.

### IPv4 static

```yaml
apiVersion: provisioning.dpu.nvidia.com/v1alpha1
kind: DPUFlavorTemplate
metadata:
  name: flavor-zt-static-oob
  namespace: dpf-operator-system
spec:
  template: |
    spec:
      configFiles:
        # Keep the base configFiles from your existing flavor here.
        {{- with index . "oobNetwork" }}
        {{- with index . "static" }}
        - path: /etc/NetworkManager/system-connections/oob_net0.nmconnection
          type: cloud-init
          permissions: "0600"
          raw: |
            [connection]
            id=oob_net0
            type=ethernet
            interface-name=oob_net0
            autoconnect=true
            autoconnect-priority=100

            [ipv4]
            method=manual
            address1={{ .ip }}/{{ .prefixLength }},{{ .gateway }}
            dns={{ range .nameservers.addresses }}{{ . }};{{ end }}

            [ipv6]
            method=disabled
        {{- end }}
        {{- end }}
```

### IPv6 static

```yaml
apiVersion: provisioning.dpu.nvidia.com/v1alpha1
kind: DPUFlavorTemplate
metadata:
  name: flavor-zt-static-oob-v6
  namespace: dpf-operator-system
spec:
  template: |
    spec:
      configFiles:
        # Keep the base configFiles from your existing flavor here.
        {{- with index . "oobNetwork" }}
        {{- with index . "static" }}
        - path: /etc/NetworkManager/system-connections/oob_net0.nmconnection
          type: cloud-init
          permissions: "0600"
          raw: |
            [connection]
            id=oob_net0
            type=ethernet
            interface-name=oob_net0
            autoconnect=true
            autoconnect-priority=100

            [ipv4]
            method=disabled

            [ipv6]
            method=manual
            address1={{ .ipv6.ip }}/{{ .ipv6.prefixLength }},{{ .ipv6.gateway }}
            dns={{ range .ipv6.nameservers.addresses }}{{ . }};{{ end }}
        {{- end }}
        {{- end }}
```

Expected `DPUDevice` values for this variant:

```yaml
spec:
  values:
    oobNetwork:
      static:
        ipv6:
          ip: 2001:db8:10:6:135::150
          prefixLength: 64
          gateway: 2001:db8:10:6:135::1
          nameservers:
            addresses: [2001:db8::53, 2001:db8::54]
```

### Dual-stack

Set the IPv4 fields and the `ipv6` map together under `spec.values.oobNetwork.static` on the same `DPUDevice`.

```yaml
apiVersion: provisioning.dpu.nvidia.com/v1alpha1
kind: DPUFlavorTemplate
metadata:
  name: flavor-zt-static-oob-dual
  namespace: dpf-operator-system
spec:
  template: |
    spec:
      configFiles:
        # Keep the base configFiles from your existing flavor here.
        {{- with index . "oobNetwork" }}
        {{- with index . "static" }}
        - path: /etc/NetworkManager/system-connections/oob_net0.nmconnection
          type: cloud-init
          permissions: "0600"
          raw: |
            [connection]
            id=oob_net0
            type=ethernet
            interface-name=oob_net0
            autoconnect=true
            autoconnect-priority=100

            [ipv4]
            method=manual
            address1={{ .ip }}/{{ .prefixLength }},{{ .gateway }}
            dns={{ range .nameservers.addresses }}{{ . }};{{ end }}

            [ipv6]
            method=manual
            address1={{ .ipv6.ip }}/{{ .ipv6.prefixLength }},{{ .ipv6.gateway }}
            dns={{ range .ipv6.nameservers.addresses }}{{ . }};{{ end }}
        {{- end }}
        {{- end }}
```

The operator copies the keyfile as supplied and does not interpret its settings. The examples keep OOB as the default route. Additional NetworkManager settings can be set directly in `raw`; see the [NetworkManager keyfile settings reference](https://networkmanager.dev/docs/api/latest/nm-settings-keyfile.html).

## Failure examples

For example, this rendered flavor includes the recognized path with blank content. The preparation unit fails and systemd blocks both NetworkManager and the installer.

```yaml
spec:
  configFiles:
    - path: /etc/NetworkManager/system-connections/oob_net0.nmconnection
      type: cloud-init
      raw: ""
```

| Example | Result |
|---|---|
| `spec.values: {}`, or `oobNetwork.static: {}` under `spec.values` | The template omits the OOB entry. Live and target use DHCPv4. |
| The rendered cloud-init file is named `oob-custom.nmconnection` in the same directory | The live preparation unit skips it, so live keeps DHCPv4. Target ignition can still write the custom file through ordinary cloud-init file handling. |
| The matching entry omits `raw` | DPF rejects the generated cloud-init file at admission. The live preparation script also rejects missing content if that input reaches it. |
| Two cloud-init overrides point to `/etc/NetworkManager/system-connections/oob_net0.nmconnection` | Preparation fails and systemd blocks both NetworkManager and the installer. |
| One override and one append entry point to `/etc/NetworkManager/system-connections/oob_net0.nmconnection` | Preparation fails rather than staging an override that would lose the append on the target. |
| The matching entry has `raw: "invalid keyfile"` | Preparation writes and stages the nonblank content. NetworkManager can reject it when loading the profile, leaving the interface without working OOB networking. |
| The matching entry has `operation: append` | Preparation leaves it to cloud-init and keeps the DHCPv4 fallback. Target ignition applies the append normally. |
| The flavor sets `coreos.no_persist_ip` or `coreos.force_persist_ip` | The installer fails before writing the target, because kernel truncation can change the value or expose a flag hidden in quoted text. |
| A kernel parameter contains a NUL or line break | The installer fails before writing the target, because BLS options are line-oriented. |
| The assembled kernel arguments have an unbalanced double quote | The installer fails before writing the target, because the quote could swallow `coreos.force_persist_ip=1`. |
| The kernel-argument parser cannot run or exits unexpectedly | The installer fails closed instead of assuming `coreos.no_persist_ip` is false. |
| NetworkManager status is unavailable, the D-Bus socket is missing, or `nmcli` is missing while activation is pending | Preparation fails and leaves the marker for the next retry. |
| A persistence flag appears only inside a quoted value | The installer rejects it, because truncation can expose it as a kernel argument. |

## Implementation

* `internal/ignition/resources/common/fallback.go` exposes the common DHCPv4 profile to the live image.
* `internal/ignition/resources/live/content.go` enables `dpf-oob-nmconnection.service` and installs the DHCP fallback copy in zero-trust mode.
* `internal/ignition/resources/live/files/prepare-oob-nmconnection.py` writes the live and staged copies for an OOB override, restores the DHCP fallback when static OOB is removed, and leaves append entries to cloud-init.
* `internal/ignition/resources/live/systemd/dpf-oob-nmconnection.service` runs preparation before NetworkManager and the installer.
* `internal/ignition/resources/live/files/install-rhcos-dpf.sh` adds the installer arguments when preparation stages a keyfile, places `coreos.force_persist_ip=1` before the flavor arguments, and rejects any `coreos.no_persist_ip` or `coreos.force_persist_ip` in the flavor arguments.
* `internal/ignition/resources/live/files/kernel-args.py` rejects persistence flags and unbalanced double quotes.
* `internal/ignition/resources/live/files/update_ignition.py` skips only the zero-trust OOB override among target ignition's flavor-provided files.
* `config/samples/dpf-zt-static-oob-flavortemplate.yaml` provides the full zero-trust flavor with a conditional IPv4 OOB entry.

## Validation

* Render the full flavor with and without static values, both with and without SNAP. Verify the base files and the expected OOB entry.
* Provision DHCPv4, static IPv4, static IPv6, and dual-stack devices. Check the address and route for each configured family in the live environment and on the installed OS after a reboot.
* Verify that static installs carry `coreos.force_persist_ip=1` and use the supplied profile, and that the DHCPv4 install uses the common profile without the extra kernel argument.
* Verify that trusted OOB overrides and zero-trust append entries still reach the target through ignition.
* Re-run preparation after removing static values on the same boot and verify that the live profile returns to DHCPv4, NetworkManager activates it, and the staged keyfile is removed. Restart `install-rhcos-dpf.service` and verify that preparation runs again. Also verify that a failed activation or staging write is retried with unchanged keyfiles.
* Verify that a static OOB flavor with `coreos.no_persist_ip` or `coreos.force_persist_ip` fails before installation.
* Verify that the DPU reaches Ready, its agent registers, and the DPU cluster node reaches Ready.

## Open

* Whether to expose a second `DPUFlavorTemplate` sample for IPv6 or document it inline only.
