# What install.sh shares with the scripts beside it: messages, questions,
# root, the checks of Docker, .env, and the start. build/installer.sh puts it
# into each script, in place of its line "#@common@", so that each is one
# file to download. Plain POSIX sh: dash runs it on Debian and Ubuntu.
#
# It sets nothing but functions and plain variables, so reading it changes
# nothing: a script starts on its last line.

dir=/opt/mylab
repo=https://github.com/analitika-tech/mylab

# How to run a command as root, and docker: empty and "docker", or with sudo.
sudo=
docker=docker

bold='' plain=''
if [ -t 1 ]; then
	bold=$(printf '\033[1m') plain=$(printf '\033[0m')
fi

say() { printf '%s\n' "$*"; }
step() { printf '\n%s%s%s\n' "$bold" "$*" "$plain"; }
warn() { printf '%sWarning:%s %s\n' "$bold" "$plain" "$*" >&2; }
die() {
	printf '\n%sError:%s %s\n' "$bold" "$plain" "$*" >&2
	exit 1
}

# as_root COMMAND...
as_root() {
	if [ -n "$sudo" ]; then sudo "$@"; else "$@"; fi
}

# run_docker ARGS...: docker, as root when the user can't reach it.
run_docker() {
	if [ "$docker" = docker ]; then docker "$@"; else sudo docker "$@"; fi
}

# compose_in DIR ARGS...: docker compose, in a deployment's directory.
compose_in() {
	(cd "$1" && shift && run_docker compose "$@")
}

# have_terminal: whether there's a terminal to ask through. The scripts come
# in through a pipe, which is their standard input.
have_terminal() {
	(: </dev/tty >/dev/tty) 2>/dev/null
}

# The terminal's settings while it doesn't show what's typed.
terminal=
show_typing() {
	if [ -n "$terminal" ]; then
		stty "$terminal" </dev/tty 2>/dev/null || :
		terminal=
	fi
}

# ask QUESTION [DEFAULT]: sets answer, without the spaces around it.
ask() {
	printf '%s%s: ' "$1" "${2:+ [$2]}" >/dev/tty
	IFS= read -r answer </dev/tty || die "No answer, so nothing more is done."
	answer=${answer#"${answer%%[![:space:]]*}"}
	answer=${answer%"${answer##*[![:space:]]}"}
	answer=${answer:-${2:-}}
}

# ask_secret QUESTION: sets answer as it's typed, without showing it. From
# here on, sh -x prints nothing more, which would show it.
ask_secret() {
	{ set +x; } 2>/dev/null
	# A variable of this name in the environment would pass it on to every
	# command.
	unset answer
	# First this, then the question: a quick answer would still show.
	terminal=$(stty -g </dev/tty)
	stty -echo </dev/tty
	printf '%s (not shown): ' "$1" >/dev/tty
	IFS= read -r answer </dev/tty || die "No answer, so nothing more is done."
	show_typing
	printf '\n' >/dev/tty
}

# confirm QUESTION y|n: whether the answer is yes; Enter is the default.
confirm() {
	while :; do
		if [ "$2" = y ]; then ask "$1 [Y/n]"; else ask "$1 [y/N]"; fi
		case "${answer:-$2}" in
		[yY] | [yY][eE][sS]) return 0 ;;
		[nN] | [nN][oO]) return 1 ;;
		esac
		say "Please answer y or n." >/dev/tty
	done
}

# The problems that the checks find, which are shown together.
problems=
# problem WHAT HOW: adds one, with how to fix it.
problem() {
	problems="$problems
  - $1
    $2"
}
stop_on_problems() {
	if [ -n "$problems" ]; then
		printf '\n%sError:%s nothing was changed. Fix this first, then run the command again:\n%s\n' "$bold" "$plain" "$problems" >&2
		exit 1
	fi
}

# check_linux: the others make no sense on another system.
check_linux() {
	[ "$(uname -s)" = Linux ] || die "mylab's server runs on Linux, and this is $(uname -s). Run this on the server."
}

check_machine() {
	case "$(uname -m)" in
	x86_64 | amd64 | aarch64 | arm64) ;;
	*) problem "This machine is $(uname -m)." "mylab runs on amd64 (x86_64) and arm64 (aarch64)." ;;
	esac
}

