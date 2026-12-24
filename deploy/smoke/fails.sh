#!/usr/bin/env bash
# The smoke test's runs that must fail (REL-01), which "make smoke" runs after
# the smoke test, and CI ran until E2E-03: the master without the KILL
# capability, which doesn't start, and with no-new-privileges, under which it
# starts without its capabilities (DESIGN §6.7). Each run must fail, with the
# line that says why.
#
# Usage: deploy/smoke/fails.sh [IMAGE]
#
# IMAGE is mylab-platform:smoke by default, as for deploy/smoke/run.sh, whose
# environment variables apply.
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
image="${1:-mylab-platform:smoke}"
work="$(mktemp -d "${TMPDIR:-/tmp}/mylab-smoke-fails.XXXXXX")"
trap 'rm -rf "$work"' EXIT

# fails_with NAME WANT: the smoke test, with stdin as one more compose file,
# must fail with a line that contains WANT.
fails_with() {
	local file="$work/$1.yaml" log="$work/$1.log"
	cat >"$file"
	if SMOKE_COMPOSE_FILE="$file" "$here/run.sh" "$image" >"$log" 2>&1; then
		cat "$log" >&2
		echo >&2 "smoke: FAIL: the smoke test passed with $1"
		return 1
	fi
	if ! grep -qF "smoke: FAIL: $2" "$log"; then
		cat "$log" >&2
		echo >&2 "smoke: FAIL: the smoke test failed with $1, but not because $2"
		return 1
	fi
	echo >&2 "smoke: with $1, it fails as it must: $(grep -F "smoke: FAIL: $2" "$log")"
}

fails_with no-kill "the master's container stopped" <<'EOF'
services:
  master:
    cap_add: !override [SETUID, SETGID, CHOWN]
EOF
fails_with no-new-privileges "the master's CapPrm" <<'EOF'
services:
  master:
    security_opt: [no-new-privileges:true]
EOF
echo >&2 "smoke: both runs that must fail failed"
