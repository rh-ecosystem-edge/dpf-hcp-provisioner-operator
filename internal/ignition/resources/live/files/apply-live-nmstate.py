#!/usr/bin/python3
"""Apply the DPU static nmstate override in the live environment.

The DPUFlavorTemplate carries configFiles under /etc/nmstate/. DPF renders
the per-DPU flavor into /etc/dpf/dpuflavor.yaml. This script writes those
files and runs nmstatectl service before install. The install script then
decides whether to copy the live network from the generated NM keyfile.
"""

import os
import subprocess
import sys

import yaml

FLAVOR = os.environ.get("DPU_FLAVOR_PATH", "/etc/dpf/dpuflavor.yaml")
NMSTATE_DIR = os.environ.get("NMSTATE_DIR", "/etc/nmstate")
NMSTATECTL = os.environ.get("NMSTATECTL", "/usr/bin/nmstatectl")

PREFIX = os.path.normpath(NMSTATE_DIR) + "/"


def main() -> int:
    try:
        with open(FLAVOR, encoding="utf-8") as f:
            flavor = yaml.safe_load(f) or {}
    except FileNotFoundError:
        print(f"no flavor at {FLAVOR}; keeping DHCP")
        return 0

    static = []
    for cf in (flavor.get("spec") or {}).get("configFiles") or []:
        if cf.get("type", "cloud-init") != "cloud-init":
            continue
        path = os.path.normpath(cf.get("path", ""))
        if path.startswith(PREFIX) and path.endswith(".yml"):
            static.append((path, cf.get("raw")))
    if not static:
        print("no static nmstate override; keeping DHCP")
        return 0

    os.makedirs(NMSTATE_DIR, exist_ok=True)
    for path, raw in static:
        if raw is None:
            print(f"config file {path} has no raw content", file=sys.stderr)
            return 1
        os.makedirs(os.path.dirname(path), exist_ok=True)
        with open(path, "w", encoding="utf-8") as f:
            f.write(raw)
        print(f"wrote {path}")

    for path, _ in static:
        result = subprocess.run([NMSTATECTL, "apply", path], text=True,
                                capture_output=True)
        if result.stdout.strip():
            print(result.stdout.strip())
        if result.stderr.strip():
            print(result.stderr.strip(), file=sys.stderr)
        if result.returncode != 0:
            print(f"{NMSTATECTL} apply {path} failed with {result.returncode}",
                  file=sys.stderr)
            return result.returncode
    return 0


if __name__ == "__main__":
    sys.exit(main())
