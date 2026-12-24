#!/bin/bash

# systemd's console output doesn't reach the hvc0 serial console, so mirror it there
[ -w /dev/hvc0 ] && exec > >(tee -a /dev/hvc0) 2>&1

BLOCK_DEVICE=/dev/nvme0n1
SYSROOT=/mnt
OSTREE_IMAGE_REF="${MachineOSURL:-}"
# Set by deploy_ostree_image once the target image is deployed
TARGET_DEPLOY_DIR=""
TARGET_STATEROOT_VAR=""
# Set by prepare_mcd_firstboot_skip when MCD firstboot can be skipped
SKIP_MCD_FIRSTBOOT=false
DEPLOY_KARGS=()
MC_FILE=/tmp/machine-config.json
# PID of setup_network_connectivity when started in parallel to the disk install
NET_PID=""
IGNITION_FILE="/var/target.ign"
DPUFLAVOR_FILE="/etc/dpf/dpuflavor.yaml"
# dpuflavor_json converts the YAML flavor to JSON for jq.
dpuflavor_json() {
    python3 -c 'import sys, yaml, json
print(json.dumps(yaml.safe_load(open(sys.argv[1])) or {}))' "$DPUFLAVOR_FILE"
}
is_zero_trust() { [ "$DPUMode" = "zero-trust" ]; }

SECUREBOOT=false
NVCONFIG_CHANGED=false

log() {
    msg="[$(date +%H:%M:%S)] $*"
    echo "$msg"
    # Reserve the small rshim boot-log buffer for bfupsignal.sh completion markers.
    echo "$msg" >/dev/kmsg
}

if is_zero_trust; then
    log "INFO: Running in Zero-Trust mode (no host agent)"
else
    log "INFO: Running in Host-Trusted mode (DPU mode: $DPUMode)"
fi

error() {
    log "ERROR: $1 - $2"
    is_zero_trust || dpu_agent send-error "$1" "$2"
}

validate_identity() {
    if [ -z "$DPUName" ] || [ -z "$DPUNamespace" ] || [ -z "$DPUUID" ]; then
        error "Ignition" "Missing identity env vars (DPUName, DPUNamespace, DPUUID)"
        exit 1
    fi
    log "INFO: DPU identity: $DPUName ($DPUUID) in $DPUNamespace"
}

validate_ignition() {
    if [[ -f "$IGNITION_FILE" ]]; then
        log "INFO: Ignition file found at $IGNITION_FILE"
        if ! jq -e . "$IGNITION_FILE" >/dev/null 2>&1; then
            error "Ignition" "Ignition file is not a valid JSON."
            exit 1
        fi
    else
        error "Ignition" "Ignition file is missing, skipping installation."
        exit 1
    fi
}

update_ignition() {
    /usr/local/bin/update_ignition.py "$IGNITION_FILE"
    if [ $? -ne 0 ]; then
        error "Ignition" "Failed to update ignition file."
        exit 1
    fi
}

setup_RHCOS_EFI_record() {
    # Delete all previous Red Hat CoreOS EFI records
    while efibootmgr -v | grep -q "Red-Hat CoreOS GRUB"; do
        BOOTNUM=$(efibootmgr -v | grep "Red-Hat CoreOS GRUB" | awk '{print $1}' | sed 's/Boot\(....\)\*$/\1/' | head -n1)
        if [[ -n "$BOOTNUM" ]]; then
            efibootmgr -b "$BOOTNUM" -B
            log "INFO: Deleted previous RHCOS EFI record Boot$BOOTNUM"
        else
            break
        fi
    done

    efibootmgr -c -d "$BLOCK_DEVICE" -p 2 -l '\EFI\redhat\shimaa64.efi' -L "Red-Hat CoreOS GRUB"
    log "INFO: Created new RHCOS EFI record."
}

wait_for_host_agent() {
    log "INFO: Waiting for host agent connectivity..."
    until ping -6 -c1 -W1 fe80::1%tmfifo_net0 &>/dev/null; do
        log "INFO: Waiting for IPv6 connectivity to host agent..."
        sleep 1
    done
    log "INFO: IPv6 connectivity established."

    until curl -s -o /dev/null "http://[fe80::1%25tmfifo_net0]:11029/"; do
        log "INFO: Waiting for host agent HTTP server..."
        sleep 1
    done
    log "INFO: Host agent is reachable."
}

