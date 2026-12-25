---
title: Jobs
description: Run a project's playbook on a schedule, as its owner, with cron, a time zone, pauses, Run now and alerts when a job starts no run.
---

A **job** is a saved run with a schedule. At the times that its schedule
names, in its time zone, the master starts the run that
[`labctl run`](runs.md#start-a-run) would start, with the same playbook,
servers, mode, extra vars and timeout, and the same checks, on behalf of
the job's **owner**. Nightly backups, certificate renewals, patching and
cleanups need no cron outside mylab.

A job's runs are ordinary runs: the project's **Runs** lists them, they keep
their output, they can be cancelled, they go with the runs' retention, and a
run that fails raises `run_failed`, as any run does.

In the web UI, a project's jobs are under **Provisioning → Jobs**, and a
playbook's page lists its own, with **Schedule…**. With `labctl`, they're
`labctl job`, and in the API, `/api/v1/projects/{project_id}/jobs`.

## Before you start

| To | You need |
|---|---|
| list and read jobs, and preview a schedule | `jobs.read` |
| create, change or resume a job | `jobs.manage` and `playbook_runs.execute`, and a built-in's extra permissions, such as `join_tokens.manage` for `worker-install` |
| approve a job's playbook, as a creation does, and after it changes | also `playbooks.read`, for a project's playbook: you approve only what you may read. Everyone reads the platform's and the built-in ones |
| pause or delete a job, and read its extra vars' values | `jobs.manage` |
| run a job now | `playbook_runs.execute`, and a built-in's extra permissions |
| pick the playbook and the servers by name | `playbooks.read` and `servers.read` |

The `maintainer` and `owner` roles have all of these. `operator` and
`viewer` read jobs, without their extra vars' values, and `operator` runs
them now. `jobs.manage` is a sensitive permission: a job runs as root on
the project's servers, as its owner, while nobody watches.

## What a job is

| Setting | What it is | Rules |
|---|---|---|
| Name | its name in the project | a DNS label: lowercase letters, digits and hyphens, unique in the project |
| Description | what it does, for people | Markdown |
| Playbook | the project's playbook, a platform playbook with `--platform`, or a built-in one with `--builtin` | as a run's |
| Servers | the servers that each run targets | every server of the project, as it is at each run, when none is given: servers added later are included |
| Mode | each run applies the playbook, or is a dry run with `--check` | as a run's |
| Extra vars | Ansible's extra vars, as a JSON object | as a run's, up to 256 KiB |
| Timeout | how long each run may take | as a run's: the master's longest, at each run, when none is given |
| Schedule | when it runs | a cron expression of 5 fields, or a descriptor, below |
| Time zone | where the schedule's times are | an IANA name, such as `Europe/Sarajevo`: `UTC` when none is given |

A project has 50 jobs at most. Its jobs' runs are ordinary runs, which
the master's playbook runner executes a few at a time for every project
together, 4 unless its operator set another number
(`MYLAB_RUNNER_UIDS`): many jobs due at once queue their runs, which run
in turn, rather than all at once.

**The queue is fair between projects.** When a run ends while others
wait, its place goes to the next project in turn whose runs wait,
round-robin, and to that project's run that asked first. So a project with
many jobs that fire every minute delays another project's run by at most
one run of its own, for each project that waits, rather than by all of
them. Within a project, runs start in the order that they asked.

**What a job pins, and what it doesn't.** A job pins its playbook's content
([below](#the-owner)), and nothing else: each run gets the project's
variables, secret or not, as they are at that fire, and, for a job without
servers, the project's servers as they are then, as a run that someone
starts does. Whoever may change the project's variables
(`variables.update`) or add servers (`servers.create`) changes what a
job's next run gets, without approving anything: in the seeded roles, only
maintainers and owners may. Name the job's servers to keep servers added
later out of its runs.

The master keeps a job's extra vars sealed, with the project's key, since a
job needs them to run again, while a run keeps only their keys. Only holders
of `jobs.manage` read their values; everyone else who reads the job sees
their keys alone. A secret doesn't belong in an extra var: keep it in a
secret variable, which the playbook references as `{{ mylab_vars.NAME }}`,
and which the run masks in its output.

A job's extra vars are plain text, as every run's are (RUN-12,
[Runs](runs.md)): one that holds `{{`, `{%` or `{#` is refused when the job
is saved, with `extra_vars_templated`. A job saved before that, whose extra
vars hold a template, is refused when it fires, with the same code, which
`job_not_started` reports, and its extra vars stay as they were: change
them, with **Edit job** or `labctl job update -e`, to start its runs again.

## Schedules

A schedule is a standard cron expression of 5 fields, as crontab takes it:

| Field | Values |
|---|---|
| minute | 0 to 59 |
| hour | 0 to 23 |
| day of the month | 1 to 31 |
| month | 1 to 12, or `JAN` to `DEC` |
| day of the week | 0 to 6, Sunday first, or `SUN` to `SAT` |

Each field takes `*`, a value, a list (`1,15`), a range (`1-5`) and a step
(`*/10`, `0-30/5`). When both the day of the month and the day of the week
are restricted, a day that matches either one is a match, as in cron.

| Schedule | When |
|---|---|
| `0 2 * * *` | every day at 02:00 |
| `30 3 * * 1-5` | 03:30 from Monday to Friday |
| `*/15 * * * *` | every 15 minutes |
| `0 4 1 * *` | 04:00 on the first of each month |
| `@hourly`, `@daily`, `@weekly`, `@monthly`, `@yearly` | `0 * * * *`, `0 0 * * *`, `0 0 * * 0`, `0 0 1 * *` and `0 0 1 1 *`: each hour, and at midnight each day, each Sunday, on the first of each month, and on the first of January |

A job runs once a minute at most. A schedule refuses a seconds field, `@every`
and other intervals, and a time zone of its own: `422 schedule_invalid`. A
time zone that isn't an IANA name is `422 time_zone_invalid`.

### Daylight saving

A schedule's times are wall-clock times in its time zone. **A job never
runs twice for the same wall-clock time, and never misses one:**

- **A time that a clock change skips comes once, right after the jump.** In
  `Europe/Sarajevo`, clocks go from 02:00 to 03:00 on the last Sunday of
  March: a job at `0 2 * * *` or `30 2 * * *` runs at 03:00 that night, once.
- **A time that a clock change repeats comes once, the first time.** Clocks
  go back from 03:00 to 02:00 on the last Sunday of October: a job at
  `30 2 * * *` runs at 02:30 summer time, and not an hour later, at 02:30
  winter time.
- **Other times come once a day,** at their wall-clock time: a job at
  `0 4 * * *` runs at 04:00 both before and after a change.

A job of every hour runs once for each hour of the clock: 23 times on the
short day, when 02:00 comes at 03:00 with 03:00 itself, and 24 on the long
one, when the repeated hour from 02:00 to 03:00 runs once. A job of every
15 minutes skips the repeated hour's second pass in the same way.

**Clocks that change by half an hour follow the same rules.** On Lord Howe
Island (`Australia/Lord_Howe`), clocks go forward from 02:00 to 02:30 on
the first Sunday of October, and back from 02:00 to 01:30 on the first
Sunday of April:

- a job at `30 1 * * *` runs at 01:30 once on both nights: not again at
  02:30 in October, and not at the repeated 01:30 in April;
- a job at `0 2 * * *` or `15 2 * * *` runs at 02:30 in October, right
  after the jump, once, and at 02:00 in April, after the repeated half
  hour;
- `0 0`, `0 3` and every other time come once a day, on every day around
  the changes;
- a job of every hour runs 24 times on both days, and one of every 30
  minutes 47 times in October and 48 in April.

The master counts a schedule's times on the wall clock, day by day, and
only then finds when the zone's clock shows each one, so this holds for a
change of any length, in any zone.

Check a schedule before you save it: the preview prints its next 5 times,
in UTC, after now, or after a time that you give, such as the days around
the next clock change.

#### [Web UI](#tab/ui)

The job's form shows the schedule's next 5 times as you type it, and as you
change the time zone: each in the job's time zone, with its weekday and the
zone's abbreviation, such as `Tue 2026-12-22 02:00 CET`, which shows a clock
change (`CEST` after it); then in UTC; and in your own time zone, your
browser's, where it differs. A schedule that isn't one says why, in place of
the times. Without JavaScript, **Show next times** shows them.

The form's **Presets** fill a schedule in: **Hourly**, at the minutes of
**At**, **Daily at**, **Weekly on** a weekday, or **Monthly on** a day of the
month, at **At**. Choose one, then **Fill in schedule**, and change the cron
text if you need more.

#### [labctl](#tab/cli)

```sh
labctl job schedule-preview "30 3 * * 1-5" --time-zone Europe/Sarajevo
```

Lord Howe's clock change of 2026-10-04 has one 01:30 a day:

```sh
labctl job schedule-preview "30 1 * * *" --time-zone Australia/Lord_Howe \
  --after 2026-10-02T00:00:00Z
```

---

## Create a job

The checks of a run's start run at once on the job, with their errors, so a
broken job fails now rather than at night: the playbook, the servers, the
extra vars, which are plain text (`422 extra_vars_templated`), the timeout
and the variables that the playbook references (`422 variables_missing`). What's about the moment of a run
isn't checked then: whether the master can run playbooks, a run in
progress, and a server's new host key.

#### [Web UI](#tab/ui)

1. Open **Provisioning → Jobs**, and choose **New job**; or, on a playbook's
   page, a project's, a platform playbook's or a built-in's, choose
   **Schedule…**, which fills the playbook in.
2. In the drawer, give the job a **Name**, and optionally a **Description**.
3. Choose the **Playbook**: the project's, a platform playbook, or a built-in
   one.
4. Type the **Schedule**, or fill it in from **Presets**, and choose the
   **Time zone**: type to search the IANA names. It's UTC unless you choose
   another; the form never guesses yours. Check the next times below them.
5. Choose the **Mode**, **Apply** or **Dry run**, the **Servers**, none for
   every server of the project at each run, the **Extra vars**, a JSON object,
   and the **Timeout**, in minutes, empty for the master's longest. For a
   built-in, the extra vars are its parameters, which the field's hint lists.
6. Choose **Create job**. The job's page opens.

A problem shows at its field, with the API's message, and the notice above
the form has its code, such as `schedule_invalid` or `job_name_taken`.

#### [labctl](#tab/cli)

The project's playbook `backup`, every night at 02:00 in Sarajevo:

```sh
labctl job create nightly-backup backup --schedule "0 2 * * *" \
  --time-zone Europe/Sarajevo -e retain_days=14 --description "Backs up the databases"
```

A platform playbook, on two servers, each run at most 30 minutes:

```sh
labctl job create renew-certs renew-certificates --platform --schedule @weekly \
  --server web-1 --server web-2 --timeout 30m
```

A dry run each Monday, created paused: it runs once it's resumed:

```sh
labctl job create drift backup --check --schedule "0 6 * * 1" --paused
```

The jobs, and one job, with its next runs:

```sh
labctl job list
labctl job get nightly-backup
```

`labctl job create` takes the flags of `labctl run`: `--platform`,
`--builtin`, `--server`, `-e`, `--extra-vars-file` and `--check`, and
`--timeout`, besides `--schedule`, `--time-zone`, `--description` and
`--paused`.

---

## The owner

Whoever creates a job is its **owner**, and its runs start as them: each
run's creator is the owner, and it may do what they may do then, in the
project, no more. If they set the job up with a personal access token, its
runs may do no more than that token allows either.

**Taking a job over:** whoever changes or resumes a job becomes its owner,
with the token that they used, if any, or none with a session. A pause
doesn't change the owner, and **Run now** runs as whoever asks, not as the
owner.

**Nothing runs that its owner didn't approve.** A job keeps its playbook as
it was approved: its version, and the hash of its content, which the job's
page and `labctl job get` show as **Approved version** and **Approved
content**. Creating a job approves its playbook as it is, and so does a
change that names another playbook; either needs you to be able to read it
(`playbooks.read`, for a project's playbook). When the playbook changes
after that, by a member who may update playbooks, a git sync of its file, an
admin's change of a platform playbook, or an upgrade of mylab that changes a
built-in, the job's fires are refused with `playbook_changed`, which
`job_not_started` reports, until someone who holds `jobs.manage` and
`playbook_runs.execute`, and may read the playbook, reviews what changed,
and approves the content as it is now.

**An approval names the content that it approves**, by its SHA-256:

- `labctl job resume` shows what changed and asks, on a terminal, or takes
  `--approve <hash>`; it approves a job that isn't paused too.
- The job's page shows what changed, and has **Approve the current
  playbook**, or **Approve and resume** for a paused job.
- `labctl job update --approve <hash>`, and **Approve its content as it is
  now** in Edit job's form, approve it with a change.

A resume of a job whose playbook changed, paused or not, is refused without
an approval, with `409 playbook_changed`, which gives the hash of the
content now; so is an approval of content that changed again since you read
it. Nothing else approves anything: a change of the job's description,
schedule or servers keeps the approved content as it was. Each takes the job
over. **Run now** runs the playbook as it is, as whoever runs it.

At each fire, the master checks the owner again: they must be an active
user who holds `jobs.manage`, `playbook_runs.execute` and a built-in's extra
permissions in the project, within their token's limits. If they don't, the
job **pauses** with the reason `permission_lost`, rather than run as
somebody who may no longer run it. If the personal access token with which
they set it up was revoked or has expired, the job pauses with
`token_ended`. Either fires `job_not_started`. Someone who holds those
permissions resumes it, and takes it over.

> [!WARNING]
> **Known limits:** a job acts for its owner without a session, as a git
> binding does. With `MYLAB_MFA_REQUIRED` on, an owner who hasn't enrolled in
> MFA still has jobs that fire, and signing out everywhere doesn't stop
> them: pause or take over a person's jobs when they leave, or when their
> account is in doubt. Disabling or removing the user does stop them.

## When a job fires

The master looks for the jobs that are due every 15 seconds, so a job starts
within 15 seconds of its time. Each fire ends one of three ways, which the
job keeps as its **last fire**:

| Outcome | What happened | The next time |
|---|---|---|
| `started` | it started a run, which the last fire names | the schedule's next time after now |
| `waiting` | a run of the same playbook was queued or running in the project, which the last fire names: a project runs one run of each playbook at a time | stays as it was: the master tries again 15 seconds later |
| `refused` | its playbook changed since its owner approved it (`playbook_changed`), or the run's start refused it, with its error's code and message, such as `variables_missing`, `unknown_servers` for a server that was deleted, `host_key_pending`, `playbook_invalid`, `runner_unavailable`, or `extra_vars_templated` for extra vars, saved before RUN-12, that hold a template | the schedule's next time after now; `job_not_started` fires |

**Late is fine, double never.** A job that waits for a run in flight starts
once that run ends, and its next time is counted from then: the times that
passed while it waited are skipped, not stacked. A nightly job whose
previous run took 26 hours runs once, when it can, and then the next night.

**After the master was down**, a job whose time passed meanwhile fires once,
15 seconds after the master is back, and counts on from then.

A fire and its run are one: the run is created, and the job's next time
moves on, in one transaction, so a job never runs twice for one time, even
if the master stops right then. A job paused, changed or deleted while it
was being fired doesn't start with what it was before.

#### [Web UI](#tab/ui)

**Jobs** shows each job's last fire: **Started**, which links to its run,
with the run's status; **Waiting for this playbook's run in progress**, which
links to that run; or **Refused**, with its code. The job's page has the
refusal's message too, its next 5 runs, and its 10 newest runs, with **All its
runs**, which opens **Runs** filtered by the job. A `job_not_started` alert
shows on the job's page, and links to it from **Alerts**.

#### [labctl](#tab/cli)

```sh
labctl job get nightly-backup -o json | jq .last_fire
labctl playbook-run list --job nightly-backup
```

---

## Pause and resume a job

A paused job fires no more, and has no next run. Its reason says why:

| Reason | Who paused it |
|---|---|
| `user` | someone with `jobs.manage`, or the job was created paused |
| `permission_lost` | the master: the owner no longer holds what the job needs |
| `token_ended` | the master: the owner's token that set the job up was revoked or expired |

Resuming a job runs the creation's checks again, as you, and makes you its
owner. A job whose playbook changed since it was approved resumes only once
you approve the content as it is now, by its hash ([the
owner](#the-owner)): resume a job that isn't paused too, to approve its
playbook's change. A paused job's next time is the schedule's next after
now: the times that passed while it was paused are skipped. A job that
someone changed while you resumed it is `409 job_changed`: read it, and try
again.

#### [Web UI](#tab/ui)

On the job's page, choose **Pause**, or **Resume**. A paused job says why:
**Paused by** whom and when, or **Paused:** its owner can no longer run
playbooks in the project, or the access token that it was set up with has
ended, which the list shows too.

When you aren't the job's owner, the page says before you choose: **This job
will run as you from now on**, with the owner's name. When its playbook
changed since it was approved, the page says so, with the approved version
and the version now, and what changed when a run of the approved content is
still kept. Then **Approve the current playbook**, or **Approve and resume**
on a paused job, which has no plain **Resume** then, approves the content
that the page shows, by its hash: should it have changed again meanwhile,
nothing is approved, and the page says so. Those who may not read the
playbook see that it changed, and can't approve it.

#### [labctl](#tab/cli)

```sh
labctl job pause nightly-backup
labctl job resume nightly-backup
```

When the job's playbook changed since it was approved, `labctl job resume`
shows the approved version and hash, and the ones now, and what changed,
when a run of the approved content is still kept, then asks whether to
approve the content now. Off a terminal, as in a script, it's refused with
`playbook_changed`, whose message gives the hash now: read the change, and
approve it with `--approve`.

`--approve` takes the whole hash:

```sh
labctl playbook get backup -o json | jq -r .content_hash
labctl job resume nightly-backup --approve 6f1c…e2a9
```

---

## Run a job now

**Run now** starts the job's run at once, as you, not as its owner, with
the same answer as a run's start: the run, or the start's refusal, such as
`409 run_in_progress`. It works while the job is paused, and doesn't move
the job's next time. The run is the job's: the job's runs list it.

#### [Web UI](#tab/ui)

On the job's page, choose **Run now**. The run's page opens, and follows its
output, as any run's does. While a run of the same playbook is queued or
running, the job's page says that **This playbook has a run queued or
running**, with its link.

#### [labctl](#tab/cli)

```sh
labctl job run nightly-backup --follow
```

`--follow` follows the run as `labctl run --follow` does, and exits with 0,
1 or 2 for succeeded, failed or cancelled.

---

## Change or delete a job

A change replaces the settings that it gives, and runs the creation's checks
on the whole job, as you: you take the job over. It approves the playbook's
content only when it names another playbook, which it approves as it is, or
names the content now by its hash ([the owner](#the-owner)); otherwise the
content that was approved stays. A paused job stays paused.

A job's deletion keeps its runs, as runs of no job. A playbook that a job
runs can't be deleted: `409 playbook_has_jobs` names each job, as
`job.<id>`, with its name. Delete the jobs, or change their playbook, first.
A playbook that git manages and that's missing from git stays, as it does
for runs, and its jobs keep running it.

#### [Web UI](#tab/ui)

On the job's page, choose **Edit**: the drawer has the job's form, filled in,
and says, when you aren't the owner, that **This job will run as you from now
on**. **Save job** takes the job over. When the job's playbook changed since
it was approved, the drawer shows what changed, and **Approve its content as
it is now**, which saving approves only when it's checked, and while the form
keeps the job's playbook; otherwise its fires stay refused, which the page
says once it's saved. A job's timeout can't be taken off once it's set:
change it, or delete the job and create it again.

To delete a job, choose **Delete job** at the end of its page, then **Delete
job** again. Deleting a playbook that jobs run lists them on the playbook's
**Delete playbook** page, each linked to its page in the project.

Only those who hold `jobs.manage` see the extra vars' values, on the job's
page and in its form; everyone else sees their keys.

#### [labctl](#tab/cli)

```sh
labctl job update nightly-backup --schedule "30 1 * * *" -e retain_days=30
labctl job update nightly-backup --all-servers --no-extra-vars
labctl job delete nightly-backup
```

`labctl job update` takes `job create`'s flags, and `--name`, `--playbook`
with `--platform` or `--builtin` for another kind, `--all-servers`,
`--no-extra-vars`, and `--approve <hash>`, which approves the playbook's
content now. `-e` and `--extra-vars-file` replace every extra var.

---

## Alerts

| Rule | When it fires | What resolves it |
|---|---|---|
| `job_not_started` | a due job started no run: its playbook changed since its owner approved it (`playbook_changed`), the start refused it, or the master paused it for `permission_lost` or `token_ended`. Its target is the job, and its summary gives the reason and the code. A warning, at once | the job's next started run, a user's pause, resume or change, or its deletion |
| `run_failed` | a job's run failed, as any run that fails | the playbook's next successful run |

A job that waits for a run in flight raises nothing: that run's own alerts
apply. [Alerts](../monitoring/alerts.md) says how to be notified.

## Audit

A job's creation, change, deletion, pause, resume and Run now are recorded
as `job.created`, `job.updated`, `job.deleted`, `job.paused`, `job.resumed`
and `job.run_requested`, by the user, with the extra vars' keys and never
their values. A pause by the master is `job.paused` by `system`, with the
reason, and a refused fire `job.fire_refused` by `system`, with the code,
once for each refusal: a job refused the same way at each fire, such as one
of every minute whose playbook's change waits for an approval, records it
once, and again once the refusal, its playbook's content, or the job
changes. Each run that a job starts records `playbook_run.started` by its
owner, with the job's ID and `scheduled`, or by whoever asked for Run now,
with the job's ID. The events of a creation, a change and a resume have the
approved playbook's version and content hash, and `previous_content_hash`
when they approve other content.

## Related

- [Runs](runs.md): what a job's runs are, and why a start is refused.
- [Which kind of playbook](../guides/playbooks.md#on-a-schedule), and a
  nightly backup on a schedule.
- [Provision servers from CI](../guides/provision-from-ci.md): work on a schedule
  belongs in a job, not in a CI cron.
- [Personal access tokens](../account/tokens.md), with which a job can be set
  up, and which pause it when they end.
