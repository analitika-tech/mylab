# shellcheck shell=bash
# The snapshot of the end-to-end suite's environment after its setup areas,
# 1 to 14, which a pull request's e2e job (ci.yml) keeps on its runner VM, so
# that the next one needn't run them again. test/e2e/env.sh sources it: its
# header says what each command does, and its variables and functions are
# used here.
#
# A runner has one snapshot at most:
#
# - the volume mylab-e2e-snapshot: the environment's volumes, a directory
#   each, .work/ as a tar, with the secrets and state.json, and info, which is
#   written last: a snapshot without it is half written, and never restored;
# - the images mylab-e2e-snapshot:<service>, the containers of the VMs and the
#   client as docker commit keeps them.
#
# The key says what the snapshot was made from: dev/tools/e2e-areas hashes
# every file that the setup areas may depend on (--key). A snapshot with
# another key is never restored, nor one older than max_age_days.
#
# It never costs a run more than time. Without room, none is taken, and the
# environment is set up anew, and the log says so. Everything here runs in
# containers, so that it reads the disk that Docker is on, wherever that is.

snap=mylab-e2e-snapshot
# The suite's users' sessions end after 7 days without use, and its
# certificates after 30.
max_age_days=3
# What must stay free beside a snapshot, in MB: about 3 GB that a pull
# request's areas add after the setup, and 4 GB, since the kubelets evict pods
# at 95% of a runner's disk.
snap_room=7000
# The services whose containers hold state outside the volumes.
snap_services=(vm-1 vm-2 vm-3 vm-4 vm-5 vm-6 vm-7 client)

# snap_helper SCRIPT DOCKER-ARG...: runs the script as root in the VMs' image,
# which has GNU cp, du and tar, with the arguments, such as -v, of docker run.
# It's privileged: the VMs' container stores have device files and trusted
# attributes.
snap_helper() {
	local script="$1"
	shift
	docker run --rm --privileged --network none --entrypoint bash "$@" mylab-e2e-vm:local -euc "$script"
}

# snap_free prints how many MB are free on Docker's disk.
snap_free() { snap_helper 'df -BM --output=avail /disk | tail -n 1 | tr -dc 0-9' -v "$snap:/disk"; }

project_volumes() { docker volume ls -q --filter "label=com.docker.compose.project=$project"; }

# drop_snapshot deletes the runner's snapshot, whole or half written.
drop_snapshot() {
	local images
	docker volume rm -f "$snap" >/dev/null 2>&1 || true
	images="$(docker image ls -q "$snap" | sort -u)"
	# shellcheck disable=SC2086 # one image a word
	[[ -z "$images" ]] || docker image rm -f $images >/dev/null 2>&1 || true
}

# snap_keys_keep and snap_keys_back: a VM installs root's authorized keys
# anew when it boots (dev/vm/mylab-lab-ssh.service), and the suite's
# environment gives it none. So the keys that the suite added are kept beside.
snap_keys_keep() {
	local vm
	for vm in "${snap_services[@]}"; do
		[[ "$vm" == vm-* ]] || continue
		compose exec -T "$vm" cp /root/.ssh/authorized_keys /etc/mylab-e2e-authorized-keys
	done
}
snap_keys_back() {
	local vm
	for vm in "${snap_services[@]}"; do
		[[ "$vm" == vm-* ]] || continue
		compose exec -T "$vm" install -m 0600 /etc/mylab-e2e-authorized-keys /root/.ssh/authorized_keys
	done
}

# snap_resume waits, through the suite, until the workers and the cluster are
# back after the VMs' restart. With restored, it first installs this
# version's labctl and workers, over the snapshot's.
snap_resume() { E2E_TEST=TestE2EResume E2E_RUN='' E2E_RESTORED="${1:-}" run; }

