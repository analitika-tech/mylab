---
title: Connect an existing cluster
description: Connect a Kubernetes cluster that exists already, made with kubeadm or RKE2, or run by VKS, EKS, AKS or GKE, to a project, with myLab's worker running inside it; connect it again after an upgrade, and disconnect it.
---

A Kubernetes project's cluster is **formed** by myLab, with
[`k3s-cluster`](k3s-cluster.md) on the project's servers, or **connected**:
a cluster that exists already, made with kubeadm or RKE2, or run by a
platform such as VKS, EKS, AKS or GKE. A connected project then works as a
formed one does: [namespaces](../deployments/namespaces.md),
[resources](../deployments/resources.md) and their deploys, the
[cluster's views](../monitoring/cluster.md), [logs and
terminals](../monitoring/logs-and-terminals.md), and refreshes.

## Connect, or form

| | Formed | Connected |
|---|---|---|
| The cluster | k3s, on the project's servers | any conformant cluster, of the versions that myLab supports |
| Its nodes | myLab forms, joins and upgrades them, over SSH | never touched: the cluster's own tools manage them |
| The servers | the nodes, which myLab reaches over SSH | none needed |
| myLab's workers | on the servers, as a service | inside the cluster, as a StatefulSet |
| Who sets it up | someone with `playbook_runs.execute` | the cluster's admin, with their own kubeconfig |

Connect a cluster when it exists already, or when a platform replaces its
nodes, as VKS's Supervisor does on every upgrade: myLab must not manage
them over SSH.

**What myLab installs in the cluster:** its worker, and nothing else. In the
namespace `mylab-system`, its ServiceAccount, its state Secrets, its join
token's Secret, and a StatefulSet of two pods; and three cluster roles, as
`k3s-cluster` gives the workers of a formed cluster: one that reads
everything but Secrets, one that creates and deletes the namespaces that
myLab manages, and one that writes only in them. It installs no ingress
controller, storage class or metrics-server: the
[inventory](../monitoring/inventory.md) says what a resource needs that the
cluster hasn't.

## Before you start

- A Kubernetes project whose cluster source is **connected**, which is set
  when the project is created, and never changes
  ([Projects](../administration/projects.md)).
- `join_tokens.manage` in the project, and `labctl`
  ([labctl](../cli/usage.md)).
- A kubeconfig of the cluster that may create namespaces, cluster roles and
  their bindings: a cluster admin's. It stays on your machine.
- The cluster's pods reach the master's URL for workers, which an
  administrator of myLab knows (`MYLAB_WORKER_URL`), through the cluster's
  egress and DNS.
- The cluster pulls the worker's image, which the master names, of its own
  version: from GitHub's container registry,
  `ghcr.io/analitika-tech/mylab/worker`, or a mirror that
  `MYLAB_WORKER_IMAGE` names ([Configuration](../operations/configuration.md)).

## Connect it

#### [Web UI](#tab/ui)

1. **Create project**, and choose **Connect an existing Kubernetes
   cluster**.
2. The project's **Overview** shows the command to run, with **Copy**, until
   a worker connects. Run it with your kubeconfig, as on the labctl tab.
3. Once the workers connect, the **Overview** shows them, and the cluster's
   version.

#### [labctl](#tab/cli)

```sh
labctl project create shop --cluster-type kubernetes --cluster-source connected
labctl cluster connect --project shop --kubeconfig ~/.kube/config
labctl worker list --project shop
```

`--kube-context` picks the kubeconfig's context, and `--replicas` how many
workers run, 2 by default. When a private CA issued the master's
certificate, `--ca-file` gives it to the workers.

---

The master mints a join token, which works for a day; `labctl` applies the
manifests with your kubeconfig, which never reaches the master; and the
workers register with the token, each pod once, and keep their credentials
in their own Secrets, which only they may read. Within a minute,
`labctl worker list` shows them connected, with `in_cluster`.

**No servers:** a connected project needs none. Its nodes appear in
`labctl node list` without a server, and without vitals, which a host's
worker reports. Where you want a node's vitals, on a kubeadm or RKE2 node
that myLab can reach over SSH, add it as a server and
[install its worker](worker-install.md): it reports the host, and has no
Kubernetes credentials. No built-in forms, joins or upgrades a connected
cluster's nodes: `k3s-cluster` refuses the project.

## Review the manifests first

For a review, or GitOps, `--output yaml` prints the manifests instead of
applying them:

```sh
labctl cluster connect --project shop --kubeconfig ~/.kube/config -o yaml > mylab-worker.yaml
```

