---
title: Form a Swarm cluster
description: Form a project's Docker Swarm from its servers with the built-in playbook swarm-cluster, and keep it in line with them.
---

`swarm-cluster` is a built-in playbook: it comes with mylab, and every
project whose cluster is a Swarm can run it. It forms the project's Docker
Swarm from the project's servers, or brings the swarm up to date with them.

## When to run it

- **Once the workers are installed,** to form the swarm: add the servers,
  [install the workers](worker-install.md) on them first, then run
  `swarm-cluster`. Then the project can deploy stacks.
- **After adding a server,** once its worker is installed, to join it to the
  swarm.
- **After changing a server's cluster role,** to promote its node to a
  manager, or demote it to a worker.
- **To check the swarm,** as a dry run, which says what it would change.

Running it again changes nothing that's already as it should be, so it's
safe to run whenever you're unsure.

## What it does

1. It connects to every server of the run, every server of the project but
   the [database servers](../provisioning/servers.md#database-servers),
   which are in no cluster and which it never targets, waits up to three
   minutes for each
   to answer, and looks for Docker Engine. Where Docker is missing, it
   installs it from Docker's apt repository, on Debian and Ubuntu, unless
   you turn `install_docker` off.
2. It checks the swarm, and changes nothing until every server passes: the
   project needs at least one manager, and no server may be in another
   swarm, nor left in a failed join, which `reset_failed_joins` resets.
3. It checks the network, before it changes anything, as
   [The network check](#the-network-check) says.
4. It starts the swarm on the first manager, by name, unless a manager
   manages one already, and joins the other servers to it.
5. It promotes and demotes each node to its server's cluster role, and
   labels it with `mylab.server_id` and `mylab.project_id`.
6. On each server with a worker, it adds the system user `mylab-worker` to
   the `docker` group, and restarts the worker, which gets the group only
   then. A server without a worker is formed all the same, and the output
   says to run `worker-install` on it.
7. Once the playbook has succeeded, the master waits up to two minutes for
   each of those workers to reconnect with Docker, serving the Swarm's
   commands, and writes a line per server to the output: `vm-1: the worker
   is connected, with Docker`. A worker that doesn't fails the run, by its
   server's name.

The servers whose cluster role is `manager` become the swarm's managers, and
the others its workers. Each node advertises the server's address when
that's an IP address, and otherwise the address of the server's default
route.

It leaves alone the nodes of the swarm that aren't the project's servers,
and says which ones they are. It doesn't open the firewall either: it checks
it.

## Before you start

- **Permissions:** `playbook_runs.execute` in the project, and
  `playbook_runs.read` to follow the run. The `operator`, `maintainer` and
  `owner` roles have both.
- **Servers:** the project's servers are added, with their host keys
  pinned, and at least one has the cluster role `manager`. An odd number of
  managers is best: the run warns about an even one, since a swarm stays
  available only while more than half of its managers are.
- **Root:** the playbook runs its tasks as root (`become`), so each server's
  SSH user is root, or may use `sudo` without a password.
- **The network:** the servers reach each other on the ports that Swarm
  uses: every server reaches the managers on 2377/tcp, and every two
  servers each other on 7946/tcp and udp, and 4789/udp, both ways. The run
  checks them first, and fails, naming every blocked path, before it
  changes anything.
- **Docker:** Debian or Ubuntu, for the playbook to install it, with access
  to `download.docker.com`. On another distribution, install Docker Engine
  yourself first.

## Run it

Start with a dry run: it reports what the run would change, and changes
nothing. A server without Docker stops the dry run there, since what would
follow depends on Docker.

#### [Web UI](#tab/ui)

1. In the project, open **Playbooks**, then **Built-in playbooks**, and
   choose **Swarm cluster**.
2. Choose **Run playbook**.
3. Leave the mode on **Dry run: check, and show what would change**. Leave
   every server unchecked to target them all, or check the ones to target.
4. Leave **install_docker** checked, or uncheck it if Docker is installed
   already, or you'd rather install it yourself.
5. Choose **Start run**. The run's page shows its output as it runs.
6. When the dry run has succeeded, and its output shows what you expect,
   choose **Run playbook** again, with **Apply: make the changes**.

#### [labctl](#tab/cli)

The dry run, then the run, once the dry run has succeeded:

```sh
labctl run swarm-cluster --builtin --check --follow
labctl run swarm-cluster --builtin --follow
```

`--server vm-1` targets one server, and may be given more than once. To turn
`install_docker` off, give it as a boolean, from a file or stdin:

```sh
echo 'install_docker: false' | labctl run swarm-cluster --builtin --extra-vars-file - --follow
```

With `--follow`, `labctl` exits with 0 when the run succeeded, 1 when it
failed and 2 when it was cancelled.

---

## Check that it worked

The run's output has Ansible's recap, a line per server, with `failed=0`
for each, and then the master's line for each server's worker. Then the
swarm's nodes are the project's servers, and their workers have Docker.

#### [Web UI](#tab/ui)

Open **Cluster**, under Monitoring. Under **Nodes**, each server has a card,
with its role, **Leader**, **Manager** or **Worker**, its worker's CPU,
memory and a bar for each of its filesystems, by its path
([Disks](../provisioning/workers.md#disks)), and a link to the server. A
node that isn't ready, or isn't active, shows its state.

Open **Workers**, under Provisioning: each worker's Swarm column says
**Manager** or **Worker node**, not **No container runtime**.

#### [labctl](#tab/cli)

```sh
labctl node list
labctl worker list -o json | jq '.items[] | {server: .server_name, docker: .facts.docker.state}'
```

Each worker's `facts.docker.state` is `ready`, and its `capabilities` hold
the `swarm.*` commands.

---

## Change the swarm later

- **Add a server:** add it to the project, run
  [`worker-install`](worker-install.md), which installs its worker, then
  `swarm-cluster` again.
- **Change a server's role:** change its cluster role on its page, then run
  `swarm-cluster` again.
- **Remove a server:** deleting it in mylab leaves its node in the swarm,
  since `swarm-cluster` leaves alone the nodes that aren't the project's
  servers. Remove the node with Docker: run `docker swarm leave` on the
  server, then `docker node rm <node>` on a manager. A manager needs to be
  demoted first: change its cluster role to `worker` and run `swarm-cluster`
  before you delete it.

## The network check

Before `docker swarm init`, or any join, the run checks what Swarm needs
from the network, with each server's address to advertise, and Python's
standard library, which Ansible needs anyway:

- from every server to every manager: 2377/tcp;
- between every two servers, both ways: 7946/tcp, 7946/udp and 4789/udp;
- that no two servers advertise the same address, and that each server's
  address is one of its own interfaces', which a server behind NAT, or with
  a wrong default route, isn't.

Where nothing listens on a port yet, the run listens on it for at most a
minute; a server already in the swarm answers on Docker's own ports. UDP
needs a listener to tell that a datagram arrived, so a UDP port that Docker
holds already is reported as not checked, not as blocked. A probe waits at
most 3 seconds, and every probe runs at once.

A blocked path fails the run, with one message that lists every path, as
`vm-1 to vm-2 (10.0.0.12) 7946/udp: no datagram arrived`, and, where the
destination's firewall is ufw or firewalld, the command that opens it, such
as `ufw allow from 10.0.0.11 to any port 7946 proto udp`. Two servers with
the same host name, which stacks' `node.hostname` constraints can't tell
apart, or a clock more than a minute off the leader's, are warnings. A dry
run checks the network too, so it tells whether a run would work.

## A failed join

A join that still fails shows Docker's error, with the server, the leader's
address and Docker's exit code; the join token never shows. The server may
be left in the swarm state `error` or `pending`, which the next run refuses.
Run it again with `reset_failed_joins`, which runs
`docker swarm leave --force` on the servers left so, and that aren't nodes
of the leader's swarm, before the network check. It never resets a server
that's `active` or `locked`, and a dry run only names the servers that it
would reset.

#### [Web UI](#tab/ui)

Run **swarm-cluster** as in [Run it](#run-it), with **reset_failed_joins**
checked.

#### [labctl](#tab/cli)

```sh
echo 'reset_failed_joins: true' | labctl run swarm-cluster --builtin --extra-vars-file - --follow
```

---

## When it goes wrong

| What the run says | What to do |
|---|---|
| `The project has no server whose cluster role is manager` | give at least one server the cluster role `manager` |
| `database_server`: `<server> is a database server, in no cluster` | leave it out of the run: a database server is in no cluster, and the run forms the swarm of the others |
| `database_server`: `the project's servers are all database servers` | add a server whose cluster role is `manager`, or give one that role |
| `Docker Engine isn't installed on <server>` | install Docker on it, or run with `install_docker` on, which works on Debian and Ubuntu |
| `<servers>: in another swarm than the one that the project's managers manage` | run `docker swarm leave` on them, with `--force` for a manager, then run again |
| `The network blocks what Swarm needs` | open each path that it names, with the commands that it gives for ufw or firewalld, then run again: [The network check](#the-network-check) |
| `<server>: left in a failed join` | run again with `reset_failed_joins`: [A failed join](#a-failed-join) |
| `the swarm state is …, neither inactive nor active` | fix the swarm on that server, as `docker info` shows it, then run again |
| `<server> couldn't join the swarm of <leader>` | Docker's error follows: fix its cause, then run again with `reset_failed_joins` |
| `<server>: no worker: run worker-install, which installs it` | not a failure: run [`worker-install`](worker-install.md) on it, then `swarm-cluster` again, which gives its worker Docker |
| `<server>: the worker didn't reconnect`, or `connected, but without Docker`, and `verification_failed` | on the server, `journalctl -u mylab-worker` says why, and `id mylab-worker` lists the `docker` group. [Troubleshooting](../operations/troubleshooting.md#a-worker-doesnt-pick-up-docker) has more |

The run is refused before it starts when:

- **Another run of swarm-cluster is in progress** in the project: wait for it, or cancel it. Other playbooks may run meanwhile, and one that restarts Docker on a node that swarm-cluster joins makes it fail: run it again.
- **A server's host key changed**, and waits to be accepted: check the new
  key on the server's page, and accept it.
- **The project's cluster isn't a Swarm:** `swarm-cluster` is for Swarm
  projects only.

## Related

- [Install and upgrade workers](worker-install.md), the step before.
- [Workers](../provisioning/workers.md): what a worker reports with and
  without Docker.
- [Which kind of playbook](playbooks.md), and what every run has in common.
- [Runs](../provisioning/runs.md): following, cancelling and reading runs.
