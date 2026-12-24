---
title: Back up and restore
description: Back up the master's database while it runs, and restore a backup.
---

`mylab-master backup` writes a consistent copy of the database, while the master runs, and checks it with SQLite's integrity check. Write it inside the container:

```sh
name="mylab-$(date -u +%Y%m%dT%H%M%SZ).db"
docker compose exec master mylab-master backup --out "/tmp/$name"
```

Then copy it off, and delete it there. `docker compose exec` gives the command the terminal, which would take the lines pasted after it, so it ends each block:

```sh
docker compose cp "master:/tmp/$name" "./$name"
docker compose exec master rm "/tmp/$name"
```

The copy has mode 0600. Copy it off the host, such as to object storage, and delete it here.

It's the database alone. The [collections and Python packages](ansible.md) that you installed for playbooks aren't in it: keep their list too.

**The KEK is needed to read a backup.** Keep the KEK, and every previous KEK that a backup still needs, apart from the backups: whoever has both has every secret. After a [KEK rotation](keys.md#rotating-the-kek), backups from before it need the previous KEK, so keep that until they've expired.

## Restoring

The backup replaces the database. Stop the master, copy the backup into its volume as the user that the master runs as, and start it again. The image must be of the backup's version, or newer:

```sh
docker compose stop master
docker compose run --rm --no-deps -T --entrypoint sh master -c \
  'cd /var/lib/mylab && umask 077 && cat >mylab.db.restore && rm -f mylab.db-wal mylab.db-shm && mv mylab.db.restore mylab.db' \
  <mylab-20261208T120000Z.db
```

`migrate status` lists the backup's migrations, and those to apply. It's a block of its own, since `docker compose run` gives it the terminal:

```sh
docker compose run --rm --no-deps master migrate status
```

```sh
docker compose up -d
```

The master applies the missing migrations when it starts. If the backup's keys are wrapped by a KEK that the master doesn't have, it logs the missing KEK's ID and starts, but isn't ready (`/readyz`'s `kek` check). Then give it the previous KEK, as the [rotation](keys.md#rotating-the-kek) does, and run `keys rotate`.
