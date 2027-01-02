---
title: Run your CI jobs
description: Install a GitHub Actions runner on a server of your own with a playbook, and watch its jobs in mylab.
---

A **runner** is the program that runs your CI jobs. On a server of your own,
it costs no minutes at GitHub, and keeps its Docker images between jobs. mylab
installs it with a playbook, and shows each job as it runs.

> [!WARNING]
> **Use a private repository for this, never a public one.** Anyone can send a
> public repository a pull request, whose code could then run on your server.
> A job can use Docker, which makes it as good as root there.

You need a private repository on GitHub in which you're an admin. Any small
one will do.

This page is for GitHub. For Forgejo's runner,
[write a playbook](../provisioning/playbooks.md) of its own; mylab
[shows its jobs](../guides/connect-ci-jobs.md) the same way.

## 1. Create a project and a server for it

CI jobs need a lot of power at times, so they get a server of their own, away
from your apps. It runs plain Docker in no cluster, which makes its project a
**bare-metal** one.

#### [Web UI](#tab/ui)

1. On **Projects**, choose **Create project**, name it `ci`, choose **Bare
   metal**, and choose **Create project**.
2. In it, create the SSH key `deploy`, as in
   [Create a project](project.md#2-create-its-ssh-key).
3. Run the platform playbook `create-servers`, as in
   [Create the servers](servers.md#5-run-it), with these extra vars:

   ```json
   {"ssh_public_key": "ssh-ed25519 AAAA…", "server_prefix": "runner", "server_count": 1}
   ```

4. Add the server as `runner-1`, as in
   [Add the servers](servers.md#6-add-the-servers-to-the-project), without a
   cluster role.

#### [labctl](#tab/cli)

```sh
labctl project create ci --cluster-type bare-metal
labctl project use ci
labctl ssh-key create deploy --generate
key=$(labctl ssh-key get deploy | sed -n 's/^Public key: *//p')
labctl run create-servers --platform -e "ssh_public_key=$key" -e server_prefix=runner -e server_count=1 --follow
```

Add the server with the address that the run shows, and its fingerprint, as
in [Add the servers](servers.md#6-add-the-servers-to-the-project):

```sh
labctl server create runner-1 --address 203.0.113.14 --ssh-user root --ssh-key deploy --expected-host-key-fingerprint SHA256:…
```

---

## 2. Save the registration token

In your repository on GitHub, open **Settings → Actions → Runners → New
self-hosted runner**. Under **Configure**, the command has a token after
`--token`. It works for an hour, and only to register a runner.

#### [Web UI](#tab/ui)

In the project `ci`, open **Variables**, and choose **Create variable**. Name
it `GITHUB_RUNNER_TOKEN`, paste the token as its **Value**, check **Secret**,
and choose **Create variable**.

#### [labctl](#tab/cli)

It asks for the token, and doesn't show it while you paste:

```sh
labctl variable create GITHUB_RUNNER_TOKEN --secret --value-file -
```

---

## 3. Add the playbook

Save this as `github-runner.yml`. It installs Docker and the runner, registers
it, and starts it at every boot:

```yaml
# Installs one GitHub Actions runner on each server of the run, as a systemd
# service, with Docker, and registers it with a repository or an
# organization. Running it again changes nothing.
#
# Extra vars:
#   github_url  required: the repository's or the organization's address, such
#               as https://github.com/acme/shop
# Variables of the project:
#   GITHUB_RUNNER_TOKEN  secret: the registration token from GitHub, which
#                        lasts an hour. Only a new runner needs it.
- name: Install a GitHub Actions runner
  hosts: all
  become: true
  vars:
    runner_version: 2.339.1
    runner_builds:
      x86_64: {name: x64, sha256: 54f810059f43463d2caf9d57fec2fc04fab8f57fd207c6d77be57ff7f07ba11f}
      aarch64: {name: arm64, sha256: e281e58381a03c67a5f4387b0323ac57c879e24872a46e14570b1ef0690f49d0}
    runner_build: "{{ runner_builds[ansible_facts.architecture] }}"
    runner_dir: /opt/actions-runner
  tasks:
    - name: Check the address and the system
      ansible.builtin.assert:
        that:
          - github_url | default('') is match('^https://github\.com/[A-Za-z0-9-]+(/[A-Za-z0-9._-]+)?$')
          - ansible_facts.distribution in ['Debian', 'Ubuntu']
          - ansible_facts.architecture in runner_builds
        quiet: true
        fail_msg: >-
          Give github_url, such as https://github.com/acme/shop. The server needs Debian or Ubuntu,
          on amd64 or arm64.

    - name: See what's installed and registered
      ansible.builtin.stat:
        path: "{{ runner_dir }}/{{ item }}"
      loop: [config.sh, .runner]
      register: runner_files

    - name: End a dry run here on a server without a runner
      ansible.builtin.meta: end_host
      when: ansible_check_mode and not runner_files.results[1].stat.exists

    - name: Install what Docker's repository and common jobs need
      ansible.builtin.apt:
        name: [ca-certificates, curl, git, jq, unzip]
        update_cache: true
        cache_valid_time: 3600

    - name: Add Docker's package key
      ansible.builtin.get_url:
        url: "https://download.docker.com/linux/{{ ansible_facts.distribution | lower }}/gpg"
        dest: /etc/apt/keyrings/docker.asc
        mode: "0644"

    - name: Add Docker's package repository
      ansible.builtin.copy:
        dest: /etc/apt/sources.list.d/docker.list
        content: "deb [signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/{{ ansible_facts.distribution | lower }} {{ ansible_facts.distribution_release }} stable\n"
        mode: "0644"
      register: docker_repo

    - name: Install Docker
      ansible.builtin.apt:
        name: [docker-ce, docker-ce-cli, containerd.io, docker-buildx-plugin, docker-compose-plugin]
        update_cache: "{{ docker_repo is changed }}"

    - name: Create the runner's user
      ansible.builtin.user:
        name: github-runner
        system: true
        home: /var/lib/github-runner
        create_home: true
        shell: /bin/bash
        groups: [docker]
        append: true

    - name: Create the runner's directory
      ansible.builtin.file:
        path: "{{ runner_dir }}"
        state: directory
        owner: github-runner
        group: github-runner
        mode: "0750"

    # The runner updates itself, so this never replaces one that's there.
    - name: Install the runner
      when: not runner_files.results[0].stat.exists
      block:
        - name: Download it, and check it
          ansible.builtin.get_url:
            url: "https://github.com/actions/runner/releases/download/v{{ runner_version }}/actions-runner-linux-{{ runner_build.name }}-{{ runner_version }}.tar.gz"
            dest: /var/tmp/actions-runner.tar.gz
            checksum: "sha256:{{ runner_build.sha256 }}"
            mode: "0644"

        - name: Unpack it
          ansible.builtin.unarchive:
            src: /var/tmp/actions-runner.tar.gz
            dest: "{{ runner_dir }}"
            remote_src: true
            owner: github-runner
            group: github-runner

        - name: Install the libraries that it needs
          ansible.builtin.command:
            argv: ["{{ runner_dir }}/bin/installdependencies.sh"]

        - name: Delete the download
          ansible.builtin.file:
            path: /var/tmp/actions-runner.tar.gz
            state: absent

    # The runner reads its token from the environment, so that no command
    # line shows it.
    - name: Register it
      ansible.builtin.command:
        argv: [runuser, -u, github-runner, --, "{{ runner_dir }}/config.sh", --unattended,
               --url, "{{ github_url }}", --name, "{{ inventory_hostname }}", --labels, mylab, --replace]
        chdir: "{{ runner_dir }}"
      environment:
        ACTIONS_RUNNER_INPUT_TOKEN: "{{ mylab_vars.GITHUB_RUNNER_TOKEN | trim }}"
      no_log: true
      when: not runner_files.results[1].stat.exists

    - name: Write its service
      ansible.builtin.copy:
        dest: /etc/systemd/system/github-runner.service
        mode: "0644"
        content: |
          [Unit]
          Description=GitHub Actions runner
          After=docker.service network-online.target
          Wants=network-online.target

          [Service]
          User=github-runner
          WorkingDirectory={{ runner_dir }}
          ExecStart={{ runner_dir }}/run.sh
          Restart=always
          RestartSec=10s
          TimeoutStopSec=5min

          [Install]
          WantedBy=multi-user.target

    - name: Start it, now and at every boot
      ansible.builtin.systemd:
        name: github-runner
        enabled: true
        state: started
        daemon_reload: true
```

#### [Web UI](#tab/ui)

In the project, open **Playbooks**, and choose **Create playbook**. Name it
`github-runner`, paste the file into **Content**, choose **Validate**, then
**Create playbook**.

#### [labctl](#tab/cli)

```sh
labctl playbook validate -f github-runner.yml
labctl playbook create github-runner -f github-runner.yml
```

---

## 4. Install the runner

The second playbook installs mylab's worker, so that you see the server's
load and its containers.

#### [Web UI](#tab/ui)

1. On the playbook's page, choose **Run playbook**. Choose **Apply: make the
   changes**, and give your repository's address as the **Extra vars**:

   ```json
   {"github_url": "https://github.com/your-name/your-repository"}
   ```

2. Choose **Start run**, and wait until it has succeeded.
3. Open **Workers**, choose **Install workers**, and apply that too.

#### [labctl](#tab/cli)

```sh
labctl run github-runner -e github_url=https://github.com/your-name/your-repository --follow
labctl run worker-install --builtin --follow
```

---

On GitHub, **Settings → Actions → Runners** now lists `runner-1` as **Idle**.

## 5. Show its jobs in mylab

GitHub tells mylab about each job through a webhook, another one than
GitOps's.

#### [Web UI](#tab/ui)

In the project, open **Monitoring → CI jobs**, and choose **Connect GitHub**
twice: on the page, then in the form. It shows the webhook's **URL** and, this
once, its **secret**.

#### [labctl](#tab/cli)

It prints the webhook's URL and, this once, its secret:

```sh
labctl ci-jobs connection create --forge github
```

---

In your repository on GitHub, open **Settings → Webhooks → Add webhook**, and
set:

| Setting | Value |
|---|---|
| Payload URL | the webhook's URL |
| Content type | `application/json` |
| Secret | the webhook's secret |
| Which events | **Let me select individual events**: check **Workflow jobs** and **Workflow runs**, and clear **Pushes** |

## 6. Run a job

`runs-on` sends a job to your runner. Save this in the repository as
`.github/workflows/hello.yml`, and push it:

```yaml
name: Hello
on: push
permissions:
  contents: read
jobs:
  hello:
    runs-on: [self-hosted, mylab]
    steps:
      - run: docker run --rm hello-world
```

## Check that it worked

#### [Web UI](#tab/ui)

**Monitoring → CI jobs** shows the run within seconds:

![The CI jobs page, with the run of the workflow Hello](../images/first-steps/ci-jobs.webp)

Choose **Hello** to see its job, and the runner that ran it:

![The run's page, with the job hello on runner-1](../images/first-steps/ci-run.webp)

#### [labctl](#tab/cli)

```sh
labctl ci-jobs run list --limit 5
```

---

## Look inside a job while it runs

When your tests start containers, such as a database or the app itself, those
run on your own server, so mylab shows them while the job goes on. You can
read their logs live, and see why a test hangs before the job ends.

#### [Web UI](#tab/ui)

In the project, open **Monitoring → Containers**, and choose **Logs** in the
container's row. New lines appear as the test writes them:

![The live logs of a test's container, shop-test](../images/first-steps/ci-container-logs.webp)

#### [labctl](#tab/cli)

Ctrl-C ends the logs:

```sh
labctl container list --project ci --state running
labctl container logs shop-test --follow --project ci
```

---

> [!NOTE]
> - This works for your own runners, and not for GitHub's: mylab sees only the
>   servers that have its worker.
> - Look while the job runs: a container that the job removes, as `docker run
>   --rm` and `docker compose down` do, takes its logs with it.
> - The steps' own output stays on GitHub.

## When it goes wrong

| What you see | What to do |
|---|---|
| The run fails at **Register it** | the token is older than an hour, or `github_url` isn't the repository that it's from. Save a new token in the variable, and run the playbook again |
| The job stays queued on GitHub | no runner has the labels in `runs-on`: check that `runner-1` is **Idle** there |
| The job runs, but mylab doesn't show it | see [When nothing comes](../guides/connect-ci-jobs.md#when-nothing-comes) |

## Next

[Clean up](clean-up.md) when you no longer need the servers, and see there
where to go next. [CI jobs](../monitoring/ci-jobs.md) explains what each
state means.
