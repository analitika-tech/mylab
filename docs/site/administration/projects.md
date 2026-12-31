---
title: Projects
description: Create a project, with its project type, Docker Swarm, Kubernetes, bare metal or database, and its cluster, formed by mylab or connected, which never change; change its name, its description, whether commands run on its servers and the cluster-scoped kinds that a Kubernetes project may deploy; and delete it.
---

A **project** is a set of servers and what runs on them, with one cluster, or none: its
**project type** says which.
Only its members see it, and admins. A project's settings are under
**Administration → Settings** in its side navigation.

## Before you start

| To | You need |
|---|---|
| create a project | `projects.create`, a platform permission that the `admin` and `project-creator` roles have |
| see it | a role in it, or `admin` |
| change its name and description | `project.update` in it |
| change whether commands run on its servers, `server_exec` | `project.update` and `members.manage` in it, which `owner` has, and `maintainer` doesn't |
| change a Kubernetes project's cluster-scoped kinds, `cluster_kinds` | `project.update` in it, and the `admin` role |
| delete it | `project.delete` in it, which only `owner` has |

Whoever creates a project becomes its owner.

## The fields

| Field | What it is | Rules |
|---|---|---|
| Name | what the project is called | 1 to 100 characters. Two projects may share a name |
| Description | what it's for, in Markdown | optional, up to 10,000 characters |
| Project type, `cluster_type` | `swarm`, Docker Swarm, the default; `kubernetes`, Kubernetes; `bare-metal`, bare metal; or `database`, database | set at creation, and never changed |
| Cluster source | `formed`, the default: mylab forms the cluster on the project's servers; or `connected`, a Kubernetes cluster that exists already, whose admin connects it ([Connect an existing cluster](../guides/connect-a-cluster.md)). A project of a type without a cluster is `formed`, and has nothing to form | set at creation, and never changed |
| Server commands, `server_exec` | whether its members with `servers.exec` run commands on its servers: `on`, the default; `reads`, only as the SSH user; `off`, none ([Run commands on servers](../guides/server-commands.md#the-projects-setting)) | changed with `members.manage` too |
| Cluster kinds, `cluster_kinds` | the cluster-scoped kinds that a Kubernetes project's resources may hold, such as `apiextensions.k8s.io/CustomResourceDefinition`, as an Argo CD AppProject's `clusterResourceWhitelist` ([Cluster-scoped objects and CRDs](../deployments/resources.md#cluster-scoped-objects-and-crds)) | none by default; changed by an admin alone |

The project type decides what the project has and deploys:

- **A Swarm project** has stacks, under **Deployments → Stacks**, and the
  Swarm's services and tasks on its Cluster page.
  [`swarm-cluster`](../guides/swarm-cluster.md) forms its cluster.
- **A Kubernetes project** has namespaces and resources, files of Kubernetes
  objects, such as a Deployment and its Service, under **Deployments →
  Namespaces** and **Deployments → Resources**.
  [`k3s-cluster`](../guides/k3s-cluster.md) forms its cluster. It has no
  stacks, services or tasks: their endpoints answer `422
  cluster_type_mismatch`, and their pages aren't in its side navigation. Its
  cluster role `manager` is a control-plane node, and `worker` an agent.
- **A bare-metal project** has servers that run containers with plain
  Docker, each on its own, in no cluster. mylab lists [their
  containers](../monitoring/containers.md), under **Monitoring →
  Containers**, reads their logs, restarts one and opens a terminal in one,
  but never creates one. [Run one Docker host as a bare-metal
  project](../guides/docker-host.md) is the whole path.
- **A database project** has [database
  servers](../provisioning/servers.md#database-servers) alone, in no cluster.
  [`postgres-server`](../guides/postgres-server.md) runs on them.

A bare-metal project's servers may host CI runners too. Its [CI
jobs](../monitoring/ci-jobs.md), under **Monitoring → CI jobs**, show what the
runners of GitHub and Forgejo do. No other type has them.

A bare-metal and a database project have no Cluster page, stacks,
namespaces, resources or webhooks: they aren't in the side navigation, and
their endpoints answer `422 cluster_type_mismatch`, or an empty list. A
database project has no container sessions either; a bare-metal project has
those of its servers' containers. Servers, workers, playbooks and runs, jobs, variables,
alerts, notes and the inventory work as in any project.

A Swarm project's side navigation never shows Namespaces or Resources,
and their pages are "Page not found" there.

> [!NOTE]
> A Kubernetes project's whole path works through the web UI, `labctl` and
> the API, from a bare server to a deployed resource
> ([Deploy to Kubernetes](../guides/deploy-to-kubernetes.md)), and its
> [inventory](../monitoring/inventory.md) describes it. Its
> [cluster](../monitoring/cluster.md) is its **Cluster** page.

> [!NOTE]
> A database project holds database servers alone: a new server gets the role
> `database`, and no other is accepted. In a bare-metal project, mylab
> manages the servers, with playbooks, server commands, vitals and alerts,
> and shows their containers, but doesn't create, start, stop, change or
> delete them, and deploys nothing there
> ([A bare-metal project's containers](../monitoring/containers.md)).

## Create a project

#### [Web UI](#tab/ui)

1. On **Projects**, choose **Create project**.
2. Give it a **Name**, and a **Description** if you like.
3. Under **Project type**, choose **Docker Swarm**, **Kubernetes**, whose
   cluster `k3s-cluster` forms with k3s, **Connect an existing Kubernetes
   cluster**, **Bare metal** or **Database**, each with a line on what the
   project is for. It can't change afterwards.
4. Choose **Create project**. The browser goes to the new project's
   overview, which shows its type. A bare-metal or a database project's
   overview lists the first steps until it has a server. A connected cluster's overview
   shows the command that connects it, with **Copy**, until a worker inside
   it connects ([Connect an existing cluster](../guides/connect-a-cluster.md)).

#### [labctl](#tab/cli)

A Swarm project, a Kubernetes project, a project for an existing
Kubernetes cluster, a bare-metal project and a database project. `project
get` shows the project type and the cluster's source, such as **Type:
kubernetes** and **Source: formed**:

```sh
labctl project create payments --description "The payments team"
labctl project create shop --cluster-type kubernetes
labctl project create ext --cluster-type kubernetes --cluster-source connected
labctl project create runners --cluster-type bare-metal
labctl project create data --cluster-type database
labctl project get shop
```

`labctl project use shop` makes it the context's default project, which the
next commands use without `--project`.

---

## The servers' metrics

A project's overview shows how its servers are doing, whatever the project's
type, once it has a server. It takes `monitoring.read` and `workers.read`,
which every default project role has.

#### [Web UI](#tab/ui)

Open the project's **Overview**. A snapshot every 5 seconds refreshes both
parts:

- **Resources** has the CPU, memory and storage of all the servers together.
  The note under the bars says how many servers they cover, such as **2 of 3
  servers**, when one hasn't reported.
- **Servers** has a card for each server: whether its worker is
  **Connected**, its CPU and memory, a bar for each
  [filesystem](../provisioning/workers.md), and its addresses. A server
  without a worker says so: [install it](../guides/worker-install.md).

In a Swarm or a Kubernetes project, they count the [database
servers](../provisioning/servers.md#database-servers) too, which the
[Cluster](../monitoring/cluster.md) page leaves out. A connected cluster has
no servers, so its overview shows its nodes instead.

#### [labctl](#tab/cli)

`cluster watch` prints the same snapshots, in a project without a cluster
too, and `worker vitals` one server's:

```sh
labctl cluster watch --count 1 --project runners
labctl worker vitals vm-1 --project runners
```

---

## Change a project

The name and the description change; the project type and the cluster source don't: a
request that tries is refused with `cluster_type_immutable`.

#### [Web UI](#tab/ui)

Open **Administration → Settings**, change **Name** or **Description**, and
choose **Save**. **Project type** shows the type, which can't change.
**Server commands** is radio buttons for a holder of `members.manage`: **On**,
**Only as the SSH user** or **Off**. Others see it as it is. A Kubernetes
project's **Cluster-scoped kinds** are a field for an admin, one kind a line,
`group/Kind`, or `Kind` alone for the core group, with **Save kinds**; others
see them, and that only an admin changes them.

#### [labctl](#tab/cli)

The cluster-scoped kinds are an admin's to change:

```sh
labctl project update shop --description "The shop's cluster"
labctl project update shop --server-exec reads
labctl project update shop --cluster-kinds apiextensions.k8s.io/CustomResourceDefinition
```

---

## Delete a project

Deleting a project deletes everything that it owns in mylab: its servers,
keys, registries, variables, playbooks, runs, workers and deployments. It
doesn't touch the servers themselves. It's refused while a run is in
progress, and while a Kubernetes project has
[namespaces](../deployments/namespaces.md), which hold what runs in its
cluster: delete them first.

#### [Web UI](#tab/ui)

Open **Administration → Settings**, choose **Delete project**, type the
project's name to confirm, and choose **Delete project**.

#### [labctl](#tab/cli)

```sh
labctl project delete shop --confirm shop
```

---

## When it's refused

| Code | Why |
|---|---|
| `cluster_type_unsupported` | the project type isn't `swarm`, `kubernetes`, `bare-metal` or `database` |
| `validation_failed` on `cluster_source` | `connected` is for Kubernetes alone: a Swarm is always formed, and a bare-metal or a database project has no cluster |
| `cluster_type_immutable` | a change to the project type |
| `cluster_type_mismatch` | an endpoint of another project type, such as the stacks' in a Kubernetes project, a cluster's, such as its nodes', in a project without one, or the servers' containers or the CI jobs in a project that isn't bare metal |
| `confirmation_mismatch` | the confirmation isn't the project's name |
| `permission_denied` on `cluster_kinds` | a change of the cluster kinds by anyone but an admin |
| `validation_failed` on `cluster_kinds` | a kind that isn't one, a Namespace, or kinds for a project that isn't Kubernetes |
| `project_has_namespaces` | a Kubernetes project that has namespaces: delete them first |

## Related

- [CI jobs](../monitoring/ci-jobs.md) of a bare-metal project.
- [Concepts](../getting-started/concepts.md): projects, clusters and what
  each type has.
- [A bare-metal project's containers](../monitoring/containers.md).
- [Using labctl](../cli/usage.md): `--cluster-type`, and the refusals.
