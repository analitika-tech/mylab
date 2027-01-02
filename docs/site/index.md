---
title: mylab
description: What mylab is, and where to start in its docs.
---

mylab runs your servers from one place: their clusters, the stacks that
they run, the playbooks that keep them in shape, their logs, and a shell in
their containers. This instance is %%public_url%%, and runs mylab
%%version%%.

Everything that the web UI does, the API does too, and so does `labctl`,
the command-line client. Each page of these docs shows both: choose **Web
UI** or **labctl** above the steps, and the docs remember your choice.

## Where to start

- **New to mylab?** [First steps](first-steps/before-you-start.md) goes from
  an empty server to an app in your browser, one step at a time.
- **Want to know how it fits together?** [Concepts](getting-started/concepts.md) explains
  projects, servers, clusters, workers, stacks and playbooks.
- **Setting up a project?** Add its SSH key and its servers, then
  [install its workers](guides/worker-install.md), which need no container
  runtime, and [form its Swarm](guides/swarm-cluster.md). After that, the
  project can deploy stacks.
- **Running plain Docker on a server?** [Run one Docker host as a bare-metal
  project](guides/docker-host.md) shows its containers and their logs,
  without a cluster.
- **Hosting CI runners?** [Connect GitHub and
  Forgejo](guides/connect-ci-jobs.md), and a bare-metal project shows their
  workflow runs and [jobs](monitoring/ci-jobs.md).
- **Running playbooks?** [Which kind of playbook](guides/playbooks.md) says
  when to write your own, when to use the platform's, and what the built-in
  ones do.
- **Working from a terminal?** [Install labctl](cli/install.md) from this
  instance, and [log in](cli/login.md). `labctl docs` prints these pages
  there too, without a login ([Read the docs in a terminal](cli/docs.md)).
- **Running the master itself?** [Install it](operations/install.md), and
  [upgrade it](operations/upgrade.md). Operating mylab covers
  [backups](operations/backup.md), [keys](operations/keys.md) and
  [troubleshooting](operations/troubleshooting.md).

## Versions of these docs

`/docs` opens the docs of this instance's own version. The instance also
serves the docs of earlier releases, so that they stay readable after an
upgrade: for each earlier minor release, such as 0.1, the docs of its
newest patch, such as 0.1.3, as they were when it was released.
Pre-releases' docs aren't kept.

#### [Web UI](#tab/ui)

The version switcher is at the bottom of the left column, below the
navigation, and in **Menu** on a narrow screen. It shows **v:** and the
version that you're reading. Open it, and choose a version: it opens the
same page in that version. This instance's version is marked **this
instance**.

A page of an earlier version says so at its top, with a link to the page in
this instance's version. When the page doesn't exist in the version that you
chose, you get a link to that version's first page, and a search for the
page's title.

#### [labctl](#tab/cli)

`labctl docs versions` lists the versions: `current`, this instance's, then
each earlier minor release, with the release whose docs it has.
`--version` reads a page of one of them:

```sh
labctl docs versions
labctl docs index --version 0.1
```

[Read the docs in a terminal](cli/docs.md#other-versions) has more.

---

## How the docs are organized

| Section | What it has |
|---|---|
| Getting started | what mylab is, and its concepts |
| First steps | one example to follow in order, from an empty server to a running app |
| Installing and upgrading | installing the master, and upgrading it to a new release, for whoever runs its host |
| Guides | a task from start to end: when you'd do it, how it works, the steps, and what to do when it fails |
| Provisioning | each page of a project's Provisioning section: what it is, its fields, and how to create, find, change and delete it |
| Platform administration | what only the platform's admins manage, for every project |
| Command line | installing `labctl`, logging in, and how its commands work |
| Operating mylab | keeping the master running, for whoever runs its host: backups, keys, settings and troubleshooting |

> [!NOTE]
> These docs are being written. Until every page is, the web UI and
> `labctl` describe themselves: `labctl --help` lists the commands, and
> `labctl <command> --help` describes one.
