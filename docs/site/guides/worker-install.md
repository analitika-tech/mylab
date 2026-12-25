---
title: Install and upgrade workers
description: Install the mylab worker on a project's servers with the built-in playbook worker-install, upgrade it after the master, and remove it.
---

Each of a project's servers runs a worker, `mylab-worker`: the agent through
which the master deploys stacks, reads the cluster, follows logs, opens
container sessions and gets the host's vitals. `worker-install` is the
built-in playbook that installs it, registers it with the master, and
upgrades it.

The worker is the first thing installed on a server. It needs no container
runtime: on a bare server, it reports the host's vitals, and serves nothing
else yet. Once Docker is installed, it picks it up by itself, and serves the
Swarm's commands. [Workers](../provisioning/workers.md) says what a worker
reports with and without Docker.

## When to run it

- **On new servers, first,** before the cluster is formed. Then run
  [`swarm-cluster`](swarm-cluster.md), which installs Docker and forms the
  swarm.
- **After adding a server,** then `swarm-cluster` again, which joins it.
- **After upgrading the master,** to upgrade the workers to its version. A
  release's notes say when the oldest worker that the master accepts has
  changed: then the older workers can't connect until you run it.
- **When a worker can't connect** because it was revoked, or its server's
  state was lost: run it with `reregister` on.

Running it again changes nothing on a server whose worker is current and
registered, and the workers keep their IDs.

## What it does

On each server of the run, it:

1. checks the processor, x86_64 or aarch64;
2. creates the system user `mylab-worker`, and its state directory,
   `/var/lib/mylab-worker`;
3. downloads the worker of the master's version from the master, checks it
   against its SHA-256, and installs it as `/usr/local/bin/mylab-worker`,
   with its systemd unit;
4. registers the worker, if it isn't registered for this server, or if
   `reregister` is on;
5. enables and starts it.

To register, the run mints a join token for as many workers as it targets
servers, which only the worker's standard input sees, and revokes it once
the run ends. Its output masks the token. Then the master waits up to 60
seconds for each server's worker to connect, of its own version, and the
run succeeds once they all have.

It doesn't install Docker, or put the worker in the `docker` group: the
unit names no container runtime. [`swarm-cluster`](swarm-cluster.md) adds
`mylab-worker` to the `docker` group, and restarts the worker.

## Before you start

- **Permissions:** `playbook_runs.execute` and `join_tokens.manage` in the
  project, since the run mints a join token. The `maintainer` and `owner`
  roles have both; `operator` doesn't have `join_tokens.manage`.
- **No container runtime is needed.** A server with Docker already is fine
  too.
- **systemd,** and root for the SSH user, or `sudo` without a password: the
  playbook runs as root (`become`).
- **The servers reach the master** at its address for workers, which is
  %%public_url%% unless the master's operator set another, on port 443 for
  `https://`. The worker checks the master's certificate against the
  server's CA certificates.

## Install the workers

#### [Web UI](#tab/ui)

1. In the project, open **Workers**, under Provisioning, and choose
   **Install workers**.
2. Leave the mode on **Dry run: check, and show what would change** for a
   first look, or choose **Apply: make the changes**.
3. Leave every server unchecked to install them all, or check the ones to
   install.
4. Leave **reregister** unchecked.
5. Choose **Start run**. The run's page shows its output, and, at its end, a
   line per server: `vm-1: connected, worker 0.2.0`.

The same form is at **Playbooks → Built-in playbooks → Worker install →
Run playbook**.

#### [labctl](#tab/cli)

On every server, or on one:

```sh
labctl run worker-install --builtin --follow
labctl run worker-install --builtin --server vm-4 --follow
```

To register every worker anew, give `reregister` as a boolean:

```sh
echo 'reregister: true' | labctl run worker-install --builtin --extra-vars-file - --follow
```

---

## Check that it worked

#### [Web UI](#tab/ui)

Open **Workers**: each server's worker is connected, with its version, which
is the master's, and its place in the swarm. On a server without Docker,
the Swarm column says **No container runtime**, and the worker's page says
it where Docker's version is.

