# Updates mylab to this release, and goes back: packaging/install/as-root.sh
# runs this as root, and build/installer.sh puts the two into the update.sh of
# a release, with what it must know of this release and the earlier ones.
#
# An update and a rollback are one and the same switch: back up what runs,
# put other files in place, and for a rollback another database, start the
# master, and only once it's healthy Caddy. Nobody reaches mylab until then,
# so going back to the backup loses nothing that anyone did.
#
# .update/, in the deployment's directory, is the lock, and has the state of a
# switch that goes on, for the next run if this one is killed:
#
#   stopped    mylab is down, and nothing has changed
#   switched   the files, and maybe the database, aren't the backup's any more
#   healthy    the new version runs: from here on, people may have used it
#
# While a switch goes on, a second process, in a session of its own, watches
# over this one, and ends the switch if this one is killed. That also happens
# with a lost connection: sudo may kill what it runs 2 seconds after that.
set -eu

version='@version@'
archive_url='@archive_url@'
archive_sha256='@archive_sha256@'
# The platform's image, when it isn't the default of compose.yaml.
image='@image@'
# The oldest worker that this release accepts.
min_worker='@min_worker@'
# The deployment's files as every commit and release had them, which tells an
# edited one: the file, its SHA-256, and the release, if it was one.
known='@known@'

#@common@

# How many backups are kept.
keep=5
# How long a start may take, in seconds, migrations included.
patience=600

stage='' work='' staged='' before='' why='' cut='' locked='' log=/dev/null
# How the user runs a command as root.
as_user=${SUDO_USER:+sudo }
guide=$repo/blob/v$version/docs/site/operations
command="curl -fsSL $repo/releases/download/v$version/update.sh | sh"

fail() {
	why=$1
	exit 1
}

# run_compose FILES ENV ARGS...: docker compose with the files, one a line,
# and with another .env than the deployment's when ENV isn't empty.
run_compose() {
	list=$(printf '%s\n' "$1" | sed '1!G;h;$!d')
	environment=$2
	shift 2
	old_ifs=$IFS
	IFS='
'
	set -f
	for file in $list; do
		set -- -f "$file" "$@"
	done
	set +f
	IFS=$old_ifs
	[ -z "$environment" ] || set -- --env-file "$environment" "$@"
	docker compose -p "$project" --project-directory "$dir" "$@"
}
compose() { run_compose "$files" '' "$@"; }
compose_staged() { run_compose "$staged_files" "$staged/.env" "$@"; }

# label CONTAINER NAME
label() { docker inspect --format "{{index .Config.Labels \"$2\"}}" "$1" 2>/dev/null; }

# containers SERVICE [OPTION]: the deployment's, by their labels.
containers() {
	docker ps --quiet "${2:---all}" --filter "label=com.docker.compose.project=$project" \
		--filter "label=com.docker.compose.service=$1" --filter label=com.docker.compose.oneoff=False
}

# find_deployment: dir, project, and files, the compose files that it runs
# with, from the labels of its containers.
find_deployment() {
	found='' count=0 all=''
	for id in $(docker ps --all --quiet --filter label=com.docker.compose.service=master --filter label=com.docker.compose.oneoff=False); do
		[ "$(label "$id" org.opencontainers.image.title)" = mylab-platform ] || continue
		found=$id count=$((count + 1))
		all="$all
  $(label "$id" com.docker.compose.project.working_dir)"
	done
	[ "$count" -le 1 ] || die "This server has more than one mylab, so nothing was changed:$all
Update them by hand: $guide/upgrade.md#update-by-hand"
	if [ -z "$found" ]; then
		# A switch that was killed may have left no master, but its Caddy.
		for id in $(docker ps --all --quiet --filter label=com.docker.compose.service=caddy); do
			at=$(label "$id" com.docker.compose.project.working_dir)
			if [ -n "$at" ] && [ -e "$at/.update/stage" ]; then found=$id; fi
		done
	fi
	if [ -z "$found" ]; then
		if [ -e "$dir/.update/stage" ]; then
			project=mylab files=$dir/compose.yaml
			return 0
		fi
		[ ! -e "$dir/compose.yaml" ] || die "mylab in $dir has no container, so nothing was changed. Start it, and run this command again:
  cd $dir && ${as_user}docker compose up -d"
		die "mylab isn't installed on this server. To install it:
  curl -fsSL $repo/releases/latest/download/install.sh | sh"
	fi
	dir=$(label "$found" com.docker.compose.project.working_dir)
	project=$(label "$found" com.docker.compose.project)
	files=''
	old_ifs=$IFS
	IFS=,
	set -f
	for file in $(label "$found" com.docker.compose.project.config_files); do
		# An override that's gone was for once, as the setup token's is.
		if [ -e "$file" ]; then
			files="${files:+$files
}$file"
		fi
	done
	set +f
	IFS=$old_ifs
	missing=
	for file in compose.yaml Caddyfile .env secrets/mylab_kek; do
		[ -e "$dir/$file" ] || missing="$missing $file"
	done
	[ -z "$missing" ] || die "mylab runs from $dir, where these files are missing, so nothing was changed:$missing"
	printf '%s\n' "$files" | grep -Fxq "$dir/compose.yaml" ||
		die "mylab in $dir doesn't run with its compose.yaml, so nothing was changed. Update it by hand: $guide/upgrade.md#update-by-hand"
}

