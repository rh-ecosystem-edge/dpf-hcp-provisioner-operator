#!/bin/bash
# Verify the container image store and repair it before kubelet starts.
#
# Why this exists
# ---------------
# When a DPU loses power while images are being pulled, the storage metadata
# can reach the disk while part of the layer data does not. The runtime then
# believes the image is present and kubelet never pulls it again, so
# containers start from truncated layers and crash (for example multus-daemon
# exiting with SIGSEGV). Neither the filesystem journal nor a full fsck
# reports this: the metadata is consistent, only the data is missing.
#
# `podman system check` (without --quick) re-extracts every image layer's diff
# and verifies it against the digest recorded for that layer, reporting
# "file integrity checksum failed" when the content no longer matches. It
# drops nothing by itself; this script removes the affected images so kubelet
# pulls healthy copies.
#
# Do not use --quick here. podman turns --quick into a check with
# LayerDigests and LayerContents both disabled (see Runtime.SystemCheck), so
# it cannot see a truncated file at all. Verified on the lab DPU: with
# /usr/bin/ls truncated to 100 bytes, "podman system check --quick" returned
# 0 while the default check reported "file integrity checksum failed".
#
# The default check also compares every file's mode, mtime, ownership and size
# against the layer's diff. Permission and timestamp differences are not
# damage - a helper chmod-ed to 0777 or a touched directory mtime is common -
# so this script ignores lines whose only difference is mode/mtime/uid/gid.
# Size changes, added or removed files, and checksum failures are damage.
# That filtering matters because "podman system check --repair" acts on the
# unfiltered report and would delete healthy images; this script never calls
# --repair.
#
# The unit runs this before crio.service and kubelet.service, so no container
# can start from a damaged store. CRI-O is not running at that point, so
# everything goes through podman, which owns the same
# /var/lib/containers/storage.
#
# Modes
# -----
#   dpu-image-store-check.sh           check, and repair if needed (the unit)
#   dpu-image-store-check.sh --check   read-only, exit 1 if the store is damaged
#
# Exit status: 0 store is consistent (or nothing to check), 1 the store is
# still damaged. A damaged store is reported through the unit failing, which
# keeps kubelet-dependencies.target (and therefore kubelet) from starting.

STORE=/var/lib/containers/storage

log() { echo "dpu-image-store-check: $*"; }

CHECK_ONLY=0
case "${1:-}" in
	--check) CHECK_ONLY=1 ;;
	"") ;;
	*)
		echo "usage: $0 [--check]" >&2
		exit 2
		;;
esac

[ -d "$STORE" ] || {
	log "no image store at $STORE, nothing to do"
	exit 0
}

command -v podman >/dev/null 2>&1 || {
	log "podman is not installed, skipping"
	exit 0
}

podman system check --help >/dev/null 2>&1 || {
	log "this podman has no 'system check', skipping"
	exit 0
}

# damaged_objects REPORT
#
# Print "kind id" for every image and container that has a real error, that
# is, an error which is not only a permission/timestamp difference. The report
# groups errors under "Damaged layer|image|container <id>:" headers.
damaged_objects() {
	awk '
		/^Damaged (layer|image|container) [0-9a-f]+:/ {
			if (have && real) print kind, id
			kind = $2
			id = $3
			sub(/:$/, "", id)
			real = 0
			have = 1
			next
		}
		/^[[:space:]]*\*/ {
			# A content difference that only carries mode, mtime, uid or
			# gid is drift, not damage. A size change, a file with no
			# attribute difference at all, a checksum failure and every
			# other error are damage.
			if ($0 ~ /layer content modified/ &&
			    $0 !~ /size:/ &&
			    $0 ~ /\((mode|mtime|uid|gid):/) next
			real = 1
		}
		END { if (have && real) print kind, id }
	' "$1"
}

report=$(mktemp) || exit 1
podman system check >"$report" 2>&1

damaged=$(damaged_objects "$report")
if [ -z "$damaged" ]; then
	log "image store is consistent"
	rm -f "$report"
	exit 0
fi

log "damage that is not permission or timestamp drift:"
printf '%s\n' "$damaged" | sed 's/^/dpu-image-store-check:   /'

if [ "$CHECK_ONLY" -eq 1 ]; then
	grep -E 'file integrity checksum failed|incorrect digest|incorrect size|read [0-9]+ bytes instead|data item' "$report" |
		head -40 | sed 's/^/dpu-image-store-check:   /'
	rm -f "$report"
	exit 1
fi

images=$(printf '%s\n' "$damaged" | awk '$1 == "image" {print $2}')
containers=$(printf '%s\n' "$damaged" | awk '$1 == "container" {print $2}')

for container in $containers; do
	log "removing container $container"
	(crictl rm -f "$container" 2>/dev/null || podman rm -f "$container" 2>/dev/null) ||
		log "  could not remove container $container"
done

for image in $images; do
	# Drop anything still pinning the image, then the image itself. podman
	# refuses to remove an image that a container references.
	for container in $(podman ps -a -q 2>/dev/null); do
		if podman inspect "$container" 2>/dev/null | grep -q "$image"; then
			log "removing container $container, it pins image $image"
			(crictl rm -f "$container" 2>/dev/null || podman rm -f "$container" 2>/dev/null) ||
				log "  could not remove container $container"
		fi
	done
	log "removing image $image, kubelet will pull it again"
	podman rmi -f "$image" 2>/dev/null || log "  could not remove image $image"
done

rm -f "$report"

verify=$(mktemp) || exit 1
podman system check >"$verify" 2>&1
if [ -z "$(damaged_objects "$verify")" ]; then
	log "image store repaired"
	rm -f "$verify"
	exit 0
fi

log "ERROR: damage remains after removing the affected images"
damaged_objects "$verify" | sed 's/^/dpu-image-store-check:   /'
rm -f "$verify"
exit 1
