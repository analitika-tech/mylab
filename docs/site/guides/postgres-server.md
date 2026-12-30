---
title: Run a PostgreSQL server
description: Make a project's database server a PostgreSQL server of its own with the built-in playbook postgres-server, its typed parameters, how a client connects, the backups and a restore.
---

`postgres-server` is a built-in playbook: it comes with mylab, and every
project can run it. It makes the project's
[database server](../provisioning/servers.md#database-servers) a PostgreSQL
server of its own, outside any cluster:

- **PostgreSQL** from PGDG's apt repository, whose key it checks by its
  fingerprint, listening on 127.0.0.1 alone, tuned for the server's memory,
  with data checksums and pgAudit.
- **PgBouncer** as the only way in, on one address, with TLS required, from
  a CA that it makes on the server, and one line of its hba per database and
  client.
- **One owner role per database,** whose password is a secret variable,
  set only when it differs.
- **ufw**, which lets in SSH from the address that mylab signs in from,
  always, on the port that it signs in on, and PgBouncer's port from the
  clients alone, and drops the rest, once a rule lets SSH in.
- **pgBackRest**, encrypted, to an S3 bucket or a directory, with a first
  full backup, then a full backup weekly and a differential one daily.

Running it again changes nothing. Its dry run works to the end, on a new
server too. Its output ends with what a client needs: PgBouncer's address,
the CA's certificate, and the versions.

## Before you start

- **Permissions:** `playbook_runs.execute` in the project, and
  `playbook_runs.read` to follow the run; `variables.create` for its
  secrets. The `maintainer` and `owner` roles have them all; `operator` may
  run it.
- **A database server:** a server whose cluster role is `database`, on
  Debian or Ubuntu, without Docker or another container runtime, whose
  published ports would bypass the firewall. Its SSH user is root, or may use `sudo` without a password.
  Install its worker first, with [`worker-install`](worker-install.md): the
  master then knows that it has no Docker. A project can have its cluster
  beside it, or be a **Database** project, of database servers alone
  ([Projects](../administration/projects.md)).
- **The secrets, as secret variables** of the project or of the platform:
  each database's owner's password, printable ASCII without spaces, such as
  `openssl rand -hex 32`; the backups' encryption key, 20 characters at
  least; and the S3 key, if it's used. Each is one line, as it goes into a
  file of settings. The parameters name the variables, never their values,
  and the master checks their values before the run, without saying them.

## The parameters

The master checks every parameter before the run starts, and refuses the
run with a 422 that names the field, such as
`body.extra_vars.databases[1].name`. A secret goes in a secret variable:
a parameter of the type secret names it, as `DB_PASSWORD`, or as
`{{ mylab_vars.DB_PASSWORD }}`, and the run resolves it, and masks it in
its output. No other parameter may hold `{{`, `{%` or `{#`.

| Parameter | What it is |
|---|---|
| `databases` | required, may be empty: each database, `{name, password, max_db_connections}`. `name` is the database's and its owner's, a lowercase letter, then lowercase letters, digits and `_`; `password`, a secret variable; `max_db_connections`, 10 by default, PgBouncer's connections to it. Together, `pg_max_connections` - 10 at most |
| `clients` | required, may be empty: `{name, address}`, the only addresses that reach PgBouncer, IPv4 or IPv4/prefix |
| `backup` | required: `repo`, `s3`, `posix` or `none`; `cipher_pass`, a secret variable, with `s3` and `posix`; `s3`, `{endpoint, region, bucket, uri_style, key, key_secret}`, the last two secret variables; `path`, posix's directory, `/var/lib/pgbackrest` by default, which on the server itself is no backup; `retention_days`, 30; `full_calendar` and `diff_calendar`, systemd's `OnCalendar` |
| `listen_interface` | optional: the interface on whose IPv4 address PgBouncer listens, such as a private network's, so that the clients reach it there alone; the default route's by default |
| `ssh_from` | where else SSH is allowed from: IPv4, IPv4/prefix, or `any`. Each run lets SSH in from the address of its own connection, which the next run replaces: when the master's address may change, such as behind a NAT with several addresses, list them all here, or the server locks the master out once it signs in from another |
| `tls_names` | DNS names for PgBouncer's certificate, besides the listening address, the first its CN |
| `pgbouncer_port` | 6432 |
| `pg_major` | PostgreSQL's major version, 17 or newer, 17 by default |
| `pg_max_connections` | 100 |
| `pg_settings` | PostgreSQL's settings, `{name: value}`, over the tuning for the server's memory. Those that the playbook sets itself, such as `listen_addresses`, are refused |
| `upgrade` | `true` installs PGDG's new minor versions, and restarts PostgreSQL and PgBouncer |

`labctl builtin-playbook get postgres-server` lists them all, with their
types and defaults. Keep the project's parameters in a file, in git, such as
`postgres-server.yaml`:

```yaml
databases:
  - name: app
    password: APP_DB_PASSWORD
    max_db_connections: 20
clients:
  - name: web
    address: 192.0.2.10
  - name: office
    address: 198.51.100.0/24
tls_names:
  - db.example.com
backup:
  repo: s3
  cipher_pass: PGBACKREST_CIPHER_PASS
  s3:
    endpoint: s3.example.com
    region: eu-west-1
    bucket: pgbackrest
    uri_style: path
    key: PGBACKREST_S3_KEY
    key_secret: PGBACKREST_S3_KEY_SECRET
```

## Run it

#### [Web UI](#tab/ui)

1. Open the project's **Playbooks**, then **Built-in playbooks**, then
   **PostgreSQL server**, and select **Run playbook**.
2. Check the database server under **Servers**.
3. Fill in the parameters. **Add database** and **Add client** add a row
   each, and **Remove** takes one out. A secret is chosen from the project's
   secret variables and the platform's, by name. The backup's fields show
   for the repository that you choose.
4. Start with **Dry run**, then run it again with **Apply**.

#### [labctl](#tab/cli)

```sh
labctl run postgres-server --builtin --server pg-1 --extra-vars-file postgres-server.yaml --check --follow
labctl run postgres-server --builtin --server pg-1 --extra-vars-file postgres-server.yaml --follow
```

---

A run targets one server, the database server: a run on more than one is
refused with `one_server_required`, on a server of another role with
`database_server_required`, and on one whose worker has Docker with
`server_has_docker`.

## How a client connects

The run's output ends with PgBouncer's address and its CA's certificate,
which the client keeps, such as in `pgbouncer-ca.crt`. The certificate names
`tls_names` and the listening address. A client connects as a database's
owner, from one of `clients`, over TLS, verifying the certificate:

```sh
psql "host=db.example.com port=6432 dbname=app user=app sslmode=verify-full sslrootcert=pgbouncer-ca.crt"
```

A connection without TLS is refused, and one from an address that isn't a
client's never reaches the port. Pooling is by session.

## Backups and a restore

With `s3` or `posix`, pgBackRest archives the WAL every 60 seconds at most,
and takes a full backup weekly and a differential one daily, by the timers
`pgbackrest-full.timer` and `pgbackrest-diff.timer`. The first run takes a
first full backup. On the server, as root:

```sh
runuser -u postgres -- pgbackrest --stanza=main info
```

To restore the whole cluster, stop PostgreSQL, restore, and start it again,
with `--type=time --target="2026-12-20 10:00:00+00"` for a point in time:

```sh
systemctl stop postgresql@17-main
runuser -u postgres -- pgbackrest --stanza=main --delta restore
systemctl start postgresql@17-main
```

Keep `cipher_pass` as it is once a backup exists: the backups before a new
one can't be read.

## When it goes wrong

| What the run says | What to do |
|---|---|
| `validation_failed`, with each field that's wrong | fix the field that it names, such as `body.extra_vars.databases[1].name` |
| `unknown_parameter` | leave out the field that it names: the parameters are those above, and nothing else |
| `secret_reference_invalid` | create the secret variable that it names, or make it secret: a plain variable's value would be in the output |
| `names CIPHER, whose value is shorter than 20 characters` | give the encryption key's variable a longer value, before any backup exists |
| `whose value isn't one line, without a control character`, or `isn't printable ASCII without spaces` | give the variable a value of one line, or a password without spaces, such as from `openssl rand -hex 32` |
| `one_server_required`, `database_server_required` | run it on the database server alone, `--server pg-1` |
| `server_has_docker`, or `has Docker, or another container runtime` | use a server without Docker: a database server of its own runs none |
| `ufw has no rule that lets SSH in on port …` | the run didn't turn ufw on, which would have locked mylab out: check that SSH listens on the server's port, and run it again |
| `pgBackRest's stanza main: …` | the repository can't be read: its bucket, its key, or `cipher_pass` changed |

## Related

- [Servers](../provisioning/servers.md#database-servers): the database
  server's role.
- [Run a playbook](playbooks.md): runs, their output, and the variables.
