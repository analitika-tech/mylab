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
#   pr-builder.sh room GB deletes what the e2e jobs of pull requests keep on
#                         the runner VM while fewer GB than that are free:
#                         first the snapshot (test/e2e/snapshot.sh), then
#                         mylab-pr. It touches nothing else
#
# BuildKit itself keeps the state under MAX, and deletes the oldest first. It
# deletes more while the disk has less than MIN_FREE left, so that a full disk
# costs a pull request time, and never fails a job.
#
# To clear both by hand, on the runner VM as the runner's user, while no job
# runs:
#
#   docker buildx rm mylab-pr
#   docker volume rm mylab-e2e-snapshot
#   docker image rm $(docker image ls -q mylab-e2e-snapshot)
set -euo pipefail

MAX=5GB
MIN_FREE=8GB
name=mylab-pr

# free prints how many GB are free on Docker's disk.
free() { df -BG --output=avail "$(docker info --format '{{.DockerRootDir}}')" | tail -n 1 | tr -dc 0-9; }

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
room)
	want="${2:?usage: $0 room GB}"
	echo "$(free) GB are free, and $want GB wanted"
	if (($(free) < want)); then
		echo "deleting the snapshot of the end-to-end suite's environment"
		"$(dirname "$0")/../../test/e2e/env.sh" drop-snapshot
	fi
	if (($(free) < want)) && docker buildx inspect "$name" >/dev/null 2>&1; then
		echo "deleting the image builder $name, and its cache"
		docker buildx rm "$name" || true
	fi
	echo "$(free) GB are free"
	;;
*)
	echo >&2 "usage: $0 start|stop|room GB"
	exit 2
	;;
esac