# check_tools COMMAND...
check_tools() {
	missing=
	for tool in "$@"; do
		command -v "$tool" >/dev/null 2>&1 && continue
		case "$tool" in
		awk) tool=gawk ;;
		sha256sum | stty) tool=coreutils ;;
		setsid) tool=util-linux ;;
		esac
		case " $missing " in
		*" $tool "*) ;;
		*) missing="${missing:+$missing }$tool" ;;
		esac
	done
	[ -n "$missing" ] || return 0
	prefix=
	[ "$(id -u)" = 0 ] || prefix="sudo "
	if command -v apt-get >/dev/null 2>&1; then
		how="Install with: ${prefix}apt-get update && ${prefix}apt-get install -y $missing"
	elif command -v dnf >/dev/null 2>&1; then
		how="Install with: ${prefix}dnf install -y $missing"
	else
		how="Install with your system's package manager."
	fi
	problem "Missing: $missing." "$how"
}

# check_root finds out how to run a command as root.
check_root() {
	[ "$(id -u)" != 0 ] || return 0
	if ! command -v sudo >/dev/null 2>&1; then
		problem "You aren't root, and sudo isn't installed." "Run the command again as root."
		return 0
	fi
	if ! sudo -n true 2>/dev/null; then
		say "Some steps need root, so sudo may ask for your password."
		if ! sudo true; then
			problem "You may not use sudo." "Run the command again as root, or as a user who may use sudo."
			return 0
		fi
	fi
	sudo=sudo
}

