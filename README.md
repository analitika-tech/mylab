# mylab

mylab is software that lets developers **provision**, **manage** and **scale** their deployments. Those three words stand apart for a reason: they name the basic building blocks it's made of.

It's self-hosted: on your own hardware, at a hosting provider, or both. Your data and your encryption key stay with you. It's free software, under the [GNU AGPL v3](LICENSE).

![The web UI's Cluster page of a Kubernetes project: the cluster's resources, its health and its namespaces](docs/images/web-ui.png)

## Quick start

The dev lab runs mylab on your machine, in containers, with servers for it to manage. It needs Docker with Compose, GNU Make, curl, OpenSSL and `ssh-keygen`:

```sh
git clone https://github.com/analitika-tech/mylab.git && cd mylab
make lab-up
make lab-seed-data
```

Then sign in at <http://localhost:8080> as `admin@lab.test`, with the password `correct horse battery staple`, and open a project.

## How it came about

After five years in the industry, building and releasing software for startups and enterprises, I kept watching the same problems repeat themselves, and Analitika needed a way to deploy clusters to host and manage its own software. None of the existing PaaS (Platform as a Service) products covered our needs.

## How we do it differently

We build the infrastructure and the tools around things that are already proven, Docker Swarm and Kubernetes, instead of replacing them. Your applications' traffic is yours to route: mylab doesn't sit in front of it. This is where the building blocks come in:

- **Provisioning** connects servers to the platform and configures them. mylab keeps each server's address and SSH key, and uses Ansible to connect to the servers and set them up.
- **Monitoring** is the second building block. "Manage" sounds better than "monitor" in the first sentence, but this is what gives you insight into what you provisioned. It watches the servers themselves (CPU, memory, disk space, network traffic) and the services deployed in the clusters.
- **Deployments** is an interface, the web UI and `labctl`, the command line, that makes deploying easier. It gives developers the three things they need to ship what they build: an easy surface to deploy on, automatic deployments, and scaling.

## Why we're doing this

I don't want to hype you up, but we'd miss something if we didn't. This has been a passion of mine, and I've done it by hand for a long time. Now it's time to automate it, and to share the idea and the experience with others, who will need it. Call them "software factories" or anything else: tech is changing, more and more software will be made, and more and more companies will want to deploy it on their own premises. They'll need a PaaS to manage it all. Why not drive that movement?

## What it does

- **Projects and access:** each project has its own servers, members and roles, and its own audit log. People get in by invitation, with an emailed sign-in link, MFA, and personal access tokens for automation.
- **Servers:** register servers with their SSH keys, and run Ansible playbooks against them, by hand or on a schedule. Built-in playbooks install mylab's agent, form a Docker Swarm or a k3s cluster, and set up a PostgreSQL server.
- **Deployments:** Compose stacks on Swarm, and resources, files of Kubernetes objects, on Kubernetes. Every change is a revision you can roll back to, and a git repository can drive them (GitOps).
- **Live view:** each cluster's nodes and services, logs, terminals in running containers, and commands on servers, from the browser or the command line.
- **Attention and alerts:** each project's inventory lists what's wrong, such as a server gone, a failed deployment or a full disk. Alerts reach each person the way they chose.
- **Notes and docs:** notes tie knowledge to what it's about, with dates that raise alerts in time. Your company's docs, from git, are searchable in mylab.

## How it works

mylab is three programs:

- **`mylab-master`**, the server. It holds all state in SQLite, serves the API, the web UI and the docs, and runs Ansible. It never talks to Docker.
- **`mylab-worker`**, the agent on each managed server, or inside a Kubernetes cluster. It connects out to the master, reports the host's health, and runs the master's typed commands against the local Docker Engine or the cluster's API.
- **`labctl`**, the command line, for Linux, macOS and Windows. It signs in with a device login, approved in the browser.

The master runs as one container, behind Caddy, which gets its TLS certificate. Secrets are encrypted with keys that are wrapped by your key-encryption key (KEK), so a backup is useless without the KEK.

## Running it

### Try it on your machine

