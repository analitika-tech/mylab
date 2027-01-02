---
title: Install the workers
description: Install mylab's agent, the worker, on the three servers with the built-in playbook worker-install, and see them connect.
---

A **worker** is mylab's agent on a server. It connects to the master,
reports how the server is doing, and runs what the master asks for. The
built-in playbook `worker-install` puts one on every server of the project.

## Install them

#### [Web UI](#tab/ui)

1. In the project, open **Workers**, and choose **Install workers**.
2. Choose **Apply: make the changes** as the mode. Leave the servers
   unchecked, which means all of them.

   ![The form Install workers, with the mode Apply and the three servers](../images/first-steps/install-workers.webp)

3. Choose **Start run**, and wait until the run has succeeded.

#### [labctl](#tab/cli)

```sh
labctl run worker-install --builtin --follow
```

---

## Check that it worked

#### [Web UI](#tab/ui)

**Workers** shows all three as **Connected**:

![The Workers page, with three connected workers and no container runtime](../images/first-steps/workers.webp)

#### [labctl](#tab/cli)

```sh
labctl worker list
```

**CONNECTED** is `yes` for all three.

---

They have **No container runtime** yet: the next step installs Docker.

## Next

[Form the swarm](swarm.md). If a worker doesn't connect, see
[A worker can't connect](../operations/troubleshooting.md#a-worker-cant-connect),
and [Install and upgrade workers](../guides/worker-install.md) for the rest.
