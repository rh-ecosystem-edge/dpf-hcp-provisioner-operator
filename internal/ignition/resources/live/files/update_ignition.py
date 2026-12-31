#!/usr/bin/python3

import base64
import json
import os
import sys

import yaml

IGNITION_FILE = sys.argv[1]
ENV_FILE = '/etc/dpf/environment'
BOOTSTRAP_KUBECONFIG = '/var/lib/dpf/dpuagent/bootstrap-kubeconfig'
CA_TRUST_BUNDLE = '/etc/pki/ca-trust/source/anchors/dpf-ca.crt'
DPU_FLAVOR = '/etc/dpf/dpuflavor.yaml'
OVS_SCRIPT = '/usr/local/bin/dpf-ovs-script.sh'
OOB_NMCONNECTION = '/etc/NetworkManager/system-connections/oob_net0.nmconnection'

ignition = json.load(open(IGNITION_FILE))
flavor_spec = (yaml.safe_load(open(DPU_FLAVOR)) or {}).get('spec') or {}
with open(ENV_FILE) as f:
    environment = f.read()
zero_trust = any(
    line.strip() == 'DPUMode=zero-trust'
    for line in environment.splitlines()
)


def add_file(path, mode, source):
    files = ignition.setdefault('storage', {}).setdefault('files', [])
    if any(f.get('path') == path for f in files):
        return
    files.append({
        'path': path,
        'overwrite': True,
        'mode': mode,
        'contents': {
            'source': source
        }
    })


def b64_source(data):
    if isinstance(data, str):
        data = data.encode()
    return 'data:;base64,' + base64.b64encode(data).decode()


# Flavor configFiles go first so they win on path collisions, matching
# Ignition merge semantics: override replaces contents, append adds to them.
# agent-applied files are written later by dpu-agent.
def apply_config_files(config_files):
    files = ignition.setdefault('storage', {}).setdefault('files', [])
    for cf in config_files:
        if cf.get('type', 'cloud-init') != 'cloud-init' or not cf.get('path'):
            continue
        path = cf['path']
        if (zero_trust
                and os.path.normpath(path) == OOB_NMCONNECTION
                and cf.get('operation') != 'append'):
            # The static OOB override is delivered to the target by
            # coreos-installer --copy-network, not by the target ignition.
            # Trusted mode has no such handoff, and append entries are
            # fragments for the normal cloud-init path.
            continue
        if cf.get('raw') is None:
            raise ValueError('config file %s has no raw content' % path)
        mode = int(cf.get('permissions') or '0644', 8)
        source = b64_source(cf['raw'])
        entry = next((f for f in files if f.get('path') == path), None)
        if entry is None:
            entry = {'path': path}
            files.append(entry)
        entry['mode'] = mode
        if cf.get('operation') == 'append':
            entry.setdefault('append', []).append({'source': source})
        else:
            entry['overwrite'] = True
            entry['contents'] = {'source': source}


apply_config_files(flavor_spec.get('configFiles') or [])

hostname: str = open('/etc/hostname').read().strip()
add_file('/etc/hostname', 420, 'data:,' + hostname)

identity = environment
add_file(ENV_FILE, 420, b64_source(identity))

if os.path.exists(BOOTSTRAP_KUBECONFIG):
    kubeconfig = open(BOOTSTRAP_KUBECONFIG).read().strip()
    if kubeconfig:
        add_file(BOOTSTRAP_KUBECONFIG, 384, b64_source(kubeconfig))

# Keep the PEM bytes intact, including certificate separators and final newlines.
# Older DPF versions may not supply a bundle; other read failures are fatal.
try:
    with open(CA_TRUST_BUNDLE, 'rb') as f:
        ca_bundle = f.read()
except FileNotFoundError:
    ca_bundle = b''

if ca_bundle.strip():
    files = ignition['storage']['files']
    files[:] = [entry for entry in files if entry['path'] != CA_TRUST_BUNDLE]
    files.append({
        'path': CA_TRUST_BUNDLE,
        'overwrite': True,
        'mode': 420,
        'contents': {
            'source': b64_source(ca_bundle)
        }
    })

ovs_script = (flavor_spec.get('ovs') or {}).get('rawConfigScript') or ''
add_file(OVS_SCRIPT, 493, b64_source(ovs_script))

with open(IGNITION_FILE, 'w') as f:
    json.dump(ignition, f, indent=4)
