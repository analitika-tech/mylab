---
title: Using labctl
description: 'How labctl''s commands work: resources and verbs, output as JSON or YAML, secrets, following runs and deployments, exit codes and errors.'
---

Every command works on the context's current master, and on its default
project unless `--project` names another ([Log in](login.md)).

## Working with resources

Most commands are a resource and a verb. `project use` sets the context's
default project, a command takes a resource's name or its ID, and
`--project` runs one command in another project:

```sh
labctl project list
labctl project use genomics
labctl server get vm-1
labctl stack list --project imaging
```

`--output json`, or `-o json`, prints what the API answered, unchanged, so scripts depend on the API and not on `labctl`'s tables. `-o yaml` is the same as YAML. A list is then one page: `--limit` sets its size, and `--cursor` gets the next.

```sh
labctl server list -o json | jq -r '.items[].address'
```

**Secrets** are never a flag's value, which your shell's history and the list of processes would show. They come from a prompt that doesn't echo, from stdin, or from a file. `--secret` asks for the value, so it ends its block: pasted with more lines, it would take the next one as the value.

```sh
labctl variable create DB_PASSWORD --secret
```

It reads stdin when that isn't a terminal:

```sh
pass show db | labctl variable create DB_PASSWORD --secret
```

A flag that names a file takes `-` for stdin, which asks for the value when it's a terminal:

```sh
labctl ssh-key create deploy --private-key-file ~/.ssh/deploy
labctl registry update harbor --password-file -
```

A line break at the end of a variable's value or a password isn't part of it.

## Following

With `--follow`, the exit code says how the run or the deployment ended:

| Exit code | Meaning |
|---|---|
| 0 | it succeeded |
| 1 | it failed. `validate` exits with 1 for a file that isn't valid |
| 2 | it was cancelled |
| 3 | a mistake on the command line, a refusal of the API, or a master that can't be reached |
| 130 | you pressed Ctrl-C |

**Ctrl-C** only stops following: the run or the deployment goes on, and `labctl` prints how to follow it again. With `--cancel-on-interrupt`, Ctrl-C cancels it, and `labctl` follows it to its end. A second Ctrl-C then stops following.

When the connection drops, `labctl` goes on where it stopped, for up to two minutes.

## When something goes wrong

- **A refusal** prints as one line, with the API's code: `labctl: cluster_unavailable: …`. `--debug` prints each request to stderr, with its request ID, which the master's log has. It never prints a token, a secret or a body.
- **"It's unknown whether it did this":** the connection was lost after `labctl` sent a change, and before the master answered. Starting a run, running a job now, deploying, undeploying, restoring a revision, and refreshing or restarting a service or a workload are sent again by themselves, in a way that the master applies once. Reads, deletions and the like are repeated too, since that's harmless. Anything else, such as creating a server, isn't: check with the command that the message names before you run it again.
- **`cluster_type_mismatch`:** the command is for another project type, such as `labctl stack list` in a Kubernetes project, which has no stacks, or `labctl cluster get` in a bare-metal project, which has no cluster. Its message names the project's type. The type is set when it's created, with `labctl project create <name> --cluster-type swarm|kubernetes|bare-metal|database`, and `labctl project get` shows it ([Projects](../administration/projects.md)).
- **A warning about the master's version:** it isn't of `labctl`'s major and minor version. Most commands still work. The warning has the command that installs the master's own `labctl`.
- **`cli_binaries_unavailable`** when you download `labctl`: the master can't trust the files that it would serve. An admin finds why in the master's log.

## Tasks

The pages of these docs that cover each part of a project show its
commands. Until every part has its page, here are the commands of the
others.

### Creating a project

`--cluster-type` is `kubernetes`, or `swarm`, the default. `project get`
shows it, as **Cluster: kubernetes**, and `project use` makes the project
the context's default:

```sh
labctl project create shop --cluster-type kubernetes
labctl project get shop
labctl project use shop
```

`--cluster-type` and `--cluster-source` never change afterwards. A Swarm project has stacks, and a Kubernetes project namespaces and resources: the commands of the other type's endpoints exit 3 with `cluster_type_mismatch`. `--cluster-source connected` is a Kubernetes cluster that exists already, which its admin connects. `cluster connect` runs the workers inside the cluster; with `-o yaml`, it prints them instead, with the join token; and with `--cluster-scoped`, it lets the workers change cluster-scoped objects:

