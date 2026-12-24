# The end-to-end suite's stacks

Fixed inputs of the scenario (test/e2e): `labctl stack apply -f` names a stack
after the directory of its file, unless `--stack` names it. The images are the
ones that `dev/scripts/lab-seed.sh` pushes into the suite's registry.

| Stack | What it checks |
| --- | --- |
| `alpha` | `web`, on whoami's default command, whose image a webhook refreshes, and `printer`, whose command prints its config, which uses the platform's `APP_GREETING` |
| `alpha-v2` | `alpha`'s second revision, with another config |
| `beta` | `vault`, which prints the SHA-256 of the `DB_PASSWORD` secret; `pinned`, placed on vm-2 by its server's label, whose ID the variable `VM_2_SERVER_ID` holds; `ticker`, which logs every second |
| `base64` | `printer`, which prints the `B64_SECRET` secret in base64, after 0, 1 and 2 bytes, which its logs mask: area 22 deploys it, and removes it (#249) |
| `solo` | one service, whoami's default command on port 8081 |
| `gamma` | a service that turns healthy only after 120 s, whose deployment a second one replaces, and which is then cancelled (DEP-10) |
| `broken` | a service on an external network that doesn't exist |
| `crashing` | a service that exits with 1 at every start, whose deploy fails once 3 of its tasks failed (DEP-10) |
| `delta` | a global service on the three nodes, whose update rolls one node every 10 s (DEP-08) |
| `delta-v2` | `delta`'s second revision, another `REV`, whose update the deploy waits for on every node |
| `delta-paused` | `delta`'s third revision, whose task fails when it starts later than `DELTA_FAIL_AFTER`, a time that the suite sets 8 s ahead: the first node's starts sooner, the second's at least the update's delay later, so the update pauses on the second node, whichever Swarm takes first |
| `invalid` | not a valid Compose file for the master |
| `epsilon` | `web` and `extra` pinned by the digests that `alpha` runs, through the variables `EPSILON_WHOAMI` and `EPSILON_BUSYBOX`, since the suite's registry has its own digests for the VMs' architecture, with `DB_PASSWORD` as a secret; `mover` on `busybox:moving`, a tag that the suite pushes as an index, which places the service on its platforms (#242), and then moves (DEP-09) |
| `epsilon-less` | `epsilon` without `extra`, which a deploy would remove |
| `epsilon-placed` | `epsilon` with a placement constraint that no node satisfies |
| `unsafe` | one service of 2 replicas, with Swarm's defaults, `stop-first` and `pause`, from busybox, which has no `HEALTHCHECK`: the preview warns of each (DEP-13) |
| `safe` | `unsafe`'s service with `start-first`, `rollback`, a `monitor` and a healthcheck: the preview warns of nothing |
| `takeover` | a service that runs in the cluster, deployed by hand with `docker stack deploy`, then saved without `--deploy` (INV-02); also saved as `idle`, which never runs |
| `importer` | a one-time job, deployed by hand and saved the same way: no command may run it again (INV-02) |
| `matrix` | the permission matrix's throwaway stacks |
| `alerting` | one service that sleeps, which `alerting-broken` breaks and a restore fixes: its `service_down` alert fires, then resolves (ALR-01) |
| `alerting-broken` | `alerting`'s second revision, whose service exits 1, so that its update pauses and its tasks never run |
| `svc-health` | two replicas of a service that ignores SIGTERM, so that a task that Swarm stops runs on for its 30 s `stop_grace_period`, with the default `update_config`: stop-first, and paused on a failure (#245) |
| `svc-health-broken` | `svc-health`'s second revision, on an image that doesn't exist: its update stops the first replica's task, its new task is rejected, and the update pauses, with one replica running |
| `calm` | a healthy stack, whose deploy raises no alert (ALR-01) |
| `inv-fail` | one service that sleeps, updated start-first, so that its task runs on while a new one doesn't come up (#243) |
| `inv-fail-broken` | `inv-fail`'s second revision, on a tag that the registry doesn't have, whose deploy fails after revision 1 deployed: the inventory and the stack's page suggest restoring revision 1 (#243, #254) |
| `datadisk` | one service on vm-3, whose local bind volume `data` is a directory of vm-3's loop disk at `/srv/e2e-data`, which the suite then unmounts: `volume_missing` fires (#204) |
| `flood` | twenty services that no node may run, by a placement constraint, created by one deploy, which times out: none of their tasks ever runs, so that their `service_down` alerts fire within one evaluation, and come in one email (ALR-03). Tasks that exit and restart would run now and then, and their alerts flap |
