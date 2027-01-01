---
title: Run commands on servers
description: Run a shell command on one, several or all of a project's servers, as root or not, with secrets by reference and a time limit, and see what's recorded.
---

A command on servers reads or fixes a server's state without a playbook:
a unit's status, `journalctl`, `df`, `docker compose up -d` on a [bare-metal
project's](docker-host.md) server, or a tool on the host such as `etcdctl`. The master connects to each server over
SSH, as it does for playbook runs, with the server's SSH user and key, and
accepts only its pinned host key. Each server's output streams back as it
comes. The command is recorded, and its start and end are in the audit log,
but the output isn't kept anywhere.

A command uses no playbook, runner or run slot: it runs even while a run of
the project hangs.

## Before you start

- **Permission:** `servers.exec` in the project. It's root-equivalent: a
  denial is in the audit log. The `owner` and `maintainer` roles have it,
  and an admin acts as an owner. `operator` and `viewer` don't.
- **The project's setting,** `server_exec`, allows it: `on` by default
  ([below](#the-projects-setting)).
- **Root:** the server's SSH user is root, or may use `sudo` without a
  password, as for the built-in playbooks. Without either, only `--no-root`
  runs.

## Run a command

#### [Web UI](#tab/ui)

1. In the project, open **Server commands**, under Servers in the side
   navigation, or **Run a command** on a server's row in **Servers**, which
   checks that server.
2. Check the **Servers** to run on, or **All servers**, which also takes a
   server added after the page loaded.
3. Type the **Command**. Under it, **Variables** lists the names that
   `${NAME}` may use ([below](#secrets)), never a secret's value.
4. Leave **Run as root** checked, or uncheck it to run as the SSH user
   ([below](#as-root-or-not)). Set a **Time limit** in seconds, or leave it
   empty for the master's default ([below](#time-limit)).
5. Select **Run**. A command as root on more than one server asks first, in a
   dialog that names the servers and shows the command: **Run as root** runs
   it, and **Cancel** or Escape doesn't.

**Output** shows each line as it comes, after its server's name, in that
server's color, with `err` before a line of stderr. **Show** picks one
server's lines. Above them, each server's result: its exit code, or why it has
none, with the error's message. When it ends, the page says how.

The output is on this page only: it isn't kept. **Stop** ends the command on
each server where it still runs, and leaving the page while it runs asks first,
then does the same. Either way, each of those servers' result says
**Cancelled** a few seconds later.

#### [labctl](#tab/cli)

On one server, on two, or on all of them:

```sh
labctl server exec vm-1 -- df -h /
labctl server exec vm-1 vm-2 -- systemctl status docker
labctl server exec --all -- 'journalctl -u mylab-worker -n 20 --no-pager'
```

Each line comes after its server's name, then each server's result:

```text
vm-1 | Filesystem      Size  Used Avail Use% Mounted on
vm-1 | /dev/sda1        40G   12G   26G  32% /
vm-2 | Filesystem      Size  Used Avail Use% Mounted on
vm-2 | /dev/sda1        40G   39G  1.0G  98% /
SERVER  EXIT  ERROR  MESSAGE
vm-1    0     -      -
vm-2    0     -      -
```

`labctl` exits with 0 when every server's command exited with 0, and 1
otherwise. With `-o json`, it prints the command's record at the end, with
each server's result, and the output on stderr:

```sh
labctl server exec --all -o json -- df -h / | jq '.servers[] | {name, exit_code, error}'
```

---

- **Servers** are named by their names or IDs, or `--all` takes every server
  of the project. 10 run at once, and the others wait for their turn.
- **The command** goes to `sh` on the server, on its standard input, never as
  an argument. One argument after `--` is a shell line, as it is; several are
  quoted and joined, so `-- sh -c 'exit 3'` runs `sh -c 'exit 3'`.
- **A server's result** is its exit code, or one of: `unreachable`, when the
  master couldn't connect or sign in within 15 seconds, with the SSH error;
  `timeout`; `cancelled`, when the command was stopped; `sudo_failed`; and
  `failed`, when the session couldn't open or ended without an exit code. A
  server that doesn't answer holds the others up no longer than that.
- **Stop it** with Ctrl-C, or the page's **Stop**: the master closes every
  server's session, and their results are `cancelled`. A command lasts only as
  long as its stream: leaving the page or closing the connection stops it too.

## As root, or not

A command runs as root: through `sudo -n` when the server's SSH user isn't
root, which the master checks first with `sudo -n true`. A server whose `sudo`
asks for a password is `sudo_failed`, with `sudo`'s message, and the command
doesn't run there.

`--no-root` runs it as the SSH user, or as `nobody` when the SSH user is root,
through `runuser`:

```sh
labctl server exec vm-1 --no-root -- id -u
```

## Secrets

`${NAME}` references a variable of the project or the platform, secret or not.
The master exports each one that a command references at the top of the
script that the server's shell reads, so its value never shows in the
server's `ps`, and the shell takes it as data: a value with quotes or `$(…)`
can't change the command. The output masks a secret's value as
`[masked:NAME]`, as a run's output does, and in base64 too: inside an
`Authorization: Basic` header, and printed alone by
`printf %s "${TOKEN}" | base64`, whose lines `base64` breaks every 76
characters past 57 bytes. It doesn't mask a value inside a longer input that
`base64` breaks into lines, such as `base64 config.env`, when a line break
falls inside the value ([Masking](../getting-started/concepts.md#masking)).
The record and the audit log keep the command as written, with `${NAME}`,
never the value.

```sh
labctl server exec vm-1 -- sh -c 'curl -fsS -H "Authorization: Bearer ${API_TOKEN}" https://api.example.com/health'
```

- **The server's shell expands it,** by the shell's rules: `"${TOKEN}"` and
  `sh -c '... ${TOKEN} ...'` work; `'${TOKEN}'` in single quotes, at the top
  level, stays as it is.
- **Quote it for your own shell,** which would expand it first.
- **Only `${NAME}` in upper case** is a variable, and the shell's other forms of
  it, such as `${NAME:-default}`. `$NAME`, `$1` and a reserved name such as
  `${HOME}` are the server shell's own, and `$${NAME}` sends `${NAME}` as it
  is.
- **A variable that neither the project nor the platform has** refuses the
  command, with `variables_missing`, unless it has a default, such as
  `${NAME:-x}`.
- **A platform variable for platform playbooks only** doesn't resolve in a
  command, nor in a custom check, as if it didn't exist: `variables_missing`,
  or nothing exported with a default. The server is the project's, and a
  command could write the value anywhere, so only the platform playbooks that
  name it get it
  ([A credential for platform playbooks only](../admin/playbooks.md#a-credential-for-platform-playbooks-only)).

## Time limit

A command may run on each server for `MYLAB_SERVER_EXEC_TIMEOUT`, 5 minutes by
default, or for `--timeout`, from 1 second to an hour. At the limit, it gets
`SIGTERM`, and its session closes 2 seconds later: `timeout`.

```sh
labctl server exec vm-1 --timeout 30s -- 'tail -f /var/log/syslog'
```

`SIGTERM` reaches the command's processes when the SSH user may signal them.
A process that `sudo` runs as root, which an SSH user other than root can't
signal, goes on until it next writes output, or ends.

## The project's setting

`server_exec` allows the commands, or limits them, for everyone in the
project, whatever their roles:

| Value | What runs |
|---|---|
| `on` | every command, the default |
| `reads` | only commands with `--no-root` |
| `off` | none |

A command that the setting refuses gets 409 `server_exec_disabled`, which
names the setting. Changing it needs `members.manage`: the owner and an admin,
not a maintainer.

#### [Web UI](#tab/ui)

In the project's **Settings**, choose **Server commands**: **On**, **Only as
the SSH user** (`reads`) or **Off**, then **Save**. Without `members.manage`,
the page shows the setting, and can't change it.

With **Off**, the **Server commands** page says so, and its form can't be
sent. With **Only as the SSH user**, its **Run as root** is unchecked, and
can't be checked.

#### [labctl](#tab/cli)

```sh
labctl project update genomics --server-exec reads
labctl project get genomics -o json | jq -r .server_exec
```

---

## What's recorded

Each command's record has who ran it, the command as written, its servers,
whether it ran as root, its time limit, when it started and ended, why it
ended, and each server's exit code or error. Never its output. Records are
kept for `MYLAB_RUN_RETENTION`.

#### [Web UI](#tab/ui)

**History**, on the **Server commands** page, lists your commands, newest
first, or everyone's with `members.manage`, with who ran each. Filter them by
**User** or **Server**. Each row has when it started, the command's first
line, which opens its record, its servers and what each came to; **Run again**
fills the form with the same command, servers, root and time limit.

The project's **Audit log** has `server_exec.started` and `server_exec.ended`.

#### [labctl](#tab/cli)

Your own commands, those that ran on a server, one command, and the audit
log's events:

```sh
labctl server-exec list
labctl server-exec list --server vm-2
labctl server-exec get <id>
labctl audit list --action server_exec
```

---

- **Your own commands** show with `servers.exec`, and everyone's with
  `members.manage` too.
- **The audit log** has `server_exec.started`, with the command as written, the
  servers, `no_root`, the time limit and the variables' names, and
  `server_exec.ended`, with each server's exit code or error, the reason, and
  how long it took. A refusal for lack of `servers.exec` is `authz.denied`.

## Related

- [Troubleshooting](../operations/troubleshooting.md#read-a-servers-state-without-a-playbook): reading a server's
  units, logs, disks and containers.
- [Variables](../getting-started/concepts.md#variables-and-registries), which
  commands reference.
- [Configuration](../operations/configuration.md): `MYLAB_SERVER_EXEC_TIMEOUT`.