# older A B: whether version A comes before B, by SemVer.
older() {
	A="$1" B="$2" awk '
		function compare(a, b) {
			if (a == b) return 0
			if (a ~ /^[0-9]+$/ && b ~ /^[0-9]+$/) return (a + 0 < b + 0) ? -1 : 1
			if (a ~ /^[0-9]+$/) return -1
			if (b ~ /^[0-9]+$/) return 1
			return ((a "") < (b "")) ? -1 : 1
		}
		BEGIN {
			a = ENVIRON["A"]; b = ENVIRON["B"]
			sub(/[+].*/, "", a); sub(/[+].*/, "", b)
			apre = bpre = ""
			i = index(a, "-"); if (i) { apre = substr(a, i + 1); a = substr(a, 1, i - 1) }
			i = index(b, "-"); if (i) { bpre = substr(b, i + 1); b = substr(b, 1, i - 1) }
			split(a, x, "."); split(b, y, ".")
			for (i = 1; i <= 3; i++) { r = compare(x[i], y[i]); if (r) exit (r > 0) }
			# A pre-release comes before its release.
			if (apre == bpre || apre == "") exit 1
			if (bpre == "") exit 0
			n = split(apre, p, "."); m = split(bpre, q, ".")
			for (i = 1; i <= n && i <= m; i++) { r = compare(p[i], q[i]); if (r) exit (r > 0) }
			exit (n >= m)
		}'
}

# names DIR: what's in a directory.
# shellcheck disable=SC2012
names() { ls -A "$1" 2>/dev/null | sort; }

sum() { sha256sum <"$1" | cut -d ' ' -f 1; }

# kek_id FILE: the ID by which the master's log and database name the key
# (internal/master/encryption), and which tells nothing of it.
kek_id() {
	{ printf 'mylab/kek-id/v1\0' && base64 -d <"$1"; } 2>/dev/null | sha256sum | cut -c 1-16
}

# master_says FIELD: of the master's /version, asked inside its container.
master_says() {
	docker exec "$master" /opt/ansible/bin/python3 -c \
		'import urllib.request; print(urllib.request.urlopen("http://127.0.0.1:8080/version", timeout=10).read().decode())' 2>>"$log" |
		sed -n "s/.*\"$1\":\"\([^\"]*\)\".*/\1/p"
}

# image_of: the master's image, in what docker compose config prints.
image_of() {
	awk '/^[^ ]/ { services = ($0 == "services:") } /^  [^ ]/ { service = $1 } services && service == "master:" && /^    image:/ { print $2; exit }'
}

# take_lock makes .update/, or first ends what a killed run left there.
take_lock() {
	work=$dir/.update
	boot=$(cat /proc/sys/kernel/random/boot_id)
	if ! mkdir -m 0700 "$work" 2>/dev/null; then
		[ -d "$work" ] || die "Couldn't create $work."
		# Another run writes its pid right after it makes the directory.
		[ -e "$work/pid" ] || sleep 1
		other=$(cat "$work/pid" 2>/dev/null) || other=
		if [ "${other#* }" = "$boot" ]; then
			for other in "${other%% *}" $(cat "$work/watcher" 2>/dev/null); do
				[ "$other" = $$ ] || [ ! -d "/proc/$other" ] ||
					die "Another update is running, as process $other, so nothing was changed."
			done
		fi
	fi
	echo "$$ $boot" >"$work/pid"
	locked=yes
	log=$work/log
	if [ -e "$work/stage" ]; then
		go_on
	fi
	rm -rf "${work:?}/staged" "${work:?}/files"
	: >"$log"
}

# watch_over starts the watcher, and watch is what it does.
watch_over() {
	# shellcheck disable=SC2154
	setsid sh -c "$program" update.sh --watch "$$" "$dir" </dev/null >>"$log" 2>&1 &
	echo "$!" >"$work/watcher"
}
watch() {
	watched=$1 dir=$2
	trap '' INT QUIT TERM HUP
	group=$(group_of "$watched") || exit 0
	while [ -d "/proc/$watched" ]; do
		sleep 1 || :
	done
	[ "$(cut -d ' ' -f 1 "$dir/.update/pid" 2>/dev/null)" = "$watched" ] && [ -e "$dir/.update/stage" ] || exit 0
	# The docker that it ran may still be at it.
	count=0
	while [ "$count" -lt 120 ] && docker_runs_in "$group"; do
		sleep 1 || :
		count=$((count + 1))
	done
	find_deployment
	take_lock
}

