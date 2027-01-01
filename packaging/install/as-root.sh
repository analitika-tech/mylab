#!/bin/sh
# Updates mylab on this server to the release that this script is from:
#
#   curl -fsSL https://github.com/analitika-tech/mylab/releases/latest/download/update.sh | sh
#
# and with --rollback goes back to the version before the last update:
#
#   curl -fsSL https://github.com/analitika-tech/mylab/releases/latest/download/update.sh | sh -s -- --rollback
#
# It checks first, and changes nothing until you've agreed. It backs up the
# database and the files that it replaces, and goes back to them by itself
# when the new version doesn't start: docs/site/operations/upgrade.md.
#
# The program is the text below, which runs as root, all of it: a rollback
# must never wait for sudo's password, least of all when the connection to
# the server is lost in the middle.
set -eu

program() {
	cat <<'END_OF_PROGRAM'
#@program@
END_OF_PROGRAM
}

main() {
	if [ "$(uname -s)" != Linux ]; then
		echo >&2 "Error: mylab's server runs on Linux, and this is $(uname -s). Run this on the server."
		exit 1
	fi
	text=$(program)
	# The program has its own text, for the process that watches over it.
	# shellcheck disable=SC2016
	run='program=$1; shift; eval "$program"'
	if [ "$(id -u)" = 0 ]; then
		exec sh -c "$run" update.sh "$text" "$@"
	fi
	if ! command -v sudo >/dev/null 2>&1; then
		echo >&2 "Error: You aren't root, and sudo isn't installed. Run this again as root."
		exit 1
	fi
	echo "The update runs as root, so sudo may ask for your password."
	# The user's login to a registry, when they have one.
	config=${DOCKER_CONFIG:-${HOME:-/}/.docker}
	if [ -e "$config/config.json" ]; then
		exec sudo env DOCKER_CONFIG="$config" sh -c "$run" update.sh "$text" "$@"
	fi
	exec sudo sh -c "$run" update.sh "$text" "$@"
}

# The last line, so that a download that breaks off runs nothing.
main "$@"
