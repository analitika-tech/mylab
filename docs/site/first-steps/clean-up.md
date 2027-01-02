---
title: Clean up, and what next
description: Delete the servers of the First steps so that they stop costing money, remove the project, and find where to read on.
---

## 1. Remove the app

mylab refuses to delete a project while a stack of it is deployed, so remove
`hello` from the swarm first.

#### [Web UI](#tab/ui)

On the page of the stack `hello`, choose **Remove from the cluster**, and
confirm it.

#### [labctl](#tab/cli)

```sh
labctl stack undeploy hello --confirm hello --follow --project shop
```

If the servers are gone already, add `--forget`.

---

## 2. Delete the servers at Hetzner

> [!CAUTION]
> This deletes the servers and everything on them, for good. Deleting a
> server or a project in mylab alone doesn't delete it at Hetzner, where it
> goes on costing money.

In Hetzner's console:

1. Under **Servers**, delete `shop-1`, `shop-2`, `shop-3` and `runner-1`.
   Leave `mylab-master`, if you want to keep mylab.
2. Under **Firewalls**, delete those whose names start with `mylab-`.
3. Under **Security → SSH keys**, delete those whose names start with
   `mylab-`.
4. If you won't create servers with mylab again, delete the token under
   **Security → API tokens** too.

**Check it:** **Servers** lists none of the four.

## 3. Delete the projects in mylab

This deletes all that a project has in mylab: its servers, SSH key, stacks
and their history. Do it for `shop`, and for `ci` if you made it.

#### [Web UI](#tab/ui)

In the project, open **Administration → Settings**, choose **Delete
project**, type its name to confirm, and choose **Delete project**.

#### [labctl](#tab/cli)

```sh
labctl project delete shop --confirm shop
labctl project delete ci --confirm ci
```

---

The platform playbook `create-servers` and the variable `HCLOUD_TOKEN`
belong to the platform, so they stay, for your next project. If you deleted
the token at Hetzner, delete both here too:

#### [Web UI](#tab/ui)

Under **Operations**, open **Playbooks** and then **Variables**, and delete
each on its own page.

#### [labctl](#tab/cli)

```sh
labctl platform-playbook delete create-servers
labctl platform-variable delete HCLOUD_TOKEN
```

---

## 4. Disconnect the repository

Skip this if you keep the repository for your next project. Once `shop` is
deleted:

#### [Web UI](#tab/ui)

Open **Operations → Git**, then the repository. Under **Company docs**, choose
**Delete binding**, then choose **Delete repository**.

#### [labctl](#tab/cli)

```sh
labctl git docs-binding delete
labctl git repo delete mylab-example
```

---

On GitHub, delete the webhook of each repository under **Settings →
Webhooks**, and the runner under **Settings → Actions → Runners**.

## 5. Delete mylab itself

To give up mylab as well, delete `mylab-master` at Hetzner, and the
DNS record of its domain.

## What next

- **Understand the parts:** [Concepts](../getting-started/concepts.md).
- **Use Kubernetes instead:** [Form a k3s cluster](../guides/k3s-cluster.md)
  on servers like these, then
  [deploy to it](../guides/deploy-to-kubernetes.md).
- **Keep mylab safe:** set up [backups](../operations/backup.md), and turn
  on [MFA](../account/mfa.md) for your account.
- **Invite others:** that takes [email](../operations/install.md#email).
- **Work with an agent:** give it the
  [mylab skillset](https://github.com/analitika-tech/mylab-skillset).
