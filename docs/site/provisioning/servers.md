---
title: Servers
description: A project's servers, which the master reaches over SSH with a pinned host key, their cluster roles, manager, worker and database, and database servers, which are in no cluster.
---

A project's **Servers** page, under Provisioning, lists the hosts that the
master reaches over SSH: each server's address, user, **cluster role**, and
host key. The master signs in with one of the project's SSH keys, and
connects only to the host key that it pinned when the server was added
([Servers and SSH keys](../getting-started/concepts.md#servers-and-ssh-keys)).

## Before you start

| To | You need |
|---|---|
| see the servers | `servers.read` |
| add a server | `servers.create`, and `ssh_keys.read` in the web UI, whose form lists the SSH keys |
| change a server, or accept its new host key | `servers.update` |
| delete a server | `servers.delete` |

The `maintainer` and `owner` roles may do all of these. `operator` and
`viewer` may see the servers.

## Cluster roles

Each server has a cluster role, which says what it is in the project's
cluster, or that it's in none:

| Cluster role | In a Docker Swarm | In a Kubernetes cluster | What the cluster's built-in does with it |
|---|---|---|---|
| `manager` | **Manager**: a manager of the swarm | **Control plane**: a k3s server, with embedded etcd | forms it as one |
| `worker`, the default but in a database project | **Worker**: a worker node | **Agent**: a k3s agent | forms it as one |
| `database` | **Database**: a database server, in no cluster | the same | never targets it |

A role applies the next time the cluster's built-in playbook runs,
[`swarm-cluster`](../guides/swarm-cluster.md) or
[`k3s-cluster`](../guides/k3s-cluster.md): changing it doesn't touch the
cluster by itself.

A bare-metal or a database
[project](../administration/projects.md) has no cluster:

- **In a database project,** a new server gets the role `database`, and no
  other is accepted: another is refused with `validation_failed`.
- **In a bare-metal project,** the web UI calls `worker`, the default,
  **Standard**: a server that stands on its own. `database` makes it one
  that [`postgres-server`](../guides/postgres-server.md) runs on. `manager`
  means nothing there. A server's page lists [its
  containers](../monitoring/containers.md), once `worker-install` ran on it.

## Database servers

A server whose cluster role is `database` is a server of the project that's
in **no cluster**, such as a PostgreSQL server of its own beside the
project's cluster. A project can have its cluster of other servers beside
it, or no cluster at all.

- **It's a server like the others:** it's in the runs' inventory, the
  master signs in to it with its pinned host key, and
  [`worker-install`](../guides/worker-install.md) installs its worker,
  which needs no container runtime. The project's playbooks, the platform's
  and the server commands run on it.
- **The cluster's built-ins never target it.** `swarm-cluster` and
  `k3s-cluster` form the cluster of the other servers alone. A run that
  names a database server, or one in a project whose servers are all
  database servers, is refused with `database_server`, before it starts.
- **The cluster never expects it.** The inventory doesn't say that it's no
  node (`node_missing`), nor, in a project whose servers are all database
  servers, that the cluster doesn't answer (`cluster_unavailable`), and
  never suggests the cluster's built-in for it. The **Cluster** page, under
  Monitoring, leaves it out, and so do its resources.
- **In the runs' inventory,** it's in neither of the groups `managers` and
  `workers`, and its `mylab_cluster_role` is `database`.

Changing a node's role to `database` doesn't take it out of the cluster: the
cluster's built-in never touches it again. Take it out first, as
[Form a Swarm cluster](../guides/swarm-cluster.md) or
[Form a Kubernetes cluster](../guides/k3s-cluster.md) says.

## Add a server

Put the public key of one of the project's SSH keys in the server's
`~/.ssh/authorized_keys` for the user that the master signs in as, and read
the server's host key fingerprint on the server, with
`ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub`.

#### [Web UI](#tab/ui)

1. Open the project's **Servers**, under Provisioning, then select **Add
   server**.
2. Give the server's address, port, user and SSH key, then select **Probe
   server**. The master connects, and shows the host key that it saw.
3. Check that its fingerprint is the one that the server printed, then give
   the server's name, a description, and its **Cluster role**: **Worker**,
   **Manager**, or **Database: a database server, in no cluster**. In a
   bare-metal project, its **Role** is **Standard** or **Database**; in a
   database project, it's **Database**, without a choice.
4. Select **Add server**. The master pins the host key, and the server's
   page shows it.

#### [labctl](#tab/cli)

```sh
labctl server create pg-1 --address 10.0.0.21 --ssh-user root --ssh-key deploy \
  --cluster-role database --expected-host-key-fingerprint SHA256:… --project shop
labctl run worker-install --builtin --server pg-1 --follow --project shop
labctl server list --cluster-role database --project shop
```

Without `--expected-host-key-fingerprint`, the master trusts the host key
that it sees, on first use. Without `--cluster-role`, the server is a
`worker`, or, in a database project, a `database` server.

---

## Change a server's role

#### [Web UI](#tab/ui)

1. Open the server's page, from the project's **Servers**.
2. Under **Edit server**, choose its **Cluster role**, or its **Role** in a
   bare-metal project, then select **Save**. A database project's servers
   keep theirs.

#### [labctl](#tab/cli)

```sh
labctl server update pg-1 --cluster-role database --project shop
labctl server get pg-1 --project shop
```

---

A server of the role `manager` or `worker` becomes a node, is promoted or
demoted, the next time the cluster's built-in runs.
