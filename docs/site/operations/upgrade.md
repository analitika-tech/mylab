---
title: Upgrade the master
description: Upgrade the master to a new release, and what to do after it.
---

Releases will be on the repository's [releases page](https://github.com/analitika-tech/mylab/releases), with their notes. There's none yet: [Before the first release](#before-the-first-release) upgrades a master built from `main`. Read the notes of every release since yours: an upgrade note says when the oldest worker that the master accepts has changed.

1. [Take a backup](backup.md).
2. Set the new version in `.env`, and update the other files of `deploy/` if the release changed them.
3. Pull the image and restart the master. It migrates its database when it starts.

```sh
sed -i 's/^MYLAB_VERSION=.*/MYLAB_VERSION=0.2.0/' .env
docker compose pull
docker compose up -d
```

`docker compose ps` shows the master turn `healthy`, and its `/version` answers with the new version, `"version":"0.2.0"`:

```sh
docker compose ps
curl -fsS "https://$(sed -n 's/^MYLAB_DOMAIN=//p' .env)/version"
```

4. The migrations may give the seeded roles, `viewer`, `operator` and `maintainer`, the permissions that the release added to them, unless an admin took away what each one's counterpart is, such as `stacks.create` for `resources.create` ([Concepts](../getting-started/concepts.md)). See what each role holds with `labctl role get <role>`, or in the web UI's `/admin/roles`.

5. If you installed [Python packages](ansible.md) for playbooks, and the master's log says that they're missing, as `docker compose logs master | grep 'ansible sync'` shows, run `docker compose exec master mylab-master ansible sync`.

6. When the notes say that the minimum worker version changed, run `worker-install` again in every project ([Install and upgrade workers](../guides/worker-install.md#upgrade-the-workers)): workers older than the minimum can't connect to the new master. Otherwise, running it is optional, and upgrades the workers to the master's version. In a bare-metal project, the [servers' containers](../guides/worker-install.md#the-servers-containers) show only once it has run again, which gives the worker access to Docker unless you turn that off.

7. In every project whose Kubernetes cluster is connected, the cluster's admin runs `labctl cluster connect` again, with their kubeconfig, so that the workers inside the cluster run the master's version, as `worker-install` upgrades the servers' ([Connect it again](../guides/connect-a-cluster.md#connect-it-again)). It changes nothing else in the cluster but the workers' roles, which a release may give new rules.

8. In every project whose Kubernetes cluster `k3s-cluster` formed, run `k3s-cluster` again after upgrading from a release before 0.2.1: it gives the workers' read role the API server's health checks, `/readyz` and `/readyz/*`, without which the Cluster page shows etcd as **Not readable**. It changes the role in place, and nothing else.

After an upgrade to a new minor release, the docs at `/docs` are the new
release's. The docs of the release that you ran before stay readable, in the
version switcher and with `labctl docs --version`, as those of its newest
patch ([Versions of these docs](../index.md#versions-of-these-docs)).

A release is never downgraded: an older master can't read a database that a newer one migrated. To go back, restore the backup taken before the upgrade, with the old version in `.env`.

## Before the first release

A master built from `main` ([Before the first release](install.md#before-the-first-release)) upgrades to a newer `main`. [Take a backup](backup.md), then build the image again from a new clone, and update the files of `/opt/mylab` that its `deploy/` changed, which `git log -- deploy` in the clone lists:

```sh
rm -rf /tmp/mylab && git clone https://github.com/analitika-tech/mylab.git /tmp/mylab && make -C /tmp/mylab image
```

Restart the master, which migrates its database when it starts. `git log` in the clone stands in for the notes, and steps 4 to 7 above apply as they do to a release:

```sh
docker compose up -d
```