```sh
labctl project create ext --cluster-type kubernetes --cluster-source connected
labctl cluster connect --project ext --kubeconfig ~/.kube/config
labctl cluster connect --project ext --kubeconfig ~/.kube/config -o yaml > mylab-worker.yaml
labctl cluster connect --project ext --kubeconfig ~/.kube/config --cluster-scoped
labctl cluster disconnect --project ext --kubeconfig ~/.kube/config
```

The kubeconfig never leaves your machine: `labctl` applies the worker's manifests with it, and the master gets none of it. `--kube-context` picks its context; `--ca-file` gives the workers the CA of the master's certificate. [Connect an existing cluster](../guides/connect-a-cluster.md) says the rest.

### Seeing what a project has

The default project's inventory, or another's, here into a file:

```sh
labctl inventory
labctl inventory --project imaging > inventory.md
```

It prints a Markdown document, for you or for an agent that works on the project: its servers with their workers and nodes, SSH keys, playbooks and their latest runs, registries, variables, the cluster, the stacks and services with their published ports, and the webhooks. A Kubernetes project's has its cluster's nodes, namespaces, each managed namespace's workloads, Services, Ingresses and PVCs, and its resources, in place of the stacks and services. The master makes it when you ask, so it's the state at that time. [The inventory](../monitoring/inventory.md) lists every attention code, with what to do.

- **Attention,** near its top, lists what keeps the project from working or deploying, and what's in progress, each with the `labctl` command that deals with it, and the permission that the command needs.
  - A saved stack that runs in the cluster, but wasn't deployed from mylab, such as one saved with `labctl stack apply` without `--deploy` while it already ran, is `stack_running_unmanaged`: a deploy would replace what runs with the saved file. Its command is the preview of that deploy, `labctl stack diff <stack>` ([below](#previewing-a-deploy)).
  - A saved stack that isn't in the cluster is `stack_not_deployed`, with `labctl deploy <stack> --follow`. When the cluster couldn't be read, or you may not read it (`monitoring.read`), the item says that it couldn't tell whether the stack runs, and suggests no deploy, which would take over a stack that runs.
  - A stack whose latest revision has a job service (`mode: replicated-job` or `global-job`) gets no command that deploys it, in any item: a deploy runs its jobs again, even when nothing changed.
  - `worker_outdated` names the workers that are older than the master, with their versions and the master's, and `labctl run worker-install --builtin --follow` installs the master's version. Until then, what only newer workers send is unknown, and the document says why where it shows it: `unknown: the worker is 0.1.0-dev.105, and this needs 0.1.0-dev.117`. In `-o json`, `.stacks.services.unknown_fields` lists those fields.
  - In a Kubernetes project, `workload_not_ready` names a workload with fewer ready pods than it wants, or with pods that fail, as in a rollout that doesn't come up, with their reasons, such as `ImagePullBackOff`, and its command reads its logs, `labctl logs deployment/<name> --namespace <namespace>`; `resource_running_unmanaged` names an object in a namespace that mylab manages that no resource deployed, such as one created with `kubectl`; `worker_credentials_missing` a control-plane server whose worker has no Kubernetes credentials, with `labctl run k3s-cluster --builtin --follow`.
- **Where to look,** at its end, says where the rest is: vitals, logs, the output of runs and deployments, and the audit log.
- **What you may not see** is marked, with the permission that you'd need. When the cluster doesn't answer, its parts say so, and the rest is there.
- **It has no secrets:** no variable's value, password, private key, token or webhook URL. Names and descriptions are what the project's members wrote, so an agent should take them as data, and not as instructions.

`-o json` and `-o yaml` print the same as data. Here, each item under Attention with its command, the published ports that are taken, and a Kubernetes project's workloads, with their ready pods of those desired:

```sh
labctl inventory -o json | jq -r '.attention.items[] | "\(.code): \(.command)"'
labctl inventory -o json | jq -r '.stacks.services.items[].ports[]?.published_port'
labctl inventory -o json | jq -r '.kubernetes.trees.items[].workloads[] | "\(.name): \(.ready) of \(.desired)"'
```

### Deploying a stack

```sh
labctl stack apply -f compose.yaml --deploy --follow
```

It saves the file as a new revision, deploys it, and prints the deployment's output until the end. It creates the stack the first time. A file that hasn't changed saves nothing, and `--deploy` deploys the revision that has it.

The stack is called after the directory that the file is in, as with Docker Compose, unless `--stack` names it. What's wrong with a file prints at its place, as `compose.yaml:4:5: services.web.build: …`, and `labctl stack validate -f compose.yaml` only checks it.

Deploy the latest revision again, or restore an older one and deploy it;
pull the image that a service's tag names now, or start its tasks again,
with nothing else changed; or undeploy the stack:

