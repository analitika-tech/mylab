---
title: Create servers with a platform playbook
description: Let every project create its VMs at a provider, with a platform playbook that runs on the master and the provider's credentials in platform variables.
---

A project's servers have to exist before myLab can manage them. When they're
VMs at a provider, such as Proxmox or a cloud, a platform playbook can create
them: an admin writes it once, and every project runs it with its own
settings. It's the only kind of playbook that may run tasks on the master,
which it needs here, since a VM that doesn't exist yet has nothing to run a
task on.

## How it works

1. **The master's operator** installs the provider's Ansible collection, and
   the Python packages that its modules need, on the master's host.
2. **An admin** stores the provider's credentials in platform variables,
   secret, and writes the platform playbook, whose plays target `localhost`,
   the master, and call the provider's API.
3. **A project's member** runs the playbook from the project, with extra
   vars such as the VM's name, then adds the new VM as a server, and forms
   the cluster as usual.

A playbook whose plays all target `localhost` needs no servers: it runs in a
project that has none yet. Its runs execute as every run does, as a user of
their own on the master, in a workspace of their own, without the master's
environment.

## Before you start

- **The operator** has access to the master's host: there's no API that
  installs a collection.
- **The admin** holds the platform role `admin`, the only one with
  `platform_playbooks.manage` and `platform_variables.manage`.
- **The project's member** holds `playbook_runs.execute` in the project,
  and `servers.create` and `ssh_keys.read` to add the server afterwards.
- **The VM's image** authorizes the project's SSH key for the user that the
  master will sign in as, such as through cloud-init, so that the master can
  add it as a server. A project's **SSH keys** page shows each key's public
  key.

## 1. Install the provider's collection

On the master's host, in the deployment's directory, install an exact
version of the collection, and of the Python packages that its
documentation names. For Proxmox, paste each line on its own:
`docker compose exec` gives the master's command the terminal, which would
take the lines pasted after it.

```sh
docker compose exec master mylab-master ansible collection install community.proxmox:2.1.0
```

```sh
docker compose exec master mylab-master ansible python install proxmoxer==2.3.0 requests==2.34.2
```

```sh
docker compose exec master mylab-master ansible list
```

The next run uses them. [Ansible collections and Python packages](../operations/ansible.md)
covers upgrading, removing and backing them up.

> [!WARNING]
> A collection is code that runs in the playbook runs of every project that
> uses it, on the master and, as root, on the servers. Install only what you
> trust.

## 2. Store the credentials

