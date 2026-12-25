#!/usr/bin/env bash
# Deletes a run's candidate image from GHCR, GitHub's container registry
# (build.yml): every version of its package that its push made, the index,
# which carries the tag, and each platform's and attestation's manifest,
# which GHCR lists as untagged versions of their own. So an image that
# didn't pass never stays in the registry, and one that did is in the
# platform's package, published by its digest.
#
#   CANDIDATE=ghcr.io/<owner>/<name> TAG=<tag> [DIGEST=sha256:...] \
#   GH_TOKEN=<token> .github/scripts/delete-candidate.sh
#
# such as CANDIDATE=ghcr.io/analitika-tech/mylab/platform-candidate, whose
# package is mylab/platform-candidate. Without DIGEST, it reads the tag's. A
# candidate that isn't there, as when the build failed before its push, is
# nothing to delete. GH_TOKEN is a GitHub token that deletes the package's
# versions: a workflow's GITHUB_TOKEN with packages: write, for a package
# that a workflow of its repository created. GHCR refuses to delete a
# package's last tagged version (HTTP 400), so when no version left would
# carry a tag, as when these are all of its versions, or the others are an
# earlier attempt's untagged leftovers, it deletes the package, which the
# next push makes again.
set -euo pipefail

die() {
	printf 'delete-candidate: %s\n' "$*" >&2
	exit 1
}

: "${CANDIDATE:?}" "${TAG:?}" "${GH_TOKEN:?}"
host="${CANDIDATE%%/*}"
rest="${CANDIDATE#*/}"
owner="${rest%%/*}"
name="${rest#*/}"
[[ "$host" == ghcr.io && -n "$owner" && -n "$name" && "$name" != "$rest" ]] ||
	die "CANDIDATE isn't ghcr.io/<owner>/<name>: $CANDIDATE"
api="${GITHUB_API_URL:-https://api.github.com}"

# github ARGS...: curl against GitHub's API, with the token.
github() {
	curl -fsS -H "Authorization: Bearer $GH_TOKEN" -H 'Accept: application/vnd.github+json' \
		-H 'X-GitHub-Api-Version: 2022-11-28' "$@"
}

# The package's API, an organization's or a user's.
kind=users
if [[ "$(github "$api/users/$owner" | jq -r .type)" == Organization ]]; then
	kind=orgs
fi
package="$api/$kind/$owner/packages/container/${name//\//%2F}"

# Every version of the package, as one JSON array: [] when there's no
# package.
versions="[]"
for ((page = 1; ; page++)); do
	out="$(mktemp)"
	code="$(curl -sS -o "$out" -w '%{http_code}' -H "Authorization: Bearer $GH_TOKEN" \
		-H 'Accept: application/vnd.github+json' -H 'X-GitHub-Api-Version: 2022-11-28' \
		"$package/versions?per_page=100&page=$page")"
	if [[ "$code" == 404 && $page -eq 1 ]]; then
		rm -f "$out"
		echo "delete-candidate: $owner/$name isn't there"
		exit 0
	fi
	[[ "$code" == 200 ]] || die "listing $owner/$name's versions: HTTP $code: $(head -c 300 "$out")"
	[[ "$(jq length "$out")" -gt 0 ]] || {
		rm -f "$out"
		break
	}
	versions="$(jq -s 'add' <(printf '%s\n' "$versions") "$out")"
	rm -f "$out"
done

digest="${DIGEST:-}"
if [[ -z "$digest" ]]; then
	digest="$(jq -r --arg tag "$TAG" '[.[] | select(.metadata.container.tags | index($tag))][0].name // empty' <<<"$versions")"
fi
if [[ -z "$digest" ]]; then
	echo "delete-candidate: $owner/$name has no $TAG"
	exit 0
fi

# The index's manifests, the platforms' and the attestations', from the
# registry, with a pull token for the repository.
token="$(curl -fsS -u "${GITHUB_ACTOR:-x-access-token}:$GH_TOKEN" \
	"https://ghcr.io/token?service=ghcr.io&scope=repository:$owner/$name:pull" | jq -r .token)"
echo "::add-mask::$token"
accept='application/vnd.oci.image.index.v1+json,application/vnd.docker.distribution.manifest.list.v2+json'
accept+=',application/vnd.oci.image.manifest.v1+json,application/vnd.docker.distribution.manifest.v2+json'
digests=("$digest")
while read -r child; do
	[[ -n "$child" ]] && digests+=("$child")
done < <(curl -fsS -H "Authorization: Bearer $token" -H "Accept: $accept" \
	"https://ghcr.io/v2/$owner/$name/manifests/$digest" 2>/dev/null | jq -r '.manifests[]?.digest' 2>/dev/null || :)

# Their versions' IDs, and how many of the versions that would be left
# carry a tag.
ids="$(jq -r --args '.[] | select(.name as $n | $ARGS.positional | index($n)) | "\(.id) \(.name)"' "${digests[@]}" <<<"$versions")"
tagged="$(jq -r --args '[.[] | select(.name as $n | $ARGS.positional | index($n) | not)
	| select((.metadata.container.tags // []) | length > 0)] | length' "${digests[@]}" <<<"$versions")"
count="$(grep -c . <<<"$ids" || :)"
if [[ "$count" -eq 0 ]]; then
	echo "delete-candidate: $owner/$name has no version $digest"
	exit 0
fi

# remove URL WHAT: DELETE against GitHub's API, with GitHub's answer when it
# refuses.
remove() {
	local out code
	out="$(mktemp)"
	code="$(curl -s -o "$out" -w '%{http_code}' -X DELETE -H "Authorization: Bearer $GH_TOKEN" \
		-H 'Accept: application/vnd.github+json' -H 'X-GitHub-Api-Version: 2022-11-28' "$1")"
	case "$code" in
	204) echo "delete-candidate: deleted $2" ;;
	404) echo "delete-candidate: $2 isn't there" ;;
	*) die "deleting $2: HTTP $code: $(head -c 300 "$out")" ;;
	esac
	rm -f "$out"
}

if [[ "$tagged" -eq 0 ]]; then
	remove "$package" "the package $owner/$name, of which no tagged version but $TAG's was left"
	exit 0
fi
while read -r id version; do
	remove "$package/versions/$id" "$owner/$name $version"
done <<<"$ids"
