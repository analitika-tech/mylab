#!/usr/bin/env bash
# The end-to-end suite's environment (E2E-03), which make e2e, e2e-up,
# e2e-run and e2e-down run:
#
#   test/e2e/env.sh up     lays out the deployment and the suite's secrets in
#                          test/e2e/.work/, starts the environment, waits until
#                          every service is healthy, seeds the registry, and
#                          checks that the client reaches https://mylab.test
#   test/e2e/env.sh run    runs the suite against it: E2E_RUN, a regexp, picks
#                          the areas
#   test/e2e/env.sh down   removes it, volumes included, and test/e2e/.work/
#   test/e2e/env.sh all    up, run and down, unless E2E_KEEP=1 keeps it
#
# and, for a pull request's e2e job (ci.yml), which keeps the environment as
# the setup areas leave it on its runner (test/e2e/snapshot.sh):
#
#   test/e2e/env.sh snapshot KEY       keeps the running environment
#   test/e2e/env.sh restore KEY        starts it from the snapshot with that
#                                      key, in place of up and areas 1 to 14;
#                                      exits with 3, and leaves nothing, when
#                                      there's none
#   test/e2e/env.sh drop-snapshot      deletes the snapshot
#
# The environment may set:
#
#   E2E_IMAGE        the platform image under test; mylab-platform:e2e
#   E2E_VERSION      the version that /version must report for the master,
#                    its worker binaries and labctl; up needs it
#   E2E_WORKER_IMAGE the worker's image of that version, which up loads into
#                    ext-k8s, the customer's cluster (K8S-11);
#                    mylab-worker:$E2E_VERSION. none loads none: areas 27
#                    and 40 need it
#
# run and down use the image, the version and the ports that up started the
# environment with, which test/e2e/.work/deploy/.env keeps.
#   E2E_HTTPS_PORT   the port on 127.0.0.1 that Caddy publishes; 8443
#   E2E_MAIL_PORT    the port on 127.0.0.1 of Mailpit's API; 8025
#   E2E_NET          the first three octets of the compose network's /24;
#                    10.241.0
#   E2E_RUN          a regexp of the areas to run, such as 09 or servers
#   E2E_KEEP         1 keeps the environment after "all"
#   E2E_OUT          where the recording goes; test/e2e/out
#
# The suite's secrets are its own: a CA, the certificates of mylab.test,
# mailpit and Dex, the passwords of the registry and of Dex's users, Dex's
# client secret and the master's KEK, all made here.
# Nothing mounts the host's Docker socket, and every port is on 127.0.0.1.
#
# It needs Docker with Compose, openssl and Go.
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
repo="$(cd "$here/../.." && pwd)"
work="$here/.work"
dir="$work/deploy"
secrets="$work/secrets"
out="${E2E_OUT:-$here/out}"
image="${E2E_IMAGE:-mylab-platform:e2e}"
net="${E2E_NET:-10.241.0}"
https_port="${E2E_HTTPS_PORT:-8443}"
mail_port="${E2E_MAIL_PORT:-8025}"
project=mylab-e2e

log() { printf 'e2e: %s\n' "$*" >&2; }
die() {
	printf 'e2e: %s\n' "$*" >&2
	exit 1
}

# compose_files prints the environment's compose files, separated by colons.
compose_files() {
	printf '%s' "$dir/compose.yaml:$here/compose.test.yaml"
	# A restored environment's (snapshot.sh).
	[[ ! -f "$dir/snapshot.yaml" ]] || printf ':%s' "$dir/snapshot.yaml"
}

compose() {
	COMPOSE_FILE="$(compose_files)" docker compose -p "$project" --env-file "$dir/.env" --project-directory "$dir" "$@"
}

# cert NAME: a certificate for the host NAME, from the suite's CA, into
# $secrets/NAME.crt and NAME.key. It has the key identifiers that Python
# 3.13's strict verification wants, as the VMs' Ansible downloads the
# worker through Caddy.
cert() {
	local name="$1"
	openssl req -new -nodes -newkey rsa:2048 -subj "/CN=$name" \
		-keyout "$secrets/$name.key" -out "$secrets/$name.csr" 2>/dev/null
	cat >"$secrets/$name.cnf" <<EOF
[leaf]
basicConstraints = critical,CA:FALSE
keyUsage = critical,digitalSignature,keyEncipherment
extendedKeyUsage = serverAuth
subjectAltName = DNS:$name
subjectKeyIdentifier = hash
authorityKeyIdentifier = keyid,issuer
EOF
	openssl x509 -req -in "$secrets/$name.csr" -CA "$secrets/ca.crt" -CAkey "$secrets/ca.key" -CAcreateserial -CAserial "$secrets/ca.srl" \
		-days 30 -sha256 -extfile "$secrets/$name.cnf" -extensions leaf -out "$secrets/$name.crt" 2>/dev/null
	rm "$secrets/$name.csr" "$secrets/$name.cnf"
}

