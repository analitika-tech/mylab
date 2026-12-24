#!/usr/bin/env bash
# Writes the docs of the earlier releases that an image carries (REL-04,
# DESIGN P29): of each minor line older than the build's own, the newest
# patch's docs/site/, as its release tag has it, so that the master serves
# them beside its own, as Read the Docs keeps a project's versions. "make
# docs-versions" runs it before the image's build, whose context has no
# .git:
#
#   build/docs-versions.sh VERSION OUT
#
# VERSION is the build's version, as build/version.sh gives it, and OUT the
# directory to write, dist/docs. It empties OUT, then writes OUT/<X.Y>/ for
# each line X.Y: the tag's docs/site/, without its Go files, and VERSION,
# which holds the exact version, X.Y.Z. For a build of 0.3.0-dev.4, after
# the tags v0.1.0, v0.1.1 and v0.2.0, that's 0.2/ (0.2.0) and 0.1/ (0.1.1).
#
# - The tags are those that build/version.sh counts, release tags merged
#   into HEAD, and of them only the stable ones, vX.Y.Z: pre-releases
#   aren't carried.
# - A tag whose tree has no docs/site/nav.yaml, from before DOC-01, is
#   skipped, and its line isn't carried.
# - Without git's history, as in a source tarball, or for 0.0.0-dev, it
#   carries none. In a shallow clone of a commit with a version, it fails:
#   the tags' trees aren't there, and an image without their docs would be
#   built without a word.
set -euo pipefail

if [[ $# -ne 2 || -z "$1" || -z "$2" ]]; then
	echo "usage: $0 VERSION OUT" >&2
	exit 2
fi
version="$1"
out="$2"
cd "$(dirname "$0")/.."

log() { printf 'docs-versions: %s\n' "$*" >&2; }

number='(0|[1-9][0-9]*)'
if [[ ! "$version" =~ ^$number[.]$number[.]$number([-+].*)?$ ]]; then
	log "$version isn't a version: want SemVer, as build/version.sh gives it"
	exit 2
fi
major="${BASH_REMATCH[1]}" minor="${BASH_REMATCH[2]}"

rm -rf "$out"
mkdir -p "$out"

if [[ "$major.$minor" == 0.0 ]]; then
	log "$version has no earlier minor line: no earlier docs"
	exit 0
fi
# The tree is a repository of its own, with a commit, as build/version.sh
# asks.
if ! up="$(git rev-parse --show-cdup 2>/dev/null)" || [[ -n "$up" ]] ||
	! git rev-parse --verify --quiet HEAD >/dev/null; then
	log "no git history: no earlier docs"
	exit 0
fi
if [[ "$(git rev-parse --is-shallow-repository)" == true ]]; then
	log "the clone is shallow, without the release tags' trees: fetch the whole history (git fetch --unshallow --tags), or check out with fetch-depth: 0"
	exit 1
fi

# The stable release tags merged into HEAD, newest first, so the first of
# each line is its newest patch.
stable="^v$number[.]$number[.]$number\$"
carried=0
seen=" "
while IFS= read -r tag; do
	[[ "$tag" =~ $stable ]] || continue
	x="${BASH_REMATCH[1]}" y="${BASH_REMATCH[2]}"
	line="$x.$y"
	# Only lines older than the build's own, and only their newest patch.
	if ((x > major || (x == major && y >= minor))); then
		continue
	fi
	[[ "$seen" != *" $line "* ]] || continue
	seen+="$line "
	if ! git cat-file -e "$tag:docs/site/nav.yaml" 2>/dev/null; then
		log "$tag has no docs/site/nav.yaml, from before the served docs: $line isn't carried"
		continue
	fi
	dir="$out/$line"
	mkdir -p "$dir"
	# The commit's, not the tree's, so that the files have the commit's
	# time.
	git archive --format=tar "$tag" docs/site | tar -x -C "$dir" --strip-components=2 -f -
	find "$dir" -name '*.go' -type f -exec rm -f {} +
	echo "${tag#v}" >"$dir/VERSION"
	log "$line: the docs of $tag"
	carried=$((carried + 1))
done < <(git -c versionsort.suffix=- for-each-ref --format='%(refname:strip=2)' --sort=-version:refname --merged HEAD refs/tags)

if ((carried == 0)); then
	log "no earlier minor line of $version has a release with docs"
fi
