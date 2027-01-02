---
title: Concepts
description: Projects, servers, clusters, workers, stacks, playbooks, jobs, variables and roles, and how they fit together.
---

mylab has two programs. The **master** is the server that you use, through
its web UI, its API or `labctl`. It keeps everything in its database, runs
Ansible against your servers over SSH, and talks to the workers. A
**worker** runs on each of your servers. It connects out to the master,
reports how its host is doing, and runs what the master asks of it against
the server's container runtime, such as Docker Engine. The master never
talks to Docker itself.

To see it at work first, follow the
[First steps](../first-steps/before-you-start.md), from an empty server to a
running app.

## Projects

A **project** is a set of servers and what runs on them. It's the unit of
isolation: a project's servers, SSH keys, playbooks, registries, variables,
stacks and cluster belong to it alone, and nobody sees a project unless
they're one of its members, or an admin.

Each member holds one or more **roles** in the project, and each role is a
set of permissions, such as `servers.create` or `deployments.create`. Every
page of these docs says, under **Before you start**, which permissions its
tasks need. mylab comes with these project roles:

| Role | What it may do |
|---|---|
| `owner` | everything in the project, deleting it and managing its members included |
| `maintainer` | everything but deleting the project and managing its members: running commands on its servers included |
| `operator` | read everything, and run playbooks, deploy, read logs, open container sessions and write the project's notes |
| `viewer` | read the project's resources, alerts and notes, but not logs, nor the values of variables |

Admins may change these roles, except `owner`, and create others. An
**admin**, the platform role, acts as an owner in every project.

