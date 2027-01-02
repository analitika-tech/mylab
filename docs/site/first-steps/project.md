---
title: Create a project
description: Create the project shop, a Docker Swarm project, and the SSH key with which mylab signs in to its servers.
---

A project holds servers and what runs on them. This one is called `shop`,
and its servers form a Docker Swarm.

## 1. Create the project

#### [Web UI](#tab/ui)

1. On **Projects**, choose **Create project**.
2. Name it `shop`, and leave **Docker Swarm** chosen. A project's type can't
   change later.

   ![The form Create project, with the name shop and the type Docker Swarm](../images/first-steps/create-project.webp)

3. Choose **Create project** at the bottom. The project's overview opens:

   ![The overview of the new project shop](../images/first-steps/project-created.webp)

#### [labctl](#tab/cli)

The second command makes `shop` the default project, so that the commands of
the next pages need no `--project`:

```sh
labctl project create shop
labctl project use shop
```

---

## 2. Create its SSH key

mylab signs in to the project's servers with this key. It keeps the private
key encrypted, and never shows it. The public key goes on the servers.

#### [Web UI](#tab/ui)

1. In the project, open **SSH keys**, and choose **Add SSH key**.
2. Leave **Generate** chosen, and name the key `deploy`.

   ![The form Add SSH key, which generates a key with the name deploy](../images/first-steps/add-ssh-key.webp)

3. Choose **Add SSH key**. The key's page shows its **Public key**, with
   **Copy**: you need it on the next page.

   ![The page of the SSH key deploy, with its public key](../images/first-steps/ssh-key.webp)

#### [labctl](#tab/cli)

```sh
labctl ssh-key create deploy --generate
```

---

## Check that it worked

#### [Web UI](#tab/ui)

**SSH keys** lists `deploy`.

#### [labctl](#tab/cli)

```sh
labctl ssh-key get deploy
```

It prints the key's public key and its fingerprint.

---

## Next

[Create the servers](servers.md). To read more about projects and their
types, see [Projects](../administration/projects.md).
