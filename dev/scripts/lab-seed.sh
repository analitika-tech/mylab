#!/bin/sh
# make lab-seed: pushes traefik/whoami and busybox into the lab registry, as
# registry:5000/whoami and registry:5000/busybox, each tagged with its version
# and with latest. vm-1 pulls them from Docker Hub and pushes them.
#
# The end-to-end suite (test/e2e/env.sh) seeds its own registry the same way:
# Compose's COMPOSE_PROJECT_NAME, COMPOSE_FILE and COMPOSE_ENV_FILES name its
# environment, and LAB_REGISTRY_PASSWORD_FILE its registry's password. Both
# are the dev lab's when they aren't set.
set -eu

# Updated by hand (CONTRIBUTING.md). The digests are the multi-platform
# indexes, so the VMs' platform is picked on any host.
WHOAMI=traefik/whoami:v1.12.0@sha256:c4717a8d1f0134a7444e24f881160e033991f23027c6c5a9a3f8fd22e70d1d44
BUSYBOX=busybox:1.38.0@sha256:a46257e06c82ad85242d0d38077d0a52d9896389ca60a1a59d3463db586e5fa4

cd "$(dirname "$0")/.."
COMPOSE_FILE="${COMPOSE_FILE:-compose.yaml}"
export COMPOSE_FILE
password_file="${LAB_REGISTRY_PASSWORD_FILE:-.secrets/registry-password}"
vm1() { docker compose exec -T vm-1 "$@"; }

# docker login always warns that it stores the password unencrypted, so its
# output is only shown if it fails.
if ! out="$(vm1 docker login registry:5000 --username lab --password-stdin < "$password_file" 2>&1)"; then
	echo >&2 "$out"
	exit 1
fi
trap 'vm1 docker logout registry:5000 >/dev/null' EXIT

# seed REF NAME: pushes the image REF as registry:5000/NAME:<REF's tag> and
# registry:5000/NAME:latest.
seed() {
	version="${1#*:}"
	version="${version%@*}"
	vm1 docker pull -q "$1" >/dev/null
	for tag in "$version" latest; do
		vm1 docker tag "$1" "registry:5000/$2:$tag"
		vm1 docker push -q "registry:5000/$2:$tag" >/dev/null
		echo "lab-seed: pushed registry:5000/$2:$tag"
	done
}

seed "$WHOAMI" whoami
seed "$BUSYBOX" busybox
