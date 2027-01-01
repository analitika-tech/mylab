#!/usr/bin/env bash
# Makes what a release has for installing it (packaging/install/):
#
# - mylab-deploy.tar.gz: the files of deploy/ that an install needs;
# - install.sh: packaging/install/install.sh in one file, with common.sh, the
#   release's version, and the archive's address and SHA-256;
# - update.sh, in the same way: packaging/install/update.sh, which as-root.sh
#   runs as root, with the checksums of the files of deploy/ as every commit
#   and release had them, and the oldest worker that the release accepts. So
#   it needs git's whole history, with the tags.
#
# Usage: build/installer.sh VERSION OUT
#
# OUT is a directory, which it makes. The installer's tests set where the
# script gets the archive and the platform's image, so that a release's
# script has no switch for them:
#
#   INSTALLER_URL     the directory of the archive; the release's downloads
#   INSTALLER_IMAGE   the platform's image; compose.yaml's default
set -euo pipefail

if [[ $# -ne 2 || ! "$1" =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ ]]; then
	echo >&2 "usage: $0 VERSION OUT, where VERSION is X.Y.Z or X.Y.Z-PRERELEASE"
	exit 2
fi
version="$1"
mkdir -p "$2"
out="$(cd "$2" && pwd)"
cd "$(dirname "$0")/.."

url="${INSTALLER_URL:-https://github.com/analitika-tech/mylab/releases/download/v$version}"
# Not the smoke test, nor the scripts of the checks.
files=(.env.example Caddyfile compose.previous-kek.yaml compose.yaml smtp_password)

work="$(mktemp -d "${TMPDIR:-/tmp}/mylab-installer.XXXXXX")"
trap 'rm -rf "$work"' EXIT
for file in "${files[@]}"; do
	install -m 0644 "deploy/$file" "$work/$file"
done
# Root's, whoever builds it, and without macOS's attributes.
owner=(--uid 0 --gid 0 --uname root --gname root --no-xattrs)
if tar --version | grep -q GNU; then
	owner=(--owner=root:0 --group=root:0)
fi
COPYFILE_DISABLE=1 tar -C "$work" "${owner[@]}" -czf "$out/mylab-deploy.tar.gz" "${files[@]}"
checksum() {
	if command -v sha256sum >/dev/null; then sha256sum; else shasum -a 256; fi | cut -d ' ' -f 1
}
sum="$(checksum <"$out/mylab-deploy.tar.gz")"

# FILE SHA256 [RELEASE]: what each file was, in any commit and any release.
known="$(
	{
		for file in "${files[@]}"; do
			[[ "$file" != .env.example && "$file" != smtp_password ]] || continue
			git log --full-history --format=%H HEAD -- "deploy/$file" | while read -r commit; do
				git cat-file -e "$commit:deploy/$file" 2>/dev/null || continue
				echo "$file $(git show "$commit:deploy/$file" | checksum)"
			done
			git tag --merged HEAD --list 'v[0-9]*' | while read -r tag; do
				git cat-file -e "$tag:deploy/$file" 2>/dev/null || continue
				echo "$file $(git show "$tag:deploy/$file" | checksum) ${tag#v}"
			done
		done
	} | sort -u
)"
min_worker="$(sed -n 's/^\tMinWorkerVersion = "\(.*\)"$/\1/p' internal/master/gateway/gateway.go)"
if [[ -z "$known" || -z "$min_worker" ]]; then
	echo >&2 "installer: no history of deploy/, or no MinWorkerVersion"
	exit 1
fi

# fill SOURCE: the source, with common.sh and the values.
fill() {
	VERSION="$version" URL="$url/mylab-deploy.tar.gz" SUM="$sum" IMAGE="${INSTALLER_IMAGE:-}" \
		KNOWN="$known" MIN_WORKER="$min_worker" awk '
		function fill(name, value) {
			if ($0 != name "=\047@" name "@\047") return 0
			print name "=\047" value "\047"
			return 1
		}
		$0 == "#@common@" {
			while ((getline line <"packaging/install/common.sh") > 0) print line
			next
		}
		fill("version", ENVIRON["VERSION"]) { next }
		fill("archive_url", ENVIRON["URL"]) { next }
		fill("archive_sha256", ENVIRON["SUM"]) { next }
		fill("image", ENVIRON["IMAGE"]) { next }
		fill("known", ENVIRON["KNOWN"]) { next }
		fill("min_worker", ENVIRON["MIN_WORKER"]) { next }
		{ print }' "$1"
}
fill packaging/install/install.sh >"$out/install.sh"
fill packaging/install/update.sh >"$work/program"
PROGRAM="$work/program" awk '
	$0 == "#@program@" {
		while ((getline line <ENVIRON["PROGRAM"]) > 0) print line
		next
	}
	{ print }' packaging/install/as-root.sh >"$out/update.sh"
chmod 0755 "$out/install.sh" "$out/update.sh"
if grep -n "='@\|^#@" "$out/install.sh" "$out/update.sh" >&2; then
	echo >&2 "installer: these weren't filled in"
	exit 1
fi
# What a program gets as one argument, on Linux.
if (($(wc -c <"$work/program") > 120000)); then
	echo >&2 "installer: update.sh's program is too long to run with sh -c"
	exit 1
fi
