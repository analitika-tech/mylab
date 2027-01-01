#!/usr/bin/env bash
# The production deployment's smoke test (REL-01). It lays out a copy of
# deploy/ as docs/site/operations/install.md does, with deploy/layout.sh, starts it with
# smoke/compose.override.yaml (the image under test, Caddy with its internal
# CA for localhost) and without email, as a new install may be, and checks,
# through Caddy over HTTPS, trusting that CA:
#
#   - the master's container turns healthy;
#   - the master runs as uid 10001, with CHOWN, KILL, SETGID and SETUID and
#     no other capability, without no-new-privileges; no docker.sock is
#     mounted; and the startup log says that runs are isolated (DESIGN §6.7);
#   - /readyz answers 200;
#   - the admin's setup, with the setup token from the log, and password
#     sign-in;
#   - without mail settings, the startup log warns of it, and a sign-in link
#     is refused; with only some of them, the master refuses to start;
#   - /api/v1/events sends its first heartbeat within 20s: Caddy flushes
#     server-sent events;
#   - the worker downloads' checksums are those of the image's SHA256SUMS;
#   - the docs' versions are the master's own, then those of the earlier
#     releases that the image carries in /usr/share/mylab/docs (REL-04),
#     and each serves its index;
#   - "ansible collection install" and "ansible python install" install a
#     small collection from Galaxy and a Python package from PyPI, with its
#     dependencies, which "ansible python remove" removes with it (RUN-05);
#   - the master stops cleanly, and after docker compose down and up -d, which
#     recreates its container, the admin still signs in, and "ansible list"
#     still shows the collection.
#
# Usage: deploy/smoke/run.sh [IMAGE]
#
# IMAGE is mylab-platform:smoke by default, which "make smoke" builds. It
# needs Docker with Compose, curl, jq and openssl, and internet access. The environment may set:
#
#   SMOKE_HTTPS_PORT     the port on 127.0.0.1 that Caddy publishes; 8443
#   SMOKE_VERSION        the version that /version must report for the
#                        master and its worker binaries
#   SMOKE_OUT            a directory that gets version.json, the master's
#                        /version, and worker-SHA256SUMS, the image's
#                        SHA256SUMS that the master serves; and the
#                        services' logs, when a check fails
#   SMOKE_COMPOSE_FILE   one more override, applied last, such as CI's runs
#                        that must fail
#   MYLAB_SUBNET         the compose network's subnet; 172.30.0.0/24
#
# A failed check prints a line that starts with "smoke: FAIL:". The test runs
# as the compose project mylab-smoke, which it removes, volumes included,
# when it ends.
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
deploy="$(dirname "$here")"
image="${1:-mylab-platform:smoke}"
port="${SMOKE_HTTPS_PORT:-8443}"
out="${SMOKE_OUT:-}"
base="https://localhost:$port"
email=admin@smoke.test
password='correct horse battery staple'
# The master's capabilities, as /proc shows the sets: CAP_CHOWN (bit 0),
# CAP_KILL (5), CAP_SETGID (6) and CAP_SETUID (7).
caps=00000000000000e1

log() { printf 'smoke: %s\n' "$*" >&2; }
fail() {
	printf 'smoke: FAIL: %s\n' "$*" >&2
	exit 1
}

work="$(mktemp -d "${TMPDIR:-/tmp}/mylab-smoke.XXXXXX")"
dir="$work/deploy"
export MYLAB_SMOKE_IMAGE="$image" SMOKE_HTTPS_PORT="$port"

files=(-f "$dir/compose.yaml" -f "$dir/smoke/compose.override.yaml")
if [[ -n "${SMOKE_COMPOSE_FILE:-}" ]]; then
	files+=(-f "$SMOKE_COMPOSE_FILE")
fi
compose() {
	docker compose --project-name mylab-smoke --project-directory "$dir" "${files[@]}" "$@"
}

cleanup() {
	local status=$?
	if [[ $status -ne 0 ]]; then
		if [[ -n "$out" ]]; then
			mkdir -p "$out"
			compose logs --no-color --timestamps >"$out/compose.log" 2>&1 || true
			log "the services' logs are in $out/compose.log"
		else
			log "the services' logs:"
			compose logs --no-color --tail 200 >&2 || true
		fi
	fi
	compose down --volumes --remove-orphans --timeout 45 >/dev/null 2>&1 || true
	"$deploy/layout.sh" remove "$dir" "$image" >/dev/null 2>&1 || true
	rm -rf "$work"
	exit "$status"
}
trap cleanup EXIT

# The deployment's directory, as docs/site/operations/install.md lays it out, with the
# smoke test's override, and without email, which is optional.
"$deploy/layout.sh" create "$dir" "$image" </dev/null
mkdir "$dir/smoke"
cp "$here/compose.override.yaml" "$here/Caddyfile" "$dir/smoke/"

