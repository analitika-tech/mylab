#!/bin/sh
# lab-build.sh: the dev lab master's build, which air runs whenever the
# source changes (dev/air.toml), in the master's container, from /src, the
# directory that the lab follows (DEV-01). It builds, for the lab's own
# platform:
#
#   - the worker, into the volume that the master serves the worker
#     binaries from and that the VMs mount, $WORKER_DIR, where a systemd
#     path unit on each VM installs it and restarts the worker
#     (dev/vm/mylab-dev-worker);
#   - labctl, into the volume that the master serves labctl from and that
#     the client runs it from, $CLI_DIR;
#   - the master, into /tmp/air, which air then runs.
#
# Each lands only when it changed, in the layout of make worker-binaries
# and cli-binaries: <os>/<arch>/<binary>, SHA256SUMS and VERSION. The
# binaries aren't stamped, so they all report buildinfo.DevVersion, which a
# master in development mode accepts from its workers. The master reads the
# worker binaries once, at startup: building them before the master means
# that it serves what the VMs run.
#
# The web UI's templates compile to Go: a template newer than its
# generated file is compiled by templ into /tmp/air/templ, and go build
# reads it through an overlay, so /src stays read-only. Run make generate
# before committing.
#
# A failed build fails the whole, and air keeps the last good master.
set -u

out=/tmp/air
worker_dir="${WORKER_DIR:-/var/lib/mylab-dev/worker}"
cli_dir="${CLI_DIR:-/var/lib/mylab-dev/cli}"
version=0.0.0-dev
arch="$(go env GOARCH)"
status=0

log() { echo "lab-build: $*"; }

mkdir -p "$out"

# The overlay of the templates whose generated Go is stale.
overlay="$out/overlay.json"
rm -rf "$out/templ"
printf '{"Replace":{' >"$overlay.tmp"
sep=
stale="$(find internal/web -name '*.templ' | while IFS= read -r f; do
	gen="${f%.templ}_templ.go"
	if [ ! -e "$gen" ] || [ "$f" -nt "$gen" ]; then echo "$f"; fi
done)"
if [ -n "$stale" ]; then
	templ_version="$(awk '$1 == "github.com/a-h/templ" { print $2 }' go.mod)"
	# Kept in the Go caches' volume, under the version that go.mod requires.
	tools=/var/cache/go/bin
	templ="$tools/templ-$templ_version"
	if [ ! -x "$templ" ]; then
		log "installing templ $templ_version"
		mkdir -p "$tools"
		GOBIN="$tools" go install "github.com/a-h/templ/cmd/templ@$templ_version" &&
			mv "$tools/templ" "$templ" || status=1
	fi
	for f in $stale; do
		gen="${f%.templ}_templ.go"
		mkdir -p "$out/templ/$(dirname "$gen")"
		if "$templ" generate -f "$f" -stdout >"$out/templ/$gen"; then
			printf '%s"/src/%s":"%s"' "$sep" "$gen" "$out/templ/$gen" >>"$overlay.tmp"
			sep=,
		else
			status=1
		fi
	done
	log "compiled the templates newer than their Go:" $stale
fi
# Generated Go without its template is gone, as templ would remove it.
for gen in $(find internal/web -name '*_templ.go'); do
	if [ ! -e "${gen%_templ.go}.templ" ]; then
		printf '%s"/src/%s":""' "$sep" "$gen" >>"$overlay.tmp"
		sep=,
	fi
done
printf '}}\n' >>"$overlay.tmp"
mv "$overlay.tmp" "$overlay"

# land BINARY DIR NAME: puts a built binary into DIR/linux/<arch>/NAME, with
# SHA256SUMS and VERSION, if it changed. Each file is renamed into place,
# SHA256SUMS last, which the VMs' path units watch.
land() {
	dest="$2/linux/$arch/$3"
	if cmp -s "$1" "$dest" && [ -s "$2/SHA256SUMS" ]; then
		return 0
	fi
	mkdir -p "$(dirname "$dest")"
	cp "$1" "$dest.tmp" && chmod 0755 "$dest.tmp" && mv -f "$dest.tmp" "$dest" || return 1
	echo "$version" >"$2/VERSION.tmp" && mv -f "$2/VERSION.tmp" "$2/VERSION"
	(cd "$2" && sha256sum "linux/$arch/$3") >"$2/SHA256SUMS.tmp" && mv -f "$2/SHA256SUMS.tmp" "$2/SHA256SUMS"
	log "$3 changed: $dest"
}

build() {
	CGO_ENABLED=0 go build -overlay "$overlay" -o "$out/$1" "./cmd/$1"
}

if build mylab-worker; then
	land "$out/mylab-worker" "$worker_dir" mylab-worker || status=1
else
	status=1
fi
if build labctl; then
	land "$out/labctl" "$cli_dir" labctl || status=1
else
	status=1
fi
build mylab-master || status=1
exit "$status"
