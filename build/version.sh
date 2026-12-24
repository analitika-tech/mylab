#!/usr/bin/env bash
# Prints the version of the checked-out commit, as SemVer (REL-02). The
# Makefile stamps it into the binaries, and CI tags the images with it:
#
#   the commit                              the version       such as
#   has the tag vX.Y.Z or vX.Y.Z-pre        the tag's         0.1.0, 0.1.0-rc.1
#   is N commits after the tag vX.Y.Z       X.Y.(Z+1)-dev.N   0.1.1-dev.5
#   is N commits after the tag vX.Y.Z-pre   X.Y.Z-pre.dev.N   0.1.0-rc.1.dev.3
#   has no release tag in its history       B-dev.N           0.8.0-dev.312
#
# In the last, N counts every commit, and B is the base in build/base-version,
# a stable version, X.Y.Z, alone on its line. The repository on GitHub started
# on 2026-12-24 without the release tags of the history before it, whose
# workers' versions the protocol's since tags still name, up to
# 0.7.0-rc.1.dev.16: a base above them keeps a build of the new history from
# looking older than they are. Raise it only above every since tag; once a
# release tag is in the history, the base no longer counts. With uncommitted
# changes to the files that git tracks, ".dirty" follows. On a commit tagged
# vX.Y.Z, that's X.Y.(Z+1)-dev.0.dirty, since X.Y.Z.dirty isn't SemVer.
#
# Only tags that are vMAJOR.MINOR.PATCH[-pre] count. Of several, the highest
# does, so that a patch of an older release doesn't take the versions back.
#
# Without git's history, as in a source tarball or a shallow clone of an
# untagged commit, it's 0.0.0-dev, buildinfo.DevVersion. CI refuses to build
# that, and uncommitted changes: "make require-commit".
set -euo pipefail
cd "$(dirname "$0")/.."

unknown=0.0.0-dev

# The tree is a repository of its own, rather than a directory in another
# project's, and has a commit.
if ! up="$(git rev-parse --show-cdup 2>/dev/null)" || [[ -n "$up" ]] ||
	! git rev-parse --verify --quiet HEAD >/dev/null; then
	echo "$unknown"
	exit
fi

# SemVer without build metadata, which an image tag can't hold, as
# release.yml requires of the tags that it publishes. [.] and not \., whose
# backslash awk -v would drop.
number='(0|[1-9][0-9]*)'
id='(0|[1-9][0-9]*|[0-9]*[A-Za-z-][0-9A-Za-z-]*)'
release="^v$number[.]$number[.]$number(-$id([.]$id)*)?\$"

# highest OPTION...: the highest release tag that for-each-ref lists with
# the options, or nothing. The suffix sorts vX.Y.Z-pre before vX.Y.Z.
highest() {
	git -c versionsort.suffix=- for-each-ref --format='%(refname:strip=2)' --sort=-version:refname "$@" refs/tags |
		awk -v release="$release" '$0 ~ release && !found { print; found = 1 }'
}

dirty=
git diff --quiet HEAD -- || dirty=.dirty

tag="$(highest --points-at HEAD)"
if [[ -n "$tag" ]]; then
	if [[ -z "$dirty" || "$tag" == *-* ]]; then
		echo "${tag#v}$dirty"
		exit
	fi
elif [[ "$(git rev-parse --is-shallow-repository)" == true ]]; then
	echo "$unknown"
	exit
else
	tag="$(highest --merged HEAD)"
fi

if [[ -z "$tag" ]]; then
	base="$(tr -d '[:space:]' 2>/dev/null <build/base-version)" || :
	stable="^$number[.]$number[.]$number\$"
	if [[ ! "$base" =~ $stable ]]; then
		[[ -n "$base" ]] || base="it's missing or empty"
		echo "version.sh: build/base-version must hold a version, X.Y.Z, as the base of a history without a release tag: $base" >&2
		exit 1
	fi
	echo "$base-dev.$(git rev-list --count HEAD)$dirty"
	exit
fi
version="${tag#v}"
if [[ "$version" == *-* ]]; then
	version+=.dev
else
	version="${version%.*}.$((${version##*.} + 1))-dev"
fi
echo "$version.$(git rev-list --count "refs/tags/$tag..HEAD")$dirty"
