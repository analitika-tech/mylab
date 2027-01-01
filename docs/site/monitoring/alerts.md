---
title: Alerts
description: The alerts that mylab raises by itself from the clusters' state, the workers' vitals and failed runs and deployments, from a project's own URL and command checks, and from notes' dates; the built-in rules and their durations, an alert's states and history, who sees which alerts, your own silences, thresholds and saved filters, and how you're told by email or webhook.
---

mylab watches its projects all the time, and raises an **alert** when
something needs a person: a service that runs fewer tasks than it desires, a
worker that went away, a disk that fills, a deployment that failed. Alerts
are shared facts: one fires the same for everyone who may see its project,
and stays in its history once it has resolved.

## Before you start

| To | You need |
|---|---|
| see a project's alerts, as a list and live | `alerts.read`, which every default project role has |
| see every project's alerts, deleted projects' too | `alerts.read_all`, a platform permission, which admins have |
| silence alerts for yourself, set your own thresholds, save your filters, and be told by email or webhook | nothing: they're your own |
| see a project's custom checks | `alerts.read` |
| create, change, run and delete a project's custom checks | `alerts.checks.manage`, which `maintainer` and `owner` have; creating or changing a command check `servers.exec` too |

The rules are built in, the same for every project, and nobody needs a
permission to list them.

## The rules

Each rule has a source, a condition, how long the condition must hold before
the alert fires, and a severity.

