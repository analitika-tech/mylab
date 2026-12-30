#!/bin/sh
# make lab-secrets: creates the dev lab's secrets in dev/.secrets/, each only
# if it's missing, all with mode 0600:
#
#   kek                           the master's key-encryption key
#   setup-token                   the admin bootstrap token, an mlb_ token
#   lab_ed25519, lab_ed25519.pub  the SSH key the VMs accept for root
#   registry-password, htpasswd   the lab registry's password for user lab,
#                                 and its bcrypt hash, which the registry reads
#   dex-password                  the password of each of Dex's users
#   dex-client-secret             mylab's client secret at Dex
#   dex.key, dex.crt              Dex's self-signed certificate, which the
#                                 master trusts
#   dex.yaml                      dev/dex/config.yaml with these, for Dex
#
# To replace a secret, delete it and run this again. A new registry-password
# comes with a new htpasswd, and new Dex secrets with a new dex.yaml. htpasswd
# runs in a container, because Linux distributions don't install it by default.
set -eu

# Updated by hand (CONTRIBUTING.md). It's only used to hash the password.
HTTPD_IMAGE=httpd:2.4.71-alpine@sha256:32bd0639bcc4917ef1fd9363a1d9dd2dd9c498565118b062a10d51e43a5c3a24

umask 077
cd "$(dirname "$0")/.."
# This tree's, even when .secrets is a link to another's.
dex_template="$(pwd)/dex/config.yaml"
mkdir -p .secrets
chmod 0700 .secrets
cd .secrets

# created NAME: renames NAME.tmp to NAME. Each secret is written to a
# temporary file first, so an interrupted run leaves no half-written secret
# that the next run would keep.
created() {
	mv "$1.tmp" "$1"
	echo "lab-secrets: created dev/.secrets/$1"
}

if [ ! -s kek ]; then
	openssl rand -base64 32 > kek.tmp
	created kek
fi

# A token is 32 random bytes in lowercase base32 without padding (DESIGN
# §6.1). That's 51 characters of 5 random bits each, then one with the last
# random bit followed by 4 zero bits, so it's a or q.
if [ ! -s setup-token ]; then
	od -An -tu1 -N52 /dev/urandom | awk '
		BEGIN { alphabet = "abcdefghijklmnopqrstuvwxyz234567"; printf "mlb_" }
		{
			for (i = 1; i <= NF; i++) {
				if (++n < 52) printf "%s", substr(alphabet, $i % 32 + 1, 1)
				else print ($i % 2 ? "q" : "a")
			}
		}' > setup-token.tmp
	grep -Eqx 'mlb_[a-z2-7]{51}[aq]' setup-token.tmp || {
		echo >&2 'lab-secrets: generated a malformed setup token'
		exit 1
	}
	created setup-token
fi

if [ ! -s lab_ed25519 ]; then
	rm -f lab_ed25519.tmp lab_ed25519.tmp.pub lab_ed25519.pub
	ssh-keygen -q -t ed25519 -N '' -C mylab-lab -f lab_ed25519.tmp
	rm lab_ed25519.tmp.pub
	created lab_ed25519
fi
if [ ! -s lab_ed25519.pub ]; then
	ssh-keygen -y -f lab_ed25519 > lab_ed25519.pub.tmp
	created lab_ed25519.pub
fi

if [ ! -s registry-password ]; then
	openssl rand -hex 24 > registry-password.tmp
	rm -f htpasswd
	created registry-password
fi
if [ ! -s htpasswd ]; then
	docker run --rm -i "$HTTPD_IMAGE" htpasswd -niB lab < registry-password > htpasswd.out
	sed '/^$/d' htpasswd.out > htpasswd.tmp
	rm htpasswd.out
	grep -Eqx 'lab:\$2y\$.+' htpasswd.tmp || {
		echo >&2 'lab-secrets: htpasswd printed something unexpected'
		exit 1
	}
	created htpasswd
fi

# Dex, the OpenID Connect provider (LATER-06). Its host, dex.localhost, is a
# loopback address in browsers, and Dex's alias in the lab's network.
if [ ! -s dex-password ]; then
	openssl rand -hex 12 > dex-password.tmp
	rm -f dex.yaml
	created dex-password
fi
if [ ! -s dex-client-secret ]; then
	openssl rand -hex 24 > dex-client-secret.tmp
	rm -f dex.yaml
	created dex-client-secret
fi
if [ ! -s dex.key ] || [ ! -s dex.crt ] || ! openssl x509 -checkend 604800 -noout -in dex.crt >/dev/null; then
	cat > dex.cnf <<-'EOF'
		[req]
		distinguished_name = dn
		x509_extensions = leaf
		prompt = no
		[dn]
		CN = dex.localhost
		[leaf]
		basicConstraints = critical,CA:FALSE
		keyUsage = critical,digitalSignature,keyEncipherment
		extendedKeyUsage = serverAuth
		subjectAltName = DNS:dex.localhost
	EOF
	openssl req -x509 -new -nodes -newkey rsa:2048 -sha256 -days 398 -config dex.cnf \
		-keyout dex.key.tmp -out dex.crt.tmp 2>/dev/null
	rm dex.cnf
	created dex.key
	created dex.crt
fi
if [ ! -s dex.yaml ] || [ "$dex_template" -nt dex.yaml ]; then
	# Dex takes a bcrypt cost of 10 or more.
	hash="$(docker run --rm -i "$HTTPD_IMAGE" htpasswd -niB -C 10 lab < dex-password | sed -n 's/^lab://p' | tr -d '\r')"
	case "$hash" in
	'$2y$10$'*) ;;
	*)
		echo >&2 'lab-secrets: htpasswd printed something unexpected'
		exit 1
		;;
	esac
	sed -e "s|@HOST@|dex.localhost|" -e "s|@MYLAB_URL@|http://localhost:8080|" \
		-e "s|@CLIENT_SECRET@|$(cat dex-client-secret)|" -e "s|@PASSWORD_HASH@|$hash|" "$dex_template" > dex.yaml.tmp
	created dex.yaml
fi

# Files made by hand or by an older version of this script may be looser.
chmod 0600 kek setup-token lab_ed25519 lab_ed25519.pub registry-password htpasswd \
	dex-password dex-client-secret dex.key dex.crt dex.yaml
