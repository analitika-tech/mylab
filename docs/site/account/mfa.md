---
title: Multi-factor authentication
description: "Add an authenticator app to your account, so that each sign-in needs a code after your password or link; recovery codes, the lockout, turning it off, a lost app, and MFA that the master requires."
---

With **multi-factor authentication** (MFA) on, signing in takes two steps:
your password, or a sign-in link from your email, and then a 6-digit code
from an authenticator app on your phone, such as Google Authenticator,
Microsoft Authenticator, 1Password or Aegis. Whoever gets into your
mailbox, or learns your password, still can't sign in as you.

The codes are TOTP codes (RFC 6238): each lasts 30 seconds, and works once.
Your **recovery codes** stand in for a code when you don't have your phone:
10 of them, each working once.

[Single sign-on](../admin/single-sign-on.md) asks for no code of mylab's: your
organization's provider has its own second step.

## Before you start

- **Install an authenticator app** on your phone.
- **Only a session manages MFA:** sign in to the web UI. A personal access
  token gets a 403 `session_required`.

| To | You need |
|---|---|
| turn MFA on or off, make new recovery codes | a session |
| reset another user's MFA | `users.manage`, and every platform permission that the user holds |

## Turn MFA on

#### [Web UI](#tab/ui)

1. Open your **Account** page, from the menu under your name.
2. Under **Two-factor authentication**, choose **Set up an authenticator**.
3. Scan the QR code with your authenticator app. If you can't scan it, type
   the key below the code into the app instead.
4. Type the 6-digit code that the app shows, and choose **Turn on MFA**,
   within 10 minutes.
5. Save your **recovery codes**: copy them, or download them as a text
   file, into your password manager or somewhere safe. They're shown only
   this once. Check **I've saved them**, and choose **Done**.

#### [labctl](#tab/cli)

`labctl` doesn't turn MFA on: the web UI shows the QR code to scan, and the
recovery codes to save. Once it's on, `labctl` shows it, as **MFA: true**
in both:

```sh
labctl account get
labctl auth status
```

---

Turning MFA on signs you out everywhere else, as a password change does:
your other browsers, and `labctl` too. Log `labctl` in again with
`labctl login`. Your personal access tokens keep working.

## Sign in with a code

After your password, or after you open a sign-in link, the web UI asks for
the code: type the one that your app shows now. Each code works once, so
if a code was just used, wait for the next one.

The second step lasts 5 minutes. After that, or after 5 wrong codes, sign
in again from the start.

- **Without your phone,** choose **Use a recovery code** and type one of
  your recovery codes, with or without its hyphens. It works once, and
  mylab emails you that it was used, with how many you have left.
- **`labctl login`** asks for no code: you approve it in a browser that
  already passed the second step.

### The lockout

Five wrong codes for your account within 15 minutes lock the second step
for 15 minutes, even for the right code, and mylab emails you. Someone who
gets that far knows your password or has your mailbox: if it wasn't you,
change your password if you have one, secure your mailbox, and tell your
admin.

If it was you, check that your phone's clock is set automatically: codes
depend on the time.

## Make new recovery codes

#### [Web UI](#tab/ui)

1. On your **Account** page, under **Two-factor authentication**, choose
   **New recovery codes**.
2. Type a code from your app, or one of your recovery codes, and confirm.
3. Save the 10 new codes. The old ones stop working.

#### [labctl](#tab/cli)

The web UI makes new recovery codes, and shows them once.

---

## Turn MFA off

#### [Web UI](#tab/ui)

1. On your **Account** page, under **Two-factor authentication**, choose
   **Turn off**.
2. Type a code from your app, or one of your recovery codes, and confirm.

#### [labctl](#tab/cli)

The web UI turns MFA off, with a code.

---

A wrong code counts towards the lockout, as at sign-in. When the master
requires MFA, you have to set it up again at your next sign-in.

## A lost authenticator app

- **With your recovery codes:** sign in with one, then turn MFA off and on
  again with your new phone, or make new recovery codes.
- **Without them:** ask an admin to reset your MFA. You sign in without a
  code again, and mylab emails you that it was reset.

#### [Web UI](#tab/ui)

An admin opens **Administration → Users**, the user, and chooses
**Reset MFA**.

#### [labctl](#tab/cli)

```sh
labctl user mfa reset someone@example.com
```

---

Only an admin resets an admin's MFA, and nobody resets their own: turn it
off with a code instead. For an admin who lost both the app and the
recovery codes, the master's operator resets it on the host, with the
password: [Resetting the admin's password](../operations/keys.md#resetting-the-admins-password).

## When the master requires MFA

With `MYLAB_MFA_REQUIRED=true` ([configuration](../operations/configuration.md#sessions)),
every user must have MFA on. Until you turn it on, every page of the web
UI takes you to set it up, and the API answers 403
`mfa_enrollment_required` to everything but your account, setting up MFA,
and signing out. That includes your personal access tokens, and approving
a `labctl login`.

[Single sign-on](../admin/single-sign-on.md#mfa-is-the-providers) is the
exception: in a session from it, you need no authenticator app here, since
MFA is the provider's to ask for.

## When it goes wrong

| What you see | What to do |
|---|---|
| `invalid_mfa_code` | the code is wrong, or was used already: wait for the app's next code. Check that your phone's clock is right |
| `invalid_or_expired_challenge` | the second step expired after 5 minutes, or 5 wrong codes ended it: sign in again |
| `mfa_locked` | 5 wrong codes in 15 minutes locked the second step: wait 15 minutes |
| `mfa_enrollment_not_started` | the set-up waited more than 10 minutes for a code: start it again |
| `mfa_enrollment_required` | the master requires MFA: set it up on your account page |

## Related

- [Personal access tokens](tokens.md), which MFA doesn't change.
- [Log in with labctl](../cli/login.md).
