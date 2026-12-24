---
title: Form a Kubernetes cluster
description: Form a Kubernetes project's cluster with k3s on its servers, with the built-in playbook k3s-cluster, keep it in line with them, upgrade it, and give the workers their credentials.
---

`k3s-cluster` is a built-in playbook: it comes with myLab, and every
Kubernetes project can run it. It forms the project's Kubernetes cluster
with [k3s](https://k3s.io) on the project's servers, or brings the cluster
up to date with them.

## When to run it

- **Once the workers are installed,** to form the cluster: add the servers,
  [install the workers](worker-install.md) on them, then run `k3s-cluster`.
- **After adding a server,** once its worker is installed, to join it.
- **To upgrade k3s,** with another `k3s_version`.
- **To give the workers new credentials,** with `rotate_worker_credentials`.
- **To check the cluster,** as a dry run, which checks the hosts and the
  network, and says what it would change.

Running it again changes nothing that's already as it should be, so it's
safe to run whenever you're unsure.

## What it does

1. **It checks every host** of the run, every server of the project but the
   [database servers](../provisioning/servers.md#database-servers), which
   are in no cluster and which it never targets: systemd, cgroup v2, an x86_64 or aarch64
   processor, no Docker Swarm active, no other Kubernetes, and no node whose
   server's cluster role has changed. And the control plane: at least one
   server whose cluster role is `manager`, and an odd number of them.
2. **It checks the network** between the servers, with each server's
   address: a temporary listener on each, and a probe of every path, in
   parallel.
3. **It changes nothing while a check fails,** and lists every problem at
   once.
4. **It downloads k3s** of `k3s_version` from k3s's GitHub release, for the
   server's processor, and checks its SHA-256 against the sums that the
   release publishes. A sum that doesn't match fails the run.
5. **It forms the cluster:** the first server whose cluster role is
   `manager`, by name, starts the control plane, with embedded etcd, unless
   a control-plane node runs already. The other control-plane nodes join it
   one at a time, then the agents. Each node is labelled with
   `mylab.server_id` and `mylab.project_id`.
6. **It gives the workers their credentials** ([below](#the-workers-credentials)),
   and restarts each control-plane node's worker, which finds its
   kubeconfig.
7. **It verifies,** with the worker's credentials, that every server is a
   Ready node, and what those credentials may do. Then the master waits
   until those workers have reconnected.

The servers whose cluster role is `manager` become **control-plane nodes**,
k3s servers, which the web UI calls **Control plane**, and the others
**agents**. k3s's own components stay on: CoreDNS, Traefik, ServiceLB,
local-path-provisioner and metrics-server.

## How many control-plane nodes

| Control-plane nodes | Survives the loss of |
|---|---|
| 1 | none: embedded etcd on one node |
| 3 | one |
| 5 | two |

etcd needs a majority of the control-plane nodes, so an even number survives
no more than one fewer: the run refuses 2 or 4, before anything changes.

## Before you start

- **Permissions:** `playbook_runs.execute` in the project, and
  `playbook_runs.read` to follow the run. The `operator`, `maintainer` and
  `owner` roles have both.
- **The project** is a Kubernetes project, with its servers added and their
  host keys pinned, and its workers installed with
  [`worker-install`](worker-install.md). A server without a worker is formed
  all the same, and its worker gets its credentials at the next run.
- **Root:** the playbook runs its tasks as root (`become`), so each server's
  SSH user is root, or may use `sudo` without a password.
- **Internet:** each server downloads k3s, and the images of its components.
- **The network,** between the servers:

  | Port | From | To |
  |---|---|---|
  | 6443/tcp | every node | every control-plane node |
  | 10250/tcp | every node | every node |
  | 8472/udp, flannel's VXLAN | every node | every node |
  | 2379-2380/tcp, etcd | every control-plane node | every control-plane node |

  The run checks them, and doesn't open them.

## Run it

#### [Web UI](#tab/ui)

1. In the project, open **Playbooks**, then **Built-in playbooks**, and
   choose **k3s cluster**.
2. Choose **Run playbook**.
3. Leave the mode on **Dry run: check, and show what would change** for a
   first look: it runs the checks, and says for each server what the run
   would do.
4. Leave every server unchecked to target them all.
5. Leave **k3s_version** as it is, and **rotate_worker_credentials**
   unchecked.
6. Choose **Start run**, then, when the dry run has succeeded, choose **Run
   playbook** again with **Apply: make the changes**.

#### [labctl](#tab/cli)

The dry run, then the run, once the dry run has succeeded. `builtin-playbook
get` shows the playbook's parameters, and the playbook:

```sh
labctl run k3s-cluster --builtin --check --follow
labctl run k3s-cluster --builtin --follow
labctl builtin-playbook get k3s-cluster
```

With `--follow`, `labctl` exits with 0 when the run succeeded, 1 when it
failed and 2 when it was cancelled.

---

## Check that it worked

The run's output ends with the Verify lines, then the master's line for
each server's worker:

```text
Verify, with the worker's credentials:
vm-5: a Ready node
vm-6: a Ready node
the worker may list pods: yes, list Secrets: no, create Deployments outside myLab's namespaces: no
vm-5: the worker is connected, with its kubeconfig
vm-6: the worker is connected; an agent's worker has no kubeconfig
```

#### [Web UI](#tab/ui)

Open the run's page, under **Runs**: its status is **Succeeded**, and its
output ends with the lines above. **Workers** lists each server's worker,
connected.

#### [labctl](#tab/cli)

```sh
labctl playbook-run list
labctl worker list
```

---

## Parameters

| Parameter | Type | Default | What it does |
|---|---|---|---|
| `k3s_version` | string | `v1.37.3+k3s1` | the k3s release to install, or to upgrade the nodes to |
| `rotate_worker_credentials` | bool | `false` | replaces the workers' ServiceAccount and token, and their kubeconfigs |

Give a parameter from a file, or from stdin:

```sh
echo 'k3s_version: v1.37.3+k3s1' | labctl run k3s-cluster --builtin --extra-vars-file - --follow
```

`labctl`'s `-e` sets text, which a bool parameter refuses: give
`rotate_worker_credentials: true` with `--extra-vars-file`.

## Upgrade k3s

Run it with another `k3s_version`. Each node whose k3s differs gets the new
binary, then the nodes restart **one at a time**, the control-plane nodes
first, and each waits until it's Ready with the new version before the next.
A release of myLab that changes the default `k3s_version` upgrades the
cluster at its next run.

## The supported Kubernetes versions

The workers talk to the cluster with one version of the Kubernetes client,
1.37, so they support clusters of **Kubernetes 1.35 to 1.37**. The default
`k3s_version` is one of them. Each worker's facts say its cluster's version,
and whether it's supported: the worker's page, and `labctl worker get`, warn
about one that isn't. Such a worker still serves the cluster, but some of
what it reads may be missing: upgrade myLab, or k3s, to a supported version.

## The workers' credentials

The run creates, in the cluster:

- the namespace `mylab-system`, the ServiceAccount `mylab-worker`, and its
  token;
- **`mylab-worker-read`,** a ClusterRole bound cluster-wide: get, list and
  watch on every resource that the cluster serves, **except Secrets**. RBAC
  can't deny, so it lists the core API group's resources one by one, and
  every other group by name, from the cluster's discovery at each run: a
  run picks up new API groups and CRDs. It also grants get on two of the API
  server's non-resource URLs, `/readyz` and `/readyz/*`, its health checks,
  such as etcd's, and on no other, such as `/metrics`, `/debug` or `/logs`.
  A cluster formed before myLab 0.2.1 gets them when `k3s-cluster` runs
  again, which changes the role in place;
- **`mylab-worker-manage`,** every verb on every resource, bound only in the
  [namespaces](../deployments/namespaces.md) that myLab manages, so the
  worker writes nowhere else, and deploys only there;
- **`mylab-worker-namespaces`,** which lets the worker create, list and
  delete namespaces, and bind `mylab-worker-manage` in them, and no other
  role;
- **`mylab-worker-cluster`,** a ClusterRole bound cluster-wide, which a
  formed cluster gets by default, since myLab owns it (a connected cluster
  only when its admin opts in, with `labctl cluster connect
  --cluster-scoped`): every verb of a deploy on each cluster-scoped resource
  that the cluster serves, but namespaces, from its discovery at each run,
  and bind and escalate on ClusterRoles. Which of them a project's resources
  may hold, its
  [allowed kinds](../deployments/resources.md#cluster-scoped-objects-and-crds)
  decide, on the master: none, until an admin allows some. Run `k3s-cluster`
  again after installing an operator whose cluster-scoped kinds a project
  deploys; a cluster formed before myLab 0.3.0 gets the role then too.

With it, the workers of the control-plane nodes serve the cluster to the
master: its health, its nodes, namespaces and objects, pods and their logs
([Workers](../provisioning/workers.md#on-a-kubernetes-node)).

On each control-plane node with a worker, it writes the worker's kubeconfig,
`/var/lib/mylab-worker/kubeconfig`, mode 0600, which only the worker reads,
and which points at `https://127.0.0.1:6443`. It's written only where it's
missing, or with `rotate_worker_credentials`. It never leaves the server:
the master holds no credentials of the cluster.

**Rotating** replaces the ServiceAccount, which invalidates the old token,
rewrites every control-plane node's kubeconfig, and restarts the workers.

The join token, which the nodes join the cluster with, never appears in the
run's output: a failed join shows k3s's error with it replaced by
`[token]`.

## When it goes wrong

| What the run says | What to do |
|---|---|
| `the control plane's embedded etcd needs a majority of them` | give 1, 3 or 5 servers the cluster role `manager` |
| `the nodes can't reach each other on the ports that k3s needs`, then the blocked paths | open each path that it lists, such as `vm-6 -> vm-5 (10.0.0.15) 6443/tcp: timed out`, in the servers' firewalls, then run again |
| `8472/udp: not checked, since k3s holds the port already` | not a failure: on a node that runs k3s already, flannel holds the port |
| `it's in a Docker Swarm` | run `docker swarm leave` on it, or use another server |
| `another Kubernetes is installed` | use a server without another Kubernetes, or uninstall it first |
| `k3s-cluster doesn't change a node's role` | give the server its cluster role back, or uninstall k3s from the host first |
| `database_server`: `<server> is a database server, in no cluster` | leave it out of the run: a database server is in no cluster, and the run forms the cluster of the others |
| `database_server`: `the project's servers are all database servers` | add a server whose cluster role is `manager`, or give one that role |
| `k3s didn't join the cluster of …`, with k3s's error | the error says why, with the token hidden; usually a firewall, or a clock that's far off |
| `has no myLab worker` | not a failure: run [`worker-install`](worker-install.md), then `k3s-cluster` again |

The run is refused before it starts in a Swarm project
(`builtin_cluster_type_mismatch`): Swarm projects run
[`swarm-cluster`](swarm-cluster.md). It's refused in a project whose cluster
is connected too (`builtin_cluster_source_mismatch`): myLab never forms,
joins or upgrades a connected cluster's nodes
([Connect an existing cluster](connect-a-cluster.md)).

## Related

- [Install and upgrade workers](worker-install.md), the step before.
- [Projects](../administration/projects.md): a project's cluster type.
- [Runs](../provisioning/runs.md): following, cancelling and reading runs.
