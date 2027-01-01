---
title: The cluster
description: A project's live cluster. A Swarm project's stacks, their services, and a service's drawer with its tasks, logs, terminals and restart; a Kubernetes project's resources, health, its nodes with their servers and metrics, every namespace, each namespace's workloads, Services, Ingresses and objects, a workload's pods, the addresses inside the cluster, what managed by mylab means, a pod, an object's YAML, the overview, and why Secrets never show.
---

A project's **cluster** is what runs on its servers: a Docker Swarm, or a
Kubernetes cluster that [`k3s-cluster`](../guides/k3s-cluster.md) formed.
mylab shows it live, as a worker of the project reads it: nothing is
stored, and nothing stored is ever shown instead. A bare-metal or a database
project has no cluster, and none of this: its endpoints answer `422
cluster_type_mismatch`. A bare-metal project has [Containers](containers.md)
instead, and its servers' metrics are on [its
overview](../administration/projects.md#the-servers-metrics), as every
project's are. A
[database server](../provisioning/servers.md#database-servers) is in no
cluster: the cluster's views, its nodes and their resources, leave it out.
In the web UI, it's **Monitoring → Cluster** in the project's side
navigation: one page, which a snapshot every 5 seconds refreshes. A Swarm
project's page has the cluster's resources, its stacks with their services,
and the nodes: [A Swarm project's cluster](#a-swarm-projects-cluster) says
how to read them, and where a service's logs and terminals are. A
Kubernetes project's page reads the same way: the cluster's resources, its
health, every namespace, as a stack is, with its workloads in a table, and
the nodes, which the sections from [Resources](#resources) on describe.

## Before you start

| To | You need |
|---|---|
| read the cluster, its nodes, its stacks, services and tasks, or its namespaces, pods and objects | `monitoring.read`, which every default project role has |
| see the nodes' vitals in the overview | `workers.read` too, which every default project role has |

In a Swarm project, a manager's worker answers: a worker of a server whose
cluster role is manager, which asks Docker. With none connected, the answer
is `503 cluster_unavailable`.

In a Kubernetes project, a worker with Kubernetes credentials answers: one on a
control-plane node, which `k3s-cluster` gives its kubeconfig. It answers
from its watch-based caches, so reading the cluster costs it nothing more
than keeping them. With no such worker connected, the answer is
`503 cluster_unavailable`.

## Resources

#### [Web UI](#tab/ui)

**Resources**, at the top of a Kubernetes project's Cluster page, has the
cluster's CPU, memory and storage, as a Swarm project's has: the totals of
what the node cards under **Nodes** show. Each node counts with its one
block of metrics, its worker's if you may read the workers, or else
metrics-server's. CPU is weighted by each node's cores, and memory is used
of total. Storage comes from the nodes' workers alone, each filesystem once
per device, so it's there only if you may read the workers, and after the
first snapshot, within 5 seconds of opening the page. The note under the
bars says what they cover, and how many nodes, such as **1 of 2 nodes**,
when a node has no metrics. When none has any, it says why.

#### [labctl](#tab/cli)

`labctl cluster watch` prints the overview's snapshots, each node with its
worker's vitals and metrics-server's figures ([The overview](#the-overview)):

```sh
labctl cluster watch --count 1 -o json
```

---

## The cluster's health

#### [Web UI](#tab/ui)

**Health**, after Resources on the Cluster page, shows the version, and
**Unsupported version** when mylab doesn't support it; the nodes ready of
all; the **API server**'s readiness and **etcd**'s, each Healthy, Failing,
with why, or Not readable, when the workers' role doesn't allow the check;
and each control-plane node, Ready or NotReady, with its etcd member.
**Not readable** says nothing of etcd: run `k3s-cluster` again, or
`labctl cluster connect` again for a connected cluster, which gives the
workers' role the rule. When the cluster can't answer, a notice says why in place of the
rest, and the page comes back with the next snapshot that it answers.

#### [labctl](#tab/cli)

```sh
labctl cluster get
```

---

```text
Type:             kubernetes
Version:          v1.37.3+k3s1
Supported:        yes
Ready:            yes
Nodes:            3
Nodes ready:      3
Nodes not ready:  0
Error:            -
Seen by:          vm-5
Observed:         2026-12-13 13:00:00Z
```

**Supported** says whether the version is one that mylab supports, 1.35 to
1.37. **Ready** is the API server's readiness, and **Error** its message when
it isn't ready. `-o json` adds the nodes under memory, disk or PID pressure,
the control-plane nodes, each with its etcd member's health where k3s gives
it, and etcd's own, the API server's `/readyz/etcd`, or null where it has
none. For a healthy etcd, it's `{"ok": true, "message": null}`:

```sh
labctl cluster get -o json | jq .etcd
```

A check that the workers' role doesn't allow isn't `ok`, and its message
starts with `forbidden: the workers' role doesn't allow /readyz/etcd`, and
says what to do: run `k3s-cluster` again, or `labctl cluster connect` again,
which give the role the rule.

## Nodes

#### [Web UI](#tab/ui)

**Nodes**, at the bottom of the Cluster page, has a card for each node: its
name, **Control plane** or **Agent**, **Ready**, and the conditions that
aren't as they should be, such as **NotReady**, with Kubernetes' message, a
pressure, or **Cordoned**. **Metrics** are one block, whose line says where
they come from: **From the worker**, the node's worker's CPU, memory and a
bar for each of its filesystems, labelled with its path, with its device
and type, such as `/` and a data disk at `/srv/data`, which the snapshots
bring, if you may read the workers; or else **From metrics-server**, its
CPU and memory, of the node's capacity. metrics-server has no storage, so
then the card says **No storage**, and why the worker's figures are
missing: the first snapshot, within 5 seconds of opening the page, a
worker that isn't connected, or a node that no server of the project
names. Without `workers.read`, the card has metrics-server's figures
alone. When neither has any, it says why. **Addresses** are the node's
Kubernetes addresses, each with its type, **Internal IP** first, then
**External IP** and **Hostname** where it has them; its **Pod range**,
from which a NetworkPolicy's rules for its traffic are written; and, if you
may read the workers, its host's interfaces, as the Swarm cluster's cards
have them, such as a VPN's, by which other machines reach it. Each has a
copy button. The card links to the node's server and worker.

#### [labctl](#tab/cli)

```sh
labctl node list
```

```text
NAME  READY  ROLES                     CPU  MEMORY      SERVER  WORKER  VERSION
vm-5  True   control-plane, etcd       180  1203453952  vm-5    yes     v1.37.3+k3s1
vm-6  True   control-plane, etcd       95   902148096   vm-6    yes     v1.37.3+k3s1
```

---

Each node shows its **server**: the project's server that the node's labels
`mylab.project_id` and `mylab.server_id` name, which `k3s-cluster` sets, and
that server's worker, connected or not. Host names never match a node to a
server. A node that no server names has no server, and no worker of the
project's, so it has no vitals: `-o json` says why, in `no_vitals`.

**CPU** and **memory** are metrics-server's: the node's usage, in
millicores and bytes. When metrics-server doesn't answer, they're empty, and
`labctl` says why. `-o json` has each node's roles, conditions, versions,
capacity, allocatable and taints, its `addresses`, each with its `type`,
and its pods' ranges, `pod_cidrs`, which are null from a worker older than
0.6.0-rc.2.dev.6: run `worker-install` again for them.

A node's storage is its worker's: every filesystem that it reports
([Disks](../provisioning/workers.md#disks)), which metrics-server doesn't
have:

```sh
labctl worker vitals vm-5 -o json | jq '.filesystems[] | {path, device, used, free}'
labctl cluster watch --count 1 -o json | jq '.nodes[] | {name, filesystems: [.vitals.filesystems[]?.path]}'
```

## Namespaces

#### [Web UI](#tab/ui)

**Namespaces**, on the Cluster page, lists every namespace, the managed ones
first, each with **Managed by mylab** or **Not managed**, and its status.
Every namespace starts closed: open one to see its workloads, pods and
objects ([A namespace's tree](#a-namespaces-tree)). Your browser remembers
the ones that you left open, for each project, until you close them: the
page is as you left it when you come back. Another browser doesn't know
them.

#### [labctl](#tab/cli)

```sh
labctl cluster namespaces
```

---

```text
NAME             MANAGED  PHASE   WORKLOADS  PODS  NOT READY
default          no       Active  0          0     0
kube-system      no       Active  5          7     0
shop             yes      Active  1          2     0
```

Every namespace of the cluster is listed, those that mylab doesn't manage
too, such as `kube-system`. **Managed** means that it's one of the project's
[namespaces](../deployments/namespaces.md): mylab created it, labelled it,
and lets its workers deploy into it. The others mylab only reads.

## A namespace's tree

#### [Web UI](#tab/ui)

Each namespace is a disclosure, as a Swarm project's stack is. Its summary
has its name, **Managed by mylab** or **Not managed**, and one status:
**Healthy** when all of its pods are ready, **Degraded** when some aren't,
**Down** when none is, **Empty** when it has no workloads and no pods, or
**Terminating** while Kubernetes deletes it. Open, it has a line of facts:
its **Workloads**, its **Pods**, with how many aren't ready, and the
**Resources** that manage its objects. Then its tables:

- **Its workloads,** a row each, by kind, then by name: the workload's
  name, its kind, its images, its **Pods**, ready of desired, such as
  **3 of 3**, a Job's completions, or a CronJob's active Jobs, its
  **Status**, **Healthy**, **Degraded**, **Down** or **Scaled to zero**,
  with the reason of its first pod that isn't ready, such as
  **CrashLoopBackOff**, or **Job**, with a CronJob's schedule, and its
  resource. **Logs**, at the end of the row, opens every pod's lines
  ([Logs and terminals](logs-and-terminals.md#a-workloads-logs)).
- **Services,** each with its type, its **Cluster IP** and its **DNS name**
  with each of its ports
  ([Addresses inside the cluster](#addresses-inside-the-cluster)), each
  with a copy button, its ports, how many pods it selects, **None** as a
  warning, and its resource.
- **Ingresses,** each with its class, its rules, host and path to Service
  and port, and its resource. A rule's host and path open the app in a new
  tab ([An Ingress's apps](#an-ingresss-apps)).
- **Other objects,** by kind, then by name, each linking to its YAML.
- **Pods of no workload,** as a workload's drawer lists its pods, each with
  its own **Logs**.

A workload's name opens its drawer, which lists **its pods** in a table:
each one's name, which opens its drawer, its status, such as
**ImagePullBackOff** or **CrashLoopBackOff** when it isn't ready, its ready
containers, restarts, node, IP, with a copy button, and age. A CronJob's
drawer lists **its Jobs** instead, each with its status, **Complete**,
**Failed** or **Running**, its completions and its age, and each opens its
own drawer, with its pods. On a phone, each table scrolls in its own box.

#### [labctl](#tab/cli)

One namespace's tree, or, without `--namespace`, every namespace's:

```sh
labctl cluster tree --namespace shop
labctl cluster tree
```

---

```text
shop (managed by mylab)
  Deployment whoami  2/2  [resource whoami]
    pod whoami-7c9d8f6b5-x2k4p  Running  1/1 ready  vm-5  10.42.0.12
    pod whoami-7c9d8f6b5-q8m2n  Running  1/1 ready  vm-6  10.42.1.7
  Service whoami  ClusterIP 10.43.207.55  80/TCP  [resource whoami]
    dns whoami.shop.svc.cluster.local:80
    pod whoami-7c9d8f6b5-x2k4p
    pod whoami-7c9d8f6b5-q8m2n
  Ingress whoami  [resource whoami]
    http://whoami.example.com/ -> whoami:80
  ConfigMap kube-root-ca.crt
```

The tree has, in this order:

- **The workloads:** each Deployment, StatefulSet, DaemonSet, Job, CronJob,
  and ReplicaSet without a Deployment, with its ready and desired pods, and
  **every one of its pods**. A Deployment's ReplicaSets are folded into it,
  and a CronJob's Jobs are under it. `-o json` adds each one's images and
  conditions.
- **The Services,** each with its type, its cluster IP, or `None` for a
  headless one, its ports, its DNS name in the cluster with each port, on a
  `dns` line, and the pods that its selector selects, which are under their
  workloads too.
- **The Ingresses,** each rule with the Service that it leads to, as the URL
  that opens it, `https://` or `http://`
  ([An Ingress's apps](#an-ingresss-apps)), or as its host and path when
  there's nothing to open. `-o json` adds each one's hosts and
  `tls_hosts`.
- **Every other object** of the namespace, by kind, but Secrets. The workers
  list them for every namespace at once, with one request per kind, and
  keep them for 30 seconds: they may be that old, while the workloads, pods,
  Services and Ingresses are current. Opening every namespace at once costs
  the cluster no more than opening one. A kind that the workers may not
  list, or that the cluster doesn't serve, is named in the tree with why: in
  the web UI, **The workers couldn't list N kinds**, and under `unlisted`
  with `-o json`.
- **The standalone pods,** which no workload owns.

An object that a [resource](../deployments/resources.md) deployed names it,
by its label `mylab.resource_id`; the others are **not managed by mylab**,
such as what `kubectl` or Helm put there. A namespace with very many pods or
objects is cut short, and the tree says so.

## An Ingress's apps

An Ingress is how an app in the cluster is reached from outside, by its
host. Each of its rules' host and path, with an arrow out of a box after
it, opens the app in a new tab, on the Cluster page and on the Ingress's
own page, and `labctl cluster tree`
prints it as that URL:

- **`https://`** when the Ingress's TLS serves the host: the host is in its
  `spec.tls[].hosts`, or a wildcard there, such as `*.example.com`, covers
  it, one label deep. The certificate is whatever the Ingress controller
  serves for it, such as Traefik's own when the TLS names no Secret.
- **`http://`** for any other host.
- **No link** for a rule without a host, or with a wildcard host such as
  `*.example.com`, which has no one address to open, and for a default
  backend. A worker older than 0.7.0-rc.1.dev.16 doesn't say which hosts TLS
  serves, so then its Ingresses' rules stay text, and `tls_hosts` is null,
  rather than a guess.

The link opens what the host resolves to from your machine: an
Ingress's host needs a DNS record, or a line in your hosts file, that
points at the cluster's nodes or its load balancer.

## Addresses inside the cluster

An app in the cluster calls another by its Service's name, and a
NetworkPolicy is written against the pods' addresses. The tree shows them:

| Address | Such as | What it is |
|---|---|---|
| A Service's **cluster IP** | `10.43.207.55` | The Service's virtual IP, which kube-proxy spreads over its ready pods. `None` for a headless Service (`clusterIP: None`), and for an `ExternalName`, which have none. |
| A Service's **DNS name** | `whoami.shop.svc.cluster.local:80` | `<service>.<namespace>.svc.<domain>`, with each of its ports. CoreDNS answers it with the cluster IP, or, for a headless Service, with its ready pods' IPs; an `ExternalName`'s is an alias of its external name. |
| A pod's **IP** | `10.42.0.12` | The pod's own address, from its node's pod range. A pod's drawer shows all of them: an IPv4 and an IPv6 one in a dual-stack cluster. A pod that's still pending has none yet. |

**The DNS name works only inside the cluster:** from a pod, which CoreDNS
answers. Your own machine, a server's shell, or a browser can't resolve
it, nor reach a cluster IP or a pod's IP, unless they're on the cluster's
network: from outside, an app is reached through an
[Ingress](../deployments/resources.md), or a NodePort or LoadBalancer
Service. Within a namespace, the Service's name alone, such as `whoami`,
resolves too, as the pods' DNS search list adds the rest.

A headless Service's name resolves to its pods' IPs, which nothing
translates, so its DNS names carry the pods' own ports, the Service's
target ports, where they're numbers, rather than its ports.

**The domain** is the cluster's, `cluster.local` unless it was set up
otherwise. The workers read it from CoreDNS's configuration, its
`kubernetes` zone, every 5 minutes; `labctl cluster tree -o json` has it as
`cluster_domain`. A worker that can't read it, such as in a cluster that runs
kube-dns, or one older than 0.6.0-rc.2.dev.21, leaves it out: the tree then
shows the names in `cluster.local`.

To check a name from inside the cluster, run a command in a pod of the
namespace, with an image that has `wget`, such as busybox's:

```sh
labctl exec pod/ticker-6d8f7c9b5-k2x4q --namespace shop -- wget -qO- http://whoami.shop.svc.cluster.local:80/
labctl exec pod/ticker-6d8f7c9b5-k2x4q --namespace shop -- nslookup whoami-headless.shop.svc.cluster.local
```

## A pod

#### [Web UI](#tab/ui)

Choose a pod's name in its workload's drawer, or under **Pods of no
workload** on the Cluster page: its drawer opens over the page,
and refreshes every 2 seconds. It shows the pod's phase, node, IPs, each
with a copy button, owners,
each linked, and resource; each init container and container, with its
state, restarts, image and the digest that runs, with **Copy**, and its last
end's reason and exit code; then the pod's events, the newest first. Each
container has **Logs**, **Previous logs** when it restarted, and **Terminal**
while it runs, in a namespace that mylab manages: elsewhere, the drawer says
why there's none. An init container has **Terminal** while it runs, as a
native sidecar does.
**YAML** shows the pod's.

#### [labctl](#tab/cli)

```sh
labctl pod get shop/whoami-7c9d8f6b5-x2k4p
```

---

It shows the pod's phase, node, with its server, and IPs; each container and
init container, with its image and **the digest that runs**, its state, its
restarts, and its previous end's reason and exit code; and the pod's
events, the newest first. `-o json` adds its conditions and its chain of
owners, such as its ReplicaSet, then their Deployment.

## An object's YAML

#### [Web UI](#tab/ui)

Choose an object of a namespace's **Other objects**, a Service's or an
Ingress's name, or **YAML** in a pod's or a workload's drawer. The page shows
the YAML, read-only, with **Copy**, and the resource that manages it. An
Ingress's page also has its **Rules**, whose hosts open the app, as on the
Cluster page.

#### [labctl](#tab/cli)

```sh
labctl object get Deployment.apps whoami --namespace shop
labctl object get Service whoami --namespace shop
labctl object get Ingress.networking.k8s.io whoami --namespace shop
```

---

The kind is `Kind.group`, or `Kind` alone for the core group, such as
`Service` and `ConfigMap`. The YAML is the API server's, without
`managedFields`, at the kind's preferred version, unless `--version` names
another.

## Pull latest image

A workload that a resource deployed, a Deployment, StatefulSet or
DaemonSet, runs the images that its file's tags named when it was deployed.
When a tag names a new image, as after a CI build that pushed it under the
same tag, a refresh makes the workload run it, without a new revision:

#### [Web UI](#tab/ui)

1. On the Cluster page, open the workload's namespace, and choose the
   workload's name: its drawer opens.
2. Choose **Pull latest image**. The page says what a refresh does.
3. Choose **Pull latest image**. The browser goes to the refresh's page,
   whose output follows it, or, when another deployment of the resource
   runs, back to the drawer, which says that the refresh waits for it.

#### [labctl](#tab/cli)

```sh
labctl workload refresh deployment/whoami --namespace shop --follow
```

---

A worker of the project asks each image's registry for the digest that its
tag names now, with the project's credentials for that registry, pins each
changed image as `image:tag@digest`, and waits for the rollout, as a deploy
does. Images that run their tags' digests already leave the workload
unchanged, and nothing rolls out. A refresh is a deployment of the
resource, with the action `refresh`, in `labctl deployment list <resource>`;
while another deployment of the resource runs, it waits for it.

The refresh owns the images that it pinned, as the field manager
`mylab-refresh`. The resource's next deploy applies its file again, with its
tags, and takes them back: a refresh is no change of the resource. A
workload that no resource deployed, such as CoreDNS in `kube-system`, is
refused with `workload_not_managed`.

A registry or a CI job can refresh the workload too, through its
[webhook](../administration/webhooks.md).

## Restart

A restart starts a workload's pods again, and changes nothing else of it:
for one that reads a file at start that changed, or one whose pods are
wedged but not failing. It needs `deployments.create`.

#### [Web UI](#tab/ui)

1. On the Cluster page, open the workload's namespace, and choose the
   workload's name: its drawer opens. Its actions are **Logs of all pods**,
   **Pull latest image**, **Restart** and **YAML**.
2. Choose **Restart**. The page says what a restart does.
3. Choose **Restart**. The browser goes to the restart's page, whose output
   follows it, or, when another deployment of the resource runs, back to
   the drawer, which says that the restart waits for it.

In a Swarm project, a service's drawer, from the project's **Cluster**
page, has **Logs**, **Terminal**, **Pull latest image** and **Restart**. Its
Restart page says how Swarm replaces the tasks: the service's update
config, its order, how many at a time, and the delay.

#### [labctl](#tab/cli)

A Kubernetes project's workload, and a Swarm project's service:

```sh
labctl workload restart deployment/whoami --namespace shop --follow
labctl service restart hello_web --follow
```

---

A workload's restart does what `kubectl rollout restart` does: it sets its
pod template's annotation `kubectl.kubernetes.io/restartedAt` to the time,
as the field manager `mylab-restart`, and waits for the rollout, as a
deploy does, which fails it, `rollout_failed`, when the new pods don't
come up. A deploy never sets that annotation, so the next deploy keeps it:
`labctl resource diff` shows no change, and the deploy doesn't restart the
pods again. A DaemonSet restarts on each of its nodes.

A Swarm service's restart does what `docker service update --force` does:
Swarm replaces its tasks as its `update_config` says, with `start-first` a
new task before the old one stops, and a global service's node by node.
Nothing else of the service changes, so `labctl stack diff` shows it
unchanged. Its new tasks are followed as a deploy's: a replica whose tasks
fail 3 times in a row fails the restart with `rollout_failed`.

A restart is a deployment of the stack, or of the resource, with the action
`restart`, in `labctl deployment list <stack|resource>` and the audit log;
while another deployment of it runs, it waits for it. A Deployment,
StatefulSet or service with 0 replicas has nothing to restart: that's
`409 nothing_to_restart`, and the drawer offers no Restart. A whole stack
isn't restarted at once: restart its services one by one.

## Why Secrets never show

mylab never reads a Secret's data: its workers' read role covers every kind
but Secrets, and a deploy's worker drops a Secret's values from everything
that the API server answers. So the tree leaves Secrets out, and
`labctl object get Secret …` is `404 not_found`, whether the Secret exists
or not, so that mylab never even confirms that one does. A
[resource's](../deployments/resources.md) Secrets are in its file, with
their values' references, never the values.

## The overview

```sh
labctl cluster watch
labctl cluster watch --count 1 -o json
```

The overview is what the web UI's Cluster page follows: a snapshot every 5
seconds, from the workers' caches, never a list of the whole cluster. A
Kubernetes project's snapshot has the cluster's health, the nodes, each
with its worker's vitals and metrics-server's figures, and every namespace
with its counts of workloads, pods and pods that aren't ready. When the
cluster can't answer, the snapshot says why, and never repeats what an
earlier one said. The workers of the project's database servers are apart,
in `database_workers`. A bare-metal or a database project's snapshot has its
servers' workers, with their vitals, and nothing of a cluster.

## A Swarm project's cluster

A Swarm project's Cluster page has three sections. **Resources**, for those
who may read the workers, has the cluster's CPU, memory and storage, over
the connected workers that reported their vitals. **Stacks** has the stacks
and their services, which the sections below describe. **Nodes** has a card
for each node, with its role, **Leader**, **Manager** or **Worker**, its
state when it isn't ready and active, such as **Down** or **Draining**, its
worker's vitals and addresses, and links to its server and its worker. The
page says when, and by which worker, it was observed. `labctl cluster get`
shows the swarm's health: whether more than half of its managers are
reachable, its nodes that are ready, and its leader.

### Stacks

#### [Web UI](#tab/ui)

**Stacks** has a disclosure for each stack in the cluster, with its name and
its health. Every stack starts closed: open one to see what's in it. Your
browser remembers the ones that you left open, for each project, until you
close them: the page is as you left it when you come back. Another browser
doesn't know them. Inside are its **Services**, its **Replicas**, such as
**1 of 1 running**, and its **Definition**: the project's stack of its name,
which links to its page, or **None in the project**. Then comes the table of
its services ([A stack's services](#a-stacks-services)). **No stack** holds
the services of no stack. When no manager's worker answers, a notice says
why in place of the stacks.

#### [labctl](#tab/cli)

```sh
labctl cluster stacks
```

---

```text
NAME   HEALTH  RUNNING  DESIRED  SERVICES  DEFINITION
hello  ok      1        1        1         01a299e3-1191-777b-8135-18f5b67b35c9
```

Every stack in the cluster is listed, whether the project defines it or not:
the label that Docker gives a stack's services, networks, configs and
secrets names it, so a stack that `docker stack deploy` made shows too,
without a definition. A stack of which only networks, configs or secrets are
left is listed, empty; a removed one isn't. A stack's health is its worst
service's; a stack without a service left is `empty`, **Empty** in the web
UI. **RUNNING** and **DESIRED** add up its services' tasks, counted as each
service's are ([A stack's services](#a-stacks-services)). **DEFINITION** is
the ID of the project's stack of its name.

### A stack's services

#### [Web UI](#tab/ui)

A stack's table has a row for each of its services: **Service**, its name,
which opens its drawer ([A service](#a-service)); **Image**; **Mode**, such
as **Replicated** or **Global**; **Replicas**, its running tasks of those
desired, such as **1 of 1 running**, or a job's completed ones; **Health**;
and **Update**, its latest update's state, such as **Updating**,
**Completed**, **Paused** or **Rolled back**, or **—** when it was never
updated. The row ends with **Logs**, which opens the service's logs, for
those who may read them
([Logs and terminals](logs-and-terminals.md#a-services-logs)). On a phone,
the table scrolls sideways in its box.

#### [labctl](#tab/cli)

Every service, or one stack's:

```sh
labctl service list
labctl stack services hello
```

---

```text
NAME       STACK  HEALTH  RUNNING  DESIRED  IMAGE                         ID
hello_web  hello  ok      1        1        registry:5000/whoami:v1.12.0  jd6h4auouelpqx2yr24tk2s8x
```

Every service of the cluster is listed, by name. Its health is `ok` when
its desired tasks run, `down` when none does, `degraded` in between,
`scaled_to_zero` when none is desired, and `job` for a job: in the web UI,
**Healthy**, **Down**, **Degraded**, **Scaled to zero** and **Job**. `-o
json` adds the ports that each one publishes, and its networks: which ports
of the cluster are taken, and which networks a stack can join.

**A running task** is one that runs, and that Swarm means to run. A task
that Swarm stops, as an update does to replace it, no longer counts, though
it may run on for up to its `stop_grace_period`, 10 seconds by default,
while `docker service ls` still counts it. **A paused update** keeps a
service from being `ok`, however many of its tasks run: it's `degraded`, or
`down` when none runs. Swarm pauses an update or a rollback when a new task
fails, as the default `failure_action: pause` of `update_config` says, and
leaves the service as it is until someone acts. So a failed update of a
service of two replicas, with the default `order: stop-first`, shows
`degraded` with 1 of 2 running, and one with `order: start-first` shows
`degraded` with 2 of 2. The update's message says why
([A service](#a-service)): deploy a fixed revision, or restore one that
worked ([Troubleshooting](../operations/troubleshooting.md)).

### A service

#### [Web UI](#tab/ui)

Open the service's stack on the Cluster page, and choose the service's name:
its drawer opens over the page, and refreshes every 2 seconds. Under the
name are the service's actions, each for those who may use it: **Logs** and
**Terminal** ([Logs and terminals](logs-and-terminals.md#a-services-logs)),
**Pull latest image** ([Webhooks](../administration/webhooks.md)) and
**Restart** ([Restart](#restart)). The drawer shows the service's alerts,
when it has any; its **Health**, **Replicas**, **Update**, with Docker's
message, **Mode** and **Stack**; its **Image**, with the digest that runs
and a copy button, and its **Previous image**, which a rollback returns to;
its **Ports**, **Networks**, **Configs**, **Secrets**, **Mounts**,
**Environment**, its variables' names, never their values, **Command**,
**Arguments** and **Constraints**; its **Tasks**
([A service's tasks](#a-services-tasks)); and its **Webhook**.

#### [labctl](#tab/cli)

```sh
labctl service get hello_web
```

---

```text
Name:            hello_web
ID:              jd6h4auouelpqx2yr24tk2s8x
Stack:           hello
Health:          ok
Mode:            replicated
Running:         1
Desired:         1
Image:           registry:5000/whoami:v1.12.0
Digest:          sha256:fb8458a97e9695115b0367e5ecf2a1a72de48b306acccccd01455b46334d2300
Networks:        hello_default
Update:          -
Update message:  -
Updated:         2026-12-23 09:02:55Z
```

**Update** is the state of the service's latest update, and **Update
message** Docker's message about it. After an update that failed and
paused, **Health** is `degraded`, **Update** `paused`, and **Update
message** says which task failed, such as `update paused due to failure or
early termination of task pg1ld59jifv949779plv4g40z`: `labctl service
tasks hello_web --history` shows that task's error, such as `failed to
resolve reference "registry:5000/whoami:v9": registry:5000/whoami:v9: not
found` for an image that doesn't exist.

`-o json` adds the rest of its spec: its ports, configs, secrets, mounts,
environment variables' names, never their values, command, arguments,
labels and constraints, with the command, the arguments and the labels
masked with the project's and the platform's secret values.

### A service's tasks

#### [Web UI](#tab/ui)

**Tasks**, in the service's drawer, lists its current tasks, by slot, then
the newest first, or a global service's by node: each one's name, such as
**hello_web.1**, with the task's short ID below it, which its log lines
show too, and whose tooltip has the task's whole ID and its container's
short ID; its **State**,
such as **Running** or **Failed**, with the state that Swarm wants for it
when that differs, such as **Desired: shutdown**; its **Image**'s digest,
with **Old image** when that isn't the service's; its **Node**; **Since**,
when its state last changed; and its **Message**, or its error, such as
`task: non-zero exit (2)`. **With finished** adds the tasks that ended,
which the cluster still keeps, such as a crashed container's, and
**Current** leaves them out. A running task has **Terminal**, which opens a
terminal in its container.

#### [labctl](#tab/cli)

```sh
labctl service tasks hello_web
labctl service tasks hello_web --history
```

---

```text
ID                         SLOT  NODE  DESIRED   STATE    EXIT  ERROR                    UPDATED
rdta9qja9eotfmob29uysgix4  1     vm-2  running   running  0     -                        2026-12-23 09:03:01Z
5bhwd8mlmg1pzt8wcp7uz8xon  1     vm-1  shutdown  failed   2     task: non-zero exit (2)  2026-12-23 09:02:56Z
```

`--history` adds the tasks that ended, which the cluster still keeps: their
**EXIT** codes and **ERROR**s say how their containers ended, and
[A crashed task's logs](logs-and-terminals.md#a-crashed-tasks-logs) shows
their lines. The tasks come by slot, then the newest first, whichever node
each ran on, so a slot's task that runs comes before the ones that it
replaced; a global service's come by node, by its host name, then the
newest first. A task's **ID** is what `labctl exec --task` takes, and what
`labctl logs --tasks` starts each of its lines with; the web UI shows its
first 12 characters.

## Related

- [Webhooks](../administration/webhooks.md): a workload's refresh when its
  image is pushed.
- [Resources](../deployments/resources.md#a-resources-deployments): a
  resource's deployments, its restarts among them.
- [Logs and terminals](logs-and-terminals.md): a service's, a pod's or a
  workload's logs, and terminals in a service's or a pod's container.
- [Stacks](../deployments/stacks.md): what deploys a Swarm project's
  services.
- [Namespaces](../deployments/namespaces.md): the ones that mylab manages.
- [Resources](../deployments/resources.md): what deploys the objects of the
  tree.
- [Troubleshooting](../operations/troubleshooting.md): metrics-server not
  answering.
