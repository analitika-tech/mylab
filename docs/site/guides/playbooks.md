---
title: Which kind of playbook
description: When to write a project's own playbook, when to use a platform playbook, and what the built-in playbooks are for.
---

mylab runs Ansible playbooks against a project's servers. A playbook comes
from one of three places: the project itself, the platform, or mylab. Each
run of any of them works the same way, but who writes it, what it may do and
where it runs differ.

## The three kinds

| | The project's own | The platform's | Built-in |
|---|---|---|---|
| **Who writes it** | the project's members, with `playbooks.create` | the platform's admins | mylab: it comes with the master, of its version |
| **Who can read it** | the project's members, with `playbooks.read` | every signed-in user | every signed-in user |
| **Where it's found** | the project's **Playbooks** | **Playbooks → Platform playbooks** in every project, and **Operations → Playbooks** | **Playbooks → Built-in playbooks** in every project |
| **What it runs on** | the project's servers | the project's servers, and the master itself | the project's servers |
| **Its settings** | extra vars | extra vars | parameters, each with its type and default |
| **What a run needs** | `playbook_runs.execute` | `playbook_runs.execute` | `playbook_runs.execute`, and the built-in's own extra permissions |

Every kind runs with the project's servers and the project's variables, and
its runs are listed among the project's **Runs**, tagged **Platform** or
**Built-in**.

## Which one to use

