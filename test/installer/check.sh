#!/usr/bin/env bash
# The installer's checks ("make installer-check", CI's job installer):
#
# - shellcheck, on install.sh and update.sh as build/installer.sh makes them;
# - its warning about the missing SMTP credentials has the words of
#   docs/site/operations/install.md;
# - the tests of this directory (installer_test.go), in a container of each
#   system below, with a script that stands in for docker.
#
# Usage: test/installer/check.sh [TEST], where TEST is a regexp of tests.
#
# It needs Docker and Go.
set -euo pipefail
cd "$(dirname "$0")/../.."
# Docker's own builder, whose images are the local ones, whichever buildx uses.
BUILDX_BUILDER="$(docker context show)"
export BUILDX_BUILDER

shellcheck=koalaman/shellcheck:v0.11.0@sha256:61862eba1fcf09a484ebcc6feea46f1782532571a34ed51fedf90dd25f925a8d
systems=(
	debian:trixie-slim@sha256:faa19aad47c2bab02ff384beff2e98af8a452d6a089015a639b502e123d48979
	ubuntu:24.04@sha256:541f4bc68ba6724c7bbf055e3f8e9fd1be134f690a5521a22e7904249ed82f09
	rockylinux/rockylinux:9@sha256:bb5755f96bec05ff26165e779ec843d7167544be9e50770508f307019a6d05c4
)

work="$(mktemp -d "${TMPDIR:-/tmp}/mylab-installer-check.XXXXXX")"
trap 'rm -rf "$work"' EXIT

build/installer.sh 9.8.7 "$work/release"
echo "installer: shellcheck"
for script in install.sh update.sh; do
	docker run --rm -i --network none "$shellcheck" --shell=sh - <"$work/release/$script"
done
# The program that update.sh runs as root, which to it is a text. It doesn't
# call all of common.sh.
awk "/<<'END_OF_PROGRAM'\$/ { inside = 1; next } /^END_OF_PROGRAM\$/ { inside = 0 } inside" "$work/release/update.sh" >"$work/program"
docker run --rm -i --network none "$shellcheck" --shell=sh --exclude=SC2329 - <"$work/program"
if grep -q "127.0.0.1:18080" "$work/release/install.sh" "$work/release/update.sh"; then
	echo >&2 "installer: the release's scripts name the tests' server"
	exit 1
fi

# The page's list, without its bold, its links and its line breaks.
page="$(sed -n '/^## Email$/,/^## /p' docs/site/operations/install.md |
	sed -En 's/^- /  - /p' | sed -E 's/\*\*//g; s/\[([^]]*)\]\([^)]*\)/\1/g')"
script="$(sed -n '/^warn_no_email() {$/,/^}$/p' packaging/install/common.sh | grep '^  - ')"
if [[ -z "$page" || "$page" != "$script" ]]; then
	echo >&2 "installer: what doesn't work without email differs between docs/site/operations/install.md and packaging/install/common.sh:"
	diff >&2 <(echo "$page") <(echo "$script") || true
	exit 1
fi

INSTALLER_URL=http://127.0.0.1:18080 build/installer.sh 9.8.7 "$work/dist"
# An install by hand, with the files of a release, and of a commit of main
# before it, for the tests of update.sh.
for name in earlier:v0.9.1 between:a7d799a; do
	mkdir "$work/${name%%:*}"
	git archive "${name#*:}" deploy | tar -x -C "$work/${name%%:*}" --strip-components 1
done
arch="$(docker version --format '{{.Server.Arch}}')"
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go test -c -o "$work/installer.test" ./test/installer
for system in "${systems[@]}"; do
	name="${system%%@*}"
	echo "installer: the tests on $name"
	image="mylab-installer-test:$(tr -c 'a-z0-9\n' - <<<"${name##*/}")"
	docker build --quiet --build-arg "BASE=$system" -t "$image" test/installer >/dev/null
	# NET_ADMIN is for the test that gives the container a public address.
	docker run --rm --init --cap-add NET_ADMIN --sysctl net.ipv6.conf.all.disable_ipv6=0 \
		-e MYLAB_TEST_INSTALLER=9.8.7 \
		-v "$work/dist:/release:ro" -v "$work/installer.test:/installer.test:ro" \
		-v "$work/earlier:/earlier:ro" -v "$work/between:/between:ro" \
		-v "$PWD/test/installer/testdata:/stand-in:ro" \
		"$image" sh -c 'mkdir /installer && cp /release/* /installer/ && install -m 0755 /stand-in/docker /usr/bin/docker &&
			install -m 0755 /stand-in/docker-deployment /usr/local/lib/ &&
			exec /installer.test -test.count=1 -test.timeout=10m -test.failfast -test.skip ^TestReal -test.run "$0"' "${1:-.}"
done
echo "installer: passed"