They hold the join token, which works for a day: keep the file as a secret,
and apply it within that day. `labctl` still reads the cluster's API
resources, to build the read role, and changes nothing in the cluster.

## Connect it again

Run `labctl cluster connect` again **after upgrading myLab**, so that the
workers follow the master's version, and **after installing an operator**,
whose custom resources the read role then names. The read role,
`mylab-worker-read`, is k3s-cluster's: get, list and watch on everything that
the cluster serves but Secrets, and get on the API server's health checks,
`/readyz` and `/readyz/*`, and no other non-resource URL; a cluster connected
before myLab 0.2.1 gets those when it's connected again. With
`--cluster-scoped`, it builds the cluster role again too
([below](#let-the-workers-change-cluster-scoped-objects)). It updates the manifests,
builds the read role again from the cluster's resources, binds the
worker's role again in the namespaces that the project manages, which a
disconnect unbound, and changes nothing else: the workers keep their
credentials. With another
`--replicas`, it runs as many workers.

## Let the workers change cluster-scoped objects

By default, the workers write nothing outside the namespaces that myLab
manages. A project may deploy cluster-scoped objects, such as an operator's
CRDs or a ClusterRole, of the kinds that a myLab admin allows it
([Cluster-scoped objects and CRDs](../deployments/resources.md#cluster-scoped-objects-and-crds)),
but on a connected cluster, only once **the cluster's admin opts in**:

```sh
labctl cluster connect --project shop --kubeconfig ~/.kube/config --cluster-scoped
```

It adds the ClusterRole `mylab-worker-cluster`, and its binding to the
workers' ServiceAccount: every verb of a deploy on each cluster-scoped
resource that the cluster serves now, but namespaces, and bind and escalate
on ClusterRoles, which a ClusterRole that a project deploys needs.

> [!WARNING]
> That amounts to the cluster's admin: a worker that may create
> ClusterRoleBindings and escalate ClusterRoles may give itself any
> permission. myLab's deploys change only the kinds that a myLab admin allows
> the project, as Argo CD's controller, which is cluster-admin, deploys only
> what an AppProject allows. Opt in only where you'd give myLab that.

Without it, a deploy of a resource with a cluster-scoped object is refused
before it starts, `409 cluster_scoped_not_permitted`, and its preview fails
the object, both naming `--cluster-scoped`. A connect without the flag takes
the role back, should an earlier one have given it; a disconnect deletes it
with the rest. The role names the kinds that the cluster serves when you
connect: connect again, with the flag, after installing an operator whose
cluster-scoped kinds a project deploys.

## Disconnect it

```sh
labctl cluster disconnect --project shop --kubeconfig ~/.kube/config
```

The master revokes the workers inside the cluster, and your kubeconfig
deletes `mylab-system`, the worker's cluster roles and their bindings, and
its RoleBindings in the namespaces that myLab manages. Those namespaces stay,
with what runs in them. `--delete-namespaces`, with `--confirm` and the
project's name, deletes them too, with everything in them.

The project keeps its namespaces and resources: connect the cluster again to
manage them, or to delete them, which a project needs before it's deleted.

Kubernetes deletes `mylab-system` in the background, and refuses new objects
in it meanwhile: a `labctl cluster connect` right after a disconnect waits for
it to be gone, up to 2 minutes, before it applies anything.

## Notes per distribution

- **kubeadm:** it brings no metrics-server, ingress controller or storage
  class. Without metrics-server, the nodes have no CPU and memory figures; an
  Ingress or a PVC that names a class that the cluster hasn't isn't served,
  which the inventory says (`ingress_class_missing`,
  `storage_class_missing`).
- **RKE2:** its CIS profile enforces Pod Security's restricted profile in
  every namespace but its own. The worker's pods meet it. A resource's pods
  may not: `labctl resource diff` shows Pod Security's refusals before a
  deploy.
- **VKS (vSphere Kubernetes Service):** the admin's step runs with
  `kubectl vsphere login`'s kubeconfig, whose token expires within hours:
  the workers use their own ServiceAccount's, which doesn't. VKS enforces
  Pod Security too; its load balancers are NSX's or Avi's, and its storage
  classes vSphere's.
- **EKS, AKS and GKE:** the admin's kubeconfig runs the cloud's CLI as an
  exec plugin, on your machine. The workers reach the master through the
  cluster's egress: a private cluster needs a NAT gateway, or a route to the
  master's network.

## Related

- [Form a Kubernetes cluster](k3s-cluster.md), with k3s on the project's
  servers.
- [Deploy to Kubernetes](deploy-to-kubernetes.md).
- [Upgrade](../operations/upgrade.md).
