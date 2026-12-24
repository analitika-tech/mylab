---
title: Log in with labctl
description: Log labctl in to a master through the web UI, or with a personal access token in CI, check and end its session, and switch between masters with contexts.
---

`labctl` logs in through the web UI, as a device login: it never asks for a
password, and gets a session of its own, which you approve in your browser.

## Log in

```sh
labctl login %%public_url%%
```

It prints a code and a URL, and opens the URL in your browser. Sign in there
as you always do, check that the page shows the same code, and choose
**Approve**. Then `labctl` has a session of its own.

- **Without a browser,** such as over SSH, or with `--no-browser`, it only
  prints the URL: open it in any browser, on any machine.
- **Without a URL,** it logs in to the master in `MYLAB_URL`, or else to the
  current one again.
- **`http://`** is refused, since it would send your session in the clear,
  except for this machine's own addresses, or with `--allow-insecure`.
- **With [MFA](../account/mfa.md) on,** `labctl` asks for no code: you
  sign in to the browser with your code, and the browser approves the login.
  When the master requires MFA, set it up in the browser first: until then,
  the browser can't approve a login.

## Your session

The session is an ordinary one: your account page lists it as
`labctl on <your machine>`, and can revoke it. It ends after 7 days without
use, and 30 days after the login in any case, unless your master is set up
otherwise.

`auth status` says who you are, what you may do, and when the session ends.
`logout` signs the session out, and deletes its token:

```sh
labctl auth status
labctl logout
```

When the session has ended, every command says to log in again, and exits
with 3.

## Contexts

Each master that you log in to is a context, called after its host, or as
`--context` says. The last login's is the current one, and `--context`
runs one command in another context:

```sh
labctl context list
labctl context use lab.example.com
labctl project list --context staging
```

The contexts are in `labctl/config.json` in your config directory:
`~/Library/Application Support` on macOS, `~/.config` on Linux, and
`%AppData%` on Windows. The file holds the sessions' tokens, so only you may
read it, and `labctl` refuses it otherwise. A token is only ever sent to the
master that issued it.

## In CI

Where nobody can approve a login, `labctl` uses a [personal access
token](../account/tokens.md), which you create with your session, limited to
the permissions and projects that the job needs. Set two variables in the
job, the token from the CI's secrets, and give `--project` to each command:

```sh
export MYLAB_URL=%%public_url%% MYLAB_TOKEN=mlp_…
labctl server list --project shop
```

`MYLAB_TOKEN` takes the place of the current context, unless `--context`
names one, and writes no config file. On a machine of your own, `labctl login
--token-file` keeps a token in a context instead, as it keeps a session.
With `-`, it reads the token from stdin, or asks for it, without echo, on a
terminal:

```sh
labctl login %%public_url%% --token-file -
```

A token never comes from a flag's value, which the shell's history keeps.
`labctl logout` deletes a token from the config without revoking it:
`labctl token revoke` does. When a token has expired or is revoked, every
command says so, and exits with 3. [Provision servers from
CI](../guides/provision-from-ci.md) is a whole job. A service's webhook
updates one service from a CI job with no token at all ([Using
labctl](usage.md#service-webhooks)).
