---
title: Install and upgrade workers
description: Install the mylab worker on a project's servers with the built-in playbook worker-install, choose whether it manages a bare-metal server's containers, upgrade it after the master, and remove it.
---

Each of a project's servers runs a worker, `mylab-worker`: the agent through
which the master deploys stacks, reads the cluster, follows logs, opens
container sessions and gets the host's vitals. `worker-install` is the
built-in playbook that installs it, registers it with the master, and
upgrades it.

The worker is the first thing installed on a server. It needs no container
runtime: on a bare server, it reports the host's vitals, and serves nothing
else yet. Once Docker is installed, it picks it up by itself, and serves the
Swarm's commands, or, in a bare-metal project, those of the server's
[containers](#the-servers-containers). [Workers](../provisioning/workers.md) says what a worker
reports with and without Docker.

## When to run it

- **On new servers, first,** before the cluster is formed. Then run
  [`swarm-cluster`](swarm-cluster.md), which installs Docker and forms the
  swarm.
- **After adding a server,** then `swarm-cluster` again, which joins it.
- **After upgrading the master,** to upgrade the workers to its version. A
  release's notes say when the oldest worker that the master accepts has
  changed: then the older workers can't connect until you run it.
- **To turn a bare-metal server's containers on or off** in mylab
  ([below](#the-servers-containers)).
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
5. in a bare-metal project, adds the worker to the `docker` group, or takes
   it out ([below](#the-servers-containers));
6. enables and starts it.

To register, the run mints a join token for as many workers as it targets
servers, which only the worker's standard input sees, and revokes it once
the run ends. Its output masks the token. Then the master waits up to 60
seconds for each server's worker to connect, of its own version, and the
run succeeds once they all have.

It never installs Docker, and the unit names no container runtime. In a
project with a cluster, it leaves the `docker` group alone:
[`swarm-cluster`](swarm-cluster.md) adds `mylab-worker` to it, and restarts
the worker.

## The server's containers

In a **bare-metal** project, `worker-install` has one more parameter, **Let
myLab manage this server's containers**, `manage_containers`. No other
project type has it, and a run there leaves its servers' groups as they are.

| `manage_containers` | What the run does | In mylab |
|---|---|---|
| on, the default | adds the worker's user, `mylab-worker`, to the group `docker` | lists [the server's containers](../monitoring/containers.md), reads their logs, restarts one, opens a terminal in one |
| off | takes `mylab-worker` out of the group | the project works as before, and its Containers page says that the access is off |

> [!WARNING]
> **The group `docker` amounts to root on the server.** Whoever may use
> Docker can start a container that mounts the whole host. mylab itself
> never creates, starts, stops, changes or deletes a container there, but
> the worker's user could. Turn the parameter off on a server where that's
> not acceptable.

- **A server whose worker was installed before this version** gets the
  access only when `worker-install` runs on it again. Upgrading the master
  alone doesn't change any server.
- **Turning it off** takes another run, with the parameter off. The run
  restarts the worker, so the access ends at once.
- **Every run decides anew.** A run that doesn't name the parameter uses the
  default, on. To keep a server's access off, say `manage_containers: false`
  in each run, and in each [job](../provisioning/jobs.md) that runs
  `worker-install`. A job that was approved before this version is refused
  with `playbook_changed` until its owner approves the new playbook: set the
  parameter then.
- **Docker comes first.** On a server without Docker, the run says so, and
  succeeds. Once Docker is installed, run it again.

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
4. Leave **reregister** unchecked. In a bare-metal project, leave **Let myLab
   manage this server's containers** checked, or uncheck it
   ([above](#the-servers-containers)).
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

In a bare-metal project, to turn the access to a server's containers off:

```sh
echo 'manage_containers: false' | labctl run worker-install --builtin --server vm-1 --extra-vars-file - --follow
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

In a bare-metal project, the page also shows the command that lets mylab
manage the server's containers, `usermod --append --groups docker
mylab-worker`. Leave it out to keep the worker away from Docker. If the
worker runs already, restart it afterwards.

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
  one worker's. [Troubleshooting](../operations/troubleshooting.md#a-worker-cant-connect) says
  what to do.

The run is refused before it starts when you lack `join_tokens.manage`, when
another run of worker-install is in progress in the project, or when a
server's new host key waits to be accepted. Other playbooks may run
meanwhile.

## Related

- [Form a Swarm cluster](swarm-cluster.md), the step after.
- [Workers](../provisioning/workers.md): what a worker reports, and its
  runtime states.
- [A bare-metal project's containers](../monitoring/containers.md).
- [Upgrading the master](../operations/upgrade.md).
- [Runs](../provisioning/runs.md): following, cancelling and reading runs.
