#!/usr/bin/env bash
# lab.sh COMMAND: the live dev lab (DEV-01), which make lab-use, lab-status,
# lab-seed-data, lab-snapshot, lab-reset, lab-down and lab-test run.
#
#   use [DIR]   points the lab at a source directory, a worktree, or back at
#               this tree without one: it writes LAB_SRC into dev/.env,
#               restores the snapshot (unless NO_RESET=1), and recreates the
#               master. A worktree takes the lab lock, and this tree frees it
#               once its restore has ended
#   status      which directory the lab follows, who holds the lock, the
#               snapshot, and the services
#   seed        make lab-seed-data: the registry's images, then TestLabSeed,
#               with K8S=1 the Kubernetes project too
#   snapshot    keeps the lab's state: its volumes, the VMs' configuration
#               and what's installed on them, and the seed's state.json
#   reset       restores the snapshot, in under 2 minutes
#   down        deletes the lab: its containers, its volumes, the snapshot
#   test AREAS  runs the end-to-end areas that the regexp AREAS picks against
#               the lab, from the snapshot, restored first unless NO_RESET=1
#
# The lab is this tree's dev/compose.yaml, with its secrets in dev/.secrets/:
# the Makefile runs the shared tree's, which every worktree drives. REPO is
# the tree whose tests make lab-test runs, the one that make runs in.
#
# The lab lock: one agent uses the lab at a time. Every command but status
# holds it while it runs, and use DIR keeps it for DIR afterwards (DEV-03).
set -euo pipefail

dev="$(cd "$(dirname "$0")/.." && pwd -P)"
home="$(cd "$dev/.." && pwd -P)"
repo="$(cd "${REPO:-$home}" && pwd -P)"
secrets="$dev/.secrets"
envfile="$dev/.env"
project=mylab-lab
snapdir="$secrets/lab-snapshot"
work="$secrets/lab-test"
lock="$secrets/locks/lab"
# The volumes that a snapshot leaves out: caches and builds.
skip_volumes=" go-cache ansible worker-dist cli-dist "
# Where the snapshot's volumes live: one of the lab's for each, with this
# prefix.
snap_prefix=mylab-lab-snapshot_
profiles=(--profile bare --profile k8s-ha --profile ext-k8s)

log() { printf 'lab: %s\n' "$*" >&2; }
die() {
	printf 'lab: %s\n' "$*" >&2
	exit 1
}
compose() { docker compose -f "$dev/compose.yaml" "${profiles[@]}" "$@"; }

# followed prints the directory that the lab follows.
followed() {
	local src=""
	[[ -f "$envfile" ]] && src="$(sed -n 's/^LAB_SRC=//p' "$envfile" | tail -1)"
	if [[ -z "$src" || "$src" == .. ]]; then
		echo "$home"
	else
		echo "$src"
	fi
}

# lock_owner prints the directory that holds the lab lock, or nothing.
lock_owner() { cat "$lock/dir" 2>/dev/null || true; }

# held is the directory that this run holds the lab lock for, and freed is
# 1 when the run frees it as it ends, however it ends: a lock that it took
# free, unless make lab-use DIR= keeps it, and the one that make lab-use
# gives back once its restore has ended.
held=""
freed=0
trap 'if [[ "$freed" == 1 ]]; then unlock; fi' EXIT

# lock WHO makes this run hold the lab lock for WHO: a free lock, which
# mkdir takes atomically, so that two runs never both get it; one that WHO
# or REPO holds already; or, with FORCE=1, whoever holds it. It refuses
# while another directory holds it.
lock() {
	local who="$1" owner="" i
	[[ -z "$held" ]] || return 0
	mkdir -p "${lock%/*}"
	if mkdir "$lock" 2>/dev/null; then
		freed=1
	else
		# A run that has just taken it writes its owner next.
		for i in 1 2 3 4 5 6 7 8 9 10; do
			owner="$(lock_owner)"
			[[ -z "$owner" ]] || break
			sleep 0.5
		done
		[[ -z "$owner" || "$owner" == "$who" || "$owner" == "$repo" || "${FORCE:-}" == 1 ]] ||
			die "the lab is locked by $owner, which another agent works in (make lab-status): wait until it runs make lab-use without DIR, or give FORCE=1"
	fi
	echo "$who" >"$lock/dir.new"
	mv "$lock/dir.new" "$lock/dir"
	date -u +%Y-%m-%dT%H:%M:%SZ >"$lock/since"
	held="$who"
}

# unlock frees the lab lock, unless another run took it meanwhile, with
# FORCE=1.
unlock() {
	if [[ -n "$held" && "$(lock_owner)" == "$held" ]]; then
		rm -rf "$lock"
	fi
	held=""
}

