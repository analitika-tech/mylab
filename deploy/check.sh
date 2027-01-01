#!/usr/bin/env bash
# Validates deploy/compose.yaml with .env.example, alone and with each
# override, the end-to-end suite's too (test/e2e/compose.test.yaml), and
# checks the rules of REL-01 on each merged configuration: no docker.sock, no
# DOCKER_HOST, no port of the master's, no image without an explicit version,
# and no no-new-privileges. The smoke test and the suite publish ports on
# 127.0.0.1 alone. It checks each of them without a mail server, as
# .env.example has none, and with one, and that the SMTP password's file is the
# empty smtp_password without one, and secrets/smtp_password with one.
# "make compose-check" runs it.
set -euo pipefail
cd "$(dirname "$0")"

status=0
if [[ ! -f smtp_password || -s smtp_password ]]; then
	echo "::error::deploy/smtp_password isn't an empty file: it stands in for the password without a mail server"
	status=1
fi
check() {
	local override="$1" host="$2" args what config want
	args=(--env-file .env.example -f compose.yaml)
	if [[ -n "$override" ]]; then
		args+=(-f "$override")
	fi
	what="deploy/compose.yaml${override:+ with $override}"
	what+="$([[ -n "$host" ]] && echo ", with a mail server" || echo ", without a mail server")"
	echo "MYLAB_SMTP_HOST=$host docker compose ${args[*]} config"
	if ! config="$(MYLAB_SMTP_HOST="$host" docker compose "${args[@]}" config --format json)"; then
		status=1
		return
	fi
	want="$PWD/${host:+secrets/}smtp_password"
	if [[ "$(jq -r .secrets.smtp_password.file <<<"$config")" != "$want" ]]; then
		echo "::error::$what doesn't take the SMTP password from $want"
		status=1
	fi
	if grep -q 'docker\.sock' <<<"$config"; then
		echo "::error::$what mounts docker.sock"
		status=1
	fi
	if jq -e '[.services[].environment // {} | keys[]] | any(. == "DOCKER_HOST")' <<<"$config" >/dev/null; then
		echo "::error::$what sets DOCKER_HOST"
		status=1
	fi
	if jq -e '.services.master.ports // [] | length > 0' <<<"$config" >/dev/null; then
		echo "::error::$what publishes a port of the master's"
		status=1
	fi
	if jq -e '[.services[].image] | any(test(":latest(@|$)") or (test(":") | not))' <<<"$config" >/dev/null; then
		echo "::error::$what has an image without an explicit version"
		status=1
	fi
	if jq -e '.services.master.security_opt // [] | any(test("no-new-privileges"))' <<<"$config" >/dev/null; then
		echo "::error::$what sets no-new-privileges, with which the master starts without its capabilities"
		status=1
	fi
	if [[ "$override" == smoke/* || "$override" == */test/e2e/* ]] &&
		jq -e '[.services[].ports // [] | .[] | .host_ip] | any(. != "127.0.0.1")' <<<"$config" >/dev/null; then
		echo "::error::$what publishes a port beyond 127.0.0.1"
		status=1
	fi
}
for override in "" compose.previous-kek.yaml smoke/compose.override.yaml ../test/e2e/compose.test.yaml; do
	check "$override" ""
	check "$override" smtp.example.com
done
exit "$status"
