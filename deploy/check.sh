#!/usr/bin/env bash
# Validates deploy/compose.yaml with .env.example, alone and with each
# override, the end-to-end suite's too (test/e2e/compose.test.yaml), and
# checks the rules of REL-01 on each merged configuration: no docker.sock, no
# DOCKER_HOST, no port of the master's, no image without an explicit version,
# and no no-new-privileges. The smoke test and the suite publish ports on
# 127.0.0.1 alone. "make compose-check" runs it.
set -euo pipefail
cd "$(dirname "$0")"

status=0
for override in "" compose.previous-kek.yaml smoke/compose.override.yaml ../test/e2e/compose.test.yaml; do
	args=(--env-file .env.example -f compose.yaml)
	if [[ -n "$override" ]]; then
		args+=(-f "$override")
	fi
	what="deploy/compose.yaml${override:+ with $override}"
	echo "docker compose ${args[*]} config"
	if ! config="$(docker compose "${args[@]}" config --format json)"; then
		status=1
		continue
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
done
exit "$status"