The dev lab of the [quick start](#quick-start) runs everything in containers: the master, Debian "VMs" with Docker Engine that stand in for your servers, a mail catcher, a registry and a forge. `make lab-up` builds and starts the lab, with the master on <http://localhost:8080>, and `make lab-seed-data` gives it users, projects, servers, workers and a Swarm, and `make lab-seed-data K8S=1` a Kubernetes cluster too, with k3s. Emails go to Mailpit, on <http://localhost:8025>. `make lab-stop` stops the lab and keeps its state, and `make lab-down` deletes it. [`dev/README.md`](dev/README.md) has the rest.

### Install it on a server

You need a Linux server with Docker Engine and Compose, a domain whose DNS points at it, and ports 80 and 443 open. An SMTP account is optional: without one, mylab works, but can't invite users, or send sign-in links and alerts by email ([Email](docs/site/operations/install.md#email)). `deploy/` is the whole deployment, and `/opt/mylab` its directory. Paste each block on its own: a command that may ask you something, such as `sudo` or the password, ends its block, so that it never takes the next lines as your answer.

There's no release yet, so this copies `main`'s `deploy/`. Once there are releases, add `--branch` and the tag of the one that you install, so that `deploy/` matches its image:

```sh
git clone https://github.com/analitika-tech/mylab.git /tmp/mylab
sudo mkdir -p /opt/mylab && sudo cp -R /tmp/mylab/deploy/. /opt/mylab/ && sudo chown -R "$USER" /opt/mylab
```

The secrets go in the deployment's `secrets/`, where Compose reads them: a new key-encryption key (KEK), then the SMTP password, which the second block asks for without showing what you type. Skip that block if you have no SMTP account:

```sh
cd /opt/mylab
mkdir -m 0700 secrets && (umask 077 && openssl rand -base64 32 >secrets/mylab_kek)
```

```sh
(umask 077; trap 'stty echo; echo' EXIT; trap 'exit 130' INT; stty -echo; printf 'SMTP password: '; IFS= read -r password && printf '%s\n' "$password" >secrets/smtp_password)
```

Give them to uid 10001, the master's, and check them: `ls -l` shows each as `-rw-------`, owned by `10001 10001`.

```sh
sudo chown 10001:10001 secrets/* && ls -l secrets/
```

Fill in `.env`, with the version, the domain and, if you have one, the mail server, in your editor, or nano when `EDITOR` names none, and start it:

```sh
cp .env.example .env && ${EDITOR:-nano} .env
```

```sh
docker compose up -d
```

Then take the setup token from `docker compose logs master`, open `https://<your domain>/setup`, and create the first admin. Keep a copy of `secrets/mylab_kek` somewhere safe: without it, the secrets in the database and in its backups are lost. It's uid 10001's, so reading it takes `sudo`:

```sh
sudo cat secrets/mylab_kek
```

**The images:** every release publishes the platform's image, which runs the master, and the worker's, which runs in a connected Kubernetes cluster, to GitHub's container registry, as [`ghcr.io/analitika-tech/mylab/platform`](https://github.com/analitika-tech/mylab/pkgs/container/mylab%2Fplatform) and [`ghcr.io/analitika-tech/mylab/worker`](https://github.com/analitika-tech/mylab/pkgs/container/mylab%2Fworker), which anyone can pull without a login. They're `deploy/`'s defaults. Until the first release, build the image on the server instead, with `make image` in `/tmp/mylab`, and set `MYLAB_IMAGE=mylab-platform` and `MYLAB_VERSION=dev` in `.env`.

[Install the master](docs/site/operations/install.md), in the served docs, goes through it step by step. The pages after it cover upgrades, backups, keys and troubleshooting.

**With an AI agent:** the [mylab skillset](https://github.com/analitika-tech/mylab-skillset) is a repository of skills that an agent, such as Claude Code, follows. Its `install-master` skill does all of the above on your server over SSH, checks it from outside, and records it in a private copy of the skillset, which keeps your infrastructure's docs. Its `onboarding` skill explains mylab and starts the install, `gitops` connects your infrastructure's repository to the master, and `upgrade-master` upgrades it to a new release.

### Use it

Every master serves `labctl` for each platform, and its own docs. Its **Command line** page gives the command for your machine, such as, on Linux:

```sh
curl -fsSo labctl https://<your domain>/api/v1/cli/downloads/linux/amd64 && sudo install -m 0755 labctl /usr/local/bin/ && rm labctl
```

Then sign in, which you approve in the browser, and create a project:

```sh
labctl login https://<your domain>
labctl project create web
```

From there, [Concepts](docs/site/getting-started/concepts.md) explains projects, servers, clusters and stacks, and the guides take you from new servers to a deployed stack.

### Build it from source

You need Go, which fetches the toolchain that `go.mod` pins, and GNU Make. `make build` builds `bin/mylab-master`, `bin/mylab-worker` and `bin/labctl`, `make image` the platform image, `mylab-platform:dev`, and `make check` runs the checks of what your branch changes:

```sh
make build
make image
make check
```

`make` lists every target.

## Status

mylab is young and moving fast. This repository has no release yet: what `main` builds are development builds, versioned `0.8.0-dev.N`, which no release has vouched for. We're working toward 1.0, which will promise compatibility within 1.x for the API, the worker protocol and `labctl`. We use it for our own infrastructure: Swarm and Kubernetes clusters, a database server, and the runners that build mylab itself.

## Documentation

- **The served docs,** which every master serves at `/docs`, and `labctl docs` in the terminal, are in [`docs/site/`](docs/site/index.md).
- **The design** and the rules the code follows: [`docs/DESIGN.md`](docs/DESIGN.md). The web UI's design system: [`docs/GUIDE.md`](docs/GUIDE.md).
- **The API:** [`api/openapi.json`](api/openapi.json), and `/api/v1/docs` on a master in development.
- **Skills for AI agents,** which explain mylab, install and upgrade the master, and connect your infrastructure's repository to it: the [mylab skillset](https://github.com/analitika-tech/mylab-skillset).

## Contributing

See [`CONTRIBUTING.md`](CONTRIBUTING.md). Report a bug or ask for a feature in the [issues](https://github.com/analitika-tech/mylab/issues), and send a change as a [pull request](https://github.com/analitika-tech/mylab/pulls), with every commit signed off. Everyone who takes part follows the [code of conduct](CODE_OF_CONDUCT.md). Report a vulnerability privately, as [`SECURITY.md`](SECURITY.md) says, never in an issue.

## Licence

mylab is free software, under the [GNU Affero General Public License, version 3](LICENSE). Copyright © 2026 the mylab authors. [`NOTICE`](NOTICE) lists the Go modules that its binaries link, with their licences, and [`packaging/THIRD-PARTY.md`](packaging/THIRD-PARTY.md) what its images carry beside them. [Licences](docs/site/reference/licences.md), in the served docs, says what the licence lets you do, and asks of you.
