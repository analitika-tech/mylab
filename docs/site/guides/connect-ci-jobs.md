---
title: Connect GitHub and Forgejo
description: Show the jobs of GitHub's and Forgejo's CI runners in a bare-metal project. Make a connection, add its webhook to a repository or an organization with the exact settings on each forge, what must be reachable, a reverse proxy that lets only the webhook in, replacing the secret, and what to check when nothing comes.
---

A bare-metal project's [CI jobs](../monitoring/ci-jobs.md) come from
webhooks. A **connection** is one: a URL and a secret that you give to a
repository, or to an organization for all of its repositories. The forge then
sends each change of a job to mylab, signed with the secret.

## Before you start

- A [bare-metal project](../administration/projects.md), and
  `git_bindings.manage` in it, which `owner` and `maintainer` have.
- On the forge, the right to add webhooks: a repository's admin, or an
  organization's owner.
- **GitHub**, or GitHub Enterprise Server; or **Forgejo 17 or newer**: older
  ones have no events for jobs.
- The forge must reach mylab, as below.

> [!WARNING]
> Everything that comes shows to every member of the project. An
> organization's webhook sends the jobs of all of its repositories: their
> names, private ones' too, with their branches, workflows and jobs. Add the
> webhook to single repositories instead when the members mustn't see the
> rest.

## What must be reachable

The forge connects to mylab, never the other way round, at one path:
`/api/v1/ci-jobs/hooks/` and the connection's ID.

- **GitHub** sends from the internet, so mylab needs a public address with
  HTTPS and a certificate that GitHub trusts.
- **Forgejo** in your own network needs to reach mylab's address there. By
  default it sends webhooks to public addresses only: allow mylab's in its
  `app.ini`, and restart it:

  ```ini
  [webhook]
  ALLOWED_HOST_LIST = external, mylab.example.com
  ```

### Let only the webhook in

