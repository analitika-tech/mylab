---
title: Stacks
description: "A Swarm project's stacks, Compose files with revisions: how to validate, preview, save and deploy them, use variables and secrets, and update their services safely."
---

A Swarm project keeps its Compose applications as **stacks**. A stack is a
named Compose file with **revisions**: each change saves a new one, and a
**deployment** applies the latest to the project's cluster, as
`docker stack deploy` does. In the web UI, they're under **Deployments →
Stacks** in a Swarm project's side navigation. A Kubernetes project has
[resources](resources.md) instead.

## Before you start

| To | You need |
|---|---|
| list and read stacks and their revisions, and validate a file | `stacks.read`, which every default project role has |
| create a stack | `stacks.create`, which `maintainer` and `owner` have |
| save a revision, restore one, or change a stack's description | `stacks.update`, which `maintainer` and `owner` have |
| delete a stack | `stacks.delete`, which `maintainer` and `owner` have |
| deploy a stack, or preview a deploy | `deployments.create`, which `operator`, `maintainer` and `owner` have |
| save a revision and deploy it, with `stack apply --deploy` | `stacks.update`, or `stacks.create` for a new stack, and `deployments.create`: without it, nothing is saved |
| list a stack's deployments, and follow one | `deployments.read`, which every default project role has |
| cancel a deployment | `deployments.cancel`, which `operator`, `maintainer` and `owner` have |
| remove a stack from the cluster | `stacks.undeploy`, which `maintainer` and `owner` have |
| create or change the project's variables | `variables.create` or `variables.update`, which `maintainer` and `owner` have |

The project's cluster is a Swarm that `swarm-cluster` formed, with a
worker on a manager ([Swarm cluster](../guides/swarm-cluster.md)). A
Kubernetes project has no stacks: their requests answer
`422 cluster_type_mismatch`.

## What a stack is

- **A Compose file:** a YAML mapping of at most 256 KiB, with `services`,
  and `configs`, `secrets`, `networks` and `volumes` if it needs them, in
  the format of `docker stack deploy`.
- **A name:** 1 to 24 lower-case letters, digits and hyphens, starting and
  ending with a letter or a digit. It's the stack's namespace in the
  Swarm: the service `web` of the stack `shop` is `shop_web`. It never
  changes.
