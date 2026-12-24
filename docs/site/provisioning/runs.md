---
title: Runs
description: Start a playbook run or a dry run, follow its output, cancel it, and find past runs and why they failed.
---

A **run** is one execution of a playbook in a project: of the project's
own, of a platform playbook, or of a built-in one. The project's **Runs**
page, under Provisioning, lists them all, newest first, and each run keeps
its output and the playbook as it ran.

## Before you start

| To | You need |
|---|---|
| see runs and their output | `playbook_runs.read` |
| start a run or a dry run | `playbook_runs.execute`, and a built-in's extra permissions, such as `join_tokens.manage` for `worker-install` |
| cancel a run | `playbook_runs.cancel` |
| pick the servers by name | `servers.read` |

The `operator`, `maintainer` and `owner` roles have all of these, but
`operator` lacks `join_tokens.manage`. `viewer` may see runs.

A run is root on the project's servers, and runs code on the master, and so
does a dry run: that's why both need `playbook_runs.execute`, which is a
sensitive permission.

## What a run takes

| Setting | What it is | Rules |
|---|---|---|
| Mode | **Apply** runs the playbook; **Dry run** runs `ansible-playbook --check --diff`, which shows what would change | a dry run still runs the tasks with `check_mode: false`, and code on the master |
| Servers | the servers to target | every server of the project when none is picked. A platform playbook whose plays all run on the master targets none |
| Extra vars | Ansible's extra vars, as a JSON object | up to 256 KiB. Reserved: `mylab_vars`, keys that start with `mylab_`, and the connection's, `ansible_host`, `ansible_port`, `ansible_user`, `ansible_connection`, `ansible_private_key_file` and those that start with `ansible_ssh_` |
| Parameters | for a built-in, in place of extra vars: each of its parameters, with its type and default; an object's fields, a list's rows, which **Add** and **Remove** change, and a secret variable to choose for a secret, by name | only its parameters, of their types, which the master checks before the run starts, each refused at its field, such as `body.extra_vars.databases[1].name`; text taken as it is, without `{{`, `{%` or `{#`; a secret, a secret variable's name, which the run resolves and masks |
| Timeout | how long `ansible-playbook` may take | from 1 minute to the master's longest, 2 hours unless its operator set another, which is also the default |

Only the extra vars' top-level keys are kept with the run, never their
values, which aren't masked in the output either: keep secrets in variables.
A string in the extra vars may reference a variable, as the playbook does,
as `{{ mylab_vars.NAME }}`.

## Start a run

#### [Web UI](#tab/ui)

1. Open the playbook's page: under **Playbooks** for the project's own, or
   **Playbooks → Platform playbooks** or **Built-in playbooks**.
2. Choose **Run playbook**.
3. Pick the mode. It starts on **Dry run: check, and show what would
   change**; **Apply: make the changes** runs it for real.
4. Check the servers to target, or none for all of them.
5. Give the extra vars as a JSON object, such as `{"vm_name": "web-3"}`, or,
   for a built-in, set its parameters.
6. Set a timeout, in minutes, or leave it empty for the longest.
7. Choose **Start run**. The browser goes to the run's page, which follows
   its output.

The form posts once, however often you press its button, so a slow
connection never starts a second run.

#### [labctl](#tab/cli)

The project's playbook, on all its servers:

```sh
labctl run site --follow
```

A dry run on two servers:

```sh
labctl run site --server vm-1 --server vm-2 --check
```

A platform playbook, and a built-in one, by its key:

```sh
labctl run create-vm --platform -e vm_name=web-3 --follow
labctl run swarm-cluster --builtin --follow
```

Extra vars from a JSON or YAML file, and a timeout:

```sh
labctl run site --extra-vars-file vars.yaml --timeout 30m
```

`-e name=text` gives a string. For a number, a boolean or a structure, use
`--extra-vars-file`, with `-` for stdin.

---

## Follow a run

A run is **queued** until the master has a slot for it, then **running**,
then **succeeded**, when `ansible-playbook` exited with 0, **failed**, or
**cancelled**.

#### [Web UI](#tab/ui)

The run's page updates as the run goes: its status, then its output, line by
line. Once it has finished, the page shows how `ansible-playbook` exited,
and why the run failed, if it did. **Download as text** saves the output.

A run that a job started says so under its title: **Started by job**, with
the job's name, which links to the job's page.

The page also shows what the run was: the playbook as it ran, with the hash
of its content, its mode, its timeout, its servers, the keys of its extra
vars, and the variables that it used, with their versions and **Platform**
for the platform's, but never their values.

#### [labctl](#tab/cli)

Start a run, and follow it; follow a run's output; print its output so far,
without following; or show the run:

```sh
labctl run site --follow
labctl playbook-run output <run> --follow
labctl playbook-run output <run>
labctl playbook-run get <run>
```

