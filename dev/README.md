# Dev lab

The dev lab runs mylab and the servers it manages on your machine, in containers:

- **master**: `mylab-master serve`, rebuilt and restarted by [air](https://github.com/air-verse/air) whenever you save a Go file or a template. Its build also lands the worker, which the VMs reinstall and restart, and `labctl`, which the client runs ([Hot reload](#hot-reload)).
- **client**: where `labctl` runs, each seeded user with a context of their own ([Working in the live lab](#working-in-the-live-lab)).
- **mailpit**: catches every email the master sends.
- **registry**: a private Docker registry with a password.
- **forgejo**: a forge, Forgejo, which GitOps' syncs fetch from (GIT-01).
- **dex**: an OpenID Connect provider, for single sign-on (LATER-06).
- **vm-1** to **vm-4**: Debian "VMs" with systemd, sshd and Docker Engine. They stand in for the servers mylab manages.

It's for development only. Its secrets are generated on your machine, and the VMs accept root logins with a key from `dev/.secrets/`.

## Requirements

- Docker Engine 25 or later with Compose v2.24 or later, or Docker Desktop. A Linux host must use cgroup v2, the default on current distributions.
- GNU Make, curl, OpenSSL and OpenSSH's `ssh-keygen`. The walkthrough also uses jq and OpenSSH's `ssh-keyscan`.
- Internet access the first time: `make lab-up` pulls the images, installs Docker Engine into the VM image from Docker's apt repository, and downloads the Go modules.
- Free ports on 127.0.0.1: 8080, 8025, 5000, 5556, and 2221 to 2224.
- The lab's network is 10.213.0.0/24. If that collides with a network you use, see [Troubleshooting](#troubleshooting).

## Getting started

```sh
make lab-up          # build and start the lab
make lab-seed-data   # the end-to-end suite's users, projects, servers, workers and swarm
make lab-snapshot    # keep that state, for make lab-reset
```

`make lab-up` creates the secrets the first time, starts every service, waits until they're all healthy, and prints the master's readiness. The first run takes a few minutes, mostly to build the VM image and the master's first build. After that it takes under a minute. [Working in the live lab](#working-in-the-live-lab) says how to work in it from a worktree.

## Services

| Service | From your machine | Inside the lab | What it is |
| --- | --- | --- | --- |
| master | `http://localhost:8080` | `http://master:8080` | the API. In development, `/api/v1/docs` serves its reference |
| client | `docker compose -f dev/compose.yaml exec client labctl …` | `client`, whose `localhost:8080` is the master's | Debian with the `labctl` of the master's build, `jq` and `curl` (DEV-01) |
| mailpit | `http://localhost:8025` | SMTP on `mailpit:1025` | the web UI, and the API at `/api/v1/messages`, for the mail the master sends |
| registry | `127.0.0.1:5000` | `registry:5000` | a Docker registry over plain HTTP, with the user `lab` |
| forgejo | `http://localhost:3300` | `http://forgejo:3000`, SSH on `forgejo:2222` | Forgejo 17, the forge of GitOps (GIT-01), with SQLite; its webhooks may post to private addresses, such as the master's |
| dex | `https://dex.localhost:5556` | the same | Dex, the OpenID Connect provider of [single sign-on](#single-sign-on), whose users [`dex/config.yaml`](dex/config.yaml) has. Its certificate is self-signed: the master trusts it, and your browser asks once. It keeps nothing: a restart makes new signing keys |
| vm-1 to vm-4 | SSH on 127.0.0.1, ports 2221 to 2224 | `vm-1` to `vm-4`, port 22, at 10.213.0.11 to 10.213.0.14 | Debian 13 with systemd, sshd and Docker Engine 29 |
| vm-5, vm-6, with `make lab-bare` | SSH on 127.0.0.1, ports 2225 and 2226 | `vm-5` and `vm-6`, port 22, at 10.213.0.15 and 10.213.0.16 | the same, without a container runtime: no Docker Engine and no containerd (WRK-08) |
| vm-7, with `make lab-k8s K8S_HA=1` | SSH on 127.0.0.1, port 2227 | `vm-7`, port 22, at 10.213.0.17 | the same as vm-5, a third control-plane node (K8S-02) |

- Every port is published on 127.0.0.1 only, so the lab isn't reachable from your network. ssh, curl and browsers fall back from `localhost`'s IPv6 address to 127.0.0.1, but some tools don't, such as `ssh-keyscan`. Give those `127.0.0.1`.
- On macOS, AirPlay Receiver listens on port 5000 too, and it answers `localhost:5000`. Use `127.0.0.1:5000`, or move the registry with `LAB_REGISTRY_PORT=5001 make lab-up`. Inside the lab, it's always `registry:5000`.
- The master's alert rules hold for a tenth of their durations, and it evaluates them every 5 seconds, as the end-to-end suite's master does (`MYLAB_ALERTS_DURATION_SCALE`, `MYLAB_ALERTS_INTERVAL`): `service_down` fires after 18 seconds, and a user's alert emails wait 6.
- The master sends every email to Mailpit, without TLS, from `noreply@mylab.test`. Mailpit shows them at `http://localhost:8025`, and `curl -sS localhost:8025/api/v1/messages | jq` lists them. In development, the master also logs each email that it sends at debug level, so `make lab-logs` shows them too.
- Nothing mounts your machine's Docker socket. Each VM runs its own Docker Engine, which trusts `registry:5000` over plain HTTP.

## Make targets

| Target | What it does |
| --- | --- |
| `make lab-up` | creates the missing secrets, builds the images, starts the lab, and waits until every service is healthy |
| `make lab-use DIR=<path>` | points the lab at a worktree, and takes its lock; `make lab-use` points it back at the shared tree, and frees the lock once its reset has ended ([below](#working-in-the-live-lab)) |
| `make lab-status` | which directory the lab follows, who holds its lock, its snapshot, and its services |
| `make lab-seed-data` | seeds what the end-to-end suite's setup areas leave: its users, projects, servers, workers and swarm; `K8S=1` adds `e2e-k8s` |
| `make lab-snapshot` | keeps the lab's state, which `lab-reset` restores |
| `make lab-reset` | restores the snapshot, in under 2 minutes; `make lab-restore` is the same |
| `make lab-test AREAS='(41)'` | runs those end-to-end areas against the lab, from the snapshot |
| `make lab-stop` | stops the lab, and keeps its state and its snapshot for the next `lab-up` |
| `make lab-down` | deletes the lab's containers and volumes, and the snapshot. The secrets stay |
| `make lab-logs` | follows the logs of every service |
| `make lab-ssh N=2` | opens a root shell on vm-2. `N` is 1 by default, and 5 to 7 are `lab-bare`'s and `lab-k8s`'s |
| `make lab-bare` | builds and starts vm-5 and vm-6, the VMs without a container runtime, of `dev/vm.Dockerfile`'s target `bare`, with the compose profile `bare`. `lab-stop` and `lab-down` stop and delete them too |
| `make lab-k8s` | forms the Kubernetes project `kube` on vm-5, its control plane, and vm-6, an agent, through the lab's master, which must be up: `K8S_HA=1` adds vm-7, and makes vm-5 to vm-7 the control plane ([below](#a-kubernetes-project)) |
| `make lab-ext-k8s` | starts `ext-k8s`, a customer's existing Kubernetes cluster, of k3s's own image, with the compose profile `ext-k8s`, and loads the worker's image into it, for a connected project ([below](#a-connected-kubernetes-cluster)). `lab-stop` and `lab-down` stop and delete it too |
| `make lab-seed` | pushes `traefik/whoami` and `busybox` into the registry, as `registry:5000/whoami` and `registry:5000/busybox`, each tagged with its version and with `latest` |
| `make lab-secrets` | creates the missing secrets. `lab-up` runs it |

For everything else, use compose: `docker compose -f dev/compose.yaml ps`, `logs -f master`, `exec vm-2 bash`, and so on.

A Swarm of the VMs comes from the API: once the VMs are a project's servers, the built-in playbook `worker-install` installs their workers, and `swarm-cluster` then forms the swarm and gives the workers Docker (below).

To pull from the registry on a VM:

```sh
make lab-ssh N=2
docker login registry:5000 -u lab   # the password is in dev/.secrets/registry-password
docker pull registry:5000/whoami
```

From your machine: `curl -u "lab:$(cat dev/.secrets/registry-password)" http://127.0.0.1:5000/v2/_catalog`.

## What's kept

- **`make lab-stop`** stops the containers without deleting them, so the next `lab-up` resumes the lab as it was. That includes the master's database, the registry's images, the Swarm, and each VM's SSH host keys, machine ID and whatever was installed on it.
- **`make lab-up`** rebuilds the images every time, but an image that didn't change keeps its ID, and its containers stay. When an image does change, its containers are recreated:
  - after a change to `dev/master.Dockerfile`, nothing is lost: the database and the Go caches are volumes;
  - after a change to `dev/vm.Dockerfile` or `dev/vm/`, the VMs get new SSH host keys and machine IDs. They lose everything outside Docker's data (`/var/lib/docker` and `/var/lib/containerd`, which are volumes), such as an installed worker, but they stay in the Swarm. A master that knows them as servers sees different host keys, so run `make lab-down` and start over. DEV-01 changed the VM image, so a lab from before it starts over once.
- **`make lab-reset`** restores the snapshot that `make lab-snapshot` took ([below](#working-in-the-live-lab)).
- **`make lab-down`** deletes the containers and every volume, and the snapshot: the database, the registry's images, the VMs' Docker data and the Go caches. The secrets in `dev/.secrets/` stay.
- **`docker compose down`** without `-v` has the same effect as changing the VM image. Use `make lab-stop` or `make lab-down` instead.

## Secrets

`make lab-secrets` creates them in `dev/.secrets/`, which git ignores, with mode 0600:

| File | What it is | Used by |
| --- | --- | --- |
| `kek` | the master's key-encryption key | the master, as `MYLAB_KEK_FILE` |
| `setup-token` | the token that creates the first admin | the master, as `MYLAB_SETUP_TOKEN_FILE` |
| `lab_ed25519`, `lab_ed25519.pub` | the SSH key the VMs accept for root | `make lab-ssh`, and you, when you add the VMs to mylab as servers |
| `registry-password` | the registry password of the user `lab` | `make lab-seed` and `docker login` |
| `htpasswd` | the password's bcrypt hash | the registry |
| `dex-password` | the password of each of Dex's users | you, and `make lab-test`, to sign in at Dex |
| `dex-client-secret` | mylab's client secret at Dex | you, and `make lab-test`, when you add Dex as a provider |
| `dex.key`, `dex.crt` | Dex's self-signed certificate, of 398 days, made anew in its last week | Dex, and the master, which trusts it |
| `dex.yaml` | Dex's configuration, made from `dev/dex/config.yaml` with the two secrets | Dex |

To replace a secret, delete its file and run `make lab-secrets`. A new registry password comes with a new `htpasswd`, a new `lab_ed25519` with a new `lab_ed25519.pub`, and a new Dex password or client secret with a new `dex.yaml`; delete `dex.crt` to replace its key too. Running containers don't see the new file, so restart the services that use it, for example `docker compose -f dev/compose.yaml restart registry`. A restarted VM installs the new key, and keeps its identity. A new `kek` can't decrypt what the old one encrypted, so after replacing it, run `make lab-down`.

## Hot reload

The master's container mounts the directory that the lab follows read-only at `/src`: the shared tree, or the worktree of `make lab-use`. When a `.go`, `.templ`, `.sql`, `.yaml`, `.yml`, `.css`, `.js`, `.woff2`, `.svg`, `.txt`, `.md` or `.py` file changes, or `go.mod` or `go.sum`, air ([`air.toml`](air.toml)) runs [`scripts/lab-build.sh`](scripts/lab-build.sh), within seconds:

- **The web UI's templates:** a `.templ` newer than its generated `_templ.go` is compiled by templ, at the version that `go.mod` requires, into `/tmp/air/templ`, and the build reads it through an overlay, so `/src` stays read-only. Run `make generate` before committing.
- **The worker:** built for the lab's platform into the volume `worker-dist`, which the master serves the worker binaries from and the VMs mount at `/opt/mylab-dev/worker`. On each VM, the systemd path unit `mylab-dev-worker.path` sees the new build, installs it over the one that `worker-install` installed, and restarts `mylab-worker`, which keeps its registration and its swarm. Before `worker-install`, there's nothing to replace.
- **labctl:** built into the volume `cli-dist`, which the master serves `labctl` from and the client runs it from.
- **The master:** built into `/tmp/air`. Then air stops `serve` with SIGINT and starts the new binary.

Each binary lands only when it changed. None is stamped: they all report `0.0.0-dev`, which a master in development mode accepts from its workers. Test files don't trigger a build, and neither do the `api`, `build`, `deploy`, `dev`, `packaging` and `test` directories, nor `docs/` outside the served docs. If a build fails, the previous binaries keep running, and `make lab-logs` shows the errors. These builds aren't heavy jobs: they compile what changed.

The master's data directory, `/var/lib/mylab`, is the volume `master-data`, what `mylab-master ansible` installs for playbook runs, in `/var/lib/mylab-ansible`, is the volume `ansible`, and the Go caches are the volume `go-cache`.

## Working in the live lab

One lab that agents and people test in while they work (DEV-01): it follows the code being worked on, reloads every part of it on save, starts from known seeded data, and is driven by `labctl` in its client. **The full suites never run on a laptop:** the whole unit suite, the authorization matrix and the whole end-to-end suite run on the runners, for a pull request, nightly and at a release ([`CONTRIBUTING.md`](../CONTRIBUTING.md#running-the-checks)). Locally, the work goes:

```sh
make lab-up                                   # once
make lab-seed-data && make lab-snapshot       # once, and after make lab-down
make lab-use DIR=$PWD                         # from your worktree: the lab follows it
# … change the code: the master, the web UI, the workers and labctl reload …
docker compose -f dev/compose.yaml exec client labctl --context maintainer server list --project e2e
make test-changed                             # the unit tests of the packages you changed
make lab-test AREAS='(41|42)'                 # the end-to-end areas of interest, from the snapshot
make lab-use                                  # done: back to the shared tree, and the lock is free
```

**Every worktree drives the one lab,** the shared tree's: `dev/compose.yaml` and `dev/.secrets/` of the tree that git's common directory names, whichever worktree you run `make` in. `LAB_HOME=.` drives it with this tree's compose file and scripts, to work on the lab itself: a link `dev/.secrets` to the shared tree's keeps its secrets, its snapshot and its lock, which git ignores too. It's still the same lab, the compose project `mylab-lab`, whose containers the others use: take its lock first.

**A lab that another checkout runs:** git's setting `mylab.labhome` names the tree whose lab the Makefile drives, in place of the shared tree, for every worktree of the checkout whose git config holds it. A maintainer's laptop may run its lab from an older checkout, which a newer checkout drives this way. Once, in that checkout, whose worktrees share its config:

```sh
git config mylab.labhome <the lab's tree>
ln -s <the lab's tree>/dev/.secrets dev/.secrets
```

Then `make lab-status`, `make lab-use DIR=$PWD`, `make lab-test` and the rest, from any of its worktrees, drive the other tree's lab, with its compose file and scripts, and `make lab-test` runs this tree's tests. The link, which git ignores, gives the same secrets, snapshot and locks, and `dev/scripts/heavy.sh`, which finds its lock through git's common directory, the same heavy lock. Without the setting, the checkout's `make lab-*` would run its own `dev/compose.yaml`, of the same compose project, `mylab-lab`, from other paths, and recreate the other tree's containers, VMs included. To make the checkout the lab's home instead, a step for the lab's owner: stop the lab (`make lab-stop`), move `dev/.secrets/` and `dev/.env` into the checkout, unset the setting (`git config --unset mylab.labhome`), and start the lab from there (`make lab-up`).

- **`make lab-use DIR=<path>`** writes `LAB_SRC=<path>` into `dev/.env`, which compose reads, and recreates the master on it in seconds; `make lab-use` points it back at the shared tree. When it changes directory, it restores the snapshot first, so a branch's migrations never stay in the database (`NO_RESET=1` keeps the state). `make lab-status` says which directory the lab follows.
- **The `lab` lock:** one agent uses the lab at a time. `make lab-use DIR=<worktree>` takes `dev/.secrets/locks/lab` for that worktree, and keeps it; `make lab-use`, from that worktree, keeps it until its reset has ended, so that no other worktree takes the lab in the middle of it, then frees it. Every other command but `lab-status` holds it while it runs, and frees it at its end if it was free: `lab-seed-data`, `lab-snapshot`, `lab-reset`, `lab-test` and `lab-down`. It's a directory, which `mkdir` takes atomically, so two commands that race for it never both get it (DEV-03). While another worktree holds it, they all refuse, naming it; `FORCE=1` overrides that.

**The seeded data,** from `make lab-seed-data`, is what the end-to-end suite's setup areas, 1 to 14, leave, under the suite's names, so that a feature area runs alone ([`test/e2e/labseed_test.go`](../test/e2e/labseed_test.go)). It's idempotent: running it again changes nothing that's as it should be.

| What | Seeded |
| --- | --- |
| users | `admin@lab.test`, whose password is `correct horse battery staple`, and `maintainer`, `operator`, `viewer`, `auditor`, `maintainer-b`, `throwaway` and `outsider`, each `@lab.test`, invited, signed in with a link from Mailpit, and with a session for the suite's API calls. Each user's default project is their project, and the admin's `e2e` |
| projects | `e2e`, whose maintainer, operator and viewer the users of those names are, and whose `auditor` holds the custom role `e2e-reader`; `e2e-b`, `maintainer-b`'s. The operator is a project creator, and owns `e2e-operator`, which they created. `throwaway` and `outsider` belong to no project |
| `e2e`'s cluster | the lab's SSH key, `dev/.secrets/lab_ed25519`, as the key `e2e`; vm-1 to vm-3, vm-1 the manager, with pinned host keys; their workers, vm-3's revoked once and installed again, as area 14 does; the swarm; and the registry `lab`, with `whoami` and `busybox` pushed into it. No stack: area 14 leaves none (DEV-03) |
| `e2e-b`'s server | the same key, as the key `e2e-b`, and vm-4, in no cluster, without a worker, with its pinned host key |
| with `K8S=1` | `e2e-k8s`, as area 25 leaves it: k3s on vm-5, its control plane, and vm-6, which start only then, and the namespace `shop`. The lab's own `make lab-k8s` uses the same VMs, for `kube`: use one or the other |

**The client's contexts:** the client's `HOME`, `/home/lab`, has a context for each user, named after them, and `maintainer-token`, a personal access token of the maintainer's, of the preset `provisioning`, limited to `e2e`; the admin's is the current one. Each user also has a `HOME` of their own, `/home/<user>`, which `make lab-test` uses. Never your machine's `labctl` config. The client's `localhost:8080` is the master's, its public URL, so `labctl` needs no `--allow-insecure`, and `MYLAB_URL` is set:

```sh
lab() { docker compose -f dev/compose.yaml exec client labctl "$@"; }
lab context list
lab --context viewer stack list --project e2e
docker compose -f dev/compose.yaml exec -e MYLAB_TOKEN="$TOKEN" client labctl server list --project e2e
```

**The snapshot and the reset:**

- `make lab-snapshot` stops the lab, copies its volumes into volumes of their own, `mylab-lab-snapshot_<volume>`, with every attribute, keeps each VM's `/etc`, `/usr/local` and `/var/lib/mylab-worker`, which hold its workers, k3s and their configuration, and the seed's `state.json`, then starts the lab again. The Go caches, the Ansible installs and the builds aren't kept. One snapshot is kept, in `dev/.secrets/lab-snapshot/` and those volumes.
- `make lab-reset`, or `make lab-restore`, stops the lab, restores all of it, empties Mailpit, starts it on the directory that it follows, and waits until the workers are connected and each project's cluster answers. The database, the swarm, the workers and k3s are the snapshot's again, and so are the sessions and the tokens of the contexts.
- Each VM forgets its pods' IP reservations when it boots, which `make lab-reset` installs into it, as [`dev/vm/mylab-lab-cni.conf`](vm/mylab-lab-cni.conf) in `/etc/tmpfiles.d/` (DEV-03): k3s's restored containerd doesn't know the pods that ran after the snapshot, so nothing would release their addresses otherwise, and vm-5 would run out of them after some resets.
- `make lab-down` deletes the snapshot with the lab.
- Take the snapshot right after the seed, of a lab that no test changed: `make lab-reset`, or `make lab-down lab-up`, first if one did, or the snapshot keeps what the test left.

**The tests of interest:** `make lab-test AREAS='(41|42)'` runs those areas of `test/e2e/` against the lab, from the snapshot, which it restores first unless `NO_RESET=1`. Alternatives need parentheses, as with `E2E_RUN`. The suite's harness takes the lab's compose file, its URL, `http://localhost:8080`, Mailpit on 8025, the VMs' addresses, and the users' sessions from the seed's `state.json`, in `dev/.secrets/lab-test/`, where the recording goes too, in `out/`. An area that needs state that neither the seed nor the area itself sets up isn't for the lab: the setup areas, 1 to 14, and those of the production deployment, 20 to 24, run on the runners only. Area 22, which looks for every secret in the master's log, is among them: it reads the log that area 21 keeps, and the lab's master, in development, logs each email's text, sign-in links included. Areas 18, 26 and 51 need `e2e-k8s`: seed with `K8S=1`. An area that reads what other feature areas leave runs with them, in the scenario's order, whatever the order of `AREAS`: area 18, the permissions, after 26's `ticker` and 15's stacks, `make lab-test AREAS='(15|18|26)'`, and area 51, the alerts of a Kubernetes project, after 26, which gives `e2e-k8s` the lab registry's credentials, `AREAS='(26|51)'`. `make e2e-affected` prints the areas that your branch affects, which a pull request runs ([`CONTRIBUTING.md`](../CONTRIBUTING.md#what-a-pull-request-runs-of-the-suite)).

**One heavy job at a time:** `make check`, the tests, lint, the image builds and the end-to-end suite wait for the machine's heavy lock, `dev/.secrets/locks/heavy` ([`CONTRIBUTING.md`](../CONTRIBUTING.md#running-the-checks)). The lab's own reload builds aren't heavy jobs.

**How many environments:** at most two at once, such as the lab and one end-to-end environment, or two labs. The k3s VMs start only when asked: `K8S=1 make lab-seed-data`, `make lab-k8s` or `make lab-bare`. Measured on 2026-12-21, on an Apple M4 Pro with Docker Desktop's 7 CPUs and 12 GB:

| What | Measured |
| --- | --- |
| the seeded lab at rest: 8 containers, without the k3s VMs | about 8% of one core and 0.8 GB (`docker stats`) |
| a save that the lab reloads | the VMs run a changed worker 4 s after the save, `labctl` shows a changed API message after 5 s, and a page a changed template after 12 s, the first time with templ's install; the load average stays where it was |
| `make lab-up`, the images built before / `make lab-seed-data` / `make lab-snapshot` | 67 s / 71 s / 5 to 10 s |
| `make lab-reset` | 10 to 20 s; 46 s with `e2e-k8s`, until k3s answers |
| `make lab-test AREAS='(41)'` | 87 s, the reset included |

## Playbook runs

The master runs as root in its container, so that it can read the repository and the secrets whoever owns them on your machine. It doesn't have the capabilities that switch uids (`CHOWN`, `KILL`, `SETGID` and `SETUID`), so playbook runs take the development fallback of [DESIGN §6.7](../docs/DESIGN.md#67-playbook-execution-isolation): they run as the master's own uid, and the master logs a warning on every run. At startup, it logs that warning, then `playbook runner ready` with `isolated=false`.

Everything else is as in production. The master's image installs Ansible as the master image does, into a venv at `/opt/ansible`, from the pinned files in `build/ansible/`, and `make lab-up` rebuilds it when they change. Each run gets a workspace in `/var/lib/mylab-runs`, which the master creates, with an inventory of the project's servers and a `known_hosts` file of their pinned host keys, and SSH refuses any other key: a run fails with `Host key verification failed` for a VM whose host key changed since it was added. The lab doesn't test the runner's isolation; `make test-isolation` does, in the master image ([`CONTRIBUTING.md`](../CONTRIBUTING.md#running-the-checks)).

## Walkthrough

A tour of the API in the lab. Each change that adds to the API adds its steps here.

```sh
curl -sS localhost:8080/healthz   # {"status":"ok"}: the process is up
curl -sS localhost:8080/readyz    # the database and the KEK are ready
curl -sS localhost:8080/version   # the version, and the worker protocol versions
```

Claim the master: create the first admin with the lab's setup token, `dev/.secrets/setup-token`. Until then, setup is open, and `make lab-logs` shows the master's WARN line about it.

```sh
curl -sS localhost:8080/api/v1/setup   # {"open":true}
curl -sS localhost:8080/api/v1/setup/admin -H 'Content-Type: application/json' -d '{
  "setup_token": "'"$(cat dev/.secrets/setup-token)"'",
  "email": "admin@lab.test",
  "display_name": "Lab Admin",
  "password": "correct horse battery staple"
}'                                     # 201 and the admin, who signs in afterwards
curl -sS localhost:8080/api/v1/setup   # {"open":false}: posting again gets a 409 setup_closed
```

A wrong token gets a 401 `invalid_setup_token`, and each address gets 5 attempts a minute. Setup opens again only when no active user holds `admin`, which the API never allows. If you leave the lab without one, by editing its database, restart the master with `docker compose -f dev/compose.yaml restart master`, and setup opens again with the same token. Or start over with `make lab-down`. `make lab-seed-data` sets up this admin, with this password, too.

Sign in as the admin. The answer is the only place the session token appears, so keep it in a variable:

```sh
TOKEN=$(curl -sS localhost:8080/api/v1/auth/password -H 'Content-Type: application/json' \
  -d '{"email": "admin@lab.test", "password": "correct horse battery staple"}' | jq -r .token)
curl -sS localhost:8080/api/v1/me -H "Authorization: Bearer $TOKEN"            # the admin
curl -sS localhost:8080/api/v1/me/sessions -H "Authorization: Bearer $TOKEN"   # this session, "current": true
curl -sS localhost:8080/api/v1/me -X PATCH -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' -d '{"display_name": "Ada Lovelace"}'   # the admin, renamed
curl -sS localhost:8080/api/v1/auth/sign-out -X POST -H "Authorization: Bearer $TOKEN"   # 204, no body
curl -sS localhost:8080/api/v1/me -H "Authorization: Bearer $TOKEN"            # 401 unauthenticated
```

A wrong password gets the same 401 `invalid_credentials` as an unknown address. Five wrong passwords within 15 minutes lock the account for 15 minutes, during which the right password fails too, and each address gets 20 attempts a minute. A session ends after 7 days without a request, and 30 days after the sign-in in any case: to try shorter ones, set `MYLAB_SESSION_IDLE_TIMEOUT` and `MYLAB_SESSION_MAX_AGE` in the master's `environment` in `compose.yaml`.

Sign in with a link instead, as invited users will. The request answers the same 202 `{}` for any address, and the token comes by email, so read it from Mailpit's API:

```sh
curl -sS localhost:8080/api/v1/auth/sign-in-links -H 'Content-Type: application/json' \
  -d '{"email": "admin@lab.test"}'   # 202 {}, whether or not the address is a user's
LINK=$(curl -sS localhost:8025/api/v1/message/latest | jq -r .Text | grep -m1 -o 'mll_[a-z2-7]*')
TOKEN=$(curl -sS localhost:8080/api/v1/auth/sign-in-links/redeem -H 'Content-Type: application/json' \
  -d '{"token": "'"$LINK"'"}' | jq -r .token)
curl -sS localhost:8080/api/v1/me/sessions -H "Authorization: Bearer $TOKEN"   # this session, "method": "sign_in_link"
```

The email links to `http://localhost:8080/sign-in#token=…`, the frontend's page, which doesn't exist yet. A link works once, for 15 minutes, and a newer one replaces it: redeeming it again gets a 401 `invalid_or_expired_link`. Each address gets 3 links per 15 minutes, and the requests over that answer 202 and send nothing. Each IP address gets 10 requests and 20 redemptions a minute.

Or sign in a client without a browser, as `labctl login` does, with a device login. The client starts it, and keeps the device code to itself:

```sh
LOGIN=$(curl -sS localhost:8080/api/v1/auth/device-logins -H 'Content-Type: application/json' \
  -d '{"client_name": "curl on my laptop"}')
jq 'del(.device_code)' <<<"$LOGIN"      # the user code, where to enter it, and how often to poll
DEVICE_CODE=$(jq -r .device_code <<<"$LOGIN") USER_CODE=$(jq -r .user_code <<<"$LOGIN")
redeem() {
  curl -sS localhost:8080/api/v1/auth/device-logins/redeem -H 'Content-Type: application/json' \
    -d '{"device_code": "'"$DEVICE_CODE"'"}'
}
redeem                                  # 409 device_login_pending: poll every 5 seconds
```

A user who's signed in, here with `$TOKEN` from above, looks at the login and approves it. Case and hyphens don't matter in the code:

```sh
curl -sS localhost:8080/api/v1/auth/device-logins/preview -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' -d '{"user_code": "'"$USER_CODE"'"}'   # the client's name, address and user agent
curl -sS localhost:8080/api/v1/auth/device-logins/approve -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' -d '{"user_code": "'"$USER_CODE"'"}'   # 204, no body
```

Or do it in the browser, as `labctl login` has you do: open the login's `verification_url_complete`, sign in if you have to, and choose Approve or Deny.

```sh
open "$(jq -r .verification_url_complete <<<"$LOGIN")"   # xdg-open on Linux
```

The client's next poll gets its session, once, and signs it out when it's done:

```sh
DEVICE_TOKEN=$(redeem | jq -r .token)
redeem                                  # 401 invalid_or_expired_device_login: a login works once
curl -sS localhost:8080/api/v1/me/sessions -H "Authorization: Bearer $DEVICE_TOKEN"   # "method": "device", with the client's name
curl -sS localhost:8080/api/v1/auth/sign-out -X POST -H "Authorization: Bearer $DEVICE_TOKEN"   # 204, no body
```

With `…/deny` instead of `…/approve`, the poll gets a 403 `device_login_denied`. Both codes work for 15 minutes. Each IP address starts 10 logins and redeems 60 times a minute, and each user previews, approves and denies 20 times a minute, together.

Change the admin's password with a session from any of the sign-ins. The session goes on, and the admin's other sessions end, as do the device logins that the admin approved and no client has redeemed:

```sh
curl -sS localhost:8080/api/v1/me/password -X PUT -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"current_password": "correct horse battery staple", "new_password": "a new and better passphrase"}'   # 204, no body
```

A wrong current password gets a 401 `invalid_credentials`, and counts towards the lockout as a failed sign-in does. Invited users have no password, and get a 409 `no_password`.

### Single sign-on

Dex, the lab's OpenID Connect provider, has the seeded `maintainer@lab.test` and `viewer@lab.test`, and `nobody@lab.test`, whom mylab doesn't know, all with the password in `dev/.secrets/dex-password`. After `make lab-seed-data`, add Dex as the admin:

```sh
docker compose -f dev/compose.yaml exec -T client labctl oidc-provider create dex \
  --issuer https://dex.localhost:5556 --client-id mylab --client-secret-file - < dev/.secrets/dex-client-secret
```

Saving it makes the master read Dex's discovery document, so a typo in the issuer is a 422 `oidc_discovery_failed`. Then, in a private window:

1. Open `http://localhost:8080/sign-in`, and choose **Continue with dex**.
2. Your browser warns about Dex's self-signed certificate: accept it. `dex.localhost` is your own machine.
3. Sign in at Dex as `maintainer@lab.test`. mylab links the account to the seeded maintainer, and signs you in: the account page's sessions say **Single sign-on, dex**.
4. Sign out, and sign in as `nobody@lab.test`, in another private window: a 403 `sso_user_not_found`, and no user is created.

What came of it, as the admin:

```sh
lab() { docker compose -f dev/compose.yaml exec client labctl "$@"; }
lab user oidc-link list maintainer@lab.test
lab audit list --platform --action auth.sign_in_failed --limit 5
lab oidc-provider update dex --enforced-domains lab.test   # a sign-in link's request now emails a notice to use dex
lab oidc-provider delete dex
```

`make lab-test AREAS='(47)'` runs all of it, and more, without a browser.

There's no reset by email. If the admin's password is lost, or the account is locked, reset it on the master's host:

```sh
docker compose -f dev/compose.yaml exec master mylab-master admin reset-password --email admin@lab.test --generate
```

It prints a new password once, on stdout, ends the lockout and revokes all of the admin's sessions. Without `--generate`, it asks for the new password twice, without echo, or reads it from stdin with `exec -T`.

Create a project. The reset ended the admin's sessions, so first sign in again as above, with the admin's current password. The project's creator holds `owner` in it:

```sh
PROJECT=$(curl -sS localhost:8080/api/v1/projects -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' -d '{"name": "Payments"}' | jq -r .id)       # 201, a swarm project
curl -sS localhost:8080/api/v1/projects -H "Authorization: Bearer $TOKEN"         # every project, for an admin
curl -sS localhost:8080/api/v1/projects/$PROJECT -X PATCH -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' -d '{"description": "The payments team."}'  # the project, described
curl -sS "localhost:8080/api/v1/projects/$PROJECT?confirm=Payments" -X DELETE \
  -H "Authorization: Bearer $TOKEN"                                               # 204, no body
```

Other users list only the projects in which they hold a role, and get a 404 `project_not_found` for any other, as for a project that doesn't exist. Two projects may share a name. The deletion's `confirm` must be the project's current name, or it gets a 422 `confirmation_mismatch`, and it deletes the project's data key, so what the key encrypted can't be read again. A project's cluster type, `swarm` or `kubernetes` (K8S-01), never changes: another is a 422 `cluster_type_unsupported`.

Read the permission catalog and your own permissions, and compose a project role from the catalog:

```sh
curl -sS localhost:8080/api/v1/permissions -H "Authorization: Bearer $TOKEN"      # the catalog
curl -sS localhost:8080/api/v1/me/permissions -H "Authorization: Bearer $TOKEN"   # "is_admin": true, and the platform's
ROLE=$(curl -sS localhost:8080/api/v1/roles -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' -d '{"name": "deployer", "scope": "project",
  "permissions": ["project.read", "stacks.read", "deployments.create"]}' | jq -r .id)   # 201, a custom role
curl -sS "localhost:8080/api/v1/roles?scope=project" -H "Authorization: Bearer $TOKEN"  # owner's computed permissions too
curl -sS localhost:8080/api/v1/roles/$ROLE -X DELETE -H "Authorization: Bearer $TOKEN"  # 204, no body
```

With `?project_id=`, `me/permissions` adds the caller's roles and permissions in that project. Every signed-in user reads the roles. Only `admin` holds `roles.manage`, and no other role can hold it (422 `permission_restricted`). A role holds permissions of its own scope only (422 `permission_scope_mismatch`), and a project role must hold `project.read` (422 `project_read_required`). `admin` and `owner` never change (409 `role_immutable`), and a role that anyone holds can't be deleted (409 `role_in_use`, with the counts of its bindings). A change to a role applies to its holders' next requests.

List a project's members, and change their roles. So far, the admin is the only user, and a project's last `owner` can't go:

```sh
PROJECT=$(curl -sS localhost:8080/api/v1/projects -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' -d '{"name": "Platform"}' | jq -r .id)
ME=$(curl -sS localhost:8080/api/v1/me -H "Authorization: Bearer $TOKEN" | jq -r .id)
VIEWER=$(curl -sS "localhost:8080/api/v1/roles?scope=project" -H "Authorization: Bearer $TOKEN" \
  | jq -r '.items[] | select(.name == "viewer") | .id')
curl -sS localhost:8080/api/v1/projects/$PROJECT/members -H "Authorization: Bearer $TOKEN"   # the admin, as owner
curl -sS localhost:8080/api/v1/projects/$PROJECT/members/$ME -X PUT -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' -d "{\"role_ids\": [\"$VIEWER\"]}"                     # 409 last_owner
curl -sS localhost:8080/api/v1/projects/$PROJECT/members/$ME -X DELETE \
  -H "Authorization: Bearer $TOKEN"                                                         # 409 last_owner
```

A `PUT` sets every role that the user holds in the project, and a `DELETE` revokes them all. Both take `members.manage`, and every permission of each role that the change grants or revokes: a `maintainer` gets a 403 `permission_denied`, and a custom role with `members.manage` that grants `operator` without holding `deployments.create` a 403 `escalation_denied`, which names the role. A disabled user can't be given roles (409 `user_not_active`). Each grant and revoke is recorded, and applies from the user's next request.

Invite someone else: here, as `operator` in the project, and with the `project-creator` platform role. The answer never shows the invite's token, which only the email does, so read it from Mailpit's API:

```sh
OPERATOR=$(curl -sS "localhost:8080/api/v1/roles?scope=project" -H "Authorization: Bearer $TOKEN" \
  | jq -r '.items[] | select(.name == "operator") | .id')
CREATOR=$(curl -sS "localhost:8080/api/v1/roles?scope=platform" -H "Authorization: Bearer $TOKEN" \
  | jq -r '.items[] | select(.name == "project-creator") | .id')
curl -sS localhost:8080/api/v1/invites -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"email": "grace@lab.test", "grants": [{"project_id": "'"$PROJECT"'", "role_id": "'"$OPERATOR"'"},
  {"role_id": "'"$CREATOR"'"}]}'                                                       # 201, the pending invite
curl -sS "localhost:8080/api/v1/invites?status=pending" -H "Authorization: Bearer $TOKEN"   # it, with its roles by name
INVITE=$(curl -sS localhost:8025/api/v1/message/latest | jq -r .Text | grep -m1 -o 'mli_[a-z2-7]*')
curl -sS localhost:8080/api/v1/invites/preview -H 'Content-Type: application/json' \
  -d '{"token": "'"$INVITE"'"}'                    # the address, the inviter, the roles and the expiry
GRACE=$(curl -sS localhost:8080/api/v1/invites/accept -H 'Content-Type: application/json' \
  -d '{"token": "'"$INVITE"'", "display_name": "Grace Hopper"}' | jq -r .token)   # 200 and a session, as a sign-in
curl -sS localhost:8080/api/v1/me -H "Authorization: Bearer $GRACE"               # "has_password": false
curl -sS localhost:8080/api/v1/me/permissions -H "Authorization: Bearer $GRACE"   # "platform": ["projects.create"]
curl -sS localhost:8080/api/v1/projects -H "Authorization: Bearer $GRACE"         # the project, as its operator
```

The email links to `http://localhost:8080/accept-invite#token=…`, the web UI's page, which shows the invite and accepts it, and the UI's Administration › Invites sends, resends and revokes invites (DESIGN §13). The token works once, for 7 days. `POST /api/v1/invites/{invite_id}/resend` emails a new one, which replaces it, up to 5 times a day, and `DELETE /api/v1/invites/{invite_id}` revokes the invite: a used, replaced, revoked or expired token gets a 401 `invalid_or_expired_invite`. Each IP address gets 20 previews and 20 acceptances a minute. The new user has no password, and signs in with links from now on.

Inviting takes `users.invite`, which only `admin` holds by default, and gives only the roles that the inviter could grant themselves: a project role takes `members.manage` in the project and every permission of the role, and only an admin invites another admin, with the `admin` role (403 `escalation_denied` otherwise). A user's address gets a 409 `user_exists`, and one with a pending invite a 409 `invite_pending`: resend that one instead. When the invite is accepted, the roles that the inviter can no longer give are left out, and listed in `dropped_grants`. A role that a pending invite gives can't be deleted (409 `role_in_use`, with `pending_invites`).

Administer the users: list them, read one, disable and enable them, set their platform roles, and remove them. Disabling a user ends their sessions at once:

```sh
GRACE_ID=$(curl -sS "localhost:8080/api/v1/users?q=grace@" -H "Authorization: Bearer $TOKEN" | jq -r '.items[0].id')
curl -sS localhost:8080/api/v1/users/$GRACE_ID -H "Authorization: Bearer $TOKEN"   # project-creator, and the project as operator
curl -sS localhost:8080/api/v1/users/$GRACE_ID -X PATCH -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' -d '{"status": "disabled"}'                  # "status": "disabled"
curl -sS localhost:8080/api/v1/me -H "Authorization: Bearer $GRACE"                # 401 unauthenticated
curl -sS localhost:8080/api/v1/users/$GRACE_ID -X PATCH -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' -d '{"status": "active"}'                    # active again, but still signed out
curl -sS localhost:8080/api/v1/users/$GRACE_ID/platform-roles -X PUT -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' -d '{"role_ids": []}'                         # "platform_roles": []
curl -sS localhost:8080/api/v1/users/$ME -X DELETE -H "Authorization: Bearer $TOKEN"   # 409 last_admin
curl -sS localhost:8080/api/v1/users/$GRACE_ID -X DELETE -H "Authorization: Bearer $TOKEN"   # 204, no body
curl -sS "localhost:8080/api/v1/users?status=removed" -H "Authorization: Bearer $TOKEN"     # Grace, removed
```

`?status=` keeps the users of one status, and `?q=` those whose address starts with it, ignoring case. Reading takes `users.read`, and changing `users.manage`, which only `admin` holds by default. A change also takes every platform permission that the user holds, so only an admin changes an admin (403 `escalation_denied`), and a role that it grants takes every permission of that role. The last active admin can't be disabled, removed or demoted (409 `last_admin`), and no one can disable or remove themselves (409 `cannot_modify_self`). The last owner of a project can't be removed (409 `last_owner`, which names the projects that you see). Disabling a user revokes their sessions and their sign-in links, which stay revoked once they're enabled again. Removing one also revokes their roles, and keeps them as `removed`, for what names them: their address is free for a new invite, and a removed user can't change any more (409 `user_removed`). `DELETE /api/v1/users/{user_id}/sessions` signs a user out everywhere without disabling them. The web UI's Administration › Users does each of these, on the user's page (DESIGN §13).

Read the audit log, which records the sign-ins, the changes and the denials above. The whole log takes `audit.read_all`, which only `admin` holds, and a project's events take `audit.read` in the project, which `owner` and `maintainer` hold:

```sh
curl -sS "localhost:8080/api/v1/audit-events?limit=5" -H "Authorization: Bearer $TOKEN"   # the 5 newest, and a next_cursor
curl -sS "localhost:8080/api/v1/audit-events?target_type=user&target_id=$GRACE_ID" \
  -H "Authorization: Bearer $TOKEN"                                 # what was done to Grace's account
curl -sS "localhost:8080/api/v1/audit-events?action=auth.signed_in" \
  -H "Authorization: Bearer $TOKEN"                                 # the sign-ins, with their method
curl -sS localhost:8080/api/v1/projects/$PROJECT/audit-events \
  -H "Authorization: Bearer $TOKEN"                                 # the project's, from its creation
```

Each filter that's given narrows the list, which is newest first: `actor_type` and `actor_id`; `action`, which matches the start of an action, such as `invite.`; `target_type` and `target_id`; `outcome`, which is `success`, `denied` or `failed`; `since` and `until`, RFC 3339 times, where `until` must be later than `since` (422 otherwise); and `project_id`, for the whole log. Pass the `next_cursor` of a page as `?cursor=` for the next one. In a project, a member without `audit.read`, such as a `viewer`, gets a 403 `permission_denied`, and anyone else a 404 `project_not_found`. An event's `details` never hold a secret, such as a token or a password. The web UI's Administration › Audit log reads the whole log, and a project's Audit log the project's, with these filters in a form (DESIGN §13).

Give the project the lab's SSH key, the one that the VMs accept for root, and generate another. `jq --rawfile` puts the private key file in the JSON body, line breaks and all:

```sh
LAB_KEY=$(jq -n --rawfile key dev/.secrets/lab_ed25519 '{name: "lab", private_key: $key}' \
  | curl -sS localhost:8080/api/v1/projects/$PROJECT/ssh-keys -H "Authorization: Bearer $TOKEN" \
    -H 'Content-Type: application/json' -d @- | jq -r .id)            # 201, and no private key in the answer
curl -sS localhost:8080/api/v1/projects/$PROJECT/ssh-keys -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' -d '{"name": "deploy", "generate": true}'   # 201, a new Ed25519 key
curl -sS localhost:8080/api/v1/projects/$PROJECT/ssh-keys -H "Authorization: Bearer $TOKEN"   # both, oldest first
curl -sS localhost:8080/api/v1/projects/$PROJECT/ssh-keys/$LAB_KEY -H "Authorization: Bearer $TOKEN" \
  | jq -r .fingerprint                  # the fingerprint that ssh-keygen -lf dev/.secrets/lab_ed25519.pub prints
```

A key's `public_key` is the line for a server's `~/.ssh/authorized_keys`, whose comment is `mylab:<id>`, whatever the imported file's comment was. No answer ever holds a private key, which the master stores encrypted, and only a key's `name` and `description` change (`PATCH`): for new material, create a new key. An imported key has no passphrase: an Ed25519 key, an ECDSA key on P-256, P-384 or P-521, or an RSA key of at least 2048 bits, as `ssh-keygen` writes it, with or without `-m PEM` or `-m PKCS8`, or as `openssl` does. One with a passphrase gets a 422 `ssh_key_passphrase_protected`: remove the passphrase from a copy with `ssh-keygen -p -N '' -f <copy>`. One of another type, such as DSA or a security key, gets a 422 `ssh_key_unsupported`, and anything else that isn't a private key, such as a `.pub` file, a 422 `ssh_key_invalid` that says what's wrong. Names are unique in a project (409 `ssh_key_name_taken`). Reading takes `ssh_keys.read`, which every project role holds, and creating, changing and deleting take `ssh_keys.create`, `ssh_keys.update` and `ssh_keys.delete`, which `owner` and `maintainer` hold.

Add the VMs to the project as servers, which the master signs in to as root with the lab key. The master reaches them on the lab's network, as `vm-1` to `vm-3`, on port 22, the default. A probe connects, signs in and runs `hostname && uname -m`, as creating a server does, and saves nothing. The host key that it shows is the one that `ssh-keyscan` sees from your machine:

```sh
curl -sS localhost:8080/api/v1/projects/$PROJECT/servers/probe -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' -d "{\"address\": \"vm-1\", \"ssh_user\": \"root\", \"ssh_key_id\": \"$LAB_KEY\"}" \
  | jq '{ok, hostname, arch, fingerprint: .host_key.fingerprint}'   # true, vm-1, aarch64 or x86_64, and a fingerprint
ssh-keyscan -t ed25519 -p 2221 127.0.0.1 2>/dev/null | ssh-keygen -lf -   # the same fingerprint
```

Create the servers, with `vm-1` as the cluster's manager, and the others as workers, the default. Without `expected_host_key_fingerprint`, the master pins the key that the server presents, trusted on first use. With it, as for `vm-2`, whose fingerprint `ssh-keygen` reads on the VM, a server that presents another key isn't saved:

```sh
VM_1=$(curl -sS localhost:8080/api/v1/projects/$PROJECT/servers \
  -d "{\"name\": \"vm-1\", \"address\": \"vm-1\", \"ssh_user\": \"root\", \"ssh_key_id\": \"$LAB_KEY\", \"cluster_role\": \"manager\"}" \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' | jq -r .id)   # 201, with its host key pinned
FP_2=$(docker compose -f dev/compose.yaml exec -T vm-2 ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub | cut -d' ' -f2)
curl -sS localhost:8080/api/v1/projects/$PROJECT/servers \
  -d "{\"name\": \"vm-3\", \"address\": \"vm-3\", \"ssh_user\": \"root\", \"ssh_key_id\": \"$LAB_KEY\", \"expected_host_key_fingerprint\": \"$FP_2\"}" \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json'   # 422 host_key_mismatch: vm-3 isn't vm-2
curl -sS localhost:8080/api/v1/projects/$PROJECT/servers \
  -d "{\"name\": \"vm-2\", \"address\": \"vm-2\", \"ssh_user\": \"root\", \"ssh_key_id\": \"$LAB_KEY\", \"expected_host_key_fingerprint\": \"$FP_2\"}" \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json'   # 201
curl -sS localhost:8080/api/v1/projects/$PROJECT/servers \
  -d "{\"name\": \"vm-3\", \"address\": \"vm-3\", \"ssh_user\": \"root\", \"ssh_key_id\": \"$LAB_KEY\"}" \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json'   # 201
curl -sS localhost:8080/api/v1/projects/$PROJECT/servers \
  -d "{\"name\": \"again\", \"address\": \"10.213.0.11\", \"ssh_user\": \"root\", \"ssh_key_id\": \"$LAB_KEY\"}" \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json'   # 409 host_already_registered: it's vm-1
curl -sS "localhost:8080/api/v1/projects/$PROJECT/servers?cluster_role=manager" -H "Authorization: Bearer $TOKEN"   # vm-1
```

A ping checks that the master still reaches a server, with its pinned host key. Reinstalling a VM gives it new host keys, which the master refuses until someone checks the new key's fingerprint on the VM and accepts it:

```sh
curl -sS -X POST localhost:8080/api/v1/projects/$PROJECT/servers/$VM_1/ping -H "Authorization: Bearer $TOKEN"   # "ok": true
docker compose -f dev/compose.yaml exec vm-1 sh -c 'rm /etc/ssh/ssh_host_* && ssh-keygen -A && systemctl restart ssh'
curl -sS -X POST localhost:8080/api/v1/projects/$PROJECT/servers/$VM_1/ping -H "Authorization: Bearer $TOKEN"   # "ok": false, host_key_changed
curl -sS localhost:8080/api/v1/projects/$PROJECT/servers/$VM_1 -H "Authorization: Bearer $TOKEN" \
  | jq .pending_host_key                                           # the new key, and when the ping saw it
curl -sS localhost:8080/api/v1/projects/$PROJECT/servers/$VM_1/host-key/accept -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' -d "{\"fingerprint\": \"$FP_2\"}"   # 422 fingerprint_mismatch
FP_1=$(docker compose -f dev/compose.yaml exec -T vm-1 ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub | cut -d' ' -f2)
curl -sS localhost:8080/api/v1/projects/$PROJECT/servers/$VM_1/host-key/accept -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' -d "{\"fingerprint\": \"$FP_1\"}"   # the new key pinned, and none pending
curl -sS -X POST localhost:8080/api/v1/projects/$PROJECT/servers/$VM_1/ping -H "Authorization: Bearer $TOKEN"   # "ok": true
curl -sS localhost:8080/api/v1/projects/$PROJECT/ssh-keys/$LAB_KEY -X DELETE \
  -H "Authorization: Bearer $TOKEN"                                # 409 ssh_key_in_use, which lists the 3 servers
```

A probe or a ping is a 200 whether it worked or not: `ok`, or an `error` whose `code` says what failed, `unreachable`, `timeout`, `auth_failed`, `host_key_changed` or `command_failed`. Creating a server whose probe fails is a 422 `server_probe_failed`, with the probe's error in `errors`. Once a key is pinned, every connection accepts only that key. One that sees another key fails with `host_key_changed`, and records the key as the server's `pending_host_key`, which the master doesn't trust until someone accepts it with its fingerprint (422 `fingerprint_mismatch` for another one). A host key is pinned for one server at most, in any project: the same host again, at whatever address, is a 409 `host_already_registered`. Names are DNS labels, unique in a project (409 `server_name_taken`), and an address is an IP address or a DNS name, without a scheme or a port. `PATCH` changes a server: a new address or port probes it and pins its host key again, and a new user or SSH key probes it with the pinned key. A key that servers use can't be deleted (409 `ssh_key_in_use`, which lists them): delete the servers, or give them another key, first. Reading and pinging take `servers.read`, which every project role holds, and creating, changing (accepting a host key too) and deleting take `servers.create`, `servers.update` and `servers.delete`, which `owner` and `maintainer` hold. Each user may probe 20 times a minute, and ping 30 times (429 `rate_limited`, with a `Retry-After`).

Give the project the lab registry's credentials, with which its deploys will pull images. The master reaches the registry on the lab's network, as `registry:5000`, over plain HTTP. A test signs in as Docker does, and saves nothing. The password file ends with a line break, which isn't part of the password, so `rtrimstr` drops it:

```sh
jq -n --rawfile pw dev/.secrets/registry-password \
    '{url: "http://registry:5000", username: "lab", password: ($pw | rtrimstr("\n"))}' \
  | curl -sS localhost:8080/api/v1/projects/$PROJECT/registries/test -H "Authorization: Bearer $TOKEN" \
    -H 'Content-Type: application/json' -d @-                     # "ok": true, "insecure": true
curl -sS localhost:8080/api/v1/projects/$PROJECT/registries/test -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"url": "http://registry:5000", "username": "lab", "password": "wrong"}'   # "ok": false, "code": "auth_failed"
REGISTRY=$(jq -n --rawfile pw dev/.secrets/registry-password \
    '{name: "lab", url: "http://registry:5000", username: "lab", password: ($pw | rtrimstr("\n"))}' \
  | curl -sS localhost:8080/api/v1/projects/$PROJECT/registries -H "Authorization: Bearer $TOKEN" \
    -H 'Content-Type: application/json' -d @- | jq -r .id)        # 201, and no password in the answer
curl -sS localhost:8080/api/v1/projects/$PROJECT/registries -H "Authorization: Bearer $TOKEN"   # "has_password": true
curl -sS -X POST localhost:8080/api/v1/projects/$PROJECT/registries/$REGISTRY/test \
  -H "Authorization: Bearer $TOKEN"                               # "ok": true, with the saved password
curl -sS localhost:8080/api/v1/projects/$PROJECT/registries/$REGISTRY -X PATCH -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' -d '{"url": "http://vm-1:5000"}'   # 422: a new host needs the password again
curl -sS localhost:8080/api/v1/projects/$PROJECT/registries/test -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"url": "http://127.0.0.1:5000", "username": "lab", "password": "x"}'   # "code": "address_not_allowed"
```

A test is a 200 whether it worked or not: `ok`, or a `code` that says what failed, `auth_failed`, `unreachable`, `tls_error`, `timeout`, `address_not_allowed` or `unexpected_response`, and a `message` for people. `insecure` is `true` for an `http://` URL, over which the credentials go in the clear: fit only for a registry on a network that the master trusts, as the lab's is. A URL without a scheme is `https://`, and its path, such as `/example-org` in `ghcr.io/example-org`, is for people: tests sign in at `/v2/` at the root of the host, as Docker does, and get a token from the token service that the registry names, if it names one. Tests never connect to a loopback, link-local, multicast or unspecified address, to one of 0.0.0.0/8 or to a cloud's metadata service, which a registry never has, but the master's own host and network do: from the master's container, `127.0.0.1` is the master itself. A registry's host, with its port, is unique in a project (409 `registry_host_taken`), where docker.io, index.docker.io and registry-1.docker.io are all Docker Hub, `docker.io`; so are names (409 `registry_name_taken`). No answer ever holds a password, which the master stores encrypted, and a `PATCH` with a `password` replaces it. A change of the URL's host, its port included, or of its scheme to `http://`, needs the password again (422 `validation_failed`), so that the saved one only goes where it was given for. Reading, and testing a saved registry, take `registries.read`, which every project role holds. Creating, and testing credentials without saving them, take `registries.create`, and changing and deleting take `registries.update` and `registries.delete`, which `owner` and `maintainer` hold. Each user may test 10 times a minute, both kinds of test together (429 `rate_limited`, with a `Retry-After`).

Give the project its environment variables, which its stacks and playbooks will reference by name. The master stores every value encrypted, and a secret one is write-only: no answer holds it, not even with `include_values=true`. `openssl` makes the secret up, and `jq` builds its body, so that the value stays out of the command line:

```sh
curl -sS localhost:8080/api/v1/projects/$PROJECT/variables -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' -d '{"name": "APP_GREETING", "value": "Hello from the lab"}'   # 201, "version": 1, no value
openssl rand -base64 24 | jq -R '{name: "DB_PASSWORD", value: ., secret: true}' \
  | curl -sS localhost:8080/api/v1/projects/$PROJECT/variables -H "Authorization: Bearer $TOKEN" \
    -H 'Content-Type: application/json' -d @-                     # 201, "secret": true
curl -sS localhost:8080/api/v1/projects/$PROJECT/variables -H "Authorization: Bearer $TOKEN"   # by name, and no values
curl -sS "localhost:8080/api/v1/projects/$PROJECT/variables?include_values=true" \
  -H "Authorization: Bearer $TOKEN"                               # APP_GREETING's value, never DB_PASSWORD's
curl -sS localhost:8080/api/v1/projects/$PROJECT/variables/APP_GREETING -X PATCH -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' -d '{"value": "Hello again"}'   # "version": 2
curl -sS localhost:8080/api/v1/projects/$PROJECT/variables/DB_PASSWORD -X PATCH -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' -d '{"secret": false}'      # 422 secret_flag_irreversible
curl -sS localhost:8080/api/v1/projects/$PROJECT/variables -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' -d '{"name": "API_KEY", "value": "short", "secret": true}'   # 422 secret_too_short
curl -sS localhost:8080/api/v1/projects/$PROJECT/variables -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' -d '{"name": "DOCKER_HOST", "value": "tcp://vm-1:2375"}'   # 422 variable_name_reserved
```

A name is 1 to 128 upper-case letters, digits and underscores, not starting with a digit, and unique in a project (409 `variable_name_taken`). It never changes: to rename a variable, create the new one and delete the old one. The names that start with `MYLAB_` or `DOCKER_` are reserved, and so are `PATH`, `HOME`, `USER` and `SHELL` (422 `variable_name_reserved`). A value is up to 64 KiB of UTF-8 text without NUL characters, and may be empty, but a secret one is at least 8 characters, without the white space around it (422 `secret_too_short`). A project has up to 1,000 variables (422 `variable_limit_reached`). `version` is 1 at first, and 1 more with each new value. `PATCH` changes a variable's `description` and `value`, and turns `secret` on once the value, new or stored, is long enough, but never off, which would reveal the value (422 `secret_flag_irreversible`). Reading takes `variables.read`, which every project role holds, and `include_values=true` takes `variables.read_values` too (403 `permission_denied` without it), which `owner` and `maintainer` hold, as they hold `variables.create`, `variables.update` and `variables.delete`. The output of the project's runs and deploys will mask its secret values, its registries' passwords and its SSH keys' private keys, as `[masked:DB_PASSWORD]`, `[masked:registry]` and `[masked:ssh_key]`.

Give the project a playbook, which its runs will execute. A playbook is one YAML file, a list of plays, which references the project's variables as `mylab_vars.NAME`. The master checks it as it's saved, and again before each run, and `validate` shows what the check finds without saving anything. `jq` builds the bodies from the YAML:

```sh
GREET=$(cat <<'EOF'
- name: Greet
  hosts: all
  tasks:
    - name: Write the greeting
      ansible.builtin.copy:
        content: "{{ mylab_vars.APP_GREETING }}\n"
        dest: /tmp/greeting
    - name: Print the color, which the project lacks for now
      ansible.builtin.debug:
        msg: "{{ mylab_vars['APP_COLOR'] }}"
EOF
)
jq -n --arg content "$GREET" '{content: $content}' \
  | curl -sS localhost:8080/api/v1/projects/$PROJECT/playbooks/validate -H "Authorization: Bearer $TOKEN" \
    -H 'Content-Type: application/json' -d @-                     # "valid": true, and a warning about APP_COLOR, at line 10, column 18
PLAYBOOK=$(jq -n --arg content "$GREET" '{name: "greet", content: $content}' \
  | curl -sS localhost:8080/api/v1/projects/$PROJECT/playbooks -H "Authorization: Bearer $TOKEN" \
    -H 'Content-Type: application/json' -d @- | jq -r .id)        # 201, "version": 1
curl -sS localhost:8080/api/v1/projects/$PROJECT/playbooks/$PLAYBOOK -H "Authorization: Bearer $TOKEN" \
  | jq .variables_referenced                                      # ["APP_COLOR", "APP_GREETING"]
jq -n --arg content "${GREET/Greet/Greet the lab}" '{content: $content}' \
  | curl -sS localhost:8080/api/v1/projects/$PROJECT/playbooks/$PLAYBOOK -X PATCH -H "Authorization: Bearer $TOKEN" \
    -H 'Content-Type: application/json' -d @-                     # "version": 2
jq -n --arg content "${GREET/hosts: all/hosts: localhost}" '{content: $content}' \
  | curl -sS localhost:8080/api/v1/projects/$PROJECT/playbooks/$PLAYBOOK -X PATCH -H "Authorization: Bearer $TOKEN" \
    -H 'Content-Type: application/json' -d @-                     # 422 playbook_invalid: content[0].hosts, at line 2, column 10
printf -- '- hosts: all\n  tasks:\n    - ansible.builtin.command: id\n      delegate_to: localhost\n' \
  | jq -Rs '{content: .}' | curl -sS localhost:8080/api/v1/projects/$PROJECT/playbooks/validate \
    -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' -d @-   # "valid": false, at line 4, column 20
jq -Rs '{content: .}' internal/master/playbooks/testdata/init-swarm-managers.yml \
  | curl -sS localhost:8080/api/v1/projects/$PROJECT/playbooks/validate -H "Authorization: Bearer $TOKEN" \
    -H 'Content-Type: application/json' -d @-                     # "valid": true: a real playbook, which forms a swarm
curl -sS localhost:8080/api/v1/projects/$PROJECT/playbooks -H "Authorization: Bearer $TOKEN"   # greet, without its content
```

A name is 1 to 100 characters, unique in a project (409 `playbook_name_taken`), and the content is up to 1 MiB (422 `validation_failed`), which the master stores as it is, not encrypted: secrets belong in variables. `content_hash` is the content's SHA-256, and `version` is 1 at first, and 1 more with each new content. A playbook is one YAML document, a list of plays, each with `hosts`. Running one executes code on the master ([DESIGN §6.7](../docs/DESIGN.md#67-playbook-execution-isolation)), so no play may target the master, as `localhost`, `127.0.0.1` or `::1`, and nothing may run there: no `connection: local` or `ansible_connection: local`, no `delegate_to` one of those names, and no `local_action`. A run has no terminal, and no file but the playbook, so `vars_prompt`, `vars_files`, `import_playbook`, `include`, `include_tasks`, `import_tasks` and `include_vars` are errors too: inline what they'd read. Saving a playbook with errors is a 422 `playbook_invalid`, whose `errors` each have a `location` in the playbook, a `line` and a `column`, which counts characters from 1. A playbook references a variable as `mylab_vars.NAME`, `mylab_vars['NAME']` or `mylab_vars["NAME"]`, and any other use of `mylab_vars`, such as `mylab_vars[name]` or `mylab_vars | to_json`, is an error. A reference to a variable that the project doesn't have is only a warning of `validate`: the playbook saves, since the variable may be created before it runs. Reading and validating take `playbooks.read`, which every project role holds, and creating, changing and deleting take `playbooks.create`, `playbooks.update` and `playbooks.delete`, which `owner` and `maintainer` hold.

Follow the events of your projects, which the master streams as server-sent events. Playbook runs publish `playbook_run.updated` each time a run changes (below). Until something changes, the stream shows `retry: 3000`, then a `: ping` comment every 15 seconds, which keeps the connection open. `-N` makes curl print each line as it comes. Stop it with Ctrl-C:

```sh
curl -sSN localhost:8080/api/v1/events -H "Authorization: Bearer $TOKEN"   # retry: 3000, then : ping every 15s
curl -sS localhost:8080/api/v1/events -H "Authorization: Bearer $TOKEN" \
  -H 'Origin: https://evil.example.com'                                    # 403 origin_not_allowed
```

An event goes to you only if you hold its permission in its project when it's sent. `?project_id=` and `?type=`, a prefix such as `playbook_run.`, narrow the stream: give each once per project or prefix. To resume after a disconnection, send the `id` of the last event that you got as `Last-Event-ID`, as browsers do. An ID that the master can't resume from, such as one from before it restarted, gets a `reset` event first: fetch the state again, and the events after it are live. A browser page may open the stream only from the master's own origin, `http://localhost:8080` in the lab, or one of `MYLAB_ALLOWED_ORIGINS`, and curl sends no `Origin`, so it passes. Each user may have 20 streams open at once (429 `stream_limit_reached`). Every minute, the master checks the session that opened the stream, which keeps the session alive. Once the session has ended, such as at sign-out, the stream ends with `event: closed` and `{"reason":"session_ended"}`. A restart of the master, such as hot reload's, ends it with `shutting_down`.

Run a playbook against the VMs. Save one that pings every server, then follow the project's runs in a second terminal, with the same `PROJECT` and `TOKEN`:

```sh
PING=$(jq -n '{name: "ping", content: "- hosts: all\n  tasks:\n    - ansible.builtin.ping:\n"}' \
  | curl -sS localhost:8080/api/v1/projects/$PROJECT/playbooks -H "Authorization: Bearer $TOKEN" \
    -H 'Content-Type: application/json' -d @- | jq -r .id)
curl -sSN "localhost:8080/api/v1/events?project_id=$PROJECT&type=playbook_run." \
  -H "Authorization: Bearer $TOKEN"                               # in the second terminal: playbook_run.updated, as the run changes
```

Start the run, and follow its output as it comes, then again from where a follower left off, and as plain text:

```sh
RUN=$(jq -n --arg playbook "$PING" '{playbook_id: $playbook}' \
  | curl -sS localhost:8080/api/v1/projects/$PROJECT/playbook-runs -H "Authorization: Bearer $TOKEN" \
    -H 'Content-Type: application/json' -H "Idempotency-Key: $(uuidgen)" -d @- | jq -r .id)   # 202, "status": "queued"
curl -sSN localhost:8080/api/v1/projects/$PROJECT/playbook-runs/$RUN/output \
  -H "Authorization: Bearer $TOKEN"                               # event: output, id: 1, 2, …, then event: end, "succeeded"
curl -sSN localhost:8080/api/v1/projects/$PROJECT/playbook-runs/$RUN/output -H "Authorization: Bearer $TOKEN" \
  -H 'Last-Event-ID: 1'                                           # the chunks after the first, then end
curl -sS "localhost:8080/api/v1/projects/$PROJECT/playbook-runs/$RUN/output?format=text" \
  -H "Authorization: Bearer $TOKEN"                               # PLAY [all], ok: [vm-1], …, PLAY RECAP
curl -sS localhost:8080/api/v1/projects/$PROJECT/playbook-runs/$RUN -H "Authorization: Bearer $TOKEN" \
  | jq '{status, exit_code, output_bytes}'                        # "succeeded", 0
```

Then cancel a run that takes a while. A second start while it's in flight is refused:

```sh
SLEEP=$(jq -n '{name: "sleep", content: "- hosts: all\n  tasks:\n    - ansible.builtin.command: sleep 300\n"}' \
  | curl -sS localhost:8080/api/v1/projects/$PROJECT/playbooks -H "Authorization: Bearer $TOKEN" \
    -H 'Content-Type: application/json' -d @- | jq -r .id)
RUN=$(jq -n --arg playbook "$SLEEP" '{playbook_id: $playbook}' \
  | curl -sS localhost:8080/api/v1/projects/$PROJECT/playbook-runs -H "Authorization: Bearer $TOKEN" \
    -H 'Content-Type: application/json' -d @- | jq -r .id)
jq -n --arg playbook "$PING" '{playbook_id: $playbook}' \
  | curl -sS localhost:8080/api/v1/projects/$PROJECT/playbook-runs -H "Authorization: Bearer $TOKEN" \
    -H 'Content-Type: application/json' -d @-                     # 409 run_in_progress, which names $RUN
curl -sS localhost:8080/api/v1/projects/$PROJECT/playbook-runs/$RUN/cancel -X POST \
  -H "Authorization: Bearer $TOKEN"                               # 202, "cancelled_by": your ID
curl -sS localhost:8080/api/v1/projects/$PROJECT/playbook-runs/$RUN -H "Authorization: Bearer $TOKEN" \
  | jq .status                                                    # "cancelled", once its processes are gone
curl -sS "localhost:8080/api/v1/projects/$PROJECT/playbook-runs?status=cancelled" -H "Authorization: Bearer $TOKEN"
```

Give a run the project's variables. It gets exactly those that the playbook, or its `extra_vars`, references, as `mylab_vars.NAME`, and their values literally: Ansible never templates them, so a value that looks like a template stays text, and runs nothing. The output masks the secret ones:

```sh
VARS=$(cat <<'EOF'
- hosts: vm-1
  tasks:
    - name: Write the greeting
      ansible.builtin.copy:
        content: "{{ mylab_vars.APP_GREETING }}\n"
        dest: /tmp/greeting
    - name: Print the password, which the output masks
      ansible.builtin.debug:
        msg: "{{ mylab_vars.DB_PASSWORD }}"
EOF
)
VARS_PLAYBOOK=$(jq -n --arg content "$VARS" '{name: "vars", content: $content}' \
  | curl -sS localhost:8080/api/v1/projects/$PROJECT/playbooks -H "Authorization: Bearer $TOKEN" \
    -H 'Content-Type: application/json' -d @- | jq -r .id)
run_vars() {
  jq -n --arg playbook "$VARS_PLAYBOOK" '{playbook_id: $playbook}' \
    | curl -sS localhost:8080/api/v1/projects/$PROJECT/playbook-runs -H "Authorization: Bearer $TOKEN" \
      -H 'Content-Type: application/json' -d @- | jq -r .id
}
RUN=$(run_vars)
curl -sSN localhost:8080/api/v1/projects/$PROJECT/playbook-runs/$RUN/output \
  -H "Authorization: Bearer $TOKEN"                               # "msg": "[masked:DB_PASSWORD]", then end
docker compose -f dev/compose.yaml exec vm-1 cat /tmp/greeting    # Hello again
curl -sS localhost:8080/api/v1/projects/$PROJECT/playbook-runs/$RUN -H "Authorization: Bearer $TOKEN" \
  | jq -c .variables_used                                         # APP_GREETING at version 2, and DB_PASSWORD, secret
jq -n '{value: "{{ lookup('"'pipe'"', '"'id'"') }}"}' \
  | curl -sS localhost:8080/api/v1/projects/$PROJECT/variables/APP_GREETING -X PATCH -H "Authorization: Bearer $TOKEN" \
    -H 'Content-Type: application/json' -d @-                     # "version": 3, a value that looks like a template
RUN=$(run_vars)
curl -sSN localhost:8080/api/v1/projects/$PROJECT/playbook-runs/$RUN/output -H "Authorization: Bearer $TOKEN" >/dev/null
docker compose -f dev/compose.yaml exec vm-1 cat /tmp/greeting    # {{ lookup('pipe', 'id') }}: the braces, and no uid
jq -n --arg playbook "$PLAYBOOK" '{playbook_id: $playbook}' \
  | curl -sS localhost:8080/api/v1/projects/$PROJECT/playbook-runs -H "Authorization: Bearer $TOKEN" \
    -H 'Content-Type: application/json' -d @-                     # 422 variables_missing: greet references APP_COLOR
jq -n --arg playbook "$VARS_PLAYBOOK" '{playbook_id: $playbook, extra_vars: {ansible_host: "elsewhere"}}' \
  | curl -sS localhost:8080/api/v1/projects/$PROJECT/playbook-runs -H "Authorization: Bearer $TOKEN" \
    -H 'Content-Type: application/json' -d @-                     # 422 extra_var_reserved
```

Install the workers first, on the project's three VMs, with the built-in playbook `worker-install` (WRK-08). It downloads the worker of the master's version from the master, installs it with its systemd unit, registers it with a join token that the run mints and revokes once it ends, and succeeds once every VM's worker is connected:

```sh
RUN=$(curl -sS localhost:8080/api/v1/projects/$PROJECT/playbook-runs -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' -d '{"builtin": "worker-install"}' | jq -r .id)
curl -sSN localhost:8080/api/v1/projects/$PROJECT/playbook-runs/$RUN/output \
  -H "Authorization: Bearer $TOKEN"                               # vm-1: connected, worker <version>, …, then "succeeded"
curl -sS "localhost:8080/api/v1/projects/$PROJECT/workers?status=active" -H "Authorization: Bearer $TOKEN" \
  | jq -c '.items[] | {server_name, connected, docker: .facts.docker.state}'
                                                                  # three connected workers; docker "unreachable"
```

Running it again reports `changed=0` on every VM and keeps the workers. `{"extra_vars": {"reregister": true}}` registers every VM again, which revokes the old workers as `replaced`, and after an upgrade of the master, the same run replaces the binaries and restarts the workers, which keep their IDs. `"mode": "check"` mints no token, and says what it would do. The run needs `join_tokens.manage` besides `playbook_runs.execute`, which `operator` doesn't hold (403). The token never reaches the output, which masks it, and a run that fails or is cancelled revokes it too. It needs no container runtime, and doesn't put `mylab-worker` in the `docker` group: the VMs have Docker, but their workers can't use its socket yet, so Docker is `unreachable`, until `swarm-cluster`, next, gives it to them. The master's `MYLAB_WORKER_URL`, `http://master:8080` in the lab, is where the VMs download the worker and connect.

Then form the project's Docker Swarm with the built-in playbook `swarm-cluster`, which comes with the master: vm-1, the manager, starts it, and vm-2 and vm-3 join as workers, each node labelled with its server's and its project's IDs. It adds each VM's `mylab-worker` to the `docker` group and restarts the worker, and the run succeeds once the workers have reconnected with Docker, which its last lines say. It changes nothing while a VM is in another swarm, and running it again changes nothing at all:

```sh
curl -sS localhost:8080/api/v1/builtin-playbooks -H "Authorization: Bearer $TOKEN" \
  | jq -c '.items[] | {key, parameters}'                         # swarm-cluster, and its install_docker parameter
curl -sS localhost:8080/api/v1/projects/$PROJECT/playbook-runs -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' -d '{"builtin": "swarm-cluster", "extra_vars": {"colour": "red"}}'   # 422 unknown_parameter
RUN=$(curl -sS localhost:8080/api/v1/projects/$PROJECT/playbook-runs -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' -d '{"builtin": "swarm-cluster"}' | jq -r .id)
curl -sSN localhost:8080/api/v1/projects/$PROJECT/playbook-runs/$RUN/output \
  -H "Authorization: Bearer $TOKEN"                               # PLAY RECAP, "vm-1: the worker is connected, with Docker", …, "succeeded"
curl -sS "localhost:8080/api/v1/projects/$PROJECT/workers?status=active" -H "Authorization: Bearer $TOKEN" \
  | jq -c '.items[] | {server_name, docker: .facts.docker.state, control_available: .facts.swarm.control_available}'
                                                                  # docker "ready"; vm-1's control_available: true
docker compose -f dev/compose.yaml exec vm-1 docker node ls        # vm-1 Leader, vm-2 and vm-3
docker compose -f dev/compose.yaml exec vm-1 sh -c \
  'docker node inspect --format "{{.Description.Hostname}} {{json .Spec.Labels}}" $(docker node ls -q)'   # mylab.server_id, mylab.project_id
```

Run it again, which reports `changed=0` for every VM, or as a dry run, with `"mode": "check"`, which reports what it would change and changes nothing. Make vm-2 a manager (`PATCH .../servers/$VM_2` with `{"cluster_role": "manager"}`) and run it again: it promotes vm-2, and warns that an even number of managers is worse for Raft than an odd one. A VM in another swarm fails the run before anything changes: after `docker compose -f dev/compose.yaml exec vm-3 sh -c 'docker swarm leave --force && docker swarm init --advertise-addr eth0'`, the run fails with `vm-3: in another swarm than the one that the project's managers manage`. Once vm-3 has left that swarm (`docker swarm leave --force`), the next run joins it again, and warns about vm-3's old node, which `docker node rm` removes on vm-1. Where Docker is missing, `swarm-cluster` installs it from Docker's apt repository on Debian and Ubuntu, unless `extra_vars` has `{"install_docker": false}`. It doesn't open the ports that Swarm needs between the servers: 2377/tcp, 7946/tcp and udp, and 4789/udp. Join tokens never reach the output.

A run copies the playbook as it is when it starts, and checks it again; `"mode": "check"` makes it a dry run, with `--check --diff`. It targets every server of the project, or those of `server_ids`, and none may have a new host key that waits to be accepted (409 `host_key_pending`). `extra_vars` is a JSON object of up to 256 KiB, of which only the keys are stored, whose strings may reference variables too, and which can't set `mylab_vars`, anything that starts with `mylab_`, or the connection's variables, such as `ansible_host` (422 `extra_var_reserved`). Its values aren't masked: secrets belong in variables. The project or the platform must have every variable that a run references, or it doesn't start (422 `variables_missing`, which lists them all). `variables_used` records the version of each that it used, and whose it was, and `timeout_seconds` is from 60 to `MYLAB_RUN_MAX_DURATION`, which is also the default. A project runs one playbook at a time (409 `run_in_progress`). A run is `queued` until the runner has a uid for it, then `running`, then `succeeded`, `failed`, with an `error` that says why, or `cancelled`. Its output is masked, as `[masked:DB_PASSWORD]`, before it's stored, in chunks cut every second or at 64 KiB, of which the master keeps up to 32 MiB. Each chunk is one `output` event, whose `id` is its number: a follower that reconnects with `Last-Event-ID` gets the chunks after it, without a gap or a repeat, and the stream ends with `end`. A restart of the master, such as hot reload's, ends the run that it interrupted as `failed`, with `master_restarted`, and a last line, `[run interrupted: master restarted]`. The master deletes the finished runs after `MYLAB_RUN_RETENTION`, 90 days by default. Every project role reads runs, with `playbook_runs.read`, and `owner`, `maintainer` and `operator` start and cancel them, with `playbook_runs.execute` and `playbook_runs.cancel`. A project with a run in flight can't be deleted (409 `run_in_progress`).

Keep a playbook on the platform, which every project can run with its own servers and variables. Only `admin` may (`platform_playbooks.manage`), and every signed-in user can read it. Unlike a project's playbook, it may run on the master, as `localhost`, such as to call a provider's API: this one runs there alone, so it runs in a project without servers, with that project's variable:

```sh
PLATFORM=$(jq -n --arg content "$(printf '%s\n' '- hosts: localhost' '  tasks:' '    - ansible.builtin.debug:' \
    '        msg: "{{ mylab_vars.APP_GREETING }}"')" '{name: "greet from the master", content: $content}' \
  | curl -sS localhost:8080/api/v1/platform-playbooks -H "Authorization: Bearer $TOKEN" \
    -H 'Content-Type: application/json' -d @- | jq -r .id)        # 201, "needs_servers": false
EMPTY=$(curl -sS localhost:8080/api/v1/projects -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"name": "No servers"}' | jq -r .id)
start() { curl -sS localhost:8080/api/v1/projects/$EMPTY/playbook-runs -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' -d "{\"platform_playbook_id\": \"$PLATFORM\"}"; }
start                                                             # 422 variables_missing: APP_GREETING
curl -sS localhost:8080/api/v1/projects/$EMPTY/variables -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' -d '{"name": "APP_GREETING", "value": "hello from no server"}'
RUN=$(start | jq -r .id)                                          # 202, "server_ids": []
curl -sSN localhost:8080/api/v1/projects/$EMPTY/playbook-runs/$RUN/output \
  -H "Authorization: Bearer $TOKEN"                               # ok: [localhost], with the greeting, then "succeeded"
curl -sS localhost:8080/api/v1/platform-playbooks/$PLATFORM -X DELETE -H "Authorization: Bearer $TOKEN"   # 204
curl -sS localhost:8080/api/v1/projects/$EMPTY/playbook-runs/$RUN -H "Authorization: Bearer $TOKEN" \
  | jq '.playbook, .playbook_content'                             # the run keeps its copy; platform_playbook_id is null
```

A playbook with other plays too, such as `hosts: all`, has `"needs_servers": true`, and targets servers as any run does. With `server_ids`, its plays on `localhost` still run. A project with a server called `localhost` can't run platform playbooks (409 `server_named_localhost`), since Ansible would take that server for the master.

A playbook that calls a provider's API needs the provider's collection, and the Python packages that its modules import. Install them in the master's container, as an operator does in production ([Ansible collections and Python packages](../docs/site/operations/ansible.md)):

```sh
docker compose -f dev/compose.yaml exec master mylab-master ansible collection install community.proxmox:2.1.0
docker compose -f dev/compose.yaml exec master mylab-master ansible python install proxmoxer==2.3.0 requests==2.34.2
docker compose -f dev/compose.yaml exec master mylab-master ansible list
docker compose -f dev/compose.yaml up -d --force-recreate master  # they're still there: ansible list shows the same
```

A platform playbook with a `localhost` play that uses `community.proxmox.proxmox_kvm` then gets as far as connecting to its `api_host`, rather than failing with `Failed to import the required Python library (proxmoxer)`.

Create a join token for the project, with which its servers register their workers (WRK-02 installs the worker, and WRK-06 does it from a playbook). The answer shows the token once: the master keeps only its hash. A worker registers for one of the project's servers, giving the host's SSH host keys, one of which must be the server's pinned key, and gets a credential of its own:

```sh
JOIN=$(curl -sS localhost:8080/api/v1/projects/$PROJECT/join-tokens -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' -d '{"description": "the lab VMs", "expires_in_seconds": 3600}' \
  | jq -r .token)                                                 # 201, an mlj_ token, shown this once
curl -sS localhost:8080/api/v1/projects/$PROJECT/join-tokens -H "Authorization: Bearer $TOKEN"   # "status": "active", no token
VM_1_ID=$(curl -sS "localhost:8080/api/v1/projects/$PROJECT/servers" -H "Authorization: Bearer $TOKEN" \
  | jq -r '.items[] | select(.name == "vm-1") | .id')
docker compose -f dev/compose.yaml exec -T vm-1 sh -c 'cat /etc/ssh/ssh_host_*_key.pub' \
  | jq -R . | jq -s --arg server "$VM_1_ID" \
    '{server_id: $server, hostname: "vm-1", os: "linux", arch: "amd64", worker_version: "0.0.0-dev", host_keys: .}' \
  | curl -sS localhost:8080/api/v1/worker/register -H "Authorization: Bearer $JOIN" \
    -H 'Content-Type: application/json' -d @-                     # 201, the worker's mlw_ credential, shown this once
curl -sS localhost:8080/api/v1/projects/$PROJECT/workers -H "Authorization: Bearer $TOKEN"      # vm-1's worker, active
```

A join token works for a day, or `expires_in_seconds`, up to 30 days, and registers as many workers as it's used for, or `max_uses`. One that's unknown, revoked, expired or used up gets the same 401 `join_token_invalid`. Each IP address may register 10 workers a minute. The server must be the token's project's (422 `unknown_server`), one of `host_keys` must be its pinned key (422 `host_key_mismatch`), and the host's Docker engine, by `engine_id`, mustn't have an active worker in another project (409 `host_in_other_project`): the refusals are audited as `worker.rejected`. Registering a server again revokes its worker as `replaced`, deleting the server revokes it as `server_deleted`, and `DELETE .../workers/{id}` revokes it by hand: its credential then gets a 401 `worker_revoked`, and `GET /api/v1/worker/whoami` answers only an active worker. Join tokens take `join_tokens.manage`, which `owner` and `maintainer` hold, reading workers `workers.read`, which every project role holds, and revoking them `workers.manage`, which `owner` and `maintainer` hold.

To see the parts, do by hand on vm-1 what `worker-install` does, which replaces its worker there. Build it, and copy the binary for the VM's architecture: on Apple Silicon the VMs are arm64. Then create the system user `mylab-worker`, in the `docker` group, and its state directory, 0700 and its own. As that user, register with a new join token on stdin, never on the command line, and ask the master who the worker is:

```sh
make worker-binaries                                    # dist/worker/linux/{amd64,arm64}/mylab-worker
ARCH=$(docker compose -f dev/compose.yaml exec -T vm-1 uname -m | sed 's/x86_64/amd64/; s/aarch64/arm64/')
docker compose -f dev/compose.yaml cp dist/worker/linux/$ARCH/mylab-worker vm-1:/usr/local/bin/mylab-worker
docker compose -f dev/compose.yaml exec -T vm-1 sh -c '
  getent group docker >/dev/null || groupadd --system docker
  useradd --system --no-create-home --shell /usr/sbin/nologin --groups docker mylab-worker
  install -d -m 0700 -o mylab-worker -g mylab-worker /var/lib/mylab-worker'
JOIN=$(curl -sS localhost:8080/api/v1/projects/$PROJECT/join-tokens -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' -d '{"description": "vm-1", "max_uses": 1}' | jq -r .token)
printf '%s\n' "$JOIN" | docker compose -f dev/compose.yaml exec -T vm-1 runuser -u mylab-worker -- \
  mylab-worker register --master-url http://master:8080 --server-id $VM_1_ID --allow-insecure
                                                        # {"worker_id": ...}, and a JSON log line on stderr
docker compose -f dev/compose.yaml exec -T vm-1 runuser -u mylab-worker -- mylab-worker whoami
                                                        # {"worker_id": ..., "server_name": "vm-1"}
docker compose -f dev/compose.yaml exec -T vm-1 ls -l /var/lib/mylab-worker   # state.json, -rw-------
```

The registration replaces vm-1's worker of the step above, which is now `revoked` as `replaced`, and sends the Docker engine's ID, which `GET .../workers` shows. `register` exits 2 for a usage or configuration error, such as an `http://` URL without `--allow-insecure` or a state directory that isn't 0700, without sending anything, and refuses to replace the state of a registered worker without `--force`. It exits 4 when the master refuses (`join_token_invalid`, `unknown_server`, `host_key_mismatch` or `host_in_other_project`), and 1 for what may pass, such as a network error. `whoami` exits 3 once the worker is revoked: revoke it (`DELETE .../workers/{id}`) and try. `mylab-worker run` asks the master the same every minute until it's stopped, and exits 3 when it's revoked, after renaming `state.json` to `state.json.revoked`. systemd runs it with [`packaging/systemd/mylab-worker.service`](../packaging/systemd/mylab-worker.service), which doesn't restart it after an exit 3. The VMs run systemd, so install the unit on vm-1 and start it:

```sh
docker compose -f dev/compose.yaml cp packaging/systemd/mylab-worker.service vm-1:/etc/systemd/system/
docker compose -f dev/compose.yaml exec -T vm-1 sh -c 'systemctl daemon-reload && systemctl start mylab-worker'
docker compose -f dev/compose.yaml exec -T vm-1 journalctl -u mylab-worker -o cat   # "worker started", as JSON
```

Revoke the worker (`DELETE .../workers/{id}`): within a minute, the worker logs that it was revoked, renames its state, exits 3, and stays stopped (`systemctl show mylab-worker -p ExecMainStatus -p NRestarts`: 3 and 0). Register it again, with `--force` if the state is still there, and `systemctl restart mylab-worker`.

Started, the worker connects to the master's WebSocket (`GET /api/v1/worker/connect`), says hello with the host's facts, which it reads from Docker, and keeps the connection, reconnecting after a restart of the master. The API shows it connected, with the facts, and vm-1, a manager since the `swarm-cluster` run, with `is_manager` and `control_available`:

```sh
curl -sS localhost:8080/api/v1/projects/$PROJECT/workers -H "Authorization: Bearer $TOKEN" \
  | jq '.items[] | select(.status == "active") | {server_name, connected, connected_since, facts}'
                                     # "connected": true, "facts": {"engine_id": ..., "swarm": {"state": "active", "is_manager": true, "control_available": true, ...}}
docker compose -f dev/compose.yaml exec -T vm-1 journalctl -u mylab-worker -o cat | tail -3   # "connected to the master"
```

The worker reads the facts every 10 seconds, and sends them when they change, such as when a node joins the Swarm, or is promoted: the API shows the change within that time. A worker that isn't connected is `"connected": false`, with `"facts": null`: the master keeps the facts only while the worker is connected, and forgets them when it restarts. When Docker doesn't answer, the worker connects anyway, with `"docker": {"state": "unreachable"}`, and no engine ID or Swarm state. Without Docker's socket or CLI, it's `absent`, and the worker advertises `core.get_capabilities` alone (below). A worker whose credential the master doesn't know, or whose version or host it refuses (4400, 4403), or that another process with the same credential replaced (4009), logs why and retries every minute; a revoked one exits 3.

**A server without a container runtime** (WRK-08): `make lab-bare` starts vm-5 and vm-6, without Docker Engine or containerd, as new servers are. The worker goes on first, needs nothing else, and serves only `core.*` until Docker is there. With `labctl` ([below](#the-command-line-client)), in a project of their own, whose SSH key root on both authorizes (`ssh-key create bare --generate`, then append its public key to `/root/.ssh/authorized_keys` on each, as for vm-1):

```sh
make lab-bare
labctl server create vm-5 --address 10.213.0.15 --ssh-key bare --ssh-user root --cluster-role manager
labctl run worker-install --builtin --follow          # exits 0 on a host without Docker
labctl worker list -o json | jq '.items[] | {server: .server_name, docker: .facts.docker.state, caps: .capabilities}'
                                                      # docker "absent", caps ["core.get_capabilities"]
labctl worker vitals vm-5 -o json | jq .containers    # null: the host's vitals alone
docker compose -f dev/compose.yaml exec vm-5 sh -c 'systemctl cat mylab-worker | grep -ci docker; id mylab-worker'
                                                      # 0, and no docker group
labctl run swarm-cluster --builtin --server vm-5 --follow   # in a Swarm project: installs Docker, then the worker reconnects
labctl worker get vm-5 -o json | jq '{docker: .facts.docker.state, caps: .capabilities}'   # "ready", with swarm.*
```

The worker looks for Docker's socket and CLI every 30 seconds, and reconnects with a new `hello` when they appear or go, once the streams that it serves have ended, within 10 minutes. A host is one active worker's, by the SHA-256 of its `/etc/machine-id`, which the worker sends as `facts.machine_id`: a VM with another's machine ID, as a clone has, is refused with 4403, and `worker.rejected` records `machine_in_use`. `make lab-down` deletes vm-5 and vm-6 with the rest; `docker compose -f dev/compose.yaml --profile bare rm -sf vm-5 vm-6` alone.

### A Kubernetes project

`make lab-k8s` (K8S-02) gives the lab a Kubernetes project, `kube`, with k3s on the VMs without a container runtime, through the API, with `labctl`, as a user would. It starts vm-5 and vm-6, and vm-7 too with `K8S_HA=1`; logs a `labctl` in to the lab's master, with a `HOME` of its own, `dev/.secrets/lab-k8s-home`, approving its device login with the admin's password (`LAB_ADMIN_EMAIL`, `LAB_ADMIN_PASSWORD`, this walkthrough's admin by default); creates the project and its SSH key, the lab's own `dev/.secrets/lab_ed25519`, which root on every VM authorizes; adds the VMs as servers, vm-5 a manager and vm-6 a worker, or all three managers with `K8S_HA=1`; installs their workers; and runs `k3s-cluster`. Then, as the Swarm lab has `hello`, it gives `kube` the lab registry's credentials, creates the namespace `shop`, and deploys whoami there from [`dev/k8s/whoami.yaml`](k8s/whoami.yaml), a Deployment, its Service and an Ingress for `whoami.kube.test` (K8S-10), so that `labctl inventory --project kube` has a cluster to describe. Running it again changes nothing. `LAB_URL` points it at another master, such as a second one of a worktree:

```sh
make lab-k8s                       # vm-5, the control plane, and vm-6, an agent
make lab-k8s K8S_HA=1              # vm-5 to vm-7, three control-plane nodes with embedded etcd
labctl builtin-playbook get k3s-cluster --project kube
labctl run k3s-cluster --builtin --project kube --follow      # again: changed=0 on every VM
labctl worker list --project kube -o json | jq '.items[] | {server: .server_name, docker: .facts.docker.state}'
make lab-ssh N=5                   # then: k3s kubectl get nodes -L mylab.server_id
```

**What the VMs need** for k3s, as k3d runs it in privileged containers: vm-5 to vm-7 have a cgroup namespace of their own (`cgroup: private`), unlike vm-1 to vm-3, whose Docker Engine needs the host's. k3s's kubelet puts its pods in `/kubepods`, which with the host's namespace would be the Docker VM's, and the kubelets of two VMs would remove each other's pods. k3s's data, `/var/lib/rancher`, is on a volume of each, since containerd's snapshots can't live on the container's overlay root. Nothing else: k3s runs its own containerd, and `/dev/kmsg` and iptables are the privileged container's. The bare image's `/etc/rancher/k3s/registries.yaml` ([`dev/vm/k3s-registries.yaml`](vm/k3s-registries.yaml)) lets that containerd pull from the lab's registry over plain HTTP, as `daemon.json` lets Docker on vm-1 to vm-4 (K8S-06); the pull secret that a deploy adds carries the credentials. A VM made from an older image needs it copied in, and k3s restarted: `docker cp dev/vm/k3s-registries.yaml mylab-lab-vm-5-1:/etc/rancher/k3s/registries.yaml && docker exec mylab-lab-vm-5-1 systemctl restart k3s`, on each VM. Changing a server's cluster role between manager and worker isn't supported: `k3s-cluster` refuses a node whose role changed. To start over, `docker compose -f dev/compose.yaml --profile bare --profile k8s-ha rm -sf vm-5 vm-6 vm-7` and remove their volumes, and delete the project.

On vm-5, the worker's credentials read everything but Secrets, and write nowhere yet: `k3s kubectl auth can-i list secrets --as system:serviceaccount:mylab-system:mylab-worker -A` says no, and `… list pods -A` yes. Its kubeconfig is `/var/lib/mylab-worker/kubeconfig`, mode 0600, on control-plane nodes only.

The workers of the control-plane nodes serve the `k8s.*` commands (K8S-03), and the agents' don't: `labctl worker list --project kube -o json | jq '.items[] | {server: .server_name, k8s: .facts.kubernetes, caps: [.capabilities[] | select(startswith("k8s."))]}'`. Moving vm-5's kubeconfig away takes its worker's `k8s.*` away within 30 s, and `k3s-cluster` with `rotate_worker_credentials: true` brings it back.

**The Kubernetes driver against the lab's cluster:** its unit tests run against fakes; `TestLive` runs every `k8s.*` command against a real cluster, with the worker's own credentials, on a VM. It execs where the worker's role `mylab-worker-manage` is bound, as K8S-04 binds it, so give it a namespace and a pod first:

```sh
docker exec -i mylab-lab-vm-5-1 k3s kubectl apply -f - <<'YAML'
apiVersion: v1
kind: Namespace
metadata: {name: live}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata: {name: mylab-worker-manage, namespace: live}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: ClusterRole, name: mylab-worker-manage}
subjects: [{kind: ServiceAccount, name: mylab-worker, namespace: mylab-system}]
---
apiVersion: v1
kind: Pod
metadata: {name: shell, namespace: live}
spec: {containers: [{name: main, image: "busybox:1.38.0", command: [sleep, "3600"]}]}
YAML
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go test -c -o /tmp/k8s-live.test ./internal/worker/kubernetes/   # amd64 on an x86 host
docker cp /tmp/k8s-live.test mylab-lab-vm-5-1:/root/
docker exec -e MYLAB_K8S_LIVE_KUBECONFIG=/var/lib/mylab-worker/kubeconfig -e MYLAB_K8S_LIVE_EXEC_NS=live \
  -e MYLAB_K8S_LIVE_EXEC_POD=shell mylab-lab-vm-5-1 /root/k8s-live.test -test.run TestLive -test.v
```

It logs each answer, checks that the tree lists no Secret, that an exec in `kube-system` is `cluster_forbidden`, and that the exec, with a TTY and without, goes over WebSocket.

`TestLiveDeploy` (K8S-06) deploys a resource's objects to the namespace that `MYLAB_K8S_LIVE_DEPLOY_NS` names, which needs the same RoleBinding, `live` above or one of its own: a preview, an apply that waits for its rollout, a change that prunes a Service and keeps a PVC, a broken image, which fails with `ImagePullBackOff`, and both undeploys. It checks that no answer, output or log holds the Secret's value. Add `-e MYLAB_K8S_LIVE_DEPLOY_NS=live` to the command above; it takes about 20 s.

The master serves the worker binaries of its own version (P13), which a production image carries, and the lab's master serves the worker that its build lands, for the lab's platform, whenever the worker's source changes ([Hot reload](#hot-reload)). `/version` shows their version, `0.0.0-dev` in the lab, beside the oldest worker that the master accepts. Downloads take a join token, which the worker-install playbook uses (WRK-06), or a session, and their checksum matches `…/sha256`:

```sh
curl -sS localhost:8080/version | jq '{version, worker_version, min_worker_version}'
curl -sS -o /tmp/mylab-worker -D - localhost:8080/api/v1/worker/downloads/linux/$ARCH \
  -H "Authorization: Bearer $TOKEN" | grep -i 'x-checksum-sha256'           # 200, the binary's SHA-256
curl -sS localhost:8080/api/v1/worker/downloads/linux/$ARCH/sha256 -H "Authorization: Bearer $TOKEN"   # <hex>  mylab-worker
sha256sum /tmp/mylab-worker                                                   # the same; shasum -a 256 on macOS
curl -sS localhost:8080/api/v1/worker/downloads/windows/amd64 -H "Authorization: Bearer $TOKEN"   # 404 platform_unsupported
```

The master supports linux/amd64 and linux/arm64. A production master that finds its binaries missing, of another version than its own, or not matching `SHA256SUMS`, isn't ready (`/readyz`'s `worker_binaries`), and its downloads answer 503 `worker_binaries_unavailable`; the lab's only logs a warning.

A connected worker reports its host's vitals every 10 seconds, and the master keeps the latest in memory, with no history. With vm-1's ID in `WORKER`, from the list above, load vm-1's CPU and watch its percent rise:

```sh
WORKER=$(curl -sS "localhost:8080/api/v1/projects/$PROJECT/workers?status=active&server_id=$VM_1_ID" \
  -H "Authorization: Bearer $TOKEN" | jq -r '.items[0].id')
curl -sS localhost:8080/api/v1/projects/$PROJECT/workers/$WORKER/vitals -H "Authorization: Bearer $TOKEN" \
  | jq '{age_ms, cpu, memory, filesystems, containers, errors}'
docker compose -f dev/compose.yaml exec -d vm-1 sh -c 'timeout 60 yes > /dev/null'   # a busy core, for a minute
sleep 20
curl -sS localhost:8080/api/v1/projects/$PROJECT/workers/$WORKER/vitals -H "Authorization: Bearer $TOKEN" | jq .cpu.percent
```

The CPU's percent covers the time since the previous report, across every core. A collector that fails, such as Docker's when the engine doesn't answer, leaves its field null and says why in `errors`. A worker that isn't connected, or hasn't reported since it connected, is a 503 `worker_unavailable`.

The vitals list vm-1's network interfaces: `eth0`, the host's, with the VM's address on the lab's network, then Docker's bridges, `docker0` and `docker_gwbridge`, as `docker`, then `lo`. The veths of the containers are left out. `network` is the traffic of the `host` interfaces only, so a container's download counts once, rather than again on the bridge and the veth it crosses. Let a container on vm-1 download from vm-2 for 30 seconds, and compare `network` with `eth0`'s:

```sh
curl -sS localhost:8080/api/v1/projects/$PROJECT/workers/$WORKER/vitals -H "Authorization: Bearer $TOKEN" \
  | jq -c '.interfaces[] | {name, kind, up, mac, addresses}'          # eth0 host 10.213.0.11/24, docker0, docker_gwbridge, lo
docker compose -f dev/compose.yaml exec -T vm-2 docker login registry:5000 -u lab --password-stdin < dev/.secrets/registry-password
docker compose -f dev/compose.yaml exec -T vm-2 docker run -d --rm -p 18080:18080 registry:5000/busybox \
  sh -c 'yes | nc -l -p 18080'                                       # a source, until its client leaves
docker compose -f dev/compose.yaml exec -T vm-2 docker logout registry:5000
docker compose -f dev/compose.yaml exec -T vm-1 docker run -d --rm registry:5000/busybox \
  sh -c 'timeout 30 nc 10.213.0.12 18080 > /dev/null'
sleep 20
curl -sS localhost:8080/api/v1/projects/$PROJECT/workers/$WORKER/vitals -H "Authorization: Bearer $TOKEN" \
  | jq -c '{network, eth0: (.interfaces[] | select(.name == "eth0") | {rx_bytes_per_sec, tx_bytes_per_sec})}'
                                     # the same rx, hundreds of MB/s: docker0's tx and the veth's aren't added
```

The lab's VMs also list the kernel's tunnel devices, such as `tunl0` and `gre0`, as `host` interfaces, down and without addresses, because the lab's kernel has their modules loaded.

A worker older than WRK-07 sends no interfaces: `interfaces` and `interfaces_omitted` are null, without an error. At most 16 interfaces are listed, with 8 addresses each, and `interfaces_omitted` counts the rest.

A stack is a project's Compose application, by name, which is its namespace in the cluster and never changes: its definition has revisions, numbered from 1, which never change, and the highest is its desired state. Create the stack `hello`, with one `registry:5000/whoami` service, which `make lab-seed` pushed, published on port 8000; then a second revision with two replicas; list the revisions; and restore revision 1, which saves it as revision 3:

```sh
V1=$'services:\n  web:\n    image: registry:5000/whoami\n    ports: ["8000:80"]\n'
V2=$'services:\n  web:\n    image: registry:5000/whoami\n    ports: ["8000:80"]\n    deploy:\n      replicas: 2\n'
STACK=$(jq -n --arg c "$V1" '{name: "hello", content: $c, revision_description: "one replica"}' \
  | curl -sS localhost:8080/api/v1/projects/$PROJECT/stacks -H "Authorization: Bearer $TOKEN" \
    -H 'Content-Type: application/json' -d @- | jq -r .id)            # 201, revision 1
jq -n --arg c "$V2" '{content: $c, description: "two replicas", base_revision: 1}' \
  | curl -sS localhost:8080/api/v1/projects/$PROJECT/stacks/$STACK/revisions -H "Authorization: Bearer $TOKEN" \
    -H 'Content-Type: application/json' -d @- | jq '{number, source}'     # 2, api
curl -sS localhost:8080/api/v1/projects/$PROJECT/stacks/$STACK/revisions -H "Authorization: Bearer $TOKEN" \
  | jq -c '.items[] | {number, description}'                            # 2, then 1: newest first, no content
curl -sS localhost:8080/api/v1/projects/$PROJECT/stacks/$STACK/revisions/1/restore -X POST \
  -H "Authorization: Bearer $TOKEN" | jq '.revision | {number, source, restored_from}'   # 3, restore, 1
curl -sS localhost:8080/api/v1/projects/$PROJECT/stacks/$STACK -H "Authorization: Bearer $TOKEN" \
  | jq '{name, latest_revision: .latest_revision.number, content}'      # 3, with revision 1's content
```

A name is 1 to 24 lower-case letters, digits and hyphens, unique in the project (409 `stack_name_taken`). A revision's content is at most 256 KiB, and must pass the validation of Compose (below). It isn't encrypted, and its `${NAME}` references stay unresolved: secrets belong in variables. A `base_revision` that isn't the latest is a 409 `revision_conflict`, and content that the latest revision has a 409 `revision_unchanged`. Deleting a stack deletes its definition and its history, never what runs in the cluster, so a stack that may be deployed can't be deleted (409 `stack_deployed`: undeploy it first), and neither can its project (409 `stacks_deployed`).

Every revision is validated before it's saved, with docker/cli's Compose loader of the CLI that the VMs run, and the master's own rules, each problem at its line and column. `POST …/stacks/validate` reports the same without saving: here, a file that builds its image, reads an `env_file`, and interpolates `DB_PASSWORD`, a secret variable (from the variables step above):

```sh
BAD=$'services:\n  web:\n    image: app\n    build: .\n    env_file: .env\n    environment:\n      PW: ${DB_PASSWORD}\n'
jq -n --arg c "$BAD" '{content: $c, stack_name: "hello"}' \
  | curl -sS localhost:8080/api/v1/projects/$PROJECT/stacks/validate -H "Authorization: Bearer $TOKEN" \
    -H 'Content-Type: application/json' -d @- \
  | jq -c '.valid, (.errors[] | {line, column, message})'
                    # false; line 4 build: "build and push the image, then set image"; line 5 env_file: "use
                    # environment: with variables"; line 7: DB_PASSWORD is a secret variable: secrets: {...}
```

The servers get the Compose file and nothing else, so `build`, `env_file`, a config's or a secret's `file`, and bind mounts of relative paths are errors, and every service needs an `image`. Configs take `content:` or `external: true`, and secret variables reach a stack only as Swarm secrets, `secrets: {db_password: {environment: DB_PASSWORD}}`: interpolating one, in a value or a config's content, is an error, and so is a reserved name such as `${HOME}`; `$$` escapes a `$`. A required variable that neither the project nor the platform has is a warning, and the file saves; `${NAME:-default}` isn't required. Properties that `docker stack deploy` ignores, such as `container_name` or `restart`, are warnings. With the stack's name, `<stack>_<service>` must fit Swarm's 63 characters, and the names of configs and secrets its 64. Saving a file with an error is a 422 `stack_invalid`, whose `errors` are the report's.

Now deploy `hello`. Revision 4 gives it a config whose content interpolates `APP_GREETING`, and the secret variable `DB_PASSWORD` as a Swarm secret, besides its image from the lab registry, whose credentials the project has (the registries step). Start the deploy, which answers 202 with the deployment, queued, and follow its output, which the master replays from the start, and then streams until the deploy ends:

```sh
V4=$'services:\n  web:\n    image: registry:5000/whoami\n    ports: ["8000:80"]\n    configs:\n      - source: greeting\n        target: /greeting.txt\n    secrets: [db_password]\nconfigs:\n  greeting:\n    content: "${APP_GREETING}\\n"\nsecrets:\n  db_password:\n    environment: DB_PASSWORD\n'
jq -n --arg c "$V4" '{content: $c, description: "a config and a secret"}' \
  | curl -sS localhost:8080/api/v1/projects/$PROJECT/stacks/$STACK/revisions -H "Authorization: Bearer $TOKEN" \
    -H 'Content-Type: application/json' -d @- | jq .number                # 4
DEPLOY=$(curl -sS localhost:8080/api/v1/projects/$PROJECT/stacks/$STACK/deployments -X POST \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' -d '{"expected_revision": 4}' | jq -r .id)
curl -sSN localhost:8080/api/v1/projects/$PROJECT/deployments/$DEPLOY/output -H "Authorization: Bearer $TOKEN"
                    # event: output, [mylab] deploying revision 4 of the stack hello, [mylab] variables: APP_GREETING,
                    # DB_PASSWORD, [mylab] on the server vm-1; docker stack deploy's output; event: end {"status":"succeeded"}
curl -sS localhost:8080/api/v1/projects/$PROJECT/deployments/$DEPLOY -H "Authorization: Bearer $TOKEN" \
  | jq '{status, revision_number, worker_id, variables_used}'           # succeeded, 4, vm-1's worker, no values
```

The deploy ran on vm-1's worker, the only manager of the lab's swarm: the master sends a deploy only to a worker of a server whose cluster role is manager, which confirms that it still is first. With none connected, the answer is a 503 `cluster_unavailable`, and nothing is created. On vm-1, the config and the secret are named after the config's content and the variable's version, and labelled with the stack's namespace; on vm-2, the routing mesh answers on port 8000 from the stack's task:

```sh
docker compose -f dev/compose.yaml exec vm-1 docker service ls     # hello_web, 1/1, registry:5000/whoami
docker compose -f dev/compose.yaml exec vm-1 docker secret ls      # hello_db_password_<12 hex>
docker compose -f dev/compose.yaml exec vm-1 docker config ls      # hello_greeting_<12 hex>
docker compose -f dev/compose.yaml exec vm-2 curl -s localhost:8000   # whoami: Hostname, IP, the request
```

Deploy again: the same revision is another deployment, and since nothing changed, no task restarts. `docker service ps` shows the same task, running since the first deploy:

```sh
docker compose -f dev/compose.yaml exec vm-1 docker service ps hello_web --format '{{.ID}} {{.CurrentState}}'
DEPLOY=$(curl -sS localhost:8080/api/v1/projects/$PROJECT/stacks/$STACK/deployments -X POST \
  -H "Authorization: Bearer $TOKEN" | jq -r .id)
curl -sSN localhost:8080/api/v1/projects/$PROJECT/deployments/$DEPLOY/output -H "Authorization: Bearer $TOKEN" \
  -o /dev/null                                                          # returns once the deploy has ended
curl -sS "localhost:8080/api/v1/projects/$PROJECT/deployments/$DEPLOY/output?format=text" \
  -H "Authorization: Bearer $TOKEN" | tail -2                           # the stream's text: ... converged
docker compose -f dev/compose.yaml exec vm-1 docker service ps hello_web --format '{{.ID}} {{.CurrentState}}'
                                                                        # the same task, still running
curl -sS localhost:8080/api/v1/projects/$PROJECT/stacks/$STACK/deployments -H "Authorization: Bearer $TOKEN" \
  | jq -c '.items[] | {status, revision_number}'                        # two deployments of revision 4, succeeded
```

A deployment always applies the stack's latest revision; to deploy an older one, restore it with `{"deploy": true}`, which saves the revision and the deployment together, or neither. A new revision, `POST …/stacks/$STACK/revisions`, and a new stack take `{"deploy": true}` too, as `labctl stack apply --deploy` sends them: a deploy that's refused, such as a 409 `deployment_in_progress`, saves no revision (#244). One deployment of a stack is queued or running at a time (409 `deployment_in_progress`), and a project with one can't be deleted. `docker stack deploy` runs with `--prune`, which removes the services that the file no longer has, and `--detach=false`, after which the worker waits until the services' updates have rolled on every node, which `--detach=false` alone doesn't wait for with a global service (DEP-08), and says each change of an update's state, such as `hello_web: updating` and `hello_web: completed`. So a deploy succeeds once its services have converged on every node, fails with `docker_error` when an update pauses or rolls back, and fails at its timeout, 900 s unless `timeout_seconds` says otherwise, with the services still updating in its output. A changed config gets a new name, so the services roll to it, and the deploy then removes the stack's objects of older revisions, but those that a service's previous spec uses, which a rollback goes back to: a later deploy removes them. A failed deployment's output ends with `[mylab] failed: <code>: <message>`: `deploy_failed` with docker stack deploy's exit status, `worker_disconnected` when the worker's connection drops, whose outcome is then unknown, `timeout`, and the others that the API documents. `POST …/deployments/$DEPLOY/cancel` stops a deploy, which may leave the stack partly updated. A master that restarts during a deploy fails it with `master_restarted`.

To take `hello` out of the cluster, undeploy it, with its name as the confirmation. The removal is a deployment too, with the action `remove` and no revision, which you follow as a deploy: vm-1's worker removes what has the stack's label, the services, then the networks, waiting while they still have endpoints, then the configs and secrets, and says each step. Once it has succeeded, the stack's definition may be deleted, with its history:

```sh
REMOVAL=$(curl -sS localhost:8080/api/v1/projects/$PROJECT/stacks/$STACK/undeploy -X POST \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' -d '{"confirm": "hello"}' | jq -r .id)
curl -sSN localhost:8080/api/v1/projects/$PROJECT/deployments/$REMOVAL/output -H "Authorization: Bearer $TOKEN" \
  -o /dev/null                                                          # returns once the removal has ended
curl -sS "localhost:8080/api/v1/projects/$PROJECT/deployments/$REMOVAL/output?format=text" \
  -H "Authorization: Bearer $TOKEN"     # Removing service hello_web, network hello_default, config ..., secret ...
docker compose -f dev/compose.yaml exec vm-1 docker stack ls       # no hello
curl -sS localhost:8080/api/v1/projects/$PROJECT/stacks/$STACK -X DELETE -H "Authorization: Bearer $TOKEN" \
  -o /dev/null -w '%{http_code}\n'                                     # 204
```

A `confirm` that isn't the stack's name is a 422 `confirmation_mismatch`, and creates nothing. A removal takes 300 s at most, unless `timeout_seconds` says otherwise; one that reaches it fails, and its output lists what's left. External networks, configs and secrets, which have no stack label, and volumes, stay, as `docker stack rm` leaves them. A stack with nothing in the cluster is removed at once. When the cluster is gone for good, `{"confirm": "hello", "forget": true}` records a removal without contacting any worker, so that the definition may be deleted: nothing is removed from the cluster.

The live views of the cluster answer from a manager's worker, at the time of the request. Create `hello` again, with revision 4's content and a second service, `ticker`, on the lab's busybox, which mounts the `db_password` secret, prints it once, and then the time every second, and deploy it. Then ask for the cluster's health, its nodes, each mapped to its server through the labels that `swarm-cluster` gave it, its stacks, each with its definition and health, and `hello_web`'s tasks:

```sh
V5=$'services:\n  web:\n    image: registry:5000/whoami\n    ports: ["8000:80"]\n    configs:\n      - source: greeting\n        target: /greeting.txt\n    secrets: [db_password]\n  ticker:\n    image: registry:5000/busybox\n    secrets: [db_password]\n    command: ["sh", "-c", "cat /run/secrets/db_password; while true; do date; sleep 1; done"]\nconfigs:\n  greeting:\n    content: "${APP_GREETING}\\n"\nsecrets:\n  db_password:\n    environment: DB_PASSWORD\n'
STACK=$(jq -n --arg c "$V5" '{name: "hello", content: $c}' | curl -sS localhost:8080/api/v1/projects/$PROJECT/stacks \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' -d @- | jq -r .id)
DEPLOY=$(curl -sS localhost:8080/api/v1/projects/$PROJECT/stacks/$STACK/deployments -X POST \
  -H "Authorization: Bearer $TOKEN" | jq -r .id)
curl -sSN localhost:8080/api/v1/projects/$PROJECT/deployments/$DEPLOY/output -H "Authorization: Bearer $TOKEN" -o /dev/null
curl -sS localhost:8080/api/v1/projects/$PROJECT/cluster -H "Authorization: Bearer $TOKEN" \
  | jq -c '{nodes, managers, leader: .leader.hostname, quorum, source: .source.server_name}'
                    # 3 ready nodes, 1 reachable manager, vm-1, true, from vm-1's worker
curl -sS localhost:8080/api/v1/projects/$PROJECT/cluster/nodes -H "Authorization: Bearer $TOKEN" \
  | jq -c '.items[] | {hostname, role, server: .server.name, worker: .worker.connected}'   # each VM, its server
curl -sS localhost:8080/api/v1/projects/$PROJECT/cluster/stacks -H "Authorization: Bearer $TOKEN" \
  | jq -c '.items[] | {name, definition: .definition.name, health, replicas}'             # hello, ok, 2 of 2
WEB=$(curl -sS "localhost:8080/api/v1/projects/$PROJECT/services?stack=hello" -H "Authorization: Bearer $TOKEN" \
  | jq -r '.items[] | select(.name == "hello_web") | .id')
curl -sS localhost:8080/api/v1/projects/$PROJECT/services/$WEB/tasks -H "Authorization: Bearer $TOKEN" \
  | jq -c '.items[] | {slot, node_hostname, state}'
```

Each answer says when the worker answered (`observed_at`) and which one (`source`), and identical requests within 2 s share one answer: nothing is stored. Scale `hello_web` on vm-1, outside mylab, and the service's view shows it without a deploy. Then stop vm-1's worker, the only manager's: the views answer 503 `cluster_unavailable`, at once, and never what a stopped worker last said. Start it again:

```sh
docker compose -f dev/compose.yaml exec vm-1 docker service scale hello_web=3
sleep 3
curl -sS localhost:8080/api/v1/projects/$PROJECT/services/$WEB -H "Authorization: Bearer $TOKEN" \
  | jq -c '{replicas, health, env_names}'                               # desired 3; the names, never the values
docker compose -f dev/compose.yaml exec vm-1 systemctl stop mylab-worker
sleep 3
curl -sS localhost:8080/api/v1/projects/$PROJECT/cluster -H "Authorization: Bearer $TOKEN" | jq -c '{status, code}'
                                                                        # 503, cluster_unavailable
docker compose -f dev/compose.yaml exec vm-1 systemctl start mylab-worker
```

A service's image digest is the `sha256:…` that its spec pins, which `docker stack deploy` resolved from the registry: the same as `docker service inspect` shows after the image's `@`. For a multi-platform image, it's the index's, the digest that the registry lists for the tag, and the one that `docker pull <image>@<digest>` takes. The detail adds the previous spec's image and digest, what `docker service rollback` would return to, and each task has the digest that its container was created from. A worker older than MON-04 sends none of them, and they're null:

```sh
curl -sS localhost:8080/api/v1/projects/$PROJECT/services/$WEB -H "Authorization: Bearer $TOKEN" \
  | jq -c '{image, image_digest, previous_image, previous_image_digest}'
docker compose -f dev/compose.yaml exec vm-1 docker service inspect hello_web \
  --format '{{.Spec.TaskTemplate.ContainerSpec.Image}}'      # registry:5000/whoami:latest@sha256:…, the same digest
curl -sS localhost:8080/api/v1/projects/$PROJECT/services/$WEB/tasks -H "Authorization: Bearer $TOKEN" \
  | jq -c '.items[] | {slot, image_digest}'                  # the same digest, while no update rolls
```

A service created with `docker service create --no-resolve-image`, or deployed while the registry couldn't be reached, runs its tag as it is, and its `image_digest` is null.

The lists of services say which ports each service publishes, and which networks it's on, as its detail does, so one call shows which ports of the cluster are taken. `hello_web` publishes port 8000, and `hello_ticker` none, an empty list:

```sh
curl -sS localhost:8080/api/v1/projects/$PROJECT/services -H "Authorization: Bearer $TOKEN" \
  | jq -c '.items[] | {name, ports, networks}'
          # {"name":"hello_web","ports":[{"protocol":"tcp","target_port":80,"published_port":8000,"publish_mode":"ingress"}],"networks":["hello_default"]}
curl -sS localhost:8080/api/v1/projects/$PROJECT/services/$WEB -H "Authorization: Bearer $TOKEN" \
  | jq -c '{name, ports, networks}'                          # the same
```

A worker older than MON-05 leaves both out of the lists, and they're null there, which is unknown, not none. The detail still has them. The lab's workers follow the source: the master's build lands a new worker, which each VM installs and restarts ([Hot reload](#hot-reload)).

A service is named by its Swarm ID: a name or a prefix of an ID is a 404 `service_not_found`. A stack's health is its worst service's: `ok` when the desired tasks run, `degraded` when some do, `down` when none does, `scaled_to_zero` when none is desired, `job` for a job, and `empty` for a stack of which only networks, configs or secrets are left. A manager that doesn't answer within 10 s is a 504 `worker_timeout`.

The project's overview is a stream of the same, every 5 s: the cluster's health, its services and stacks counted by health, those that need attention, and every worker with its vitals. One poller per project builds it, for every page that follows it. Follow it, stop vm-1's worker, and within two snapshots it says `unavailable`, with no numbers for the cluster, rather than the last ones it had; the workers are still there, from their connections:

```sh
curl -sSN localhost:8080/api/v1/projects/$PROJECT/monitoring -H "Authorization: Bearer $TOKEN" \
  | grep --line-buffered '^data:' | cut -c7- | jq -c '{cluster: .cluster.status, services, attention_total, capacity}' &
sleep 6
docker compose -f dev/compose.yaml exec vm-1 systemctl stop mylab-worker
sleep 12                                # {"cluster":"unavailable","services":null,...}
docker compose -f dev/compose.yaml exec vm-1 systemctl start mylab-worker
sleep 6; kill %1                        # available again
```

A follower without `workers.read` in the project gets `workers` and `capacity` as null. The overview is built in memory, and dropped once its last follower leaves: nothing is stored.

A service's logs stream from a manager's worker, masked with the project's secrets and the platform's, and nothing of them is stored. Follow `hello_ticker`'s: its first line, where it printed the secret file, shows `[masked:DB_PASSWORD]`, and then a line comes every second. Then download the last hour as text:

```sh
TICKER=$(curl -sS "localhost:8080/api/v1/projects/$PROJECT/services?stack=hello" -H "Authorization: Bearer $TOKEN" \
  | jq -r '.items[] | select(.name == "hello_ticker") | .id')
curl -sSN "localhost:8080/api/v1/projects/$PROJECT/services/$TICKER/logs?tail=10000" -H "Authorization: Bearer $TOKEN" \
  | grep --line-buffered '^data:' | cut -c7- | jq -r '.lines[]?.text' | head -1
                                        # [masked:DB_PASSWORD]Tue Dec  8 17:17:10 UTC 2026
curl -sSN "localhost:8080/api/v1/projects/$PROJECT/services/$TICKER/logs?tail=0" -H "Authorization: Bearer $TOKEN" \
  | grep --line-buffered '^data:' | cut -c7- | jq -r '.lines[]?.text' &
sleep 5; kill %1                        # a line a second
curl -sS "localhost:8080/api/v1/projects/$PROJECT/services/$TICKER/logs/download?since=1h" \
  -H "Authorization: Bearer $TOKEN" -o ticker.log
head -1 ticker.log; rm ticker.log       # <ts> stdout <task_id> [masked:DB_PASSWORD]Tue Dec  8 17:17:10 UTC 2026
```

Each `lines` event's ID is the time of its last line, so a client that reconnects with `Last-Event-ID` resumes from there: lines of exactly that time may repeat, and none is skipped. `?tail=` (200 by default), `?since=` and `?until=` (an RFC 3339 time, or a duration ago, such as `1h`) and `?stream=stdout` narrow the lines; `?follow=false` ends with `end`, `completed`, once they're sent, and a followed stream ends after 4 h. A client that stops reading is dropped after 30 s, and the worker's stream with it. A user may have 5 log streams open at once, live and downloads together: a 6th is a 429 `stream_limit_reached`. A download stops at `MYLAB_LOG_DOWNLOAD_MAX_BYTES`, 256 MiB, with `[output truncated: 268435456 byte limit]`. With vm-1's worker stopped, both answer 503 `cluster_unavailable`, before any byte. `viewer` lacks `logs.read`, since logs can hold what the other views don't show; `operator` has it.

Define a variable once for every project: a platform variable, secret or not. Only `admin` may (`platform_variables.manage`). Every project can use it wherever its own variables work, with the same syntax, and the members who hold `variables.read` see it in their project:

```sh
curl -sS localhost:8080/api/v1/platform-variables -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' -d '{"name": "SMTP_HOST", "value": "smtp.lab.test"}'   # 201, "version": 1, no value
openssl rand -base64 24 | jq -R '{name: "PROVIDER_TOKEN", value: ., secret: true}' \
  | curl -sS localhost:8080/api/v1/platform-variables -H "Authorization: Bearer $TOKEN" \
    -H 'Content-Type: application/json' -d @-                     # 201, "secret": true
platform_variables() {
  curl -sS "localhost:8080/api/v1/projects/$PROJECT/platform-variables?include_values=true" \
    -H "Authorization: Bearer $TOKEN" | jq -c '.items[] | {name, value, overridden}'
}
platform_variables                      # PROVIDER_TOKEN, without its value, and SMTP_HOST; neither is overridden
```

Use both in a run, and in the stack `mailer`, where the secret one is a Swarm secret. `variables_used` says that they're the platform's, and the output and the logs mask the secret one:

```sh
MAILER=$'- hosts: all\n  tasks:\n    - ansible.builtin.debug:\n        msg: "{{ mylab_vars.SMTP_HOST }} {{ mylab_vars.PROVIDER_TOKEN }}"\n'
MAILER_PLAYBOOK=$(jq -n --arg content "$MAILER" '{name: "mailer", content: $content}' \
  | curl -sS localhost:8080/api/v1/projects/$PROJECT/playbooks -H "Authorization: Bearer $TOKEN" \
    -H 'Content-Type: application/json' -d @- | jq -r .id)
MAILER=$'services:\n  app:\n    image: registry:5000/busybox\n    environment:\n      SMTP_HOST: ${SMTP_HOST:-localhost}\n    secrets: [provider_token]\n    command: ["sh", "-c", "echo $$SMTP_HOST $$(cat /run/secrets/provider_token); sleep 86400"]\n    stop_grace_period: 1s\nsecrets:\n  provider_token:\n    environment: PROVIDER_TOKEN\n'
MAILER_STACK=$(jq -n --arg content "$MAILER" '{name: "mailer", content: $content}' \
  | curl -sS localhost:8080/api/v1/projects/$PROJECT/stacks -H "Authorization: Bearer $TOKEN" \
    -H 'Content-Type: application/json' -d @- | jq -r .id)
run_mailer() {                          # runs the playbook, and prints its message and its variables
  local answer id
  answer=$(curl -sS localhost:8080/api/v1/projects/$PROJECT/playbook-runs -H "Authorization: Bearer $TOKEN" \
    -H 'Content-Type: application/json' -d "{\"playbook_id\": \"$MAILER_PLAYBOOK\"}")
  id=$(printf '%s' "$answer" | jq -r '.id // empty')
  if [ -z "$id" ]; then printf '%s' "$answer" | jq -c '{status, code, detail}'; return; fi
  curl -sSN localhost:8080/api/v1/projects/$PROJECT/playbook-runs/$id/output -H "Authorization: Bearer $TOKEN" -o /dev/null
  curl -sS "localhost:8080/api/v1/projects/$PROJECT/playbook-runs/$id/output?format=text" \
    -H "Authorization: Bearer $TOKEN" | grep '"msg"'
  curl -sS localhost:8080/api/v1/projects/$PROJECT/playbook-runs/$id -H "Authorization: Bearer $TOKEN" \
    | jq -c '.variables_used[]'
}
deploy_mailer() {                       # deploys the stack, and prints the deployment's variables
  local answer id
  answer=$(curl -sS localhost:8080/api/v1/projects/$PROJECT/stacks/$MAILER_STACK/deployments -X POST \
    -H "Authorization: Bearer $TOKEN")
  id=$(printf '%s' "$answer" | jq -r '.id // empty')
  if [ -z "$id" ]; then printf '%s' "$answer" | jq -c '{status, code, detail}'; return; fi
  curl -sSN localhost:8080/api/v1/projects/$PROJECT/deployments/$id/output -H "Authorization: Bearer $TOKEN" -o /dev/null
  curl -sS localhost:8080/api/v1/projects/$PROJECT/deployments/$id -H "Authorization: Bearer $TOKEN" \
    | jq -c '.status, .variables_used[]'
}
logs_mailer() {                         # prints the newest line of the logs, which come task by task, not by time
  local id
  id=$(curl -sS "localhost:8080/api/v1/projects/$PROJECT/services?stack=mailer" -H "Authorization: Bearer $TOKEN" \
    | jq -r '.items[0].id')
  curl -sSN "localhost:8080/api/v1/projects/$PROJECT/services/$id/logs?follow=false" -H "Authorization: Bearer $TOKEN" \
    | grep '^data:' | cut -c7- | jq -rs 'map(.lines[]?) | max_by(.ts).text'
}
run_mailer                              # "smtp.lab.test [masked:PROVIDER_TOKEN]", and both with "scope":"platform"
deploy_mailer                           # "succeeded", and the same
logs_mailer                             # smtp.lab.test [masked:PROVIDER_TOKEN]
```

If a project has its own variable with the same name, the project's value wins, from its next run or deploy. A running service keeps what it was deployed with: here, until the stack is deployed again, after the project creates its own `SMTP_HOST`, and after it deletes it and the platform's changes:

```sh
curl -sS localhost:8080/api/v1/projects/$PROJECT/variables -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' -d '{"name": "SMTP_HOST", "value": "smtp.project.test"}'   # 201, not a 409
platform_variables                      # SMTP_HOST has "overridden":true
run_mailer                              # "smtp.project.test …", and SMTP_HOST has "scope":"project"
logs_mailer                             # still smtp.lab.test …
deploy_mailer; logs_mailer              # smtp.project.test …
curl -sS localhost:8080/api/v1/projects/$PROJECT/variables/SMTP_HOST -X DELETE -H "Authorization: Bearer $TOKEN"
curl -sS localhost:8080/api/v1/platform-variables/SMTP_HOST -X PATCH -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' -d '{"value": "smtp2.lab.test"}'   # "version": 2
logs_mailer                             # still smtp.project.test …
deploy_mailer; logs_mailer              # smtp2.lab.test …, and SMTP_HOST at version 2, with "scope":"platform"
```

Once a platform variable is deleted, the runs and the deploys that need it are refused, in every project that has none of its own with that name. A reference with a default, such as the stack's `${SMTP_HOST:-localhost}`, doesn't need it:

```sh
curl -sS localhost:8080/api/v1/platform-variables/SMTP_HOST -X DELETE -H "Authorization: Bearer $TOKEN"        # 204
run_mailer                              # 422 variables_missing: neither the project nor the platform has the variable SMTP_HOST
deploy_mailer; logs_mailer              # localhost [masked:PROVIDER_TOKEN]
curl -sS localhost:8080/api/v1/platform-variables/PROVIDER_TOKEN -X DELETE -H "Authorization: Bearer $TOKEN"   # 204
deploy_mailer                           # 422 variables_missing: PROVIDER_TOKEN
```

Platform variables have the rules and the codes of a project's, and the platform has up to 1,000 (422 `variable_limit_reached`). Anyone with `playbook_runs.execute` or `deployments.create` in any project can read every platform secret, so a secret that not all of them may read belongs in a project. Every project's output and logs mask every platform secret, even one that the project overrides. They mask the values that are stored now: once a secret changes or is deleted, a service that still runs with the old value can print it unmasked until it's redeployed. Take `mailer` out of the cluster again:

```sh
curl -sS localhost:8080/api/v1/projects/$PROJECT/stacks/$MAILER_STACK/undeploy -X POST -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' -d '{"confirm": "mailer"}' | jq -r .status   # queued
```

A container session runs a shell, or a single command, in a running container of a service, over a WebSocket, on the worker of the container's node. The example client `dev/tools/session-client` reads the token from a file, so that it stays out of the shell's history, and exits with the process's exit code. `hello_web`'s whoami image has no shell, so the shell runs in `hello_ticker`'s busybox: type `hostname`, then `exit 3`, and the client exits with 3. Then run `cat /etc/hostname` as a single command, without a TTY:

```sh
umask 077; printf '%s' "$TOKEN" > token
go run ./dev/tools/session-client --url http://localhost:8080 --token-file token --project $PROJECT --service $TICKER
                                        # / # hostname
                                        # 9eb0411cac3c
                                        # / # exit 3
echo $?                                 # 3
go run ./dev/tools/session-client --url http://localhost:8080 --token-file token --project $PROJECT \
  --service $TICKER --tty=false -- cat /etc/hostname
```

Open another session, and from a second terminal list the sessions and end it: the first terminal's client says `the session ended: terminated`. A session holds who opened it, in which container, when, how it ended, and how many bytes went in and out: never what was typed or printed, and the command only by its program.

```sh
go run ./dev/tools/session-client --url http://localhost:8080 --token-file token --project $PROJECT --service $TICKER
# in a second terminal:
SESSION=$(curl -sS "localhost:8080/api/v1/projects/$PROJECT/container-sessions?status=active" \
  -H "Authorization: Bearer $TOKEN" | jq -r '.items[0].id')
curl -sS -X DELETE localhost:8080/api/v1/projects/$PROJECT/container-sessions/$SESSION -H "Authorization: Bearer $TOKEN" \
  -w '%{http_code}\n'                  # 204
curl -sS "localhost:8080/api/v1/projects/$PROJECT/container-sessions?limit=3" -H "Authorization: Bearer $TOKEN" \
  | jq -c '.items[] | {program, end_reason, exit_code, bytes_in, bytes_out}'
rm token
```

In the web UI (DESIGN §13), a service's drawer, under Monitoring › Cluster › Services, links to a terminal in the service's container, Terminal, and in each running task's: open `hello_ticker.1`'s, type `hostname`, resize the window and type `stty size`, then `exit 3`, and the page says that the process exited with code 3. Its Command field runs a single command, such as `sh -c 'ls --color=always /'`. Monitoring › Container sessions lists the sessions, everyone's for `container_sessions.manage`, and End ends one, whose terminal then says that it was ended from the list. The terminal's WebSocket goes to the UI, which refuses one from another origin with a 403, and relays it to the API with the session's token.

A session without input for 15 minutes ends with `idle_timeout`, even while its process prints, and one of 4 hours with `max_duration` (`MYLAB_CONTAINER_SESSION_IDLE_TIMEOUT`, `MYLAB_CONTAINER_SESSION_MAX_DURATION`). Stopping the worker of the container's node ends it with `worker_disconnected`, and a task whose node has no connected worker is a 503 `worker_unavailable`. A user may have 5 active sessions, across projects: a 6th is a 429 `session_limit_reached`. `container_sessions.create` is root-equivalent: `viewer` lacks it, and its denial is audited; `operator` has it. Closing a session hangs up a TTY, which ends shells, but Docker can't stop an exec: a process that ignores the hangup runs on, which the worker logs.

A service's webhook (DEP-07) updates it when its image is pushed again under the same tag: a registry, or a CI job, POSTs to its URL, which holds a secret `mlh_` token, shown once. Create one for `hello_web`, keep its URL in a file, push a new image under `hello_web`'s tag, `registry:5000/whoami:latest`, from vm-1, and call the URL with an empty body, as a CI job would:

```sh
curl -sS -X POST localhost:8080/api/v1/projects/$PROJECT/services/hello_web/webhook/token \
  -H "Authorization: Bearer $TOKEN" | jq -r .url > webhook-url        # 201: shown this once
docker compose -f dev/compose.yaml exec -T vm-1 docker login registry:5000 -u lab --password-stdin < dev/.secrets/registry-password
printf 'FROM registry:5000/whoami:latest\nLABEL lab.rebuilt=1\n' \
  | docker compose -f dev/compose.yaml exec -T vm-1 docker build -q -t registry:5000/whoami:latest -
docker compose -f dev/compose.yaml exec -T vm-1 docker push -q registry:5000/whoami:latest
curl -sS -X POST "$(cat webhook-url)"           # 202 {"outcome":"started","deployment_id":...}
```

The refresh is a deployment of `hello`, with the action `refresh`, `service_name` `hello_web` and the trigger `webhook`, by `system`: its output's last line names the image's digest before and after, `hello_web`'s tasks restart on the new digest, and `hello_ticker`'s don't. Calling the URL again, without a new push, ends `unchanged`, and restarts nothing. A Harbor-shaped body refreshes only when its pushed image is the service's, and a push of another image is `ignored`, with both images in `reason`:

```sh
curl -sS -X POST "$(cat webhook-url)"           # 202 started; its output ends "hello_web: unchanged: ..."
curl -sS -X POST "$(cat webhook-url)" -H 'Content-Type: application/json' -d '{"type":"PUSH_ARTIFACT",
  "occur_at":1680501893,"operator":"admin","event_data":{"resources":[{"tag":"latest",
  "resource_url":"registry:5000/whoami:latest"}],"repository":{"name":"whoami","namespace":"library"}}}'
                                                # started: the service's own image
curl -sS -X POST "$(cat webhook-url)" -H 'Content-Type: application/json' -d '{"type":"PUSH_ARTIFACT",
  "occur_at":1680501893,"operator":"admin","event_data":{"resources":[{"tag":"latest",
  "resource_url":"registry:5000/busybox:latest"}]}}'   # ignored: another image
curl -sS localhost:8080/api/v1/projects/$PROJECT/services/hello_web/webhook -H "Authorization: Bearer $TOKEN" \
  | jq -c .token                                # its last use and outcome: never the URL
```

While another deployment of the stack runs, a trigger answers `queued`, and the refresh runs once it ends; the triggers that come meanwhile join it. `POST …/services/hello_web/refresh` is the same refresh with the caller's own credential, the trigger `api`. Rotating the webhook, with the same POST to `…/webhook/token`, makes the old URL a 404 `webhook_not_found` at once, as is a revoked one's (`DELETE …/webhook/token`), or another service's token. The master's log names the route, never the token. Creating a webhook needs `webhooks.manage` and `deployments.create`; `maintainer` has both in a new installation, `operator` and `viewer` don't. Afterwards, put the original image back under the tag, deploy `hello` again, revoke the webhook and remove the file:

```sh
curl -sS -X DELETE localhost:8080/api/v1/projects/$PROJECT/services/hello_web/webhook/token \
  -H "Authorization: Bearer $TOKEN" -w '%{http_code}\n'   # 204
docker compose -f dev/compose.yaml exec -T vm-1 docker logout registry:5000
rm webhook-url
```

### A connected Kubernetes cluster

A project's Kubernetes cluster may exist already, made with kubeadm or RKE2,
or run by VKS or a cloud (K8S-11): its admin connects it with `labctl
cluster connect`, and mylab's workers run inside it, as a StatefulSet.
`make lab-ext-k8s` starts such a cluster, `ext-k8s`, k3s's own image, which
the lab doesn't form, without an ingress controller or metrics-server, as a
kubeadm cluster has none. It also:

- builds the worker's image, `mylab-worker:<the served worker's VERSION>`, which
  `make worker-image` builds too, and loads it into `ext-k8s`'s containerd,
  since no registry has it; the lab's master names it
  (`MYLAB_WORKER_IMAGE: mylab-worker`). Its kubelet never garbage-collects
  images: once Docker's disk is 85% full, it would delete that one while no
  pod runs it;
- lets `ext-k8s`'s pods resolve `master`, the host of the lab master's
  `MYLAB_WORKER_URL`, with a CoreDNS server block of its own, as a
  customer's DNS would (`LAB_MASTER` and `LAB_WORKER_HOST` name another
  master);
- writes the admin's kubeconfig, `dev/.secrets/ext-admin.yaml`, whose API
  server is `https://127.0.0.1:6444`.

Then, as the cluster's admin, with the lab's labctl:

```sh
make lab-ext-k8s
labctl project create ext --cluster-type kubernetes --cluster-source connected
labctl cluster connect --project ext --kubeconfig dev/.secrets/ext-admin.yaml
labctl worker list --project ext                  # mylab-worker-0 and -1, connected, in_cluster
labctl node list --project ext                    # ext-k8s, without a server or vitals
labctl registry create lab --url http://registry:5000 --username lab \
  --password-file dev/.secrets/registry-password --project ext
labctl namespace create shop --project ext
labctl resource apply -f dev/k8s/whoami.yaml --deploy --follow --project ext
labctl inventory --project ext                    # metrics_unavailable, and the workers inside the cluster
labctl cluster disconnect --project ext --kubeconfig dev/.secrets/ext-admin.yaml
docker compose -f dev/compose.yaml exec ext-k8s kubectl get namespaces   # mylab-system is gone, shop stays
```

`labctl cluster connect --output yaml` prints the manifests instead, with the
join token. Running it again changes nothing but the worker's version, after
an upgrade, and its read role. The guide, `docs/site/guides/connect-a-cluster.md`,
says the rest.

### The command-line client

The lab's master serves `labctl` as a production one does, to anyone: the one that its build lands, for linux on the lab's architecture, which the client runs ([Hot reload](#hot-reload)). For your machine's, `make build` builds `bin/labctl`, and `make cli-binaries` every platform's into `dist/cli/`.

```sh
curl -fsS -o /tmp/labctl -D - localhost:8080/api/v1/cli/downloads/linux/arm64             # its ETag is its SHA-256; linux/amd64 on an Intel machine
curl -fsS localhost:8080/api/v1/cli/downloads/linux/arm64/sha256                          # <hex>  labctl
curl -sS localhost:8080/api/v1/cli/downloads/freebsd/amd64                                # 404 platform_unsupported
curl -fsS localhost:8080/version | jq .cli_version
```

`labctl` does all of this from a terminal ([Command line](../docs/site/cli/install.md), in the served docs). `make build` builds it for your machine, and it logs in to the lab through the web UI: the browser opens, you sign in as the admin, and approve the login.

```sh
make build
bin/labctl login http://localhost:8080   # approve it in the browser
bin/labctl auth status
bin/labctl project use Platform          # your project's name
```

Get the project's inventory: the three VMs with their workers and nodes, the latest runs of `swarm-cluster` and `worker-install`, and `hello` with its services, images, replicas and ports. Its Attention section says None while everything is as it should be:

```sh
bin/labctl inventory
bin/labctl inventory -o json | jq -c '.attention.items'          # []
```

Stop vm-1's worker, the only manager's, and get it again. It still answers. Attention now has `worker_disconnected`, with the command that installs the worker again, and `cluster_unavailable`; the cluster, the nodes and the services are `unavailable`, never what they were before; and everything that the master stores is still there:

```sh
docker compose -f dev/compose.yaml exec vm-1 systemctl stop mylab-worker
sleep 3
bin/labctl inventory | sed -n '/^## Attention/,/^## Servers/p'
bin/labctl inventory -o json | jq -c '{cluster: .cluster.status, error: .cluster.error.code, servers: .servers.total}'
                                         # {"cluster":"unavailable","error":"cluster_unavailable","servers":3}
docker compose -f dev/compose.yaml exec vm-1 systemctl start mylab-worker
```

Then deploy a stack from a file, with the images that `make lab-seed` pushed. The stack is called after the file's directory:

```sh
mkdir -p /tmp/cli-demo && cat >/tmp/cli-demo/compose.yaml <<'YAML'
services:
  web:
    image: registry:5000/whoami:latest
    ports: ["8058:80"]
  box:
    image: registry:5000/busybox:latest
    command: [sh, -c, 'while true; do date; sleep 1; done']
YAML
bin/labctl stack apply -f /tmp/cli-demo/compose.yaml --deploy --follow; echo "exit $?"   # 0
bin/labctl revision list cli-demo                    # source cli
bin/labctl deployment list cli-demo                  # trigger cli
bin/labctl logs cli-demo_box --tail 5
bin/labctl logs cli-demo_box --follow                # until Ctrl-C
bin/labctl exec cli-demo_box -- sh -c 'exit 7'; echo "exit $?"                           # 7
```

`exec` needs the worker of the node that the task runs on.

What goes wrong has an exit code too. A service whose command fails at once fails its deployment, and Ctrl-C cancels one:

```sh
sed -i.bak 's/while true; do date; sleep 1; done/exit 1/' /tmp/cli-demo/compose.yaml
bin/labctl stack apply -f /tmp/cli-demo/compose.yaml --deploy --follow; echo "exit $?"   # 1
mv /tmp/cli-demo/compose.yaml.bak /tmp/cli-demo/compose.yaml
bin/labctl stack apply -f /tmp/cli-demo/compose.yaml --deploy --follow --cancel-on-interrupt   # press Ctrl-C: 2
```

Clean up, and log out. After a cancel, wait about 10 seconds first: the worker still stops the cancelled deploy, and refuses another of the stack until it has (`docker_error: conflict`). The session also shows on your account page, where revoking it has the same effect:

```sh
bin/labctl stack undeploy cli-demo --confirm cli-demo --follow
bin/labctl stack delete cli-demo
bin/labctl logout
bin/labctl project list; echo "exit $?"              # says to log in: 3
```

`make e2e` runs this scenario, and the rest of what the platform does, with the logins approved through the API: [the end-to-end suite](#the-end-to-end-suite).

### GitOps

The lab's Forgejo stands in for the company's forge (GIT-01): the master follows a repository of it, and bindings map its folders to the platform and to projects. Make its user once, with a token for its API, and a repository, here a copy of one of yours with Markdown in `docs/`:

```sh
docker compose -f dev/compose.yaml up -d forgejo
docker compose -f dev/compose.yaml exec forgejo forgejo admin user create --admin --username lab \
  --password lab-forgejo-1 --email lab@mylab.test --must-change-password=false
FJ=$(docker compose -f dev/compose.yaml exec forgejo forgejo admin user generate-access-token \
  --username lab --token-name lab-$(date +%s) --scopes all --raw)
curl -fsS -H "Authorization: token $FJ" -H 'Content-Type: application/json' \
  -d '{"name":"infra","private":true,"default_branch":"main"}' http://localhost:3300/api/v1/user/repos >/dev/null
git -C <your repository> push http://lab:lab-forgejo-1@localhost:3300/lab/infra.git HEAD:main
```

Connect it from the master, over SSH, add its deploy key on Forgejo, and bind a project's folder. The first sync pins Forgejo's host key:

```sh
labctl git repo create --url ssh://git@forgejo:2222/lab/infra.git -o json > /tmp/repo.json
jq '{title: "mylab", key: .deploy_key, read_only: true}' /tmp/repo.json | curl -fsS -H "Authorization: token $FJ" \
  -H 'Content-Type: application/json' -d @- http://localhost:3300/api/v1/repos/lab/infra/keys >/dev/null
labctl git binding create --repo infra --project web              # projects/web/
labctl git binding get -o json | jq '{status, last_commit, file_count, errors}'
labctl git binding files
labctl git repo get infra                                          # the host key that the first sync pinned
```

A webhook syncs each push within seconds: Forgejo reaches the master at `http://master:8080`, not the `localhost:8080` of the repository's `webhook_url`, so give it that path on the master's name, with the secret that the creation showed:

```sh
jq --arg u "http://master:8080/api/v1/git/hooks/$(jq -r .id /tmp/repo.json)" \
  '{type: "forgejo", active: true, events: ["push"], config: {url: $u, content_type: "json", secret: .webhook_secret}}' \
  /tmp/repo.json | curl -fsS -H "Authorization: token $FJ" -H 'Content-Type: application/json' -d @- \
  http://localhost:3300/api/v1/repos/lab/infra/hooks >/dev/null
labctl git delivery list infra                                     # each push: accepted, sync_requested
```

Without a webhook, a poll asks for the branch's head every 5 minutes (`--poll-interval-seconds` on create or update, 0 for never), and `labctl git repo sync infra` syncs at once.

### The docs

The master serves its docs, rendered from the Markdown of [`docs/site/`](../docs/site), to anyone, at [localhost:8080/docs](http://localhost:8080/docs) (UI-36) and through the API (DOC-01): the versions, each version's navigation, its pages, as HTML for the web UI or as Markdown for an agent, their images, and search. Until the docs are written, `docs/site/` has a placeholder index:

```sh
curl -fsS localhost:8080/api/v1/docs/versions | jq -c '.items'                        # [{"slug":"current","version":"0.0.0-dev",…}]
curl -fsS localhost:8080/api/v1/docs/current/nav | jq -c '.sections[].title'
curl -fsS localhost:8080/api/v1/docs/current/pages/index | jq -r '.title, .html'
curl -fsS -H 'Accept: text/markdown' localhost:8080/api/v1/docs/current/pages/index    # the Markdown, with this lab's URL
curl -fsS 'localhost:8080/api/v1/docs/current/search?q=writ' | jq -c '.items[] | {path, heading, snippet}'
curl -fsS -o /dev/null -D - localhost:8080/api/v1/docs/current/nav | grep -i etag       # If-None-Match with it: 304
```

`MYLAB_DOCS_FIXTURES=1 make lab-up` serves the docs' test fixtures instead, at `/docs` too, [`internal/platform/docs/testdata/fixtures/`](../internal/platform/docs/testdata/fixtures), which use every feature of the format: the current version, and an earlier one, `0.1`, which lacks some of its pages. The master logs a warning that it serves them. `make lab-up` without it serves `docs/site/` again. Air rebuilds the master when a page changes, and a page that fails its checks takes its version out of the list, with an error in the log that names each problem's file and line: `go test ./docs/site/` shows the same.

```sh
curl -fsS localhost:8080/api/v1/docs/versions | jq -c '[.items[] | {slug, version}]'     # current, then 0.1 (0.1.4)
curl -fsS localhost:8080/api/v1/docs/current/pages/guides/deploy-a-stack | jq -r '.breadcrumbs, .previous, .next'
curl -fsS 'localhost:8080/api/v1/docs/current/search?q=deplo' | jq -r '.items[0].heading'   # Deploy
curl -fsS localhost:8080/api/v1/docs/0.1/pages/guides/platform-playbooks | jq -r .code     # docs_page_not_found
```

**The earlier releases' docs** (REL-04): an image carries, in `/usr/share/mylab/docs/` (`MYLAB_DOCS_DIR`), the docs of the newest patch of each earlier minor release, which `make docs-versions` takes from the release tags into `dist/docs/<X.Y>/`, each with its `VERSION`. The lab's master reads `/src/dist/docs`, the `dist/docs/` of the source that the lab follows, when it's there, and loads it when it starts: air doesn't watch `dist/`, so restart the master, and an image's build, which runs `make docs-versions` too, doesn't restart it. Today that's `0.1` (0.1.0). The lab's master is `0.0.0-dev`, so its earlier versions are newer than it, which doesn't matter for a check:

```sh
make docs-versions                                         # docs-versions: 0.1: the docs of v0.1.0
docker compose -f dev/compose.yaml restart master
docker compose -f dev/compose.yaml exec client labctl docs versions          # current, then 0.1  0.1.0
docker compose -f dev/compose.yaml exec client labctl docs index --version 0.1
curl -fsS localhost:8080/api/v1/docs/versions | jq -c '[.items[] | {slug, version, current}]'
```

A fake earlier version is a directory of its own there, with a `VERSION` of its line. One that fails its checks, or whose `VERSION` is wrong, is left out, with an ERROR in the log, and the master is ready all the same:

```sh
mkdir -p dist/docs/0.0
cp -R internal/platform/docs/testdata/fixtures/0.1/. dist/docs/0.0/
echo 0.0.9 > dist/docs/0.0/VERSION
docker compose -f dev/compose.yaml restart master                        # current, 0.1, then 0.0 (0.0.9)
printf '# Broken\n\n[Gone](gone.md)\n' > dist/docs/0.0/index.md
docker compose -f dev/compose.yaml restart master
docker compose -f dev/compose.yaml logs master | grep 'fail their checks'      # slug=0.0 … index.md:3: links to gone.md
rm -rf dist/docs
docker compose -f dev/compose.yaml restart master
```

## The end-to-end suite

`make e2e` runs the end-to-end suite (E2E-03), [`test/e2e/`](../test/e2e): a fresh deployment of `deploy/compose.yaml` on the platform image, in production mode, behind Caddy, with Mailpit, a registry and six systemd VMs, two of them without a container runtime, from [`test/e2e/compose.test.yaml`](../test/e2e/compose.test.yaml). A Go suite drives it through the `labctl` that the master serves, as a user does, from the admin's setup to the clean-up, and checks the results on the real Swarm. Every release tag runs the same on its candidate image ([`CONTRIBUTING.md`](../CONTRIBUTING.md#end-to-end-tests) says how a feature adds its tests). It doesn't use the lab: they run side by side, except that both publish Mailpit's API on port 8025 (set `E2E_MAIL_PORT` while the lab runs).

It needs Docker with Compose that runs privileged containers, Go, `openssl` and internet access, for the images, Docker's packages in the VMs' image, and the images that the registry is seeded with. A run takes about 16 minutes on an Apple silicon Mac, 931 s on 2026-12-14, and needs about 7 GB of memory. The Kubernetes path adds about 4 minutes of it (K8S-10): areas 25 and 26, k3s formed on vm-5 and vm-6, then the resources deployed, monitored, logged, refreshed and inventoried, take 115 s and 90 s, and its steps in areas 18 and 20 to 23, its permissions, isolation, restart, secrets and clean-up, about 40 s more. Area 27, `ext-k8s`, a connected cluster of k3s's own image (K8S-11), takes about a minute, 62 s, and `ext-k8s` about 700 MB of it. Every release tag's run (`release.yml`'s `e2e`) is the same `make e2e`, so it runs them too. A pull request's run has the areas that the change affects only ([`CONTRIBUTING.md`](../CONTRIBUTING.md#what-a-pull-request-runs-of-the-suite)).

| Target | What it does |
| --- | --- |
| `make e2e` | builds `mylab-platform:e2e` with the build information, starts the environment, runs the suite, and removes the environment, volumes included, unless `E2E_KEEP=1` |
| `make e2e-up` | builds the image, makes the suite's secrets, lays out the deployment, starts it, waits until every service is healthy, seeds the registry, and checks that the client gets 200 from `https://mylab.test/readyz`, trusting only the suite's CA |
| `make e2e-run` | runs the suite against the running environment: `E2E_RUN=<regexp>` picks the areas, such as `E2E_RUN=15` or `E2E_RUN='0[1-9]'`, which continue from what the earlier ones left. Alternatives need parentheses, `E2E_RUN='(0[1-9]|1[0-4]|25|26)'`: without them, Go splits the `|` across the whole test path |
| `make e2e-down` | removes the environment, volumes included, and `test/e2e/.work/` |
| `make e2e-affected` | prints the areas that a pull request of your branch would run, which files chose them, and what it would skip, without the environment. `BASE=<ref>` compares with another base than `origin/main` |
| `make e2e-drop-snapshot` | deletes the machine's snapshot of the environment after the setup areas, which only CI's `e2e` job takes ([`test/e2e/snapshot.sh`](../test/e2e/snapshot.sh)) |
| `make e2e-coverage` | the list half of the coverage step, without the environment: `coverage.yaml` lists exactly `bin/labctl`'s commands and `api/openapi.json`'s operations. `make check` runs it |

| Variable | Default | What it sets |
| --- | --- | --- |
| `E2E_IMAGE` | `mylab-platform:e2e` | the image under test. Another isn't built |
| `E2E_VERSION` | the build's version | the version that `/version` must report for the master, its worker binaries and `labctl` |
| `E2E_WORKER_IMAGE` | `mylab-worker:<version>` | the worker's image, which areas 27 and 40 run in `ext-k8s`; `none` builds and loads none, and goes without those areas |
| `E2E_HTTPS_PORT` | `8443` | Caddy's port on 127.0.0.1 |
| `E2E_MAIL_PORT` | `8025` | Mailpit's API on 127.0.0.1 |
| `E2E_NET` | `10.241.0` | the first three octets of the compose network's /24: the VMs are `.251` to `.254` |
| `E2E_RUN` | all | a regexp of the areas that `make e2e-run` runs |
| `E2E_KEEP` | | `1` keeps the environment after `make e2e`, for a look |
| `E2E_OUT` | `test/e2e/out` | where the recording goes |

**The environment** is the compose project `mylab-e2e`: `master`, `caddy` (as `mylab.test`), `mailpit`, `registry`, `vm-1` to `vm-6`, and `client`, where `labctl` runs, each of the suite's users with a `HOME` of their own, `/home/<user>`. vm-1 to vm-3 become project `e2e`'s cluster, and vm-4 is project `e2e-b`'s, never in a cluster. vm-5 and vm-6, at `.245` and `.246`, have no container runtime (WRK-08): area 14 installs a worker on vm-5 in `e2e-b`, gives vm-6 vm-5's machine ID to check that the master refuses one host's second worker, and takes both out of `e2e-b` again; area 25 forms `e2e-k8s`'s k3s cluster on them, vm-5 its control plane and vm-6 an agent, each with a cgroup namespace of its own and a volume for `/var/lib/rancher`. Nothing mounts the host's Docker socket, and every port is on 127.0.0.1. `test/e2e/.work/` holds the suite's own secrets, a CA, its certificates for `mylab.test` and `mailpit`, the registry's password and the master's KEK, and the deployment's directory, laid out by `deploy/layout.sh` as the smoke test's is, and `state.json`, what the areas leave for the next. To look around a running one:

```sh
e2e() { docker compose -p mylab-e2e --env-file test/e2e/.work/deploy/.env \
  -f test/e2e/.work/deploy/compose.yaml -f test/e2e/compose.test.yaml "$@"; }
curl --cacert test/e2e/.work/secrets/ca.crt --resolve mylab.test:8443:127.0.0.1 https://mylab.test:8443/version
e2e exec -e HOME=/home/maintainer client labctl auth status
e2e exec vm-1 docker stack ls
open http://127.0.0.1:8025                          # Mailpit: the invites and the sign-in links
```

**The recording** goes to `test/e2e/out/`, which git ignores: `labctl.jsonl`, every `labctl` call with its user, arguments, exit code, stdout and stderr, and stdin only by its length and SHA-256; `api.jsonl`, every API call of the harness's, without the secrets in their bodies; `go-test.log`; `version.json` and the image's `worker-SHA256SUMS` and `cli-SHA256SUMS`, which a release checks its pushed image against; and `caddy-access.log`, which the coverage step reads. After a failure, it also gets `compose.log`, the services' logs; `journal-vm-N.log`, each VM's journal of `mylab-worker` and `docker`; `ext-k8s.log`, area 27's cluster's node, pods and events, the workers' pods, described, with their logs, and the images that its containerd has; and `disk.log`, how full Docker's disk is, and what of Docker's fills it, which the end of every run also prints.

**The scenario's areas**, in order, each a subtest of `TestE2E` that checks at least one refusal: 1 install and platform, 2 setup and sign-in, 3 the account, 4 projects, 5 roles, 6 invites and users, 7 members, 8 SSH keys, 9 servers, 10 registries, 11 variables, 12 playbooks, 13 platform playbooks, 14 the cluster and workers, 25 a Kubernetes cluster that k3s-cluster forms, 26 its namespaces and resources, 27 a connected Kubernetes cluster, ext-k8s (K8S-11), 15 stacks and deployments, 16 services, logs and sessions, 17 webhooks, 18 permissions, 19 inventory and audit, 29 the alerts of a Swarm, 51 those of a Kubernetes project, 20 isolation, 21 restart, 50 the master without email, 22 no secret in what users see, 23 the clean-up, and 24 the coverage step. The suite stops at the first that fails.

## Troubleshooting

- **The lab's network collides with one you use.** Change `10.213.0` in `compose.yaml`: the subnet, `ip_range` and the VMs' `ipv4_address` lines, and the VMs' addresses in `scripts/lab.sh`. Then run `make lab-down` and `make lab-up`.
- **A port is taken.** Set `LAB_REGISTRY_PORT` to move the registry. The other ports are set in `compose.yaml`.
- **`bind source path does not exist` for a file in `dev/.secrets/`**, right after you deleted and recreated the directory: Docker Desktop's file sharing hasn't caught up yet. Run `make lab-up` again.
- **A VM isn't healthy.** `docker compose -f dev/compose.yaml exec vm-1 systemctl --failed` and `journalctl -b` show what failed. The VMs are privileged containers that run systemd and Docker Engine. `vm.Dockerfile` masks the units that need a real machine, or that would change the host's kernel.
