#!/usr/bin/env bash
# Lays out a deployment's directory from deploy/, as docs/site/operations/install.md does:
# compose.yaml, Caddyfile and the empty smtp_password, .env from
# .env.example, and secrets/ with a new key-encryption key and, when a
# MYLAB_SMTP_HOST is given, the SMTP password, owned by uid 10001 with mode
# 0600. The smoke test (deploy/smoke/run.sh) and the end-to-end suite
# (test/e2e/env.sh) start their deployments from it.
#
# Usage:
#
#   deploy/layout.sh create DIR IMAGE [NAME=VALUE...] [<smtp-password]
#   deploy/layout.sh remove DIR IMAGE
#
# create makes DIR, which mustn't exist. Each NAME=VALUE replaces the line of
# .env that sets NAME, commented out or not, or is added to its end. The SMTP
# password is stdin's first line, which is read only with a MYLAB_SMTP_HOST:
# without one, the deployment has no email. The secrets are chowned by IMAGE's root,
# since the host's user may not be uid 10001, and remove deletes DIR the same
# way.
#
# It needs Docker and openssl.
set -euo pipefail

deploy="$(cd "$(dirname "$0")" && pwd)"

usage() {
	echo >&2 "usage: $0 create DIR IMAGE [NAME=VALUE...] [<smtp-password]"
	echo >&2 "       $0 remove DIR IMAGE"
	exit 2
}
[[ $# -ge 3 ]] || usage
action="$1" dir="$2" image="$3"
shift 3

# as_root ARGS...: runs a command of the image as root, with DIR's secrets
# at /secrets.
as_root() {
	docker run --rm --user 0 --network none --entrypoint "$1" -v "$dir/secrets:/secrets" "$image" "${@:2}"
}

case "$action" in
create)
	if [[ -e "$dir" ]]; then
		echo >&2 "layout: $dir exists"
		exit 1
	fi
	mkdir -p "$dir/secrets"
	cp "$deploy/compose.yaml" "$deploy/Caddyfile" "$deploy/smtp_password" "$dir/"
	cp "$deploy/.env.example" "$dir/.env"
	email=
	for setting in "$@"; do
		[[ "$setting" != MYLAB_SMTP_HOST=?* ]] || email=1
		name="${setting%%=*}"
		if [[ "$name" == "$setting" || ! "$name" =~ ^[A-Z_][A-Z0-9_]*$ ]]; then
			echo >&2 "layout: $setting isn't NAME=VALUE"
			exit 2
		fi
		# The other lines, then this one where NAME's was, or at the end.
		awk -v name="$name" -v line="$setting" '
			$0 ~ "^#?" name "=" { if (!done) print line; done = 1; next }
			{ print }
			END { if (!done) print line }' "$dir/.env" >"$dir/.env.new"
		mv "$dir/.env.new" "$dir/.env"
	done
	(
		umask 077
		openssl rand -base64 32 >"$dir/secrets/mylab_kek"
		[[ -n "$email" ]] || exit 0
		IFS= read -r password || [[ -n "$password" ]] || {
			echo >&2 "layout: no SMTP password on stdin"
			exit 1
		}
		printf '%s\n' "$password" >"$dir/secrets/smtp_password"
	)
	as_root chown 10001:10001 /secrets/mylab_kek ${email:+/secrets/smtp_password}
	;;
remove)
	[[ $# -eq 0 ]] || usage
	if [[ -d "$dir/secrets" ]]; then
		as_root rm -f /secrets/mylab_kek /secrets/smtp_password
	fi
	rm -rf "$dir"
	;;
*)
	usage
	;;
esac