# check_docker: Docker Engine runs on this server, with Compose, in a way
# that can read the files of /opt/mylab as they are.
check_docker() {
	if ! command -v docker >/dev/null 2>&1; then
		problem "Docker isn't installed." "Install Docker Engine: https://docs.docker.com/engine/install/"
		return 0
	fi
	case "$(docker --version 2>/dev/null)" in
	*[pP]odman*)
		problem "The command docker is Podman's." "Install Docker Engine: https://docs.docker.com/engine/install/"
		return 0
		;;
	esac
	case "$(docker context inspect --format '{{.Endpoints.docker.Host}}' 2>/dev/null)" in
	'' | unix://*) ;;
	*)
		problem "The command docker uses another machine's Docker." "Use this server's: unset DOCKER_HOST, and run: docker context use default"
		return 0
		;;
	esac
	if ! docker version --format '{{.Server.Version}}' >/dev/null 2>&1; then
		if [ -n "$sudo" ] && sudo docker version --format '{{.Server.Version}}' >/dev/null 2>&1; then
			docker="sudo docker"
		else
			problem "Docker isn't running, or you may not use it." "Start it as root with: systemctl enable --now docker"
			return 0
		fi
	fi
	case "$(run_docker info --format '{{.OperatingSystem}} {{.DockerRootDir}} {{.SecurityOptions}}' 2>/dev/null)" in
	*/snap/*)
		problem "Docker is installed as a snap, which can't read $dir." "Replace it with Docker Engine: https://docs.docker.com/engine/install/"
		;;
	"Docker Desktop"*)
		problem "This is Docker Desktop, which runs containers in a virtual machine." "Use Docker Engine: https://docs.docker.com/engine/install/"
		;;
	*name=rootless* | *name=userns*)
		problem "Docker runs rootless, or remaps users, so mylab couldn't read its secrets." "Use Docker Engine's default mode: https://docs.docker.com/engine/install/"
		;;
	*name=selinux*)
		warn "Docker uses SELinux, which may keep mylab from reading its files in $dir."
		;;
	esac
	compose=$(run_docker compose version --short 2>/dev/null) || compose=
	compose=${compose#v}
	case "${compose%%.*}" in
	'' | *[!0-9]* | 0 | 1)
		compose=
		problem "Docker Compose, version 2 or later, isn't installed." "Install the Compose plugin: https://docs.docker.com/compose/install/linux/"
		;;
	esac
}

# bound PROTOCOL PORT: whether something on the server has the port, as the
# kernel lists it: the local address is field 2, its port in hexadecimal,
# and 0A in field 4 is a listening TCP socket.
bound() {
	cat "/proc/net/$1" "/proc/net/${1}6" 2>/dev/null |
		awk -v port="$(printf ':%04X' "$2")" -v protocol="$1" '
			substr($2, length($2) - 4) == port && (protocol == "udp" || $4 == "0A") { found = 1 }
			END { exit !found }'
}

# check_ports: 80 and 443 are free, or mylab's own. A port that Docker
# publishes may have no listener, so docker is asked too.
check_ports() {
	for port in 80/tcp 443/tcp 443/udp; do
		holder=
		if [ -n "$compose" ]; then
			[ -z "$(run_docker ps --quiet --filter "publish=$port" --filter label=com.docker.compose.project=mylab 2>/dev/null)" ] || continue
			holder=$(run_docker ps --filter "publish=$port" --format '{{.Names}}' 2>/dev/null | head -n 1)
		fi
		if [ -n "$holder" ]; then
			problem "Port $port is taken, by the container $holder." "mylab needs the ports 80 and 443. Stop the container, or use another server."
		elif bound "${port#*/}" "${port%/*}"; then
			problem "Port $port is taken." "mylab needs the ports 80 and 443. To see what has it, run as root: ss -lntup"
		fi
	done
}

# set_env FILE NAME VALUE: sets NAME in place of its line, commented out or
# not, or at the end. A value is quoted when Compose would read something
# else into it; the callers refuse a '.
set_env() {
	case "$3" in
	*[!A-Za-z0-9@._+:/-]*) line="$2='$3'" ;;
	*) line="$2=$3" ;;
	esac
	NAME="$2" LINE="$line" awk '
		BEGIN { name = ENVIRON["NAME"]; line = ENVIRON["LINE"] }
		$0 ~ "^(# ?)?" name "=" { if (!done) print line; done = 1; next }
		{ print }
		END { if (!done) print line }' "$1" >"$1.new"
	mv "$1.new" "$1"
}

# get_env FILE NAME: prints its value.
get_env() {
	sed -n "s/^$2=//p" "$1" | tail -n 1 | sed "s/^'\(.*\)'\$/\1/; s/^\"\(.*\)\"\$/\1/"
}

# download URL SHA256 FILE
download() {
	curl -fsSL --retry 3 --connect-timeout 15 -o "$3" "$1" || die "Couldn't download $1."
	[ "$(sha256sum <"$3" | cut -d ' ' -f 1)" = "$2" ] ||
		die "$1 isn't the file that this release has: its checksum is wrong. Try again."
}

# wait_healthy SECONDS [migrating]: waits until the container master, by its
# ID, is healthy. Otherwise, why is the reason. Docker calls a container
# unhealthy after about three minutes, which a long migration can take: with
# migrating, that's a failure only once the master answers that it isn't ready.
wait_healthy() {
	restarts=
	waited=0
	while :; do
		# The status, the health, and how often Docker restarted it.
		state=$(run_docker inspect --format '{{.State.Status}} {{if .State.Health}}{{.State.Health.Status}}{{end}} {{.RestartCount}}' "$master") || {
			why="its container is gone"
			return 1
		}
		restarts=${restarts:-${state##* }}
		case "$state" in
		"running healthy "*) return 0 ;;
		"running unhealthy "*)
			why="it runs, but isn't ready"
			[ "${2:-}" = migrating ] || return 1
			if run_docker inspect --format '{{range .State.Health.Log}}{{.Output}}{{end}}' "$master" | grep -q answered; then
				return 1
			fi
			;;
		"running "*) ;;
		*)
			why="it stopped"
			return 1
			;;
		esac
		if [ "${state##* }" != "$restarts" ]; then
			why="it stopped, and Docker restarted it"
			return 1
		fi
		if [ "$waited" -ge "$1" ]; then
			why="it wasn't ready after $1 seconds"
			return 1
		fi
		sleep 2
		waited=$((waited + 2))
	done
}

# hide_token: the setup token is for the one who finishes the install.
hide_token() { sed 's/mlb_[a-z2-7]*/mlb_.../g'; }

# check_https DOMAIN SECONDS: whether the domain answers over HTTPS, with a
# certificate that's trusted, within the time. https_error is why not.
check_https() {
	waited=0
	until https_error=$(curl -fsS --max-time 5 -o /dev/null "https://$1/readyz" 2>&1); do
		[ "$waited" -lt "$2" ] || return 1
		sleep 3
		waited=$((waited + 3))
	done
}

# warn_no_email: what doesn't work without a mail server, in the words of
# the section Email of docs/site/operations/install.md, which the checks
# compare (test/installer/check.sh).
warn_no_email() {
	warn "the SMTP credentials are missing, so mylab can't send email. Without them, these don't work:
  - Inviting users: the first admin stays the only user.
  - Sign-in links: users without a password can't sign in, except through single sign-on.
  - Alerts by email: alerts still show in the web UI, and go to webhooks.
  - Emails about your account, such as an expiring token or a locked MFA sign-in.
To set it up later: $repo/blob/v$version/docs/site/operations/install.md#email"
}
