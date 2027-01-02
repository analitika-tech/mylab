---
title: Create the servers
description: Let mylab create three servers at Hetzner Cloud with a platform playbook, and add them to the project.
---

mylab creates servers by running an Ansible playbook that calls the
provider's API. This one is a **platform playbook**: an admin adds it once,
and every project can run it.

You could also create three servers by hand, and go on with
[step 6](#6-add-the-servers-to-the-project).

## 1. Install Hetzner's Ansible collection

The playbook needs Hetzner's modules on the master. On the **master's
server**, run these one at a time:

```sh
cd /opt/mylab && docker compose exec master mylab-master ansible collection install hetzner.hcloud:7.3.0
```

```sh
cd /opt/mylab && docker compose exec master mylab-master ansible python install requests==2.34.2 python-dateutil==4.0.0
```

They print what they installed:

```text
installed hetzner.hcloud:7.3.0
installed requests==2.34.2
installed python-dateutil==4.0.0
```

## 2. Create an API token at Hetzner

In Hetzner's console, open your project, then **Security → API tokens**, and
choose **Generate API token**. Give it a description, and **Read & Write**:

![Hetzner's form Generate API token, with Read & Write chosen](../images/first-steps/hetzner-token.webp)

Hetzner shows the token once. Leave the page open until you've saved the
token in mylab, in the next step.

> [!WARNING]
> Whoever has this token can create and delete servers at your cost. Don't
> put it in a file, a repository or a chat, an AI agent's included.

## 3. Save the token in mylab

It goes into a platform variable that's secret, and that only platform
playbooks can use: no project can read it.

#### [Web UI](#tab/ui)

1. Open **Operations → Variables**, and choose **Create variable**.
2. Name it `HCLOUD_TOKEN`, and paste the token as its **Value**.
3. Check **Secret**, and choose **Platform playbooks only** under **Scope**.

   ![The form of the platform variable HCLOUD_TOKEN, secret, and for platform playbooks only](../images/first-steps/platform-variable.webp)

4. Choose **Create variable**.

#### [labctl](#tab/cli)

It asks for the token, and doesn't show it while you paste:

```sh
labctl platform-variable create HCLOUD_TOKEN --secret --scope platform-playbooks
```

---

## 4. Add the playbook

Save this as `create-servers.yml` on your computer. It creates one to three
servers with Debian 13, and a firewall that opens SSH and the web to
everyone, and Swarm's ports only between the servers. It never changes or
deletes a server that exists.

```yaml
# Creates a project's servers at Hetzner Cloud, 3 at most, with a firewall.
# It never changes or deletes a server that exists: running it again adds
# the ones that are missing, and opens the firewall between all of them.
#
# Extra vars:
#   ssh_public_key  required: the public key of one of the project's SSH keys
#   server_prefix   the servers' names before -1, -2 and -3: shop
#   server_count    how many, 1 to 3: 3
#   server_type     cx23, cax11, cpx02, cpx12 or cpx22: the first of them in stock
#   location        hel1, fsn1 or nbg1: the first that has the type in stock
- name: Create the project's servers at Hetzner Cloud
  hosts: localhost
  gather_facts: false
  module_defaults:
    group/hetzner.hcloud.all:
      api_token: "{{ mylab_vars.HCLOUD_TOKEN }}"
      api_endpoint: https://api.hetzner.cloud/v1
  tasks:
    # Facts named mylab_* can't be replaced by extra vars.
    - name: Read the extra vars
      ansible.builtin.set_fact:
        mylab_key: "{{ ssh_public_key | default('') | string | trim }}"
        mylab_prefix: "{{ server_prefix | default('shop') | string }}"
        mylab_count: "{{ server_count | default(3) | string }}"
        mylab_type: "{{ server_type | default('auto') | string }}"
        mylab_location: "{{ location | default('auto') | string }}"

    - name: Check them
      ansible.builtin.assert:
        that:
          - mylab_key is match('^(ssh-ed25519|ssh-rsa|ecdsa-sha2-nistp[0-9]+) [A-Za-z0-9+/=]+( [^\n]*)?$')
          - mylab_prefix is match('^[a-z]([a-z0-9-]{0,38}[a-z0-9])?$')
          - mylab_count in ['1', '2', '3']
          - mylab_type in ['auto', 'cx23', 'cax11', 'cpx02', 'cpx12', 'cpx22']
          - mylab_location in ['auto', 'fsn1', 'nbg1', 'hel1']
        quiet: true
        fail_msg: >-
          Give ssh_public_key, the public key from the project's SSH keys page. server_prefix takes lower-case
          letters, digits and hyphens, server_count 1 to 3, server_type cx23, cax11, cpx02, cpx12
          or cpx22, and location hel1, fsn1 or nbg1.

    - name: Name the servers, and what they share
      ansible.builtin.set_fact:
        mylab_names: "{{ [mylab_prefix] | product(range(1, mylab_count | int + 1)) | map('join', '-') | list }}"
        mylab_firewall: "mylab-{{ mylab_project_id }}"
        # Hetzner takes each public key once, so its name comes from the key.
        mylab_key_name: "mylab-{{ (mylab_key.split(' ')[:2] | join(' ') | hash('sha256'))[:16] }}"
        mylab_labels:
          mylab-project: "{{ mylab_project_id }}"

    - name: Find the servers that exist
      hetzner.hcloud.server_info:
      register: mylab_before

    - name: Refuse the name of a server that isn't this project's
      ansible.builtin.assert:
        that: item.labels['mylab-project'] | default('') == mylab_project_id
        quiet: true
        fail_msg: "{{ item.name }} exists at Hetzner, and isn't this project's. Choose another server_prefix."
      loop: "{{ mylab_before.hcloud_server_info | selectattr('name', 'in', mylab_names) | list }}"
      loop_control:
        label: "{{ item.name }}"

    - name: List the servers to create
      ansible.builtin.set_fact:
        mylab_missing: "{{ mylab_names | difference(mylab_before.hcloud_server_info | map(attribute='name') | list) | sort }}"

    - name: Read Hetzner's server types
      hetzner.hcloud.server_type_info:
      register: mylab_types

    # The types in the order to prefer them, each in the locations that have
    # it in stock.
    - name: Find what's in stock
      ansible.builtin.set_fact:
        mylab_stock: >-
          {%- set found = [] -%}
          {%- for type in ['cx23', 'cax11', 'cpx02', 'cpx12', 'cpx22'] if mylab_type in ['auto', type] -%}
          {%- for info in mylab_types.hcloud_server_type_info if info.name == type -%}
          {%- for place in ['hel1', 'fsn1', 'nbg1'] if mylab_location in ['auto', place] -%}
          {%- for l in info.locations if l.name == place and l.available and not l.deprecation -%}
          {%- set _ = found.append({'type': type, 'location': place}) -%}
          {%- endfor -%}{%- endfor -%}{%- endfor -%}{%- endfor -%}
          {{ found }}

    - name: Refuse when nothing fits
      ansible.builtin.assert:
        that: mylab_missing | length == 0 or mylab_stock | length > 0
        quiet: true
        fail_msg: Hetzner has none in stock. Leave out server_type and location, or try again later.

    - name: Say what this run creates
      ansible.builtin.debug:
        msg: "To create: {{ (mylab_missing | join(', ') ~ ', ' ~ mylab_stock[0].type ~ ' in ' ~ mylab_stock[0].location) if mylab_missing else 'nothing' }}"

    - name: End a dry run here
      ansible.builtin.meta: end_play
      when: ansible_check_mode

    - name: Add the SSH key
      hetzner.hcloud.ssh_key:
        name: "{{ mylab_key_name }}"
        public_key: "{{ mylab_key }}"

    # Without rules, a new firewall lets nothing in. One that exists keeps
    # its rules until the last step sets them.
    - name: Create the firewall
      hetzner.hcloud.firewall:
        name: "{{ mylab_firewall }}"
        labels: "{{ mylab_labels }}"

    - name: Create the servers
      hetzner.hcloud.server:
        name: "{{ item }}"
        server_type: "{{ mylab_stock[0].type }}"
        image: debian-13
        location: "{{ mylab_stock[0].location }}"
        ssh_keys: ["{{ mylab_key_name }}"]
        firewalls: ["{{ mylab_firewall }}"]
        labels: "{{ mylab_labels }}"
        state: started
      loop: "{{ mylab_missing }}"

    - name: Read the project's servers
      hetzner.hcloud.server_info:
        label_selector: "mylab-project={{ mylab_project_id }}"
      register: mylab_after

    - name: List their addresses
      ansible.builtin.set_fact:
        mylab_servers: "{{ mylab_after.hcloud_server_info | sort(attribute='name') }}"
        mylab_nodes: "{{ mylab_after.hcloud_server_info | map(attribute='ipv4_address') | sort | product(['/32']) | map('join') | list }}"

    - name: Open SSH and the web to everyone, and Swarm's ports between the servers
      hetzner.hcloud.firewall:
        name: "{{ mylab_firewall }}"
        rules:
          - {description: ping, direction: in, protocol: icmp, source_ips: [0.0.0.0/0, "::/0"]}
          - {description: SSH, direction: in, protocol: tcp, port: "22", source_ips: [0.0.0.0/0, "::/0"]}
          - {description: HTTP, direction: in, protocol: tcp, port: "80", source_ips: [0.0.0.0/0, "::/0"]}
          - {description: HTTPS, direction: in, protocol: tcp, port: "443", source_ips: [0.0.0.0/0, "::/0"]}
          - {description: Swarm managers, direction: in, protocol: tcp, port: "2377", source_ips: "{{ mylab_nodes }}"}
          - {description: Swarm nodes, direction: in, protocol: tcp, port: "7946", source_ips: "{{ mylab_nodes }}"}
          - {description: Swarm nodes, direction: in, protocol: udp, port: "7946", source_ips: "{{ mylab_nodes }}"}
          - {description: Swarm networks, direction: in, protocol: udp, port: "4789", source_ips: "{{ mylab_nodes }}"}

    - name: Wait until they answer on SSH
      ansible.builtin.wait_for:
        host: "{{ item.ipv4_address }}"
        port: 22
        search_regex: OpenSSH
        timeout: 300
      loop: "{{ mylab_servers }}"
      loop_control:
        label: "{{ item.name }}"

    - name: Show the addresses to add in mylab
      ansible.builtin.debug:
        msg: "{{ item.name }}: {{ item.ipv4_address }}"
      loop: "{{ mylab_servers }}"
      loop_control:
        label: "{{ item.name }}"
```

#### [Web UI](#tab/ui)

1. Open **Operations → Playbooks**, and choose **Create playbook**.
2. Name it `create-servers`, and write `HCLOUD_TOKEN` in **Platform-only
   variables**.
3. Paste the file into **Content**, and choose **Validate**.
4. Choose **Create playbook**. Its page shows that it may use the token:

   ![The page of the platform playbook create-servers, with HCLOUD_TOKEN under its platform-only variables](../images/first-steps/platform-playbook.webp)

#### [labctl](#tab/cli)

The master checks the file first, then saves it:

```sh
labctl platform-playbook validate -f create-servers.yml
labctl platform-playbook create create-servers -f create-servers.yml --platform-only-variables HCLOUD_TOKEN
```

---

> [!TIP]
> For another provider, or other servers, ask your AI agent for a playbook
> like this one. It can validate, add and run it with the same commands.
> Read it before you run it.

## 5. Run it

Start with a dry run. It asks Hetzner what's in stock, says what it would
create, and creates nothing.

> [!NOTE]
> Each run needs the **public** key of `deploy`, which isn't a secret: it only
> lets mylab in. The private key stays encrypted in mylab. You give the public
> key with the run, since a project's variable doesn't work here: a playbook
> that uses a platform-only variable, such as `HCLOUD_TOKEN`, never reads the
> project's. That
> [keeps the token safe from the projects](../admin/playbooks.md#a-credential-for-platform-playbooks-only).

#### [Web UI](#tab/ui)

1. In the project `shop`, open **Playbooks**, then **Platform playbooks**,
   and choose **create-servers**, then **Run playbook**.
2. In **Extra vars**, give the public key of the SSH key `deploy`, which its
   page has:

   ```json
   {"ssh_public_key": "ssh-ed25519 AAAA…"}
   ```

   ![The form that runs create-servers as a dry run, with the public key in its extra vars](../images/first-steps/run-form.webp)

3. Choose **Start run**. Near its end, the output says what it would create:

   ![The dry run's output: to create are shop-1, shop-2 and shop-3](../images/first-steps/dry-run.webp)

4. Run it again, with **Apply: make the changes** as the mode, and the same
   extra vars. At its end, it shows the servers' addresses:

   ![The run's output, with the address of each server](../images/first-steps/servers-created.webp)

#### [labctl](#tab/cli)

The first line keeps the public key in a shell variable, for both runs:

```sh
key=$(labctl ssh-key get deploy | sed -n 's/^Public key: *//p')
labctl run create-servers --platform -e "ssh_public_key=$key" --check --follow
```

Near its end, it says what it would create, such as:

```text
"msg": "To create: shop-1, shop-2, shop-3, cpx02 in hel1"
```

Then create them:

```sh
labctl run create-servers --platform -e "ssh_public_key=$key" --follow
```

At its end, it shows each server's address:

```text
"msg": "shop-1: 203.0.113.11"
"msg": "shop-2: 203.0.113.12"
"msg": "shop-3: 203.0.113.13"
```

---

## 6. Add the servers to the project

mylab doesn't know the new servers yet. `shop-1` manages the swarm, and the
others are its workers.

Before you add a server, read its host key's fingerprint from your own
computer, to compare it with what the master sees:

```sh
ssh-keyscan -t ed25519 203.0.113.11 2>/dev/null | ssh-keygen -lf -
```

#### [Web UI](#tab/ui)

1. In the project, open **Servers**, and choose **Add server**.
2. Give the address of `shop-1`, the user `root` and the SSH key `deploy`,
   then choose **Probe server**.

   ![The form Add server, with the address, port, user and SSH key](../images/first-steps/add-server.webp)

3. Compare the fingerprint. Then name the server `shop-1`, choose
   **Manager** as its **Cluster role**, and choose **Add server**.

   ![The second step of Add server: the host key's fingerprint, the name and the cluster role](../images/first-steps/add-server-host-key.webp)

4. Add `shop-2` and `shop-3` the same way, with the role **Worker**.

#### [labctl](#tab/cli)

Replace the addresses by your servers', and each `SHA256:…` by that server's
fingerprint. The master refuses a server whose key is another one:

```sh
labctl server create shop-1 --address 203.0.113.11 --ssh-user root --ssh-key deploy --cluster-role manager --expected-host-key-fingerprint SHA256:…
labctl server create shop-2 --address 203.0.113.12 --ssh-user root --ssh-key deploy --cluster-role worker --expected-host-key-fingerprint SHA256:…
labctl server create shop-3 --address 203.0.113.13 --ssh-user root --ssh-key deploy --cluster-role worker --expected-host-key-fingerprint SHA256:…
```

---

## Check that it worked

#### [Web UI](#tab/ui)

**Servers** lists all three, each with its host key **Pinned**:

![The list of the project's servers, shop-1 to shop-3](../images/first-steps/servers.webp)

#### [labctl](#tab/cli)

```sh
labctl server list
```

---

## When it goes wrong

| What you see | What to do |
|---|---|
| `could not resolve the module_defaults group hetzner.hcloud.all` | the collection isn't installed: do [step 1](#1-install-hetzners-ansible-collection) |
| `Hetzner has none in stock` | leave out `server_type` and `location` if you gave them, or try again later |
| `exists at Hetzner, and isn't this project's` | another server has that name: give another `server_prefix`, such as `shop2`, in the extra vars |

## Next

[Install the workers](workers.md).
[Create servers with a platform playbook](../guides/platform-playbook-servers.md)
explains how such playbooks work, with Proxmox as its example.