dpu_agent() {
    local TIMEOUT=300 # 5 minutes
    local START=$(date +%s)

    until /usr/local/bin/dpuagent-client.py "$@"; do
        local ELAPSED=$(($(date +%s) - START))
        if [ "$ELAPSED" -ge "$TIMEOUT" ]; then
            log "ERROR: Timed out contacting dpu-agent on call $1" >&2
            exit 1
        fi

        log "WARN: dpuagent-client $1 failed, retrying in 5s..." >&2
        sleep 5
    done
}

get_devlist() {
    if [ "$SECUREBOOT" = "true" ]; then
        ls /dev/fwctl/fwctl* 2>/dev/null
    else
        lspci -d 15b3: | grep ConnectX | awk '{print $1}'
    fi
}

setup_secureboot() {
    if mokutil --sb-state 2>/dev/null | grep -q "SecureBoot enabled"; then
        SECUREBOOT=true
    else
        return 0
    fi

    log "INFO: SecureBoot enabled, loading fwctl modules"
    modprobe fwctl 2>/dev/null
    modprobe mlx5_fwctl 2>/dev/null
    udevadm settle

    local retries=5
    while [ $retries -gt 0 ] && ! ls /dev/fwctl/fwctl* &>/dev/null; do
        log "INFO: Waiting for fwctl devices to appear..."
        sleep 1
        retries=$((retries - 1))
    done
}

validate_hardware() {
    if [ ! -b "$BLOCK_DEVICE" ]; then
        error "Hardware" "Target block device $BLOCK_DEVICE not found"
        exit 1
    fi

    local dev_list=$(get_devlist)
    if [ -z "$dev_list" ]; then
        log "$(lspci -d 15b3:)"
        error "Hardware" "No devices found"
        exit 1
    fi
}

run_mstconfig() {
    if ! mstconfig "$@"; then
        error "NVConfig" "Failed: mstconfig $*"
        return 1
    fi
}

# Usage: query_nvconfig <dev> <PARAM1> [PARAM2 ...]
# Sets NVCONFIG_<PARAM> variables in the caller's scope.
query_nvconfig() {
    local dev=$1
    shift
    local query_output
    if ! query_output=$(mstconfig -d ${dev} -e q "$@" 2>&1); then
        error "NVConfig" "Failed to query NVConfig on dev ${dev}"
        exit 1
    fi
    local param
    for param in "$@"; do
        local value
        value=$(echo "$query_output" | grep "$param" | awk '{print $(NF-1)}')
        printf -v "NVCONFIG_${param}" '%s' "$value"
    done
}

set_nvconfig() {
    local dpuflavor_vfs
    dpuflavor_vfs=$(dpuflavor_json | jq -r '[.spec.nvconfig[].parameters[] | select(startswith("NUM_OF_VFS="))] | first // "NUM_OF_VFS=1"' | cut -d= -f2)
    log "INFO: Desired NUM_OF_VFS=${dpuflavor_vfs} (from DPUFlavor)"

    local dev_list
    dev_list=$(get_devlist)

    for dev in ${dev_list}; do
        query_nvconfig "${dev}" SRIOV_EN NUM_OF_VFS PF_NUM_OF_VF_VALID

        log "INFO: dev ${dev}: SRIOV_EN=${NVCONFIG_SRIOV_EN} NUM_OF_VFS=${NVCONFIG_NUM_OF_VFS} PF_NUM_OF_VF_VALID=${NVCONFIG_PF_NUM_OF_VF_VALID}"

        if [ "$NVCONFIG_PF_NUM_OF_VF_VALID" == "True(1)" ] || [ "$NVCONFIG_SRIOV_EN" != "True(1)" ]; then
            log "INFO: Resetting NVConfig on dev ${dev} (PF_NUM_OF_VF_VALID=${NVCONFIG_PF_NUM_OF_VF_VALID}, SRIOV_EN=${NVCONFIG_SRIOV_EN})"
            run_mstconfig -d "${dev}" -y reset
            run_mstconfig -d "${dev}" -y set SRIOV_EN=1 PF_NUM_OF_VF_VALID=0
            NVCONFIG_CHANGED=true

            query_nvconfig "${dev}" NUM_OF_VFS
        fi

        if [ "$NVCONFIG_NUM_OF_VFS" -ne "$dpuflavor_vfs" ]; then
            log "INFO: Setting NUM_OF_VFS=${dpuflavor_vfs} on dev ${dev} (current: ${NVCONFIG_NUM_OF_VFS})"
            run_mstconfig -d "${dev}" -y set NUM_OF_VFS="${dpuflavor_vfs}"
            NVCONFIG_CHANGED=true
        else
            log "INFO: NVConfig on dev ${dev} already correct (NUM_OF_VFS=${NVCONFIG_NUM_OF_VFS})"
        fi
    done
    log "INFO: Finished setting nvconfig parameters"
}