# master_container prints the ID of the master's container, running or not.
master_container() {
	local id
	id="$(compose ps --all --quiet master)"
	[[ -n "$id" ]] || fail "the master has no container"
	printf '%s\n' "$id"
}

# wait_healthy waits up to 2 minutes for the master's container to turn
# healthy, and fails as soon as it turns unhealthy, stops or restarts.
wait_healthy() {
	local id state deadline=$((SECONDS + 120))
	id="$(master_container)"
	while :; do
		state="$(docker inspect --format '{{.State.Status}} {{if .State.Health}}{{.State.Health.Status}}{{end}} {{.RestartCount}}' "$id")"
		case "$state" in
		"running healthy 0") return 0 ;;
		"running unhealthy 0") fail "the master's container is unhealthy: /readyz fails, and its log says why" ;;
		running\ *\ 0) ;;
		*) fail "the master's container stopped, or restarted: $state (status, health, restarts)" ;;
		esac
		((SECONDS < deadline)) || fail "the master's container isn't healthy after 2 minutes: $state"
		sleep 1
	done
}

# api ARGS...: curl, through Caddy, trusting its internal CA. localhost is
# 127.0.0.1, where the port is published, rather than ::1.
api() {
	curl --silent --show-error --cacert "$work/root.crt" --resolve "localhost:$port:127.0.0.1" "$@"
}

# wait_ready waits up to a minute for /readyz to answer 200 through Caddy,
# which first gets its certificate.
wait_ready() {
	local code deadline=$((SECONDS + 60))
	while :; do
		if [[ ! -s "$work/root.crt" ]]; then
			compose exec -T caddy cat /data/caddy/pki/authorities/local/root.crt >"$work/root.crt" 2>/dev/null || true
		fi
		code="$(api --output "$work/readyz.json" --write-out '%{http_code}' "$base/readyz" 2>/dev/null)" || code=000
		if [[ "$code" == 200 ]]; then
			jq -e '.status == "ok"' "$work/readyz.json" >/dev/null || fail "/readyz answered 200 with $(cat "$work/readyz.json")"
			return 0
		fi
		((SECONDS < deadline)) || fail "/readyz didn't answer 200 through Caddy within a minute: the last answer was $code"
		sleep 1
	done
}

sign_in() {
	api --fail-with-body -X POST "$base/api/v1/auth/password" -H 'Content-Type: application/json' \
		-d "$(jq -n --arg e "$email" --arg p "$password" '{email: $e, password: $p}')" |
		jq -er .token || fail "the admin's password sign-in failed"
}

log "starting the deployment with $image"
compose up --detach --quiet-pull
wait_healthy
log "the master's container is healthy"

# The process checks. With init: true, PID 1 is Docker's init, which runs
# as the image's user and carries the container's bounding set; the master
# is its child, and gains its capabilities from its binary's file
# capabilities when the init executes it.
init_status="$(compose exec -T master cat /proc/1/status)"
pids="$(compose exec -T master sh -c 'for d in /proc/[0-9]*; do
	[ "$(cat "$d/comm" 2>/dev/null)" = mylab-master ] && grep -q "^PPid:[[:space:]]*1$" "$d/status" && echo "${d#/proc/}"
done; true')"
[[ "$pids" =~ ^[0-9]+$ ]] || fail "want one mylab-master process, the init's child, but found: ${pids:-none}"
master_status="$(compose exec -T master cat "/proc/$pids/status")"
# field NAME STATUS prints a field of a /proc/<pid>/status, its values
# separated by single spaces.
field() { awk -v k="$1:" '$1 == k { $1 = ""; sub(/^ /, ""); print }' <<<"$2"; }
want() {
	local got
	got="$(field "$2" "$3")"
	[[ "$got" == "$4" ]] || fail "$1's $2 is '$got', not '$4'"
}
want "PID 1" Uid "$init_status" "10001 10001 10001 10001"
want "PID 1" CapBnd "$init_status" "$caps"
want "the master" Uid "$master_status" "10001 10001 10001 10001"
want "the master" Gid "$master_status" "10001 10001 10001 10001"
for set in CapPrm CapEff CapBnd; do
	want "the master" "$set" "$master_status" "$caps"
done
want "the master" NoNewPrivs "$master_status" 0
log "the master runs as uid 10001 with exactly CHOWN, KILL, SETGID and SETUID"

mounts="$(docker inspect --format '{{range .Mounts}}{{.Source}} {{.Destination}}{{"\n"}}{{end}}' "$(master_container)")"
if grep -q docker.sock <<<"$mounts"; then
	fail "the master's container mounts docker.sock"
fi
if compose exec -T master sh -c 'ls /var/run/docker.sock /run/docker.sock' >/dev/null 2>&1; then
	fail "the master's container has a docker.sock"
