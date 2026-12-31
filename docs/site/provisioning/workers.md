---
title: Workers
description: The worker on each of a project's servers, what it reports with and without a container runtime or Kubernetes, which disks it watches, its capabilities, the supported Kubernetes versions, and one host's one worker.
---

A project's **Workers** page, under Provisioning, lists the workers on its
servers, one for each. A worker, `mylab-worker`, connects out to the master,
reports its host's vitals, and runs the master's commands on the server.
[`worker-install`](../guides/worker-install.md) installs it, before anything
else on a new server.

## Before you start

| To | You need |
|---|---|
| see the workers, their facts and their vitals | `workers.read` |
| revoke a worker | `workers.manage` |
| install the workers | `playbook_runs.execute` and `join_tokens.manage` |

The `maintainer` and `owner` roles may do all of these. `operator` and
`viewer` may see the workers.

## What a worker reports

While it's connected, a worker says what its host is, and what it can do
there:

| Field | What it is |
|---|---|
| Connected, and since when | whether the worker is connected now |
| Version | the worker's version, which `worker-install` keeps at the master's |
| Docker | the state of the host's Docker Engine: `absent`, `unreachable` or `ready` |
| Engine and CLI | Docker's versions, while Docker is `ready` |
| Swarm | in a Swarm project, the host's place in the project's swarm: **Manager**, **Worker node**, **Not in a swarm** |
| Kubernetes | in a Kubernetes project, what the worker reaches of the cluster: `absent`, `unreachable` or `ready`, with the cluster's version, its server's node, and whether that node is on the control plane ([below](#on-a-kubernetes-node)) |
| Capabilities | the commands that the worker serves: `core.get_capabilities` always, the `swarm.*` commands while the host has Docker, or, in a bare-metal project, the `docker.*` commands instead, and the `k8s.*` commands while the worker has Kubernetes credentials whose API server answers |
| Machine ID | the SHA-256 of the host's `/etc/machine-id`, never the ID itself |
| Vitals | uptime, CPU, memory, swap, storage ([disks](#disks)), network traffic and interfaces, Docker's containers, and the stacks' [missing volumes](#missing-volumes) |

The master keeps the facts and the vitals only while the worker is
connected: a worker that isn't connected shows none.

## Disks

> **Mount every extra disk under `/mnt`, `/media` or `/srv`.** The worker
> looks for disks only there. A disk mounted anywhere else, such as
> `/data` or `/opt/storage`, doesn't show up in the vitals, and no `disk`
> alert ever watches it, however full it gets.

The vitals' storage lists, once per disk:

| Filesystem | Listed |
|---|---|
| the root filesystem, `/` | always |
| Docker's data root, `/var/lib/docker` by default | while the host has Docker; on the root's disk, it's the root's line, marked **Docker's data root** |
| each local disk mounted at or under `/mnt`, `/media` or `/srv`, such as `/srv/media-cluster` or `/mnt/disks/ssd0` | always, by its mount point |

These are the directories that the Filesystem Hierarchy Standard keeps for
mounted filesystems (`/mnt`, `/media`) and for a server's data (`/srv`).
For each disk, the worker reports its mount point, its device and type,
such as `/dev/sdb` and `ext4`, and its size, used and free space, as `df`
counts them.

- **A local disk** is a filesystem on a block device (`/dev/…`), such as
  ext4, xfs or btrfs, or a ZFS dataset. Network and FUSE filesystems, such
  as NFS, CIFS, sshfs or SeaweedFS's mount, aren't listed, since reading
  their space can hang when their server does; nor are tmpfs, overlay,
  and read-only images, such as a snap's squashfs or a CD.
- **Once per disk:** two mount points of the same disk, such as a bind
  mount of one of its directories, are one line, by the disk's own mount
  point.
- **A disk that's gone** simply isn't listed: the worker keeps no list of
  the disks it saw. What its data held is noticed through the stacks'
  [missing volumes](#missing-volumes).
- **At most 10** filesystems are listed, the root's and the data root's
  first, then the disks by mount point; a mount point or a device longer
  than 256 bytes isn't.

The `disk` [alert](../monitoring/alerts.md) watches each listed disk, and
names its mount point, such as *Disk /srv/media-cluster on vm-1 at 87%*.

To add a data disk to a server, format it, and mount it under `/srv`, with
a line in `/etc/fstab` so that it comes back after a reboot:

```sh
mkfs.ext4 /dev/sdb
mkdir -p /srv/media-cluster
echo "UUID=$(blkid -s UUID -o value /dev/sdb) /srv/media-cluster ext4 defaults,nofail 0 2" >> /etc/fstab
mount /srv/media-cluster
labctl worker vitals vm-1 -o json | jq '.filesystems[] | {path, device, used, free}'
```

The next report, within 10 seconds, lists it.

### Where the disks show

#### [Web UI](#tab/ui)

Each filesystem of the vitals has a bar of its own, labelled with its path,
with its device and type under it, and **Docker's data root** on the one
that holds it. A bar is **High** from 80% full, and **Critical** from 90%.

- **The worker's page,** under Provisioning → Workers.
- **The server's card,** on the project's **Overview**, in every project type
  ([The servers' metrics](../administration/projects.md#the-servers-metrics)).
- **The node's card,** on the project's **Cluster** page, under Monitoring,
  if you may read the workers: a Swarm node's, and a Kubernetes node's,
  whose metrics come from its worker then. A Kubernetes node without Docker
  has no data root.
- **Resources,** at the top of a Swarm project's Cluster page, sums them in
  one bar, which says what it counts, such as **Storage of 7 filesystems**:
  every filesystem of every node whose worker has reported, each disk once,
  so a root that holds Docker's data root counts once. A worker older than
  the disks' (#204), which lists the root's and the data root's whether
  they're one disk or two, counts with its data root's alone.

#### [labctl](#tab/cli)

A worker's filesystems, then every worker's, and, in a Kubernetes project,
every node's:

```sh
labctl worker vitals vm-1 -o json | jq '.filesystems[] | {path, device, type, used, free, docker_data_root}'
labctl cluster watch --count 1 -o json | jq '.workers[] | {server: .server.name, filesystems: [.vitals.filesystems[]?.path]}'
labctl cluster watch --count 1 -o json | jq '.nodes[] | {name, filesystems: [.vitals.filesystems[]?.path]}'
```

---

`labctl cluster watch` is the overview that the Cluster page follows: each
worker's vitals in a Swarm project, and each node's in a Kubernetes one,
with every filesystem that the worker reports.

## Missing volumes

A stack's local volume of the bind kind keeps its data in a directory of
the server, its `device`:

```yaml
volumes:
  config:
    driver: local
    driver_opts: {type: none, o: bind, device: /srv/media-cluster/jellyfin/config}
```

While the host has Docker, the worker checks each such volume whose
directory is under `/mnt`, `/media` or `/srv`, on every report: one whose
directory doesn't exist is **missing**, as when the disk that held it was
detached or unmounted. Its services may still show as running, on a
filesystem that's gone. The vitals list it under **Missing volumes**, with
its stack and directory, and the alert `volume_missing` fires for it after
a minute.

A volume whose directory is elsewhere isn't checked, and nor is one whose
directory the worker's user, `mylab-worker`, may not look into: it counts
as there. So keep the stacks' data on a disk under `/srv` (or `/mnt`,
`/media`), whose directories the worker can read.

## Runtime states

The worker needs no container runtime, and uses the one it finds. It looks
when it starts, and every 30 seconds:

| Docker | When | What the worker serves | Its vitals |
|---|---|---|---|
| `absent` | no Docker socket, `/var/run/docker.sock` or `DOCKER_HOST`'s, or no `docker` CLI on its `PATH` | `core.*` alone, and runs no `docker` command | the host's alone: no containers, no Docker data root, no Docker bridges |
| `unreachable` | the socket and the CLI are there, but the engine doesn't answer the worker, as before `swarm-cluster` adds it to the `docker` group | the `swarm.*` commands too, which fail until Docker answers | the host's, and why the containers are unavailable |
| `ready` | Docker answers | the `swarm.*` commands | the host's, Docker's containers, and Docker's data root |

The commands that a worker serves are fixed for a connection. When Docker
appears or goes, the worker reconnects to say so, once the log follows and
container sessions that it serves have ended, within 10 minutes.

In a bare-metal project, the worker serves the `docker.*` commands where the
table says `swarm.*`: they list [the server's
containers](../monitoring/containers.md), read their logs, restart one, and
open a terminal in one. None creates, starts, stops or deletes one.

The web UI says **No container runtime** where Docker's version would be,
and in the Swarm column of the list, for a worker whose Docker is `absent`.

### The worker's access to Docker

Docker answers root and the members of the group `docker`, so the worker's
user, `mylab-worker`, has to be in it. **Membership amounts to root on the
server.** What adds it depends on the project's type:

- **In a Swarm project,** [`swarm-cluster`](../guides/swarm-cluster.md) does.
- **In a bare-metal project,**
  [`worker-install`](../guides/worker-install.md#the-servers-containers)
  does, unless its parameter `manage_containers`, **Let myLab manage this
  server's containers**, is off. It's on by default. With it off, the run
  takes the worker out of the group. A server whose worker is older than the
  parameter needs `worker-install` run again.
- **In a Kubernetes or a database project,** nothing does.

## On a Kubernetes node

In a Kubernetes project, the worker reads the cluster with the credentials
that [`k3s-cluster`](../guides/k3s-cluster.md) gives it: the kubeconfig
`/var/lib/mylab-worker/kubeconfig`, on the control-plane nodes only. It needs
no Docker, and runs no binary: it talks to the API server itself, and
answers the master's questions from what it watches of the cluster. It never
reads a Secret.

| Kubernetes | When | What the worker serves |
|---|---|---|
| `absent` | no kubeconfig, as on an agent, or before `k3s-cluster` | `core.*` alone |
| `unreachable` | a kubeconfig whose API server doesn't answer its `/readyz`; a `ready` worker asks again 3 s later first | `core.*` alone, until it answers |
| `ready` | the API server answers | the `k8s.*` commands: the cluster's health, its nodes, namespaces and objects, pods, their logs, and terminals |

So the **workers of the control-plane nodes** serve the cluster, and the
agents' workers report their hosts' vitals. The master sends each `k8s.*`
command to any connected worker that serves it, and to the one that answered
last while it can: there's no worker per node. Without one, the cluster's
views answer `cluster_unavailable`.

The worker looks for its kubeconfig when it starts, and every 30 seconds: a
kubeconfig that appears, changes or goes takes effect without reinstalling,
and the worker reconnects to say so, as it does for Docker. The web UI's
list has a Kubernetes column in place of Swarm's.

### The supported Kubernetes versions

The worker talks to the cluster with one version of the Kubernetes client,
1.37: it supports clusters of **Kubernetes 1.35 to 1.37**. `k3s-cluster`
installs a supported one.

A worker whose cluster is of another version says so: its page has the
warning **Unsupported Kubernetes version**, and `labctl worker get` prints
it. The worker still serves the cluster, but some of what it reads may be
missing. Upgrade mylab, whose next releases move the client along, or the
cluster, to a supported version.

## See the workers

#### [Web UI](#tab/ui)

1. In the project, open **Workers**, under Provisioning. The list has the
   active workers; **Status** shows the revoked ones too.
2. Open a worker for its facts and its vitals, which refresh by themselves.

#### [labctl](#tab/cli)

```sh
labctl worker list
labctl worker get vm-1
labctl worker get vm-1 -o json | jq '{docker: .facts.docker.state, machine: .facts.machine_id, caps: .capabilities}'
labctl worker vitals vm-1
labctl worker vitals vm-1 -o json | jq '{filesystems: [.filesystems[].path], missing: .missing_volumes}'
```

`labctl worker vitals` prints the **Filesystems** by path, and the
**Missing volumes** by name; `-o json` has each one's figures.

In a Kubernetes project, each worker's Kubernetes facts and its `k8s.*`
commands:

```sh
labctl worker list -o json | jq '.items[] | {server: .server_name, k8s: .facts.kubernetes, caps: [.capabilities[] | select(startswith("k8s."))]}'
```

`labctl worker get` prints the **Kubernetes**, **Node**, **Control plane**
and **Kubernetes version** lines, and, on stderr, the warning for an
unsupported version.

A worker is named by its server's name or its ID.

---

## One host, one worker

A host belongs to one active worker, of one project. The master binds it by
its machine ID, and, for a worker older than the master that doesn't send
one, by its Docker engine's ID. A second worker on the same host is refused
when it connects, with close code 4403, and the audit log records
`worker.rejected`, with the reason `machine_in_use` or `engine_in_use`.

A VM cloned from another has the same machine ID, so its worker is refused
too: give it one of its own, with `rm /etc/machine-id &&
systemd-machine-id-setup`, then `systemctl restart mylab-worker`.

## Revoke a worker

Revoking a worker stops its credential at once: the master disconnects it,
and it exits, which systemd doesn't restart. It stays listed, as revoked.
Deleting a server revokes its worker too.

#### [Web UI](#tab/ui)

Open the worker from **Workers**, and choose **Revoke worker** at the end
of its page. Confirm on the next page.

#### [labctl](#tab/cli)

```sh
labctl worker revoke <worker>
```

---

## Related

- [Install and upgrade workers](../guides/worker-install.md).
- [Form a Swarm cluster](../guides/swarm-cluster.md), which gives the
  workers Docker.
- [A bare-metal project's containers](../monitoring/containers.md).
- [Form a Kubernetes cluster](../guides/k3s-cluster.md), which gives the
  control-plane nodes' workers their credentials.
- [Troubleshooting](../operations/troubleshooting.md): a worker that can't
  connect, doesn't pick up Docker, or its kubeconfig.
