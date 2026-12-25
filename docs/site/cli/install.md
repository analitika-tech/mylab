---
title: Install labctl
description: Install labctl, the command-line client, from this master, on macOS, Linux or Windows, check it, and update it.
---

`labctl` covers a mylab master's API from a terminal. It's a single program
without dependencies, for macOS, Linux and Windows, on amd64 and arm64. It
signs in through the web UI, so it never asks for a password, and can do
what you can do there.

`labctl -h` lists the commands, and `labctl <command> -h` describes one, with
its flags.

## Install it

Your master serves the `labctl` of its own version, for every platform, so
the one that you get fits it. You don't need to sign in to download it. The
commands below are for this master, %%public_url%%, and so is **Command
line** in the web UI.

**macOS,** with Apple silicon. For an Intel Mac, replace `arm64` by `amd64`:

```sh
curl -fsSo labctl '%%public_url%%/api/v1/cli/downloads/darwin/arm64' && sudo mkdir -p /usr/local/bin && sudo install -m 0755 labctl /usr/local/bin/labctl && rm labctl
```

Use this command rather than a browser: macOS blocks an unsigned program
that a browser downloaded, but not one that `curl` did.

**Linux,** on amd64. For arm64, replace `amd64` by `arm64`:

```sh
curl -fsSo labctl '%%public_url%%/api/v1/cli/downloads/linux/amd64' && sudo mkdir -p /usr/local/bin && sudo install -m 0755 labctl /usr/local/bin/labctl && rm labctl
```

**Windows,** on amd64, in PowerShell. For arm64, replace `amd64` by `arm64`:

```powershell
$d = "$env:LOCALAPPDATA\Programs\labctl"; New-Item -ItemType Directory -Force $d | Out-Null; Invoke-WebRequest -UseBasicParsing '%%public_url%%/api/v1/cli/downloads/windows/amd64' -OutFile "$d\labctl.exe"
```

It puts `labctl.exe` in a directory of your own. Add that directory to your
`Path` once, and open a new terminal:

```powershell
[Environment]::SetEnvironmentVariable('Path', [Environment]::GetEnvironmentVariable('Path', 'User') + ";$env:LOCALAPPDATA\Programs\labctl", 'User')
```

Then `labctl version` prints the version, which is your master's. Next,
[log in](login.md).

## Check the download

The checksum of each download is at the same address, with `/sha256` after
it. To check the file before you install it, do it in steps. On Linux, the
check is `sha256sum -c`, in place of `shasum -a 256 -c`:

```sh
curl -fsSo labctl '%%public_url%%/api/v1/cli/downloads/darwin/arm64'
curl -fsS '%%public_url%%/api/v1/cli/downloads/darwin/arm64/sha256' | shasum -a 256 -c
```

When it prints `labctl: OK`, install it:

```sh
sudo install -m 0755 labctl /usr/local/bin/labctl && rm labctl
```

## Update it

Run the same command again. `labctl` supports the masters of its own major
and minor version. It warns about any other, and prints the command that
installs that master's own.

## Other ways to get it

GitHub releases have the same files, as `labctl-darwin-arm64`,
`labctl-windows-amd64.exe` and so on. From a clone of the repository,
`make build` builds `bin/labctl` for your machine, and `make cli-binaries`
builds every platform's into `dist/cli/`.

When the download fails with `cli_binaries_unavailable`, the master can't
trust the files that it would serve: an admin finds why in the master's
log ([Running the master](../operations/running.md#the-command-line-client)).
