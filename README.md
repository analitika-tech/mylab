# mylab

mylab is software that lets developers **provision**, **manage** and **scale** their deployments. Those three words stand apart for a reason: they name the basic building blocks it's made of.

It's self-hosted: on your own hardware, at a hosting provider, or both. Your data and your encryption key stay with you. It's free software, under the [GNU AGPL v3](LICENSE).

![The web UI's Cluster page of a Kubernetes project: the cluster's resources, its health and its namespaces](docs/images/web-ui.png)

## Quick start

Install the newest release on a Linux server with Docker Engine and Compose, Git and OpenSSL. You need a domain whose DNS points at the server, ports 80 and 443 open, and a user who may run `docker`. You don't need a mail server: email is optional, and can come later. Paste each block on its own, in the same shell.

**1. Get the release.** This finds the newest one, copies its `deploy/`, the whole deployment, to `/opt/mylab`, and sets its version in `.env`:

```sh
version=$(curl -fsSo /dev/null -w '%{redirect_url}' https://github.com/analitika-tech/mylab/releases/latest) && version=${version##*/v}
git clone --depth 1 --branch "v$version" https://github.com/analitika-tech/mylab.git /tmp/mylab &&
  sudo mkdir -p /opt/mylab && sudo cp -R /tmp/mylab/deploy/. /opt/mylab/ && sudo chown -R "$USER" /opt/mylab &&
  cd /opt/mylab && sed "s/^MYLAB_VERSION=.*/MYLAB_VERSION=$version/" .env.example >.env && grep ^MYLAB_VERSION= .env
```

**2. Create the key-encryption key (KEK),** which protects every secret that mylab keeps:

```sh
mkdir -m 0700 secrets && (umask 077 && openssl rand -base64 32 >secrets/mylab_kek) && sudo chown 10001:10001 secrets/mylab_kek
```

**3. Set your domain,** `MYLAB_DOMAIN`, in `.env`:

```sh
${EDITOR:-nano} .env
```

**4. Start it.** Once the master is healthy, this prints the setup token:

```sh
docker compose up -d --wait && docker compose logs master | grep -o 'setup token mlb_[a-z2-7]*'
```

Open `https://<your domain>/setup`, and create the first admin with the token. Then copy the KEK, which `sudo cat secrets/mylab_kek` shows, to somewhere safe: without it, the secrets in the database and in its backups are lost.

**Email:** without a mail server, mylab works, but can't invite users, or send sign-in links and alerts by email. [Email](docs/site/operations/install.md#email) says how to set one up, now or later.

[Install the master](docs/site/operations/install.md) explains each step and the keys. The pages after it cover upgrades, backups and troubleshooting.