fi
log "no docker.sock is mounted"

# The runner logs its mode once it's ready, before the HTTP server starts.
compose logs --no-color --no-log-prefix master |
	jq -Rce 'fromjson? | select(.msg == "playbook runner ready" and .isolated == true)' >/dev/null ||
	fail "the master's startup log doesn't say that runs are isolated"
log "the startup log says that runs are isolated"

compose logs --no-color --no-log-prefix master |
	jq -Rce 'fromjson? | select(.level == "WARN" and (.msg | startswith("the SMTP settings are missing")) and (.without_email | length) > 0)' >/dev/null ||
	fail "the master's startup log doesn't warn that email isn't set up"
log "without mail settings, the startup log warns that email isn't set up"

wait_ready
log "/readyz answers 200 through Caddy"

# Setup opens with a token that only the log shows (DESIGN §6.3).
setup_token="$(compose logs --no-color --no-log-prefix master |
	jq -Rr 'fromjson? | select(.level == "WARN") | .msg | capture("setup token (?<t>mlb_[^ ]+)$").t' | tail -n 1)"
[[ -n "$setup_token" ]] || fail "the master's log shows no setup token"
api --fail-with-body --output /dev/null -X POST "$base/api/v1/setup/admin" -H 'Content-Type: application/json' \
	-d "$(jq -n --arg t "$setup_token" --arg e "$email" --arg p "$password" \
		'{setup_token: $t, email: $e, display_name: "Smoke Admin", password: $p}')" ||
	fail "the admin's setup failed"
token="$(sign_in)"
api --fail-with-body -H "Authorization: Bearer $token" "$base/api/v1/me" |
	jq -e --arg e "$email" '.email == $e' >/dev/null || fail "GET /api/v1/me didn't answer the admin"
log "the admin is set up, and signs in with the password"
api -X POST "$base/api/v1/auth/sign-in-links" -H 'Content-Type: application/json' -d "$(jq -n --arg e "$email" '{email: $e}')" |
	jq -e '.status == 409 and .code == "email_not_configured"' >/dev/null || fail "a sign-in link without email isn't refused with email_not_configured"
log "a sign-in link is refused, since email isn't set up"

# The stream sends "retry" at once, and its first ": ping" 15s later.
# Unless Caddy flushes each write, the ping doesn't arrive within 20s.
if ! grep -q -m 1 '^: ping' < <(api --no-buffer --max-time 20 -H "Authorization: Bearer $token" \
	-H 'Accept: text/event-stream' "$base/api/v1/events" 2>/dev/null); then
	fail "/api/v1/events sent no heartbeat through Caddy within 20s"
fi
log "/api/v1/events sends its heartbeat through Caddy"

api --fail-with-body "$base/version" >"$work/version.json" || fail "GET /version failed"
if [[ -n "${SMOKE_VERSION:-}" ]]; then
	jq -e --arg v "$SMOKE_VERSION" '.version == $v and .worker_version == $v and .cli_version == $v' "$work/version.json" >/dev/null ||
		fail "/version answered $(cat "$work/version.json"), not version $SMOKE_VERSION"
fi
log "/version: $(jq -c . "$work/version.json")"

docker run --rm --network none --entrypoint cat "$image" /usr/share/mylab/worker/SHA256SUMS >"$work/worker-SHA256SUMS"
for arch in amd64 arm64; do
	want_sum="$(awk -v p="linux/$arch/mylab-worker" '$2 == p { print $1 }' "$work/worker-SHA256SUMS")"
	got_sum="$(api --fail-with-body -H "Authorization: Bearer $token" "$base/api/v1/worker/downloads/linux/$arch/sha256" |
		awk '{ print $1 }')"
	[[ -n "$want_sum" && "$got_sum" == "$want_sum" ]] ||
		fail "the master serves linux/$arch's worker with the checksum '$got_sum', not the image's, '$want_sum'"
done
log "the master serves the image's worker binaries"

# labctl for this machine, without a credential, as people install it.
docker run --rm --network none --entrypoint cat "$image" /usr/share/mylab/cli/SHA256SUMS >"$work/cli-SHA256SUMS"
cli_os="$(uname -s | tr '[:upper:]' '[:lower:]')"
case "$(uname -m)" in x86_64) cli_arch=amd64 ;; *) cli_arch=arm64 ;; esac
cli="$base/api/v1/cli/downloads/$cli_os/$cli_arch"
api --fail-with-body --output "$work/labctl" "$cli" || fail "the download of labctl for $cli_os/$cli_arch failed"
want_sum="$(awk -v p="$cli_os/$cli_arch/labctl" '$2 == p { print $1 }' "$work/cli-SHA256SUMS")"
got_sum="$(openssl dgst -sha256 "$work/labctl" | awk '{ print $NF }')"
[[ -n "$want_sum" && "$got_sum" == "$want_sum" && "$(api --fail-with-body "$cli/sha256")" == "$want_sum  labctl" ]] ||
	fail "labctl for $cli_os/$cli_arch has the checksum '$got_sum', not the image's, '$want_sum'"
