---
title: Read the docs in a terminal
description: Print these docs' pages as Markdown, list them, and search them with labctl docs, without logging in, and the company's own docs with a session, for you or for an AI agent.
---

`labctl docs` prints these docs from the master, as Markdown: the docs of
the master's own version, with its URL filled in, as the web UI shows them.
They're public, so it needs no login, and sends no token. With `--company`,
it prints [the company's own docs](#the-companys-docs) instead, which need
one.

## Choose the master

`labctl docs` reads the docs of the first of these that's given:

1. `--url`, such as `--url %%public_url%%`;
2. `--context`, a context that you logged in to;
3. the environment variable `MYLAB_URL`;
4. the current context, once you've [logged in](login.md).

So before you log in, or on a machine where nobody will:

```sh
export MYLAB_URL=%%public_url%%
labctl docs
```

## List the pages

`labctl docs`, or `labctl docs list`:

```sh
labctl docs
```

It prints the pages by section, each with its path, which the other commands
take, and its title. A page's children are indented below it.

## Read a page

By its path, or by a link from the web UI:

```sh
labctl docs guides/swarm-cluster
labctl docs %%public_url%%/docs/current/guides/swarm-cluster#run-it
labctl docs guides/swarm-cluster | less
```

It prints the page's Markdown, with its front matter: its title and its
description. A page's path is its link's, without `/docs/<version>/`, and a
link from the web UI, or a path with `.md`, works too. A page called `list`,
`search` or `versions` needs its `.md`.

## Search

```sh
labctl docs search worker install
labctl docs search reregister --limit 5
```

It lists the sections that have every word, the last one as the start of a
word, at most 20 unless `--limit` says otherwise, up to 50. Each line has the
page and the section's heading, as `labctl docs` takes them:
`labctl docs guides/worker-install#register-a-worker-again` prints that page.

## Other versions

```sh
labctl docs versions
labctl docs guides/swarm-cluster --version 0.1
```

`versions` lists the versions of the docs that the master has: `current`, its
own, then the earlier ones, newest first. Each earlier one is a minor
release, such as `0.1`, with the docs of its newest patch, such as `0.1.3`,
in the `RELEASE` column, as they were when it was released. `--version`
reads one of them, by its minor release. A link from the web UI reads the
link's version, unless `--version` says otherwise.

## For scripts and agents

`-o json` and `-o yaml` print the API's answer: for a page, its HTML, its
headings, and its previous and next pages; for a search, each section's
snippet, with its matches marked.

```sh
labctl docs search swarm -o json | jq -r '.items[] | "\(.path)#\(.heading_id)"'
```

An AI agent that works on a project can read the docs this way, with
[`labctl inventory`](usage.md#seeing-what-a-project-has), which describes the
project itself. The docs are those of the master that it works with, so
they're always of its version.

Without `labctl`, the API serves the same Markdown to anyone:

```sh
curl -fsS '%%public_url%%/api/v1/docs/current/pages/guides/swarm-cluster?format=markdown'
```

## The company's docs

`labctl docs --company` reads the company's own docs, which GitOps brings
from git ([Company docs](../guides/gitops.md#company-docs)): the platform's,
or a project's with `--project`. They're private, so it needs a session, the
context's: [log in](login.md) first.

The folders, with their pages' titles; a page's Markdown; the home page; a
page of a project's docs; and a search of the platform's docs and of every
project's that you read:

```sh
labctl docs --company
labctl docs --company decisions/2026-12-13-forgejo-ssh
labctl docs --company /
labctl docs --company --project web runbooks/restore
labctl docs search --company forgejo
```

A page is its folder's path, with a `/` at its end or without one, or its
`README.md`, or its link from the web UI; an image's path prints the image.
The list marks a folder without a page `(no page)`, and says how many
problems the pages have: `-o json` lists them, with each page's commit and
link to the forge. A search's lines have the project, `-` for the
platform's docs, the page and the section. A page called `list` or `search`
needs a `/` after its name.

## When something goes wrong

| What it says | What to do |
|---|---|
| `give the master's URL with --url, or set MYLAB_URL` | there's no context to read the docs from: give the URL |
| `docs_page_not_found` | the version has no page with that path: `labctl docs` lists them |
| `docs_version_not_found` | the master has no docs of that version: `labctl docs versions` lists them |
| `company_docs_not_found` | no binding brings the company's docs there, or its first sync hasn't ended: an admin binds them ([Bind folders](../guides/gitops.md#bind-folders)) |
| `company_docs_page_not_found` | the docs have no page there: `labctl docs --company` lists the folders, and a folder without a `README.md` has none |
| `the company's docs need a session` | log in first: `labctl login` |
| `project_not_found` with `--company --project` | you aren't a member of the project, whose docs only its members read |
