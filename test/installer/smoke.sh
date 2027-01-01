#!/usr/bin/env bash
# Installs the platform's image for real, with install.sh, and updates the
# release before it to the image, with update.sh ("make installer-smoke", and
# release.yml before it publishes): in the dev lab's "VM", Debian with systemd
# and Docker Engine (dev/vm.Dockerfile), from a registry and a file server
# beside it. TestReal (smoke_test.go) installs: without email and with it, as
# root and as a user with sudo, a second run, an interrupted one, and ports
# that are taken. TestRealUpdate (update_smoke_test.go) installs the previous
# release by hand, from its published image, and updates it: with versions that
# don't start, one of which migrates the database first, runs that are
# interrupted, and a rollback.
#
# What it can't show is a real domain: mylab.internal is in the VM's
# /etc/hosts, and its certificate is from Caddy's own authority.
#
# Usage: test/installer/smoke.sh IMAGE VERSION [TEST]
#
# VERSION is the one that IMAGE reports, and TEST a regexp of the two tests. The
# previous release is the newest stable tag before it, so it needs git's whole
# history. It also needs Docker with privileged containers, Go, and internet
# access, for the images of Caddy and the previous release. Everything that it
# starts is named mylab-installer-smoke, and is removed when it ends.
set -euo pipefail
cd "$(dirname "$0")/../.."
# Docker's own builder, whose images are the local ones, whichever buildx uses.
BUILDX_BUILDER="$(docker context show)"
export BUILDX_BUILDER

if [[ $# -lt 2 || $# -gt 3 ]]; then
	echo >&2 "usage: $0 IMAGE VERSION [TEST]"
	exit 2
fi
image="$1" version="$2"
from="$(git tag --merged HEAD --list 'v[0-9]*' --sort=-version:refname | grep -Ex 'v[0-9]+[.][0-9]+[.][0-9]+' | grep -Fxv "v$version" | head -n 1)"
from="${from#v}"
if [[ -z "$from" ]]; then
	echo >&2 "installer: no release before $version: fetch the tags"
	exit 1
fi
name=mylab-installer-smoke
registry=registry:3.1.2@sha256:82f6ff4a7f982960c8aa51617fea3aabc485df6e55cce80d22deb1de36f1bc3c

work="$(mktemp -d "${TMPDIR:-/tmp}/$name.XXXXXX")"
cleanup() {
	local status=$?
	if [[ $status -ne 0 ]]; then
		docker exec "$name-vm" sh -c 'cd /srv/mylab 2>/dev/null || cd /opt/mylab && docker compose logs --no-color --tail 50' >&2 2>/dev/null || true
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

# The scripts of the previous release, and of two later ones whose images,
# which the VM makes below, don't start.
IFS=. read -r major minor patch <<<"${version%%-*}"
breaks="$major.$minor.$((patch + 90))" never_well="$major.$minor.$((patch + 91))"
release() { INSTALLER_URL="http://127.0.0.1:18080/$1" INSTALLER_IMAGE="${3:-}" build/installer.sh "$2" "$work/dist/$1"; }
release "$from" "$from"
release "$version" "$version" registry:5000/platform
release "$breaks" "$breaks" registry:5000/platform
release "$never_well" "$never_well" registry:5000/platform
# This version, with a Caddyfile that Caddy refuses.
release bad-caddy "$version" registry:5000/platform
mkdir "$work/bad"
tar -xzf "$work/dist/bad-caddy/mylab-deploy.tar.gz" -C "$work/bad"
echo '}' >>"$work/bad/Caddyfile"
good="$(sed -n "s/^archive_sha256='\(.*\)'$/\1/p" "$work/dist/bad-caddy/update.sh")"
(cd "$work/bad" && COPYFILE_DISABLE=1 tar -czf "$work/dist/bad-caddy/mylab-deploy.tar.gz" .env.example Caddyfile compose.previous-kek.yaml compose.yaml smtp_password)
bad="$(openssl dgst -sha256 -r "$work/dist/bad-caddy/mylab-deploy.tar.gz" | cut -d ' ' -f 1)"
sed "s/$good/$bad/" "$work/dist/bad-caddy/update.sh" >"$work/update.sh"
mv "$work/update.sh" "$work/dist/bad-caddy/update.sh"
mkdir "$work/earlier"
git archive "v$from" deploy | tar -x -C "$work/earlier" --strip-components 1
arch="$(docker version --format '{{.Server.Arch}}')"
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go test -c -o "$work/installer.test" ./test/installer

echo "installer: building the VM"
docker build --quiet --target vm -t "$name-vm:base" -f dev/vm.Dockerfile dev >/dev/null
docker build --quiet --build-arg "BASE=$name-vm:base" -t "$name-vm:local" test/installer >/dev/null

docker network create "$name" >/dev/null
docker run -d --name "$name-registry" --network "$name" --network-alias registry "$registry" >/dev/null
docker run -d --name "$name-vm" --network "$name" --privileged --cgroupns host --tmpfs /run --tmpfs /run/lock \
	-v /var/lib/docker -v /var/lib/containerd \
	-v "$work/dist:/installer:ro" -v "$work/installer.test:/installer.test:ro" \
	-v "$work/earlier:/earlier:ro" -v "$PWD/test/installer/testdata:/testdata:ro" "$name-vm:local" >/dev/null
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

echo "installer: making the versions that don't start"
docker exec "$name-vm" /testdata/broken-images.sh registry:5000/platform "$version" "$breaks" "$never_well" >/dev/null

echo "installer: installing $version, and updating $from to it"
docker exec -e MYLAB_TEST_INSTALLER="$version" -e MYLAB_TEST_INSTALLER_REAL=1 \
	-e MYLAB_TEST_FROM="$from" -e MYLAB_TEST_BREAKS="$breaks" -e MYLAB_TEST_NEVER_WELL="$never_well" "$name-vm" \
	/installer.test -test.count=1 -test.timeout=25m -test.failfast -test.v -test.run "${3:-^TestReal}"
echo "installer: passed"