When mylab isn't on the internet, keep it so: put a reverse proxy with a
public address in front, which forwards the webhook's path and nothing else.
With [Caddy](https://caddyserver.com), which gets the certificate itself:

```text
hooks.example.com {
	@hook {
		method POST
		path /api/v1/ci-jobs/hooks/*
	}
	handle @hook {
		reverse_proxy https://mylab.example.com {
			header_up Host {upstream_hostport}
		}
	}
	handle {
		respond 404
	}
}
```

Then give the forge the webhook URL with the proxy's name in place of
mylab's: `https://hooks.example.com/api/v1/ci-jobs/hooks/…`. The page shows it
with mylab's own address, `MYLAB_PUBLIC_URL`. The path is public by design,
and the signature protects it: mylab refuses a delivery without a valid one
before it reads it, and answers the same whether the connection exists or
not.

## 1. Make the connection

#### [Web UI](#tab/ui)

1. In the project, choose **Monitoring → CI jobs**, then **Connect GitHub**
   or **Connect Forgejo**. When the project has connections, they're under
   **Connections**.
2. Check the forge's **address**: `https://github.com`, your GitHub
   Enterprise Server's, or the address at which people open Forgejo, its
   `ROOT_URL`. mylab shows no link to another.
3. Give it a **Name** when the project connects the forge twice.
4. Choose **Connect GitHub**, or **Connect Forgejo**. The connection's page
   shows the **secret** once: copy it now. The webhook's URL stays there.

#### [labctl](#tab/cli)

`create` prints the webhook URL, and the secret, this once. Forgejo's address
is required; GitHub's is `https://github.com` without `--forge-url`:

```sh
labctl ci-jobs connection create --forge github
labctl ci-jobs connection create --forge forgejo --forge-url https://forgejo.example.com --name forge
labctl ci-jobs connection list
```

---

## 2. Add the webhook on GitHub

In the repository or the organization, open **Settings → Webhooks → Add
webhook**, and set:

| Setting | Value |
|---|---|
| Payload URL | the connection's webhook URL |
| Content type | `application/json` |
| Secret | the connection's secret |
| SSL verification | **Enable SSL verification** |
| Which events would you like to trigger this webhook? | **Let me select individual events**: check **Workflow jobs** and **Workflow runs**, and clear **Pushes** |
| Active | checked |

Choose **Add webhook**. GitHub sends a ping at once, and the connection shows
**Connected**.

**Workflow jobs** alone works too. **Workflow runs** adds what started a run,
and when all of it has really ended: GitHub tells of a job that needs others
only once they have ended.

## 3. Add the webhook on Forgejo

In the repository or the organization, open **Settings → Webhooks → Add
webhook → Forgejo**, and set:

| Setting | Value |
|---|---|
| Target URL | the connection's webhook URL |
| HTTP method | `POST` |
| POST content type | `application/json` |
| Secret | the connection's secret |
| Trigger on | **Custom events…**: under **Workflow job events**, check all of **Blocked**, **Cancelled**, **Failure**, **Running**, **Skipped**, **Success** and **Waiting** |
| Branch filter | `*` |
| Active | checked |

Choose **Add webhook**. Forgejo sends nothing until a workflow runs. A
repository's webhook has **Test delivery** on its page, an organization's
hasn't. It sends a push, which has no job: it shows that mylab is reachable
and that the secret is right, and the connection says **No jobs in the
deliveries** until one comes.

The boxes under **Workflow run events** aren't needed: mylab ignores what
they send, as each job says which run it's of.

## 4. Check that it works

Start a workflow on the forge.

#### [Web UI](#tab/ui)

**CI jobs** shows the run within seconds. Under **Connections**, the
connection is **Connected**, with its **Last delivery**.

#### [labctl](#tab/cli)

A connection's **Status** is `connected` once a job has come:

```sh
labctl ci-jobs connection get GitHub
labctl ci-jobs run list --limit 5
```

---

## When nothing comes

Look at both ends: the connection's page, or `labctl ci-jobs connection get`,
and the webhook's own page on the forge, which lists its deliveries with
mylab's answers: **Recent Deliveries** on GitHub, and under the webhook's
settings on Forgejo.

| The connection says | Why, and what to do |
|---|---|
| **Waiting for the first delivery**, `waiting` | nothing with the right signature has come. When the forge's page shows no answer, it doesn't reach mylab: check the URL, the proxy, the certificate, and Forgejo's `ALLOWED_HOST_LIST` |
| **No jobs in the deliveries**, `no_jobs` | the webhook sends other events: choose the ones above. Or no workflow has run yet |
| **Refusing deliveries**, with a reason; in `labctl`, a **Last problem** later than the **Last delivery** | as below |

| `last_problem` | Answer to the forge | Why, and what to do |
|---|---|---|
| `missing_signature` | `401 bad_signature` | the webhook has no secret: give it the connection's |
| `bad_signature` | `401 bad_signature` | it has another secret: give it the connection's, or [replace it](#replace-the-secret) |
| `wrong_forge` | `422 wrong_forge` | the other forge sends it: make a connection for that forge |
| `invalid_payload` | `422 invalid_payload` | the body can't be read: choose `application/json`, and check that Forgejo is version 17 or newer |
| `rate_limited` | `429 rate_limited` | more than 3,000 deliveries came in a minute |

A `401 bad_signature` that the connection doesn't show went to a URL of no
connection: one that was deleted, or mistyped. A `413` is a delivery of more
than 4 MiB.

A forge doesn't send a refused delivery again on its own, and what it told is
missing: a run may lack a job, or stay as it was. Once it's fixed, choose
**Redeliver** on GitHub, or **Replay this webhook** on Forgejo, for each
delivery, or start the next run.

## Replace the secret

When the secret is lost, or someone has it who shouldn't. The old one stops
working at once, and the deliveries until the forge has the new one are
refused.

#### [Web UI](#tab/ui)

1. Open the connection, and choose **Replace secret**, then **Replace
   secret** again.
2. Copy the new secret, which shows once.
3. Set it as the webhook's **Secret** on the forge's own page, and save the
   webhook there: Forgejo's API doesn't change a webhook's secret.

#### [labctl](#tab/cli)

`replace-secret` prints the new secret, this once. Then set it on the forge:

```sh
labctl ci-jobs connection replace-secret GitHub
```

---

## Change a connection

The forge's address counts for the links of what comes from now on. The
webhook's URL stays the same.

#### [Web UI](#tab/ui)

Open the connection, change its address or its **Name** under **Edit
connection**, and choose **Save**.

#### [labctl](#tab/cli)

```sh
labctl ci-jobs connection update forge --forge-url https://git.example.com --name git
```

---

## Delete a connection

It deletes every run that came through the connection too, and can't be
undone. Delete the webhook on the forge as well, or it goes on sending to a
URL that refuses it.

#### [Web UI](#tab/ui)

Open the connection, and choose **Delete connection**, then **Delete
connection** again.

#### [labctl](#tab/cli)

```sh
labctl ci-jobs connection delete git
```

---

## When it's refused

| Code | Why |
|---|---|
| `ci_connection_name_taken` | the project has a connection of that name: give this one another |
| `validation_failed` on `forge_url` | the address isn't `http://` or `https://`, holds a user or a password, or is missing for Forgejo |
| `permission_denied` | you don't have `git_bindings.manage` in the project |
| `cluster_type_mismatch` | the project isn't a bare-metal project |
| `ci_connection_not_found` | the project has no such connection |

## Related

- [CI jobs](../monitoring/ci-jobs.md): how to read what comes.
- [GitOps](gitops.md): the other webhook, which syncs a repository's files
  with each push. It has its own URL and secret.