Create a platform variable for each credential, secret, so that its value
can't be read back and is masked in every run's output. A platform variable
is every project's by default, and a project's own variable of the same name
wins: any project's own playbook, stack or server command could read it.
So give the secret one the scope **platform playbooks only**: no project
can read it or replace it, and only the platform playbooks that name it in
their platform-only variables get it, in step 3
([A credential for platform playbooks only](../admin/playbooks.md#a-credential-for-platform-playbooks-only)).

#### [Web UI](#tab/ui)

1. Open **Operations → Variables**, and choose **Create variable**.
2. Name it, such as `PROXMOX_TOKEN_SECRET`, paste the value, check
   **Secret**, and choose **Platform playbooks only** under **Scope**.
3. Choose **Create variable**. Repeat for each value: here, also
   `PROXMOX_HOST`, `PROXMOX_USER`, `PROXMOX_TOKEN_ID` and `PROXMOX_NODE`,
   which needn't be secret, and which every project may use. Since the
   playbook names `PROXMOX_TOKEN_SECRET`, in step 3, its runs take these
   from the platform too, never a project's of the same name.

#### [labctl](#tab/cli)

labctl asks for the secret's value, without echo. The command ends its
block, so that a paste never gives it the lines after it as the value:

```sh
labctl platform-variable create PROXMOX_TOKEN_SECRET --secret --scope platform-playbooks
```

The others needn't be secret:

```sh
echo pve.example.com | labctl platform-variable create PROXMOX_HOST
echo mylab@pve | labctl platform-variable create PROXMOX_USER
echo mylab | labctl platform-variable create PROXMOX_TOKEN_ID
echo pve1 | labctl platform-variable create PROXMOX_NODE
```

---

## 3. Write the platform playbook

Its plays target `localhost`, and reference the credentials as
`{{ mylab_vars.NAME }}`. What a project chooses, such as the VM's name, comes
from the run's extra vars. This one clones a template on Proxmox, and starts
the clone:

```yaml
- name: Create a VM on Proxmox
  hosts: localhost
  gather_facts: false
  tasks:
    - name: Clone the template
      community.proxmox.proxmox_kvm:
        api_host: "{{ mylab_vars.PROXMOX_HOST }}"
        api_user: "{{ mylab_vars.PROXMOX_USER }}"
        api_token_id: "{{ mylab_vars.PROXMOX_TOKEN_ID }}"
        api_token_secret: "{{ mylab_vars.PROXMOX_TOKEN_SECRET }}"
        node: "{{ mylab_vars.PROXMOX_NODE }}"
        clone: "{{ template | default('debian-12') }}"
        name: "{{ vm_name }}"
        full: true
        timeout: 600

    - name: Start the VM
      community.proxmox.proxmox_kvm:
        api_host: "{{ mylab_vars.PROXMOX_HOST }}"
        api_user: "{{ mylab_vars.PROXMOX_USER }}"
        api_token_id: "{{ mylab_vars.PROXMOX_TOKEN_ID }}"
        api_token_secret: "{{ mylab_vars.PROXMOX_TOKEN_SECRET }}"
        node: "{{ mylab_vars.PROXMOX_NODE }}"
        name: "{{ vm_name }}"
        state: started
```

> [!NOTE]
> This is a sketch to adapt: check the parameters in the documentation of
> the collection's version that you installed, and add what your
> templates need, such as cloud-init's network settings.

Save it as a platform playbook, naming `PROXMOX_TOKEN_SECRET` in its
**Platform-only variables**. A playbook that names one takes all of its
variables from the platform alone: its runs get the platform's five values,
and a project's variables never apply, so a project's own `PROXMOX_HOST`
can't send the token to a host of the project's choosing. A run is refused
with `variables_missing` while the platform lacks one of them.
The master validates it as you save it, and again before each run. Its runs
take their extra vars, such as `vm_name`, as data, never as templates, and
they win over the playbook's own variables: keep its limits literal in its
tasks, and never splice them into a shell command
([A credential for platform playbooks only](../admin/playbooks.md#a-credential-for-platform-playbooks-only)).

#### [Web UI](#tab/ui)

1. Open **Operations → Playbooks**, and choose **Create playbook**.
2. Give it a name, such as `create-vm`, and a description that says which
   extra vars it takes, such as `vm_name` and `template`: the projects'
   members read it before they run it.
3. Write `PROXMOX_TOKEN_SECRET` in **Platform-only variables**.
4. Paste the playbook into **Content**, and choose **Validate**: errors show
   at their lines.
5. Choose **Create playbook**.

#### [labctl](#tab/cli)

```sh
labctl platform-playbook validate -f create-vm.yml
labctl platform-playbook create create-vm -f create-vm.yml --platform-only-variables PROXMOX_TOKEN_SECRET \
  --description 'Creates a VM on Proxmox. Extra vars: vm_name, and template (debian-12 by default).'
```

---

Since every play targets `localhost` alone, the playbook needs no servers:
its page in a project says that every play runs on the master.

## 4. Run it from a project

#### [Web UI](#tab/ui)

1. In the project, open **Playbooks**, then **Platform playbooks**, and
   choose **create-vm**. Its page lists the variables that it references,
   and marks `PROXMOX_TOKEN_SECRET` **Platform only**, and the others
   **Platform**: it takes all of them from the platform alone.
2. Choose **Run playbook**.
3. Choose **Apply: make the changes**. A dry run of a playbook like this
   calls the provider's API too, and many modules report what they'd do
   without doing it, but check that yours does.
4. In **Extra vars**, give the VM's name, as a JSON object:
   `{"vm_name": "web-3"}`.
5. Choose **Start run**, and follow its output.

#### [labctl](#tab/cli)

```sh
labctl run create-vm --platform -e vm_name=web-3 --follow
```

---

## 5. Add the VM as a server

Once the run has succeeded, the VM runs. Add it to the project with its
address, which the provider's console shows, then form the cluster:

1. Add it as a server, under **Servers**, and check its host key's
   fingerprint.
2. Run [`worker-install`](worker-install.md), then
   [`swarm-cluster`](swarm-cluster.md), which adds the worker to the
   `docker` group, or [`k3s-cluster`](k3s-cluster.md).

A CI job can do all of this with a personal access token:
[Provision servers from CI](provision-from-ci.md).

## When it goes wrong

| What you see | What to do |
|---|---|
| `Failed to import the required Python library` | the operator installs the Python package that the module needs on the master, with `mylab-master ansible python install` |
| `couldn't resolve module/action 'community.proxmox.proxmox_kvm'` | the collection isn't installed: the operator installs it |
| the run is refused with `variables_missing` | the platform lacks a variable that the playbook references, which takes all of its variables from the platform alone, since it names a platform-only one: the refusal lists them all, and a project's variable doesn't help |
| the run is refused with `extra_vars_templated` | an extra var holds `{{`, `{%` or `{#`, which a playbook with platform-only variables takes as it is: give the value itself |
| the run is refused with `server_named_localhost` | a server of the project is called `localhost`, which Ansible would take for the master: rename it |
| the run is refused with `playbook_invalid` | the playbook no longer passes the master's validation, such as after an upgrade: an admin fixes it |

## Related

- [Platform playbooks](../admin/playbooks.md): creating, changing and
  deleting them.
- [Which kind of playbook](playbooks.md).
- [Runs](../provisioning/runs.md).
