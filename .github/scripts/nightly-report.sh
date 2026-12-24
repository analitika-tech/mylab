#!/usr/bin/env bash
# Reports a nightly run that failed (nightly.yml): an issue on the
# maintainers' Forgejo, where myLab's issues are, labelled bug, area:e2e and
# type:test, titled "Nightly e2e fails", with the run on GitHub, the commit,
# which jobs failed and the suite's failed areas. While such an issue is
# open, it comments on it instead, so a failure that lasts a week is one
# issue with a comment for each night.
#
# The environment: FORGEJO_URL (Forgejo's, such as
# https://forgejo.internal.analitika.tech), FORGEJO_REPOSITORY (such as
# analitika-tech/mylab), TOKEN (a Forgejo token that writes the repository's
# issues, the secret FORGEJO_TOKEN), RUN_URL, COMMIT, COMMIT_URL, VERSION,
# RESULTS (each job's result), AREAS (the areas asked for, if only some) and
# LOG (the suite's go test output, if it ran).
#
# Without TOKEN, it says so, as a notice, and reports nothing: the run has
# failed anyway. A Forgejo that the runner can't reach fails it, with an
# error that says so.
set -euo pipefail

: "${FORGEJO_URL:?}" "${FORGEJO_REPOSITORY:?}" "${RUN_URL:?}" "${RESULTS:?}"
if [[ -z "${TOKEN:-}" ]]; then
	echo "::notice::There's no secret FORGEJO_TOKEN, so no issue on Forgejo about this failure: $RUN_URL"
	exit 0
fi
API="${FORGEJO_URL%/}/api/v1/repos/$FORGEJO_REPOSITORY"
if ! curl -sS -o /dev/null --max-time 30 "${FORGEJO_URL%/}/api/v1/version"; then
	echo "::error::This runner can't reach $FORGEJO_URL, so no issue on Forgejo about this failure: set the repository variable FORGEJO_URL to an address of Forgejo's that the runners reach"
	exit 1
fi
title_prefix="Nightly e2e fails"
labels=(bug area:e2e type:test)

# api METHOD PATH [JSON]: the API's answer.
api() {
	local out code
	out="$(mktemp)"
	code="$(curl -sS -o "$out" -w '%{http_code}' -X "$1" -H "Authorization: token $TOKEN" \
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

# The open issue of an earlier night, if any.
open="$(api GET "/issues?state=open&type=issues&labels=area:e2e&limit=50" |
	jq -r --arg p "$title_prefix" '[.[] | select(.title | startswith($p))][0].number // empty')"
if [[ -n "$open" ]]; then
	api POST "/issues/$open/comments" "$(jq -n --arg body "$body" '{body: $body}')" >/dev/null
	echo "Commented on #$open"
	exit 0
fi

ids="$(api GET "/labels?limit=100" | jq -c --args '[.[] | select(.name as $n | $ARGS.positional | index($n)) | .id]' "${labels[@]}")"
number="$(api POST /issues "$(jq -n --arg title "$title_prefix since $(date -u '+%Y-%m-%d')" --arg body "$body" \
	--argjson labels "$ids" '{title: $title, body: $body, labels: $labels}')" | jq -r .number)"
echo "Opened #$number"
