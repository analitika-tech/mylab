---
title: Before you start
description: What the First steps build, from an empty server to an app in your browser, what you need for them, and how to work with labctl and an AI agent.
---

These pages take you from an empty server to an app in your browser, in
order. Each one ends with something that works, and how to check it.

mylab runs your servers from one place. Its **master** is the server that
you use, and it manages your other servers over SSH. A **project** holds a
set of those servers, and what runs on them.

## What you'll have at the end

1. [mylab on a server of its own](install-mylab.md), at your domain.
2. [A project, `shop`](project.md), with its SSH key.
3. [Three servers at Hetzner Cloud](servers.md), `shop-1` to `shop-3`, which
   mylab creates for you.
4. [A worker](workers.md), mylab's agent, on each of them.
5. [A Docker Swarm](swarm.md) across the three.
6. [A small website, `hello`](deploy.md), which every one of them serves,
   and which you change without downtime.
7. [Deployments from git](deploy-from-git.md): you push, and mylab deploys.
8. [Your own docs](own-docs.md), from the same repository.
9. [A runner for your CI jobs](ci-runner.md), on a fourth server.

The last page [cleans up](clean-up.md). You can stop after any step, and go
there.

## What you need

- **A Hetzner Cloud account.** In its console, make a project of its own for
  these pages: the API token that you create later reaches everything in its
  Hetzner project.
- **A domain** whose DNS records you can change.
- **A GitHub account,** and `git`, for the steps 7 to 9.
- **A terminal,** with `ssh` and an SSH key of your own.

> [!IMPORTANT]
> **The servers cost money until you delete them,** the master's and the
> four others. Switching one off isn't enough. See
> [Hetzner's prices](https://www.hetzner.com/cloud/), and delete the servers
> at the end, as [Clean up](clean-up.md) says.

## Work with labctl, monitor in the web UI

Most steps have two tabs, **Web UI** and **labctl**, and the docs remember
your choice.

- **labctl,** the command line, is how mylab is meant to be used: to create
  servers and SSH keys, to run playbooks, and to deploy. You can repeat its
  commands, keep them in a file, and hand them over.
- **labctl with an AI agent** is the fastest. Use the harness of your
  choice: any agent that runs commands in a terminal will do.
- **The web UI** is there to monitor what's being done. These pages show its
  steps too, with screenshots, so that you see how mylab works.

### Why agents work well with labctl

Once you've logged in, an agent in your terminal can work on your mylab
through `labctl`. It can write a playbook that creates servers, have the
master validate it, add it, run it, and read its output to fix what failed.
The playbook of [Create the servers](servers.md) was made this way.

- **It acts as you,** with your permissions, and the audit log records what
  it did.
- **Your secrets stay with you.** Type tokens and passwords into mylab
  yourself, never into the agent's chat.
- **Read what it wrote, and start with a dry run.** A real run creates
  servers that cost money.

The [mylab skillset](https://github.com/analitika-tech/mylab-skillset)
teaches an agent mylab's tasks, and `labctl docs` lets it
[read these docs](../cli/docs.md#for-scripts-and-agents).

## Next

[Install mylab](install-mylab.md). If you have a mylab already, and are an
admin there, [log in with labctl](../cli/login.md), and go on with
[Create a project](project.md).