# group_of PID: its process group. A command's name may have spaces.
group_of() { sed 's/.*) //' "/proc/$1/stat" 2>/dev/null | cut -d ' ' -f 3 | grep .; }
docker_runs_in() {
	for process in /proc/[0-9]*; do
		case "$(cat "$process/comm" 2>/dev/null)" in
		docker*) [ "$(group_of "${process#/proc/}")" != "$1" ] || return 0 ;;
		esac
	done
	return 1
}

# set_stage STAGE
set_stage() {
	printf '%s\n%s\n' "$1" "$before" >"$work/stage.new"
	mv "$work/stage.new" "$work/stage"
	sync
	stage=$1
}

# go_on ends what a run began that was killed, or that went down with the
# server.
go_on() {
	left=$(sed -n 1p "$work/stage")
	before=$(sed -n 2p "$work/stage")
	step "An earlier run was cut off, so that's ended first"
	cut="was cut off"
	load_backup
	master=$(containers master | head -n 1)
	[ -n "$old" ] || old=$(label "$master" org.opencontainers.image.version)
	if [ "$left" = switched ] && [ -n "$master" ] && [ -n "$(containers caddy --no-trunc)" ] && wait_healthy 60; then
		# Someone has started mylab by hand since, and may have used it.
		say "mylab was started since, so it stays as it is."
		left=healthy
	fi
	stage=$left
	[ "$stage" != healthy ] || exit 0
	exit 1
}

# load_backup: what the manifest of the backup says, which goes with before.
load_backup() {
	old='' target=''
	[ -e "$before/manifest" ] || return 0
	old=$(get_env "$before/manifest" version)
	target=$(get_env "$before/manifest" target)
	project=$(get_env "$before/manifest" project)
	files=$(sed -n 's/^file=//p' "$before/manifest")
}

# need PATH KILOBYTES: adds to what each file system must have free.
needs=
need() {
	needs="$needs$2 $(df -Pk "$1" | awk 'NR == 2 { print $4, $6 }')
"
}
check_space() {
	short=$(printf '%s' "$needs" | awk '
		{ free[$3] = $2; sum[$3] += $1 }
		END { for (at in sum) if (sum[at] > free[at]) printf "%s has %d MB free, and this needs about %d MB. ", at, free[at] / 1024, sum[at] / 1024 }')
	[ -z "$short" ] || problem "There's too little space: ${short% }" "Free some. Often it's images that nothing uses: ${as_user}docker image prune -a"
}

# check_running: what an update and a rollback need of what runs now.
check_running() {
	old=$(label "$master" org.opencontainers.image.version) || old=
	[ -n "$old" ] || die "Can't tell which version of mylab runs in $dir, so nothing was changed."
	[ ! -e "$dir/.install-unfinished" ] ||
		problem "The install in $dir hasn't finished." "Finish it with the command that you began it with."
	case "$(docker inspect --format '{{.State.Status}} {{if .State.Health}}{{.State.Health.Status}}{{end}}' "$master")" in
	"running healthy") ;;
	*)
		problem "mylab $old isn't running well, so there'd be nothing good to go back to." "Put it right first. Its log: cd $dir && ${as_user}docker compose logs master"
		return 0
		;;
	esac
	if ! config=$(compose config 2>&1); then
		problem "Docker Compose refuses the files in $dir: $(printf '%s' "$config" | tail -n 1)" "Correct them."
		return 0
	fi
	wants=$(printf '%s\n' "$config" | image_of)
	runs=$(docker inspect --format '{{.Config.Image}}' "$master")
	[ "$wants" = "$runs" ] ||
		problem "$dir/.env was changed since mylab was started: it wants $wants, and $runs runs." \
			"Run: cd $dir && ${as_user}docker compose up -d. Or put the old value back in .env."
}

