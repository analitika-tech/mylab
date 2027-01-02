---
title: Install mylab
description: Put the mylab master on a new server, with Docker, a domain and the installer, create the first admin, and log in with labctl.
---

The master gets a server of its own. This page uses one at Hetzner Cloud,
but any Linux server with a public address will do.
[Install the master](../operations/install.md) has every detail and option.

`203.0.113.10` stands for your server's address, and `mylab.example.com` for
your domain. Replace both in the commands.

## 1. Create the server

In Hetzner's console, create a server with **Ubuntu 24.04**, 2 vCPUs and
4 GB of memory, add your SSH key, and call it `mylab-master`. Its page shows
its address:

![The server mylab-master in Hetzner's console, with its IPv4 address under its name](../images/first-steps/hetzner-server.webp)

## 2. Install Docker

Sign in to the server:

```sh
ssh root@203.0.113.10
```

There, install Docker with its own script:

```sh
curl -fsSL https://get.docker.com | sh
```

Check that both Docker and Compose answer with a version:

```sh
docker version && docker compose version
```

## 3. Point your domain at the server

Where your domain's DNS is, add an **A** record with the server's address.
At Cloudflare, it looks like this:

![Cloudflare's form for an A record: the name mylab, the server's IPv4 address, and the proxy off, DNS only](../images/first-steps/dns-record.webp)

At Cloudflare, turn the proxy off, so that it says **DNS only**. Otherwise
the domain points at Cloudflare rather than at your server, and the
installer warns you about it.

## 4. Meanwhile, download labctl

A new record takes a moment to spread. Use it to install `labctl` on your
own computer, not on the server.

**macOS,** with Apple silicon. For an Intel Mac, replace `arm64` by `amd64`:

```sh
curl -fsSLo labctl https://github.com/analitika-tech/mylab/releases/latest/download/labctl-darwin-arm64 && sudo mkdir -p /usr/local/bin && sudo install -m 0755 labctl /usr/local/bin/labctl && rm labctl
```

**Linux,** on amd64. For arm64, replace `amd64` by `arm64`:

```sh
curl -fsSLo labctl https://github.com/analitika-tech/mylab/releases/latest/download/labctl-linux-amd64 && sudo mkdir -p /usr/local/bin && sudo install -m 0755 labctl /usr/local/bin/labctl && rm labctl
```

**Windows:** wait until mylab runs, then follow
[Install labctl](../cli/install.md).

Check it:

```sh
labctl version
```

Later, your own master offers `labctl` too, in its own version, under
**Command line**:

![The Command line page of the web UI, with the command that installs labctl](../images/first-steps/command-line.webp)

## 5. Run the installer

Back on the server, run:

```sh
curl -fsSL https://github.com/analitika-tech/mylab/releases/latest/download/install.sh | sh
```

It checks the server, then asks for three things:

- **The domain:** yours, such as `mylab.example.com`.
- **Set up email now?** Enter, for no. You can
  [add it later](../operations/install.md#email); until then, you're the
  only user.
- **Install?** `y`.

If it warns that the domain points somewhere else, correct the DNS record
first. At the end, it says what's left to do:

```text
mylab 0.10.0 runs, in /opt/mylab.
Checking https://mylab.example.com: the certificate can take a minute.
https://mylab.example.com works.

What's left to do
1. Create the first admin: open https://mylab.example.com/setup
   Setup token: mlb_…
2. Keep a copy of the encryption key somewhere safe, such as a password manager. Without it, the secrets in mylab and in its backups are lost. This shows it:
   cat /opt/mylab/secrets/mylab_kek
```

> [!IMPORTANT]
> Do the second point now: put the encryption key in your password manager.

## 6. Create the first admin

Open `https://mylab.example.com/setup`. Paste the setup token, give your
email address and name, and choose a password of at least 12 characters.

![The page Set up myLab, with the setup token, email, display name and password](../images/first-steps/setup.webp)

Choose **Create admin**. You're signed in, and mylab is empty:

![The Projects page after the setup, without any project yet](../images/first-steps/setup-done.webp)

**If the site doesn't open** although the record is right, your computer may
remember that the domain didn't exist. Flush its DNS cache, then reload the
page.

macOS:

```sh
sudo dscacheutil -flushcache; sudo killall -HUP mDNSResponder
```

Linux, with systemd-resolved:

```sh
sudo resolvectl flush-caches
```

Windows:

```powershell
ipconfig /flushdns
```

If it still doesn't open, see
[The domain doesn't open after installing](../operations/troubleshooting.md#the-domain-doesnt-open-after-installing).

## 7. Log in with labctl

On your own computer:

```sh
labctl login https://mylab.example.com
```

It opens your browser, and prints a code:

```text
Open this URL, and approve the login if it shows this code:

  URL:  https://mylab.example.com/device?code=ABCD-EFGH
  Code: ABCD-EFGH
```

Check that the browser shows the same code, and choose **Approve**.

## Check that it worked

```sh
labctl auth status
```

It shows who you are, and on which master.

> [!IMPORTANT]
> **From here on, work with `labctl`, and with an AI agent in the harness of
> your choice.** Creating SSH keys and servers, running playbooks, deploying:
> all of it is meant to be done that way, and it's faster than clicking
> through the web UI. The web UI is there for you to monitor what's being
> done. The next pages show each step in both, so that you see what happens.

## Next

[Create a project](project.md).
