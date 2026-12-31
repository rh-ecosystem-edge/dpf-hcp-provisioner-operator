#!/usr/bin/python3
"""Install the static oob_net0 NetworkManager keyfile before NetworkManager.

The DPUFlavorTemplate may carry one cloud-init override at
/etc/NetworkManager/system-connections/oob_net0.nmconnection. When present,
this script checks that it is non-empty, replaces the DHCP fallback profile,
and stages a copy in /etc/dpf/network for coreos-installer --copy-network
--network-dir. When absent, the common DHCP fallback profile is restored.
Append entries are fragments for cloud-init, not complete keyfiles, so they are
left to the normal cloud-init path.

The script runs before NetworkManager so NetworkManager never activates the
DHCP fallback first. NetworkManager itself validates the keyfile syntax. A
missing or empty keyfile exits non-zero; the systemd unit then keeps both
NetworkManager and the RHCOS installation from starting.
"""

import os
import shutil
import subprocess
import sys

import yaml

FLAVOR = os.environ.get("DPU_FLAVOR_PATH", "/etc/dpf/dpuflavor.yaml")
NM_DIR = os.environ.get("NM_CONNECTIONS_DIR", "/etc/NetworkManager/system-connections")
NETWORK_DIR = os.environ.get("OOB_NETWORK_DIR", "/etc/dpf/network")
FALLBACK_PATH = os.environ.get(
    "OOB_DHCP_FALLBACK", "/etc/dpf/oob_net0.dhcp.nmconnection"
)
OOB_NAME = "oob_net0.nmconnection"
OOB_INTERFACE = "oob_net0"
ACTIVATION_MARKER = os.environ.get(
    "OOB_ACTIVATION_MARKER", "/run/dpf/oob_net0.activate"
)
OOB_CONFIG_PATH = "/etc/NetworkManager/system-connections/" + OOB_NAME
OOB_PATH = os.path.join(NM_DIR, OOB_NAME)
STAGED_PATH = os.path.join(NETWORK_DIR, OOB_NAME)


def fail(message):
    print(message, file=sys.stderr)
    return 1


def load_keyfile(flavor):
    """Return the static oob_net0 keyfile raw content, or None."""
    overrides = []
    appends = []
    for cf in (flavor.get("spec") or {}).get("configFiles") or []:
        if cf.get("type", "cloud-init") != "cloud-init":
            continue
        path = os.path.normpath(cf.get("path", ""))
        if path != OOB_CONFIG_PATH:
            continue
        if cf.get("operation", "override") == "append":
            appends.append(cf)
        else:
            overrides.append(cf)
    if not overrides:
        return None
    if appends:
        raise ValueError("cannot mix override and append for %s" % OOB_CONFIG_PATH)
    if len(overrides) > 1:
        raise ValueError("provide only one %s configFile" % OOB_CONFIG_PATH)

    raw = overrides[0].get("raw")
    if not isinstance(raw, str) or not raw.strip():
        raise ValueError("config file %s has no raw content" % OOB_CONFIG_PATH)
    return raw


def content_changed(path, content):
    try:
        with open(path, encoding="utf-8", newline="") as f:
            return f.read() != content
    except FileNotFoundError:
        return True


def write_file(path, content):
    try:
        with open(path, encoding="utf-8", newline="") as f:
            if f.read() == content:
                return False
    except FileNotFoundError:
        pass
    os.makedirs(os.path.dirname(path), exist_ok=True)
    tmp = path + ".tmp"
    with open(tmp, "w", encoding="utf-8", newline="") as f:
        f.write(content)
    os.chmod(tmp, 0o600)
    os.replace(tmp, path)
    return True


def network_manager_state():
    if shutil.which("nmcli") is None:
        return "error"
    try:
        env = os.environ.copy()
        env["LC_ALL"] = "C"
        status = subprocess.run(
            ["nmcli", "-t", "-f", "RUNNING", "general", "status"],
            check=True,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            universal_newlines=True,
            timeout=10,
            env=env,
        )
    except subprocess.CalledProcessError as err:
        stderr = (err.stderr or "").lower()
        if "not running" in stderr or "not started" in stderr:
            return "stopped"
        return "error"
    except (OSError, subprocess.TimeoutExpired):
        return "error"
    state = status.stdout.strip()
    if state == "running":
        return "running"
    if state == "starting":
        return "stopped"
    return "error"


def activate_connection():
    subprocess.run(["nmcli", "connection", "reload"], check=True, timeout=30)
    subprocess.run(
        ["nmcli", "device", "disconnect", OOB_INTERFACE],
        check=False,
        timeout=30,
    )
    subprocess.run(
        [
            "nmcli", "connection", "up",
            "filename", OOB_PATH,
            "ifname", OOB_INTERFACE,
        ],
        check=True,
        timeout=60,
    )
    print("reloaded NetworkManager connection from %s" % OOB_PATH)


def mark_activation_pending():
    marker_dir = os.path.dirname(ACTIVATION_MARKER)
    if marker_dir:
        os.makedirs(marker_dir, exist_ok=True)
    with open(ACTIVATION_MARKER, "w", encoding="utf-8") as f:
        f.write("pending\n")


def activate_if_pending():
    if not os.path.exists(ACTIVATION_MARKER):
        return
    state = network_manager_state()
    if state == "running":
        activate_connection()
        os.remove(ACTIVATION_MARKER)
    elif state == "error":
        raise RuntimeError("NetworkManager status is unavailable")


def main():
    try:
        with open(FLAVOR, encoding="utf-8") as f:
            flavor = yaml.safe_load(f) or {}
    except FileNotFoundError:
        print("no flavor at %s; keeping DHCP" % FLAVOR)
        return 0

    try:
        raw = load_keyfile(flavor)
    except ValueError as err:
        return fail(str(err))

    if raw is None:
        if os.path.exists(STAGED_PATH):
            os.remove(STAGED_PATH)
        if os.path.exists(FALLBACK_PATH):
            with open(FALLBACK_PATH, encoding="utf-8") as f:
                fallback = f.read()
            if content_changed(OOB_PATH, fallback):
                mark_activation_pending()
            write_file(OOB_PATH, fallback)
            print("no static OOB keyfile; restored DHCP fallback")
        else:
            print("no static OOB keyfile; keeping DHCP")
        activate_if_pending()
        return 0

    if content_changed(OOB_PATH, raw) or content_changed(STAGED_PATH, raw):
        mark_activation_pending()
    write_file(OOB_PATH, raw)
    write_file(STAGED_PATH, raw)
    activate_if_pending()
    print("installed static OOB keyfile at %s and staged it in %s" % (OOB_PATH, NETWORK_DIR))
    return 0


if __name__ == "__main__":
    sys.exit(main())