# stage_release downloads the release's files, and picks those to replace.
stage_release() {
	release=$work/files staged=$work/staged
	mkdir "$release" "$staged"
	download "$archive_url" "$archive_sha256" "$work/archive"
	tar -xzof "$work/archive" -C "$release" || die "Couldn't unpack the release's files."
	kept=''
	for file in $(names "$release"); do
		if [ ! -e "$dir/$file" ]; then
			cp "$release/$file" "$staged/$file"
			continue
		fi
		now=$(sum "$dir/$file") next=$(sum "$release/$file")
		[ "$now" != "$next" ] || continue
		case "$file" in
		# Nothing reads the one, and the other is the user's.
		.env.example) ;;
		smtp_password) continue ;;
		*)
			if ! printf '%s\n' "$known" | grep -q "^$file $now"; then
				# Edited. It can stay when this release didn't change it.
				was=$(printf '%s\n' "$known" | sed -n "s/^$file \([0-9a-f]*\) $old\$/\1/p")
				ever=$(printf '%s\n' "$known" | sed -n "s/^$file \([0-9a-f]*\).*/\1/p" | sort -u)
				if [ "$was" = "$next" ] || [ "$ever" = "$next" ]; then
					kept="$kept $file"
					continue
				fi
				say ""
				say "Your $dir/$file (-), and this release's (+):"
				diff -u "$dir/$file" "$release/$file" | tail -n +3 || :
				problem "You've edited $file, which this release changes." \
					"What to do with your change: $guide/upgrade.md#a-file-that-you-edited"
				continue
			fi
			;;
		esac
		cp "$release/$file" "$staged/$file"
	done
	cp "$dir/.env" "$staged/.env"
	# The image of a build, which no release is.
	dropped=$(get_env "$dir/.env" MYLAB_IMAGE)
	case "$dropped" in
	mylab-platform | ghcr.io/analitika-tech/mylab/platform-candidate) grep -v '^MYLAB_IMAGE=' "$dir/.env" >"$staged/.env" ;;
	*) dropped= ;;
	esac
	set_env "$staged/.env" MYLAB_VERSION "$version"
	[ -z "$image" ] || set_env "$staged/.env" MYLAB_IMAGE "$image"
}

# staged_config TAG: checks the new files together with the user's own, and
# sets staged_files and new_image, whose tag must be TAG.
staged_config() {
	staged_files=$(printf '%s\n' "$next_files" | while IFS= read -r file; do
		if [ "$file" = "$dir/compose.yaml" ] && [ -e "$staged/compose.yaml" ]; then
			file=$staged/compose.yaml
		fi
		printf '%s\n' "$file"
	done)
	new_image=
	if ! config=$(compose_staged config 2>&1); then
		problem "Docker Compose refuses the files of mylab $target together with yours: $(printf '%s' "$config" | tail -n 1)" "Correct yours, in $dir."
		return 0
	fi
	new_image=$(printf '%s\n' "$config" | image_of)
	[ "${new_image##*:}" = "$1" ] ||
		problem "A compose file of your own sets the master's image, $new_image." "Take that out, so that MYLAB_VERSION in .env sets it."
}

# back_up writes the backup of what runs, with its own image, while it's
# stopped, so that nothing is written after it.
back_up() {
	before=$dir/backups/$(date -u +%Y%m%dT%H%M%SZ)-$old
	mkdir -p "$dir/backups"
	mkdir "$before"
	watch_over
	set_stage stopped
	stop_mylab || fail "mylab couldn't be stopped"
	say "Backing it up to $before"
	said=$(compose run --rm --no-deps -T --entrypoint sh master -c \
		'mylab-master backup --out /tmp/mylab.db >&2 && sha256sum </tmp/mylab.db >&2 && cat /tmp/mylab.db' 2>&1 >"$before/mylab.db") || {
		printf '%s\n' "$said" >>"$log"
		fail "the backup failed: $(printf '%s\n' "$said" | tail -n 1)"
	}
	printf '%s\n' "$said" >>"$log"
	database=$(sum "$before/mylab.db")
	printf '%s\n' "$said" | grep -q "^$database" || fail "the backup isn't a whole copy"
	added=''
	for file in $(names "$staged"); do
		[ -e "$dir/$file" ] || added="$added $file"
	done
	for file in .env .env.example compose.yaml Caddyfile compose.previous-kek.yaml $remove; do
		[ ! -e "$dir/$file" ] || cp "$dir/$file" "$before/$file"
	done
	# The user's own compose files, to look at: nothing replaces them.
	printf '%s\n' "$files" | while IFS= read -r file; do
		case "$file" in
		"$dir/compose.yaml" | "$dir/compose.previous-kek.yaml" | "$dir/secrets/"*) ;;
		*)
			mkdir -p "$before/yours"
			cp "$file" "$before/yours/"
			;;
		esac
	done
	{
		echo "# What update.sh needs to go back to this backup."
		echo "format=1"
		echo "kind=$kind"
		echo "version=$old"
		echo "target=$target"
		echo "image=$(docker inspect --format '{{.Config.Image}}' "$master")"
		echo "image_id=$(docker inspect --format '{{.Image}}' "$master")"
		echo "kek=$(kek_id "$dir/secrets/mylab_kek")"
		echo "database=$database"
		echo "added=${added# }"
		echo "project=$project"
		printf '%s\n' "$files" | sed 's/^/file=/'
	} >"$before/manifest.new"
	mv "$before/manifest.new" "$before/manifest"
	sync
}