#### [labctl](#tab/cli)

```sh
labctl worker list
labctl worker get vm-1 -o json | jq '{docker: .facts.docker.state, caps: .capabilities}'
```

On a server without Docker, `facts.docker.state` is `absent`, and
`capabilities` holds `core.get_capabilities` alone.

`labctl inventory` lists, under Attention, the workers that are older than
the master, as `worker_outdated`.

---

## Upgrade the workers

After an upgrade of the master, run `worker-install` again, as above. It
replaces the binary and the unit, and restarts each worker, which keeps its
ID and its registration. The run's last lines show each server's new
version.

Until a worker is upgraded, what only newer workers report is shown as
unknown, with the reason. When the master's oldest accepted worker version
has changed, an older worker can't connect at all: upgrade it before
deploying.

## Register a worker again

With `reregister` on, the run registers every targeted server's worker
anew, and revokes the old ones as replaced. Use it when a worker's
credential no longer works, such as after it was revoked, or when you want
new credentials. Target only the servers that need it.

## Revoke a worker

Revoking a worker stops its credential at once: the master disconnects it,
and it exits, which systemd doesn't restart. It stays listed, as revoked.
Deleting a server revokes its worker too. Revoking needs `workers.manage`.

#### [Web UI](#tab/ui)

Open **Workers**, open the worker from the list, and choose **Revoke
worker** at the end of its page. Confirm on the next page.

#### [labctl](#tab/cli)

```sh
labctl worker revoke <worker>
```

---

To use the server again, run `worker-install` on it with `reregister` on.

## Remove the worker from a server

Revoke it first, then, on the server, as root:

```sh
systemctl disable --now mylab-worker
rm /usr/local/bin/mylab-worker /etc/systemd/system/mylab-worker.service
rm -rf /var/lib/mylab-worker
systemctl daemon-reload
userdel mylab-worker
```

## Install a worker by hand

When a playbook can't reach a server, **Workers → Install workers** also
has **The manual way**: the worker for linux/amd64 and linux/arm64, with
its SHA-256, the commands that install it, the systemd unit, and each
server's `mylab-worker register` command, which reads a join token from its
standard input. Create the token on **Join tokens** first.

## When it goes wrong

| What the run says | What to do |
|---|---|
| `The architecture … isn't supported` | the master serves workers for x86_64 and aarch64 only |
| `mylab-worker register exited with …` | the reason follows: usually the server can't reach the master's address, or doesn't trust its certificate |
| `<server>: no worker connected`, and `verification_failed` | the worker was installed, but didn't connect within 60 seconds. On the server, `journalctl -u mylab-worker` says why |
| `<server>: connected, worker 0.1.0, not 0.2.0` | the worker that's connected for that server is older than the master. On the server, `systemctl status mylab-worker` shows whether it restarted; then run again |

On the server, `journalctl -u mylab-worker` names the problem when a worker
can't connect:

- **The address:** the server must resolve the master's domain, and reach it
  on port 443.
- **TLS:** a Let's Encrypt certificate needs the server's `ca-certificates`
  to be current.
- **The clock:** a server whose clock is far off rejects a valid
  certificate. Keep it synchronized, with `timedatectl set-ntp true`.
- **The version:** a worker older than the master accepts is refused: run
  `worker-install` again.
- **The credential:** a revoked worker exits and stays stopped: run
  `worker-install` with `reregister` on.
- **The host:** `the master refused the host`, with close code 4403: another
  active worker has the host's machine ID or its Docker engine. A host is
  one worker's. [Troubleshooting](../operations/troubleshooting.md) says
  what to do.

The run is refused before it starts when you lack `join_tokens.manage`, when
another run of worker-install is in progress in the project, or when a
server's new host key waits to be accepted. Other playbooks may run
meanwhile.

## Related

- [Form a Swarm cluster](swarm-cluster.md), the step after.
- [Workers](../provisioning/workers.md): what a worker reports, and its
  runtime states.
- [Upgrading the master](../operations/upgrade.md).
- [Runs](../provisioning/runs.md): following, cancelling and reading runs.
