---
title: Webhooks
description: A secret URL per Swarm service or Kubernetes workload, which a registry or a CI job calls when an image is pushed, so that the service or the workload runs the image that its tag names now; how to create, rotate and revoke one, what each registry sends, and what a trigger does.
---

A **webhook** is a secret URL that refreshes one thing when it's called: a
Swarm project's service, or a Kubernetes project's workload, a Deployment,
StatefulSet or DaemonSet that one of its resources deployed. A registry
calls it when an image is pushed, or a CI job does after its build. The
refresh is what **Pull latest image** does by hand: the image that the tag
names now runs, and nothing else of the deploy changes.

The URL holds a token, `mlh_…`, which is its only credential: anyone who has
it can refresh its target, and nothing else. myLab keeps only the token's
hash, so the URL is shown once, when it's created.

## Before you start

| To | You need |
|---|---|
| see a project's webhooks, create, rotate and revoke them | `webhooks.manage` |
| create or rotate one | `deployments.create` too, so that no one hands out a trigger they couldn't use themselves |
| pull the latest image by hand | `deployments.create` |

A webhook belongs to its target, by its name, not to who created it: it
keeps working when they leave the project. It outlives its target too: a
service or a workload that has gone keeps its webhook, which `labctl webhook
list` marks as not in the cluster, until it's revoked.

## A service's webhook

#### [Web UI](#tab/ui)

1. Open the service from the project's **Cluster** page: its drawer has a
   **Webhook** section.
2. Select **Create webhook**. The URL shows once, with a copy button, and how
   to set it up in Harbor, Docker Hub, GitHub, or a CI job.
3. **Rotate webhook** replaces the URL: the old one stops working at once.
   **Revoke webhook** removes it.

#### [labctl](#tab/cli)

`webhook create` prints the URL alone, this once. `webhook rotate` makes a
new URL, and the old one stops working:

```sh
labctl webhook create hello_web
labctl webhook get hello_web
labctl webhook rotate hello_web
labctl webhook revoke hello_web
```

---

The service must be of a stack of the project, in the cluster now. Its
refresh is a deployment of its stack: `docker service update --image` to the
stack's image, whose tag the registry resolves to its digest.

## A Kubernetes workload's webhook

A workload is named by its kind, `deployment`, `statefulset` or `daemonset`,
its name, and its namespace.

#### [Web UI](#tab/ui)

1. On the project's **Cluster** page, choose the workload's name in its
   namespace: its drawer opens, with its **Webhook** section.
2. Choose **Create webhook**. The drawer shows the URL once, with **Copy**,
   and how to set it up: copy it now, no page shows it again.
3. **Rotate webhook** gives it a new URL, on a page that warns that the old
   one stops working at once; **Revoke webhook** revokes it.

**Administration → Webhooks** lists the workloads' webhooks, "Deployment
shop/whoami", each linked to its drawer, with **Revoke**.

#### [labctl](#tab/cli)

`webhook list` lists the services' webhooks and the workloads':

```sh
labctl webhook create deployment/whoami --namespace shop
labctl webhook get deployment/whoami --namespace shop
labctl webhook rotate deployment/whoami --namespace shop
labctl webhook revoke deployment/whoami --namespace shop
labctl webhook list
```

---

Only a workload that a resource of the project deployed has one: another,
such as CoreDNS in `kube-system`, is refused with
`422 workload_not_managed`. Its refresh is a deployment of the resource: see
[Pull latest image](../monitoring/cluster.md#pull-latest-image).

## What calls it

Paste the URL where the registry or the CI job sends its webhooks:

| From | Where | How |
|---|---|---|
| Harbor | the project's **Webhooks** | Endpoint URL, no Auth Header, the event **Artifact pushed** |
| Docker Hub | the repository's **Webhooks** | the URL |
| GitHub | the repository's or organization's **Settings → Webhooks** | Content type `application/json`, the events **Packages** or **Registry packages**, no Secret |
| a CI job | its last step, after the push | `curl -fsS -X POST "$MYLAB_WEBHOOK_URL"`, with the URL in a secret variable of the CI's |

The call answers `202` with what it did:

- **`started`**: the refresh's deployment was created, and runs.
- **`queued`**: another deployment of the stack, or of the resource, runs:
  the refresh starts once it ends, and the calls that come meanwhile join
  it.
- **`ignored`**, with why: a registry's push of another image than the
  target's, one of a workload's images for a workload; Harbor's other events
  or GitHub's ping; an image pinned by its digest alone, which never moves
  (`pinned`); a service that has gone (`service_not_found`), or a workload
  that has gone, or that no resource deploys any more
  (`workload_not_found`). Any other body, an empty one too, refreshes.

A token that isn't the target's is `404 webhook_not_found`, whether the
target exists or not. A token triggers 30 times a minute at most, and each
address 120 times: then `429`. The master never logs the token.

## Related

- [The cluster](../monitoring/cluster.md): Pull latest image for a workload.
- [Resources](../deployments/resources.md): what deploys a workload, and
  its deployments.
- [Using labctl](../cli/usage.md#service-webhooks).