# stop_mylab stops Caddy first, then the master, by their labels, since the
# files may be halfway.
stop_mylab() {
	for service in caddy master; do
		for id in $(containers "$service"); do
			docker stop "$id" >>"$log" 2>&1 || return 1
		done
	done
}

remove_master() {
	for id in $(containers master); do
		docker rm --force "$id" >>"$log" 2>&1 || return 1
	done
}

# remove_files FILE...: of the deployment's directory.
remove_files() {
	for file in "$@"; do
		rm -f "${dir:?}/${file:?}" || return 1
	done
}

# put FROM: a directory's files, into the deployment's own, which keep their
# owner, mode and inode.
put() {
	for file in $(names "$1"); do
		case "$file" in
		manifest* | mylab.db | log | yours) continue ;;
		esac
		[ -e "$dir/$file" ] || cp -p "$dir/compose.yaml" "$dir/$file" || return 1
		cat "$1/$file" >"$dir/$file" || return 1
	done
}

# put_database BACKUP: its database, in place of the one there.
put_database() {
	want=$(get_env "$1/manifest" database)
	if [ "$(sum "$1/mylab.db")" != "$want" ]; then
		why="$1/mylab.db isn't what it was when it was made"
		return 1
	fi
	# shellcheck disable=SC2016
	compose run --rm --no-deps -T --entrypoint sh master -c '
		cd "${MYLAB_DATA_DIR:-/var/lib/mylab}" && umask 077 && cat >mylab.db.restore &&
			[ "$(sha256sum <mylab.db.restore | cut -d " " -f 1)" = "$0" ] &&
			rm -f mylab.db-wal mylab.db-shm && mv mylab.db.restore mylab.db && sync' "$want" <"$1/mylab.db" >>"$log" 2>&1 || {
		why="the database couldn't be put back: $(tail -n 1 "$log")"
		return 1
	}
}

# start_master VERSION: the master alone, until it's healthy, and is VERSION.
start_master() {
	if ! compose up -d --no-deps master >>"$log" 2>&1; then
		why="Docker couldn't start it: $(tail -n 1 "$log")"
		return 1
	fi
	master=$(containers master | head -n 1)
	if [ -z "$master" ]; then
		why="it has no container"
		return 1
	fi
	wait_healthy "$patience" migrating || return 1
	is=$(master_says version) || is=
	if [ "$is" != "$1" ]; then
		why="it says that it's ${is:-no version}, and not $1"
		return 1
	fi
}

# start_rest: Caddy, and whatever else the user's files have.
start_rest() {
	if compose config --services 2>>"$log" | grep -qx caddy; then
		# Recreated, since Compose doesn't see that a mounted file changed.
		if ! compose up -d --no-deps --force-recreate caddy >>"$log" 2>&1; then
			why="Docker couldn't start Caddy: $(tail -n 1 "$log")"
			return 1
		fi
	fi
	if ! compose up -d >>"$log" 2>&1; then
		why="Docker couldn't start all of it: $(tail -n 1 "$log")"
		return 1
	fi
	sleep 2
	for id in $(containers caddy); do
		if [ "$(docker inspect --format '{{.State.Status}} {{.RestartCount}}' "$id")" != "running 0" ]; then
			why="Caddy stopped: $(docker logs --tail 1 "$id" 2>&1)"
			return 1
		fi
	done
}

# switch: the files of staged, the database of from, if any, and then target.
switch() {
	step "Stopping mylab $old"
	back_up
	step "Starting mylab $target"
	set_stage switched
	put "$staged" || fail "its files couldn't be put in place"
	# shellcheck disable=SC2086
	remove_files $remove || fail "its files couldn't be put in place"
	files=$next_files
	if [ -n "$from" ]; then
		put_database "$from" || fail "$why"
	fi
	start_master "$target" || fail "$why"
	set_stage healthy
	start_rest || unreachable
	if [ "$https_before" = yes ] && ! check_https "$domain" 60; then
		why="https://$domain worked before, and doesn't any more: $https_error"
		unreachable
	fi
}

# unreachable: the new version is healthy, but nobody gets to it.
unreachable() {
	set_stage switched
	exit 1
}

# keep_log: what the failed version logged, before its container goes.
keep_log() {
	{
		echo "== $why"
		for id in $(containers master) $(containers caddy); do
			docker ps --all --filter "id=$id"
			docker logs --tail 1000 "$id" 2>&1 | hide_token
		done
	} >>"$log" 2>&1
	cp "$log" "$before/log"
}

