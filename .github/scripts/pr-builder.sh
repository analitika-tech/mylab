#!/usr/bin/env bash
# The image builder of ci.yml's e2e job: a BuildKit container of its own,
# mylab-pr, whose state stays on the runner VM between jobs, so that a pull
# request's images build from what the last ones left there. The nightly and
# the release builds never use it: they make a fresh builder each time.
#
# Usage:
#
#   pr-builder.sh start   makes mylab-pr, or starts the one that's there
#   pr-builder.sh stop    stops it, keeping its state, to free its memory
#
# BuildKit itself keeps the state under MAX, and deletes the oldest first. It
# deletes more while the disk has less than MIN_FREE left, so that a full disk
# costs a pull request time, and never fails a job.
#
# To clear it, on the runner VM as the runner's user:
#
#   docker buildx rm mylab-pr
set -euo pipefail

MAX=5GB
MIN_FREE=8GB
name=mylab-pr

case "${1:-}" in
start)
	config="$(mktemp)"
	trap 'rm -f "$config"' EXIT
	cat >"$config" <<EOT
[worker.oci]
  gc = true
  [[worker.oci.gcpolicy]]
    all = true
    maxUsedSpace = "$MAX"
    minFreeSpace = "$MIN_FREE"
EOT
	if ! docker buildx inspect --bootstrap "$name" >/dev/null 2>&1; then
		docker buildx create --name "$name" --driver docker-container --buildkitd-config "$config" --bootstrap
	fi
	docker buildx du --builder "$name" | tail -n 4
	;;
stop)
	docker buildx stop "$name" || true
	;;
*)
	echo >&2 "usage: $0 start|stop"
	exit 2
	;;
esac
