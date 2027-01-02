---
title: Deploy from git
description: Keep the app's Compose file in a git repository, so that each push deploys it, and see which commit runs.
---

So far, you've deployed from your computer. With **GitOps**, the files live in
a git repository, and mylab deploys what you push. Git then has the history,
and everyone can see what runs.

mylab reads a fixed layout: each project has a folder, and each stack one in
it.

```text
projects/shop/hello/compose.yaml    the stack hello of the project shop
projects/shop/docs/README.md        the project's docs
```

## 1. Make your repository

On GitHub, open the
[example repository](https://github.com/analitika-tech/mylab-example), which has these two files, and choose **Fork**. Then clone your fork:

```sh
git clone https://github.com/your-name/mylab-example.git
```

The fork is public, which keeps this example short. Keep your real one
private, and never put a secret in either: that's what
[variables](../deployments/stacks.md#variables) are for. For a private repository,
or Forgejo and GitLab, see
[Connect a repository](../guides/gitops.md#connect-a-repository).

## 2. Connect it

#### [Web UI](#tab/ui)

1. Open **Operations → Git**, and choose **Connect repository**.
2. Give your fork's **URL**, and choose **None** as the **Credentials**, since
   it's public.

   ![The form Connect repository, with the URL and no credentials](../images/first-steps/git-connect.webp)

3. Choose **Connect repository**. Leave the page that opens as it is: it shows
   the webhook's **secret** this once, and step 4 needs it.

#### [labctl](#tab/cli)

```sh
labctl git repo create --url https://github.com/your-name/mylab-example.git --auth none
```

It prints the **Webhook URL** and, this once, the **Webhook secret**. Step 4
needs both.

---

## 3. Bind the project to its folder

From here on, git manages the stack `hello`, and deploys the repository's
version of it. **Auto-deploy** makes each push a deployment.

#### [Web UI](#tab/ui)

In another browser tab, open the project `shop`, then **Administration →
Settings → Git**. Choose the repository, check **Auto-deploy**, and choose
**Bind folder**:

![The form Bind a folder, with the repository chosen and Auto-deploy checked](../images/first-steps/git-bind.webp)

#### [labctl](#tab/cli)

```sh
labctl git binding create --repo mylab-example --project shop --auto-deploy
labctl stack list --project shop
```

`hello` has `yes` under **GIT** once the first sync is done.

---

## 4. Add the webhook

Without one, mylab looks for new commits every five minutes. With it, a push
arrives within seconds.

In your fork on GitHub, open **Settings → Webhooks → Add webhook**, and set:

| Setting | Value |
|---|---|
| Payload URL | the webhook's URL, from step 2 |
| Content type | `application/json` |
| Secret | the webhook's secret, from step 2 |
| Which events | **Just the push event** |

## 5. Push a change

In `projects/shop/hello/compose.yaml`, change `<h1>Hello from mylab</h1>` to
`<h1>Hello from git</h1>`. Then, in the repository's directory:

```sh
git commit -am "hello: greet from git"
git push
```

Reload the app in your browser: within a minute or so, it says **Hello from
git**.

## Check that it worked

#### [Web UI](#tab/ui)

In the project, open **Stacks**, then **hello**. It names the commit that it
comes from:

![The page of the stack hello, managed by git, with the commit's subject](../images/first-steps/git-stack.webp)

**All deployments** shows who started each one, here **GitOps**:

![The deployments of hello, both with the trigger GitOps](../images/first-steps/git-deployments.webp)

#### [labctl](#tab/cli)

```sh
labctl revision list hello --project shop
labctl deployment list hello --project shop
```

The revision has your commit, and the deployment `gitops` under **TRIGGER**.

---

> [!NOTE]
> Git is now the only place to change `hello`: mylab refuses a change made in
> the web UI, or with `labctl stack apply`.

## When it goes wrong

| What you see | What to do |
|---|---|
| The push doesn't arrive | look at the webhook's **Recent Deliveries** on GitHub, or run `labctl git delivery list mylab-example`. Meanwhile, `labctl git binding sync --project shop` syncs at once |
| GitHub's delivery got a `401` | the secret is another one: [set a new one](../guides/gitops.md#webhooks-and-polling) on both sides |
| The sync is fine, but nothing changes | the project's **Settings → Git** lists the files that it didn't take, and why |

## Next

[Write your own docs](own-docs.md), in the same repository.
[GitOps](../guides/gitops.md) has the rest, such as playbooks from git.
