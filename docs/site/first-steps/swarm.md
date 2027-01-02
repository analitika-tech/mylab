---
title: Form the swarm
description: Install Docker on the three servers and join them into a Docker Swarm with the built-in playbook swarm-cluster, and see them on the Cluster page.
---

A Docker Swarm makes the three servers one cluster, which runs your apps and
keeps them running. The built-in playbook `swarm-cluster` installs Docker on
each server, and joins them.

## Form it

A dry run stops early on new servers, since the rest depends on Docker,
which they don't have yet. So go straight to the run.

#### [Web UI](#tab/ui)

1. In the project, open **Playbooks**, then **Built-in playbooks**, and
   choose **Swarm cluster**, then **Run playbook**.
2. Choose **Apply: make the changes** as the mode, and leave the rest as it
   is.

   ![The form Run Swarm cluster, with the mode Apply and install_docker checked](../images/first-steps/swarm-form.webp)

3. Choose **Start run**, and wait until the run has succeeded.

#### [labctl](#tab/cli)

```sh
labctl run swarm-cluster --builtin --follow
```

---

## Check that it worked

#### [Web UI](#tab/ui)

Open **Cluster**. It has a card for each server: `shop-1` is the **Leader**,
and the others are **Worker**. Their CPU and memory can take a moment to
show.

![The Cluster page, with the three nodes, their CPU, memory and disks](../images/first-steps/cluster.webp)

#### [labctl](#tab/cli)

```sh
labctl node list
```

It lists three nodes with the state `ready`, and `shop-1` as the leader.

---

## Next

[Deploy an app](deploy.md). Once Docker is there, a dry run works:
`labctl run swarm-cluster --builtin --check --follow` says whether the swarm
is as it should be. [Form a Swarm cluster](../guides/swarm-cluster.md) has
the details, such as how to add a server.