# take_snapshot KEY: keeps the environment, which has just run the setup
# areas, as the runner's snapshot. Without room, or after a failure, there's
# none, and the environment runs on all the same: only an environment that
# doesn't come back fails.
take_snapshot() {
	local key="$1" start=$SECONDS free size v s args=() script='' status=0
	[[ -f "$dir/.env" ]] || die "there's no environment: run make e2e-up first"
	# One at most: the last one's room is this one's.
	drop_snapshot
	for v in $(project_volumes); do
		args+=(-v "$v:/from/${v#"${project}"_}:ro")
	done
	free="$(snap_free)"
	size="$(snap_helper 'du -smx /from/* | awk "{ s += \$1 } END { print s }"' "${args[@]}")"
	# The containers' own files, generously.
	size=$((size + 2000))
	if ((free < size + snap_room)); then
		log "no snapshot: it may take $size MB, and $snap_room MB must stay free beside it, of the $free MB that are. Later runs set their environment up anew"
		drop_snapshot
		return 0
	fi
	log "taking a snapshot of the environment: up to $size MB, with $free MB free"
	snap_keys_keep
	compose stop --timeout 20 >/dev/null 2>&1
	(
		set -e
		for s in "${snap_services[@]}"; do
			docker commit --pause=false "$(compose ps -a -q "$s")" "$snap:$s" >/dev/null
		done
		script='mkdir /to/volumes; tar -C /work -cpf /to/work.tar .; cp -a /from/. /to/volumes/; sync'
		snap_helper "$script" "${args[@]}" -v "$work:/work:ro" -v "$snap:/to"
		snap_helper 'printf "key=%s\ntaken=%s\n" "$KEY" "$(date +%s)" >/to/info' -e KEY="$key" -v "$snap:/to"
	) || status=$?
	if [[ $status -ne 0 ]]; then
		log "no snapshot: it failed, and is deleted"
		drop_snapshot
	fi
	compose up --detach --no-recreate --wait --wait-timeout 300 >/dev/null 2>&1
	snap_keys_back
	snap_resume
	log "the snapshot and the environment's restart took $((SECONDS - start)) s"
}

# snap_usable KEY says whether the runner's snapshot may be restored, and if
# not, why, and deletes one that's of no use any more.
snap_usable() {
	local key="$1" info free size s
	if ! docker volume inspect "$snap" >/dev/null 2>&1; then
		log "this runner has no snapshot"
		return 1
	fi
	info="$(snap_helper 'cat /snap/info 2>/dev/null || :' -v "$snap:/snap:ro")"
	if [[ "$(sed -n 's/^key=//p' <<<"$info")" != "$key" ]]; then
		log "the runner's snapshot is of other code than this change's setup, or half written"
		return 1
	fi
	if (($(date +%s) - $(sed -n 's/^taken=//p' <<<"$info") > max_age_days * 86400)); then
		log "the runner's snapshot is older than $max_age_days days"
		return 1
	fi
	for s in "${snap_services[@]}"; do
		docker image inspect "$snap:$s" >/dev/null 2>&1 || {
			log "the runner's snapshot lacks the image of $s"
			return 1
		}
	done
	free="$(snap_free)"
	size="$(snap_helper 'du -smx /snap | cut -f 1' -v "$snap:/snap:ro")"
	if ((free < size + snap_room)); then
		log "no room for the snapshot: it takes $size MB more, and $snap_room MB must stay free beside it, of the $free MB that are"
		return 1
	fi
}

# restore_snapshot KEY: starts the environment from the runner's snapshot,
# with this version's image, labctl and workers. It exits with 3 when there's
# none to restore, or it failed: the caller runs up, and the setup areas.
restore_snapshot() {
	local key="$1" start=$SECONDS v args=()
	[[ ! -e "$work" ]] || die "an environment is laid out in $work already: run make e2e-down first"
	build_images
	if ! snap_usable "$key"; then
		log "the environment is set up anew"
		drop_snapshot
		return 3
	fi
	log "restoring the snapshot"
	mkdir -p "$out" "$work"
	# Root's, as deploy/layout.sh leaves the secrets to uid 10001.
	snap_helper 'tar -C /work -xpf /snap/work.tar' -v "$snap:/snap:ro" -v "$work:/work"
	# This version's image, in the settings that up wrote.
	set_setting E2E_IMAGE "$image"
	set_setting E2E_VERSION "${E2E_VERSION:?set E2E_VERSION, the version of the image}"
	{
		echo "# The VMs and the client as the snapshot kept them (test/e2e/snapshot.sh)."
		echo "services:"
		for v in "${snap_services[@]}"; do
			printf '  %s:\n    image: %s:%s\n    pull_policy: never\n' "$v" "$snap" "$v"
		done
	} >"$dir/snapshot.yaml"
	compose create --quiet-pull >/dev/null 2>&1
	for v in $(project_volumes); do
		args+=(-v "$v:/to/${v#"${project}"_}")
	done
	snap_helper 'for d in /to/*; do find "$d" -mindepth 1 -delete; cp -a "/snap/volumes/${d##*/}/." "$d/"; done' \
		"${args[@]}" -v "$snap:/snap:ro"
	compose up --detach --no-recreate --wait --wait-timeout 300 >/dev/null 2>&1
	load_worker_image
	snap_keys_back
	snap_resume 1
	log "the environment is restored, in $((SECONDS - start)) s"
}
