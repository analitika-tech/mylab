---
title: Provision servers from CI
description: A CI job that creates a project's VMs with a platform playbook such as create-vm, adds them as servers, installs their workers and forms their cluster, with a personal access token that stays in CI and never goes onto a VM.
---

A project's servers can come and go without anyone at the web UI: a CI job
creates the VMs with a platform playbook such as `create-vm`, at a provider
or your own cluster ([Create servers with a platform
playbook](platform-playbook-servers.md)), adds them to the project, installs
their workers, and forms the cluster. It authenticates with a [personal
access token](../account/tokens.md), limited to the project and to the
permissions that this needs.

**The token stays in CI.** It never goes onto a VM: anyone with the cloud
console, or with access to the VM's metadata service, can read a VM's
user-data, and a token works as you, within its limits, until it expires.
Nothing here puts a secret on a VM: `worker-install` hands each worker a join
token of its own, which only the worker's standard input sees, and revokes it
once the run ends.

## Before you start

- **The platform playbook** that creates a VM exists, such as `create-vm`,
  and the VM's image authorizes the project's SSH key, as [Create servers
  with a platform playbook](platform-playbook-servers.md) sets up.
- **You know the VM's address before it exists:** CI chooses the VM's name
  and address, a DNS name or a fixed IP, and passes them to the playbook as
  extra vars. A run answers only with its output text, so CI doesn't read
  the address from it.
- **You know the VM's host key's fingerprint,** so that the master can check
  it: generate the VM's host keys in CI, pass them to the image through
  cloud-init, and keep their fingerprint; or read it from the provider's
  console.
- **A token of the preset `provisioning`,** limited to the project, created
  with a session and kept in your CI's secrets:

```sh
labctl token create ci-provisioning --preset provisioning --limit-project shop --expires-in 90d
```

Its permissions are those of the steps below, and nothing more:
`playbook_runs.execute` and `playbook_runs.read` to run the playbooks,
`servers.create`, `servers.read` and `servers.update` for the server,
`ssh_keys.read` for its key, `join_tokens.manage`, which `worker-install`
needs since it mints its workers' join tokens, and `workers.read`: project
permissions, as every token's are. A token can't be limited to one
playbook: with `playbook_runs.execute`, it may run every playbook of its
project.

## The job

`MYLAB_TOKEN` is the token, from the CI's secrets. The cluster's playbook is
`swarm-cluster` here, or `k3s-cluster`:

```sh
export MYLAB_URL=%%public_url%%
export MYLAB_TOKEN=…
P="--project shop"

labctl run create-vm --platform $P -e vm_name=web-3 -e vm_ip=10.0.0.23 --follow
labctl server create web-3 $P --address 10.0.0.23 --ssh-user debian --ssh-key deploy \
  --expected-host-key-fingerprint "SHA256:…"
labctl run worker-install --builtin $P --server web-3 --follow
labctl run swarm-cluster --builtin $P --follow
labctl worker list $P
```

Each `--follow` exits with 0 when the run succeeded, 1 when it failed and 2
when it was cancelled, so the job stops at the first failure. Run
`worker-install` before the cluster's playbook: `swarm-cluster` adds the
worker to the `docker` group.

Work on a schedule, such as a nightly backup or a weekly patching run,
doesn't need a CI cron: a [job](../provisioning/jobs.md) runs a playbook on
a schedule inside mylab, as its owner, and pauses when they lose what it
needs, or when the token that set it up ends. Keep CI for work that follows
a change, such as a commit.

## A VM that registers itself

If the VM must register its worker by itself, as from its own cloud-init,
give it a **join token**, never the personal access token. CI creates one
for a single worker, which expires soon:

```sh
labctl join-token create $P --max-uses 1 --expires-in-seconds 3600 --description "web-3"
```

`labctl join-token create` prints the join token alone, once. A join token
that a personal access token creates goes with it: it never expires after
the token, and it's revoked when the token is. The VM pipes it
into `mylab-worker register`, as [Install and upgrade
workers](worker-install.md#install-a-worker-by-hand) does by hand. A join
token can register workers in one project, and do nothing else. The server
must still be added to the project, as above, for the cluster's playbook to
reach it over SSH.

## When it goes wrong

| What you see | What to do |
|---|---|
| 403 `permission_denied` naming `join_tokens.manage` from `worker-install` | the token lacks it: create one with the preset `provisioning` |
| 404 `project_not_found` | the token is limited to another project, or `--project` names one that you don't see |
| 401 `token_expired` | the token has expired: create another, and replace it in the CI's secrets |
| 403 `session_required` | the command manages your account, which a token can't |

## Related

- [Personal access tokens](../account/tokens.md).
- [Jobs](../provisioning/jobs.md), for work on a schedule.
- [Create servers with a platform playbook](platform-playbook-servers.md).
- [Install and upgrade workers](worker-install.md),
  [swarm-cluster](swarm-cluster.md), [k3s-cluster](k3s-cluster.md).
