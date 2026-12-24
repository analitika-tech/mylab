---
title: Ansible collections and Python packages
description: Install the Ansible collections and Python packages that playbooks need on the master, and keep them across upgrades.
---

Playbooks can use the collections that the image carries, `community.general`, `community.docker` and `ansible.posix`. Install others from [Galaxy](https://galaxy.ansible.com), such as your provider's for playbooks that create VMs, and the Python packages that their modules need from [PyPI](https://pypi.org). A module that runs on `localhost`, as those that call a provider's API do, needs its packages on the master.

**A collection is code that runs in the playbook runs of every project that uses it.** It runs on the master, as a run's unprivileged user, and as root on the servers, with the variables that the playbook gives it. Install only what you trust. Only someone with access to the master's host can install: there's no API for it.

For Proxmox, install the collection, then the Python packages that its modules need, and list what there is. Paste each line on its own: `docker compose exec` gives the master's command the terminal, which would take the lines pasted after it.

```sh
docker compose exec master mylab-master ansible collection install community.proxmox:2.1.0
```

```sh
docker compose exec master mylab-master ansible python install proxmoxer==2.3.0 requests==2.34.2
```

```sh
docker compose exec master mylab-master ansible list
```

- **Installing** needs an exact version of each, and installs their dependencies too. The collection's documentation names the Python packages that its modules need. The next run uses them; a run that's in progress keeps what it started with. An install that fails changes nothing. The master needs to reach `galaxy.ansible.com`, `pypi.org` and `files.pythonhosted.org`.
- **Upgrading** one is installing its new version.
- **Removing:** `ansible collection remove community.proxmox`, or `ansible python remove proxmoxer requests`. The dependencies that nothing else needs go too.
- **`ansible list`** shows what there is, from the image and installed. An installed collection replaces the image's of the same name, in every project. The image's Python packages win over installed ones, so that none can break Ansible.
- **A package without a wheel** for the image's Python and platform can't be installed: building one would run its code as the master.

They're kept in the volume `mylab-ansible`, so they're still there when the container is recreated or upgraded. When an upgrade changes the image's Python, the Python packages are missing until you install them again, and the master's log says so at startup. `ansible sync` installs everything that was asked for again, at the same versions:

```sh
docker compose exec master mylab-master ansible sync
```

**An installation from before this volume existed** needs it in `compose.yaml`: installing is refused without it. Take the release's `compose.yaml`, as an [upgrade](upgrade.md) does, or add the volume to yours, and run `docker compose up -d`:

```yaml
services:
  master:
    volumes:
      - mylab-data:/var/lib/mylab
      - mylab-ansible:/var/lib/mylab-ansible
volumes:
  mylab-data:
  mylab-ansible:
```

**`mylab-master backup` doesn't include them.** Keep the list of what you installed with the backups, to install it again on a new host. `ansible list` prints it, and so does this, as the arguments of the two install commands:

```sh
docker compose exec -T master cat /var/lib/mylab-ansible/current/installed.json |
  jq -r '(.collections | to_entries | map("\(.key):\(.value)")), (.python | to_entries | map("\(.key)==\(.value)")) | join(" ")'
```