# go_back puts back the backup that the switch made, and starts it.
go_back() {
	load_backup
	failure="mylab $target didn't start: $why"
	[ -z "$cut" ] || failure="the $(get_env "$before/manifest" kind) to $target $cut"
	keep_log
	printf '\n%sError:%s %s.\n' "$bold" "$plain" "$failure"
	for id in $(containers master); do
		docker logs --tail 15 "$id" 2>&1 | hide_token
	done
	step "Going back to mylab $old, with its data as it was"
	why="it couldn't be stopped"
	added=$(get_env "$before/manifest" added)
	# A new container: what the failed one left mustn't be in the way.
	# shellcheck disable=SC2086
	if stop_mylab && remove_master && put "$before" &&
		remove_files $added &&
		put_database "$before" && start_master "$old" && start_rest; then
		sed 's/^kind=.*/kind=failed/' "$before/manifest" >"$before/manifest.new"
		mv "$before/manifest.new" "$before/manifest"
		cp "$log" "$before/log"
		stage=
		say "mylab $old runs again, with its data as it was before: $failure.
The log is in $before/log"
		return 0
	fi
	failure=$why
	keep_log
	printf '\n%sError:%s mylab %s didn'\''t come back either: %s.\n' "$bold" "$plain" "$old" "$failure"
	say "Nothing is lost: the backup is in $before.
Once the cause is gone, run this command again, which goes on with going back. By hand: $guide/troubleshooting.md#the-master-doesnt-come-back-after-an-update
The log is in $before/log"
	return 1
}

# The trap of EXIT, and so of every end: errors, signals and the normal one.
# shellcheck disable=SC2329
clean_up() {
	status=$?
	set +e
	trap '' INT QUIT TERM HUP
	trap - EXIT
	[ -n "$locked" ] || exit "$status"
	if [ -n "$stage" ]; then
		if [ "$status" != 129 ] && have_terminal; then
			# So that Ctrl-C doesn't get to docker either.
			terminal=$(stty -g </dev/tty 2>/dev/null)
			stty -isig </dev/tty 2>/dev/null
		else
			# Nobody's there, and writing to them would fail.
			exec >>"$log" 2>&1
		fi
	fi
	case "$status" in
	129 | 130 | 143) cut="was interrupted" ;;
	esac
	why=${why:-something went wrong}
	case "$stage" in
	stopped)
		failure=${cut:-failed: $why}
		step "Nothing has changed yet, so mylab $old starts again"
		if start_master "$old" && start_rest; then
			stage=
			rm -rf "${before:?}"
			printf '\n%sError:%s the %s %s. Nothing was changed, and mylab %s runs again.\n' "$bold" "$plain" "$kind" "$failure" "$old"
		else
			printf '\n%sError:%s mylab %s was stopped, and didn'\''t start again: %s. Nothing was changed. Its log: cd %s && %sdocker compose logs\n' \
				"$bold" "$plain" "$old" "$why" "$dir" "$as_user"
		fi
		;;
	switched) go_back ;;
	healthy)
		if start_rest; then
			say "mylab $target runs, in $dir."
		else
			say "mylab $target runs, but not all of it: $why. See: cd $dir && ${as_user}docker compose ps --all"
		fi
		stage=
		;;
	esac
	show_typing
	if [ -z "$stage" ]; then
		rm -rf "${work:?}"
	else
		rm -f "${work:?}/pid"
	fi
	exit "$status"
}

# prune keeps the newest backups, and none of an update that failed.
prune() {
	count=0
	for backup in $(names "$dir/backups" | sort -r); do
		# Not what someone else put there.
		[ -e "$dir/backups/$backup/manifest" ] || continue
		if [ "$(get_env "$dir/backups/$backup/manifest" kind)" != failed ]; then
			count=$((count + 1))
			[ "$count" -gt "$keep" ] || continue
		fi
		rm -rf "${dir:?}/backups/${backup:?}"
	done
}

# finish: from here on, there's nothing to go back from.
finish() {
	cp "$log" "$before/log"
	stage='' locked=''
	rm -rf "${work:?}"
	prune
	step "mylab $target runs, in $dir"
	if [ "$https_before" != yes ]; then
		warn "https://$domain didn't work before either, so it wasn't checked: $https_error"
	fi
}

check_server() {
	check_linux
	check_machine
	check_tools curl tar gzip awk sha256sum stty diff setsid
	check_docker
	have_terminal || problem "There's no terminal to ask you through." "Log in to the server and run the command there, or use ssh -t."
	stop_on_problems
}