With `--follow`, `labctl` exits with 0 when the run succeeded, 1 when it
failed, and 2 when it was cancelled. Ctrl-C only stops following, and the
run goes on; with `--cancel-on-interrupt`, Ctrl-C cancels it.

---

The output keeps up to 32 MiB: beyond that, the run goes on, but the rest
isn't kept. Secret variables' values are masked in it, in base64 too, but
not in base64 that a command breaks into lines
([Masking](../getting-started/concepts.md#masking)).

## Cancel a run

A cancelled run gets a SIGTERM, and is killed 10 seconds later if it's still
running. What it had done on the servers stays done.

#### [Web UI](#tab/ui)

On the run's page, choose **Cancel run**, while it's queued or running.

#### [labctl](#tab/cli)

```sh
labctl playbook-run cancel <run>
```

---

## Find runs

#### [Web UI](#tab/ui)

**Runs** lists the runs, newest first, 50 to a page: each with its playbook,
tagged **Platform** or **Built-in** for those kinds, its mode, its status,
when it was created and how long it took, and the **Job** that started it,
if one did, which links to the job's page. Filter them by status, by the
project's playbook, by platform playbook, by built-in or by **Job**. **Older
runs** goes to the next page. A playbook's page links to its own runs, under
**Runs**, and a job's page to the job's, under **All its runs**.

#### [labctl](#tab/cli)

```sh
labctl playbook-run list
labctl playbook-run list --status failed
labctl playbook-run list --playbook site
labctl playbook-run list --platform-playbook create-vm
labctl playbook-run list --builtin-key worker-install
labctl playbook-run list --job nightly-backup
```

---

The master deletes runs, with their output, 90 days after they were created,
unless its operator set another retention.

## A job's runs

A [job](jobs.md) starts runs on a schedule, as its owner, and **Run now**
starts one as whoever asks: each is an ordinary run, which its owner, or
whoever asked, created, and which names its job (`job`, its ID and its name
now). `labctl playbook-run list` shows it in its **JOB** column, and
`--job` lists one job's runs alone. A run keeps no job once the job is
deleted.

## Why a run failed

| Error | What it means |
|---|---|
| `ansible_failed` | `ansible-playbook` exited with another status than 0: its output says why, and the run shows the exit code |
| `timeout` | the run took longer than its timeout |
| `verification_failed` | a built-in's check after its playbook failed, such as `worker-install`'s check that every worker connected |
| `master_restarted` | the master stopped while the run was queued or running. A queued run doesn't start once the master begins to stop |
| `output_persist_failed` | the master couldn't store the output, so it cancelled the run |
| `runner_error` | the master couldn't execute the run: its log says why |

## Why a run was refused

These refusals happen before the run is created, so nothing ran:

| Code | What to do |
|---|---|
| `run_in_progress` | this playbook has a run queued or running in the project, which runs one run of each playbook at a time: wait for it, which the refusal links to, or cancel it. Other playbooks run beside it |
| `host_key_pending` | a server presented a new host key: check it on the server's page, and accept it |
| `no_servers` | the project has no servers: add one first |
| `unknown_servers` | a server that the run named isn't the project's |
| `variables_missing` | the playbook or the extra vars reference variables that neither the project nor the platform has: the refusal lists them all, and the web UI links to **Create variable** for each. A platform variable for platform playbooks only counts as missing in a project's own playbook and a built-in, and in a platform playbook that doesn't name it. A platform playbook that names one takes all of its variables from the platform alone: a variable that the platform lacks is missing, whatever the project has ([A credential for platform playbooks only](../admin/playbooks.md#a-credential-for-platform-playbooks-only)) |
| `playbook_invalid` | the playbook no longer passes the validation, such as after an upgrade of the master: fix it, or ask an admin for a platform playbook |
| `extra_var_reserved` | an extra var has a reserved name, above, or, for a platform playbook that takes variables from the platform alone, starts with `ansible_` |
| `unsupported_variable_reference` | an extra var uses `mylab_vars` other than as `mylab_vars.NAME` |
| `extra_vars_templated` | the platform playbook takes variables from the platform alone, so its extra vars are taken as they are: none may hold `{{`, `{%` or `{#`, or start with `#jinja2:`, not even a reference to a variable |
| `unknown_parameter` | a built-in got an extra var that isn't one of its parameters |
| `builtin_cluster_type_mismatch` | the built-in is for another type of cluster than the project's |
| `server_named_localhost` | for a platform playbook: a server called `localhost` would take the master's place. Rename it |
| `runner_unavailable` | the master can't isolate runs: its operator finds why in its log |

## Related

- [Playbooks](playbooks.md), the project's own.
- [Jobs](jobs.md): a playbook on a schedule.
- [Which kind of playbook](../guides/playbooks.md), and what every run has
  in common.