[Permissions in detail](#permissions-in-detail) says which ones amount to root
on the servers.

## Servers and SSH keys

A **server** is a host that the master reaches over SSH, with an address, a
port, a user and one of the project's **SSH keys**. The master either
generates a key, whose public key you add to the server, or imports one
that you paste. When you add a server, you check the fingerprint of its
host key, and the master pins it: should the server ever present another
key, the master refuses it until someone with `servers.update` accepts the
new one.

Each server has a **cluster role**, `manager` or `worker`, which says what
it is in the project's cluster. In a Kubernetes project, the web UI calls
them **Control plane** and **Agent**. A server of the role `database` is a
**database server**, in no cluster: the cluster's built-ins never target it,
and the cluster never expects it ([Servers](../provisioning/servers.md#database-servers)).

## The cluster

Each project has a **project type**, which says whether it has a **cluster**,
and which. It's chosen when the project is created, and never changes
([Projects](../administration/projects.md)):

| Project type | What the project deploys | Under Deployments |
|---|---|---|
| **Docker Swarm** (`swarm`) | **stacks**: Compose files | Stacks |
| **Kubernetes** (`kubernetes`) | **resources**: files of Kubernetes objects, into the project's **namespaces** | Namespaces and Resources |
| **Bare metal** (`bare-metal`) | nothing: its servers run containers with plain Docker, or host CI runners, each on its own, in no cluster | not shown |
| **Database** (`database`) | nothing: it holds database servers alone, in no cluster | not shown |

A project of one type has none of another's: a Kubernetes project has no
stacks, services or tasks, a bare-metal or a database project has nothing of
a cluster's, and their commands and endpoints refuse it with
`cluster_type_mismatch`. A bare-metal project's servers have **containers**
instead, which mylab lists, restarts, and reads the logs of, but never
creates ([A bare-metal project's containers](../monitoring/containers.md)),
and the project has the [CI jobs](../monitoring/ci-jobs.md) of its forges.

A Swarm is formed from the project's servers by the built-in playbook
`swarm-cluster`: the servers whose cluster role is `manager` become the
swarm's managers, and the others its workers
([Form a Swarm cluster](../guides/swarm-cluster.md)). The Swarm runs
**services**, and each service runs one or more **tasks**, its containers,
on the cluster's **nodes**. The Cluster page shows all of them live, as the
cluster answers: mylab keeps no copy of that state.

A Kubernetes cluster is **formed** by the built-in playbook `k3s-cluster`,
with k3s: the servers whose cluster role is `manager` become its control
plane, with embedded etcd, and the others its agents
([Form a Kubernetes cluster](../guides/k3s-cluster.md)). Or it's
**connected**: a cluster that exists already, made with kubeadm or RKE2, or
run by VKS, EKS, AKS or GKE, whose admin runs `labctl cluster connect`, and
mylab's workers then run inside it, as pods: mylab never touches its nodes,
and the project needs no server
([Connect an existing cluster](../guides/connect-a-cluster.md)). A project's
cluster source, formed or connected, is set when it's created.

A Kubernetes project's **namespaces** are the namespaces of its cluster
that mylab manages: it creates them in the cluster, and deletes them, with
everything in them. Its resources go in them, and the workers write only in
them; the cluster's other namespaces, such as `kube-system`, mylab only
reads ([Namespaces](../deployments/namespaces.md)).

Its **resources** are YAML files of one or more Kubernetes objects, such as
a Deployment and its Service, each named after its file, with revisions, as
a stack has. An object belongs to one resource, and a secret variable may be
referenced only in a Secret's `stringData`. A deploy applies a resource's
latest revision to the cluster, and prunes what the file no longer has, but
its volumes ([Resources](../deployments/resources.md)).

> [!NOTE]
> Kubernetes is supported, as Docker Swarm is: a Kubernetes project's cluster
> is formed or connected, its namespaces managed, its resources saved, deployed and
> refreshed, its cluster, logs and terminals read, and its
> [inventory](../monitoring/inventory.md) made, through the web UI, `labctl`
> and the API ([Deploy to Kubernetes](../guides/deploy-to-kubernetes.md)). In
> the web UI, its namespaces and resources are under **Deployments**, and its
> cluster, with its pods' logs and terminals, is its **Cluster** page.

## Workers

A worker is the agent that runs on each server, `mylab-worker`, under
systemd. It connects out to the master, so the master needs no access to
the servers' Docker. Through it, the master deploys stacks, reads the
cluster's state, follows logs and opens container sessions. The built-in
playbook `worker-install` installs and upgrades the workers
([Install and upgrade workers](../guides/worker-install.md)).

The worker needs no container runtime. It's the first thing on a server,
and uses what it finds: on a bare server, it reports the host's vitals
alone; once Docker is there, it serves the Swarm's commands too, or, in a
bare-metal project, those of the server's containers
([Workers](../provisioning/workers.md)).

## A new server, in order

1. **The server:** add it to the project, with its SSH key and its cluster
   role.
2. **The worker:** run `worker-install`, which installs the worker on the
   bare server.
3. **The cluster:** in a Swarm project, run `swarm-cluster`, which installs
   Docker, forms or joins the swarm, and gives the worker Docker. In a
   Kubernetes project, run [`k3s-cluster`](../guides/k3s-cluster.md), which
   installs k3s, forms or joins the cluster, and gives the workers on the
   control plane their credentials.

Then the project can deploy to it.

## Stacks and deployments

A **stack** is a Compose application, by its name: a Compose file that the
master deploys to the cluster as `docker stack deploy` does.

- Each change to the file saves a new **revision**, which never changes
  afterwards. An older revision can be restored.
- A **deployment** applies the latest revision to the cluster, or removes
  the stack from it. A preview shows what a deployment would change before
  it does.

[Stacks](../deployments/stacks.md) says how to write one, with variables,
secrets and `$$`.

## Playbooks and runs

A **playbook** is an Ansible playbook that the master runs against the
project's servers. There are three kinds:

- **The project's own,** which its members write.
- **The platform's,** which admins write once for every project, such as one
  that creates VMs at a provider.
- **Built-in ones,** which come with mylab: `swarm-cluster` and
  `worker-install`.

Each execution is a **run**, either applied or as a dry run, with its
output kept for later. [Which kind of playbook](../guides/playbooks.md)
says when to use which.

A **job** is a saved run with a schedule, such as a backup every night at
02:00 in its time zone: the master starts its run at those times, as the
job's owner, with their permissions as they are then
([Jobs](../provisioning/jobs.md)).

## Variables and registries

A **variable** is a named value, such as `DB_PASSWORD`, that stacks,
resources and playbooks reference by its name. A project has its own, and admins define
**platform variables** that every project can use. A project's own variable
wins over the platform's of the same name. A **secret** variable's value can
be written, but never read back, and is [masked](#masking) in the output
of runs and deployments.

A platform variable's **scope** may instead be **platform playbooks only**,
for a credential that no project may read, such as a cloud provider's token:
only the platform playbooks that name it in their platform-only variables
get it, and such a playbook takes all of its variables from the platform
alone, never the project's. For every project, it doesn't exist: no project
lists it, and a project's own playbook, stack, resource or server command
that references it is refused
([A credential for platform playbooks only](../admin/playbooks.md#a-credential-for-platform-playbooks-only)).

A changed variable reaches a stack only when the stack is deployed again:
[Change a variable](../deployments/stacks.md#change-a-variable).

A **registry** holds the credentials of a container registry, so that the
cluster can pull the project's private images.

### Masking

mylab masks secrets in the output that it stores, streams or shows, such as
that of runs, deployments and commands on servers, services' and pods'
logs, and company docs: a secret variable's value, the project's or the
platform's, shows as `[masked:NAME]`, a registry's password as
`[masked:registry]`, and an SSH key's private key as `[masked:ssh_key]`.
Masking catches a value:

- **as it is,** JSON-escaped, and URL-escaped;
- **each line** of 16 bytes or more of a value of several lines, such as a
  private key, as it is, but not in base64;
- **in base64,** standard or URL-safe, padded or not, alone or inside a
  longer encoded string, such as an `Authorization: Basic` header's
  `user:password`, a Kubernetes Secret's `data`, or a Docker config's
  `auth`. A character on either side of `[masked:NAME]` may stay, as it
  holds bits of what's around the value too;
- **in base64 broken into lines** of 76 or 64 characters, as `base64` and
  `openssl base64` print a value alone, such as
  `printf %s "$TOKEN" | base64` with a token of more than 57 bytes, in a
  command's output on servers. A run's output, where Ansible prints a
  task's output as JSON, and services' and pods' logs, which are masked
  line by line, don't catch it. Nor is a value masked inside a longer input
  broken into lines, such as `base64 config.env`, where a line break falls
  inside it;
- **JSON-escaped or in base64, then in base64 again,** as a docker-registry
  Secret's `.dockerconfigjson` holds a registry password, in its `password`
  and `auth` fields, for a value of up to 4 KiB.

Base64 of fewer than 8 characters isn't masked, as that would mangle
ordinary output, so a value of 6 bytes or fewer may show in base64. A secret
variable has at least 8 characters, so one of up to 4 KiB has every base64
form. A value of more than 4 KiB is masked in base64 only inside a string,
and broken into lines: printed alone, its last character and the padding
stay.

It doesn't catch a value of fewer than 4 bytes, a value in another
encoding, such as hex, or encoded again in another way, or a value that a
program changes: hashes, re-cases, splits, or a key whose line ends become
CRLF. A terminal in a container isn't masked.

Workers mask too, with the values that only they have, such as a Kubernetes
Secret's literal values: a worker older than its master may not mask those
in base64, so upgrade the workers along with the master. Masking is a safety
net, not a reason to print secrets: keep them out of output, as with
Ansible's `no_log: true`.

## Permissions in detail

The [table of roles](#projects) holds for an install that was upgraded too: when a release gives
these roles a new permission, the upgrade adds it to them, unless an admin
took away what it's the counterpart of, such as `stacks.create` for
`resources.create`. A role that an admin trimmed keeps that choice.

Some permissions are **root-equivalent**, and a refusal of one is in the
audit log: `servers.exec`, which runs commands on the project's servers as
root ([Run commands on servers](../guides/server-commands.md)),
`playbook_runs.execute`, `deployments.create` and `container_sessions.create`
among them. `owner` and `maintainer` hold `servers.exec`; `operator` and
`viewer` don't. A master installed before `servers.exec` existed gave it to
its `maintainer` role only if that role could still create playbooks and run
them, which runs any command as root already. Whatever the roles, the
project's `server_exec` setting can limit commands on servers to those that
don't run as root, or refuse them, and changing it takes `members.manage`.
In the web UI, **Server commands** shows in a project's side navigation only
for a holder of `servers.exec`, and the setting, in the project's
**Settings**, is a choice only for a holder of `members.manage`: the others
see it as it is.

`notes.read` reads a project's [notes](../guides/notes.md), which every
project role holds, and `notes.manage` writes them, which `owner`,
`maintainer` and `operator` hold: everyone who does work on the project. A
master installed before notes existed gave them to these roles too. The
platform's notes are the admins': `platform_notes.read` and
`platform_notes.manage`.

`alerts.checks.manage` creates and deletes a project's
[custom checks](../monitoring/alerts.md#custom-checks), which `owner` and
`maintainer` hold. A command check runs its command on the servers too, as
root unless it says otherwise, so it needs `servers.exec` as well. A master
installed before custom checks existed gave the permission to its
`maintainer` role if that role could still read the project's alerts.

## The audit log

Everything that changes something, and every refusal of a sensitive
action, writes an event to the **audit log**: who did it, when, and from
where. A project has its own log, and admins see the platform's, which has
every project's events.
