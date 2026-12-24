#!/usr/bin/env bash
# Deletes the images that image.yml built by hand (REL-07), in the candidate
# repositories on GHCR, whose tags are dev-*: those older than DAYS days, 14,
# but the newest KEEP, 5, of each repository, whatever their age.
# nightly.yml runs it. Each goes as a release's candidate goes, with
# .github/scripts/delete-candidate.sh: its index and the index's manifests.
# Other tags, such as a release's candidate, which its run deletes, or a
# name of one's own, stay, and so does an image that has such a tag beside
# its dev-* one.
#
#   GH_TOKEN=<token> [DAYS=14] [KEEP=5] .github/scripts/delete-dev-images.sh ghcr.io/<owner>/<name>...
#
# such as ghcr.io/analitika-tech/mylab/platform-candidate. The versions come
# from GitHub's packages API, with the token, which deletes them too
# (delete-candidate.sh says which).
#
#   NOW=<seconds since the epoch> .github/scripts/delete-dev-images.sh select
#
# reads the API's pages of a package's versions, JSON arrays, and prints the
# dev-* tags that go, a line each: the choice alone, without the registry.
set -euo pipefail

die() {
	printf 'delete-dev-images: %s\n' "$*" >&2
	exit 1
}

DAYS="${DAYS:-14}"
KEEP="${KEEP:-5}"
[[ "$DAYS" =~ ^[0-9]+$ && "$KEEP" =~ ^[0-9]+$ ]] || die "DAYS and KEEP are numbers: $DAYS, $KEEP"

# select_tags: the versions that go, of those on stdin, a line each: their
# first tag and their digest. An image's version is dev-* when each of its
# tags is. A time is RFC 3339's, as the API gives it, in UTC or with an
# offset.
select_tags() {
	jq -rs --argjson now "$NOW" --argjson days "$DAYS" --argjson keep "$KEEP" '
		def epoch:
			. as $s
			| (capture("^(?<t>[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2})(\\.[0-9]+)?(?<z>Z|[+-][0-9]{2}:[0-9]{2})$")
				// error("a version created at \($s), which is no RFC 3339 time"))
			| (.t + "Z" | fromdateiso8601)
				- (if .z == "Z" then 0
					else (if .z[0:1] == "-" then -1 else 1 end) * ((.z[1:3] | tonumber) * 3600 + (.z[4:6] | tonumber) * 60)
					end);
		[add // [] | .[] | (.metadata.container.tags // []) as $tags
			| select(($tags | length) > 0 and all($tags[]; startswith("dev-")))
			| {tag: $tags[0], digest: .name, t: (.created_at | epoch)}]
		| sort_by(-.t) | .[$keep:][]
		| select(.t < $now - $days * 86400) | "\(.tag) \(.digest)"'
}

if [[ "${1:-}" == select ]]; then
	[[ $# -eq 1 ]] || die "usage: NOW=<seconds> $0 select"
	: "${NOW:?}"
	select_tags | cut -d' ' -f1
	exit
fi

[[ $# -gt 0 ]] || die "usage: $0 ghcr.io/<owner>/<name>..."
: "${GH_TOKEN:?}"
NOW="$(date +%s)"
api="${GITHUB_API_URL:-https://api.github.com}"

# github ARGS...: curl against GitHub's API, with the token.
github() {
	curl -fsS -H "Authorization: Bearer $GH_TOKEN" -H 'Accept: application/vnd.github+json' \
		-H 'X-GitHub-Api-Version: 2022-11-28' "$@"
}

for repository in "$@"; do
	rest="${repository#ghcr.io/}"
	owner="${rest%%/*}"
	name="${rest#*/}"
	[[ "$repository" == ghcr.io/* && -n "$owner" && "$name" != "$rest" ]] ||
		die "$repository isn't ghcr.io/<owner>/<name>"
	kind=users
	if [[ "$(github "$api/users/$owner" | jq -r .type)" == Organization ]]; then
		kind=orgs
	fi
	package="$api/$kind/$owner/packages/container/${name//\//%2F}"

	# Every page of the package's versions, up to an empty one: the newest
	# KEEP are among all of them. No package is nothing to delete.
	pages="$(mktemp)"
	for ((page = 1; ; page++)); do
		out="$(mktemp)"
		code="$(curl -sS -o "$out" -w '%{http_code}' -H "Authorization: Bearer $GH_TOKEN" \
			-H 'Accept: application/vnd.github+json' -H 'X-GitHub-Api-Version: 2022-11-28' \
			"$package/versions?per_page=100&page=$page")"
		if [[ "$code" == 404 && $page -eq 1 ]]; then
			rm -f "$out"
			break
		fi
		[[ "$code" == 200 ]] || die "listing $owner/$name's versions: HTTP $code: $(head -c 300 "$out")"
		if [[ "$(jq length "$out")" -eq 0 ]]; then
			rm -f "$out"
			break
		fi
		cat "$out" >>"$pages"
		rm -f "$out"
	done
	selected="$(select_tags <"$pages")"
	rm -f "$pages"
	images=()
	[[ -z "$selected" ]] || mapfile -t images <<<"$selected"
	echo "delete-dev-images: $owner/$name: ${#images[@]} dev-* image(s) to delete"
	for image in "${images[@]}"; do
		CANDIDATE="$repository" TAG="${image%% *}" DIGEST="${image#* }" GH_TOKEN="$GH_TOKEN" \
			"$(dirname "$0")/delete-candidate.sh" </dev/null
	done
done