# running prints the lab's running services.
running() { compose ps --services --status running 2>/dev/null || true; }

# set_src writes LAB_SRC into dev/.env, keeping its other lines.
set_src() {
	local tmp="$envfile.tmp"
	{ [[ -f "$envfile" ]] && grep -v '^LAB_SRC=' "$envfile" || true; } >"$tmp"
	if [[ "$1" != "$home" ]]; then
		echo "LAB_SRC=$1" >>"$tmp"
	fi
	mv "$tmp" "$envfile"
}

# wait_ready waits until the master answers /readyz.
wait_ready() {
	local deadline=$((SECONDS + 600))
	until curl -fsS -o /dev/null http://127.0.0.1:8080/readyz 2>/dev/null; do
		((SECONDS < deadline)) || die "the master isn't ready after 10 minutes: make lab-logs"
		sleep 2
	done
}

# wait_workers waits until the seeded projects' workers are connected, and
# the cluster of each project that has workers answers, through the
# client's admin context: a lab that wasn't seeded has none. A Kubernetes
# project's workers reconnect once k3s answers, some seconds after they.
wait_workers() {
	compose exec -T client labctl auth status --context admin >/dev/null 2>&1 || return 0
	local p deadline=$((SECONDS + 180))
	for p in $(compose exec -T client labctl project list --context admin -o json | jq -r '.items[].name'); do
		until compose exec -T client sh -c "labctl worker list --context admin --project '$p' -o json |
			jq -e '[.items[] | select(.status == \"active\")] | (length == 0) or all(.connected == true)' >/dev/null &&
			{ labctl worker list --context admin --project '$p' -o json | jq -e '[.items[] | select(.status == \"active\")] | length == 0' >/dev/null ||
				labctl cluster get --context admin --project '$p' >/dev/null 2>&1; }"; do
			((SECONDS < deadline)) || die "the workers or the cluster of $p aren't back after 3 minutes: make lab-logs"
			sleep 2
		done
	done
}

# helper runs a privileged container of the VM's image, which has GNU cp
# and tar, with the volumes given as -v arguments, and the script.
helper() {
	local script="$1"
	shift
	docker run --rm --privileged --network none --entrypoint sh "$@" mylab-lab-vm -euc "$script"
}

# snapshot_volumes prints the volumes that the snapshot holds.
snapshot_volumes() {
	docker volume ls -q --filter label=org.mylab.lab-snapshot=1 | sed "s/^$snap_prefix//"
}

# vm_services prints the lab's VM services whose containers exist.
vm_services() {
	compose ps -a --services 2>/dev/null | grep -E '^(vm-[0-9]+|ext-k8s)$' || true
}

# The paths of a VM's own filesystem that a snapshot keeps: its
# configuration, what's installed outside the packages, and the worker's
# state. The files that Docker mounts, its own and the lab's key in
# /etc/mylab-lab, are left out: docker cp can't write over a mount.
vm_paths="etc usr/local var/lib/mylab-worker"
vm_excludes=(--exclude=etc/hostname --exclude=etc/hosts --exclude=etc/resolv.conf --exclude=etc/mtab --exclude=etc/mylab-lab)

cmd_status() {
	local src owner
	src="$(followed)"
	owner="$(lock_owner)"
	echo "Follows:   $src"
	if [[ -n "$owner" ]]; then
		echo "Locked by: $owner (since $(cat "$lock/since" 2>/dev/null || echo '?'))"
	else
		echo "Locked by: nobody"
	fi
	if [[ -f "$snapdir/info" ]]; then
		echo "Snapshot:  $(tr '\n' ' ' <"$snapdir/info")"
	else
		echo "Snapshot:  none (make lab-seed-data, then make lab-snapshot)"
	fi
	if [[ -f "$work/state.json" ]]; then
		echo "Seeded:    yes ($work/state.json)"
	else
		echo "Seeded:    no (make lab-seed-data)"
	fi
	echo
	compose ps --format 'table {{.Service}}\t{{.Status}}'
}

cmd_use() {
	local dir="${1:-$home}"
	dir="$(cd "$dir" 2>/dev/null && pwd -P)" || die "$1 isn't a directory"
	[[ -f "$dir/go.mod" && -d "$dir/cmd/mylab-master" ]] || die "$dir isn't a myLab tree"
	if [[ "$dir" == "$home" ]]; then
		# Back to this tree: the lock stays REPO's until the restore has
		# ended, so that no worktree takes the lab in the middle of it.
		lock "$repo"
		freed=1
	else
		lock "$dir"
		freed=0
	fi
	local before
	before="$(followed)"
	set_src "$dir"
	log "the lab follows $dir"
	if ! running | grep -qx master; then
		log "the lab isn't running: make lab-up starts it on $dir"
		return 0
	fi
	if [[ "$before" != "$dir" && -f "$snapdir/info" && "${NO_RESET:-}" != 1 ]]; then
		# The other directory's migrations would stay in the database: the
		# reset starts the master on the new one.
		cmd_reset
	else
		compose up -d --wait --wait-timeout 600 master client
		wait_ready
	fi
	log "the master runs $dir"
}

