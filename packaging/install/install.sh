#!/bin/sh
# Installs a release of mylab on this server, in /opt/mylab:
#
#   curl -fsSL https://github.com/analitika-tech/mylab/releases/latest/download/install.sh | sh
#
# It checks the server first, and changes nothing while something is missing.
# Then it asks for the domain and, if you like, the mail server, and does
# what docs/site/operations/install.md does by hand. It never replaces an
# encryption key or an .env: where mylab is installed, it changes nothing,
# and where an earlier run broke off, it goes on from there.
#
# This is the source: build/installer.sh makes the script of a release, with
# its version, and the address and checksum of its files.
set -eu

version='@version@'
archive_url='@archive_url@'
archive_sha256='@archive_sha256@'
# The platform's image, when it isn't the default of compose.yaml.
image='@image@'

#@common@

# The new deployment is prepared here, and becomes /opt/mylab in one step, so
# /opt/mylab is complete or not there. It's the lock of two runs, too.
prepared=$dir.installing
# In /opt/mylab, until mylab has started once.
unfinished=$dir/.install-unfinished
preparing=

# The trap of EXIT, and so of every end.
# shellcheck disable=SC2329
clean_up() {
	status=$?
	trap '' INT TERM HUP
	show_typing
	if [ -n "$preparing" ]; then
		# No database has used its key yet.
		as_root rm -rf "$prepared"
		say "Nothing was installed." >&2
	elif [ "$status" -ge 128 ] && [ -e "$unfinished" ]; then
		say "mylab is in $dir, but hasn't finished starting. Run this command again to go on." >&2
	fi
	exit "$status"
}

# find_install: what's in /opt/mylab: new, unfinished, installed or partial,
# with the missing files in missing.
find_install() {
	missing=
	if [ ! -e "$dir" ] && [ ! -L "$dir" ]; then
		found=new
		return 0
	fi
	if [ -d "$dir" ] && [ -r "$dir" ] && [ -z "$(ls -A "$dir")" ]; then
		found=new
		return 0
	fi
	for file in compose.yaml Caddyfile .env; do
		[ -e "$dir/$file" ] || missing="$missing $file"
	done
	# Only its owner can look into secrets/.
	if [ ! -d "$dir/secrets" ] || { [ -x "$dir/secrets" ] && [ ! -e "$dir/secrets/mylab_kek" ]; }; then
		missing="$missing secrets/mylab_kek"
	fi
	if [ -n "$missing" ]; then
		found=partial
	elif [ -e "$unfinished" ]; then
		found=unfinished
	else
		found=installed
	fi
}

# check_leftovers: a database without its deployment needs the key that it
# was made with, and a new install would give it another.
check_leftovers() {
	[ -n "$compose" ] || return 0
	if [ -n "$(run_docker volume ls --quiet --filter 'name=^mylab_mylab-data$' 2>/dev/null)" ]; then
		problem "mylab's database is here already, in the Docker volume mylab_mylab-data, but $dir isn't." \
			"Put $dir back, with its encryption key. Only if you don't need the data: docker volume rm mylab_mylab-data"
	elif [ -n "$(run_docker ps --all --quiet --filter label=com.docker.compose.project=mylab 2>/dev/null)" ]; then
		problem "Containers of a Compose project named mylab are here already, but $dir isn't." \
			"See where they're from with: docker compose ls --all"
	fi
}