chmod +x "$work/labctl"
[[ "$("$work/labctl" version | sed -n 's/^version: //p')" == "$(jq -r .version "$work/version.json")" ]] ||
	fail "the downloaded labctl isn't of the master's version: $("$work/labctl" version)"
log "the master serves the image's labctl, which runs"

# The docs, without a credential: the master's own version's, then those of
# the earlier releases that the image carries (REL-04), newest first, each
# with its index.
docker run --rm --network none --entrypoint sh "$image" -c \
	'for f in /usr/share/mylab/docs/*/VERSION; do [ -f "$f" ] && echo "$(basename "$(dirname "$f")") $(cat "$f")"; done; true' |
	sort -t . -k 1,1nr -k 2,2nr >"$work/docs-versions"
want="$(echo "current $(jq -r .version "$work/version.json")"; cat "$work/docs-versions")"
got="$(api --fail-with-body "$base/api/v1/docs/versions" | jq -r '.items[] | "\(.slug) \(.version)"')" ||
	fail "GET /api/v1/docs/versions failed"
[[ "$got" == "$want" ]] ||
	fail "the master serves the docs of $(paste -s -d , - <<<"$got"), not those of the image, $(paste -s -d , - <<<"$want")"
while read -r slug version; do
	page="$(api --fail-with-body "$base/api/v1/docs/$slug/pages/index?format=markdown")" ||
		fail "the index of the docs of $version, $slug, failed: $page"
	[[ -n "$page" ]] || fail "the index of the docs of $version, $slug, is empty"
done <<<"$got"
log "the master serves the docs of $(paste -s -d , - <<<"$got"), and the index of each"

# What playbook runs can use besides the image's (RUN-05). ansible_cli runs a
# command of "mylab-master ansible", and install one that downloads, again if
# Galaxy or PyPI doesn't answer.
ansible_cli() { compose exec -T master mylab-master ansible "$@"; }
install() {
	local i
	for i in 1 2 3; do
		ansible_cli "$@" >&2 && return 0
		log "ansible $*: attempt $i failed"
		sleep $((i * 10))
	done
	fail "ansible $* failed three times"
}
# listed NAME prints where "ansible list" says that NAME is from, and its
# version.
listed() {
	ansible_cli list | awk -v n="$1" '$1 == n { print }' | tr -s ' '
}
collection="community.proxmox 2.1.0 installed"
install collection install community.proxmox:2.1.0
[[ "$(listed community.proxmox)" == "$collection" ]] || fail "ansible list shows '$(listed community.proxmox)', not '$collection'"
install python install requests==2.34.2
[[ "$(listed requests)" == "requests 2.34.2 installed" && "$(listed urllib3)" == *" installed, a dependency" ]] ||
	fail "ansible list doesn't show requests and its dependency: $(ansible_cli list)"
ansible_cli python remove requests >&2 || fail "ansible python remove failed"
[[ -z "$(listed requests)$(listed urllib3)" ]] || fail "ansible python remove left requests or its dependency"
log "ansible installs a collection, and installs and removes a Python package with its dependencies"

if [[ -n "$out" ]]; then
	mkdir -p "$out"
	cp "$work/version.json" "$work/worker-SHA256SUMS" "$work/cli-SHA256SUMS" "$out/"
fi

# A stop within stop_grace_period exits 0 (DESIGN §4).
compose stop master >/dev/null 2>&1
code="$(docker inspect --format '{{.State.ExitCode}}' "$(master_container)")"
[[ "$code" == 0 ]] || fail "the master exited with $code when it stopped"
log "the master stops cleanly"

# Only some of the mail settings are a mistake, which stops the start.
if partial="$(MYLAB_MAIL_FROM=mylab@example.com compose run --rm --no-deps -T master serve 2>&1 </dev/null)"; then
	fail "the master started with a sender and no mail server"
fi
grep -q 'MYLAB_SMTP_HOST: required' <<<"$partial" || fail "with a sender and no mail server, the master says: $partial"
log "with a sender and no mail server, the master refuses to start"

compose down --timeout 45 >/dev/null 2>&1
compose up --detach --quiet-pull
wait_healthy
wait_ready
sign_in >/dev/null
log "after down and up, the admin still signs in"
[[ "$(listed community.proxmox)" == "$collection" ]] ||
	fail "once the container is recreated, ansible list shows '$(listed community.proxmox)', not '$collection'"
log "after down and up, the installed collection is still there"

log "passed"