# build_images builds the images of the environment's own containers.
build_images() {
	log "building the VMs' images and the client's"
	BUILDX_NO_DEFAULT_ATTESTATIONS=1 docker buildx build --load --quiet -t mylab-e2e-vm:local \
		-f "$repo/dev/vm.Dockerfile" "$repo/dev" >/dev/null
	# vm-5, vm-6 and vm-7 have no container runtime (WRK-08).
	BUILDX_NO_DEFAULT_ATTESTATIONS=1 docker buildx build --load --quiet --target bare -t mylab-e2e-vm-bare:local \
		-f "$repo/dev/vm.Dockerfile" "$repo/dev" >/dev/null
	BUILDX_NO_DEFAULT_ATTESTATIONS=1 docker buildx build --load --quiet -t mylab-e2e-client:local \
		-f "$here/client.Dockerfile" "$here" >/dev/null
}

# load_worker_image: the customer's cluster has the worker's image of the
# version under test, which no registry has: its containerd imports it, and
# the StatefulSet's IfNotPresent finds it.
load_worker_image() {
	local worker_image="${E2E_WORKER_IMAGE:-mylab-worker:${E2E_VERSION:-}}"
	[[ "$worker_image" != none ]] || return 0
	log "loading $worker_image into ext-k8s"
	docker save "$worker_image" | compose exec -T ext-k8s ctr -n k8s.io images import - >/dev/null
}

