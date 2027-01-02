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
# costs a pull request time, and never fails a job. A build needs about 10 GB
# there to be of use to the next one: Go's build cache, for every platform of
# the worker and labctl, takes over 5 GB, and BuildKit drops it whole.
#
# To clear both by hand, on the runner VM as the runner's user, while no job
# runs:
#
#   docker buildx rm mylab-pr
#   docker volume rm mylab-e2e-snapshot
#   docker image rm $(docker image ls -q mylab-e2e-snapshot)
set -euo pipefail

MAX=11GB
MIN_FREE=10GB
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
	# A builder keeps the limits that it was made with: one of other limits
	# is made anew.
	if docker container inspect "buildx_buildkit_${name}0" >/dev/null 2>&1; then
		made="$(docker cp "buildx_buildkit_${name}0:/etc/buildkit/buildkitd.toml" - | tar -xO)"
		if [[ ! "$made" =~ maxUsedSpace\ =\ .$MAX. || ! "$made" =~ minFreeSpace\ =\ .$MIN_FREE. ]]; then
			echo "the builder has other limits: making it anew"
			docker buildx rm "$name"
		fi
	fi
	if ! docker buildx inspect --bootstrap "$name" >/dev/null 2>&1; then
		docker buildx create --name "$name" --driver docker-container --buildkitd-config "$config" --bootstrap
	fi
	docker buildx du --builder "$name" | tail -n 4
	;;
stop)
	# BuildKit's own clean-up comes a while after a build, and not at all once
	# it's stopped. Its failure costs room, which the next job looks after.
	if [[ "$(docker container inspect --format '{{.State.Running}}' "buildx_buildkit_${name}0" 2>/dev/null)" == true ]]; then
		docker buildx prune --builder "$name" --all --force --max-used-space "$MAX" --min-free-space "$MIN_FREE" | tail -n 1 || true
	fi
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
