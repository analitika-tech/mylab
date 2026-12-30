---
title: CI jobs
description: What GitHub's and Forgejo's runners do for a bare-metal project, from the forges' webhooks. The list of workflow runs, its filters and pages, a run's jobs, steps and earlier attempts, what each state means, what each forge doesn't send, how long runs are kept, and who sees them.
---

A bare-metal project often holds the servers that CI runners run on. Its
**CI jobs** page shows what those runners do: every workflow run that a
connected forge tells of, with its jobs, as they wait, run and end.

The forges tell mylab through their webhooks, which a project's
**connections** receive ([Connect GitHub and
Forgejo](../guides/connect-ci-jobs.md)). mylab asks a forge for nothing: it
holds no token of the forge, reads no logs, and needs nothing on the servers.
So it shows what a forge sends and nothing else, and nothing from before the
connection.

> [!NOTE]
> CI jobs aren't the project's [jobs](../provisioning/jobs.md), which are its
> playbooks on a schedule.

## Before you start

| To | You need |
|---|---|
| see the CI jobs and the connections | `project.read`, which every role in the project has |
| connect a forge, change a connection, replace its secret, delete it | `git_bindings.manage`, which `owner` and `maintainer` have |

Only a bare-metal project has CI jobs. In a project of another type, the page
is "Page not found", and the API answers `422 cluster_type_mismatch`.

> [!WARNING]
> Every member of the project sees everything that comes. A connection of an
> organization's webhook shows the names of all of its repositories, private
> ones too, with their branches, workflows and jobs.

## See the runs

A row is a run of a workflow, whatever its attempts, the one first heard of
last first.

#### [Web UI](#tab/ui)

1. In a bare-metal project, choose **Monitoring → CI jobs**. The list
   follows the runs live: no need to load it again.
2. Narrow it with **Repository**, a part of its full name, **Forge**,
   **State** and **Time**, and choose **Filter**. The filtered list is a link
   to share. **Clear** shows all again.
3. **Older runs** goes to the next page, and **Newest runs** back to the
   first.

Each row has the workflow, the repository, the branch and what started the
run, its state, how many of its jobs have ended, when it started and how long
it took.

#### [labctl](#tab/cli)

`run list` lists every run, or the first ones with `--limit`. `--status`,
`--result`, `--forge`, `--repository`, a part of the full name, `--connection`,
`--since` and `--until` narrow it:

```sh
labctl ci-jobs run list --limit 20
labctl ci-jobs run list --repository acme/shop --result failure
labctl ci-jobs run list --status running
labctl ci-jobs run list --forge forgejo --since 2026-01-01T00:00:00Z
```

---

## Open a run

#### [Web UI](#tab/ui)

1. Choose the workflow's name in the list.
2. **Jobs** has each job's state, its runner, the labels that it asked for,
   when it was queued and started, how long it took and when it ended. The
   job's name opens it on the forge, where its log is.
3. Open **3 of 8 steps** under a job for its steps. They show for GitHub
   alone.
4. **Earlier attempts** has the jobs that a rerun replaced.

**Open on GitHub**, or **Open on Forgejo**, opens the run on the forge.

#### [labctl](#tab/cli)

Take the run's ID from the list. `run jobs` lists its jobs, the ones that a
rerun replaced last, as `superseded`; `-o json` has their steps too:

```sh
labctl ci-jobs run get 01951c2e-7a8b-7c3d-9e4f-5a6b7c8d9e0f
labctl ci-jobs run jobs 01951c2e-7a8b-7c3d-9e4f-5a6b7c8d9e0f
labctl ci-jobs run jobs 01951c2e-7a8b-7c3d-9e4f-5a6b7c8d9e0f -o json
```

---

## The states

| State | A run | A job |
|---|---|---|
| Blocked | | waits for other jobs, or for an approval |
| Waiting | none of its jobs has started | waits for a runner |
| Running | a job has started, and the run hasn't ended | is on a runner |
| Succeeded, Failed, Timed out, Cancelled, Skipped | ended so | ended so |
| Ended, in the filter **Ended otherwise** | ended in another way, such as GitHub's `neutral` | the same |
| Unknown | hasn't ended, and nothing has told of it for 24 hours | its run ended, or is unknown, or a rerun replaced it, and its own end never came |

In the API and in `labctl`, a state is a `status`, `blocked`, `waiting`,
`running`, `completed` or `unknown`, and a completed one's `result`:
`success`, `failure`, `timed_out`, `cancelled`, `skipped` or `other`.

- **A rerun** starts the run's next attempt in the same row, which keeps its
  place in the list. The run then counts the latest attempt of each job. A
  rerun of the failed jobs alone keeps the others' results.
- **A run's result** is the forge's own, where GitHub's **Workflow runs**
  event says it. Otherwise it's its jobs' worst: a job that the workflow
  allows to fail makes the run failed here.
- **Deliveries that come twice, late or in another order** change nothing
  that's known already: a job that has ended never runs again.
- **An unknown run** isn't lost for good. When the forge sends the missing
  delivery again, the run gets its result.

## What each forge sends

| | GitHub | Forgejo |
|---|---|---|
| Workflow | its name | its file's name, such as `ci.yml` |
| What started the run | with the event **Workflow runs** | yes |
| Runner | its name | not sent: always empty |
| Labels | yes | yes |
| Steps | yes, up to 200 a job | not sent |
| Times | the forge's own | not sent: when the deliveries came, a few seconds late, shown as **about** |
| Jobs that wait for others | once they can start | from the start, as blocked |

A value that a forge doesn't send shows as "—", and as `null` in the API.

## How long they're kept

mylab keeps a run, with its jobs, for 30 days after the last delivery about
it, then deletes it. Deleting a connection deletes its runs at once. What's
kept is what the page shows; the rest of each delivery is dropped.

## When something's wrong

| You see | Why | What to do |
|---|---|---|
| No forge is connected yet | the project has no connection | [connect one](../guides/connect-ci-jobs.md) |
| No delivery has come yet | the forge has sent nothing that was accepted | [check the webhook](../guides/connect-ci-jobs.md#when-nothing-comes) |
| No run yet | deliveries come, but no workflow has run since | start a workflow |
| *A connection* had a delivery refused | its last delivery had a wrong signature, or couldn't be read | open the connection: it says why |
| How the run ended is unknown | no delivery about it for 24 hours | send the last one again on the forge |
| No link to the forge | the links that came don't go to the connection's address | [correct its address](../guides/connect-ci-jobs.md#change-a-connection) |

| Code | Why |
|---|---|
| `cluster_type_mismatch` | the project isn't a bare-metal project |
| `ci_run_not_found` | the project has no such run, or it was deleted after 30 days, or with its connection |
| `ci_connection_not_found` | the project has no such connection |
| `validation_failed` | a filter that isn't one, such as another status |

## Related

- [Connect GitHub and Forgejo](../guides/connect-ci-jobs.md)
- [Servers](../provisioning/servers.md): the servers that the runners run on,
  with their vitals.
- [A bare-metal project's containers](containers.md): what else runs there.
- [Provision servers from CI](../guides/provision-from-ci.md): the other way
  round, a CI job that uses mylab.
