---
title: Running the master
description: Health checks, logs, retention, settings and stopping, the labctl downloads, and keeping webhook tokens out of access logs.
---

What to watch and change while the master runs. Every command runs in the deployment's directory, as [Install the master](install.md) lays it out.

## Health, logs and settings

- **Health:** `/healthz` answers while the process is alive, and `/readyz` with 200 when the database, the KEK and the worker binaries are in order, or 503, with the failed checks named, and the reasons in the log. The image's `HEALTHCHECK` runs `mylab-master healthcheck`, which fetches `/readyz`, so `docker compose ps` shows the master `healthy` or `unhealthy`. `/version` shows the master's version, its worker binaries' version, and the oldest worker version that it accepts.
- **Logs:** `docker compose logs master`, as JSON lines, and `docker compose logs caddy`. Docker keeps 5 files of 10 MB per container. `MYLAB_LOG_LEVEL` and `MYLAB_LOG_FORMAT` change the master's.
- **Retention:** the master deletes playbook runs, deployments and container sessions after `MYLAB_RUN_RETENTION`, 90 days by default, and audit events after `MYLAB_AUDIT_RETENTION`, 365 days.
- **Settings:** every `MYLAB_*` variable is in [Configuration](configuration.md). To set one, add it to the master's `environment` in an override, such as `compose.local.yaml` in `COMPOSE_FILE`, rather than editing `compose.yaml`, which upgrades replace. A secret goes in a file in `secrets/`, through a `*_FILE` variable.
- **Stopping:** `docker compose stop` gives the master 40s: it waits up to 30s for requests and runs to finish.

## Workers

Each managed server runs a worker, which connects to the master at `MYLAB_WORKER_URL`, the master's public URL by default, through Caddy. The master serves the worker binaries of its own version, which its image carries, and the built-in playbook `worker-install` installs them from it ([Install and upgrade workers](../guides/worker-install.md)). After an [upgrade of the master](upgrade.md), run `worker-install` again in every project.

## Service webhooks and access logs

A service's webhook URL holds its secret token in its path, `…/services/<name>/webhook/mlh_…`, because Docker Hub's and GitHub's webhooks can't send a header. The master never logs it: its access log names the route, `…/webhook/{token}`, not the path. A reverse proxy in front of it logs whole URLs, though, when its access log is on. The production Caddyfile has no `log` directive, so Caddy keeps no access log. To turn one on, keep the token out of it with Caddy's `filter` log encoder, in a [`Caddyfile` of your own](upgrade.md#a-file-that-you-edited), which updates leave alone:

```caddyfile
{$MYLAB_DOMAIN} {
	log {
		format filter {
			wrap json
			fields {
				request>uri regexp "/webhook/mlh_[a-z2-7]+" "/webhook/[redacted]"
			}
		}
	}
	reverse_proxy {$MYLAB_UPSTREAM:master:8080}
}
```

For another proxy, do the same with its own tools: nginx, for example, with a `map` of `$request_uri` that replaces the token, which its `log_format` then logs in place of `$request`. A URL that leaked anyway can be rotated, in the service's drawer or with `POST /api/v1/projects/<project>/services/<name>/webhook/token`, which stops the old URL at once.


## The command-line client

The master serves `labctl`, the command-line client, of its own version, for macOS, Linux and Windows, which its image carries. [Install labctl](../cli/install.md) installs it from your master with one command.

- **The downloads are public:** anyone who can reach the master can download `labctl`, at `/api/v1/cli/downloads/…`, without signing in. It holds no secret, and does nothing without a login. To keep them from the internet, refuse that path in your reverse proxy.
- **After upgrading the master,** users get the new one from it. An older `labctl` says when it doesn't fit any more, and how to update it.
- **`cli_binaries_unavailable`:** at startup, the master checks the files against their checksums and its own version. When that fails, it logs `the labctl binaries can't be served`, with the reason, and answers these downloads with a 503. Everything else works, and `/readyz` stays 200. `cli_version` in `/version` is empty then. Pull the image again, and recreate the container.
