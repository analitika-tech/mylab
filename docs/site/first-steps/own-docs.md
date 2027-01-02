---
title: Write your own docs
description: Keep a project's docs, and your company's, in git, next to what they describe, and read and search them in mylab.
---

mylab shows the docs in your repository, next to what they describe: how to
restart an app, whom to call, why something is the way it is. AI agents can
read them too, with `labctl`.

Every page is a file called `README.md`, and the folders are the menu.

## 1. Edit the project's docs

Your repository already has a page for `shop`, in
`projects/shop/docs/README.md`. Change a sentence in it, then push:

```sh
git commit -am "docs: how we run shop"
git push
```

Only docs changed, so mylab deploys nothing.

#### [Web UI](#tab/ui)

In the project, open **Docs**. Your change is there, with its commit:

![The project's docs: the page shop, with the commit in which it last changed](../images/first-steps/project-docs.webp)

#### [labctl](#tab/cli)

The first command lists the project's pages, and the second prints its home
page:

```sh
labctl docs --company --project shop
labctl docs --company --project shop /
```

---

The project's members can read its docs, and nobody else.

## 2. Add docs for everyone

Pages that aren't about one project go in the folder `docs/`, at the top of
the repository. Every user of your mylab can read them.

Save this as `docs/README.md`:

```markdown
# Example Co

How we run our servers.

- [Who is on call](on-call/)
```

And this as `docs/on-call/README.md`:

```markdown
# Who is on call

The week starts on Monday at 09:00.

| Week | Who |
|---|---|
| Odd | Alex |
| Even | Sam |
```

Push both:

```sh
git add docs
git commit -m "docs: who is on call"
git push
```

Then tell mylab to read the folder. An admin does this once:

#### [Web UI](#tab/ui)

1. Open **Operations → Git**, then your repository.
2. Under **Company docs**, leave **Folder** empty, and choose **Bind**.

#### [labctl](#tab/cli)

```sh
labctl git docs-binding create --repo mylab-example
```

---

## Check that it worked

#### [Web UI](#tab/ui)

Open **Docs**, and choose **Company** at the top of the left column:

![The company docs: the page Who is on call, with the search and the menu](../images/first-steps/company-docs.webp)

#### [labctl](#tab/cli)

```sh
labctl docs --company on-call
labctl docs search --company monday
```

---

## Next

[Run your CI jobs](ci-runner.md) on a server of your own.
[Company docs](../guides/gitops.md#company-docs) has the rest: images, links,
and who reads what.