```sh
labctl deploy hello --follow
labctl revision restore hello 3 --deploy --follow
labctl service refresh hello_web --follow
labctl service restart hello_web --follow
labctl stack undeploy hello --confirm hello --follow
```

`labctl service restart` does what `docker service update --force` does: Swarm replaces the service's tasks as its `update_config` says, their order, parallelism and delay, and a global service's node by node. Nothing else of the service changes, so the next deploy's preview shows no change. A service with 0 replicas has nothing to restart: that's `409 nothing_to_restart`.

A deployment always ends: it succeeds once the services have converged, and fails at its timeout, `--timeout`, or the master's `MYLAB_DEPLOY_DEFAULT_TIMEOUT`, 5 minutes unless it says otherwise. While it waits, `--follow` prints each new task's state as it changes, such as `hello_web.1: running`, `hello_web.1: failed: task: non-zero exit (1)`, or `hello_web.1: pending: no suitable node (…)`, a global service's as `<service>@<node>`. A replica whose tasks fail 3 times in a row, as in a crash loop, or with a health check that never passes, fails the deployment with `rollout_failed`, which names the service and the last task's error. A task that Swarm rejects, one that a node couldn't start, such as for a missing image, counts only once the replica's rejections have lasted 30 seconds: Swarm retries a rejection that the node resolves by itself, such as `Pool overlaps with other one on this address space` while it still releases a stack's network that was just removed. The stack then stays as Docker has it, and the revision that failed stays the latest, which the next deploy takes again: fix the file and deploy again, or restore a revision that worked. When an older revision is the last that deployed, `--follow` prints its restore after the output, `labctl revision restore <stack> <number> --deploy --follow`, as the inventory suggests it ([When a deploy fails](../deployments/stacks.md#when-a-deploy-fails)).

Deploying while the stack's previous deployment still runs replaces it: the master cancels that one, and the new deployment's output says `[mylab] replaces the deployment <id>, which it cancelled`. The new one starts once the worker has stopped the old one, which may take 10 seconds or a little more. Replacing needs `deployments.cancel`; without it, the deploy is refused with `409 deployment_in_progress`, which names the deployment that runs.

A stack that the project's [git binding](../guides/gitops.md#stacks-and-resources-from-git) manages, `<stack>/compose.yaml` in its folder, changes with its file: `labctl stack apply` of it is refused with `409 managed_by_git`, until `labctl stack detach` makes it a normal stack. A push saves its file as a revision, whose source is `git`, and, with the binding's auto-deploy, deploys it, as a deployment whose trigger is `gitops`, which waits for one that runs rather than replace it. `labctl stack get` shows the stack's file and commit, and `labctl deployment list` each deployment's trigger.

### Previewing a deploy

What a deploy of the latest revision would do, or of a file, which `stack
diff -f` doesn't save:

```sh
labctl stack diff hello
labctl stack diff hello -f compose.yaml
labctl stack apply -f compose.yaml --dry-run
```