ask_domain() {
	label='[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?'
	while :; do
		ask "The domain for mylab, such as mylab.example.com"
		domain=$(printf '%s' "$answer" | tr '[:upper:]' '[:lower:]')
		domain=${domain#https://}
		domain=${domain#http://}
		domain=${domain%/}
		if printf '%s\n' "$domain" | grep -Eq "^($label\\.)+$label\$" &&
			! printf '%s\n' "$domain" | grep -Eq '\.[0-9]+$'; then
			return 0
		fi
		say "Please give a domain name alone, such as mylab.example.com: no IP address, port or path." >/dev/tty
	done
}

# own_addresses: the server's addresses, IPv4 and IPv6, as getent writes them.
own_addresses() {
	awk '$1 ~ /--$/ { address = $2 } /host LOCAL/ { print address }' /proc/net/fib_trie 2>/dev/null | sort -u
	awk '{
		# Eight groups without leading zeros, the longest run of zeros as ::.
		best = 0; run = 0
		for (i = 1; i <= 8; i++) {
			group[i] = substr($1, 4 * i - 3, 4)
			sub(/^0+/, "", group[i])
			if (group[i] == "") { group[i] = "0"; run++ } else run = 0
			if (run > best) { best = run; last = i }
		}
		text = ""
		for (i = 1; i <= 8; i++) {
			if (best > 1 && i > last - best && i <= last) {
				if (i == last) text = text "::"
				continue
			}
			text = text (text == "" || text ~ /:$/ ? "" : ":") group[i]
		}
		print text
	}' /proc/net/if_inet6 2>/dev/null || :
}

# check_dns: compares the domain's addresses with the server's own, and asks
# nobody outside. dns is right, wrong, none without a record, or unknown
# where it can't tell.
check_dns() {
	dns=unknown
	command -v getent >/dev/null 2>&1 || return 0
	points=$(getent ahosts "$domain" 2>/dev/null | awk '{ print $1 }' | sort -u) || points=
	if [ -z "$points" ]; then
		dns=none
		warn "$domain has no DNS record yet. Create one that points at this server: until then, mylab gets no certificate, and nobody can open it."
		return 0
	fi
	own=$(own_addresses)
	public=$(printf '%s\n' "$own" | grep -Ev '^(0\.|127\.|10\.|192\.168\.|169\.254\.|172\.(1[6-9]|2[0-9]|3[01])\.|100\.(6[4-9]|[7-9][0-9]|1[01][0-9]|12[0-7])\.|::1$|::$|fe[89ab]|f[cd])') || public=
	elsewhere=
	for address in $points; do
		case "$address" in
		127.* | ::1)
			say "This server itself finds $domain at $address, probably in /etc/hosts, so its DNS can't be checked. Make sure that it points at this server."
			return 0
			;;
		esac
		printf '%s\n' "$own" | grep -Fxq -- "$address" || elsewhere="${elsewhere:+$elsewhere, }$address"
	done
	if [ -z "$elsewhere" ]; then
		dns=right
		say "$domain points at this server."
	elif [ -z "$public" ]; then
		say "$domain points at $elsewhere. This server only knows its private address, as many cloud servers do: check that this is its public one."
	else
		dns=wrong
		public=$(printf '%s' "$public" | tr '\n' ' ')
		warn "$domain points at $elsewhere, and this server is ${public% }. Unless a proxy is in between, correct the DNS record: until then, mylab gets no certificate, and nobody can open it."
	fi
}

# valid_setting: whether answer can stand in .env.
valid_setting() {
	case "$answer" in
	'' | *[[:cntrl:]]* | *"'"*) return 1 ;;
	esac
}

ask_email() {
	email=no smtp_host='' smtp_port='' smtp_tls='' smtp_username='' mail_from=''
	say ""
	say "mylab sends invites, sign-in links and alerts by email, through your mail server (SMTP). You can set it up later, too."
	if ! confirm "Set up email now?" n; then
		return 0
	fi
	while :; do
		ask "Mail server, such as smtp.example.com (empty: no email)"
		[ -n "$answer" ] || return 0
		case "$answer" in
		*[!A-Za-z0-9.:-]*) ;;
		*:*:*) break ;;
		*:*) ;;
		*) break ;;
		esac
		say "Please give the server's name alone: the port is the next question." >/dev/tty
	done
	smtp_host=$answer
	while :; do
		ask "Port" 587
		case "$answer" in
		*[!0-9]* | ??????*) ;;
		*) if [ "$answer" -ge 1 ] && [ "$answer" -le 65535 ]; then break; fi ;;
		esac
		say "Please give a number from 1 to 65535." >/dev/tty
	done
	smtp_port=$answer
	smtp_tls=starttls
	[ "$smtp_port" != 465 ] || smtp_tls=tls
	while :; do
		ask "Encryption, starttls or tls" "$smtp_tls"
		case "$answer" in
		[sS][tT][aA][rR][tT][tT][lL][sS]) smtp_tls=starttls && break ;;
		[tT][lL][sS]) smtp_tls=tls && break ;;
		esac
		say "Please answer starttls or tls." >/dev/tty
	done
	while :; do
		ask "Username"
		if valid_setting; then break; fi
		say "Please give the username, which can't have a ' in it." >/dev/tty
	done
	smtp_username=$answer
	while :; do
		ask_secret "Password"
		[ -z "$answer" ] || break
		say "Please give the password." >/dev/tty
	done
	smtp_password=$answer
	answer=
	address='^[^[:space:]<>"@,]+@[^[:space:]<>"@,]+$'
	mail_from=mylab@$domain
	if printf '%s\n' "$smtp_username" | grep -Eq "$address"; then
		mail_from=$smtp_username
	fi
	while :; do
		ask "Sender's address" "$mail_from"
		if valid_setting && printf '%s\n' "$answer" | grep -Eq "$address"; then break; fi
		say "Please give an email address." >/dev/tty
	done
	mail_from=$answer
	email=yes
}

