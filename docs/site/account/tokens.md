---
title: Personal access tokens
description: Tokens that authenticate as you, for scripts, CI jobs and labctl, per project, with some of your project permissions; creating, using, listing and revoking them, the presets, what a token can't do, and what stops with it.
---

A **personal access token** authenticates as you, as a session does, where
nobody can sign in through a browser: a script, a CI job, or `labctl` in
CI. It's `mlp_` and 52 characters, sent as `Authorization: Bearer mlp_…`.

**A token works per project.** On each request, it may do only what **all**
of these allow:

- your permissions, as they are at the time of the request;
- the token's own permissions, project permissions that you choose when you
  create it, among those that you hold;
- the token's projects, one or more. Every other project is a 404 for the
  token, and missing from its lists, and nothing of the platform's own is
  visible to it.

So a token never does more than you may do now: when you lose a role, your
tokens lose it from their next request. **Once a token is revoked or
expired, it does nothing more,** nor does what it set up ([below](#what-stops-with-a-token)).
Each token has a name and an expiry, 1 to 366 days after its creation: no
token lives forever.

## Before you start

- **Only a session manages tokens.** Create, list and revoke your tokens
  while you're signed in to the web UI, or logged in to `labctl` with
  `labctl login`. A token gets a 403 `session_required` from them.
- **A token holds project permissions alone,** each of which you hold now in
  each of its projects. A platform permission, such as `users.manage` or
  `alerts.read_all`, is refused with a 422 `token_permission_not_allowed`.

| To | You need |
|---|---|
| create, list and revoke your own tokens | a session |
| list a user's tokens | `users.read` |
| revoke a user's token | `users.manage`, and every platform permission that the user holds |

## Create a token

#### [Web UI](#tab/ui)

1. Open your account: choose your name in the header. Under **Personal
   access tokens**, choose **Create token**.
2. Name it, and choose when it expires: in 30, 90, 180 or 366 days, or on a
   date, at 00:00 UTC that day.
3. Check its **Projects**, one or more, then choose **Show their
   permissions**. If you see a single project, it's checked already.
4. Choose its **Permissions**: a preset, whose line lists its permissions,
   or the ones that you check. The form offers only project permissions
   that you hold in every checked project.
5. Choose **Create token**. Your account page shows the token once, with a
   copy button, and how to use it. Keep it in your CI's secrets right away:
   no page shows it again, not even a reload of that one.

What the API refuses shows under its field: a name that one of your active
tokens has, a permission that you don't hold in each of the token's
projects, a platform permission, or a project that you don't see.

#### [labctl](#tab/cli)

```sh
labctl token create ci --preset provisioning --limit-project shop --expires-in 90d
```

It prints the token alone on stdout, once: mylab keeps only its hash. Keep
it in your CI's secrets right away.

- `--permission` adds one permission of the catalog, such as `servers.read`,
  and may be repeated. `labctl role permissions` lists the catalog. There's
  no wildcard.
- `--preset` adds a preset's permissions. `labctl token presets` lists the
  presets:

  | Preset | Permissions | For |
  |---|---|---|
  | `provisioning` | `join_tokens.manage`, `playbook_runs.execute`, `playbook_runs.read`, `servers.create`, `servers.read`, `servers.update`, `ssh_keys.read`, `workers.read` | creating VMs with a platform playbook such as `create-vm`, adding them as servers, installing their workers and forming their cluster: [Provision servers from CI](../guides/provision-from-ci.md) |

- `--limit-project` names a project in which the token works, by its name or
  ID, and may be repeated. It's required: a token works per project.
- `--expires-in` is a number of days, such as `90d`, or a duration, such as
  `36h`: from a day to 366 days.

#### [curl](#tab/api)

With a session's token, from the web UI or a sign-in:

```sh
curl -H "Authorization: Bearer $SESSION" -H 'Content-Type: application/json' \
  -d '{"name":"ci","permissions":["servers.read"],"project_ids":["<project ID>"],"expires_at":"2027-03-17T00:00:00Z"}' \
  %%public_url%%/api/v1/me/tokens
```

`project_ids` is required. The answer, a 201, holds the token in `token`,
which no other answer shows.

---

Seven days before a token expires, you get an email. A token can't be
extended: create another, and replace the old one where it's used.

## Use a token

#### [labctl](#tab/cli)

In CI, set two variables, and give `--project` to each command, since there's
no context to keep a default project in. The token comes from your CI's
secrets, and `auth status` says what it allows, and when it expires:

```sh
export MYLAB_URL=%%public_url%% MYLAB_TOKEN=mlp_…
labctl server list --project shop
labctl auth status
```

`MYLAB_TOKEN` takes the place of the current context, and writes no config
file. On a machine of your own, `labctl login` can keep a token in a context
instead, as it keeps a session. With `-`, it reads the token from stdin, or
asks for it, without echo, on a terminal:

```sh
labctl login %%public_url%% --token-file -
```

`labctl logout` then deletes it from labctl's config, without revoking it.

#### [curl](#tab/api)

`/api/v1/me` answers with `auth`, which says what the token allows:

```sh
curl -H "Authorization: Bearer $MYLAB_TOKEN" %%public_url%%/api/v1/projects
curl -H "Authorization: Bearer $MYLAB_TOKEN" %%public_url%%/api/v1/me
```

---

A run or a deployment that a token started finishes even if the token is
revoked or expires meanwhile. The audit log names the token, by its ID, in
each event of a request that used it.

## What a token can't do

A token can't manage your account. These answer it with a 403
`session_required`:

- everything under `/api/v1/me`, except `GET /api/v1/me` and
  `GET /api/v1/me/permissions`: your tokens, your sessions, your password,
  your display name, and your alert silences, thresholds, saved filters and
  notification rules;
- signing out, and approving or denying a device login, which would turn the
  token into a session.

A token holds no platform permission: it never manages users, roles,
invites, or the platform's playbooks, variables or repositories, and never
reads across projects. It sees none of the platform's own data: no platform
alerts, notes, events or company docs. It still reads the shared catalogs
that a project's work needs: the platform playbooks, to run one such as
`create-vm`; the git repositories' names and URLs; the roles; the built-in
playbooks; and the alert rules. An admin's token isn't an
admin either: the few choices that only the `admin` role makes, such as a
Kubernetes project's cluster kinds and an undeploy's `delete_crds`, need a
session. And a token acting on its own user through the user administration
gets a 403 `session_required`.

## What stops with a token

**Once a token is revoked or expired, it has no more way to do anything.**
What it set up that acts later on its own records it, and stops with it:

| What the token set up | Once the token is revoked or expired | Taken over by |
|---|---|---|
| a git binding that it created, resumed or last changed the auto-deploy of | it pauses, and says that its token ended | a resume or a change with a session or another active token |
| an alert check that it created or changed, a URL's or a command's | it's skipped, with `skipped_at` and `skipped_reason`, and its alerts stay as they are | a change with a session or another active token |
| a webhook that it created or rotated | its triggers are ignored, with the reason `personal_access_token_revoked` or `personal_access_token_expired` | a rotation with a session or another active token |
| a join token that it created | it's revoked with the token, and never expires after it | — |
| a [job](../provisioning/jobs.md) that it created, changed or resumed | it pauses at its next fire, with the reason `token_ended`, and `job_not_started` fires. While the token is active, its runs may do no more than the token allows | a resume or a change with a session or another active token |

What was only queued when the token ended doesn't start: a binding's sync
applies nothing, a binding's auto-deploy that waited for another deployment
is dropped, and so is a refresh that a webhook of the token's, or the token
itself, queued. An expiry stops them as a revocation does. A playbook run
or a deployment that a token started, and that's already running when the
token ends, finishes: stopping it midway would leave a stack or a server
half-changed. Only its streams end. A check's **Run now** answers that it's
skipped.

> [!NOTE]
> **Known limit: while its token is active, a git binding syncs with your
> permissions in its project,** not with the token's list. So a token that
> holds `git_bindings.manage` in a project can set up a binding that creates
> stacks, resources and playbooks there, as you may. The project still
> bounds it: the binding acts only in the token's project.

## List and revoke tokens

#### [Web UI](#tab/ui)

- **Yours:** your account page's **Personal access tokens** lists them, with
  their permissions, projects, expiry and last use. Those that ended in the
  last 30 days are greyed, and say why. **Revoke**, on an active one, shows
  the token and asks you to confirm.
- **A user's:** under **Administration → Users**, the user's page lists
  their tokens to a holder of `users.read`. A holder of `users.manage` who
  may change the user has **Revoke** there too.

#### [labctl](#tab/cli)

Your own: `token list` lists the active ones, and those that ended in the
last 30 days. A revoked token gets a 401 from the next request on:

```sh
labctl token list
labctl token get ci
labctl token revoke ci
```

An admin, for anyone's:

```sh
labctl user token list ada@example.com
labctl user token revoke ada@example.com <token ID>
```

#### [curl](#tab/api)

```sh
curl -H "Authorization: Bearer $SESSION" %%public_url%%/api/v1/me/tokens
curl -X DELETE -H "Authorization: Bearer $SESSION" %%public_url%%/api/v1/me/tokens/<token ID>
```

---

A revoked token gets a 401 from its next request, the streams that it
opened end within a minute, and what it set up stops ([above](#what-stops-with-a-token)).
When a user is disabled or removed, their tokens are revoked. A password change doesn't revoke them: revoke them yourself.
Revoked and expired tokens stay listed for 30 days, and then go: the audit
log keeps their history, as `token.created` and `token.revoked`.

## When it goes wrong

| What you see | Why, and what to do |
|---|---|
| 422 `token_permission_not_allowed`, naming permissions | they're platform permissions: a token holds project permissions alone |
| 422 `token_permission_not_held`, naming permissions | you don't hold them now in each of the token's projects |
| 422 `token_project_invalid` | the token names no project, or one that you don't see |
| 409 `token_name_taken` | one of your active tokens has the name: choose another, or revoke that one |
| 422 `token_limit_reached` | you have 50 active tokens, the most: revoke one |
| 403 `session_required` | the operation manages your account: use a session |
| 401 `token_expired` | the token has expired: create another |
| 401 `unauthenticated` | the token is revoked, unknown, or its user isn't active any more |

## Related

- [Log in with labctl](../cli/login.md), and in CI.
- [Provision servers from CI](../guides/provision-from-ci.md), with the preset
  `provisioning`.
- [Webhooks](../administration/webhooks.md): a webhook's URL refreshes one
  service or workload, and nothing else, which is narrower than any token.
