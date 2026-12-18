#!/bin/bash
# Verify the container image store and repair it before kubelet starts.
#
# Why this exists
# ---------------
# When a DPU loses power while images are being pulled, the storage metadata
# can reach the disk while the layer data is still in the page cache. The
# runtime then believes the image is present and kubelet never pulls it again,
# so containers start from truncated layers and crash (for example
# multus-daemon exiting with SIGSEGV). Neither the filesystem journal nor a
# full fsck reports this: the metadata is consistent, only the data is
# missing. `podman system check` compares the layers on disk with what the
# store recorded and drops the images that no longer match, which makes
# kubelet pull healthy copies.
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
# Exit status: 0 store is consistent (or nothing to check), 1 store is still
# damaged. A damaged store is reported through the unit failing, which keeps
# kubelet-dependencies.target (and therefore kubelet) from starting.

STORE=/var/lib/containers/storage
MAX_PASS=6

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

if podman system check >/dev/null 2>&1; then
	log "image store is consistent"
	exit 0
fi

log "image store is inconsistent"
if [ "$CHECK_ONLY" -eq 1 ]; then
	podman system check 2>&1 | sed 's/^/dpu-image-store-check: /' | head -60
	exit 1
fi

pass=0
while [ "$pass" -lt "$MAX_PASS" ]; do
	pass=$((pass + 1))
	log "repair pass $pass"

	out=$(podman system check -r 2>&1)
	if [ -n "$out" ]; then
		printf '%s\n' "$out" | sed 's/^/dpu-image-store-check:   /'
	fi

	# Containers that pin an image the checker wants to delete.
	containers=$(printf '%s\n' "$out" |
		sed -nE 's/.*deleting image [0-9a-f]{12,64}: image used by ([0-9a-f]{12,64}).*/\1/p' |
		sort -u)

	# Older podman does not name the blocking container, so look it up.
	if [ -z "$containers" ]; then
		images=$(printf '%s\n' "$out" |
			sed -nE 's/.*deleting image ([0-9a-f]{12,64}).*/\1/p' |
			sort -u)
		for image in $images; do
			for container in $(podman ps -a -q 2>/dev/null); do
				if podman inspect "$container" 2>/dev/null | grep -q "$image"; then
					containers="$containers $container"
				fi
			done
		done
		containers=$(printf '%s\n' $containers | sort -u)
	fi

	if [ -z "$containers" ]; then
		log "nothing is blocking the repair"
		break
	fi

	for container in $containers; do
		log "removing container $container, its image will be pulled again"
		podman rm -f "$container" >/dev/null 2>&1 ||
			log "  could not remove container $container"
	done
done

if podman system check >/dev/null 2>&1; then
	log "image store repaired"
	exit 0
fi

log "ERROR: the image store is still damaged after $MAX_PASS repair passes"
podman system check 2>&1 | sed 's/^/dpu-image-store-check: /' | head -60
log "kubelet will not start until this is fixed; a full 'crio wipe -f' drops"
log "every image and lets kubelet pull them all again"
exit 1
