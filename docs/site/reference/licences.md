---
title: Licences
description: mylab is under the GNU AGPL v3. What it lets you do, what it asks of you, and where the licences of what mylab carries are.
---

mylab is free software, under the [GNU Affero General Public License, version 3](https://www.gnu.org/licenses/agpl-3.0.html) (AGPL-3.0). Copyright © 2026 the mylab authors.

> [!NOTE]
> This page sums the licence up in plain words. It isn't legal advice: the licence's text is what counts.

## What it lets you do

- **Use it,** for any purpose, a business's included, on as many masters as you like. There's no paid edition.
- **Read and change its source,** and run what you change.
- **Share it,** changed or not, as the source or as binaries and images.

## What it asks of you

- **When you share copies,** of the binaries or of an image, changed or not: give whoever gets them the source of that version, under the same licence, with its notices, `LICENSE` and `NOTICE` among them.
- **When you run a changed master** that other people use over the network: offer them the source of the version you run. That's the licence's section 13, which makes it the *Affero* GPL. Set `MYLAB_SOURCE_URL` to where your source is, and every page links it (see below).
- **Nothing is warranted.** mylab comes as it is.

What you manage with mylab isn't mylab: your playbooks, Compose files, Kubernetes objects and data are yours, under the terms you choose. So is a program that only calls mylab's API or runs `labctl`.

## The source of your master

Every page of the web UI ends with **AGPL-3.0 · Source code**. **Source code** goes to the source of the version that the master runs, and the master's `/version` gives the same link, as `source`:

```sh
curl -s %%public_url%%/version
```

For a release, the link is the release's tag in [mylab's repository](https://github.com/analitika-tech/mylab), such as `…/tree/v1.0.0`. For any other build, it's the build's commit. A master that runs a version of your own, with changes, links your source once `MYLAB_SOURCE_URL` names it ([Configuration](../operations/configuration.md#the-master)).

## Where the licences are

| File | What it has | In the source | In the images |
|---|---|---|---|
| `LICENSE` | the AGPL-3.0's text | at the top | `/usr/share/doc/mylab/` |
| `NOTICE` | mylab's copyright, and each Go module that the binaries link, with its version, licences and their texts | at the top | `/usr/share/doc/mylab/` |
| `THIRD-PARTY.md` | what the images carry beside mylab's binaries, under its own licences | `packaging/` | `/usr/share/doc/mylab/` |
| The web UI's files' licences | the scripts, icons and fonts that the master embeds | `internal/web/static/` | `/usr/share/doc/mylab/web/`, in the platform image |

To read one in an image:

```sh
docker run --rm --entrypoint cat <image>:%%version%% /usr/share/doc/mylab/NOTICE
```

Every Go module that mylab links is under a licence that AGPL-3.0 code may link, such as MIT, BSD, Apache-2.0 or MPL-2.0. A check in mylab's CI keeps it so, and keeps `NOTICE` current.

## Ansible

The platform image carries Ansible, in `/opt/ansible`, to run playbooks: ansible-core, its Python packages, and a few collections. ansible-core and the collections are under the GPL-3.0. They're separate programs, which the master runs and doesn't link. Each keeps its licence beside it in the image, and `THIRD-PARTY.md` says where each one's source is. The collections and packages that you add with `mylab-master ansible` ([Ansible collections and Python packages](../operations/ansible.md)) come with their own licences.