# prepare makes the whole deployment in /opt/mylab.installing, and pulls the
# images, then moves it to /opt/mylab.
prepare() {
	as_root mkdir -p "${dir%/*}"
	if ! as_root mkdir "$prepared" 2>/dev/null; then
		# Another run writes its pid right after it makes the directory.
		[ -e "$prepared/pid" ] || sleep 1
		other=$(cat "$prepared/pid" 2>/dev/null) || other=
		if [ -n "$other" ] && [ -d "/proc/$other" ]; then
			die "Another install is running, as process $other. If it isn't one, delete $prepared, and run this command again."
		fi
		say "Removing what an earlier run left in $prepared."
		as_root rm -rf "$prepared"
		as_root mkdir "$prepared" || die "Couldn't create $prepared."
	fi
	preparing=yes
	as_root chown "$(id -u):$(id -g)" "$prepared"
	chmod 0755 "$prepared"
	echo $$ >"$prepared/pid"
	# Another run may have finished during the questions.
	find_install
	[ "$found" = new ] || die "$dir isn't empty any more. Run this command again."

	step "Downloading mylab $version"
	download "$archive_url" "$archive_sha256" "$prepared/archive"
	tar -xzof "$prepared/archive" -C "$prepared" || die "Couldn't unpack the release's files."
	rm "$prepared/archive"

	# .env.example has the mail settings commented out: without a mail
	# server, they stay so, since mylab refuses to start with only some.
	cp "$prepared/.env.example" "$prepared/.env"
	set_env "$prepared/.env" MYLAB_VERSION "$version"
	set_env "$prepared/.env" MYLAB_DOMAIN "$domain"
	[ -z "$image" ] || set_env "$prepared/.env" MYLAB_IMAGE "$image"
	if [ "$email" = yes ]; then
		set_env "$prepared/.env" MYLAB_SMTP_HOST "$smtp_host"
		set_env "$prepared/.env" MYLAB_SMTP_PORT "$smtp_port"
		set_env "$prepared/.env" MYLAB_SMTP_USERNAME "$smtp_username"
		set_env "$prepared/.env" MYLAB_SMTP_TLS "$smtp_tls"
		set_env "$prepared/.env" MYLAB_MAIL_FROM "myLab <$mail_from>"
	fi
	mkdir -m 0700 "$prepared/secrets"
	# printf is the shell's own, so the password is in no process's arguments.
	(
		umask 077
		openssl rand -base64 32 >"$prepared/secrets/mylab_kek"
		[ "$email" = no ] || printf '%s\n' "$smtp_password" >"$prepared/secrets/smtp_password"
	) || die "Couldn't write the secrets."
	smtp_password=
	[ "$(wc -c <"$prepared/secrets/mylab_kek")" -ge 44 ] || die "Couldn't create the encryption key."
	compose_in "$prepared" pull || die "Couldn't pull the images."

	# uid 10001 is the master's.
	for file in "$prepared"/secrets/*; do
		as_root chown 10001:10001 "$file"
	done
	echo "install.sh removes this file once mylab has started." >"$prepared/${unfinished##*/}"
	rm "$prepared/pid"
	if [ -e "$dir" ]; then
		as_root rmdir "$dir" || die "$dir can't be replaced: is it a mount point, or a link?"
	fi
	as_root mv "$prepared" "$dir"
	preparing=
}

# start: starts the deployment in /opt/mylab, and waits until the master is
# healthy. It sets master, the ID of its container.
start() {
	why="Docker couldn't start it"
	compose_in "$dir" up -d || failed_start
	master=$(compose_in "$dir" ps --all --quiet master) || failed_start
	[ -n "$master" ] || failed_start
	wait_healthy 180 || failed_start
}

failed_start() {
	printf '\n' >&2
	compose_in "$dir" ps --all >&2 || :
	compose_in "$dir" logs --no-color --no-log-prefix --tail 20 master 2>&1 | hide_token >&2 || :
	die "mylab didn't start: $why. The last lines of its log are above, and the whole log is in:
  cd $dir && $docker compose logs
Its settings are in $dir/.env. Once they're right, run this command again: it goes on from here."
}

