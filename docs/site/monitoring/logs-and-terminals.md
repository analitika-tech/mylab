---
title: Logs and terminals
description: Both kinds of cluster's logs and terminals. A Swarm service's logs, live, from a given time, of its crashed tasks and as a download, and terminals in its containers; a Kubernetes pod's logs, also of a previous container, a workload's across its pods, and terminals in a pod's container, only in the namespaces that mylab manages; each terminal recorded as a container session.
---

A project's containers write logs, and run commands, and mylab reads both
through a worker of the project. In a Swarm project, a manager's worker asks
Docker for a service's logs, and the worker of a container's node runs its
terminal; in a Kubernetes project, a worker asks the cluster's API server for
both. Nothing that a log or a terminal shows is stored. In the web UI, both
open from the project's [Cluster](cluster.md) page: a Swarm service's logs
from **Logs** in its row, or from its drawer, and its terminals from its
drawer; a pod's from its drawer, and a Kubernetes workload's logs from
**Logs** in its row there, or from its drawer. The first sections below are
a Swarm project's, from [A service's logs](#a-services-logs); then a
Kubernetes project's, from [A pod's logs](#a-pods-logs).

A bare-metal project has no cluster: its containers' logs and terminals open
from its Containers page, and [A bare-metal project's
containers](containers.md) says how. Their [container
sessions](#container-sessions) are as the others.

## Before you start

| To | You need |
|---|---|
| read a service's, a pod's or a workload's logs | `logs.read`, which `owner`, `maintainer` and `operator` have |
| open a terminal in a service's or a pod's container | `container_sessions.create`, which `owner`, `maintainer` and `operator` have |
| open one by its workload, with `labctl exec deployment/<name>` | `monitoring.read` too, which the same roles have |
| see and end everyone's terminals | `container_sessions.manage`, which `owner` and `maintainer` have |

In a Swarm project, a manager's worker serves a service's logs: a worker of
a server whose cluster role is manager. Without one connected, the answer is
`503 cluster_unavailable`. A terminal runs on the worker of its container's
node, so a node whose worker isn't connected has none, `503
worker_unavailable`.

In a Kubernetes project, a worker with Kubernetes credentials serves both: one on a
control-plane node, which [`k3s-cluster`](../guides/k3s-cluster.md) gives its
kubeconfig. The API server reaches every node, so any such worker serves any
pod. With none connected, the answer is `503 cluster_unavailable`.

Find the services on the Cluster page, or with `labctl service list`; and
the pods with `labctl cluster tree --namespace shop`, which lists each
workload's pods ([The cluster](cluster.md)).

## A service's logs

#### [Web UI](#tab/ui)

1. On the Cluster page, under **Stacks**, open the service's stack, and
   choose **Logs** in the service's row; or choose the service's name, then
   **Logs** under the name, in its drawer: both open the same page. It shows
   the latest 200 lines of each of the service's tasks, and follows the new
   ones.
2. Change **Lines**, **Since**, **Until**, **Follow** or **Streams**, and
   choose **Show logs**: the view is a link. **Pause**, **Resume** and
   **Scroll to end** control the viewer.

Each line shows its time, its stream, `out` or `err`, its task's short ID,
and its text. **The service** goes back to its drawer.

#### [labctl](#tab/cli)

```sh
labctl logs hello_web
labctl logs hello_web --tail 3
labctl logs hello_web --follow --since 10m
labctl logs hello_web --tail 20 --until 2026-12-24T09:30:00Z
```

---

`labctl logs` prints the service's latest lines, 200 unless `--tail` says
otherwise, from `--since` and until `--until` when they're given, each an
RFC 3339 time or a duration such as `10m`. `--follow` prints the new lines
too, until Ctrl-C, for at most 4 hours. What the service wrote to stderr goes
to stderr, and `--stream stdout` or `--stream stderr` keeps one of them.
`--timestamps` starts each line with its time, and `--tasks` with its task's
ID.

**The tail counts each task's lines,** as Docker's does: `--tail 3` prints
the latest 3 lines of each task whose lines the cluster keeps, finished
tasks' too. A line longer than 16 KiB counts as a line for each 16 KiB of
it, as Docker cuts it. With **Until** or `--until`, the lines are the
latest ones before then: `--tail 20 --until 2026-12-24T09:30:00Z` prints
each task's last 20 lines before 09:30, whatever came after. To find them,
mylab reads each task's lines up to then, and holds at most 8 MiB of them:
a large tail of long lines leaves the earliest out, with a warning that
says how many. Once the time of `--until` has passed, `--follow` and
**Follow** have nothing more to show, and the logs end.

The lines are masked, as a pod's are: each secret variable's value of the
project, and the platform's, shows as `[masked:NAME]`, and a registry's
password as `[masked:registry]`, in base64 too, but not in base64 broken
into lines, since each line is masked alone
([Masking](../getting-started/concepts.md#masking)). A user may have 5 log
streams open at once, followed or downloads, across projects.

Docker gets each node's part of the logs from that node. A stream that
doesn't follow always ends: a node's part that doesn't come within 20
seconds, as after the node crashed, is left out. `labctl` then prints
`warning: <why>` on stderr, naming the node, and the page says **Some logs
are missing.** When mylab reads a node's part from that node's own worker
instead, the warning says so, and the page says **Some lines come from a
node's worker.** [Troubleshooting](../operations/troubleshooting.md) says
what to do about a node that Docker keeps calling unavailable.

## A crashed task's logs

When a service's container exits, as in a crash loop, Swarm replaces its
task with a new one, in a new container. The service's logs keep the lines
of the tasks that ended, as long as the cluster keeps those tasks, so a
crashed container's last lines are among them, under its task's ID:

#### [Web UI](#tab/ui)

In the service's drawer, choose **With finished**, above **Tasks**: the
tasks that ended show too, each with its state, such as **Failed**, its node,
and its error, such as `task: non-zero exit (2)`, after the task that
replaced it in its slot. Each task shows its short ID below its name. On the
service's logs' page, each line shows its task's short ID, the same, which
sets a crashed task's lines apart from its replacement's.

#### [labctl](#tab/cli)

```sh
labctl service tasks hello_web --history
labctl logs hello_web --tasks --timestamps --since 1h
```

---

`--history` adds the tasks that ended, which the cluster still keeps, with
their exit codes and errors, each slot's newest first. `--tasks` starts each
line with its task's ID, the one that `labctl service tasks` lists. The
lines of several tasks don't
always come in the order of their times: `--timestamps` shows when each one
was written. A service's logs have no `--previous`: they're every task's at
once.

## Downloading a service's logs

#### [Web UI](#tab/ui)

On the service's logs' page, choose **Download as text**: the lines that the
page's filter selects, without following. With **Lines** empty, that's every
line that the cluster has.

#### [labctl](#tab/cli)

```sh
labctl logs hello_web --download > hello_web.log
```

---

`--download` prints every line that the cluster has, unless `--tail`,
`--since` or `--until` says otherwise, from both streams unless `--stream`
names one, a line each, as `<time> <stream> <task> <text>`. A download never
follows, lasts 10 minutes at most, and stops at the master's
`MYLAB_LOG_DOWNLOAD_MAX_BYTES`, 256 MiB by default, with a last line that
says so. It's masked as the logs are, and a node's part that it doesn't have
is the line `[mylab] warning: <why>`.

## A terminal in a service's container

#### [Web UI](#tab/ui)

1. On the Cluster page, open the service's stack, and choose the service's
   name: its drawer opens.
2. Choose **Terminal**, under the service's name, for a container of one of
   its running tasks; or **Terminal** in a running task's row, under
   **Tasks**, for that task's container. The page opens a session with
   `/bin/sh`; **Command** runs another, and **Open terminal** opens it.
3. Leaving the page ends the session; **Reconnect** opens a new one.

A task's terminal says which node the container is on. **The service** goes
back to the drawer.

#### [labctl](#tab/cli)

A shell:

```sh
labctl exec hello_web
```

A command:

```sh
labctl exec hello_web -- cat /etc/hosts
labctl exec hello_web --task <task> -- sh -c 'exit 7'
labctl exec hello_web --user nobody --workdir /tmp -- id
```

---

`labctl exec` runs a command in a running container of the service, `/bin/sh`
without one, as it is, never through a shell, with a TTY when `labctl`'s
stdin is a terminal, unless `--no-tty` says otherwise. Without `--task`, the
container is the running task's of the lowest slot, or, for a global
service, the one on the first node by host name; `--task` names another
task, by an ID that `labctl service tasks` lists. It exits with the command's
exit code, or with 3 when the session ends in another way. The command runs
as the container's user, in its working directory, unless `--user` or
`--workdir` says otherwise.

A program that the image doesn't have ends the session with Docker's
message, such as `exec: "/bin/sh": stat /bin/sh: no such file or
directory`, and the exit code 127: many images, such as distroless ones, and
those built from `scratch`, have no shell at all. A terminal is a
[container session](#container-sessions).

## A pod's logs

#### [Web UI](#tab/ui)

1. On the Cluster page, open the pod's namespace, and choose the pod's
   workload, then the pod's name in the workload's drawer; or, for a pod of
   no workload, its name under **Pods of no workload**. The pod's drawer
   opens.
2. Choose **Logs** under the container. The page follows the container's
   lines, 200 at first. A pod of no workload also has **Logs** in its row
   on the Cluster page, which opens its first container's.
3. Change **Container**, when the pod has several, **Lines**, **Since** or
   **Follow**, and choose **Show logs**: the view is a link. **Pause**,
   **Resume** and **Scroll to end** control the viewer.

#### [labctl](#tab/cli)

```sh
labctl logs pod/whoami-7d46d56549-zcv26 --namespace shop
labctl logs pod/whoami-7d46d56549-zcv26 --namespace shop --follow --since 10m
labctl logs pod/ticker-5b8c7d9f4-q2w8r --namespace shop -c ticker --timestamps
```

---

`labctl logs` prints a container's latest lines, 200 unless `--tail` says
otherwise, from `--since` when it's given, an RFC 3339 time or a duration
such as `10m`. `--follow` prints the new lines too, until Ctrl-C, for at
most 4 hours. `--timestamps` starts each line with its time.

A pod of several containers needs `-c`, or `--container`: without it, the
answer is `422 container_required`, which names them. Kubernetes keeps a
container's stdout and stderr as one log, so it all goes to stdout.

The lines are masked: each secret variable's value of the project, and
the platform's, shows as `[masked:NAME]`, in base64 too, as a Secret's
`data` holds it, but not in base64 broken into lines, since each line is
masked alone ([Masking](../getting-started/concepts.md#masking)). A user
may have 5 log streams open at once, followed or downloads, across projects.

## A crashed container's logs

When a container restarts, as in a crash loop, its log starts again.
`--previous` prints the log of the container before, which the kubelet keeps
until the next restart:

#### [Web UI](#tab/ui)

In the pod's drawer, choose **Previous logs** under the container, which a
container that restarted has; or check **Previous container** on its logs'
page. The previous container's log never follows: it ended.

#### [labctl](#tab/cli)

```sh
labctl logs pod/ticker-5b8c7d9f4-q2w8r --namespace shop -c ticker --previous
```

---

`labctl pod get shop/<pod>` shows each container's restarts, and how the
last one ended.

## A workload's logs

#### [Web UI](#tab/ui)

On the Cluster page, open the workload's namespace, and choose **Logs** at
the end of the workload's row; or choose the workload's name, then **Logs of
all pods** in its drawer: both open the same page. Each line shows its pod
and container; **Container** keeps one container's lines.

#### [labctl](#tab/cli)

```sh
labctl logs deployment/whoami --namespace shop --follow
labctl logs statefulset/db --namespace shop -c postgres --since 1h
```

---

A workload's logs are every one of its pods' at once: a Deployment's,
StatefulSet's, DaemonSet's, ReplicaSet's, Job's or CronJob's, each line
after its `<pod>/<container>`. Every app container's lines come, or only
those of the one that `-c`, or **Container**, names. With `--follow`, the pods that start, as a rollout's
or a crashed pod's replacement, join as the worker's cache sees them; a pod
whose log can't be read, as one that went, is left out while the others go
on. mylab follows 50 of a workload's pods at most.

An init container's log, the one to read when a pod doesn't start, comes
only when it's named, a native sidecar's too, one with
`restartPolicy: Always`:

```sh
labctl logs deployment/forgejo --namespace shop -c wait
```

A name that neither a pod nor the workload's pod template has is refused
with `422 validation_failed`, which lists the template's containers. An
empty answer means that the container hasn't started or logged anything, or
that the workload has no pods, as when it's scaled to 0.

## Downloads

#### [Web UI](#tab/ui)

On a pod's logs' page, choose **Download as text**, with the page's filter,
without following. A workload's logs have no download.

#### [labctl](#tab/cli)

```sh
labctl logs pod/whoami-7d46d56549-zcv26 --namespace shop --download > whoami.log
```

---

`--download` prints everything that the cluster keeps for the container,
unless `--tail` or `--since` says otherwise, a line each, as
`<pod>/<container> <text>`, after each line's time with `--timestamps`. A
download never follows, lasts 10 minutes at most, and stops at the master's
`MYLAB_LOG_DOWNLOAD_MAX_BYTES`, 256 MiB by default, with a last line that
says so. It's masked as the logs are, and `--previous` downloads the
previous container's.

## Terminals

#### [Web UI](#tab/ui)

1. On the Cluster page, open the pod's namespace, and choose the pod's
   workload, then the pod's name in the workload's drawer, or the pod's name
   under **Pods of no workload**: the pod's drawer opens.
2. Choose **Terminal** under a running container, or under a running init
   container. The page opens a session with `/bin/sh`; **Command** runs
   another, and **Open terminal** opens it.
3. Leaving the page ends the session; **Reconnect** opens a new one.

A pod of a namespace that mylab doesn't manage, such as `kube-system`, has no
**Terminal**, and its drawer says why.

#### [labctl](#tab/cli)

A shell:

```sh
labctl exec pod/whoami-7d46d56549-zcv26 --namespace shop
```

A command, in one of the pod's containers:

```sh
labctl exec pod/ticker-5b8c7d9f4-q2w8r --namespace shop -c ticker -- cat /etc/hosts
labctl exec pod/ticker-5b8c7d9f4-q2w8r --namespace shop -c ticker -- sh -c 'exit 7'
labctl exec pod/forgejo-6f9c8d7b5-k3m2x --namespace shop -c wait --no-tty -- sh -c 'cat > /data/dump.sql' < dump.sql
labctl exec pod/forgejo-6f9c8d7b5-k3m2x --namespace shop -c wait -- touch /data/.ready
```

In a workload's ready pod, without looking up the pod's name:

```sh
labctl exec deployment/web --namespace shop -- ./manage migrate
```

---

`labctl exec` runs a command in a running container of the pod, `/bin/sh`
without one, as it is, never through a shell, with a TTY when `labctl`'s
stdin is a terminal. It exits with the command's exit code, or with 3 when
the session ends in another way. The command runs as the container's user,
in its working directory: a pod's terminal has no `--user` or `--workdir`.
A pod of several containers needs `-c`. A program that the image doesn't
have ends the session with `validation_failed: the command can't start in
the container`, and the container runtime's reason: many images, such as
distroless ones, have no shell at all.

With `deployment/<name>`, `statefulset/<name>` or `daemonset/<name>`, the
command runs in one pod of the workload: the first by name that's ready and
isn't being deleted. `labctl` prints that pod's name on stderr, so a script
that reads the command's output gets the output alone. A workload without a
ready pod is refused; for a pod that isn't ready, such as one in `Init`, name
it as `pod/<pod>`. If the pod goes away before the terminal opens, nothing
ran, and `labctl` says to run the command again. Finding the pod takes
`monitoring.read`, which `pod/<pod>` doesn't.

`-c` names an init container too, while it runs, as `kubectl exec -c` does:
a native sidecar, one with `restartPolicy: Always`, or one that holds the
pod in `Init`, such as one that waits for data before the app's first
start, `until [ -f /data/.ready ]; do sleep 5; done`. Pipe the data in with
`--no-tty`, then create the file that it waits for: the pod goes on to its
app containers. An init container that has ended, as a container that
hasn't started yet, is `409 container_not_running`; a name that the pod
hasn't, `404 container_not_found`. Without `-c`, the terminal opens in the
pod's only app container, never in an init container. A terminal is a
[container session](#container-sessions).

### Only in namespaces that mylab manages

A terminal opens only in a [namespace](../deployments/namespaces.md) that
mylab manages for the project: one of the project's, which carries mylab's
labels for it in the cluster. Anywhere else, such as `kube-system`, it's
refused with `403 namespace_not_managed`.

Reading what runs in `kube-system` is fine, and its logs are readable. But a
shell in a system pod, such as a CNI's or a CSI driver's, is cluster-admin's
power over the node: a privileged container, the host's file system, the
cluster's own credentials. `container_sessions.create` is meant for the
project's workloads, not for that.

## Container sessions

A terminal, in a service's container, in a pod's, or in a [bare-metal
server's](containers.md#a-terminal-in-a-container), is a **container
session**, with limits: 5 open per user, across projects, an idle timeout,
`MYLAB_CONTAINER_SESSION_IDLE_TIMEOUT`, 15 minutes by default, and a longest
duration, `MYLAB_CONTAINER_SESSION_MAX_DURATION`, 4 hours. Its record has who
opened it, in which service and task, in which namespace, pod and
container, or in which container of which server, when, its program, how it ended, and how many bytes went in and
out, never what was typed or shown:

#### [Web UI](#tab/ui)

**Monitoring → Container sessions** lists them: a Swarm session shows its
service, which links to its drawer, with its task; a Kubernetes session its
pod, which links to its drawer, with its namespace and container; a
bare-metal session its container, with its short ID, and its server. **End**
ends an active one.

#### [labctl](#tab/cli)

```sh
labctl container-session list
labctl container-session list --status active
labctl container-session end <session>
```

---

The list shows a Swarm session's service, a Kubernetes session's namespace,
pod and container, or a bare-metal session's container, under `SERVER
CONTAINER`, and the same filters work for all. The audit
log records each session's opening and end.

## Related

- [The cluster](cluster.md): the services and their tasks, the pods, and
  their containers' state.
- [A bare-metal project's containers](containers.md): the logs and
  terminals of a project without a cluster.
- [Stacks](../deployments/stacks.md): what deploys the services.
- [Resources](../deployments/resources.md): what deploys the pods, and
  where a secret variable may go.
- [Troubleshooting](../operations/troubleshooting.md): a rollout that
  fails.
