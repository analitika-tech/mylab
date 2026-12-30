---
title: Run one Docker host as a bare-metal project
description: Take a server that runs containers with plain Docker into mylab, without a cluster, from an empty project to its containers, their logs, a restart and a terminal.
---

A server that runs its containers with `docker run` or Docker Compose needs no
orchestrator for mylab to watch it. In a **bare-metal project**, mylab lists
the server's containers, reads their logs, restarts one and opens a terminal
in one, and it reports the server's vitals, raises alerts, and runs playbooks
and commands on it.

mylab doesn't create containers there: you keep doing that on the server, or
with a playbook. If you'd rather deploy Compose files from mylab, create a
Swarm project, and [form a Swarm](swarm-cluster.md) of one server.

## Before you start

- **A server with Docker** installed and running, which you reach over SSH
  as root, or as a user with `sudo` without a password. mylab doesn't install
  Docker here.
- **The server reaches the master** at %%public_url%%.
- **You may create projects,** which makes you the new project's owner.
- For the `labctl` way, [`labctl`](../cli/install.md),
  [logged in](../cli/login.md).

> [!WARNING]
> To manage the containers, mylab's worker joins the group `docker` on the
> server, which amounts to root there. It's how Docker's access works, not a
> choice of mylab's. Step 4 says how to leave it out: then the project works
> without the containers.

## 1. Create the project

#### [Web UI](#tab/ui)

On **Projects**, choose **Create project**, name it, choose **Bare metal**,
and choose **Create project**.

#### [labctl](#tab/cli)

```sh
labctl project create hosts --cluster-type bare-metal
labctl project use hosts
```

---

The type never changes afterwards.

## 2. Create an SSH key, and let it in

#### [Web UI](#tab/ui)

Open **SSH keys**, choose **Add SSH key**, and generate one. Copy its public
key.

#### [labctl](#tab/cli)

```sh
labctl ssh-key create hosts --generate
```

---

Add the public key to the server's `~/.ssh/authorized_keys`, of the user that
mylab signs in as.

## 3. Add the server

#### [Web UI](#tab/ui)

Open **Servers**, choose **Add server**, and give its name, address, user and
SSH key. The next step shows the host key that the server presents: compare
its fingerprint with the server's own, then confirm.

#### [labctl](#tab/cli)

Give the host key's fingerprint as the server has it, from `ssh-keygen -lf
/etc/ssh/ssh_host_ed25519_key.pub`:

```sh
labctl server create vm-1 --address 192.0.2.10 --ssh-user root --ssh-key hosts --expected-host-key-fingerprint SHA256:…
```

---

## 4. Install the worker

#### [Web UI](#tab/ui)

1. Open **Workers**, and choose **Install workers**.
2. Under **Mode**, choose **Apply: make the changes**.
3. Leave **Let myLab manage this server's containers** checked.
4. Choose **Start run**. The run ends with `vm-1: connected`.

#### [labctl](#tab/cli)

```sh
labctl run worker-install --builtin --follow
```

---

[Install and upgrade workers](worker-install.md#the-servers-containers) says
what the access means, and how to turn it off, now or later.

## 5. See the containers

#### [Web UI](#tab/ui)

Open **Containers**, under Monitoring. The containers of each Compose project
are together, and stopped ones show too.

#### [labctl](#tab/cli)

```sh
labctl container list
```

---

A server that shows a warning instead of containers says why there:
[Why a server shows no containers](../monitoring/containers.md#why-a-server-shows-no-containers)
says what to do about each reason.

## 6. Read a container's logs

#### [Web UI](#tab/ui)

Choose **Logs** in the container's row. The page follows the new lines.

#### [labctl](#tab/cli)

```sh
labctl container logs shop-web-1 --since 10m
```

---

From here, [restart a
container](../monitoring/containers.md#restart-a-container), or [open a
terminal in one](../monitoring/containers.md#a-terminal-in-a-container).

## Create and change containers

mylab has no button for it, on purpose. On the server, use what you use
today, such as `docker compose up -d`, and the list shows the result the next
time that you load it. To do it from mylab, write a
[playbook](../provisioning/playbooks.md) that copies the Compose file and
runs `docker compose up -d`, or [run the command on the
server](server-commands.md): both run on the server as root, so they need
their own permissions.

## Related

- [A bare-metal project's containers](../monitoring/containers.md): every
  action, the permissions, and the errors.
- [Projects](../administration/projects.md): what each project type has.
- [Alerts](../monitoring/alerts.md): what mylab tells you about the server.
- [Connect GitHub and Forgejo](connect-ci-jobs.md): when the server hosts CI
  runners too, their jobs in the same project.
