---
title: A bare-metal project's containers
description: The containers of a bare-metal project's servers, read from each server's Docker. List and filter them, read and download their logs, restart one and open a terminal in one; who may do what, why a server shows none, and what mylab never does to them.
---

A bare-metal project's servers run containers with plain Docker, each server
on its own. **Monitoring → Containers** lists them all, stopped ones
included, as each server's Docker has them now, and each server's page lists
its own. mylab stores none of it: every look asks the servers' workers.

> [!IMPORTANT]
> **mylab doesn't create containers in a bare-metal project,** nor start,
> stop, change or delete them, and it deploys no Compose file there. It
> lists them, reads their logs, restarts a running one, and opens a terminal
> in one. Create and change them on the server, as with `docker compose`, or
> with a [playbook](../guides/playbooks.md) of your own.

[Run one Docker host as a bare-metal project](../guides/docker-host.md) goes
from an empty project to a container's logs. The containers of a Swarm or a
Kubernetes project are on its [Cluster](cluster.md) page instead.

## Before you start

| To | You need | Which roles have it |
|---|---|---|
| list the containers | `monitoring.read` | `owner`, `maintainer`, `operator`, `viewer` |
| read and download their logs | `logs.read` | `owner`, `maintainer`, `operator` |
| restart one | `deployments.create` | `owner`, `maintainer`, `operator` |
| open a terminal in one | `container_sessions.create` | `owner`, `maintainer`, `operator` |

They're the permissions of a Swarm project's services: there are none for
containers alone.