install_rhcos() {
    log "INFO: Installing Red Hat CoreOS on $BLOCK_DEVICE with ignition file $IGNITION_FILE"

    KERNEL_PARAMETERS="console=hvc0 console=ttyAMA0 earlycon=pl011,0x13010000 ignore_loglevel"
    FLAVOR_KARGS=$(dpuflavor_json | jq -r '.spec.grub.kernelParameters[]')

    for param in $FLAVOR_KARGS; do
        case " $KERNEL_PARAMETERS " in
        *" $param "*) ;;
        *) KERNEL_PARAMETERS="$KERNEL_PARAMETERS $param" ;;
        esac
    done

    # coreos-installer writes the image without clearing the disk. Every install
    # keeps the image's XFS metadata UUID, so metadata left by a previous install
    # can pass as current during log recovery after a power loss.
    log "INFO: Discarding $BLOCK_DEVICE"
    blkdiscard --force "$BLOCK_DEVICE" || log "WARN: blkdiscard on $BLOCK_DEVICE failed, continuing"

    coreos-installer install "$BLOCK_DEVICE" \
        --append-karg "$KERNEL_PARAMETERS" \
        --ignition-file "$IGNITION_FILE" \
        --offline

    if [ $? -ne 0 ]; then
        error "RHCOSInstallation" "Failed to install Red Hat CoreOS."
        exit 1
    fi
}

expand_target_partition() {
    log "INFO: Relocating GPT backup header"
    sfdisk --relocate gpt-bak-std "$BLOCK_DEVICE"

    log "INFO: Randomizing disk ID"
    sfdisk --disk-id "$BLOCK_DEVICE" "$(cat /proc/sys/kernel/random/uuid)"

    log "INFO: Growing root partition (${BLOCK_DEVICE}p4)"
    growpart --free-percent=5 "$BLOCK_DEVICE" 4 || true

    log "INFO: Mounting root and boot partitions"
    mount "${BLOCK_DEVICE}p4" "$SYSROOT" || return 1
    mount "${BLOCK_DEVICE}p3" "$SYSROOT/boot" || return 1

    log "INFO: Growing XFS filesystem"
    xfs_growfs "$SYSROOT"
}

unmount_target_partitions() {
    if mountpoint -q "$SYSROOT/boot" 2>/dev/null; then
        umount "$SYSROOT/boot" || log "WARN: Failed to unmount $SYSROOT/boot"
    fi
    if mountpoint -q "$SYSROOT" 2>/dev/null; then
        umount "$SYSROOT" || log "WARN: Failed to unmount $SYSROOT"
    fi
}

check_rhcos_free_space() {
    local min_free_gb=15
    local free_kb
    free_kb=$(df --output=avail "$SYSROOT" | tail -1)
    local free_gb=$((free_kb / 1024 / 1024))
    if [ "$free_gb" -lt "$min_free_gb" ]; then
        log "ERROR: Not enough free space on $SYSROOT: ${free_gb}GB available, need at least ${min_free_gb}GB"
        return 1
    fi
    log "INFO: ${free_gb}GB free on $SYSROOT"
}

wait_for_host_reboot_if_required() {
    if [ "$NVCONFIG_CHANGED" = "true" ]; then
        log "INFO: Host reboot required (NVConfig was changed), signaling host agent"
        dpu_agent trigger-reboot PowerCycle

        while true; do
            sleep 60
            log "INFO: Waiting for host power cycle, retrying..."
            dpu_agent trigger-reboot PowerCycle
        done
    fi
    log "INFO: No host reboot required."
}