**With an AI agent:** the [mylab skillset](https://github.com/analitika-tech/mylab-skillset) is a repository of skills that an agent, such as Claude Code, follows. Its `install-master` skill does all of the above on your server over SSH, checks it from outside, and records it in a private copy of the skillset, which keeps your infrastructure's docs. Its `onboarding` skill explains mylab and starts the install, `gitops` connects your infrastructure's repository to the master, and `upgrade-master` upgrades it to a new release.

## What it does

- **Projects and access:** each project has its own servers, members and roles, and its own audit log. People get in by invitation, and sign in with an emailed link or a password, with MFA, or through your OpenID Connect provider (single sign-on). Personal access tokens are for automation.
- **Project types:** a Docker Swarm, a Kubernetes cluster, which mylab forms with k3s or which you have already, bare-metal servers that run plain Docker or CI runners, or database servers.
- **Servers:** register servers with their SSH keys, and run Ansible playbooks against them, by hand or on a schedule. Built-in playbooks install mylab's agent, form a Docker Swarm or a k3s cluster, and set up a PostgreSQL server.
- **Deployments:** Compose stacks on Swarm, and resources, files of Kubernetes objects, on Kubernetes. Every change is a revision you can roll back to, and a git repository can drive them (GitOps).
- **Live view:** the servers' CPU, memory, disk space and network traffic, each cluster's nodes and services, logs, terminals in running containers, and commands on servers, from the browser or the command line.
- **CI jobs:** a bare-metal project shows the workflow runs and jobs of GitHub's and Forgejo's runners, as the forges' webhooks tell of them.
- **Attention and alerts:** each project's inventory lists what's wrong, such as a server gone, a failed deployment or a full disk. Alerts reach each person the way they chose.
- **Notes and docs:** notes tie knowledge to what it's about, with dates that raise alerts in time. Your company's docs, from git, are searchable in mylab.

## How it works

mylab is three programs:

- **`mylab-master`**, the server. It holds all state in SQLite, serves the API, the web UI and the docs, and runs Ansible. It never talks to Docker.
- **`mylab-worker`**, the agent on each managed server, or inside a Kubernetes cluster. It connects out to the master, reports the host's health, and runs the master's typed commands against the local Docker Engine or the cluster's API.
- **`labctl`**, the command line, for Linux, macOS and Windows. It signs in with a device login, approved in the browser.

The master runs as one container, behind Caddy, which gets its TLS certificate. Secrets are encrypted with keys that are wrapped by your key-encryption key (KEK), so a backup is useless without the KEK.

## Use it with labctl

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

## Development

### The dev lab

The dev lab is for working on mylab. It runs everything on your machine, in containers: the master, Debian "VMs" with Docker Engine that stand in for your servers, a mail catcher, a registry and a forge. It needs Docker with Compose, GNU Make, curl, OpenSSL and `ssh-keygen`:

```sh
git clone https://github.com/analitika-tech/mylab.git && cd mylab
make lab-up
make lab-seed-data
```

Then sign in at <http://localhost:8080> as `admin@lab.test`, with the password `correct horse battery staple`, and open a project. `make lab-seed-data` gives the lab users, projects, servers, workers and a Swarm, and with `K8S=1` a Kubernetes cluster too, with k3s. Emails go to Mailpit, on <http://localhost:8025>. `make lab-stop` stops the lab and keeps its state, and `make lab-down` deletes it. [`dev/README.md`](dev/README.md) has the rest.

### Build it from source

You need Go, which fetches the toolchain that `go.mod` pins, and GNU Make. `make build` builds `bin/mylab-master`, `bin/mylab-worker` and `bin/labctl`, `make image` the platform image, `mylab-platform:dev`, and `make check` runs the checks of what your branch changes:

```sh
make build
make image
make check
```

`make` lists every target.

## Why we built it

After five years in the industry, building and releasing software for startups and enterprises, I kept watching the same problems repeat themselves, and Analitika needed a way to deploy clusters to host and manage its own software. None of the existing PaaS (Platform as a Service) products covered our needs.

So we build the infrastructure and the tools around things that are already proven, Docker Swarm and Kubernetes, instead of replacing them. Your applications' traffic is yours to route: mylab doesn't sit in front of it.

This has been a passion of mine, and I've done it by hand for a long time. Now it's time to automate it, and to share the idea and the experience with others. More and more companies will want to deploy their software on their own premises, and they'll need a PaaS to manage it all. Why not drive that movement?

## Status

mylab is young and moving fast. Its [releases](https://github.com/analitika-tech/mylab/releases) have passed the whole end-to-end suite. Each publishes the platform's image, which runs the master, and the worker's, which runs in a connected Kubernetes cluster, to GitHub's container registry, as [`ghcr.io/analitika-tech/mylab/platform`](https://github.com/analitika-tech/mylab/pkgs/container/mylab%2Fplatform) and [`ghcr.io/analitika-tech/mylab/worker`](https://github.com/analitika-tech/mylab/pkgs/container/mylab%2Fworker), which anyone can pull without a login. What `main` builds between releases are development builds, which no release has vouched for.

We're working toward 1.0, which will promise compatibility within 1.x for the API, the worker protocol and `labctl`. We use it for our own infrastructure: Swarm and Kubernetes clusters, a database server, and the runners that build mylab itself.

## Documentation

- **The served docs,** which every master serves at `/docs`, and `labctl docs` in the terminal, are in [`docs/site/`](docs/site/index.md).
- **The design** and the rules the code follows: [`docs/DESIGN.md`](docs/DESIGN.md). The web UI's design system: [`docs/GUIDE.md`](docs/GUIDE.md).
- **The API:** [`api/openapi.json`](api/openapi.json), and `/api/v1/docs` on a master in development.
- **Skills for AI agents,** which explain mylab, install and upgrade the master, and connect your infrastructure's repository to it: the [mylab skillset](https://github.com/analitika-tech/mylab-skillset).

## Contributing

See [`CONTRIBUTING.md`](CONTRIBUTING.md). Report a bug or ask for a feature in the [issues](https://github.com/analitika-tech/mylab/issues), and send a change as a [pull request](https://github.com/analitika-tech/mylab/pulls), with every commit signed off. Everyone who takes part follows the [code of conduct](CODE_OF_CONDUCT.md). Report a vulnerability privately, as [`SECURITY.md`](SECURITY.md) says, never in an issue.

## Licence

mylab is free software, under the [GNU Affero General Public License, version 3](LICENSE). Copyright © 2026 the mylab authors. [`NOTICE`](NOTICE) lists the Go modules that its binaries link, with their licences, and [`packaging/THIRD-PARTY.md`](packaging/THIRD-PARTY.md) what its images carry beside them. [Licences](docs/site/reference/licences.md), in the served docs, says what the licence lets you do, and asks of you.