cmd_seed() {
	running | grep -qx master || die "the lab isn't running: make lab-up"
	lock "$repo"
	wait_ready
	log "pushing whoami and busybox into the registry"
	"$dev/scripts/lab-seed.sh"
	if [[ "${K8S:-}" == 1 ]]; then
		log "starting vm-5 and vm-6, without a container runtime, for e2e-k8s"
		BUILDX_NO_DEFAULT_ATTESTATIONS=1 docker compose -f "$dev/compose.yaml" --profile bare up -d --build --wait --wait-timeout 300 vm-5 vm-6
	fi
	run_suite '^TestLabSeed$' E2E_LAB_K8S="${K8S:-}"
}

cmd_snapshot() {
	running | grep -qx master || die "the lab isn't running: make lab-up, and make lab-seed-data"
	lock "$repo"
	local start=$SECONDS up vm vols=() v
	up="$(running)"
	rm -rf "$snapdir.new"
	mkdir -p "$snapdir.new/roots"
	log "keeping the VMs' own files"
	for vm in $(echo "$up" | grep -E '^vm-[0-9]+$' || true); do
		# GNU tar exits with 1 for a file that changed while it read it.
		compose exec -T "$vm" sh -c "cd / && tar -cpf - ${vm_excludes[*]} \$(ls -d $vm_paths 2>/dev/null) || [ \$? -eq 1 ]" \
			>"$snapdir.new/roots/$vm.tar"
	done
	log "stopping the lab"
	compose stop >/dev/null
	for v in $(docker volume ls -q --filter label=com.docker.compose.project=$project); do
		v="${v#"$project"_}"
		[[ "$skip_volumes" == *" $v "* ]] && continue
		vols+=("$v")
	done
	log "keeping ${#vols[@]} volumes"
	# Each snapshot volume is the lab's volume's copy, with xattrs, as the
	# VMs' container stores need.
	local args=() script="pids=''"
	for v in "${vols[@]}"; do
		docker volume create --label org.mylab.lab-snapshot=1 "$snap_prefix$v" >/dev/null
		args+=(-v "${project}_$v:/from/$v:ro" -v "$snap_prefix$v:/to/$v")
		script+="; (find /to/$v -mindepth 1 -delete && cp -a /from/$v/. /to/$v/) & pids=\"\$pids \$!\""
	done
	script+="; s=0; for p in \$pids; do wait \$p || s=1; done; exit \$s"
	helper "$script" "${args[@]}"
	# Volumes that the lab no longer has.
	for v in $(snapshot_volumes); do
		printf '%s\n' "${vols[@]}" | grep -qx "$v" || docker volume rm "$snap_prefix$v" >/dev/null
	done
	[[ -f "$work/state.json" ]] && cp "$work/state.json" "$snapdir.new/state.json"
	echo "$up" >"$snapdir.new/services"
	{
		echo "taken=$(date -u +%Y-%m-%dT%H:%M:%SZ)"
		echo "source=$(followed)"
		echo "commit=$(git -C "$(followed)" rev-parse --short HEAD 2>/dev/null || echo unknown)"
	} >"$snapdir.new/info"
	rm -rf "$snapdir"
	mv "$snapdir.new" "$snapdir"
	log "starting the lab again"
	# shellcheck disable=SC2046 # one service a word
	compose up -d --no-recreate --wait --wait-timeout 600 $(cat "$snapdir/services") >/dev/null
	wait_ready
	log "the snapshot is taken, in $((SECONDS - start))s: make lab-reset restores it"
}

