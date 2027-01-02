---
title: Install the master
description: Install the mylab master on a server of its own, behind Caddy, and create its first admin.
---

These pages are for whoever runs the master's host. This one installs the master on a server of its own, the next one [upgrades it](upgrade.md), and those of Operating mylab keep it running: [backups](backup.md), [keys](keys.md), [Ansible collections](ansible.md) and [troubleshooting](troubleshooting.md). The production deployment is [`deploy/`](https://github.com/analitika-tech/mylab/tree/main/deploy): the platform image, which runs the master, behind [Caddy](https://caddyserver.com), which gets a certificate for the master's domain and terminates TLS. The master never talks to Docker, and publishes no port: Caddy does.

One command [installs it](#install-with-the-script), or you do the same [by hand](#install-by-hand). The deployment's directory is `/opt/mylab` in the examples, and the master's settings are the `MYLAB_*` variables of [Configuration](configuration.md).

New to mylab? [First steps](../first-steps/before-you-start.md) installs it on a new server with screenshots, and goes on to a running app.

An AI agent can do it for you: the `install-master` skill of the [mylab skillset](https://github.com/analitika-tech/mylab-skillset) follows the steps by hand on your server over SSH, and records the installation in a repository of your own.

## Requirements

- **A Linux host**, amd64 or arm64, with Docker Engine and the Compose v2 plugin (`docker compose version`).
- **A domain name** whose DNS record points at the host, and the ports 80 and 443 open to the internet: Caddy gets the certificate from Let's Encrypt, and serves HTTP/3 on 443/udp. The managed servers must reach the domain too, since their workers connect to it.
- **An SMTP account**, if you have one, with which the master sends invites, sign-in links and alerts. It's optional, and you can add it later: [without email](#email), the first admin is the only user.
- **Access to the image,** `ghcr.io/analitika-tech/mylab/platform`, which GitHub's container registry serves without a login, and which `compose.yaml` takes by default. To take the same image from another registry, such as a mirror of your own, set `MYLAB_IMAGE`, and log in to that registry if it asks.


## Install with the script

Releases after 0.9.1 have an installer. On the server, run it on its own, as root or as a user with `sudo`:

```sh
curl -fsSL https://github.com/analitika-tech/mylab/releases/latest/download/install.sh | sh
```

That's the newest stable release. Each release's script installs that release, so for another one, take the script from its page, such as `https://github.com/analitika-tech/mylab/releases/download/v<version>/install.sh`. To read it first, download it with `-o install.sh` in place of `| sh`, then run `sh install.sh`.

**It checks the server, and changes nothing** until you've answered its questions. It lists everything that's missing at once, with what to do about it:

- Linux on amd64 or arm64, with `curl`, `openssl`, `tar`, `gzip` and `awk`.
- Root, or `sudo`, which may ask for your password. It uses `sudo` only for what needs it, and for `docker` if you may not run it yourself.
- Docker Engine, running on this server in its default mode, and Compose 2 or later. It doesn't install Docker, and refuses Docker's snap, rootless Docker, Docker Desktop and Podman, which can't run the deployment as it is.
- The ports 80 and 443, which nothing else may have, 443/udp included.
- No database of an earlier mylab whose directory is gone: it would need its old key.

**It asks,** and Enter takes the answer in brackets:

| Question | Default |
|---|---|
| The domain | none. It compares the domain's DNS with the server's own addresses, without asking any outside service, and warns when they differ. A server that knows only its private address, as many cloud servers do, can't tell: it shows you where the domain points |
| Set up email now? | no: [email](#email) is optional, and you can add it later. It then warns that the SMTP credentials are missing, and says what doesn't work |
| The mail server, its port and its encryption | none, 587, and `starttls`, or `tls` for port 465. An empty mail server goes back to no email |
| The username and the password | none. The password isn't shown while you type. A mail server without a login isn't supported |
| The sender's address | the username if it's an address, or else `mylab@<domain>` |
| Install now? | yes, or no when the DNS is wrong |

It needs a terminal for that: over SSH with a command, use `ssh -t`. For an install with nobody there, use the steps [by hand](#install-by-hand).

**It writes only to `/opt/mylab`,** which then belongs to the user who ran it:

- the release's files: `compose.yaml`, `Caddyfile`, `.env.example`, `compose.previous-kek.yaml` and the empty `smtp_password`. It downloads them from the same release, and compares their checksum;
- `.env`, with the release's version and your answers, never a secret;
- `secrets/mylab_kek`, a new key-encryption key (KEK), and with email `secrets/smtp_password`, both with mode 0600 for uid 10001, which the master runs as.

It prepares them in `/opt/mylab.installing`, pulls the images, and moves the directory to `/opt/mylab` in one step. Then it starts the master, waits until it's healthy, and tries `https://<domain>`. Last, it prints the link and the setup token for the first admin, and the command that shows the KEK.

**Keep a copy of the KEK somewhere else**, such as a password manager. It encrypts the keys that encrypt every secret in the database: without it, those secrets are lost, in the database and in every backup.

**What it never does:** replace a KEK or an `.env`, print the KEK or the SMTP password, or update or remove mylab: [`update.sh`](upgrade.md) updates it.

### Running it again

- **mylab is installed already,** by the script or by hand: it changes nothing, and prints the command that [updates it](upgrade.md).
- **A run broke off before `/opt/mylab` was there,** with Ctrl-C or an error: nothing is left, or a later run removes it. Start over.
- **A run broke off while mylab started:** run the same command again. It keeps the KEK and the settings, asks nothing, and goes on. To correct a setting, edit `/opt/mylab/.env` first.
- **`/opt/mylab` has only some of the files:** it changes nothing, and lists what's missing.

[The installer stops](troubleshooting.md#the-installer-stops) has its other messages, and [The domain doesn't open after installing](troubleshooting.md#the-domain-doesnt-open-after-installing) what to check when `https://<domain>` doesn't work.

## Install by hand

These steps do what the script does, and work for every release. They run in `/opt/mylab`, as a user who may run `docker`.

Paste each block below on its own: a command that may ask you something, such as `sudo` or the SMTP password, ends its block, so that it never takes the next lines as your answer.

**Get the release.** This finds the newest stable [release](https://github.com/analitika-tech/mylab/releases), copies the `deploy/` of its tag to the host, so that it matches the release's image, and makes `.env` from `.env.example`, with the release's version, which it prints:

```sh
version=$(curl -fsSo /dev/null -w '%{redirect_url}' https://github.com/analitika-tech/mylab/releases/latest) && version=${version##*/v}
git clone --depth 1 --branch "v$version" https://github.com/analitika-tech/mylab.git /tmp/mylab &&
  sudo mkdir -p /opt/mylab && sudo cp -R /tmp/mylab/deploy/. /opt/mylab/ && sudo chown -R "$USER" /opt/mylab &&
  cd /opt/mylab && sed "s/^MYLAB_VERSION=.*/MYLAB_VERSION=$version/" .env.example >.env && grep ^MYLAB_VERSION= .env
```

To install another release, replace the first line by `version=` and its version, without the `v`.

**Create the secret files** in `secrets/`: a key-encryption key (KEK), 32 random bytes in base64, and the SMTP password, if the master gets a mail server. Compose mounts them as they are on the host, and the master runs as uid 10001, so they belong to uid 10001, with mode 0600. The master refuses to start when the KEK's group or others can access it.

They must stay in the deployment's directory: Compose reads `secrets/` next to `compose.yaml`, and nowhere else, and a KEK made under `/tmp`, in the clone, is gone after the next boot. The first block starts with `cd /opt/mylab`, so that pasting it never makes them anywhere else:

```sh
cd /opt/mylab
mkdir -m 0700 secrets
(umask 077 && openssl rand -base64 32 >secrets/mylab_kek)
```

Skip the second block to install without [email](#email). It asks for the SMTP password, with `SMTP password:`, and doesn't show what you type: type it, then Enter. It's a block of its own, so that a paste never gives it the lines after it as the password. It works in any POSIX shell, such as bash, zsh or dash, keeps the password as you type it, spaces and backslashes included, and turns the echo back on even after Ctrl-C. The file holds the password and a newline, which the master strips:

```sh
(umask 077; trap 'stty echo; echo' EXIT; trap 'exit 130' INT; stty -echo; printf 'SMTP password: '; IFS= read -r password && printf '%s\n' "$password" >secrets/smtp_password)
```

The third gives the files to uid 10001, and checks them: `ls -l` shows each as `-rw-------`, owned by `10001 10001`.

```sh
sudo chown 10001:10001 secrets/* && ls -l secrets/
```

**Keep a copy of the KEK somewhere else**, such as a password manager. It encrypts the keys that encrypt every secret in the database: without it, those secrets are lost, in the database and in every backup. The file belongs to uid 10001 now, so reading it takes `sudo`:

```sh
sudo cat secrets/mylab_kek
```

**Fill in `.env`**, which has the release's version already. Compose and Caddy read it, never the master, and it never holds a secret:

```sh
${EDITOR:-nano} .env
```

| Variable | Meaning |
|---|---|
| `MYLAB_IMAGE` | where the image comes from: `ghcr.io/analitika-tech/mylab/platform` when it's unset, or another registry with the same images, such as a mirror of your own |
| `MYLAB_VERSION` | the image's tag: a release's version without the `v`, such as `0.9.1`, or a pre-release's, such as `1.0.0-rc.1`. Every image is a release's, which CI and the end-to-end suite passed. Never `latest`, which moves to each newest release: the version changes only when you change it |
| `MYLAB_DOMAIN` | the master's domain. Caddy gets its certificate, and the master's public URL is `https://MYLAB_DOMAIN` |
| `MYLAB_SMTP_HOST`, `MYLAB_SMTP_PORT`, `MYLAB_SMTP_USERNAME`, `MYLAB_SMTP_TLS`, `MYLAB_MAIL_FROM` | the mail server, and the sender of the emails. Leave them all out, as `.env.example` does, to install without [email](#email): the master refuses to start with only some of them. `MYLAB_SMTP_TLS` is `starttls`, or `tls` for implicit TLS, usually on port 465 |
| `MYLAB_SUBNET` | the compose network's subnet, `172.30.0.0/24`, which the master trusts to set `X-Forwarded-For`, as Caddy's. Change it if it overlaps one of the host's networks |
| `COMPOSE_FILE` | the compose files that `docker compose` reads when it's given no `-f`, such as `compose.yaml:compose.local.yaml`, an override of your own, which upgrades leave alone ([Running the master](running.md)) |

**Start it:**

```sh
docker compose up -d
```

Within a minute, `docker compose ps` shows the master as `healthy`, and its `/readyz` answers `{"status":"ok",…}`:

```sh
docker compose ps
curl -fsS "https://$(sed -n 's/^MYLAB_DOMAIN=//p' .env)/readyz"
```

**Create the admin.** Until an admin exists, setup is open, with a setup token that the master generates at startup and shows only in its log:

```sh
docker compose logs master | grep -o 'setup token mlb_[a-z2-7]*'
```

Open `https://<domain>/setup`, and create the admin with that token, an email address and a password. Or use the API: `POST /api/v1/setup/admin` with `setup_token`, `email`, `display_name` and `password`. Setup then closes for good. A restart before that generates a new token.

To choose the token yourself instead, give the master a file: an `mlb_` token, which is `mlb_` and 32 random bytes in lower-case base32 without padding. With `COMPOSE_FILE=compose.yaml:compose.setup-token.yaml` in `.env`, write the token, and the override that gives it to the master:

```sh
(umask 077 && printf 'mlb_%s\n' "$(head -c 32 /dev/urandom | base32 | tr -d = | tr A-Z a-z)" >secrets/setup_token)
cat >compose.setup-token.yaml <<'EOF'
services:
  master:
    environment:
      MYLAB_SETUP_TOKEN_FILE: /run/secrets/setup_token
    secrets: [setup_token]
secrets:
  setup_token:
    file: ./secrets/setup_token
EOF
```

Give the token to uid 10001, and start the master again. Setup asks for the token, which `sudo cat secrets/setup_token` shows:

```sh
sudo chown 10001:10001 secrets/setup_token
```

```sh
docker compose up -d
```

Once the admin exists, remove the file and the override: setup is closed, and the master no longer needs it.

## Email

Email is optional. Without the SMTP settings, mylab works, except for what needs email:

- **Inviting users:** the first admin stays the only user.
- **Sign-in links:** users without a password can't sign in, except through [single sign-on](../admin/single-sign-on.md).
- **Alerts by email:** alerts still show in the web UI, and go to [webhooks](../monitoring/alerts.md).
- **Emails about your account,** such as an expiring token or a locked MFA sign-in.

The master says so in its log when it starts, the web UI says it where one of them would be, and the API and `labctl` refuse it with `email_not_configured`. Nothing is kept to be sent later.

**To set it up later,** write the SMTP password's file, in `/opt/mylab`:

```sh
(umask 077; trap 'stty echo; echo' EXIT; trap 'exit 130' INT; stty -echo; printf 'SMTP password: '; IFS= read -r password && printf '%s\n' "$password" | sudo tee secrets/smtp_password >/dev/null)
```

```sh
sudo chown 10001:10001 secrets/smtp_password && sudo chmod 0600 secrets/smtp_password
```

Then set `MYLAB_SMTP_HOST`, `MYLAB_SMTP_USERNAME`, `MYLAB_MAIL_FROM` and, if they differ from `.env.example`'s, `MYLAB_SMTP_PORT` and `MYLAB_SMTP_TLS` in `.env`, and start the master again:

```sh
docker compose up -d
```

When Compose says `bind source path does not exist` about `secrets/smtp_password`, the password's file is missing. When the master doesn't start, `docker compose logs master` names the setting that's missing or wrong.

**To turn it off again,** take all of them out of `.env`, and start the master again. Think of your users first: whoever has no password signs in with links by email, so they can't sign in any more, except through single sign-on. Emails that wait to be sent are deleted, each with a `mail.failed` in the audit log, and alert rules by email pause until email is back. Compose then mounts the empty file `smtp_password` beside `compose.yaml` in place of the password's: if yours is missing, as in an installation from before email was optional, `touch smtp_password` makes it.
