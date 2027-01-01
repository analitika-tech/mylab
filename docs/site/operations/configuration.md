---
title: Configuration
description: Every MYLAB_* environment variable of the master, its default, and what it does.
---

The master reads its settings from environment variables that start with
`MYLAB_`. In the production deployment, set them in the master's
`environment`, in an override such as `compose.local.yaml` listed in
`COMPOSE_FILE`, rather than in `compose.yaml`, which upgrades replace
([Running the master](running.md#health-logs-and-settings)).

## Rules

- **From a file:** every variable `X` has the variant `X_FILE`, which reads
  the value from a file: the way to pass a secret, such as with Docker's
  secrets. Setting both is an error. Line breaks at the end of the file are
  dropped, and an empty file is an error.
- **Empty is unset:** a variable set to the empty string counts as unset.
- **Durations** are written as `90s`, `15m` or `168h`, and are more than
  zero.
- **Mistakes:** the master lists every problem at once, each with its
  variables, and exits with 2. It quotes invalid values, except those of
  variables that hold secrets.

## The master

| Variable | Default | What it does |
|---|---|---|
| `MYLAB_ENV` | `production` | `development` allows plain HTTP and SMTP without TLS, and logs emails. Never use it in production |
| `MYLAB_LISTEN_ADDR` | `:8080` | the address that the master listens on |
| `MYLAB_PUBLIC_URL` | required | the URL that people reach the master at, which emails and these docs use |
| `MYLAB_FRONTEND_URL` | the public URL | where the links of emails point: the web UI, which the master serves. [Single sign-on](../admin/single-sign-on.md)'s providers send browsers back there |
| `MYLAB_WORKER_URL` | the public URL | the URL that workers connect to, which `worker-install` gives them |
| `MYLAB_TLS_CERT_FILE`, `MYLAB_TLS_KEY_FILE` | — | a certificate and its key, for the master to terminate TLS itself, with TLS 1.2 and later |
| `MYLAB_TLS_BEHIND_PROXY` | `false` | `true` when a reverse proxy, such as the deployment's Caddy, terminates TLS. In production, the master refuses to start without either this or the TLS files, and its URLs must be `https://` |
| `MYLAB_TRUSTED_PROXIES` | — | comma-separated CIDRs, or IP addresses, of the proxies that may set `X-Forwarded-For` and `X-Request-ID` |
| `MYLAB_ALLOWED_ORIGINS` | — | comma-separated browser origins allowed on the master's live streams besides its own, such as `https://ops.example.com` |
| `MYLAB_DATA_DIR` | `/var/lib/mylab` | holds the database, `mylab.db`. It must exist, with no access for its group and others |
| `MYLAB_LOG_LEVEL`, `MYLAB_LOG_FORMAT` | `info`, `json` | the master's log |
| `MYLAB_SOURCE_URL` | the release's | where the master's users get its source, which every page's footer and `/version` link, as mylab's licence asks ([Licences](../reference/licences.md#the-source-of-your-master)). Set it, to an `http` or `https` URL, when you run a master that you changed |

## Keys and setup

| Variable | Default | What it does |
|---|---|---|
| `MYLAB_KEK_FILE`, or `MYLAB_KEK` | required | the key-encryption key: 32 random bytes in base64. It encrypts the keys that encrypt every secret in the database ([Keys and access](keys.md)) |
| `MYLAB_KEK_PREVIOUS_FILES` | — | comma-separated files of earlier KEKs, while a [rotation](keys.md#rotating-the-kek) re-wraps the keys |
| `MYLAB_SETUP_TOKEN_FILE`, or `MYLAB_SETUP_TOKEN` | generated | the token that creates the first admin. Without it, the master generates one at startup, and logs it ([Install the master](install.md)) |

## Email

Email is optional: with none of these set, the master runs [without it](install.md#email). With only some of them, such as a sender without a mail server, it refuses to start.

| Variable | Default | What it does |
|---|---|---|
| `MYLAB_SMTP_HOST` | required for email | the mail server: a host name or an IP address, without a scheme or a port |
| `MYLAB_SMTP_PORT` | 587, 465 or 25, by the TLS mode | its port |
| `MYLAB_SMTP_TLS` | `starttls` | `starttls`, or `tls` for implicit TLS. `none` only in development |
| `MYLAB_SMTP_USERNAME`, `MYLAB_SMTP_PASSWORD` | — | the credentials, both or neither. Without them, the master doesn't authenticate |
| `MYLAB_MAIL_FROM` | required for email | the sender, with or without a name, such as `mylab <noreply@example.com>` |

## Sessions

| Variable | Default | What it does |
|---|---|---|
| `MYLAB_SESSION_IDLE_TIMEOUT` | `168h` | a session ends when it wasn't used for this long |
| `MYLAB_SESSION_MAX_AGE` | `720h` | a session ends this long after the sign-in, however active it is |
| `MYLAB_MFA_REQUIRED` | `false` | require every user to have [MFA](../account/mfa.md) on: until they do, they may only set it up, read their account and sign out. Sessions of [single sign-on](../admin/single-sign-on.md#mfa-is-the-providers) don't need it: the provider must ask for MFA itself |

## Playbook runs

| Variable | Default | What it does |
|---|---|---|
| `MYLAB_RUNS_DIR` | `/var/lib/mylab-runs` | the runs' workspaces: an absolute path of at most 39 bytes, owned by the master's user, with mode 0711, and preferably a tmpfs, as the deployment's is |
| `MYLAB_RUNNER_UIDS` | `20001-20004` | the users that runs execute as, one run each at a time, so their number caps the runs at once, of every project together: a project may hold several, one of each playbook (RUN-09), and the others wait, queued: each user that a run frees goes to the next project in turn whose runs wait, and to its run that asked first, so that no project's runs, such as many jobs, hold up another's for long. A range, or a comma-separated list of uids and ranges, of at most 64. Each needs an entry in the image's passwd, which has those of the default |
| `MYLAB_RUN_MAX_DURATION` | `2h` | the longest that a run may take, and the timeout of a run that sets none. At least `1m` |

## Deployments

| Variable | Default | What it does |
|---|---|---|
| `MYLAB_DEPLOY_DEFAULT_TIMEOUT` | `5m` | the timeout of a deployment that sets none, with `--timeout` or `timeout_seconds`: a deploy of a stack or a resource, a refresh, or a restart. Whole seconds, from `1m` to `1h`. A stack's deployment also fails before it, once one of its services' tasks failed 3 times in a row |

## Retention and limits

| Variable | Default | What it does |
|---|---|---|
| `MYLAB_RUN_RETENTION` | `2160h`, 90 days | how long playbook runs, deployments, container sessions and the records of commands on servers are kept |
| `MYLAB_AUDIT_RETENTION` | `8760h`, 365 days | how long audit events are kept |
| `MYLAB_CONTAINER_SESSION_IDLE_TIMEOUT` | `15m` | a container session ends when its client sent no input for this long |
| `MYLAB_CONTAINER_SESSION_MAX_DURATION` | `4h` | a container session ends this long after it started |
| `MYLAB_SERVER_EXEC_TIMEOUT` | `5m` | how long a command on servers may run on each, unless it sets its own timeout: from `1s` to `1h` ([Run commands on servers](../guides/server-commands.md)) |
| `MYLAB_LOG_DOWNLOAD_MAX_BYTES` | `268435456`, 256 MiB | the most that a download of a service's or a pod's logs sends |

## Alerts

| Variable | Default | What it does |
|---|---|---|
| `MYLAB_ALERTS_INTERVAL` | `30s` | how often the master evaluates every project's attention items for the [alerts](../monitoring/alerts.md). At least `1s` |
| `MYLAB_ALERTS_RETENTION` | `MYLAB_AUDIT_RETENTION` | how long an alert is kept, with its history, once it resolved |
| `MYLAB_ALERTS_DURATION_SCALE` | `1` | for tests: a factor of more than 0 and at most 1 that multiplies the rules' durations, and the minute that a user's [alert emails](../monitoring/alerts.md#notifications) wait, so that a test needn't wait them out. The end-to-end suite and the dev lab set `0.1`, so that `service_down` fires after 18 seconds, and the emails wait 6. Leave it unset in production |

## What the image carries

| Variable | Default | What it does |
|---|---|---|
| `MYLAB_WORKER_BINARIES_DIR` | `/usr/share/mylab/worker` | the worker binaries that the master serves, which its image carries |
| `MYLAB_WORKER_IMAGE` | `ghcr.io/analitika-tech/mylab/worker` | the repository of the worker's image, without a tag, which `labctl cluster connect` runs in a connected Kubernetes cluster, tagged with the master's worker version: a mirror of the release's, for a cluster that can't reach it ([Connect an existing cluster](../guides/connect-a-cluster.md)) |
| `MYLAB_CLI_BINARIES_DIR` | `/usr/share/mylab/cli` | the `labctl` binaries that the master serves, which its image carries |
| `MYLAB_DOCS_DIR` | `/usr/share/mylab/docs` | the docs of the earlier releases that the master serves beside its own, which its image carries: [Versions of these docs](../index.md#versions-of-these-docs) |

What's installed for playbook runs, collections and Python packages, is in
`/var/lib/mylab-ansible`, a volume of its own, which no variable moves
([Ansible collections and Python packages](ansible.md)).