finish() {
	step "Starting mylab"
	start
	as_root rm -f "$unfinished"
	# Only since this start: each start makes a new token.
	token=$(run_docker logs --since "$(run_docker inspect --format '{{.State.StartedAt}}' "$master")" "$master" 2>&1 |
		sed -n 's/.*setup token \(mlb_[a-z2-7]*\).*/\1/p' | tail -n 1)
	say "mylab $(get_env "$dir/.env" MYLAB_VERSION) runs, in $dir."
	say "Checking https://$domain: the certificate can take a minute."
	case "$dns" in
	none) patience=0 ;;
	wrong) patience=15 ;;
	*) patience=90 ;;
	esac
	if check_https "$domain" "$patience"; then
		say "https://$domain works."
	else
		warn "https://$domain doesn't work yet: ${https_error:-no answer}
Check that $domain points at this server, and that the ports 80 and 443 are open to the internet, also in your provider's firewall. mylab keeps trying to get the certificate. To see why it can't:
  cd $dir && $docker compose logs caddy"
	fi
	if [ -z "$(get_env "$dir/.env" MYLAB_SMTP_HOST)" ]; then
		say ""
		warn_no_email
	fi
	step "What's left to do"
	if [ -n "$token" ]; then
		say "1. Create the first admin: open https://$domain/setup
   Setup token: $token"
	else
		say "1. Sign in: https://$domain"
	fi
	say "2. Keep a copy of the encryption key somewhere safe, such as a password manager. Without it, the secrets in mylab and in its backups are lost. This shows it:
   ${sudo:+sudo }cat $dir/secrets/mylab_kek"
}

main() {
	# The rest of the pipe isn't for the commands that this runs.
	exec </dev/null
	umask 022
	# Compose would take these from the environment rather than from .env.
	unset COMPOSE_FILE COMPOSE_PROJECT_NAME COMPOSE_PROFILES COMPOSE_ENV_FILES COMPOSE_PATH_SEPARATOR \
		MYLAB_VERSION MYLAB_IMAGE MYLAB_DOMAIN MYLAB_SUBNET \
		MYLAB_SMTP_HOST MYLAB_SMTP_PORT MYLAB_SMTP_USERNAME MYLAB_SMTP_TLS MYLAB_MAIL_FROM
	# A variable from the environment would stay there, with the password.
	unset smtp_password
	smtp_password='' compose='' domain='' dns=''

	check_linux
	find_install
	case "$found" in
	installed)
		say "mylab $(get_env "$dir/.env" MYLAB_VERSION) is installed in $dir already, so nothing was changed."
		say "To update it to the newest release:
  curl -fsSL $repo/releases/latest/download/update.sh | sh"
		exit 0
		;;
	partial)
		die "$dir isn't empty, and isn't a complete install either, so nothing was changed. Missing:$missing
Complete it by hand, or move it away and run this command again: $repo/blob/v$version/docs/site/operations/install.md"
		;;
	esac

	trap clean_up EXIT
	trap 'exit 130' INT
	trap 'exit 143' TERM
	trap 'exit 129' HUP

	step "Checking this server"
	check_machine
	check_tools curl openssl tar gzip awk sha256sum stty
	check_root
	check_docker
	check_ports
	if [ "$found" = new ]; then
		check_leftovers
		have_terminal || problem "There's no terminal to ask you through." "Log in to the server and run the command there, or use ssh -t."
	fi
	stop_on_problems
	say "It has all that mylab needs."

	if [ "$found" = unfinished ]; then
		say "An earlier run didn't finish. Going on with its encryption key and its settings, in $dir/.env."
		domain=$(get_env "$dir/.env" MYLAB_DOMAIN)
		check_dns
		finish
		exit 0
	fi

	step "Installing mylab $version"
	ask_domain
	check_dns
	ask_email
	with="with email from $mail_from"
	if [ "$email" = no ]; then
		with="without email"
		say ""
		warn_no_email
	fi
	say ""
	case "$dns" in
	none | wrong) default=n ;;
	*) default=y ;;
	esac
	if ! confirm "Install mylab $version in $dir for $domain, $with?" "$default"; then
		say "Nothing was installed."
		exit 0
	fi
	prepare
	finish
	exit 0
}

# The last line, so that a download that breaks off runs nothing.
main "$@"
