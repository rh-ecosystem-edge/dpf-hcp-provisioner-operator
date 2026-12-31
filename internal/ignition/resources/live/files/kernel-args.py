#!/usr/bin/python3
"""Reject kernel arguments that can disable static OOB persistence."""

import sys

PERSISTENCE_FLAGS = ("coreos.no_persist_ip", "coreos.force_persist_ip")


def persistence_blocked(cmdline):
    # An unmatched quote can swallow the force flag appended by the installer.
    if cmdline.count('"') % 2:
        return True
    # The kernel may truncate the command line in the middle of a token. Any
    # occurrence is rejected so truncation cannot turn a safe value into a
    # truthy one or expose a flag hidden in a quoted value.
    return any(flag in cmdline for flag in PERSISTENCE_FLAGS)


if __name__ == "__main__":
    try:
        blocked = persistence_blocked(sys.argv[1])
    except BaseException:
        sys.exit(2)
    sys.exit(0 if blocked else 10)