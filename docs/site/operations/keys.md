---
title: Keys and access
description: Rotate the key-encryption key, and reset the admin's password.
---

## Rotating the KEK

Replace the KEK when it may have leaked, or as a policy. The master re-wraps its data keys under the new KEK; the secrets themselves stay as they are. `compose.previous-kek.yaml` gives the master the old KEK as `MYLAB_KEK_PREVIOUS_FILES` meanwhile.

Paste each block on its own: `sudo`, which may ask for your password, and `docker compose exec`, which gives the master's command the terminal, end their blocks, so that neither takes the lines after it.

1. **The current KEK becomes the previous one,** and a new KEK the current one, which belongs to uid 10001:

   ```sh
   sudo mv secrets/mylab_kek secrets/mylab_kek_previous
   ```

   ```sh
   (umask 077 && openssl rand -base64 32 >secrets/mylab_kek) && sudo chown 10001:10001 secrets/mylab_kek
   ```

2. **Start the master with both,** and re-wrap every data key under the new one. `keys rotate` prints counts; a second run re-wraps nothing. If `.env` sets `COMPOSE_FILE`, add `compose.previous-kek.yaml` at the end of its list instead:

   ```sh
   COMPOSE_FILE=compose.yaml:compose.previous-kek.yaml docker compose up -d
   ```

   ```sh
   docker compose exec master mylab-master keys rotate
   ```

3. **Start it with the new KEK alone,** and check that it's ready:

   ```sh
   docker compose up -d
   curl -fsS "https://$(sed -n 's/^MYLAB_DOMAIN=//p' .env)/readyz"
   ```

Keep a copy of the new KEK, and move `secrets/mylab_kek_previous` off the host, to wherever the KEKs are kept, as long as backups from before the rotation exist. Both belong to uid 10001, so reading them takes `sudo`; `head` prints each under its name:

```sh
sudo head secrets/mylab_kek secrets/mylab_kek_previous
```

Then delete the previous one here:

```sh
sudo rm secrets/mylab_kek_previous
```

### A backup from before a rotation

Its data keys are wrapped by the previous KEK. `update.sh --rollback` says so when the [backup of the last update](backup.md#the-backups-of-an-update) needs one, with its ID, and changes nothing until it's there. The master's log names the KEKs that it has by the same ID, as `kek_id`.

Put the previous KEK back in `secrets/mylab_kek_previous`, in the deployment's directory. This asks for it, and shows what you type:

```sh
sudo sh -c 'umask 077; printf "Previous KEK: "; IFS= read -r kek && printf "%s\n" "$kek" >secrets/mylab_kek_previous; chown 10001:10001 secrets/mylab_kek_previous'
```

Run the rollback again. It starts the old version with both keys, and then asks you to run `keys rotate` and to start the master with the new KEK alone, as steps 2 and 3 above do.

## Resetting the admin's password

There's no password reset by email. If the admin's password is lost, or the account is locked after too many failed sign-ins, reset it on the host:

```sh
docker compose exec master mylab-master admin reset-password --email admin@example.com --generate
```

It prints a new password once, ends the lockout, and signs the user out everywhere. Without `--generate`, it asks for the new password twice, without echo.

If the admin also lost their authenticator app and their recovery codes, add `--reset-mfa`: it turns off their [MFA](../account/mfa.md), so that they sign in with the password alone, and add their app again on their account page.

```sh
docker compose exec master mylab-master admin reset-password --email admin@example.com --generate --reset-mfa
```