up() {
	[[ ! -e "$work" ]] || die "an environment is laid out in $work already: run make e2e-down first"
	docker image inspect "$image" >/dev/null 2>&1 || die "there's no image $image: make e2e builds it"
	local worker_image="${E2E_WORKER_IMAGE:-mylab-worker:${E2E_VERSION:-}}"
	[[ "$worker_image" == none ]] || docker image inspect "$worker_image" >/dev/null 2>&1 ||
		die "there's no image $worker_image: make e2e builds it"
	# A new environment, a new recording.
	mkdir -p "$out"
	rm -f "$out"/*.jsonl "$out"/*.log "$out"/version.json "$out"/*-SHA256SUMS
	mkdir -p "$secrets"
	chmod 0700 "$work" "$secrets"

	log "making the suite's CA, the certificates of mylab.test, mailpit and Dex, and the passwords"
	(
		umask 077
		cat >"$secrets/ca.cnf" <<'EOF'
[req]
distinguished_name = dn
x509_extensions = ca
prompt = no
[dn]
CN = myLab end-to-end suite CA
[ca]
basicConstraints = critical,CA:TRUE
keyUsage = critical,keyCertSign,cRLSign
subjectKeyIdentifier = hash
EOF
		openssl req -x509 -new -nodes -newkey rsa:2048 -sha256 -days 30 -config "$secrets/ca.cnf" \
			-keyout "$secrets/ca.key" -out "$secrets/ca.crt" 2>/dev/null
		rm "$secrets/ca.cnf"
		cert mylab.test
		cert mailpit
		cert dex.localhost
		openssl rand -hex 24 >"$secrets/registry-password"
		openssl rand -hex 24 >"$secrets/smtp-password"
		openssl rand -hex 12 >"$secrets/dex-password"
		openssl rand -hex 24 >"$secrets/dex-client-secret"
	)
	# The registry reads a bcrypt hash, which httpd's htpasswd makes, as
	# make lab-secrets does.
	local httpd
	httpd="$(sed -n 's/^HTTPD_IMAGE=//p' "$repo/dev/scripts/lab-secrets.sh")"
	[[ -n "$httpd" ]] || die "dev/scripts/lab-secrets.sh names no HTTPD_IMAGE"
	docker run --rm -i "$httpd" htpasswd -niB lab <"$secrets/registry-password" | sed '/^$/d' >"$secrets/htpasswd"
	grep -Eqx 'lab:\$2y\$.+' "$secrets/htpasswd" || die "htpasswd printed something unexpected"

	# Dex takes a bcrypt cost of 10 or more (LATER-06).
	local dex_hash
	dex_hash="$(docker run --rm -i "$httpd" htpasswd -niB -C 10 lab <"$secrets/dex-password" | sed -n 's/^lab://p' | tr -d '\r')"
	[[ "$dex_hash" == '$2y$10$'* ]] || die "htpasswd printed something unexpected"

	log "laying out the deployment in $dir"
	"$repo/deploy/layout.sh" create "$dir" "$image" \
		MYLAB_DOMAIN=mylab.test MYLAB_SMTP_HOST=mailpit MYLAB_SMTP_PORT=1025 MYLAB_SMTP_USERNAME=mylab-e2e \
		MYLAB_SMTP_TLS=starttls "MYLAB_MAIL_FROM=myLab <noreply@mylab.test>" "MYLAB_SUBNET=$net.0/24" \
		"E2E_IMAGE=$image" "E2E_VERSION=${E2E_VERSION:?set E2E_VERSION, the version of the image: make e2e-up does}" \
		"E2E_NET=$net" "E2E_HTTPS_PORT=$https_port" "E2E_MAIL_PORT=$mail_port" \
		<"$secrets/smtp-password"
	# The suite's files, which compose.test.yaml mounts. Caddy, Mailpit
	# and Dex read the leaf keys, test keys of this environment alone.
	mkdir -p "$dir/e2e/certs"
	cp "$here/Caddyfile" "$dir/e2e/Caddyfile"
	cp "$secrets/ca.crt" "$secrets/mylab.test.crt" "$secrets/mylab.test.key" \
		"$secrets/mailpit.crt" "$secrets/mailpit.key" \
		"$secrets/dex.localhost.crt" "$secrets/dex.localhost.key" "$dir/e2e/certs/"
	chmod 0644 "$dir/e2e/certs/"*
	cp "$secrets/htpasswd" "$dir/e2e/htpasswd"
	chmod 0644 "$dir/e2e/htpasswd"
	sed -e "s|@HOST@|dex.localhost|" -e "s|@MYLAB_URL@|https://mylab.test|" \
		-e "s|@CLIENT_SECRET@|$(cat "$secrets/dex-client-secret")|" -e "s|@PASSWORD_HASH@|$dex_hash|" \
		"$repo/dev/dex/config.yaml" >"$dir/e2e/dex.yaml"
	chmod 0644 "$dir/e2e/dex.yaml"
	# The master trusts the image's own roots and the suite's CA.
	docker run --rm --network none --entrypoint cat "$image" /etc/ssl/certs/ca-certificates.crt >"$dir/e2e/ca-bundle.crt"
	cat "$secrets/ca.crt" >>"$dir/e2e/ca-bundle.crt"
	chmod 0644 "$dir/e2e/ca-bundle.crt"

	build_images

	log "starting the environment with $image"
	compose up --detach --wait --wait-timeout 600 --quiet-pull

	log "seeding the registry through vm-1"
	COMPOSE_PROJECT_NAME="$project" COMPOSE_FILE="$dir/compose.yaml:$here/compose.test.yaml" \
		COMPOSE_ENV_FILES="$dir/.env" LAB_REGISTRY_PASSWORD_FILE="$secrets/registry-password" \
		"$repo/dev/scripts/lab-seed.sh"

	load_worker_image

	# The client trusts only the suite's CA here: a certificate from
	# anywhere else fails.
	local code deadline=$((SECONDS + 60))
	while :; do
		code="$(compose exec -T client curl -sS -o /dev/null -w '%{http_code}' \
			--cacert /usr/local/share/ca-certificates/mylab-e2e.crt --capath /nonexistent \
			https://mylab.test/readyz 2>/dev/null)" || code=000
		[[ "$code" != 200 ]] || break
		((SECONDS < deadline)) || die "https://mylab.test/readyz answered $code in the client, not 200"
		sleep 1
	done
	log "every service is healthy, and the client gets 200 from https://mylab.test/readyz"
}

# disk prints how full Docker's disk is, where this machine has it, and
# what of Docker's fills it: the kubelets of the environment's clusters
# delete unused images once their disk, Docker's, is 85% full.
disk() {
	local root
	root="$(docker info --format '{{.DockerRootDir}}' 2>/dev/null)" || root=
	if [[ -n "$root" && -d "$root" ]]; then
		df -h "$root"
	fi
	docker system df
}

# collect writes the services' logs, the workers' journals, Caddy's access
# log, ext-k8s's state and Docker's disk to $out, after a failure.
collect() {
	[[ -f "$dir/.env" ]] || return 0
	mkdir -p "$out"
	compose logs --no-color --timestamps >"$out/compose.log" 2>&1 || true
	local vm
	for vm in vm-1 vm-2 vm-3 vm-4 vm-5 vm-6 vm-7; do
		compose exec -T "$vm" journalctl --no-pager -o short-iso -u mylab-worker -u docker \
			>"$out/journal-$vm.log" 2>&1 || true
	done
	compose exec -T caddy cat /var/log/caddy/access.log >"$out/caddy-access.log" 2>/dev/null || true
	# ext-k8s, area 27's cluster: its node, pods and events, the workers'
	# pods, described, with their logs, and the images its containerd has.
	local cmd
	for cmd in "kubectl get nodes -o wide" "kubectl get pods -A -o wide" \
		"kubectl get events -A --sort-by=.lastTimestamp" "kubectl -n mylab-system describe pods" \
		'for pod in $(kubectl -n mylab-system get pods -o name); do
			echo "$pod:"; kubectl -n mylab-system logs "$pod" --all-containers --timestamps
			echo "$pod, before its last restart:"; kubectl -n mylab-system logs "$pod" --all-containers --timestamps --previous
		done' \
		"crictl images"; do
		printf '$ %s\n' "$cmd"
		compose exec -T ext-k8s sh -c "$cmd" 2>&1 || true
		echo
	done >"$out/ext-k8s.log"
	disk >"$out/disk.log" 2>&1 || true
	log "the services' logs, the workers' journals, Caddy's access log, ext-k8s's state and Docker's disk are in $out"
}

# setting NAME prints a setting of the environment's .env, which up wrote.
setting() { sed -n "s/^$1=//p" "$dir/.env"; }

# set_setting NAME VALUE changes one: neither has a | or a newline.
set_setting() {
	sed "s|^$1=.*|$1=$2|" "$dir/.env" >"$dir/.env.new"
	mv "$dir/.env.new" "$dir/.env"
}

run() {
	[[ -f "$dir/.env" ]] || die "there's no environment: run make e2e-up first"
	mkdir -p "$out"
	# What the environment was started with.
	image="$(setting E2E_IMAGE)" https_port="$(setting E2E_HTTPS_PORT)" mail_port="$(setting E2E_MAIL_PORT)"
	local version
	version="$(setting E2E_VERSION)"
	local status=0
	(
		cd "$repo"
		E2E_WORK="$work" E2E_OUT="$out" E2E_COMPOSE_PROJECT="$project" \
			E2E_COMPOSE_FILES="$(compose_files)" E2E_RESTORED="${E2E_RESTORED:-}" E2E_ENV_FILE="$dir/.env" \
			E2E_HTTPS_PORT="$https_port" E2E_MAIL_PORT="$mail_port" E2E_IMAGE="$image" E2E_VERSION="$version" \
			go test -tags e2e -count=1 -v -timeout 140m -run "^${E2E_TEST:-TestE2E}\$/${E2E_RUN:-}" ./test/e2e/ 2>&1 |
			tee -a "$out/go-test.log"
	) || status=$?
	# How full the suite left the disk, with the whole environment on it:
	# a runner's must keep room.
	log "Docker's disk at the end of the suite:"
	disk >&2 || true
	if [[ $status -ne 0 ]]; then
		collect
	fi
	return "$status"
}

down() {
	if [[ -f "$dir/.env" ]]; then
		image="$(setting E2E_IMAGE)"
		compose down --volumes --remove-orphans --timeout 45
	else
		docker compose -p "$project" down --volumes --remove-orphans --timeout 45 2>/dev/null || true
	fi
	if [[ -d "$dir" ]]; then
		"$repo/deploy/layout.sh" remove "$dir" "$image"
	fi
	rm -rf "$work"
	log "the environment is removed"
}

# shellcheck source=test/e2e/snapshot.sh
. "$here/snapshot.sh"

case "${1:-}" in
up) up ;;
snapshot) take_snapshot "${2:?usage: $0 snapshot KEY}" ;;
restore) restore_snapshot "${2:?usage: $0 restore KEY}" ;;
drop-snapshot) drop_snapshot ;;
run) run ;;
down) down ;;
collect) collect ;;
all)
	# Each step in a process of its own: errexit doesn't apply to a
	# function on the left of ||.
	status=0
	"$0" up || status=$?
	if [[ $status -eq 0 ]]; then
		"$0" run || status=$?
	else
		collect
	fi
	if [[ "${E2E_KEEP:-}" == 1 ]]; then
		log "E2E_KEEP=1 keeps the environment: make e2e-down removes it"
	else
		"$0" down || true
	fi
	exit "$status"
	;;
*)
	echo >&2 "usage: $0 up|run|down|all|collect|snapshot KEY|restore KEY|drop-snapshot"
	exit 2
	;;
esac