cmd_reset() {
	[[ -f "$snapdir/info" ]] || die "there's no snapshot: make lab-seed-data, then make lab-snapshot"
	lock "$repo"
	local start=$SECONDS up vm v args=() script="pids=''"
	up="$( (running; cat "$snapdir/services") | sort -u)"
	log "stopping the lab"
	compose stop >/dev/null
	log "restoring the volumes"
	for v in $(snapshot_volumes); do
		args+=(-v "$snap_prefix$v:/from/$v:ro" -v "${project}_$v:/to/$v")
		script+="; (find /to/$v -mindepth 1 -delete && cp -a /from/$v/. /to/$v/) & pids=\"\$pids \$!\""
	done
	script+="; s=0; for p in \$pids; do wait \$p || s=1; done; exit \$s"
	helper "$script" "${args[@]}"
	log "restoring the VMs' own files"
	local id
	for vm in $(vm_services); do
		[[ -f "$snapdir/roots/$vm.tar" ]] || continue
		id="$(compose ps -a -q "$vm")"
		docker cp -a - "$id":/ <"$snapdir/roots/$vm.tar"
		# The VM forgets its pods' IP reservations when it boots (DEV-03).
		docker cp "$dev/vm/mylab-lab-cni.conf" "$id":/etc/tmpfiles.d/mylab-lab-cni.conf
	done
	if [[ -f "$snapdir/state.json" ]]; then
		mkdir -p "$work"
		cp "$snapdir/state.json" "$work/state.json"
	fi
	log "starting the lab"
	# The others as they are, with the files restored into them; the master
	# recreated if make lab-use changed its source, and the client with it.
	local others
	others="$(echo "$up" | grep -vx -e master -e client || true)"
	# shellcheck disable=SC2086 # one service a word
	[[ -z "$others" ]] || compose up -d --no-recreate --wait --wait-timeout 600 $others >/dev/null
	compose up -d --wait --wait-timeout 600 master client >/dev/null
	curl -fsS -X DELETE -o /dev/null http://127.0.0.1:8025/api/v1/messages || log "couldn't empty Mailpit"
	wait_ready
	wait_workers
	log "the lab is reset to the snapshot of $(sed -n 's/^taken=//p' "$snapdir/info"), in $((SECONDS - start))s"
}

cmd_down() {
	lock "$repo"
	log "deleting the lab's containers and volumes, and the snapshot"
	compose down -v --remove-orphans
	for v in $(snapshot_volumes); do
		docker volume rm "$snap_prefix$v" >/dev/null
	done
	rm -rf "$snapdir" "$work" "$lock"
	set_src "$home"
	log "the lab is deleted; the secrets in dev/.secrets/ stay"
}

# run_suite REGEXP [VAR=value...]: runs the e2e package's tests that REGEXP
# picks against the lab, as the suite's harness sees it in lab mode.
run_suite() {
	local regexp="$1"
	shift
	mkdir -p "$work/secrets" "$work/out"
	chmod 0700 "$work"
	cp "$secrets/registry-password" "$work/secrets/registry-password"
	# Area 47's, which make lab-secrets creates.
	local name
	for name in dex-password dex-client-secret; do
		[[ ! -f "$secrets/$name" ]] || cp "$secrets/$name" "$work/secrets/$name"
	done
	local addrs="1=10.213.0.11,2=10.213.0.12,3=10.213.0.13,4=10.213.0.14,5=10.213.0.15,6=10.213.0.16,7=10.213.0.17"
	(
		cd "$repo"
		env "$@" E2E_LAB=1 E2E_LAB_SECRETS="$secrets" E2E_WORK="$work" E2E_OUT="$work/out" \
			E2E_COMPOSE_PROJECT="$project" E2E_COMPOSE_FILES="$dev/compose.yaml" \
			E2E_ENV_FILE="$([[ -f "$envfile" ]] && echo "$envfile" || true)" COMPOSE_PROFILES=bare \
			E2E_MASTER_URL=http://localhost:8080 E2E_MAIL_PORT=8025 E2E_VERSION=0.0.0-dev E2E_IMAGE=mylab-lab-master \
			E2E_VM_ADDRESSES="$addrs" \
			go test -tags e2e -count=1 -v -timeout 90m -run "$regexp" ./test/e2e/ 2>&1 | tee "$work/out/go-test.log"
	)
}

cmd_test() {
	local areas="${1:-}"
	[[ -n "$areas" ]] || die "give AREAS, a regexp of the areas to run, such as AREAS='(41|42)': never the whole suite on a laptop"
	[[ -f "$work/state.json" || -f "$snapdir/state.json" ]] || die "the lab isn't seeded: make lab-seed-data, then make lab-snapshot"
	lock "$repo"
	if [[ "${NO_RESET:-}" != 1 ]]; then
		cmd_reset
	fi
	run_suite "^TestE2E\$/${areas}"
}

case "${1:-}" in
use) cmd_use "${2:-}" ;;
status) cmd_status ;;
seed) cmd_seed ;;
snapshot) cmd_snapshot ;;
reset) cmd_reset ;;
down) cmd_down ;;
test) cmd_test "${2:-}" ;;
*)
	echo >&2 "usage: $0 use [DIR]|status|seed|snapshot|reset|down|test AREAS"
	exit 2
	;;
esac