- **Something that only this project needs,** such as its own packages, users
  or firewall rules: write a [playbook of the project's own](../provisioning/playbooks.md).
- **Something that every project needs in the same way,** written and
  reviewed once: ask an admin for a [platform playbook](../admin/playbooks.md).
  It's the only kind that may run tasks on the master, so it's also the one
  for a task that has no server to run on yet, such as calling a provider's
  API to [create servers](platform-playbook-servers.md).
- **Installing the workers, forming the project's cluster, and a database
  server:** run the built-ins, which come with mylab:

  | Built-in | For | What it does |
  |---|---|---|
  | [`worker-install`](worker-install.md) | every project | installs or upgrades the worker on the servers, first, before any runtime |
  | [`swarm-cluster`](swarm-cluster.md) | Swarm projects | installs Docker, and forms the Docker Swarm |
  | [`k3s-cluster`](k3s-cluster.md) | Kubernetes projects | installs k3s, forms the Kubernetes cluster, and gives the workers their credentials |
  | [`postgres-server`](postgres-server.md) | every project | makes its database server a PostgreSQL server of its own, with PgBouncer, TLS and pgBackRest |

  A built-in's parameters are typed: bool, string, int, an enum, a secret
  variable's name, an object, a list or a map, which the master checks
  before the run starts, and refuses with a 422 that names each field. A
  secret is never a parameter's value: a parameter of the type secret names
  a secret variable, which the run resolves and masks.

  You don't write these, and an upgrade of the master brings their new
  versions. A built-in for another project type is refused with
  `builtin_cluster_type_mismatch`: a bare-metal or a database project runs
  `worker-install` and `postgres-server`, and neither of the others. A
  parameter may be one project type's too: `worker-install` has
  `manage_containers` in a bare-metal project alone
  ([The server's containers](worker-install.md#the-servers-containers)).

## What every run has in common

- **One run of each playbook at a time** in a project: while a run of a
  playbook is queued or running, another run of the same playbook is
  refused, and the refusal links to the run in progress. Different
  playbooks, the project's, the platform's and the built-ins, run beside it,
  and the same platform playbook runs in two projects at once. Two
  playbooks that touch the same host can still collide, such as on dpkg's
  lock, for which Ansible's `apt` waits 60 seconds, or a playbook that
  restarts Docker while `swarm-cluster` joins a node: such a run fails, and
  you run it again once the other has ended.
- **A dry run** (**Dry run** in the web UI, `--check` for `labctl`) runs
  `ansible-playbook --check --diff`, which reports what it would change.
  It still runs code on the master and on the servers, as Ansible's check
  mode does, and the tasks with `check_mode: false` change hosts even then.
  So it needs `playbook_runs.execute`, as a run does.
- **The servers:** a run targets every server of the project, or those that
  you pick. Its inventory names each server by its name, in the groups
  `managers` and `workers`, by its cluster role, a database server in
  neither, with the variables `mylab_server_id` and `mylab_cluster_role`,
  and `mylab_project_id` for every host. A built-in that forms the cluster
  targets the cluster's servers alone, never a
  [database server](../provisioning/servers.md#database-servers).
- **Host keys:** the master connects only to servers whose host keys it
  pinned. A server whose new host key waits to be accepted refuses the run
  until someone accepts it on the server's page.
- **Variables:** a playbook references a variable as
  `{{ mylab_vars.NAME }}`, and the run gets exactly the variables that it
  references, the project's or, for a name that the project doesn't have,
  the platform's. A run that references a variable that neither has is
  refused, with every missing name listed. Secret values are masked in the
  output, in base64 too, as `b64encode` prints them, but not in base64 that
  a command breaks into lines, as `base64` does past 57 bytes, since
  Ansible prints a task's output as JSON
  ([Masking](../getting-started/concepts.md#masking)). Keep secrets in
  variables, never in extra vars. A platform variable for platform
  playbooks only reaches only the platform playbooks that name it, which
  take all of their variables from the platform alone, never the project's:
  for a project's own playbook and a built-in, it doesn't exist
  ([A credential for platform playbooks only](../admin/playbooks.md#a-credential-for-platform-playbooks-only)).
- **Parameters are plain text:** a run's extra vars, and a built-in's
  parameters, reach the playbook as data, of their types, never as
  templates: Ansible never evaluates one, not even in a conditional such as
  `when: "{{ x }}"`, and one that holds `{{`, `{%` or `{#` is refused before
  the run starts (`extra_vars_templated`). Write a playbook to compute what
  it needs from them itself, in `vars:` or with `set_fact`, and to reference
  variables as `{{ mylab_vars.NAME }}` in its own content. Extra vars win
  over the playbook's own variables of the same name, its `vars:`, a
  `set_fact` and a registered result alike, so keep a limit literal in its
  task, and write `when: count | int < 3`, never `when: "{{ count }} < 3"`
  ([Runs](../provisioning/runs.md)).
- **Isolation:** each run executes as a user of its own on the master, in a
  workspace that only it can read, without the master's environment, and
  the workspace is deleted when it ends.
- **The playbook as it ran:** a run keeps a copy of the playbook that it ran,
  so changing or deleting the playbook later doesn't change its record.

[Runs](../provisioning/runs.md) has the details of starting, following and
cancelling a run.

## On a schedule

A playbook that should run at set times, such as a backup every night, is a
[job](../provisioning/jobs.md): the master starts its run at the times of
its cron schedule, in its time zone, as the job's owner, and the run is an
ordinary run, with its output and its alerts.

A nightly backup of the project's databases, at 02:00 in Sarajevo, keeping
14 days, whose credentials are a secret variable that the playbook
references as `{{ mylab_vars.BACKUP_KEY }}`:

#### [Web UI](#tab/ui)

1. Under **Provisioning → Variables**, create `BACKUP_KEY`, **Secret**, and
   under **Playbooks**, create `backup`.
2. On `backup`'s page, choose **Schedule…**: **New job** opens with the
   playbook filled in.
3. Name it `nightly-backup`. Under **Presets**, choose **Daily at**, at
   `02:00`, then **Fill in schedule**, which fills in `0 2 * * *`, and type
   `Europe/Sarajevo` as the **Time zone**. The form shows the next 5 times,
   in Sarajevo, in UTC and in your own time zone.
4. Set the **Extra vars** to `{"retain_days": 14}`, and choose **Create job**.
5. On the job's page, its next 5 runs show; **Run now** tries it, and opens
   the run.

#### [labctl](#tab/cli)

labctl asks for the variable's value, without echo, so the command ends its
block: a paste would give it the next lines as the value.

```sh
labctl variable create BACKUP_KEY --secret --value-file -
```

Then the playbook and the job. `job get` shows the job's next 5 runs, and
`job run` tries it now:

```sh
labctl playbook create backup -f backup.yaml
labctl job create nightly-backup backup --schedule "0 2 * * *" \
  --time-zone Europe/Sarajevo -e retain_days=14
labctl job get nightly-backup
labctl job run nightly-backup --follow
```

---

A job runs its playbook as its owner approved it: once someone changes
`backup`, by hand or through git, the job's fires are refused with
`playbook_changed` until someone reviews the change and approves the
content as it is: **Approve the current playbook** on the job's page, which
shows what changed, or `labctl job resume nightly-backup`, which shows it
and asks, or takes `--approve <hash>`. A change of the job's description or
schedule approves nothing. A job that finds its playbook's previous
run still going waits for it, and runs once it has ended: late, never twice
at once. One that the start refuses, such as for a variable that was
deleted, fires `job_not_started`.

## What a playbook can't do

The master checks a playbook when it's saved, and again before each run. A
run has no terminal, and no file but the playbook, so these are errors in
every kind of playbook: `vars_prompt`, `vars_files`, `import_playbook`,
`include`, `include_tasks`, `import_tasks` and `include_vars`. Inline what
they'd read.

A project's playbook may not run anything on the master: no play may target
`localhost`, `127.0.0.1` or `::1`, nothing may use the local connection, and
there's no `delegate_to` to those names and no `local_action`. Only a
platform playbook may, since only an admin writes one.

Variables are referenced literally, as `mylab_vars.NAME`,
`mylab_vars['NAME']` or `mylab_vars["NAME"]`. Any other use of `mylab_vars`,
such as a key that a template computes, a filter on the whole map or a loop
over it, is an error.
