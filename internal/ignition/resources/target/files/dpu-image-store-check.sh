#!/bin/bash
# A power cut can leave image metadata on disk while layer data is still
# in the page cache. Kubelet then sees a local image and skips the pull.
set -eu

# Read the previous boot's markers before CRI-O removes clean.shutdown.
# Return success even on a skip so RemainAfterExit keeps the gate closed
# when services restart later in the same boot.
if [[ ! -d /var/lib/containers/storage || ! -e /var/lib/crio/clean.shutdown.supported ||
	-e /var/lib/crio/clean.shutdown ]]; then
	exit 0
fi

# Older CRI-O releases lack the check command or the force option.
if ! help=$(crio check --help) ||
	[[ "$help" != *--quick* || "$help" != *--repair* || "$help" != *--force* ]]; then
	echo "CRI-O quick repair unavailable, skipping image store check" >&2
	exit 0
fi

# CRI-O's quick check verifies layer digests without comparing the mounted
# tree's ownership, modes and timestamps. --force lets the repair remove
# damaged containers too: a container record that survives a power cut
# keeps its image pinned, storage then refuses to delete the damaged image,
# and verification would fail on every boot with nothing left able to
# remove the container. It only removes containers the check reported as
# damaged; healthy containers and images stay in place.
echo "Unclean shutdown detected, checking the image store"
if ! crio check --quick --repair --force; then
	echo "CRI-O repair failed, verifying the remaining store" >&2
fi

# Report whether damage remains. Startup continues even on failure: the
# check must never be the reason the runtime stays down.
exec crio check --quick
