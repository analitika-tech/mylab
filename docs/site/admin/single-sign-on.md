---
title: Single sign-on
description: 'Let users sign in through your OpenID Connect provider: set it up, require it for email domains, unlink accounts, and what its errors mean.'
---

With **single sign-on**, users sign in to mylab through your
organization's OpenID Connect provider, such as Keycloak, Microsoft Entra
ID, Google Workspace, Okta or Dex, in place of a link by email. Admins set
the providers up under **Administration → Single sign-on**.

Signing in never creates a user. [Invite](#who-can-sign-in) people first:
their account at the provider signs them in once they accepted the invite.
Invites need [email](../operations/install.md#email) to be set up.

> [!IMPORTANT]
> The provider decides who signs in as whom: whoever proves an email
> address there signs in as the mylab user who has it, admins included. Add
> only a provider that you trust with that, and that verifies the
> addresses of its accounts.
>
> **Have the provider ask for MFA.** mylab never asks for a code after a
> single sign-on, not even with `MYLAB_MFA_REQUIRED=true`, and can't tell
> whether the provider did.

## Before you start

| To | You need |
|---|---|
| see the providers | `settings.read` |
| add, change or delete one | `settings.manage`, which only the platform role `admin` holds |
| see which accounts a user signs in with | `users.read` |
| unlink one | `users.manage`, and every platform permission that the user holds |

The master must reach the provider over HTTPS, with a certificate that the
master's system trusts. A private address is fine; a loopback or a
link-local one is refused.

## Register mylab at the provider

Create a client (an app registration, or an OAuth client) at your
provider, with:

| Setting | Value |
|---|---|
| Type | confidential, a web application with a client secret |
| Flow | authorization code, with PKCE (S256) if the provider asks |
| Redirect URI | the URL that you open mylab at, and `/sign-in/oidc/callback`, such as `https://mylab.example.com/sign-in/oidc/callback` |
| Scopes | `openid` and `email` |

The ID token must have the claims `email` and `email_verified`, and
`email_verified` must be `true`. Some providers leave `email_verified` out
until you add it to the token: mylab refuses the sign-in then.

## Add the provider

#### [Web UI](#tab/ui)

1. Open **Administration → Single sign-on**, and choose **Add provider**.
2. Give it the **name** that the sign-in page shows, such as `Company SSO`.
3. Fill in the **issuer**, exactly as the provider gives it, and the client
   ID and secret.
4. Choose **Add provider**.

#### [labctl](#tab/cli)

```sh
labctl oidc-provider create 'Company SSO' --issuer https://sso.example.com/realms/company --client-id mylab --client-secret-file -
labctl oidc-provider list
```

---

Saving reads the provider's discovery document, at the issuer's URL and
`/.well-known/openid-configuration`, and says what's wrong if mylab can't
use it. The client secret is stored encrypted, and never shown again.

The sign-in page then has a button, **Continue with Company SSO**.

## Who can sign in

- **The first time**, the account is linked to the active user who has its
  verified email address.
- **From then on**, the link decides, even if the address changes at the
  provider, or in mylab.
- **Nobody else:** without a user who has the address, the sign-in is
  refused (`sso_user_not_found`), and no user is created. Invite them, and
  have them accept the invite first. A disabled or removed user can't sign
  in either.

## MFA is the provider's

Single sign-on asks for no code of mylab's own [MFA](../account/mfa.md):
your provider's second factor is the one that counts, so require it there.
In Keycloak, for example, make the OTP step of the browser flow required.

With `MYLAB_MFA_REQUIRED=true`, that depends on how someone signed in, not
on who they are:

- **Through a provider**, they need no authenticator app in mylab. Neither
  do the `labctl login`s that they approve and the personal access tokens
  that they create in that session.
- **With a password, a link or an invite**, the same person must add one.
  Someone who just accepted their invite can sign out, and sign in through
  the provider instead.

## When sessions end

A session from single sign-on lasts as long as any other, but these end it
at once, for everyone who signed in through the provider:

- **disabling** the provider,
- **deleting** it,
- **changing its issuer**.

[Unlinking an account](#unlink-an-account) ends that user's sessions
through the provider. If you signed in through it yourself, you're signed
out too.

Sessions from a password or a link go on. So do the `labctl login`s that
were approved in an ended session, and the personal access tokens that were
created in it, as when you revoke a session of yours. To cut someone off
altogether, disable them under **Administration → Users**, which ends all
of these.

## Require it for an email domain

A provider can **enforce** email domains. Users with an address there who
ask for a sign-in link get an email that tells them to use single sign-on
instead. They can't sign in through another provider either, unless that
one enforces the domain too.

#### [Web UI](#tab/ui)

On the provider's page, fill in **Enforced email domains**, such as
`example.com`, and save. A subdomain, such as `eu.example.com`, is a
domain of its own.

#### [labctl](#tab/cli)

```sh
labctl oidc-provider update 'Company SSO' --enforced-domains example.com,example.org
labctl oidc-provider update 'Company SSO' --enforced-domains ""
```

---

Try the sign-in yourself before you enforce a domain. Passwords keep
working whatever is enforced, so the first admin, who has one, can still
sign in when the provider is down. Accepting an invite works too.

## Change, disable or delete a provider

#### [Web UI](#tab/ui)

Open the provider under **Administration → Single sign-on**. Leave the
client secret empty to keep the stored one. Clear **Enabled** to stop its
sign-ins, and what it enforces.

#### [labctl](#tab/cli)

```sh
labctl oidc-provider update 'Company SSO' --client-secret-file -
labctl oidc-provider disable 'Company SSO'
labctl oidc-provider enable 'Company SSO'
labctl oidc-provider delete 'Company SSO'
```

---

- **A new issuer** needs the client secret again, and unlinks every
  account: the same subject is someone else at another issuer.
- **A new issuer, disabling and deleting** sign out everyone who signed in
  through the provider: [When sessions end](#when-sessions-end).
- **Deleting** a provider deletes its links. Users who sign in through
  another one, or through this one added again, are linked anew.

## Unlink an account

A user has one account at each provider. When someone gets a new account
there with the same address, their sign-in is refused
(`sso_identity_mismatch`) until an admin unlinks the old one, which also
ends the user's sessions through that provider. Check first
that the new account is the same person's.

#### [Web UI](#tab/ui)

Open the user under **Administration → Users**. **Single sign-on** lists
their accounts: choose **Unlink**.

#### [labctl](#tab/cli)

```sh
labctl user oidc-link list ada@example.com
labctl user oidc-link delete ada@example.com 01HZX3J8Q9V5T2M7K4N6P8R0SB
```

---

## When a sign-in fails

| Code | What to do |
|---|---|
| `sso_user_not_found` | no active user has the account's address: invite the person, or enable them |
| `sso_identity_mismatch` | the user is linked to another account at the provider: [unlink it](#unlink-an-account) |
| `sso_other_provider_required` | another provider enforces the user's domain: sign in through that one |
| `oidc_sign_in_failed` | the provider's answer proves nobody's identity: the audit log says why |
| `invalid_or_expired_oidc_attempt` | the sign-in is older than 10 minutes, was finished already, or started in another browser: start again |
| `oidc_provider_unavailable` | the master can't reach the provider, or use its discovery document: see the master's log |
| `oidc_discovery_failed` | the issuer can't be saved: the message says what's wrong with its discovery document |

Under **Administration → Audit log**, each failure is an
`auth.sign_in_failed` with its `reason`, such as `email_not_verified`,
`code_refused` (often a wrong client secret) or `nonce_mismatch`.
