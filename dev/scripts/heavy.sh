#!/bin/sh
# heavy.sh COMMAND [ARG...]: runs a heavy job, such as make check, a test
# run, lint, an image build or the end-to-end suite, under the machine's
# heavy lock, so that only one of them runs at a time (DEV-01). It waits for
# the lock while another job holds it.
#
# - The lock is the directory heavy in the shared tree's dev/.secrets/locks/,
#   which every worktree of the repository shares: git's common directory
#   names the shared tree. MYLAB_LOCKS names another directory.
# - The job runs at a lower priority (nice), and Go builds and tests with
#   GOFLAGS=-p=6, half of the laptop's 12 cores, unless GOFLAGS sets -p
#   already.
# - A job that holds the lock passes it on to the jobs it starts, through
#   MYLAB_HEAVY_HELD: make check runs lint and test-changed under its own lock.
# - A lock whose process is gone is taken over.
# - On the runners (CI=true), the command just runs: each job has its runner.
set -eu

if [ "$#" -eq 0 ]; then
	echo >&2 'usage: heavy.sh COMMAND [ARG...]'
	exit 2
fi

if [ "${CI:-}" = true ] || [ "${GITHUB_ACTIONS:-}" = true ] || [ -n "${MYLAB_HEAVY_HELD:-}" ]; then
	exec "$@"
fi

case " ${GOFLAGS:-} " in
*" -p="* | *" -p "*) ;;
*) GOFLAGS="${GOFLAGS:+$GOFLAGS }-p=6" ;;
esac
export GOFLAGS

if [ -z "${MYLAB_LOCKS:-}" ]; then
	common="$(git rev-parse --path-format=absolute --git-common-dir 2>/dev/null)" || {
		echo >&2 'heavy: not in a git repository: set MYLAB_LOCKS to the locks directory'
		exit 1
	}
	MYLAB_LOCKS="$(dirname "$common")/dev/.secrets/locks"
fi
mkdir -p "$MYLAB_LOCKS"
lock="$MYLAB_LOCKS/heavy"

# The lock's owner: its PID, where it runs, and what.
owner() { cat "$lock/owner" 2>/dev/null || echo 'unknown'; }

waited=0
while ! mkdir "$lock" 2>/dev/null; do
	pid="$(sed -n 's/^pid=//p' "$lock/owner" 2>/dev/null || true)"
	if [ -n "$pid" ] && ! kill -0 "$pid" 2>/dev/null; then
		echo >&2 "heavy: taking over the lock of process $pid, which is gone"
		rm -rf "$lock"
		continue
	fi
	if [ "$waited" -eq 0 ]; then
		printf >&2 'heavy: waiting for the heavy job that holds %s:\n%s\n' "$lock" "$(owner | sed 's/^/  /')"
	fi
	sleep 5
	waited=$((waited + 5))
	if [ $((waited % 300)) -eq 0 ]; then
		echo >&2 "heavy: still waiting, $((waited / 60)) minutes so far"
	fi
done
trap 'rm -rf "$lock"' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
{
	echo "pid=$$"
	echo "dir=$PWD"
	echo "command=$*"
	echo "since=$(date -u +%Y-%m-%dT%H:%M:%SZ)"
} >"$lock/owner"
if [ "$waited" -gt 0 ]; then
	echo >&2 "heavy: got the lock after ${waited}s"
fi

MYLAB_HEAVY_HELD=1
export MYLAB_HEAVY_HELD
# Not exec: the trap removes the lock when the job ends.
nice -n 10 "$@"