# Extract a file's contents from the target ignition: extract_ignition_file <path> <dest>
# Handles base64 data URLs, optionally gzip-compressed (the operator gzips all target files).
extract_ignition_file() {
    local path=$1
    local dest=$2
    local ign=$IGNITION_FILE

    if [ ! -f "$ign" ]; then
        log "WARN: Ignition not found at $ign, cannot extract $path"
        return 1
    fi

    local src compression
    src=$(jq -r --arg p "$path" '[.storage.files[] | select(.path == $p)] | last | .contents.source // empty' "$ign" 2>/dev/null)
    compression=$(jq -r --arg p "$path" '[.storage.files[] | select(.path == $p)] | last | .contents.compression // empty' "$ign" 2>/dev/null)
    if [ -z "$src" ]; then
        log "WARN: $path not found in $ign"
        return 1
    fi

    case "$src" in
    data:*\;base64,*) ;;
    *)
        log "WARN: Unsupported source encoding for $path in $ign"
        return 1
        ;;
    esac

    # NOTE: the decoded content may be gzip (binary) — never route it through a
    # shell variable, command substitution strips null bytes and corrupts it.
    mkdir -p "$(dirname "$dest")"
    if [ "$compression" = "gzip" ]; then
        echo "${src#*;base64,}" | base64 -d 2>/dev/null | gunzip -c >"$dest" 2>/dev/null
    else
        echo "${src#*;base64,}" | base64 -d >"$dest" 2>/dev/null
    fi
    local rc=$?
    if [ $rc -ne 0 ] || [ ! -s "$dest" ]; then
        rm -f "$dest"
        log "WARN: Failed to decode $path from $ign"
        return 1
    fi
}

extract_pull_secret() {
    local authfile=/run/containers/0/auth.json
    if ! extract_ignition_file /var/lib/kubelet/config.json "$authfile"; then
        log "WARN: No pull secret available, ostree deploy may fail for private registries"
        return
    fi
    if ! jq -e . "$authfile" >/dev/null 2>&1; then
        rm -f "$authfile"
        log "WARN: Pull secret from ignition is not valid JSON, ignoring it"
        return
    fi
    log "INFO: Extracted pull secret from $IGNITION_FILE"
}

deploy_ostree_image() {
    case "$OSTREE_IMAGE_REF" in
    ostree-*:*) ;;
    *) OSTREE_IMAGE_REF="ostree-unverified-registry:${OSTREE_IMAGE_REF}" ;;
    esac

    local authfile_arg=""
    if [ -f /run/containers/0/auth.json ]; then
        authfile_arg="--authfile=/run/containers/0/auth.json"
    fi

    # Reuse the stateroot the base install created; fall back to the RHCOS default
    local stateroot
    stateroot=$(ls "$SYSROOT/ostree/deploy" 2>/dev/null | head -1)
    if [ -z "$stateroot" ]; then
        stateroot="rhcos"
        log "WARN: No existing stateroot found, defaulting to '$stateroot'"
    else
        log "INFO: Deploying into existing stateroot '$stateroot'"
    fi

    local deploy_root="$SYSROOT/ostree/deploy/$stateroot/deploy"
    local before
    before=$(ls "$deploy_root" 2>/dev/null)

    log "INFO: Deploying ostree container image: $OSTREE_IMAGE_REF"
    if ! ostree container image deploy \
        --sysroot="$SYSROOT" \
        --stateroot="$stateroot" \
        $authfile_arg \
        "${DEPLOY_KARGS[@]}" \
        --imgref "$OSTREE_IMAGE_REF"; then
        return 1
    fi

    # The base deployment is still there; the new one is whatever appeared.
    local new
    new=$(comm -13 <(echo "$before" | sort) <(ls "$deploy_root" | sort) | grep -v '\.origin$' | head -1)
    if [ -z "$new" ] || [ ! -d "$deploy_root/$new" ]; then
        log "WARN: Could not locate the new ostree deployment under $deploy_root"
        return 0
    fi
    TARGET_STATEROOT_VAR="$SYSROOT/ostree/deploy/$stateroot/var"
    TARGET_DEPLOY_DIR="$deploy_root/$new"
    log "INFO: New deployment at $TARGET_DEPLOY_DIR"
}

# Bind-mount just enough of the live system into the new deployment to run
# the firmware tooling it ships (/opt/mellanox/bfb) against the real hardware.
CHROOT_MOUNTS=()

# _chroot_mount <target> <mount args...>; records the target for cleanup_chroot
_chroot_mount() {
    local target=$1
    shift
    mount "$@" "$target" || return 1
    CHROOT_MOUNTS+=("$target")
}

