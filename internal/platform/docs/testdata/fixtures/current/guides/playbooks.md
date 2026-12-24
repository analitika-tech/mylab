# Playbooks

A playbook runs on the project's servers with Ansible.

## Run one

```yaml
- hosts: all
  tasks:
    - ansible.builtin.ping:
```

## Add it to the project

#### [Web UI](#tab/ui)

1. Open **Playbooks**, then **Add playbook**.
2. Paste the playbook, and select **Add playbook**.

#### [labctl](#tab/cli)

```sh
labctl playbook create ping --file ping.yml
```

---

Both add the same playbook.

## Start a run

A tab chosen above is chosen here too, and on the next page.

### [Web UI](#tab/ui)

On the playbook's page, select **Run**.

> [!TIP]
> **Check** runs it without changing anything.

### [labctl](#tab/cli)

```sh
labctl run ping --follow
```

## Modes

#### [Run](#tab/run)

Changes the servers.

#### [Check](#tab/check)

Changes nothing, and says what a run would change.

---

See [platform playbooks](platform-playbooks.md) for the ones that admins share.
