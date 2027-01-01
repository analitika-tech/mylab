---
title: Upgrade the master
description: Upgrade the master to a new release, and what to do after it.
---

Releases are on the repository's [releases page](https://github.com/analitika-tech/mylab/releases), with their notes: read those of every release since yours. One command [updates mylab](#update-with-the-script), with a backup first, and goes back by itself when the new version doesn't start. Or you do the same [by hand](#update-by-hand). Some things are [left to do after it](#after-an-update).

## Update with the script

Releases after 0.9.1 have `update.sh`, which updates an installation of 0.8.0 or later, whether the [installer](install.md) made it or you did, and in whatever directory it is. On the server, run it on its own, as root or as a user with `sudo`:

```sh
curl -fsSL https://github.com/analitika-tech/mylab/releases/latest/download/update.sh | sh
```

That updates to the newest stable release. Each release's script updates to that release, so for another one, take the script from its page, such as `https://github.com/analitika-tech/mylab/releases/download/v<version>/update.sh`. To read it first, download it without `| sh`, then run it with `sh update.sh`.

**It checks first, and changes nothing** until you've agreed: that mylab runs and is healthy, that the release is newer than what runs, that there's space on the disk, and that [no file that it replaces was edited](#a-file-that-you-edited). Then it shows the two versions and whether the release refuses your workers, and asks `Update now?`. It needs a terminal for that: over SSH with a command, use `ssh -t`.

**Then it updates:**

1. It pulls the new image, while mylab still runs.
2. It stops Caddy and the master. Playbook runs and deployments that are running get 30 seconds to finish, and are cancelled then. Your servers, stacks and clusters keep running.
3. It makes a [backup](backup.md#the-backups-of-an-update), which nothing can change any more, since the master is stopped.
4. It puts the release's files in place, and its version in `.env`. Of `.env`, it changes nothing else, but for `MYLAB_IMAGE` when it names a build, such as `mylab-platform`. Your own compose files and `secrets/` stay as they are.
5. It starts the master, which migrates its database, and waits until it's healthy, and answers with the new version.
6. Only then does it start Caddy, and check `https://<domain>`, if that worked before.

mylab is down for a minute or so, longer with a large database.

### When the update fails

**It goes back by itself:** when the new version stops, isn't ready within 10 minutes, or doesn't answer through Caddy as it did before, the script puts the files and the database of the backup back, starts the old version, and checks it in the same way. It says why, and keeps the log of the failed version in the backup's directory, as `log`.

Nothing that you or your workers did is lost, since nobody reaches mylab until the new version is healthy. What the new version did by itself in those seconds is forgotten: a [job](../provisioning/jobs.md) that came due may have run without a trace, and an email may come twice. Only when Caddy itself is what fails, or when a proxy of your own reaches the master without Caddy, can someone have used the new version for up to a minute.

**When it's interrupted:**

| When | What happens |
|---|---|
| Ctrl-C, or a lost connection, before it stops mylab | nothing was changed |
| Ctrl-C, or a lost connection, after that, or someone kills the script | it goes back by itself, and finishes that even when nobody's connected |
| Ctrl-C once the new version is healthy | mylab is updated |
| The server goes down | mylab may stay down. Run the same command again: it first goes back to the old version, then ends, and you can start over |

[An update stops, or went back](troubleshooting.md#an-update-stops-or-went-back) has its messages.

### A file that you edited

An update replaces `compose.yaml`, `Caddyfile` and `compose.previous-kek.yaml` when the release has new ones. Your edit would be lost, so the script stops before it changes anything, and shows the difference. When the release doesn't change the file that you edited, yours stays, and the script says so.

Move the change to a file of your own, which updates never touch. In `compose.local.yaml`, set what you changed, such as another setting of the master, or a `Caddyfile` of your own:

```yaml
services:
  master:
    environment:
      MYLAB_LOG_LEVEL: debug
  caddy:
    volumes:
      - ./Caddyfile.local:/etc/caddy/Caddyfile:ro
```

For that `Caddyfile`, copy yours first, with `cp Caddyfile Caddyfile.local`. Name both compose files in `.env`:

```text
COMPOSE_FILE=compose.yaml:compose.local.yaml
```

Then put the file of the release that you run back, here `compose.yaml`, or `Caddyfile` in its place, and start mylab with your file:

```sh
version=$(sed -n 's/^MYLAB_VERSION=//p' .env)
curl -fsSLo compose.yaml "https://github.com/analitika-tech/mylab/raw/v$version/deploy/compose.yaml"
docker compose up -d
```

After that, run the update again.

### Go back

To go back after an update that worked, run the script with `--rollback`:

```sh
curl -fsSL https://github.com/analitika-tech/mylab/releases/latest/download/update.sh | sh -s -- --rollback
```

It goes back to the version before the last update, with the database and the files as they were then, `.env` included. It asks first, since **everything that changed in mylab since the update is lost:** projects, servers, stacks, users and settings. Mind two things:

- **Access:** whoever was removed since then, or whose token was revoked, gets back in. Remove them again.
- **Workers** that joined since then must be installed again, with `worker-install`. The others connect as before, also those that you've updated to the newer version already.

Your clusters themselves don't change: a stack that was deployed since then stays deployed, and mylab doesn't know it.

It makes a backup of what runs first, and comes back to that if the old version doesn't start. If you [replaced the key-encryption key](keys.md#rotating-the-kek) since the update, it needs the previous one: [A backup from before a rotation](keys.md#a-backup-from-before-a-rotation).

## Update by hand

These steps do what the script does, in the deployment's directory, `/opt/mylab` in the examples.

1. [Take a backup](backup.md), and keep copies of `.env` and of the files that the next step replaces.
2. Get the release's files. This replaces `compose.yaml`, `Caddyfile`, `compose.previous-kek.yaml` and `.env.example`, and adds the empty `smtp_password`, which `compose.yaml` mounts without a mail server: put your own edits back afterwards. Replace `X.Y.Z` by the release's version, without the `v`:

   ```sh
   curl -fsSLO "https://github.com/analitika-tech/mylab/releases/download/vX.Y.Z/mylab-deploy.tar.gz"
   tar -xzof mylab-deploy.tar.gz && rm mylab-deploy.tar.gz
   ```

3. Set the new version in `.env`, pull the image and start the master, which migrates its database:

   ```sh
   sed -i 's/^MYLAB_VERSION=.*/MYLAB_VERSION=X.Y.Z/' .env
   docker compose pull
   docker compose up -d
   ```

`docker compose ps` shows the master turn `healthy`, and its `/version` answers with the new version, as `"version":"X.Y.Z"`:

```sh
docker compose ps
curl -fsS "https://$(sed -n 's/^MYLAB_DOMAIN=//p' .env)/version"
```

**To go back by hand,** [restore the backup](backup.md#restoring) taken before the update, with the old version in `.env`, and the old files. The old version alone isn't enough: an older master can't read a database that a newer one migrated, and refuses to start.

A master that runs an image built from `main` upgrades to a release in the same way, once the release is newer than the build, as its `/version` shows: remove `MYLAB_IMAGE=mylab-platform` from `.env` too, so that Compose pulls the release's image.

## After an update

1. The migrations may give the seeded roles, `viewer`, `operator` and `maintainer`, the permissions that the release added to them, unless an admin took away what each one's counterpart is, such as `stacks.create` for `resources.create` ([Concepts](../getting-started/concepts.md)). See what each role holds with `labctl role get <role>`, or in the web UI's `/admin/roles`.

2. If you installed [Python packages](ansible.md) for playbooks, and the master's log says that they're missing, as `docker compose logs master | grep 'ansible sync'` shows, run `docker compose exec master mylab-master ansible sync`.

3. When the notes say that the minimum worker version changed, run `worker-install` again in every project ([Install and upgrade workers](../guides/worker-install.md#upgrade-the-workers)): workers older than the minimum can't connect to the new master. Otherwise, running it is optional, and upgrades the workers to the master's version. In a bare-metal project, the [servers' containers](../guides/worker-install.md#the-servers-containers) show only once it has run again, which gives the worker access to Docker unless you turn that off.

4. In every project whose Kubernetes cluster is connected, the cluster's admin runs `labctl cluster connect` again, with their kubeconfig, so that the workers inside the cluster run the master's version, as `worker-install` upgrades the servers' ([Connect it again](../guides/connect-a-cluster.md#connect-it-again)). It changes nothing else in the cluster but the workers' roles, which a release may give new rules.

5. In every project whose Kubernetes cluster `k3s-cluster` formed, run `k3s-cluster` again after upgrading from a release before 0.2.1: it gives the workers' read role the API server's health checks, `/readyz` and `/readyz/*`, without which the Cluster page shows etcd as **Not readable**. It changes the role in place, and nothing else.

After an upgrade to a new minor release, the docs at `/docs` are the new
release's. The docs of the release that you ran before stay readable, in the
version switcher and with `labctl docs --version`, as those of its newest
patch ([Versions of these docs](../index.md#versions-of-these-docs)).
