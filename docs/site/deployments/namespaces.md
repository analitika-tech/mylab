---
title: Namespaces
description: A Kubernetes project's namespaces, which myLab creates and deletes in its cluster, and the only ones that it manages; create, list, change and delete them, and what deleting one removes.
---

A Kubernetes project's **namespaces** are the namespaces of its cluster
that myLab manages. myLab creates them in the cluster, and deletes them from
it: the project's resources go in them, and the workers write only in them.
The cluster's other namespaces, such as `kube-system`, myLab only reads.
In the web UI, they're under **Deployments → Namespaces** in a Kubernetes
project's side navigation.

## Before you start

| To | You need |
|---|---|
| list and read the namespaces | `namespaces.read`, which every default project role has |
| create, change and delete them | `namespaces.manage`, which `maintainer` and `owner` have. It's sensitive: deleting a namespace deletes everything in it |

The project is a Kubernetes project, whose cluster
[`k3s-cluster`](../guides/k3s-cluster.md) has formed, with a control-plane
node's worker connected: creating and deleting a namespace go through it. A
Swarm project has no namespaces: its requests answer `422
cluster_type_mismatch`.

## The fields

| Field | What it is | Rules |
|---|---|---|
| Name | the namespace's name in the cluster | a DNS label: 1 to 63 lower-case letters, digits and hyphens, starting with a letter and ending with a letter or a digit. Unique in the project, and never changed. `default`, `mylab-system` and those that start with `kube-` are Kubernetes' or myLab's own |
| Description | what it's for, in Markdown | optional, up to 10,000 characters |
| In cluster | whether the cluster has the namespace, as a worker last saw it | `false` once it's gone from the cluster; `null` when no worker could say |
| Resources | the project's resources that use the namespace | they keep it from being deleted |

In the cluster, a namespace of myLab's has the labels
`app.kubernetes.io/managed-by: mylab`, `mylab.project_id` and
`mylab.namespace_id`, and the RoleBinding `mylab-worker`, which binds the
workers' role `mylab-worker-manage` there: the workers may create and change
objects in it, and in no other namespace.

## Create a namespace

myLab asks a worker to create the namespace in the cluster, with its labels
and the RoleBinding, and saves it once the cluster has it. A cluster that no
worker can reach saves nothing.

#### [Web UI](#tab/ui)

1. Open **Namespaces**, and choose **Create namespace**.
2. Give it a **Name**, and a **Description** if you like.
3. Choose **Create namespace**. The button says **Creating…** while a
   worker creates it in the cluster, then the browser goes to the
   namespace's page, whose **Cluster** says **In the cluster**.

A name that's refused says why under **Name**.

#### [labctl](#tab/cli)

Once a worker created it in the cluster, `namespace get` shows **In
cluster: yes**:

```sh
labctl namespace create shop --description "The shop"
labctl namespace get shop
```

---

A namespace that the cluster already has without myLab's labels is refused
with `namespace_exists`: myLab doesn't take one over. Choose another name.

## List and read the namespaces

#### [Web UI](#tab/ui)

**Namespaces** lists the project's namespaces, with their descriptions,
whether the cluster has each one, **In the cluster**, **Not in the
cluster**, or **Unknown** when no worker could say, and the resources that
use it, each linked to its page. A namespace's page shows the same, with
when it was created and changed, and its ID.

#### [labctl](#tab/cli)

```sh
labctl namespace list
labctl namespace get shop -o json | jq '{in_cluster, resources}'
```

A namespace is named by its name or its ID.

---

## Change a namespace

Only the description changes: the name is the namespace's in the cluster.

#### [Web UI](#tab/ui)

Open the namespace's page, change **Description**, and choose **Save
description**.

#### [labctl](#tab/cli)

```sh
labctl namespace update shop --description "The shop, in production"
```

---

## Delete a namespace

> [!WARNING]
> Deleting a namespace deletes **everything in it** from the cluster: its
> workloads, its Services, its ConfigMaps, and its persistent volume claims,
> with their data. It can't be undone.

So the deletion needs the namespace's name typed in, and a namespace that a
resource uses can't be deleted: delete the resource first. myLab asks a
worker to delete the namespace, waits until it's gone from the cluster, at
most 5 minutes, and then deletes it from myLab. A namespace that's already
gone from the cluster is deleted at once.

#### [Web UI](#tab/ui)

1. Open the namespace's page, and choose **Delete namespace**.
2. The next page says what goes. Type the namespace's name to confirm.
3. Choose **Delete namespace**. The button says **Deleting…** until the
   cluster has deleted it, then the browser goes to **Namespaces**.

A namespace that resources use lists them, each linked to its page: delete
them first.

#### [labctl](#tab/cli)

```sh
labctl namespace delete shop --confirm shop
```

---

A namespace whose content takes longer than 5 minutes to go, such as one
with a finalizer that nothing removes, answers `504 worker_timeout`, whose
message says what it waits for. It stays in myLab, still being deleted in
the cluster: delete it again later, which waits for it again.

A project with namespaces can't be deleted: delete its namespaces first.

## When it's refused

| Code | Why |
|---|---|
| `validation_failed` on `name` | the name isn't a DNS label |
| `namespace_name_reserved` | `default`, `mylab-system`, or a name that starts with `kube-` |
| `namespace_name_taken` | the project has a namespace with the name |
| `namespace_exists` | the cluster has a namespace of the name that myLab doesn't manage, or that's another of its own |
| `namespace_in_use` | a [resource](resources.md)'s latest revision has objects in the namespace, which the errors list: delete it first |
| `confirmation_mismatch` | the confirmation isn't the namespace's name |
| `cluster_unavailable` | no worker of the project can reach the cluster: run `k3s-cluster`, or check the control-plane nodes' workers |
| `cluster_forbidden` | the workers' credentials don't allow it: run `k3s-cluster` again |
| `project_has_namespaces` | deleting a project that has namespaces: delete them first |
| `cluster_type_mismatch` | a Swarm project, which has no namespaces |

## Related

- [Form a Kubernetes cluster](../guides/k3s-cluster.md): the cluster, and the
  workers' credentials.
- [Workers](../provisioning/workers.md#on-a-kubernetes-node): what the
  workers serve on a Kubernetes node.
- [Projects](../administration/projects.md): a project's cluster type.
