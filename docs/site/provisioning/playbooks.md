---
title: Playbooks
description: 'A project''s own Ansible playbooks: their fields, and how to create, validate, find, change and delete them.'
---

A project's **Playbooks** page, under Provisioning, holds the Ansible
playbooks that the project's members write for its servers. The page also
leads to the platform's playbooks and the built-in ones, which every project
can run. [Which kind of playbook](../guides/playbooks.md) says when to use
which, and [Runs](runs.md) how to run one.

## Before you start

| To | You need |
|---|---|
| see the playbooks, and validate one | `playbooks.read` |
| create one | `playbooks.create` |
| change one | `playbooks.update` |
| delete one | `playbooks.delete` |
| run one | `playbook_runs.execute` |

The `viewer` and `operator` roles may see playbooks, and `maintainer` and
`owner` may also create, change and delete them.

## Fields

| Field | What it is | Rules |
|---|---|---|
| Name | what the project calls it, and what `labctl run` takes | 1 to 100 characters, unique in the project |
| Description | what it's for, in Markdown | up to 10,000 characters |
| Content | the playbook: one YAML document, a list of plays | up to 1 MiB, and it must pass the master's validation, below |
| Version | 1 at first, and 1 more each time the content changes | set by the master |
| Variables | the variables that the content references | read from the content by the master |
| Managed by git | whether the playbook comes from a file of the project's git binding, with that commit | set by the master: such a playbook changes only with its file, [Playbooks from git](../guides/gitops.md#playbooks-from-git) |

The content isn't encrypted, and every member who may see playbooks can
read it: keep secrets in [variables](../guides/playbooks.md#what-every-run-has-in-common),
and reference them as `{{ mylab_vars.NAME }}`.

A playbook targets the project's servers by their names, `all`, or the
groups `managers` and `workers`. For example:

```yaml
- name: Keep the base packages installed
  hosts: all
  become: true
  tasks:
    - name: Install the packages
      ansible.builtin.apt:
        name: [htop, unattended-upgrades]
        update_cache: true

    - name: Write the monitoring agent's key
      ansible.builtin.copy:
        dest: /etc/agent/key
        content: "{{ mylab_vars.AGENT_KEY }}"
        mode: "0600"
```

## Validation

The master checks a playbook as it's saved, and again before each run. A
playbook with errors isn't saved, and each error has its line, its column,
and where it is in the playbook, such as `content[0].tasks[2].delegate_to`.

- **Errors:** a document that isn't a list of plays; what a run can't do,
  since it has no terminal and no file but the playbook: `vars_prompt`,
  `vars_files`, `import_playbook`, `include`, `include_tasks`,
  `import_tasks` and `include_vars`; anything that would run on the master,
  `localhost` as a play's hosts, the local connection, `delegate_to` the
  master or `local_action`; and any use of `mylab_vars` but
  `mylab_vars.NAME`, `mylab_vars['NAME']` or `mylab_vars["NAME"]`.
- **Warnings:** a variable that neither the project nor the platform has.
  The playbook still saves, but its runs are refused until the variable
  exists.

Templates aren't checked, since only a run knows their values.

## Create a playbook

#### [Web UI](#tab/ui)

1. Open **Playbooks**, and choose **Create playbook**.
2. Give it a name and, if you like, a description.
3. Write or paste the playbook into **Content**. The editor highlights YAML,
   and completes its keys.
4. Choose **Validate** to check it without saving it: errors and warnings
   show above the form, and at their lines in the editor. A warning about a
   missing variable links to **Create variable**, with the name filled in.
5. Choose **Create playbook**. The browser goes to the playbook's page.

#### [labctl](#tab/cli)

`playbook validate` exits with 0 when the playbook is valid, and 1 when it
isn't:

```sh
labctl playbook validate -f site.yml
labctl playbook create site -f site.yml --description 'Base packages and the monitoring agent.'
```

`-f -` reads the playbook from stdin.

---

## Find playbooks

#### [Web UI](#tab/ui)

**Playbooks** lists the project's playbooks, with their versions, the
variables that each references, and when each last changed. A playbook's
page shows its version, the hash of its content, its ID, its variables, and
its content.

#### [labctl](#tab/cli)

The playbooks, one playbook, and its content, as a file:

```sh
labctl playbook list
labctl playbook get site
labctl playbook get site -o json | jq -r .content > site.yml
```

---

## Change a playbook

A change of the content adds 1 to the version, and the same content doesn't.
Runs that started earlier keep the content that they ran.

> [!NOTE]
> A playbook that git manages can't be changed or deleted here: a 409
> `managed_by_git`. Change its file in the repository, or detach it from git
> first, with **Detach from git** on its page or `labctl playbook detach`:
> [Managed by git](../guides/gitops.md#managed-by-git).

#### [Web UI](#tab/ui)

1. Open the playbook's page. Its form has the name, the description and the
   content. A playbook that git manages, tagged **Git**, has **Detach from
   git** in its place.
2. Change them, and choose **Validate** to check the content first, if you
   like.
3. Choose **Save**.

#### [labctl](#tab/cli)

```sh
labctl playbook update site -f site.yml
labctl playbook update site --name base --description 'Base packages.'
```

---

## Run a playbook

On the playbook's page, choose **Run playbook**, or use `labctl run site`.
[Runs](runs.md) explains the run's form, following its output, and
cancelling it.

## Delete a playbook

Deleting a playbook can't be undone. Its runs stay, each with its own copy
of the playbook as it ran.

#### [Web UI](#tab/ui)

Open the playbook's page, choose **Delete playbook**, and confirm on the next
page.

#### [labctl](#tab/cli)

```sh
labctl playbook delete site
```

---

## The platform's and the built-in playbooks

**Playbooks** links to two more lists, which every member of the project may
see:

- **Platform playbooks:** those that the platform's admins wrote for every
  project. Their pages say which servers their runs target, or that every
  play runs on the master, and mark the variables that come from the
  platform, the platform-only ones that the playbook names, **Platform
  only**, which no project sees or replaces, and those that neither the
  project nor the platform has. A platform playbook that names a
  platform-only variable takes all of its variables from the platform
  alone, so the project's own don't count there.
- **Built-in playbooks:** those that come with mylab, such as
  [`swarm-cluster`](../guides/swarm-cluster.md),
  [`worker-install`](../guides/worker-install.md) and
  [`postgres-server`](../guides/postgres-server.md). Their pages list their
  parameters, an object's fields and a list's below it, with their types
  and defaults, and the permissions that a run needs.

Both have **Run playbook**, and neither can be changed from a project.

#### [Web UI](#tab/ui)

Open **Playbooks**, then **Platform playbooks** or **Built-in playbooks**.

#### [labctl](#tab/cli)

```sh
labctl platform-playbook list
labctl platform-playbook get create-vm
labctl builtin-playbook list
labctl builtin-playbook get swarm-cluster
```

---

## Related

- [Runs](runs.md): starting, following and cancelling runs.
- [Which kind of playbook](../guides/playbooks.md).
- [Platform playbooks](../admin/playbooks.md), which admins manage.
