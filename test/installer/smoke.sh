#!/usr/bin/env bash
# Installs the platform's image for real, with install.sh ("make
# installer-smoke", and release.yml before it publishes): in the dev lab's
# "VM", Debian with systemd and Docker Engine (dev/vm.Dockerfile), from a
# registry and a file server beside it. TestReal (smoke_test.go) has the
# steps: without email and with it, as root and as a user with sudo, a second
# run, an interrupted one, and ports that are taken.
#
# What it can't show is a real domain: mylab.internal is in the VM's
# /etc/hosts, and its certificate is from Caddy's own authority.
#
# Usage: test/installer/smoke.sh IMAGE VERSION
#
# VERSION is the one that IMAGE reports. It needs Docker with privileged
# containers, Go, and internet access, for Caddy's image. Everything that it
# starts is named mylab-installer-smoke, and is removed when it ends.
set -euo pipefail
cd "$(dirname "$0")/../.."
# Docker's own builder, whose images are the local ones, whichever buildx uses.
BUILDX_BUILDER="$(docker context show)"
export BUILDX_BUILDER

if [[ $# -ne 2 ]]; then
	echo >&2 "usage: $0 IMAGE VERSION"
	exit 2
fi
image="$1" version="$2"
name=mylab-installer-smoke
registry=registry:3.1.2@sha256:82f6ff4a7f982960c8aa51617fea3aabc485df6e55cce80d22deb1de36f1bc3c

work="$(mktemp -d "${TMPDIR:-/tmp}/$name.XXXXXX")"
cleanup() {
	local status=$?
	if [[ $status -ne 0 ]]; then
		docker exec "$name-vm" sh -c 'cd /opt/mylab && docker compose logs --no-color --tail 50' >&2 2>/dev/null || true
	fi
	docker rm --force --volumes "$name-vm" "$name-registry" >/dev/null 2>&1 || true
	docker network rm "$name" >/dev/null 2>&1 || true
	rm -rf "$work"
	exit "$status"
}
trap cleanup EXIT

# The VM's Docker takes images from registry:5000 without TLS
# (dev/vm/daemon.json), so the script names it as the image's registry.
INSTALLER_URL=http://127.0.0.1:18080 INSTALLER_IMAGE=registry:5000/platform build/installer.sh "$version" "$work/dist"
arch="$(docker version --format '{{.Server.Arch}}')"
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go test -c -o "$work/installer.test" ./test/installer

echo "installer: building the VM"
docker build --quiet --target vm -t "$name-vm:base" -f dev/vm.Dockerfile dev >/dev/null
docker build --quiet --build-arg "BASE=$name-vm:base" -t "$name-vm:local" test/installer >/dev/null

docker network create "$name" >/dev/null
docker run -d --name "$name-registry" --network "$name" --network-alias registry "$registry" >/dev/null
docker run -d --name "$name-vm" --network "$name" --privileged --cgroupns host --tmpfs /run --tmpfs /run/lock \
	-v /var/lib/docker -v /var/lib/containerd \
	-v "$work/dist:/installer:ro" -v "$work/installer.test:/installer.test:ro" "$name-vm:local" >/dev/null
for ((i = 0; ; i++)); do
	if docker exec "$name-vm" docker info >/dev/null 2>&1; then break; fi
	if ((i == 120)); then
		echo >&2 "installer: Docker didn't start in the VM"
		exit 1
	fi
	sleep 1
done

# From the VM, whose Docker reaches the registry wherever this one runs. The
# VM then forgets the image, so that the install pulls it.
echo "installer: copying $image to the VM's registry"
docker tag "$image" "$name:$version"
docker save "$name:$version" | docker exec -i "$name-vm" docker load >/dev/null
docker image rm "$name:$version" >/dev/null
docker exec "$name-vm" sh -euc '
	docker tag "$0" "$1"
	docker push --quiet "$1" >/dev/null
	docker image rm "$0" "$1" >/dev/null' "$name:$version" "registry:5000/platform:$version"

echo "installer: installing $version"
docker exec -e MYLAB_TEST_INSTALLER="$version" -e MYLAB_TEST_INSTALLER_REAL=1 "$name-vm" \
	/installer.test -test.count=1 -test.timeout=20m -test.failfast -test.v -test.run '^TestReal$'
echo "installer: passed"
