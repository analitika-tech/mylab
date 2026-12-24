#!/usr/bin/env bash
# Reports a nightly run that failed (nightly.yml): an issue in the GitHub
# repository, labelled bug, area:e2e and type:test, titled "Nightly e2e
# fails", with the run, the commit, which jobs failed and the suite's failed
# areas. While such an issue is open, it comments on it instead, so a
# failure that lasts a week is one issue with a comment for each night.
#
# The environment: GH_TOKEN (the job's own token, GITHUB_TOKEN, which the
# job's permissions grant issues: write), GITHUB_REPOSITORY (such as
# analitika-tech/mylab) and GITHUB_API_URL, which Actions sets, RUN_URL,
# COMMIT, COMMIT_URL, VERSION, RESULTS (each job's result), AREAS (the areas
# asked for, if only some) and LOG (the suite's go test output, if it ran).
# It creates the labels that the repository doesn't have yet.
set -euo pipefail

: "${GH_TOKEN:?}" "${GITHUB_REPOSITORY:?}" "${RUN_URL:?}" "${RESULTS:?}"
API="${GITHUB_API_URL:-https://api.github.com}/repos/$GITHUB_REPOSITORY"
title_prefix="Nightly e2e fails"
labels=(bug area:e2e type:test)

# api METHOD PATH [JSON]: the API's answer.
api() {
	local out code
	out="$(mktemp)"
	code="$(curl -sS -o "$out" -w '%{http_code}' -X "$1" -H "Authorization: Bearer $GH_TOKEN" \
		-H 'Accept: application/vnd.github+json' -H 'X-GitHub-Api-Version: 2022-11-28' \
		-H 'Content-Type: application/json' ${3:+--data "$3"} "$API$2")"
	if [[ "$code" != 2* ]]; then
		echo "::error::$1 $2: HTTP $code: $(head -c 500 "$out")" >&2
		return 1
	fi
	cat "$out"
}

# What failed: the jobs, and the suite's areas, from its go test output.
failed_areas=""
if [[ -n "${LOG:-}" && -s "$LOG" ]]; then
	failed_areas="$(sed -n 's/^ *--- FAIL: TestE2E\/\([^ ]*\).*/\1/p' "$LOG" | sort -u)"
fi
body="$(
	echo "The nightly end-to-end run failed on $(date -u '+%Y-%m-%d'): $RUN_URL"
	echo
	echo "- Commit: [${COMMIT:0:10}]($COMMIT_URL), version \`${VERSION:-?}\`"
	echo "- Jobs: $RESULTS"
	if [[ -n "${AREAS:-}" ]]; then
		echo "- Areas asked for: \`$AREAS\`"
	fi
	if [[ -n "$failed_areas" ]]; then
		echo "- Failed areas: $(sed 's/.*/`&`/' <<<"$failed_areas" | paste -sd, - | sed 's/,/, /g')"
		echo
		echo "The run's artifact \`e2e-logs\` has the suite's output (\`go-test.log\`), the services' logs and the workers' journals."
	elif [[ -n "${LOG:-}" ]]; then
		echo
		echo "The suite didn't run, or left no output: the run's log says what failed first."
	fi
)"

# The open issue of an earlier night, if any: the list has pull requests
# too, which have a pull_request.
open="$(api GET "/issues?state=open&labels=area:e2e&per_page=100" |
	jq -r --arg p "$title_prefix" '[.[] | select(.pull_request == null and (.title | startswith($p)))][0].number // empty')"
if [[ -n "$open" ]]; then
	api POST "/issues/$open/comments" "$(jq -n --arg body "$body" '{body: $body}')" >/dev/null
	echo "Commented on #$open"
	exit 0
fi

# The labels: those that the repository doesn't have yet first.
existing="$(api GET "/labels?per_page=100" | jq -r '.[].name')"
for label in "${labels[@]}"; do
	if ! grep -qxF -- "$label" <<<"$existing"; then
		api POST /labels "$(jq -n --arg name "$label" '{name: $name, color: "ededed"}')" >/dev/null
	fi
done
number="$(api POST /issues "$(jq -n --arg title "$title_prefix since $(date -u '+%Y-%m-%d')" --arg body "$body" \
	'{title: $title, body: $body, labels: $ARGS.positional}' --args "${labels[@]}")" | jq -r .number)"
echo "Opened #$number"