- **Revisions:** each save is a new revision, numbered from 1; the latest is
  what a deploy applies. A revision never changes: a restore saves an older
  revision's content as a new one. The file isn't encrypted, so it holds no
  secret: [secrets](#secrets) come from variables.
- **Or from git:** a project's git binding may hold its stacks, each
  `<stack>/compose.yaml` of its folder, which a push saves as revisions,
  and, with auto-deploy, deploys: [GitOps](../guides/gitops.md#stacks-and-resources-from-git).

## What's refused

The workers have no project directory and build nothing, so saving refuses
a file with any of these, each at its line and column:

| In the file | Instead |
|---|---|
| a service without `image`, or with `build` | build and push the image, then set `image` |
| `env_file` | `environment:`, with [variables](#variables) |
| a bind mount with a relative source | an absolute path on the servers, or a volume |
| a config or a secret with `file` | `content` for a config, `environment` for a secret |
| a secret with `content`, or a config with `environment` | a secret's value comes from a variable: `environment: NAME` |
| a [secret variable](#secrets) in `${…}` | `secrets: {key: {environment: NAME}}` |
| a `$` that isn't a valid reference, such as `$1` or `${x%%:*}` | `$$`, as [below](#a-literal-dollar-sign-) |
| a reserved name, such as `${MYLAB_TOKEN}` or `${HOME}` | another name |
| a name that Swarm would make too long, such as `<stack>_<service>` over 63 characters | a shorter name |
| a property that `docker stack deploy` doesn't support | — |

These are **warnings**, which don't refuse it: a property that
`docker stack deploy` ignores, and a variable that neither the project nor
the platform has yet. Deploying fails until one does.

## Volumes on a data disk

A stack whose data lives on a server's own disk keeps it in local volumes
of the bind kind, whose directory is on that disk. **Mount the disk under
`/srv`, `/mnt` or `/media`**, and point the volumes there:

```yaml
volumes:
  config:
    driver: local
    driver_opts: {type: none, o: bind, device: /srv/media-cluster/jellyfin/config}
```

Only then does mylab see the disk and its data: the server's vitals list
the disk, the `disk` alert watches how full it gets, and `volume_missing`
fires when a volume's directory is gone, as when the disk was detached,
while the services may still show as running. A disk mounted anywhere
else, such as `/data`, shows nowhere, and nothing alerts when it fills or
goes ([Workers](../provisioning/workers.md#disks)). The directory must
exist on the node before a task that mounts it starts.

## Variables

A stack's file references the project's and the platform's
[variables](../getting-started/concepts.md#variables-and-registries) by
their names:

| Reference | Its value |
|---|---|
| `${NAME}` | the variable's value |
| `${NAME:-default}` | the variable's value, or `default` when it's empty, or when neither the project nor the platform has it |
| `${NAME-default}` | the variable's value, or `default` when neither has it |
| `$$` | a literal `$` |

- **Which variable:** the project's own, when it has one of that name, and
  otherwise the platform's. Whether it's secret is that variable's.
- **Not a platform variable for platform playbooks only:** such a variable
  doesn't resolve in a stack, in a preview or a diff, or anywhere else in a
  project, as if it didn't exist: a deploy that references it is refused with
  `422 variables_missing`, and a reference with a default takes the default
  ([A credential for platform playbooks only](../admin/playbooks.md#a-credential-for-platform-playbooks-only)).
  A project's own variable of that name is the stack's, as ever.
- **When:** at each deploy, with the values that the variables have then.
  A deploy that needs a variable that neither has is refused with
  `422 variables_missing`, which names each one. A reference with a
  default doesn't count.
- **Names are upper case:** a variable's name is upper-case letters,
  digits and `_`, such as `SMTP_HOST`. `$uri` references a variable `uri`,
  which nothing can define.

### A literal dollar sign: `$$`

Every value in the file is interpolated, a config's `content` included. So
a `$` that the program should see, such as nginx's `$uri` or a shell's
`"$@"`, is written `$$`:

- `$uri` or `${uri}` is a reference: validation warns that neither the
  project nor the platform has `uri`, and every deploy is refused with
  `variables_missing`;
- a `$` that isn't a valid reference, such as `$1`, `$@` or a shell's
  `${pair%%:*}`, makes the file invalid: `invalid interpolation format …
  you may need to escape any $ with another $`.

An nginx site, as a config with `content`, whose `$$uri` and
`$$query_string` reach nginx as `$uri` and `$query_string`, and whose
server name is the variable `SITE_HOST`:

```yaml
services:
  web:
    image: nginx:1.27
    configs:
      - source: site
        target: /etc/nginx/conf.d/default.conf
configs:
  site:
    content: |
      server {
        listen 80;
        server_name ${SITE_HOST};
        root /usr/share/nginx/html;
        location / {
          try_files $$uri $$uri/ /index.html?$$query_string;
        }
      }
```

A shell command, whose `$$` reach `sh` as `$`, beside `${GREETING}`, which
mylab fills in:

```yaml
services:
  worker:
    image: alpine:3.20
    command:
      - sh
      - -c
      - |
        echo "${GREETING}"
        for pair in $$PAIRS; do echo "$${pair%%:*}"; done
        exec sleep infinity
    environment:
      PAIRS: ${PAIRS:-a:1 b:2}
```

`labctl stack validate` lists the variables that the file references, so a
`$` that should have been `$$` shows up there, and as a warning.

## Secrets

A **secret variable** reaches a stack only as a Swarm secret. Give the
secret `environment:`, the variable's name, and the service the secret:

```yaml
services:
  db:
    image: postgres:17
    environment:
      POSTGRES_USER: app
      POSTGRES_PASSWORD_FILE: /run/secrets/db_password
    secrets:
      - db_password
secrets:
  db_password:
    environment: DB_PASSWORD
```

- **The container reads it from a file,** `/run/secrets/<key>`, here
  `/run/secrets/db_password`, unless the service's `secrets` gives another
  `target`.
- **The value is never shown:** not in the file, the revision, the deploy's
  output or the services' logs, which mask it, in base64 too
  ([Masking](../getting-started/concepts.md#masking)), `labctl stack diff`,
  or the cluster's pages.
  mylab names the Swarm secret `<stack>_<key>_<12 hex characters>`, after
  the variable's ID and version, never after its value.
- **A variable that isn't secret** may be a secret's `environment` too.
- **`${DB_PASSWORD}` anywhere else is refused,** as it would put the value
  in the service's spec, which anyone who reads the cluster sees.

### Images that read `*_FILE`

Many images read a secret from a file when its variable ends with
`_FILE`, such as `POSTGRES_PASSWORD_FILE`, `MYSQL_PASSWORD_FILE` or
`MARIADB_PASSWORD_FILE`. Point it at `/run/secrets/<key>`, as above. The
image's docs say which variables it reads that way.

### Images that don't

For an image that reads the secret only from an environment variable, wrap
its entrypoint in a script, kept as a config, that exports the variable from
the file, then starts the image's own command:

```yaml
services:
  app:
    image: registry.example.com/shop/app:1.4.2
    secrets:
      - smtp_password
    configs:
      - source: entrypoint
        target: /mylab-entrypoint.sh
    entrypoint: ["sh", "/mylab-entrypoint.sh"]
    command: ["/usr/local/bin/app", "serve"]
configs:
  entrypoint:
    content: |
      set -e
      SMTP_PASSWORD="$$(cat /run/secrets/smtp_password)"
      export SMTP_PASSWORD
      exec "$$@"
secrets:
  smtp_password:
    environment: SMTP_PASSWORD
```

- The script's `$` are written `$$`, since it's a config's content.
- `command` is the image's own entrypoint and command, which
  `docker image inspect` shows: setting `entrypoint` drops the image's
  command.
- The image needs a shell. The value is in the process's environment, so
  anyone who can open a shell in the container can read it.

## Validate a file

#### [Web UI](#tab/ui)

On **Create stack**, or a stack's page, choose **Validate** below the
**Compose file**. It saves nothing: above the form, it lists the file's
services, images and the variables that it references, then its errors and
warnings, each at its line and column, which the editor marks too. A
warning names each variable that neither the project nor the platform has.

#### [labctl](#tab/cli)

```sh
labctl stack validate -f compose.yaml --stack shop
```

`--stack` checks the lengths of the names that Swarm makes from the
stack's. It prints the problems at their places in the file, and exits
with 0 when the file is valid, and 1 when it isn't. `-o json` has
`variables_referenced`, each with its `usage`: `interpolation`, `secret` or
`config`, and `variables_missing`.

---

## Save a stack, and its revisions

#### [Web UI](#tab/ui)

1. Open **Stacks**, and choose **Create stack**.
2. Give it a **Name**, a **Description** if you like, and the **Compose
   file**. **Validate** checks it first.
3. Choose **Create stack**. The browser goes to the stack's page.

To save a revision, change the file on the stack's page, and choose **Save
revision**. **Revisions** lists them; a revision's page compares it with
the latest, and has **Restore**, and **Restore and deploy** for a holder of
`deployments.create`.

#### [labctl](#tab/cli)

```sh
labctl stack apply -f shop/compose.yaml --message "nginx 1.27"
```

It creates the stack when the project has none of its name, called after
the file's directory unless `--stack` names it, and otherwise saves the file
as a new revision. A file that's the same as the latest revision saves
nothing. `--deploy` deploys the revision too, in the same request:
[Deploy](#deploy).

`revision list` lists the stack's revisions, newest first, `revision get`
shows one with its content, and `revision restore` saves an older one's
content as a new revision, here revision 2's:

```sh
labctl revision list shop
labctl revision get shop 3
labctl revision restore shop 2
```

---

## Preview a deploy

A preview says what a deploy would do, and changes nothing: a manager's
worker compares the file with what runs in the cluster, as the deploy would
apply it.

#### [Web UI](#tab/ui)

On the stack's page, under **Deployment**, choose **Preview deploy**. The
page previews the latest revision:

- **Warnings**, first, when there are any.
- **Services:** each service of the stack, and of the cluster's stack of its
  name, tagged with what a deploy would do to it, **Created**, **Updated**,
  **Removed** or **Unchanged**; whether its tasks would restart, `yes`, `no`
  or `maybe`, and why; and each field that would change, with what goes
  (−) and what comes (+).
- **Networks, configs and secrets** that it would create, remove or keep.

**Deploy revision N**, at the bottom, deploys the revision that the page
previewed: when someone saved another since, the deploy is refused, and the
stack's page says so. When the preview can't be made, the page says why,
such as when no manager's worker is connected, or a variable is missing,
and shows no older preview. A preview needs `deployments.create`, as a
deploy does.

#### [labctl](#tab/cli)

`stack diff` previews a deploy of the latest revision, or, with `-f`, of a
file, without saving it; `stack apply --dry-run` previews a file too:

```sh
labctl stack diff shop
labctl stack diff shop -f compose.yaml
labctl stack apply -f compose.yaml --dry-run
```

They print a line for each service, with what a deploy would do to it,
`create`, `update`, `remove` or `unchanged`, and `restart yes`, `no` or
`maybe`, then each change, before (`-`) and after (`+`), and the networks,
configs and secrets. They exit with 0 when a deploy would change nothing,
and 2 when it would change something. `-o json` prints the preview as the
API answers it.

---

A preview shows no value of a variable or a secret: a changed secret shows
as a new secret's name. It resolves each image's tag to the digest that its
registry has now, and places each service on the image's platforms, as the
deploy does. The web UI previews the latest revision; a file that isn't
saved, labctl's `-f`, has no preview there.

Its warnings say what may make the deploy fail or do something else, such
as an external network that doesn't exist, and name each replicated service
with more than one replica that a bad version would hurt: one that updates
`stop-first`, whose failed update doesn't roll back, or that has no
healthcheck, in the file or in its image. They never stop a deploy:
[Safe updates](#safe-updates) says what each means.

## Deploy

#### [Web UI](#tab/ui)

On the stack's page, under **Deployment**, choose **Deploy revision N**, or
**Redeploy revision N** when it's already deployed. The browser goes to the
deployment, whose output follows as it comes. A deploy that needs a
missing variable lists it under **Missing variables**, with **Create
variable**. **Preview deploy**, beside it, shows first what the deploy
would do ([Preview a deploy](#preview-a-deploy)). After a failed deploy of
the latest revision, the page offers a restore in their place, and a retry
under it ([When a deploy fails](#when-a-deploy-fails)).

#### [labctl](#tab/cli)

```sh
labctl deploy shop --follow
labctl stack apply -f shop/compose.yaml --deploy --follow
```

`labctl deploy` deploys the latest revision. `stack apply --deploy` saves
the file and deploys it: the revision and its deployment are saved
together, or neither is, as `revision restore --deploy` does. A deploy that
the master refuses saves no revision, such as for a variable that's
missing, or while a deployment of the stack runs that you may not cancel
(`409 deployment_in_progress`), and so does a caller without
`deployments.create`. A file that's the same as the latest revision deploys
that revision. `--follow` streams the output, and exits with 0, 1 or 2 when
the deployment succeeds, fails or is cancelled. `--timeout` gives it the
longest time that it may take, from `60s` to `1h`: labctl refuses any other
before it sends anything. `--expected-revision` refuses a deploy unless that
revision is the latest.

---

- **What it does:** the master fills in the variables, creates the stack's
  configs and secrets, and runs `docker stack deploy --prune` on a manager:
  services that the file no longer has are removed. It then waits until
  each service runs, or fails.
- **What restarts:** Swarm updates a service only when its spec changed,
  and restarts its tasks as its `update_config` says. Deploying the same
  revision again restarts nothing, unless a variable that it uses changed:
  [Change a variable](#change-a-variable).
- **One at a time:** a new deploy of the stack cancels one that's queued or
  still running, and takes its place. The worker stops the old one first,
  which may take it 10 seconds or a little more: the new deploy waits for
  it, within its own timeout, and you can cancel it meanwhile.
- **Deployments:** **All deployments** on the stack's page, or
  `labctl deployment list shop`, list them, newest first. Each records the
  revision, its status, its output, and the variables that it used, with the
  version of each, never the value. `labctl deployment cancel <id>` cancels
  one.

## When a deploy fails

A failed deployment's last line says why: `[mylab] failed: <code>:
<message>`, such as `rollout_failed` for tasks that keep failing
([Troubleshooting](../operations/troubleshooting.md#a-stacks-deploy-fails-with-rollout_failed)). Nothing is rolled
back, and **the revision that failed stays the latest**: the next deploy
takes it again, whether you or someone else deploys, or a push to git does.
Restore the last revision that deployed, which saves it as the latest and
deploys it, or save a fix as a new revision. The project's
[inventory](../monitoring/inventory.md#after-a-failed-deploy) says which
revision failed, and which is the last that deployed, and suggests the
restore. The last revision that deployed may not run any more: an update
that stops a task before its new one starts, Swarm's default, has stopped
some of its tasks ([Safe updates](#safe-updates)).

#### [Web UI](#tab/ui)

1. Open the stack's page. Under **Deployment**, the latest deployment is
   the deploy that failed, and in place of **Deploy** the page says which
   revision failed, and which is the last that deployed: "Revision 4
   failed to deploy; revision 3 is the last that deployed."
2. **Compare revision 3 with the latest** shows how revision 3 differs from
   the revision that failed.
3. Choose **Restore revision 3 and deploy**. It saves revision 3's file as
   revision 5, the latest, and deploys it, both or neither, and the browser
   goes to the deployment.

When the failure was transient, as when the registry was down, an image's
tag wasn't pushed yet, or a node was busy, choose **Deploy revision 4
again**, under the restore, instead: it deploys the revision that failed
once more, and saves no revision. It needs `deployments.create`, and the
browser goes to the deployment, as a deploy's does.

The page offers the restore when the project's inventory suggests it, for
those who may change the stack and deploy it, `stacks.update` and
`deployments.create`, and read its deployments. Otherwise it offers the
deploy, as before: when revision 3 has job services, which a deploy runs
again, or for a failed deploy of the last revision that deployed. Once you
save a revision after the failed one, a new file that nobody has tried yet,
the page offers to deploy it. To restore another revision, choose
**Revisions**, that revision, then **Restore and deploy**. The inventory's
**Attention** has the stack's `deployment_failed` too.

#### [labctl](#tab/cli)

```sh
labctl deploy shop --follow
```

After a deploy that fails, `labctl deploy`, `stack apply --deploy` and
`revision restore --deploy` with `--follow` exit with 1, and when the
failed revision is the latest, and an older one is the last that deployed,
they print the restore after the output, on stderr:

```text
[mylab] failed: rollout_failed: the tasks of the service shop_web keep failing: …
The deployment 0193…: failed.
Revision 4 failed to deploy; revision 3 is the last that deployed. labctl deployment output 0193… --project 0192… says why. The next deploy takes revision 4 again, unless a restore of revision 3 makes it the latest.
Restore it with: labctl revision restore shop 3 --deploy --follow --project 0192…
```

The restore saves revision 3's file as revision 5, and deploys it. The
project's inventory has the same item, under **Attention**:

```sh
labctl revision restore shop 3 --deploy --follow
labctl inventory
```

labctl takes the restore from the project's inventory: it prints none
when you may not read the stacks and their deployments there, and none when
revision 3 has job services, which a deploy runs again.

---

The restore of a stack that git manages pauses its auto-deploy
([GitOps](../guides/gitops.md#managed-by-git)).

## Safe updates

A deploy of a bad version, an image that doesn't exist, or an app that
starts and then fails, hurts each service that Swarm updates as its
defaults say, without `update_config`: it stops an old task before its new
one starts, and pauses a failed update. A service of 2 replicas then runs
on 1, or on a broken version, until someone deploys a fix. These settings
make Swarm go back to the version that ran by itself:

```yaml
services:
  web:
    image: registry.example.test/shop/web:1.4.2
    healthcheck:
      test: ["CMD", "wget", "-qO-", "http://localhost:8080/health"]
      interval: 10s
      timeout: 3s
      retries: 3
      start_period: 20s
    deploy:
      replicas: 2
      update_config:
        order: start-first
        failure_action: rollback
        monitor: 30s
```

- **`order: start-first`** starts each new task before its old one stops,
  so a new task that doesn't start takes no replica away. A port published
  in `mode: host` can't be held by two tasks on one node: such a service
  can start first only where a node is free of the port for each new task.
- **`failure_action: rollback`** rolls a failed update back to the spec that
  ran. The default, `pause`, stops the update and leaves the replicas that
  it updated on the failed version, and `continue` puts it on every
  replica.
- **`monitor`** is how long Swarm watches each new task after it starts, and
  counts its failure as the update's: 5s by default. Make it longer than a
  bad version takes to fail.
- **A healthcheck**, `healthcheck:` in the file, or the image's
  `HEALTHCHECK`, which a service inherits, lets Swarm see that an app that
  runs is broken: a new task counts as running only once it's healthy, and
  one that turns unhealthy fails the update. Without one, a task that
  starts counts as a success. `healthcheck: {disable: true}` turns the
  image's off.

Deploying an image that doesn't exist to a service of 2 replicas, for
example, Swarm's defaults leave one replica down until a fix is deployed;
with `start-first` and `rollback`, Swarm rolls back within seconds, and both
replicas stay up. Only a healthcheck catches an app that starts, but answers
with errors.

#### [Web UI](#tab/ui)

On the stack's page, add the settings to the **Compose file**, and choose
**Save revision**. Then choose **Preview deploy**: its **Warnings** name
each replicated service with more than one replica that a bad version
would hurt, one warning for each setting that it lacks, with what to set.
**Deploy revision N**, below them, deploys the revision.

#### [labctl](#tab/cli)

`labctl stack diff` and `labctl stack apply --dry-run` warn of each
replicated service with more than one replica that a bad version would
hurt, by its name, one warning for each setting that it lacks:

```sh
labctl stack diff shop
```

```text
shop_web: update, restart yes
...
warning: the service shop_web updates stop-first: a failed update takes one of its 2 replicas away. Set update_config's order: start-first, which starts each new task before its old one stops
warning: the service shop_web pauses a failed update, which leaves the replicas that it updated on the failed version (failure_action: pause). Set update_config's failure_action: rollback, with a monitor long enough for a bad version to fail, such as 30s, to go back to the version that runs
warning: the service shop_web has no healthcheck, in the file or in its image: Swarm counts a task that starts as running, even when its app fails, so a bad version's update doesn't fail. Add a healthcheck
```

They're warnings: the deploy goes ahead, and they don't change the exit
code. The worker reads the image's `HEALTHCHECK` from its registry, with
the project's credentials for it: when it can't, it warns of no missing
healthcheck, rather than of one that the image may have. Add the settings,
then preview again, and deploy:

```sh
labctl stack apply -f shop/compose.yaml --deploy --follow
```

---

## Change a variable

To rotate a password or a key that a stack uses, update its variable, then
deploy the stack again. A changed variable reaches a stack **only when the
stack is deployed again**. Running services keep the value that they were deployed with, and
nothing deploys a stack by itself after a change. So after changing a
variable, or a platform variable, deploy **each stack that uses it** by
hand:

1. Change the variable: **Provisioning → Variables** for the project's,
   **Operations → Variables** for the platform's, or
   `labctl variable update` and `labctl platform-variable update`.
2. Find the stacks that use it, [below](#find-the-stacks-that-use-a-variable).
   A platform variable may be used by every project.
3. For each, preview the deploy: the services that use the variable show as
   `update`, with their tasks restarting.

   ```sh
   labctl stack diff shop --project shop
   ```

4. Deploy it, and follow it to the end:

   ```sh
   labctl deploy shop --project shop --follow
   ```

The deploy gives the services the new value: `${NAME}` in the file or in a
config's content changes their spec, and a secret's new version is a new
Swarm secret, whose name changes too. Swarm restarts those services' tasks;
the others are unchanged. The deploy's cleanup removes the old config or
secret once no service uses it, nor a service's previous spec.

The same holds after **deleting** a variable: running services keep it
until their next deploy, which then takes the platform's variable of that
name, if the project's own was deleted, or is refused with
`variables_missing`.

### Find the stacks that use a variable

Each deployment records the variables that it used. The latest successful
deploy of each stack says what the stack runs with:

#### [Web UI](#tab/ui)

Open a stack's latest deployment, from **Latest deployment** on its page.
**Variables used** lists each variable with the version of the value that
it used. A version lower than the variable's, on **Provisioning →
Variables**, is an old value.

#### [labctl](#tab/cli)

The script's second line shows the variable's **Version**, to compare with
the versions that the stacks used: for a platform variable, it's `labctl
platform-variable get`.

```sh
name=SMTP_PASSWORD
labctl variable get "$name"
for stack in $(labctl stack list --limit 200 -o json | jq -r '.items[].name'); do
  labctl deployment list "$stack" -o json | jq -r --arg stack "$stack" --arg name "$name" '
    first(.items[] | select(.action == "deploy" and .status == "succeeded"))
    | .variables_used[] | select(.name == $name)
    | "\($stack): version \(.version), the \(.scope) variable"'
done
```

It prints each stack whose latest successful deploy used the variable, with
the version that it used, and whether it was the project's or the
platform's. For a platform variable, run it in each project, with
`--project`.

---

To check before deploying, `labctl stack validate -o json` of a stack's
file lists the variables that it references, and `labctl stack diff` shows
which services a deploy would restart.

## Undeploy and delete

- **Undeploy:** **Remove the stack from the cluster** on the stack's page,
  or `labctl stack undeploy shop`, removes its services, networks, configs
  and secrets. Volumes and the stack's file stay.
- **Delete:** **Delete stack**, or `labctl stack delete shop`, deletes the
  stack and its revisions, and never touches the cluster: remove it from the
  cluster first.

## Related

- [Concepts](../getting-started/concepts.md#stacks-and-deployments): stacks,
  revisions and deployments.
- [GitOps](../guides/gitops.md): stacks from git, deployed with each push.
- [Cluster](../monitoring/cluster.md): the services that a stack runs.
- [Logs and terminals](../monitoring/logs-and-terminals.md): a service's
  logs, and a shell in its container.
- [Resources](resources.md): a Kubernetes project's counterpart.
