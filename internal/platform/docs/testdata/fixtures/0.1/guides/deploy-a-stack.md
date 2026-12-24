---
description: Write a stack, deploy it to the project's cluster, and follow the deploy.
---

# Deploy a stack

A stack is a Compose file that the project's cluster runs.

![The flow of a deploy](../images/deploy-flow.svg)

## Before you start

You need a project whose cluster is formed: see
[Install labctl](../getting-started/install.md#on-linux).

## Write the stack

```yaml
services:
  web:
    image: traefik/whoami:v1.10
    ports:
      - "8000:80"
```

| Field | Means |
| --- | --- |
| `image` | the image, with its tag |
| `ports` | what the cluster publishes |

## Deploy

Deploying a stack starts a deployment, which runs on a manager:

```sh
labctl stack deploy hello --file stack.yaml
```

## Follow it

The deployment's output streams until it ends. ~~Polling~~ isn't needed.
Back to [before you start](#before-you-start).