| Rule | Source | Condition | Holds for, severity |
|---|---|---|---|
| `worker_disconnected` | attention | a server's worker isn't connected | 2 min, critical |
| `node_down` | attention | a node of the cluster isn't ready, or a server isn't a node of the project's cluster | 2 min, critical |
| `cluster_unavailable` | attention | no worker of the project's cluster answers for it | 1 min, critical |
| `service_down` | attention | a Swarm service runs fewer tasks than it desires, a task that Swarm stops not counted, or a Kubernetes workload has fewer pods ready | 3 min, critical |
| `host_key_changed` | attention | a server presented another host key than the pinned one | at once, critical |
| `disk` | vitals | a server's root filesystem, Docker's data root, or a local disk mounted under `/mnt`, `/media` or `/srv`, is over 85% full, or over 95% | 5 min, warning, then critical |
| `memory` | vitals | a server's memory is over 90% used | 10 min, warning |
| `cpu` | vitals | a server's CPU is over 90% busy | 15 min, warning |
| `volume_missing` | vitals | the directory of a stack's local bind volume, under `/mnt`, `/media` or `/srv`, doesn't exist on a server: the disk that held it may be gone | 1 min, critical |
| `container_restarting` | vitals | in a bare-metal project, a [container](containers.md)'s restart policy restarted it 3 times or more within 10 minutes; a restart by a person doesn't count | at once, warning |
| `run_failed` | event | a playbook run failed, or timed out | at once, warning |
| `job_not_started` | event | a due [job](../provisioning/jobs.md) started no run: its playbook changed since its owner approved it (`playbook_changed`), the start refused it, or the master paused it, since its owner lost a permission that it needs (`permission_lost`) or the token that set it up ended (`token_ended`) | at once, warning |
| `deployment_failed` | event | a stack's or a resource's deployment failed | at once, critical |
| `custom_check` | check | one of the project's [custom checks](#custom-checks) failed | the check's own |
| `reminder_due` | note | a [note's date](../guides/notes.md#dates-and-alerts), with its alert on, is within its first lead time, or has passed | at the first lead time, warning, then critical at the date |

**The sources:**

- **Attention** is what the project's [inventory](inventory.md) lists under
  Attention. The master evaluates every project's items every 30 seconds,
  from the same answers of the cluster as the cluster's pages, so the
  alerts add no work of their own to the workers. When the cluster doesn't
  answer, its services' alerts stay as they are: unknown isn't healthy.
- **Vitals** are each worker's report of its host, every 10 seconds: a
  report must be over the threshold for the whole duration. Docker's data
  root on the root filesystem is one disk, and one alert. **`disk` watches
  only the disks that the vitals list:** the root's, Docker's data root's,
  and those mounted under `/mnt`, `/media` or `/srv`. A disk mounted
  anywhere else isn't watched, and a disk that's gone simply isn't listed
  any more: mount data disks under `/srv`, and keep the stacks' bind
  volumes there, so that `volume_missing` notices when one goes
  ([Workers](../provisioning/workers.md#disks)).
- **Events** are the end of a run or a deployment. The next successful run
  of the same playbook resolves a `run_failed`, and the next successful
  deployment of the same stack or resource a `deployment_failed`. Deleting
  the playbook, stack or resource resolves its alerts. A job's fire that
  started no run raises `job_not_started`, whose target is the job, and
  whose summary gives the reason and the code, such as
  `playbook_changed` or `variables_missing`; the job's next started run
  resolves it, and so do a
  user's pause, resume or change of the job, and its deletion. A fire that
  waits for a run of the same playbook in flight raises nothing, and a
  job's run that fails raises `run_failed`, as any run does.
- **Notes** are the notes' dates, which the master checks every 30 seconds,
  and at once when a note changes. A note's `reminder_due` fires as a
  warning at its first lead time, 30 days before its date by default, and
  each further lead time, 7 days and 1 day before by default, is a change of
  the alert, which tells those who chose to be told again; it turns critical
  once the date has passed. Marking the note done, archiving or deleting it,
  or moving its date out of its lead time resolves it. Its figure is the
  lead time that it reached, in seconds, and 0 once the date has passed. The
  lead times are the note's own, which `MYLAB_ALERTS_DURATION_SCALE`
  doesn't scale. A platform note's alert is of no project: only holders of
  `alerts.read_all` see it ([below](#who-sees-what)).

A few conditions don't raise alerts, since someone chose them, or there's
nothing to watch yet: a Swarm node that's drained or paused, a cluster that
was never formed, and a project without workers. A Kubernetes workload whose
pods are all ready while a new rollout's pod fails isn't `service_down`: its
deployment fails, which `deployment_failed` covers.

## An alert's states

An alert is a rule firing for one of a project's targets: a server, a node,
the cluster, a service, a Kubernetes workload, a run, a deployment, a custom
check, a job, or a note, a project's or the platform's.

- **pending:** the condition holds, for less than the rule's duration so far.
  A pending alert whose condition ends before its duration never fired, and
  is gone: a deploy's normal restarts don't leave alerts behind.
- **firing:** the condition held for the rule's duration.
- **resolved:** the condition ended. If it holds again, that's a new alert.

A `disk` alert fires as a warning, and goes up to critical once the disk has
been over 95% for 5 minutes; it doesn't go back down. Each change is in the
alert's history, with its time and its figure, such as the disk's percent.

**When the master restarts,** pending and firing alerts continue from where
they were: a firing alert doesn't fire again, and nothing resolves while the
master is down. A `reminder_due` keeps the lead time that it reached, so
that nobody is told of it twice. **Deleting a project** resolves its alerts, which stay in
the history.

**The history** is kept for `MYLAB_ALERTS_RETENTION`, by default as long as
the audit log, after an alert resolved ([Configuration](../operations/configuration.md)).
Alerts aren't in the audit log, which a constant flow would flood.

## See the alerts

#### [Web UI](#tab/ui)

**Operations → Alerts**, at `/alerts`, is a table of the alerts of the
projects that you may see, or of every project for an admin: firing first,
then pending, then what resolved in the last day. Each row has the
severity, the alert, which opens its page, the project, which opens the
project's Alerts page, the target, which opens its page (a server, a
service's drawer, a run, a deployment, a note, …), since when, and the
state. A platform note's `reminder_due`, of no project, shows **Platform**,
and opens the note under **Platform notes**. The
side navigation's **Alerts** link counts the alerts that fire and that you
haven't silenced, colored by the highest severity.

The home page, after you sign in, is the list of your projects. Above it,
while something fires or is pending, a bar counts the same alerts: those
that fire, by severity, and those that are pending, without those that your
silences match. **View the alerts** opens the table. A project's overview
has the same bar for the project's alerts.

**A project's Alerts page,** right after **Overview** in its side
navigation, is the same live table for that project alone, with the same
filters but Project, and the same silence menus. Its **Alerts** link counts
the project's alerts that fire and that you haven't silenced. A project
that you aren't a member of has no Alerts page for you: it's a 404.

**On a target's own page,** its alerts that are pending or firing come first,
each with its silence menu, and a link to the project's Alerts page: a
service's drawer and a Kubernetes workload's, a server's page, a worker's
(with its server's), a run's and a deployment's. The project's **Overview**
sums up what fires, by severity, and what's pending, while anything does.

An alert's page has its history, pending, firing and resolved, with their
times and figures, a link to its target, and your silences that match it.

On a phone, each row stacks its cells, each with its label.

**Alerts and the inventory's Attention** half overlap. Attention is what
needs attention now, as the cluster answers; an alert is what lasted long
enough to fire, with its history and your silences. Most alerts come from an
Attention item, but some items never fire one, such as a stack that runs
but that mylab doesn't manage, a service whose update is paused while all
of its tasks run, whose failed deployment raises `deployment_failed`, or a
cluster that was never formed; and the vitals, the runs, the deployments
and the custom checks raise alerts of their own.

#### [labctl](#tab/cli)

The default project's alerts, or another's, as its Alerts page lists them;
then some of them; every project's, with `alerts.read_all`; one alert, with
its history; and the rules:

```sh
labctl alert list
labctl alert list --project <project>
labctl alert list --state firing --severity critical
labctl alert list --rule disk --project kube
labctl alert list --platform
labctl alert get <alert>
labctl alert rule list
```

Without a default project, `alert list` lists every project's alerts that
you may read. `--since 2026-12-15T09:00:00Z` lists those that were pending or
firing at or after that time.

---

## Watch the alerts as they come

#### [Web UI](#tab/ui)

The Alerts page is live: a new, changed or resolved alert shows without a
reload, and so does the count in the side navigation. When the connection
drops, the page says **Reconnecting…**, and catches up once it's back.

#### [labctl](#tab/cli)

It watches until Ctrl-C:

```sh
labctl alert watch
```

Every project's, as JSON:

```sh
labctl alert watch --platform -o json
```

Each line is a change, `pending`, `firing`, `resolved` or `cleared` (a pending
alert that ended before its duration), with the severity, the rule, the
target and the summary, and `(silenced)` when one of your silences matches
it. With `-o json`, each line is `{"change": …, "alert": …}`. `--silenced
hide` leaves out the silenced ones.

---

## Silences

A **silence** hides alerts **for you alone**: everyone else still sees them,
and nothing changes for them. It's the way to handle what you know about.
The CPU of a CI runner, for example, is at 100% whenever jobs run, which
`cpu` alerts on: silence it for yourself, always, and those alerts stay out
of your way, while someone who runs the runners still sees them.

A silence matches alerts by a rule, a project, a target, a severity, or a mix
of them: an alert that matches each one that's given is silenced for you.
Or it silences one alert: that alert's rule on its target. It lasts always,
until a time, or until that alert resolves, when it ends by itself. Once it
ends, an alert that it silenced comes back to you, if it still fires.

Silenced alerts stay in your list, marked silenced, unless you hide them.
Silences need no permission, aren't audited, are listed only to you, and go
with your account.

#### [Web UI](#tab/ui)

Each firing or pending row on **Alerts**, and an alert's page, has
**Silence**: for an hour, 8 hours, a day or a week, until it resolves, or
always (this rule on this target), with a comment. The row leaves your
table; **Filters → Silenced alerts → Show, marked** brings it back, marked
Silenced.

**Silences and notifications** (`/settings/alerts`) lists your silences,
each with what it matches, when it ends and its comment: **Change** sets a
new end, and **End** ends it.

#### [labctl](#tab/cli)

The CI runners' CPU, always:

```sh
labctl alert silence create --rule cpu --target server:runner-1 --comment "Forgejo Actions"
```

One alert, for an hour, or until it resolves:

```sh
labctl alert silence create --alert <alert> --for 1h
labctl alert silence create --alert <alert> --until-resolved
```

Your silences: `update` takes `--for`, `--always` or `--comment`. Then the
alerts without the silenced ones: `--silenced` is `hide`, `only`, or `show`,
the default:

```sh
labctl alert silence list
labctl alert silence update <silence> --for 8h
labctl alert silence delete <silence>
labctl alert list --silenced hide
```

`--target` takes `type:name` or `type:ID`: a server's and a service's name are
looked up in the project. Another user's silence doesn't exist for you: `404
alert_silence_not_found`. You may have 1000 silences.

---

## Your thresholds

A **threshold** of yours raises the level of a vitals rule, `cpu`, `memory`
or `disk`, **for you alone**: the rule's alerts stay hidden from you until
their value has been above your threshold for its duration. Everyone else
still sees them as the rule raises them. The CPU of a CI runner, for
example, is at 100% whenever jobs run: a `cpu` threshold of 100 on the
runners hides those alerts from you always, while `cpu` still tells you
about every other server.

- **It's at or above the rule's default,** up to 100: `cpu` 90, `memory` 90,
  `disk` 85, its warning level. The alerts are raised once, for everyone,
  so a threshold can hide them from you, but not raise more of them. One
  below the default is a `422 validation_failed`.
- **Its duration** is how long the value must stay above it: the rule's own
  without one (`cpu` 15 min, `memory` 10 min, `disk` 5 min), up to 7 days,
  or 0 for at once. `MYLAB_ALERTS_DURATION_SCALE` scales it, as it scales
  the rules'.
- **It applies to every server, a project's, or one server** (or a worker
  without one, as in a connected cluster). The most specific of yours that
  matches an alert applies: a server's, then a project's, then every
  server's. A threshold of the same rule, project and server replaces
  yours.
- **A hidden alert is left out of your list, your live table, and your
  notifications.** Its page still shows it, with your threshold. Once its
  value has been above your threshold for its duration, it shows to you,
  and your notification rules send its firing then; when its value drops
  under your threshold, it's hidden again. A resolved alert stays as your
  threshold last left it.
- **A new or changed threshold applies at once** to the alerts that are
  pending or firing: their time above it starts again. Deleting it brings
  the alerts that it hid back to you, unless a less specific threshold of
  yours applies to them.

Thresholds need no permission, aren't audited, are listed only to you, and
go with your account. You may have 1000.

#### [Web UI](#tab/ui)

**Silences and notifications** (`/settings/alerts`) has **Thresholds**: each
of yours, with what it applies to and when its alerts show, and **Delete**;
then **Set a threshold**, of a rule, for every project that you may read or
one, with **Show above (%)** and **For**, such as `30m` or `2h`.

A `cpu`, `memory` or `disk` alert's page has **Set your threshold**, for its
server: **Show above (%)** and **For**. When your threshold applies, **About**
shows it under **Your threshold**, and an alert that it hides is tagged
**Hidden by your threshold**.

#### [labctl](#tab/cli)

The CI runner's CPU, always, for you:

```sh
labctl alert threshold set cpu --above 100 --target server:runner-1
```

Memory over 97.5% for an hour, in a project; and disk over 90% on every
server, for disk's 5 minutes:

```sh
labctl alert threshold set memory --above 97.5 --for 1h --of-project shop
labctl alert threshold set disk --above 90
```

Your thresholds; and an alert that one hides, which `alert get` shows as
**Hidden by your threshold, …**:

```sh
labctl alert threshold list
labctl alert threshold delete <threshold>
labctl alert get <alert>
```

`--target` takes `server:name`, `server:ID` or `worker:ID`, a server's name
looked up in `--of-project`, or else in the context's project. `labctl alert
get -o json` has `threshold`, yours that applies, and `hidden`. Another
user's threshold doesn't exist for you: `404 alert_threshold_not_found`.

---

## Saved filters

The web UI's **Alerts** page keeps your filters of the alerts, severity, project,
rule, target, state and whether silenced alerts show, and restores them on
your next visit. They're your own, and go with your account.

#### [Web UI](#tab/ui)

**Filters**, above the table, has severity, project, rule, target, state
and whether silenced alerts show. **Apply filters** saves them for you, and
the page restores them on your next visit, from any browser. **Clear**
clears them.

A project's Alerts page has the same filters but Project. They're in its
address, so a link keeps them, but they aren't saved: your saved filters are
the **Alerts** page's.

#### [labctl](#tab/cli)

`view set` replaces what was saved:

```sh
labctl alert view get
labctl alert view set --severity critical --silenced hide
```

---

## Notifications

Nobody is told about alerts by default: a new user sees them only in the
list. A **notification rule** of yours tells you about the alerts that you
may read, by **email**, to your address, or by **webhook**, a POST to a URL
of yours, such as a Slack or Mattermost incoming webhook's. Rules are your
own, as silences are: they need no permission, aren't audited, are listed
only to you, and go with your account. You may have 100.

A rule sends the alerts that match each of its matchers that's given, none
needed: a rule, a project, a target. Its **minimum severity**, `warning` by
default, sends every alert, and `critical` only the critical ones. It sends
when an alert **fires**, or its severity goes up, and when it **resolves**,
or one of the two (`--on`).

- **Your silences hold its messages back.** An alert that fires while one
  of your silences matches it sends nothing; when the silence ends, expired
  or deleted, while the alert still fires, the rule sends its firing then.
  If it resolves first, the rule sends nothing of it, since it never told
  you that it fired. An alert that one of your thresholds hides is held
  back the same way, until it shows to you.
- **Emails** go to your address as it is when they're sent, from the
  master's outbox. They wait a minute from the first change: up to 10
  changes then go one email each, and more go as one email that lists them,
  so that an outage doesn't flood your inbox. Two rules that match one
  change send one email.
  On a master [without email](../operations/install.md#email), you can't add
  such a rule, and those from before are paused.
- **Webhooks** get one POST for each change, at once. One that fails, or
  doesn't answer with a 2xx within 10 seconds, is tried again as the
  outbox tries an email: after 30 seconds, then twice as long each time, up
  to 30 minutes, 10 times. The rule shows its last error. The master
  connects to no loopback, link-local or metadata address, and follows no
  redirect; private addresses are fine. The URL is stored encrypted, since
  it can hold a token, and shown only by its host.
- **Access is checked as each message goes:** a project that you can no
  longer read sends you nothing more.

A webhook's POST is JSON, with `text`, which Slack and Mattermost show:

```json
{
  "change": "firing",
  "alert": {
    "id": "01a27985-1ddf-7177-918b-7ce665216e36",
    "rule": "service_down",
    "severity": "critical",
    "project_id": "01a27985-1dde-76c6-91c6-dcfd5bc49c04",
    "target": {"type": "service", "id": "u3l1kd0m0c4m", "name": "shop_web"},
    "state": "firing",
    "summary": "Service shop_web: 0 of 1 tasks run",
    "value": 0,
    "started_at": "2026-12-15T09:00:00Z",
    "fired_at": "2026-12-15T09:03:00Z",
    "resolved_at": null,
    "silenced": false
  },
  "text": "Firing, critical, in shop: Service shop_web: 0 of 1 tasks run"
}
```

`change` is `firing` or `resolved`, and `alert` is the alert as
`labctl alert get` shows it, without its history. A platform note's alert
has an empty `project_id`, and its text says `on the platform` where a
project's says `in shop`. A test sends
`{"change": "test", "alert": null, "text": …}`.

#### [Web UI](#tab/ui)

**Alerts → Silences and notifications** (`/settings/alerts`) lists your
rules, each with where it sends, which alerts, when, when it last sent, and
a webhook's last error. **Add a notification rule** takes the channel, by
email or to a webhook, whose URL the form never shows again; the project
and the rule, or any; the severity; and when: as an alert fires, as it
resolves, or both. **Test** sends a test message now, and says how it
went; **Delete** deletes the rule.

#### [labctl](#tab/cli)

Every critical alert, by email, when it fires and when it resolves:

```sh
labctl alert notify create --email --severity critical --on fired,resolved
```

The shop project's alerts, to a Slack channel. The URL comes from a file,
or from stdin with `-`, never from the command line, whose history keeps
it:

```sh
labctl alert notify create --webhook-file slack-url.txt --of-project shop
```

Your rules, each webhook's with its last error; and a test message, sent
now:

```sh
labctl alert notify list
labctl alert notify test <rule>
labctl alert notify get <rule>
labctl alert notify delete <rule>
```

`--target` takes `type:name` or `type:ID`, as a silence's does. A test of an
email says `queued`: the outbox sends it within seconds. A test of a webhook
says `sent`, or `failed` with the reason, which becomes the rule's last
error too. Another user's rule doesn't exist for you: `404
alert_notification_not_found`.

---

## Custom checks

mylab watches what it runs itself. A **custom check** watches what it
doesn't: a storage layer on the hosts, a database outside the cluster, a
health endpoint. It's the project's, and every member who may read its
alerts sees it. A check is one of:

- **URL:** the master sends a request, GET by default, and expects a status,
  200 by default. It follows no redirect, so a 301 can be the status that
  you expect. It connects to private addresses, as a storage layer's often
  are, and to no loopback, link-local or cloud metadata address.
- **Command:** a shell command runs on the servers that you name, or on all
  of the project's, over SSH, as [server commands](../guides/server-commands.md)
  run: as root unless `--no-root`, with `${NAME}` for the project's
  variables, and its output masked. It must exit 0 on each server. The
  project's `server_exec` setting applies to it too.

A check runs at once, then every interval, at least every 30 seconds. When
it fails for its duration, 0 by default, its `custom_check` alert fires, with
the check's severity, warning by default, and its summary says why: the
status, or the first server that failed, with the last line of its output.
The next run that passes resolves it, and so does deleting the check. The
master runs 8 checks at once: one that's due waits its turn. A project has
50 checks at most.

**Change a check** to change what it checks, how often or how severely: its
kind stays, and it runs at once afterwards, as a new check does. **Run now**
runs a check at once, rather than at its next interval, as it runs every
interval: should it fail, its alert follows, as it would then. Use it to
see whether a fix worked, without waiting.

The example: SeaweedFS, a storage layer that runs on the hosts, outside the
cluster. Its master answers `/cluster/status` with 200 while it has a leader,
and each volume server keeps its data under `/data`.

#### [Web UI](#tab/ui)

A project's **Alerts** page has a switch, **Alerts | Checks**. **Checks**
lists the project's checks, by name: each with its kind, what it checks (the
URL and the status that it expects, or the command and its servers), its
interval, duration and severity, and its last run, with its time, whether it
passed, and why it failed. While its alert fires, the row links to it, and
the alert's target links back to the check.

With `alerts.checks.manage`, **New check** opens the form: **URL** or
**Command** at its top, then the name, the URL with its method and expected
status, or the command with its servers, **All servers** and **Not as
root**, then the interval, the duration, the timeout, the severity and the
description. A command check needs `servers.exec` too. Each check has **Run
now**, **Edit**, the same form with the check's values, whose kind can't
change, and **Delete**, which asks first, under its name. The form says what the API refuses,
beside its field. Without `alerts.checks.manage`, the page only lists them.

#### [labctl](#tab/cli)

The storage layer's master answers, every minute; critical after 2
minutes:

```sh
labctl alert check create seaweedfs --url http://10.0.0.5:9333/cluster/status \
  --interval 1m --for 2m --severity critical --description "SeaweedFS has a leader"
```

Its data is mounted on every server, every 5 minutes:

```sh
labctl alert check create seaweedfs-data --all --interval 5m -- mountpoint -q /data
```

The checks, each with its last run; one check; and their alerts:

```sh
labctl alert check list
labctl alert check get seaweedfs
labctl alert list --rule custom_check
```

Every 30 seconds now, and on two servers only:

```sh
labctl alert check update seaweedfs --interval 30s
labctl alert check update seaweedfs-data --server vm-1 --server vm-2
```

Run it now, and wait for its result, which exits with 1 when it fails;
then delete a check:

```sh
labctl alert check run seaweedfs --wait
labctl alert check delete seaweedfs-data
```

`--expect` sets the status that a URL check expects, and `--method` its
method. A command check takes its servers with `--server`, which you may
repeat, or `--all`, and its command after `--`. `--timeout`, 10s by default,
bounds a run, up to the interval and an hour at most.

`update` changes what its flags give, and a command check's command when one
follows `--`: `--server` replaces the servers, `--all` runs on every one, and
`--no-root=false` runs as root again. A URL check's flags on a command check,
or the other way round, are a `422`. `run` answers at once; `--wait` waits
for that run's result, and exits with 0 when the check passed, and 1 when it
failed.

Creating, changing and running a check needs `alerts.checks.manage`, and
creating or changing a command check `servers.exec` too: an operator gets
`403 permission_denied`. Another project's check doesn't exist for you:
`404 alert_check_not_found`. Each is in the project's audit log, as
`alert_check.created`, `alert_check.updated`, with the fields that changed,
`alert_check.run_requested` and `alert_check.deleted`.

---

## Who sees what

Each user sees the alerts of the projects in which they hold `alerts.read`,
and an admin, with `alerts.read_all`, every project's, deleted ones' too,
and the platform's: a platform note's `reminder_due`, which is of no
project, and which no one else sees, or is told of.
Another project's alert is a 404, as if it didn't exist, and
`labctl alert list --platform` without `alerts.read_all` is a
`403 permission_denied`. A live stream checks each change as it sends it, so
a user who loses a project's access stops getting its changes at once.