setup_chroot() {
    local deploy=$1
    CHROOT_MOUNTS=()

    # Deployment files are hardlinks into the ostree repo; writing to them would
    # corrupt the repo. Keep /usr read-only, same as a booted system.
    _chroot_mount "$deploy/usr" --bind -o ro "$deploy/usr" || return 1

    # /sys needs rbind so efivarfs comes along (mokutil, ATF/UEFI capsule update).
    # rslave so the umount -R in cleanup doesn't propagate back and unmount the
    # live /dev/pts, /sys/fs/cgroup, etc. (systemd makes / shared).
    _chroot_mount "$deploy/dev" --rbind /dev &&
        mount --make-rslave "$deploy/dev" &&
        _chroot_mount "$deploy/proc" --bind /proc &&
        _chroot_mount "$deploy/sys" --rbind /sys &&
        mount --make-rslave "$deploy/sys" &&
        # Live kernel modules, the deployment's kernel isn't the one running
        _chroot_mount "$deploy/usr/lib/modules" --bind /lib/modules &&
        # The stateroot /var, so /var/dpf/fw-installed-version persists on the target
        _chroot_mount "$deploy/var" --bind "$TARGET_STATEROOT_VAR" || return 1

    # /opt -> /var/opt on RHCOS; the image ships its content under /usr/opt
    if [ -d "$deploy/usr/opt" ]; then
        mkdir -p "$deploy/var/opt"
        _chroot_mount "$deploy/var/opt" --bind "$deploy/usr/opt" || return 1
    fi

    # /mnt -> /var/mnt; keep scratch mounts off the target disk
    mkdir -p "$deploy/var/mnt"
    _chroot_mount "$deploy/var/mnt" -t tmpfs tmpfs || return 1

    # Share live /tmp so the extracted script and the firmware logs stay
    # readable from the live environment.
    _chroot_mount "$deploy/tmp" --bind /tmp || return 1

    # The firmware script calls bflog.sh / dpuagent-client.py from /usr/local/bin,
    # which the target ignition hasn't populated yet. Borrow the live ones.
    # On RHCOS /usr/local is a symlink into /var (../var/usrlocal); resolve it
    # inside the deployment, not against the live root.
    local usrlocal="$deploy/usr/local"
    if [ -L "$usrlocal" ]; then
        local link
        link=$(readlink "$usrlocal")
        case "$link" in
        /*) usrlocal="$deploy$link" ;;
        *) usrlocal="$deploy/usr/$link" ;;
        esac
    fi
    mkdir -p "$usrlocal/bin"
    _chroot_mount "$usrlocal/bin" --bind -o ro /usr/local/bin || return 1
}

cleanup_chroot() {
    local i
    for ((i = ${#CHROOT_MOUNTS[@]} - 1; i >= 0; i--)); do
        umount -R "${CHROOT_MOUNTS[$i]}" 2>/dev/null ||
            umount -Rl "${CHROOT_MOUNTS[$i]}" 2>/dev/null ||
            log "WARN: Failed to unmount ${CHROOT_MOUNTS[$i]}"
    done
    CHROOT_MOUNTS=()
}

# Run the target's dpu-fw-upgrade.sh inside the new deployment, so the
# firmware matches the image we just deployed and the stamp it writes
# (/var/dpf/fw-installed-version) lets dpu-fw-upgrade.service skip on first boot.
upgrade_firmware_in_chroot() {
    local deploy=$TARGET_DEPLOY_DIR
    if [ -z "$deploy" ]; then
        log "WARN: No deployment directory known, skipping firmware upgrade (dpu-fw-upgrade.service will run on first boot)"
        return 1
    fi

    local script=/tmp/dpu-fw-upgrade.sh
    export SKIP_BMC=1
    if ! extract_ignition_file /usr/local/bin/dpu-fw-upgrade.sh "$script"; then
        log "WARN: Firmware upgrade script not in target ignition, skipping firmware upgrade"
        return 1
    fi
    chmod 0755 "$script"

    log "INFO: Setting up chroot at $deploy"
    if ! setup_chroot "$deploy"; then
        log "WARN: Failed to set up chroot, skipping firmware upgrade (dpu-fw-upgrade.service will run on first boot)"
        cleanup_chroot
        return 1
    fi

    log "INFO: Running firmware upgrade inside chroot"
    chroot "$deploy" /usr/bin/env DPUMode="$DPUMode" /bin/bash "$script"
    local rc=$?

    if [ $rc -eq 0 ]; then
        # Files written offline have no SELinux label; fix the stamp so the
        # target can read it. Best-effort, uses the deployment's policy.
        chroot "$deploy" restorecon -R /var/dpf 2>/dev/null || true
        log "INFO: Firmware upgrade complete"
    else
        log "WARN: Firmware upgrade failed (rc=$rc), dpu-fw-upgrade.service will retry on first boot"
    fi

    cleanup_chroot
    return $rc
}

# Wait up to <timeout> seconds for a default route (optionally on a specific interface)
wait_for_default_route() {
    local deadline=$((SECONDS + $1))
    local iface=${2:-}
    local routes remaining
    while true; do
        routes=$(ip route show default 2>/dev/null)
        if [ -n "$routes" ] && { [ -z "$iface" ] || echo "$routes" | grep -q "dev $iface "; }; then
            log "INFO: Default route present${iface:+ on $iface}"
            return 0
        fi
        remaining=$((deadline - SECONDS))
        if [ "$remaining" -le 0 ]; then
            log "WARN: Timed out waiting for default route${iface:+ on $iface}"
            return 1
        fi
        sleep "$((remaining < 5 ? remaining : 5))"
    done
}

setup_network_connectivity() {
    if is_zero_trust; then
        log "INFO: Zero-Trust mode: waiting for connectivity on oob_net0"
        wait_for_default_route 120 oob_net0
        return $?
    fi

    log "INFO: Host-Trusted mode: creating host VFs for connectivity"
    local vf_timeout=120
    local vf_deadline=$((SECONDS + vf_timeout))
    # The VF helper also waits for a default route, so give both checks one deadline.
    timeout --kill-after=5s "${vf_timeout}s" /usr/local/bin/setup-vfs-devlink.sh create-vfs ||
        log "WARN: VF setup did not complete (exit $?)"
    if wait_for_default_route "$((vf_deadline - SECONDS))"; then
        return 0
    fi

    log "INFO: No VF connectivity, falling back to oob_net0"
    if ! nmcli con mod oob_net0 ipv4.method auto ipv6.method auto; then
        log "WARN: Failed to enable DHCP on oob_net0"
        return 1
    fi
    nmcli con up oob_net0 || true
    wait_for_default_route 60 oob_net0
}

# Probe the registry hosting the ostree image (reachability only, TLS not verified)
check_registry_reachable() {
    local image_ref
    image_ref=$(normalize_image_ref "$1")
    local registry="${image_ref%%/*}"
    if [ -z "$registry" ]; then
        log "WARN: Could not parse registry from image ref: $image_ref"
        return 1
    fi

    local attempts=6
    local i
    for i in $(seq 1 "$attempts"); do
        if curl -ks -o /dev/null --connect-timeout 10 --max-time 20 "https://${registry}/v2/"; then
            log "INFO: Registry ${registry} is reachable"
            return 0
        fi
        log "INFO: Registry ${registry} not reachable (attempt ${i}/${attempts})"
        sleep 10
    done
    log "WARN: Registry ${registry} unreachable"
    return 1
}

# Strip ostree/scheme prefixes from an image ref, leaving a docker-style reference
normalize_image_ref() {
    local image_ref=$1
    case "$image_ref" in
    ostree-unverified-registry:* | ostree-remote-registry:*) image_ref="${image_ref#*:}" ;;
    esac
    image_ref="${image_ref#http://}"
    image_ref="${image_ref#https://}"
    echo "$image_ref"
}

# Verify the image is actually pullable (authenticated, if a pull secret is available).
# Runs before any disk operations so a bad/unreachable image costs nothing.
check_image_reachable() {
    local image_ref
    image_ref=$(normalize_image_ref "$1")
    if [ -z "$image_ref" ]; then
        log "WARN: Could not parse image ref: $1"
        return 1
    fi

    if ! command -v skopeo >/dev/null 2>&1; then
        log "WARN: skopeo not available, falling back to registry-level probe"
        check_registry_reachable "$image_ref"
        return $?
    fi

    local authfile_args=()
    if [ -f /run/containers/0/auth.json ]; then
        authfile_args=(--authfile /run/containers/0/auth.json)
        log "INFO: Using pull secret for image reachability check"
    else
        log "INFO: No pull secret available, checking image reachability anonymously"
    fi

    local attempts=3
    local i
    local err
    for i in $(seq 1 "$attempts"); do
        if err=$(skopeo inspect "${authfile_args[@]}" "docker://${image_ref}" 2>&1); then
            log "INFO: Image ${image_ref} is reachable"
            return 0
        fi
        log "INFO: Image ${image_ref} not pullable (attempt ${i}/${attempts}): $(echo "$err" | tail -1)"
        sleep 10
    done
    log "WARN: Failed to inspect image ${image_ref}: $(echo "$err" | tail -1)"
    return 1
}

# Returns 0 only if the layer was deployed; 1 if it was skipped or failed.
# MCD firstboot diffs the MC against an empty MC, so any MC kernelArguments mean
# an extra reboot. If kargs are the only diff, bake them into the deploy and
# hand MCD the state firstboot would have left, so firstboot doesn't run.
prepare_mcd_firstboot_skip() {
    if ! extract_ignition_file /etc/ignition-machine-config-encapsulated.json "$MC_FILE" ||
        ! jq -e .spec "$MC_FILE" >/dev/null 2>&1; then
        log "INFO: No encapsulated MachineConfig, MCD firstboot will run as usual"
        return 1
    fi

    # Only kargs can be applied offline
    if ! jq -e '((.spec.extensions // []) | length == 0)
            and ((.spec.kernelType // "default") | IN("default", ""))
            and ((.spec.fips // false) == false)' "$MC_FILE" >/dev/null; then
        log "INFO: MachineConfig has extensions/kernelType/fips, MCD firstboot will run as usual"
        return 1
    fi

    local mc_image
    mc_image=$(jq -r '.spec.osImageURL // empty' "$MC_FILE")
    if [ "$(normalize_image_ref "$mc_image")" != "$(normalize_image_ref "$OSTREE_IMAGE_REF")" ]; then
        log "INFO: MachineConfig osImageURL ($mc_image) differs from MachineOSURL, MCD firstboot will run as usual"
        return 1
    fi

    # --karg replaces the kargs, so start from the base deployment's options
    local entry
    entry=$(ls "$SYSROOT"/boot/loader/entries/ostree-*.conf 2>/dev/null | sort -V | tail -1)
    if [ -z "$entry" ]; then
        log "WARN: No BLS entry found under $SYSROOT/boot/loader/entries, MCD firstboot will run as usual"
        return 1
    fi

    local -a base mc kargs=()
    read -ra base <<<"$(sed -n 's/^options //p' "$entry")"
    read -ra mc <<<"$(jq -r '(.spec.kernelArguments // []) | join(" ")' "$MC_FILE")"

    local k
    for k in "${base[@]}" "${mc[@]}"; do
        case "$k" in ostree=*) continue ;; esac
        [[ " ${kargs[*]} " == *" $k "* ]] || kargs+=("$k")
    done

    DEPLOY_KARGS=()
    for k in "${kargs[@]}"; do
        DEPLOY_KARGS+=("--karg=$k")
    done
    SKIP_MCD_FIRSTBOOT=true
    log "INFO: MCD firstboot will be skipped, deploying with kargs: ${kargs[*]}"
}

# Turn the encapsulated MC into the files MCD firstboot would have written, so
# firstboot (conditioned on the encapsulated file) doesn't run.
skip_mcd_firstboot() {
    local ign="$SYSROOT/boot/ignition/config.ign"
    if [ ! -f "$ign" ]; then
        log "WARN: $ign not found, MCD firstboot will run"
        return 1
    fi

    local tmp="$ign.tmp"
    if ! jq '.storage.files |= (
            map(select(.path != "/etc/machine-config-daemon/currentconfig" and .path != "/etc/machine-config-daemon/currentimage"))
            | map(if .path == "/etc/ignition-machine-config-encapsulated.json"
                  then .path = "/etc/machine-config-daemon/currentconfig" | .mode = 420 | .overwrite = true
                  else . end)
            + [{"path": "/etc/machine-config-daemon/currentimage", "mode": 420, "overwrite": true, "contents": {"source": "data:,"}}]
        )' "$ign" >"$tmp" || ! jq -e '.storage.files[] | select(.path == "/etc/machine-config-daemon/currentconfig")' "$tmp" >/dev/null; then
        rm -f "$tmp"
        log "WARN: Failed to update $ign, MCD firstboot will run"
        return 1
    fi
    mv "$tmp" "$ign"
    log "INFO: MCD firstboot state written to $ign"
}

# First-boot preset-all disables image-enabled units that have no preset entry
preserve_image_enabled_units() {
    local deploy=$TARGET_DEPLOY_DIR
    if [ -z "$deploy" ]; then
        log "WARN: No target deployment, skipping unit preset"
        return 1
    fi

    local preset_dir="$deploy/etc/systemd/system-preset"
    local preset="$preset_dir/30-bluefield-ocp.preset"
    mkdir -p "$preset_dir" || return 1

    # Template instances (getty@tty1) are skipped; RHCOS presets already cover them
    find "$deploy"/usr/etc/systemd/system/*.wants "$deploy"/usr/etc/systemd/system/*.requires \
        -maxdepth 1 -type l -printf '%f\n' 2>/dev/null | grep -v '@' | sort -u | sed 's/^/enable /' >"$preset"

    if [ ! -s "$preset" ]; then
        rm -f "$preset"
        log "WARN: No enabled units found in target image"
        return 1
    fi
    chcon --reference="$deploy/usr/lib/systemd/system-preset" "$preset_dir" "$preset" 2>/dev/null || true
    log "INFO: Wrote $(wc -l <"$preset") preset entries to ${preset#$deploy}"
}

# Host-Trusted waits when NVConfig changed: the host power cycle would drop the VFs
start_network_in_background() {
    [ -n "$OSTREE_IMAGE_REF" ] || return 0
    if ! is_zero_trust && [ "$NVCONFIG_CHANGED" = "true" ]; then
        return 0
    fi
    log "INFO: Setting up network connectivity in the background"
    setup_network_connectivity &
    NET_PID=$!
}

wait_network_connectivity() {
    if [ -n "$NET_PID" ]; then
        wait "$NET_PID"
        return $?
    fi
    setup_network_connectivity
}

deploy_target_image() {
    if [ -z "$OSTREE_IMAGE_REF" ]; then
        log "INFO: No MachineOSURL provided, skipping ostree image deploy"
        return 1
    fi

    if ! wait_network_connectivity; then
        log "INFO: No network connectivity, skipping ostree image deploy (MCD will pivot on first boot)"
        return 1
    fi

    # Extract the pull secret from the live ignition and verify the image is
    # pullable before touching the disk.
    extract_pull_secret
    if ! check_image_reachable "$OSTREE_IMAGE_REF"; then
        log "INFO: Image not reachable, skipping ostree image deploy (MCD will pivot on first boot)"
        return 1
    fi

    if ! expand_target_partition || ! check_rhcos_free_space; then
        log "WARN: Failed to prepare target disk, skipping ostree image deploy"
        unmount_target_partitions
        return 1
    fi

    prepare_mcd_firstboot_skip

    if ! deploy_ostree_image; then
        log "WARN: ostree image deploy failed, MCD will pivot on first boot"
        unmount_target_partitions
        return 1
    fi

    log "INFO: New deployment kargs: $(sed -n 's/^options //p' "$(ls "$SYSROOT"/boot/loader/entries/ostree-*.conf | sort -V | tail -1)")"

    if [ "$SKIP_MCD_FIRSTBOOT" = "true" ]; then
        skip_mcd_firstboot
    fi

    preserve_image_enabled_units

    # Firmware failure doesn't undo the deploy; the target service retries it.
    upgrade_firmware_in_chroot || true

    unmount_target_partitions
    log "INFO: Target image deployed, MCD firstboot should detect matching osImageURL"
    return 0
}

extra_mlx5_driver_settle_time() { 
    # The host mlx5_core driver has a 60 second window where it should not get a second error.
    # To prevent further errors during this window, we wait 60 seconds before continuing.
    # This is a recommendation from NVIDIA.
    log "INFO: Waiting 60s for host mlx5_core driver to settle"
    sleep 60
}

setup_secureboot

validate_hardware

validate_identity
validate_ignition
update_ignition
is_zero_trust || wait_for_host_agent
is_zero_trust || dpu_agent update-reboot-method-discovery
set_nvconfig

start_network_in_background
install_rhcos
setup_RHCOS_EFI_record
sync

log "INFO: Installation complete."

if ! is_zero_trust; then
    /usr/local/bin/bfupsignal.sh
    dpu_agent update-time

    log "INFO: Waiting for DPU phase to reach 'DPU Config'..."
    until [ "$(dpu_agent get-dpu-phase)" = "DPU Config" ]; do
        sleep 5
    done

    wait_for_host_reboot_if_required
fi

# Deploy the target image now so MCD firstboot finds a matching osImageURL and skips the pivot.
# A successful deploy takes well over 60s, which covers the mlx5 settle window; if we can't
# deploy, burn the 60s explicitly before rebooting.
if ! deploy_target_image; then
    extra_mlx5_driver_settle_time
fi

log "INFO: Rebooting..."
reboot