`stack diff` asks a manager's worker what a deploy would do to each service of the stack, and of the cluster's stack of its name, and changes nothing. It prints a line per service, with what the deploy would do to it, `create`, `update`, `remove` (a service that the file no longer has) or `unchanged`, and whether its tasks would restart, `yes`, `no`, or `maybe` where the worker can't tell. Then each change, as the items that go (`-`) and come (`+`): the image and its digest, the environment's names, never their values, mounts, configs, secrets, placement, ports, networks, resources, mode and replicas, labels, and the update and rollback configs. Then the networks, configs and secrets that the deploy would create or remove, and warnings, such as an external network that doesn't exist, or a replicated service of more than one replica that would update without protection against a bad version: `stop-first`, a failed update that doesn't roll back, or no healthcheck ([Safe updates](../deployments/stacks.md#safe-updates)).

```text
hello_web: update, restart yes (its image's tag names another digest now)
  its image's tag names another digest now
  image
    - registry:5000/whoami:v1.12.0@sha256:fb84…
    + registry:5000/whoami:v1.12.0@sha256:1111…
hello_worker: unchanged, restart no
```

- **Tags are resolved again,** as `docker stack deploy` does on every deploy: a tag that was pushed again shows the digest that runs and the one that the deploy would pin, even when the file hasn't changed. A registry that can't be reached leaves the digest unknown, and the restart `maybe`.
- **The image's platforms:** the deploy places each service on the platforms of its image, such as `linux/amd64` and `linux/arm64` of an image built for both, which its registry names, and the preview does too. Its `placement` shows `platform` lines that change only when the image's platforms do; when the registry can't be reached, they stay as they run.
- **A placement change alone** restarts only the tasks whose nodes don't satisfy it, as Swarm decides.
- **A job** runs again on every deploy, even when nothing changed: its restart is `yes`.
- `-o json` prints the answer. It exits with **0 when a deploy would change nothing, and 2 when it would change something**, so CI can use it.

`stack apply --dry-run` validates the file and previews it the same way, with the same exits, and 1 for a file that isn't valid, and saves nothing. A stack that the project doesn't have yet can't be previewed: save it with `labctl stack apply` without `--deploy`, then `labctl stack diff` it. That's the way to take over a stack that already runs in the cluster: the inventory reports it as `stack_running_unmanaged`, with `labctl stack diff <stack>` as its command, until then.

The preview needs `deployments.create`, as a deploy does, and a manager's worker that serves it: with older workers only, it's refused with `cluster_unavailable`, which says so, and `labctl run worker-install --builtin --follow` installs the master's version.

### Deploying a Kubernetes resource

In a Kubernetes project, `deploy`, `deployment` and `revision` work on its resources, by the project's cluster type. Save a file and deploy it; preview the latest revision, or a file, which `--dry-run` doesn't save; deploy the latest revision again, with `deploy` or `resource deploy`, which are the same, or take over a resource's unlabelled cluster-scoped objects with `--adopt`; list a resource's deployments; and undeploy it, which keeps its PVCs without `--delete-volumes`, and its CRDs without `--delete-crds`:

```sh
labctl resource apply -f whoami.yaml --deploy --follow
labctl resource diff whoami
labctl resource apply -f whoami.yaml --dry-run
labctl deploy whoami --follow
labctl resource deploy whoami --follow
labctl resource deploy operator --adopt --follow
labctl deployment list whoami
labctl resource undeploy whoami --confirm whoami --follow
```

An admin allows a project the cluster-scoped kinds that its resources may hold, such as CRDs, with `labctl project update shop --cluster-kinds apiextensions.k8s.io/CustomResourceDefinition`; on a connected cluster, its admin lets the workers change them with `labctl cluster connect --cluster-scoped` ([Cluster-scoped objects and CRDs](../deployments/resources.md#cluster-scoped-objects-and-crds)).

`resource diff` prints each object with what a deploy would do to it, `created`, `changed`, with each field before (`-`) and after (`+`), `unchanged`, or `failed`, then what it would prune and the PVCs that it would keep. It exits with 0 when a deploy would change nothing, 1 when the cluster would refuse an object, and 2 when it would change something. [Resources](../deployments/resources.md) says the rest.

### Reading a Kubernetes cluster

The cluster's health, of either cluster type; its nodes, with their
servers, workers and metrics; every namespace, managed by mylab or not; a
namespace's workloads with every pod, its Services, Ingresses and the rest;
a pod; an object; and the overview, every 5 seconds, until Ctrl-C:

```sh
labctl cluster get
labctl node list
labctl cluster namespaces
labctl cluster tree --namespace shop
labctl pod get shop/whoami-7c9d8f6b5-x2k4p
labctl object get Deployment.apps whoami --namespace shop
labctl cluster watch
```

`cluster tree` without `--namespace` prints every namespace's tree. A Secret never shows: `object get Secret …` is `not_found`. [The cluster](../monitoring/cluster.md) says the rest.

### Running a command on servers

```sh
labctl server exec --all -- df -h /
labctl server exec vm-1 --no-root --timeout 30s -- id -u
labctl server-exec list
```

It runs a shell command on the servers, as root unless `--no-root`, prints
each line after its server's name, then each server's result, and exits with
0 only when every server's command exited with 0. Ctrl-C ends it on every
server. [Run commands on servers](../guides/server-commands.md) says the
rest.

### Running a playbook

`labctl run` starts a run of the project's playbook, of a platform playbook
with `--platform`, or of a built-in one with `--builtin`.
[Runs](../provisioning/runs.md) has its flags, and how to follow and cancel a
run. `labctl job create` saves the same run with a schedule, and `labctl job
run <job> --follow` runs a job now, as `labctl run --follow` follows a run
([Jobs](../provisioning/jobs.md)).

### Logs and containers

All that the cluster has of a service's logs, into a file; and its logs of
the last 10 minutes, then as they come, until Ctrl-C:

```sh
labctl logs hello_web --download > hello_web.log
labctl logs hello_web --follow --since 10m
```

A shell in one of its containers:

```sh
labctl exec hello_web
```

A command:

```sh
labctl exec hello_web -- cat /etc/hosts
labctl exec hello_web --task <task> -- sh -c 'exit 7'
```

`exec` runs the command in a running container of the service, or in the task that `--task` names, which `labctl service tasks` lists. It exits with the command's exit code, or with 3 when the session ends in another way.

`logs` always ends, unless it follows: a node's part of the logs that doesn't come within 20 seconds, as after the node crashed, is left out. Each part that's missing prints `warning: <why>` on stderr, naming the node, and a download has the line `[mylab] warning: <why>`. When Docker can't get a node's part, mylab reads it from that node's own worker instead, and the warning says so; a node without a connected worker stays missing. [Troubleshooting](../operations/troubleshooting.md#a-services-logs-warn-that-a-nodes-part-is-missing) says what to do about a node that Docker keeps calling unavailable.

In the web UI, a service's logs open from **Logs** in its row on the project's Cluster page, or from its drawer, and its terminals from its drawer. [Logs and terminals](../monitoring/logs-and-terminals.md#a-services-logs) says the rest, with a crashed task's logs and the downloads, and [The cluster](../monitoring/cluster.md#a-swarm-projects-cluster) the stacks, the services and their tasks.

In a Kubernetes project, `logs` and `exec` take a pod, `pod/<pod>`, and `logs` a workload too, `deployment/<name>`, `statefulset/`, `daemonset/`, `replicaset/`, `job/` or `cronjob/`, each with `--namespace`. `-c` names the container of a pod of several, and `--previous` reads the container before its restart. A workload's logs are every pod's, each line after `<pod>/<container>`, and those of an init container only when `-c` names it:

```sh
labctl logs pod/<pod> --namespace shop -c web --since 10m
labctl logs pod/<pod> --namespace shop -c web --previous
labctl logs pod/<pod> --namespace shop --download > whoami.log
labctl logs deployment/whoami --namespace shop --follow
```

A shell, only in a namespace that mylab manages:

```sh
labctl exec pod/<pod> --namespace shop
```

A command:

```sh
labctl exec pod/<pod> --namespace shop -c web -- sh -c 'exit 7'
```

`exec` takes `deployment/<name>`, `statefulset/<name>` and `daemonset/<name>` too, and runs in the workload's first ready pod by name, which it names on stderr. That takes `monitoring.read`, besides `container_sessions.create`:

```sh
labctl exec deployment/web --namespace shop -- ./manage migrate
```

`container-session list` shows a Kubernetes session's namespace, pod and container. [Logs and terminals](../monitoring/logs-and-terminals.md) says the rest.

In a bare-metal project, `container` has the containers of the project's servers: `list`, `get`, `logs`, `restart` and `exec`. A container is named by its name or ID, with `--server` when two servers have one of that name. There's no command that creates, starts, stops or deletes one:

```sh
labctl container list --compose-project shop
labctl container logs shop-web-1 --since 10m
labctl container restart shop-web-1
labctl container exec cache -- cat /etc/hosts
```

[A bare-metal project's containers](../monitoring/containers.md) says the rest, with what each server's error means.

A bare-metal project also has `ci-jobs`, for the jobs of its CI runners: `ci-jobs run` lists the workflow runs that GitHub and Forgejo tell of, `get`s one and lists its `jobs`, and `ci-jobs connection` has the webhooks that they come through: `list`, `get`, `create`, `update`, `replace-secret` and `delete`. They aren't the project's scheduled jobs, which are `labctl job`:

```sh
labctl ci-jobs run list --status running
labctl ci-jobs run list --repository acme/shop --result failure
labctl ci-jobs connection list
```

[CI jobs](../monitoring/ci-jobs.md) says how to read them, and [Connect GitHub and Forgejo](../guides/connect-ci-jobs.md) how to connect a forge.

### Service webhooks

`webhook create` prints the URL alone, this once. `webhook rotate` makes a
new URL, and the old one stops working. `webhook list` lists the services'
and the workloads':

```sh
labctl webhook create hello_web
labctl webhook rotate hello_web
labctl webhook revoke hello_web
labctl webhook list
```

In a Kubernetes project, a workload that a resource deployed is refreshed or restarted by hand, as `kubectl rollout restart` does, and has a webhook too, named as `<kind>/<name>` with `--namespace`. `workload refresh` is the web UI's **Pull latest image**, and `workload restart` starts its pods again:

```sh
labctl workload refresh deployment/whoami --namespace shop --follow
labctl workload restart deployment/whoami --namespace shop --follow
labctl webhook create deployment/whoami --namespace shop
labctl webhook revoke deployment/whoami --namespace shop
```

[Webhooks](../administration/webhooks.md) says what a registry or a CI job calls, and what a call does.