# check_switch: the space, and whether the domain works now.
check_switch() {
	# shellcheck disable=SC2016
	size=$(docker exec "$master" sh -c 'du -ck "${MYLAB_DATA_DIR:-/var/lib/mylab}"/mylab.db* | tail -n 1 | cut -f 1')
	[ -z "$from" ] || size=$((size + $(du -k "$from/mylab.db" | cut -f 1)))
	need "$dir" $((size + 10240))
	root=$(docker info --format '{{.DockerRootDir}}')
	# The copy while it's made, the one put back, and what a migration adds.
	need "$root" $((size * 3 + 51200))
	if ! docker image inspect "$new_image" >/dev/null 2>&1; then
		# Containerd's image store keeps the images in its own directory.
		case "$(docker info --format '{{.DriverStatus}}')" in
		*io.containerd*) [ ! -d /var/lib/containerd ] || root=/var/lib/containerd ;;
		esac
		# Packed and unpacked: about twice what runs now.
		need "$root" $(($(docker image inspect --format '{{.Size}}' "$(docker inspect --format '{{.Image}}' "$master")") / 512))
	fi
	check_space
	stop_on_problems
	domain=$(get_env "$dir/.env" MYLAB_DOMAIN)
	if check_https "$domain" 0; then https_before=yes; fi
}

down_for="mylab is down for a minute or so, longer with a large database. Playbook runs and deployments that are running get 30 seconds to finish, and are cancelled then. Your servers, stacks and clusters keep running."

update() {
	if [ "$old" = "$version" ]; then
		say "mylab $version runs in $dir already, so nothing was changed."
		exit 0
	fi
	older "$old" "$version" || die "mylab $old runs in $dir, which is newer than $version, so nothing was changed.
To go back to the version before the last update: $guide/upgrade.md#go-back"
	stage_release
	staged_config "$version"
	stop_on_problems
	check_switch
	say "mylab $old runs in $dir."
	for file in $kept; do
		say "You've edited $file, and this release doesn't change it, so yours stays."
	done
	[ -z "$dropped" ] || say "MYLAB_IMAGE=$dropped is taken out of .env: that's a build, and this is a release."
	oldest=$(master_says min_worker_version) || oldest=
	refuses=
	if [ -n "$oldest" ] && older "$oldest" "$min_worker"; then refuses=yes; fi

	step "Update mylab from $old to $version"
	say "What's new: $repo/releases/tag/v$version"
	[ -z "$refuses" ] || say "It refuses workers older than $min_worker: run worker-install in every project afterwards."
	say "$down_for
If the new version doesn't start, mylab $old comes back by itself, with its data."
	say ""
	if ! confirm "Update now?" n; then
		say "Nothing was changed."
		exit 0
	fi
	step "Downloading mylab $version"
	# shellcheck disable=SC2086
	compose_staged pull master $proxy || die "Couldn't pull the images, so nothing was changed."
	switch
	finish
	say "The backup of $old is in $before. To go back to it, as $guide/upgrade.md#go-back says:
   $command -s -- --rollback
The newest $keep backups are kept, and only on this server, so keep some elsewhere too.
Reading their secrets takes the encryption key, which isn't in them. Keep a copy of it somewhere safe. This shows it:
   ${as_user}cat $dir/secrets/mylab_kek"
	host=$(get_env "$dir/.env" MYLAB_SMTP_HOST)
	case "$host" in
	'' | smtp.example.com)
		say ""
		warn_no_email
		[ -z "$host" ] || say "MYLAB_SMTP_HOST in $dir/.env is still the example. Without a mail server, take out the MYLAB_SMTP_ lines and MYLAB_MAIL_FROM."
		;;
	esac
	step "What's left to do"
	if [ -n "$refuses" ]; then
		say "- Run worker-install in every project: workers older than $min_worker can't connect any more."
	else
		say "- The workers of $old go on working. To update them too, run worker-install in every project."
	fi
	say "- In each project with a connected Kubernetes cluster, run labctl cluster connect again."
	if docker logs "$master" 2>&1 | grep -q 'ansible sync'; then
		say "- Python packages for your playbooks are missing. To install them again:
   cd $dir && ${as_user}docker compose exec master mylab-master ansible sync"
	fi
}