Each server needs Docker, which you install, and a worker that may use it:
[`worker-install`](../guides/worker-install.md#the-servers-containers) gives
the worker that access in a bare-metal project, unless you turn it off.

> [!WARNING]
> A terminal in a container can amount to root on its server: one that mounts
> the host's files, or Docker's socket, or that is privileged, reaches the
> server itself. `container_sessions.create` is root-equivalent for that
> reason. Give it to those whom you would trust with the server.

## List the containers

#### [Web UI](#tab/ui)

1. Open **Containers**, under Monitoring. The containers are grouped by
   server and Compose project; those that Compose didn't create are under
   **No Compose project**.
2. To narrow the list, choose a **Server**, a **Compose project** or a
   **State**, then **Filter**: the view is a link. **More containers** shows
   the next page of a long list.

Each row has the container's name, image and short ID, its state and its
health check's result, its ports, how often its restart policy restarted it,
and how long it has run, or when it ended. The page doesn't refresh by
itself: load it again for what runs now.

A server's own page, under Provisioning → **Servers**, has the same list for
that server, under **Containers**.

#### [labctl](#tab/cli)

```sh
labctl container list
labctl container list --server vm-1 --state exited
labctl container list --compose-project shop
labctl container get shop-web-1
```

The list looks like this:

```text
NAME           SERVER  COMPOSE PROJECT  STATE    HEALTH   PORTS                                                RESTARTS  STARTED               IMAGE
shop-ticker-1  vm-1    shop             running  healthy  -                                                    0         2026-12-30 14:49:57Z  busybox:1.38.0
shop-web-1     vm-1    shop             running  -        0.0.0.0:8080->8080/tcp, [::]:8080->8080/tcp, 80/tcp  0         2026-12-30 14:49:57Z  traefik/whoami:v1.12.0
backup         vm-1    -                exited   -        -                                                    0         2026-12-30 14:44:13Z  busybox:1.38.0
```

---

`labctl` prints each server that can't say which containers it has on
stderr, with the reason, and exits with 3 when none can.

A container is named by its name, its ID, or the first 12 digits or more of
its ID. When two servers have a container of the same name, `--server` says
which one.

mylab never shows a container's environment variables, which often hold
secrets, nor the rest of what `docker inspect` prints.

## A container's logs

#### [Web UI](#tab/ui)

1. Choose **Logs** in the container's row. The page shows the latest 200
   lines, and follows the new ones.
2. Change **Lines**, **Since**, **Until**, **Follow** or **Streams**, and
   choose **Show logs**: the view is a link. **Pause**, **Resume** and
   **Scroll to end** control the viewer.
3. **Download as text** saves the lines that the filter selects.

#### [labctl](#tab/cli)

```sh
labctl container logs shop-ticker-1
labctl container logs shop-ticker-1 --tail 20 --timestamps
labctl container logs shop-ticker-1 --since 10m --stream stderr
labctl container logs shop-ticker-1 --download > ticker.log
```

As they come, until Ctrl-C:

```sh
labctl container logs shop-ticker-1 --follow
```

---

A stopped container's logs are readable too, as long as the container
exists. What limits and masks a Swarm service's logs holds here: the values
of the project's and the platform's secret variables, and the registries'
passwords, show as `[masked:NAME]`; a user has 5 log streams open at once;
one that follows lasts 4 hours at most; and a download stops at the master's
`MYLAB_LOG_DOWNLOAD_MAX_BYTES`
([Logs and terminals](logs-and-terminals.md#a-services-logs)). A secret that
mylab doesn't hold, such as one in a Compose file on the server, isn't
masked: mylab can't know it.

## Restart a container

A restart is `docker restart`: Docker asks the container's process to end,
waits for its stop timeout, 10 seconds by default, and starts it again. What
it serves is down meanwhile. Nothing else about it changes: it runs the same
image, with the same settings, and a new image that was pulled since isn't
used.

#### [Web UI](#tab/ui)

Choose **Restart** in the container's row, check the container and its
server, and choose **Restart** again to confirm.

#### [labctl](#tab/cli)

```sh
labctl container restart shop-web-1
```

---

Only a running container can be restarted, or one that its restart policy is
restarting. mylab refuses to restart a stopped one, with `409
container_not_running`, since that would start it. The
[audit log](../getting-started/concepts.md) records each restart, as
`container.restarted`, with who did it.

## A terminal in a container

#### [Web UI](#tab/ui)

1. Choose **Terminal** in a running container's row. The page opens a
   session with `/bin/sh`; **Command** runs another, and **Open terminal**
   opens it.
2. Leaving the page ends the session; **Reconnect** opens a new one.

#### [labctl](#tab/cli)

A command, which `labctl` exits with the exit code of:

```sh
labctl container exec cache -- cat /etc/hosts
labctl container exec cache --user nobody --workdir /tmp -- id
```

A shell:

```sh
labctl container exec cache
```

---

A terminal is a [container
session](logs-and-terminals.md#container-sessions), with the same limits and
the same record: who opened it, in which container of which server, when, its
program and how it ended, never what was typed or shown. **Monitoring →
Container sessions**, and `labctl container-session list`, show them. An
image without a shell ends the session with the exit code 127: name a program
that it has.

## When a container keeps restarting

The alert `container_restarting` fires, as a warning, when a container's
restart policy restarted it 3 times or more within 10 minutes, and resolves
once it no longer does. A restart by a person doesn't count. The other alerts
that need no cluster work in the project too: a worker that isn't connected,
a full disk, memory and CPU ([Alerts](alerts.md#the-rules)).

## Why a server shows no containers

A server that can't say which containers it has says why, in the list's
place, with a code. The servers that can still list theirs. The API answers
each code with 503, for a command that names the server.

| Code | Why | What to do |
|---|---|---|
| `worker_missing` | the server has no worker | run [`worker-install`](../guides/worker-install.md) on it |
| `worker_disconnected` | its worker isn't connected, or is just reconnecting, as after Docker was installed | wait half a minute; then see [Troubleshooting](../operations/troubleshooting.md) |
| `worker_outdated` | its worker is older than the master, and can't list containers | run `worker-install` again, which upgrades it |
| `docker_missing` | the server has no Docker | install Docker, then run `worker-install` again. mylab doesn't install it |
| `docker_access_off` | the worker may not use Docker | run `worker-install` with **Let myLab manage this server's containers**, `manage_containers`, on |
| `docker_unavailable` | Docker is installed, but doesn't answer | check it on the server, with `systemctl status docker` |
| `worker_busy` | the worker runs as many commands as it takes at once | try again |

An action may also answer:

| Code | Why |
|---|---|
| `server_not_found` | the server isn't one of the project's |
| `container_not_found` | the server has no such container, as after `docker compose up` replaced it with a new one: list them again |
| `container_not_running` | a restart of, or a terminal in, a container that doesn't run |
| `docker_error` | Docker refused; the message has its reason |
| `worker_timeout` | the worker didn't answer in time. A restart may have happened: look at when the container started |
| `permission_denied` | your role lacks the permission, which the message names |
| `cluster_type_mismatch` | the project isn't a bare-metal one |

## Related

- [Run one Docker host as a bare-metal project](../guides/docker-host.md).
- [Install and upgrade workers](../guides/worker-install.md#the-servers-containers):
  the worker's access to Docker, and how to turn it off.
- [Logs and terminals](logs-and-terminals.md): a Swarm's and a Kubernetes
  cluster's.
- [Projects](../administration/projects.md): the project types.
