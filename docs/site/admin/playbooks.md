---
title: Platform playbooks
description: 'Playbooks that admins write once for every project, which may run tasks on the master: their fields, and how to create, change and delete them.'
---

A **platform playbook** is an Ansible playbook that the platform's admins
write once, and every project can run, with its own servers and variables.
Admins manage them under **Operations → Playbooks**, and projects find
them under **Playbooks → Platform playbooks**.

Unlike a project's playbook, a platform playbook may run tasks on the
master itself, such as calling a provider's API to create VMs
([Create servers with a platform playbook](../guides/platform-playbook-servers.md)).
[Which kind of playbook](../guides/playbooks.md) compares the three kinds.

## Before you start

| To | You need |
|---|---|
| read the platform's playbooks | to be signed in: every user may |
| create, validate, change or delete one | `platform_playbooks.manage`, which only the platform role `admin` holds |
| run one in a project | `playbook_runs.execute` in that project |

A platform playbook runs as root on the servers of every project that runs
it, so only an admin may write one, and admins act as owners in every
project already.

> [!IMPORTANT]
> Every signed-in user can read a platform playbook's content, and it isn't
> encrypted. Keep secrets, such as a provider's API token, in variables,
> the platform's or the projects', and reference them as
> `{{ mylab_vars.NAME }}`. A credential that no project may read belongs in
> a platform variable for platform playbooks only:
> [A credential for platform playbooks only](#a-credential-for-platform-playbooks-only).

## Fields

| Field | What it is | Rules |
|---|---|---|
| Name | what projects call it, and what `labctl run --platform` takes | 1 to 100 characters, unique among the platform's playbooks |
| Description | what it does, in Markdown: say which extra vars it takes | up to 10,000 characters |
| Content | the playbook: one YAML document, a list of plays | up to 1 MiB, and it must pass the validation, below |
| Version | 1 at first, and 1 more each time the content changes | set by the master |
| Variables | the variables that the content references | read from the content by the master |
| Platform-only variables | the platform variables for platform playbooks only that the playbook may use, such as `HCLOUD_TOKEN`, which reach only the playbooks that name them. A playbook that names any takes all of its variables from the platform alone, never a project's | up to 100 variables' names; none by default. They aren't in the playbook's file, so they change while git manages it too: [below](#a-credential-for-platform-playbooks-only) |
| Needs servers | whether a run needs servers of its project: no when every play targets `localhost` alone | read from the content by the master |
| Managed by git | whether the playbook comes from a file of the platform's playbooks' git binding, with that commit | set by the master: such a playbook changes only with its file, [Playbooks from git](../guides/gitops.md#playbooks-from-git) |

## Validation

The master validates a platform playbook as it's saved, and again before
each run in a project, by the rules of a [project's playbook](../provisioning/playbooks.md#validation),
but for one: its plays and tasks may run on the master. So `localhost`,
`127.0.0.1` and `::1` are allowed as a play's hosts and in `delegate_to`,
and so are the local connection and `local_action`.

What runs on the master runs as every run does: as a user of its own, in a
workspace of its own, without the master's environment. `vars_prompt`,
`vars_files`, `import_playbook` and the includes stay errors, since a run
has no terminal and no file but the playbook.

Validating under **Operations → Playbooks** has no warnings about missing variables, since
no project is known there: a project's run is refused while neither the
project nor the platform has a variable that the playbook references.

## Which servers a run targets

- **A playbook whose plays all target `localhost`** needs no servers: its
  runs target none, and it runs in a project that has no servers yet.
- **Any other** targets the project's servers, every one of them, or those
  that the run picks, and its plays on `localhost` run on the master
  either way.

The inventory lists the project's servers in both cases. A project with a
server called `localhost` can't run platform playbooks until it's renamed,
since Ansible would take that server for the master.

## Create a platform playbook

#### [Web UI](#tab/ui)

1. Open **Operations → Playbooks**, and choose **Create playbook**.
2. Give it a name, and a description that says what it does and which extra
   vars it takes.
3. Write or paste the playbook into **Content**.
4. Choose **Validate** to check it without saving it: errors show above the
   form, and at their lines in the editor.
5. Choose **Create playbook**. Every project can run it from then on.

#### [labctl](#tab/cli)

```sh
labctl platform-playbook validate -f create-vm.yml
labctl platform-playbook create create-vm -f create-vm.yml --description 'Creates a VM. Extra vars: vm_name.'
```

---

## Find platform playbooks

#### [Web UI](#tab/ui)

**Operations → Playbooks** lists them, each with its name, its version
and when it last changed. In a project, **Playbooks → Platform playbooks**
lists the same, with their descriptions.

#### [labctl](#tab/cli)

```sh
labctl platform-playbook list
labctl platform-playbook get create-vm
```

---

## Change a platform playbook

A change of the content adds 1 to the version. Every project's next run gets
the new version; runs that started earlier keep the content that they ran.

> [!NOTE]
> A platform playbook that git manages can't be changed or deleted here: a
> 409 `managed_by_git`. Change its file in the repository, or detach it from
> git first, with **Detach from git** on its page or
> `labctl platform-playbook detach`:
> [Managed by git](../guides/gitops.md#managed-by-git). Its platform-only
> variables aren't in its file, so they change here all the same, alone.

#### [Web UI](#tab/ui)

Open the playbook from **Operations → Playbooks**, or choose **Edit
playbook** on its page in a project. Change the form, choose **Validate** if
you like, then **Save**. A playbook that git manages, tagged **Git**, has
**Detach from git** in place of its form.

#### [labctl](#tab/cli)

```sh
labctl platform-playbook update create-vm -f create-vm.yml
```

---

## A credential for platform playbooks only

A platform variable is every project's by default: any project's own
playbook, stack, Kubernetes resource or server command can reference it,
so anyone who may write one in any project can read it, secret or not. A
credential that only a platform playbook should use, such as the token of
the cloud account that `create-vm` creates VMs in, needs two things:

1. **A platform variable whose scope is _platform playbooks only_**
   (`--scope platform-playbooks`), rather than _every project_, the default.
   No project lists it, and no project's own playbook, stack, Kubernetes
   resource or server command resolves it: one that references it is
   refused with `variables_missing`, as if it didn't exist.
2. **The platform playbooks that may use it name it** in their
   **Platform-only variables**. A platform playbook that doesn't name it
   doesn't get it either.

**A playbook that names any platform-only variable takes all of its
variables from the platform alone:** the platform's that every project may
use, and those for platform playbooks only that it names. A project's
variables never apply in its runs, whatever their names: a project's own
`PROXMOX_HOST` can't send the credential to a host of the project's
choosing, nor can a project's `HCLOUD_TOKEN` replace the platform's. A name
that the platform doesn't have refuses the run with `variables_missing`,
which says why, even when the project has a variable of that name. What the
project chooses for a run comes as its extra vars instead, such as a VM's
name or an SSH public key. A platform playbook that names none takes its
variables as a project's playbook does: the project's own, or else the
platform's.

A run of a playbook that names any platform-only variable takes its extra
vars as data, never as code: Ansible never templates them, nor evaluates
one as an expression, even where the playbook puts one in a conditional. A
string or a key that holds `{{`, `{%` or `{#`, or starts with `#jinja2:`,
is refused up front with `extra_vars_templated`, so the extra vars can't
reference variables either. Nor can they set Ansible's own variables,
whose names start with `ansible_`, such as `ansible_python_interpreter`,
which choose what runs on the master: `extra_var_reserved`.

Only the output of the runs of the platform playbooks that name a variable
for platform playbooks only masks its value. No other stream masks it, not
even a project's own run's, a deploy's, a command's or a service's log:
none of them can print it, and masking it there would tell whoever writes
to that stream how much of a guess is right.

> [!WARNING]
> The playbook holds the credential, and does what its content says with it.
> The project that runs it chooses its extra vars, and **extra vars win over
> every variable of the playbook:** its `vars:`, a `set_fact` and a
> registered result alike. So, in a playbook that names a platform-only
> variable:
>
> - **Keep limits and endpoints literal in its tasks**, such as the VM types
>   and counts that it allows and the URL of the provider's API, or in
>   platform variables that it names too: never in `vars:`, which the
>   caller's extra vars replace.
> - **Name its computed facts and registered results `mylab_*`**, such as
>   `register: mylab_created`, which extra vars can't set.
> - **Never put a variable inside `{{ }}` in `when`, `that`, `failed_when`,
>   `changed_when` or `until`.** Write `when: count | int < 3`, not
>   `when: "{{ count }} < 3"`.
> - **Never put the credential on a command line,** such as
>   `command: hcloud --token …` or `shell: curl -H "Authorization: …"`:
>   another run on the master could read it there. Pass it as a module's
>   argument, or in `environment:`.
> - **Use it in plays on the master alone:** a task on a project's server, an
>   environment variable of one, or a file written there hands the value to
>   whoever has that server.
> - **Never splice what the project gives it into a shell command**, its
>   extra vars and its own variables, and print neither the credential nor
>   that input: masking hides the value in the run's output, but not a value
>   that the playbook transforms, such as one that it prints encoded.
>
> While git manages the playbook, whoever may push to its binding's branch
> writes what it does with the credential. A sync that takes over a
> playbook that wasn't the binding's, such as one made by hand, empties its
> platform-only variables: declare them again once you've read its file.

A variable whose scope becomes every project's can be read by every project
from then on. One whose scope becomes platform playbooks only may have been
read already: give it a new value too, since a service that still runs with
the old value logs it unmasked. The audit log records the scope on
`platform_variable.created` and `platform_variable.updated`, and a
playbook's platform-only variables on `platform_playbook.created` and
`platform_playbook.updated`.

#### [Web UI](#tab/ui)

1. Open **Operations → Variables**, choose **Create variable**, give it a
   name, such as `HCLOUD_TOKEN`, paste the value, check **Secret**, and choose
   **Platform playbooks only** under **Scope**. The list tags it **Platform
   playbooks only**, and no project's Variables page lists it. A variable's
   page changes its scope.
2. Open the playbook from **Operations → Playbooks**, write the name in
   **Platform-only variables**, several separated by commas, and choose
   **Save**. While git manages the playbook, its page has a form of their
   own, below the content.
3. In a project, the playbook's page tags the variable **Platform only**,
   and marks each of its other variables **Platform**, or **Missing** when
   the platform lacks it, without a link to create the project's own, which
   wouldn't apply. The form that runs it says that its extra vars are taken
   as they are.

#### [labctl](#tab/cli)

Create the variable. labctl asks for its value, without echo, and the
command ends its block, so that a paste never gives it the lines after it
as the value:

```sh
labctl platform-variable create HCLOUD_TOKEN --secret --scope platform-playbooks
```

Then name it in the playbook's platform-only variables, which its `get`
shows as `Platform-only variables: HCLOUD_TOKEN`:

```sh
labctl platform-playbook update create-vm --platform-only-variables HCLOUD_TOKEN
labctl platform-playbook get create-vm
```

The first command below gives the variable back to every project, which
may read it from then on, and the second has the playbook name none:

```sh
labctl platform-variable update HCLOUD_TOKEN --scope every-project
labctl platform-playbook update create-vm --platform-only-variables ""
```

In a project, `labctl variable list-platform` doesn't list it, and
`labctl server exec`, `labctl run` of the project's own playbook, and
`labctl stack apply --deploy` of a stack that references it exit with 3,
naming `variables_missing`. So does `labctl run create-vm --platform` while
the platform lacks a variable that `create-vm` references, whatever the
project has, which it says: `labctl: variables_missing: the platform has no
variable PROXMOX_HOST for the platform playbook: … never the project's`.

```sh
labctl run create-vm --platform -e vm_name=web-3
```

---

## Delete a platform playbook

Deleting it can't be undone, and no project can run it any more. Past runs
stay, each with the playbook's name, version and content as it ran, but no
longer link to the playbook nor carry the **Platform** tag.

#### [Web UI](#tab/ui)

Open the playbook from **Operations → Playbooks**, choose **Delete
playbook**, and confirm on the next page.

#### [labctl](#tab/cli)

```sh
labctl platform-playbook delete create-vm
```

---

## Related

- [Create servers with a platform playbook](../guides/platform-playbook-servers.md).
- [Runs](../provisioning/runs.md): how projects run it, and why a run is
  refused.
- [Ansible collections and Python packages](../operations/ansible.md), which
  the master's operator installs for playbooks that need them.