# rollback goes back to the newest backup of an older version than runs now.
rollback() {
	kind=rollback
	for backup in $(names "$dir/backups" | sort -r); do
		backup=$dir/backups/$backup
		[ -e "$backup/manifest" ] && [ "$(get_env "$backup/manifest" kind)" = update ] || continue
		target=$(get_env "$backup/manifest" version)
		if older "$target" "$old"; then
			from=$backup
			break
		fi
	done
	[ -n "$from" ] || die "There's no backup of an older version than $old in $dir/backups, so nothing was changed."
	[ "$(sum "$from/mylab.db")" = "$(get_env "$from/manifest" database)" ] ||
		problem "$from/mylab.db isn't what it was when it was made." "Put it right, or move $from away to use the one before it."
	# The key that the backup's secrets are encrypted with.
	rotated='' want=$(get_env "$from/manifest" kek)
	if [ "$(kek_id "$dir/secrets/mylab_kek")" != "$want" ]; then
		rotated=yes
		if [ -e "$dir/secrets/mylab_kek_previous" ] && [ "$(kek_id "$dir/secrets/mylab_kek_previous")" = "$want" ]; then
			printf '%s\n' "$next_files" | grep -Fxq "$dir/compose.previous-kek.yaml" ||
				next_files="$next_files
$dir/compose.previous-kek.yaml"
		else
			problem "The encryption key was replaced since this backup, which needs the old one, with the ID $want." \
				"Put it in $dir/secrets/mylab_kek_previous: $guide/keys.md#a-backup-from-before-a-rotation"
		fi
	fi
	staged=$work/staged
	mkdir "$staged"
	for file in .env .env.example compose.yaml Caddyfile compose.previous-kek.yaml; do
		[ ! -e "$from/$file" ] || cp "$from/$file" "$staged/$file"
	done
	remove=$(get_env "$from/manifest" added)
	new_image=$(get_env "$from/manifest" image)
	staged_config "${new_image##*:}"
	if [ -n "$new_image" ] && docker image inspect "$new_image" >/dev/null 2>&1 &&
		[ "$(docker image inspect --format '{{.Id}}' "$new_image")" != "$(get_env "$from/manifest" image_id)" ]; then
		problem "The image $new_image isn't the one that the backup was made with." "Get that one back, or remove this one if it comes from a registry: ${as_user}docker image rm $new_image"
	fi
	stop_on_problems
	check_switch
	when=$(printf '%s\n' "${from##*/}" | sed 's/^\(....\)\(..\)\(..\)T\(..\)\(..\).*/\1-\2-\3 \4:\5 UTC/')

	step "Go back from mylab $old to $target"
	warn "everything that changed in mylab since $when is lost: projects, servers, stacks, users, settings. Who was removed or whose token was revoked since then gets back in, and workers that joined since then must be installed again."
	say "Your clusters themselves don't change: what was deployed since stays deployed.
.env and the release's files go back to what they were, too. Your own compose files and the encryption key stay.
A backup of what runs now is made first, and comes back by itself if mylab $target doesn't start.
$down_for"
	say ""
	if ! confirm "Go back to mylab $target now?" n; then
		say "Nothing was changed."
		exit 0
	fi
	if ! docker image inspect "$new_image" >/dev/null 2>&1; then
		step "Downloading mylab $target"
		compose_staged pull master || die "Couldn't pull the image, so nothing was changed."
	fi
	switch
	finish
	say "What ran until now, mylab $old with its data, is in $before."
	if [ -n "$rotated" ]; then
		step "What's left to do"
		say "The database is encrypted with the previous key again. Change it to the new one, then start mylab without the previous key:
   cd $dir && ${as_user}docker compose exec master mylab-master keys rotate
   cd $dir && ${as_user}docker compose up -d"
	fi
}

main() {
	# The rest of the pipe isn't for the commands that this runs.
	exec </dev/null
	# Backups are for root alone. The deployment's own files keep their modes.
	umask 077
	# Compose would take these from the environment rather than from .env.
	unset COMPOSE_FILE COMPOSE_PROJECT_NAME COMPOSE_PROFILES COMPOSE_ENV_FILES COMPOSE_PATH_SEPARATOR \
		MYLAB_VERSION MYLAB_IMAGE MYLAB_DOMAIN MYLAB_SUBNET \
		MYLAB_SMTP_HOST MYLAB_SMTP_PORT MYLAB_SMTP_USERNAME MYLAB_SMTP_TLS MYLAB_MAIL_FROM
	action=update
	case "$*" in
	'') ;;
	--rollback) action=rollback ;;
	"--watch "*) action=watch ;;
	*) die "The only option is --rollback." ;;
	esac
	trap clean_up EXIT
	trap 'exit 130' INT QUIT
	trap 'exit 143' TERM
	trap 'exit 129' HUP
	compose='' old='' from='' remove='' https_before=no https_error=''
	kind=update target=$version
	if [ "$action" = watch ]; then
		shift
		watch "$@"
		exit 0
	fi

	step "Checking this server"
	check_server
	find_deployment
	take_lock
	next_files=$files
	master=$(containers master | head -n 1)
	check_running
	stop_on_problems
	proxy=$(compose config --services | grep -x caddy) || proxy=
	$action
	exit 0
}

main "$@"
