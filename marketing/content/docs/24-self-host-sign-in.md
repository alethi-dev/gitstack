---
title: Claim the server and sign in
description: Make the first admin with the setup token, choose who can sign up, turn on passkeys, GitHub or OIDC, and get a locked-out account back in.
section: self-host
slug: self-host-sign-in
date: 2026-11-15
tags: [self-hosting, sign-in, admin]
draft: true
---

# Claim the server and sign in

This page is for the admin of a new server. You end with your own admin
account, a signup policy, and the sign-in methods your people use.

A new server has no accounts. The first person to open it with the setup
token makes the admin account, and that admin then decides who else can
sign up. GitStack signs people in with passkeys, GitHub or one OIDC
provider, and does not use passwords.

## Before you claim it

Set `GITSTACK_PUBLIC_URL` to the address you will keep. The setup step makes
a passkey, and a passkey belongs to the host it was made for, so moving the
server to another name later leaves that passkey behind.

Passkeys need a public URL that browsers trust with WebAuthn:

| Public URL | Passkeys |
| --- | --- |
| `https://git.example.com` | On |
| `http://localhost:8080` (any port) | On, on that machine only |
| `http://git.example.com` | Off, since it is not https |
| `https://192.0.2.10` or `http://127.0.0.1:8080` | Off, since browsers offer passkeys only to a domain name |

A host with non-ASCII letters must be written in its punycode form. Open
the server at exactly the address in `GITSTACK_PUBLIC_URL`, because the
browser checks the passkey against the page's own origin.

`check-config` checks the settings without starting the server, and its
`sign-in` line lists the methods the server will offer (`sign-in:
passkey`), with a second line giving the reason when passkeys are off:

```sh
docker compose run --rm --no-deps --entrypoint gitstack-server gitstack check-config
```

A server that would offer no method at all refuses to start with
`no_sign_in_method`, and the message names each fix with its variables.
A GitHub App connected in Admin, Server counts as a method, so a server
whose only way in is GitHub sign-in through that App starts.

## Claim the server

1. Open `https://git.example.com`. Until the server has an account, its
   home and sign-in pages send you to `/setup`, which asks for the setup
   token.
2. Find the token in the server's log:

   ```sh
   docker compose logs gitstack | grep "setup token"
   ```

   The line reads `This server has no users yet. Open
   https://git.example.com/setup and enter this setup token: <token>`.
3. Enter it and choose Continue.
4. Pick a handle (lowercase letters, digits and single hyphens, up to 39
   characters) and choose Create passkey.
5. Save the recovery codes the next page shows. With a passkey as your only
   method, they are how you get back in after losing it.
6. The wizard continues to Admin, Server, where you choose who can sign up
   ([below](#who-can-sign-up)) and [connect GitHub](/docs/self-host-github).

The token lives in the server's memory. A restart while the server has no
accounts prints a new one, and the old one stops working. To choose it
yourself, set `GITSTACK_SETUP_TOKEN` before you start the server, at
least 32 characters (`openssl rand -hex 32`); the log then says to enter
the token in `GITSTACK_SETUP_TOKEN` instead of printing it. The browser keeps a token you entered for an hour.

Once the first account exists, `/setup` answers 404 from then on, and the
token, printed or set, opens nothing.

When the public URL cannot have passkeys, the admin step says so instead of
offering Create passkey. Fix `GITSTACK_PUBLIC_URL`, restart, and open
`/setup` again.

### Claim it without a passkey

On a server that signs in only through GitHub or an OIDC provider, mint a
recovery link for the handle you want:

```sh
docker compose exec -u gitstack gitstack gitstack-server admin login-link alice --admin
```

On a server with no accounts, the command creates `@alice` first. Open the
link, add your GitHub account or your provider on the page it opens, and the
account becomes the site admin when you do.
[Recovery links](#recovery-links) has the details.

## Who can sign up

Admin, Server, Sign-up has two choices:

| Choice | Mode | Who can create an account |
| --- | --- | --- |
| Invited only | `closed` (the default) | Only someone with an invite link |
| Anyone | `open` | Anyone who can reach the server, with any method it offers |

A change applies at once, without a restart. Invite links work in both
modes.

`GITSTACK_SIGNUP_MODE` decides instead when it is set, and the page then
shows the choice read-only, marked "Set by GITSTACK_SIGNUP_MODE". The
variable also takes a third mode, `allowlist`, which admits the GitHub
logins listed in `GITSTACK_AUTH_ALLOWLIST` (comma-separated). The list holds
GitHub logins, so only a GitHub signup can match it; someone signing up
with a passkey or OIDC in that mode needs an invite.

These variables tune signup further:

| Variable | Default | Meaning |
| --- | --- | --- |
| `GITSTACK_PASSKEY_SIGNUP` | `true` | Lets a new account sign up with a passkey. Set it to `false` and passkeys only sign in existing accounts. |
| `GITSTACK_SIGNUP_USER_CAP` | `0` (no cap) | Refuses new accounts once the server holds this many. Invites admit past it. |
| `GITSTACK_SIGNUP_HOURLY_CAP` | `60` | New accounts per hour in `open` mode. `0` turns the limit off. |

In `open` mode with passkey signup on, anyone who reaches the server can
create an account with a passkey and take any free handle, with no invite
and no GitHub account. Pick Anyone only when everyone who can reach the
server may have an account, for example a server reachable only on your
own network. The server warns about this setup wherever the mode was set:
in its log at start, in `check-config`, and on Admin, Server under the
signup mode.

## Invites

Any account can invite someone from Settings, Invites. An invite is a
single-use link (`https://git.example.com/invite/<token>`) that lasts 30
days, and it admits a new account in every signup mode and past the user
cap. The person opens it and creates an account with any method the server
offers.

Each account can hold 10 pending or accepted invites at a time; revoking a
pending one, or letting it expire, gives the slot back. Site admins have no
limit. An admin changes someone's quota with `gsadmin`:

```sh
gsadmin user set-invite-quota alice 25
gsadmin user invites alice
```

An email address on an invite is optional. When the server can send email,
it mails the link too; otherwise you copy the link and send it yourself.

## Sign-in methods

An account can hold several methods and sign in with any of them. People
add and remove methods in Settings, Sign-in methods, and the last method
that works on the server cannot be removed.

| Method | Turned on by |
| --- | --- |
| Passkeys | `GITSTACK_PUBLIC_URL` on https with a domain name, or `http://localhost` |
| GitHub | [Connecting GitHub](/docs/self-host-github), or `GITSTACK_GH_CLIENT_ID` and `GITSTACK_GH_CLIENT_SECRET` |
| OIDC | `GITSTACK_OIDC_ISSUER`, `GITSTACK_OIDC_CLIENT_ID` and the rest of `GITSTACK_OIDC_*` |

When the server starts, the log line `sign-in methods` lists what it
offers.

`GITSTACK_DEV_AUTH=true` adds a dev login that signs anyone in as any handle
they type. It exists for local development and tests. Leave it unset on a
server other people can reach. The server refuses to start with it unless
both `GITSTACK_PUBLIC_URL` and `GITSTACK_LISTEN` are on this machine
(`localhost` or a loopback address).

### Passkeys

Passkeys are on whenever the public URL allows them (see
[Before you claim it](#before-you-claim-it)). The authenticator must verify
the person with a PIN or biometric.

When `GITSTACK_PUBLIC_URL` moves to another host, every passkey made for
the old one stops working. Settings shows each as Unavailable, "for <old
host>", and it no longer counts as a way to sign in. Before you change the
domain, make sure each account has another method or a set of recovery
codes, or plan to send [recovery links](#recovery-links).

### GitHub

Connecting the GitHub App in Admin, Server also turns on Sign in with
GitHub, through the App's own OAuth client, and needs no restart. See
[Connect GitHub](/docs/self-host-github).

To sign in with a separate GitHub OAuth app instead, set:

| Variable | Default | Meaning |
| --- | --- | --- |
| `GITSTACK_GH_CLIENT_ID` | | The OAuth app's client ID. |
| `GITSTACK_GH_CLIENT_SECRET` | | Its client secret. |
| `GITSTACK_GH_CALLBACK_URL` | `<public URL>/auth/github/callback` | The callback URL registered on the OAuth app. |

These take effect on restart, and they win over the connected App's client.

### OIDC

A server can offer one OpenID Connect provider, such as Keycloak, Authentik,
Google or a company's single sign-on. At the provider, create a client for
the authorization code flow with:

- **Redirect URI** `<public URL>/auth/oidc/callback`, for example
  `https://git.example.com/auth/oidc/callback`. It is the only one GitStack
  uses.
- **PKCE** with S256. GitStack always sends an S256 challenge, and refuses a
  provider whose discovery document lists PKCE methods without it.
- **ID tokens signed asymmetrically** (RS256, ES256, PS256, EdDSA and their
  larger sizes). Tokens signed with HMAC or `none` are refused.

Then set:

```sh
GITSTACK_OIDC_ISSUER=https://sso.example.com/realms/acme
GITSTACK_OIDC_CLIENT_ID=gitstack
GITSTACK_OIDC_CLIENT_SECRET=<secret>
GITSTACK_OIDC_NAME=Acme SSO
```

| Variable | Default | Meaning |
| --- | --- | --- |
| `GITSTACK_OIDC_ISSUER` | unset (OIDC off) | The issuer URL, as the provider's discovery document names it. https, or http only on `localhost` or a loopback address. |
| `GITSTACK_OIDC_CLIENT_ID` | | Required with an issuer. |
| `GITSTACK_OIDC_CLIENT_SECRET` | | The client's secret, when the provider issues one. |
| `GITSTACK_OIDC_NAME` | the issuer's host | The name on the buttons ("Sign in with Acme SSO"). |
| `GITSTACK_OIDC_SCOPES` | `openid email profile` | Split on spaces and commas; `openid` is added when missing. |
| `GITSTACK_OIDC_TRUST_EMAILS` | `false` | Store the email the provider marks verified, so commits with that address count as the person's. Turn it on only for a provider that verifies addresses. |

The redirect URI is built from `GITSTACK_PUBLIC_URL`, so it must be set,
on https or on this machine. A malformed setting refuses to start the
server. A provider the server cannot reach does not stop it. Discovery
retries in the background, and until it succeeds the buttons answer
`oidc_unavailable`.

GitStack finds an account by the provider's issuer and subject, never by
email. It prefills the handle from `preferred_username` and the display
name from `name`.

Some actions (approving a `gs login`, changing sign-in methods, the admin
user page) need a sign-in from the last 10 minutes. For those, GitStack
sends the person to the provider with `max_age=0` and accepts the answer
only when the ID token's `auth_time` is under 5 minutes old. A provider
that leaves `auth_time` out, or signs the person in silently from an older
session, is refused with `oidc_reauth_stale`. A passkey as a second method
gets people past that. Google takes neither request, so with Google as the
provider GitStack shows its account picker instead and accepts the same
Google account coming back, as it does for a GitHub sign-in.

Accounts are tied to the issuer string, so a new `GITSTACK_OIDC_ISSUER`
leaves existing identities at the old one, shown as Unavailable. When only
the issuer's URL changed and the provider gives every person the same
subject, move the identities with `gsadmin`:

```sh
gsadmin oidc rewrite-issuer https://old-sso.example.com/realms/acme --dry-run
gsadmin oidc rewrite-issuer https://old-sso.example.com/realms/acme --same-provider-same-subjects
```

Never run it for a provider that could give a subject to someone else,
because the rewrite would hand that person the account.

## Sign in from the CLI

Point `gs` at the server once:

```sh
gs login --server https://git.example.com
```

It opens a browser to approve the login, and approving needs a sign-in from
the last 10 minutes. [gs login](/docs/repo-lifecycle#gs-login) covers the
rest.

## Admins

The account made at `/setup` is the server's first site admin. To make
another, use one of:

- **The admin console.** Open Admin, Users, pick the account, and choose
  Make admin. It asks you to sign in again if your last sign-in is older
  than 10 minutes.
- **`gsadmin`**, signed in as an admin:

  ```sh
  gsadmin login --env home --server https://git.example.com
  gsadmin user set-admin alice
  ```

- **`GITSTACK_ADMIN_ACCOUNTS`**, a comma-separated list of accounts promoted
  at every start and every sign-in. An entry is `user:<ulid>`, with the ULID
  from the account's admin page (`/admin/users/<handle>`), or
  `github:<numeric GitHub user id>` for an account that signs in with
  GitHub (`https://api.github.com/users/<login>` shows the id). A malformed
  entry refuses to start the server.

Removing an entry from `GITSTACK_ADMIN_ACCOUNTS` demotes no one, and the
admin page refuses to remove the admin of an account the variable lists
(`admin_from_config`), since its next sign-in would promote it again. The
console also refuses to remove your own admin (`self_protected`) or the
last admin who can sign in (`last_admin`).

## Recovery codes

Each account can hold one set of 10 one-time codes, such as
`7K2M-9QXD-4HTV-B3NP`. A passkey signup, the setup step included, shows a
set before anything else. Every account can make a set, or replace it, in
Settings, Sign-in methods, Recovery codes. A set counts only after you tick
"I saved these codes" and choose Continue, and the server keeps only each
code's hash.

To use one, choose Use a recovery code on the sign-in page and enter the
handle and a code. The code opens a recovery session that can only add a
sign-in method; adding one finishes the recovery, signs out the account's
other browsers, and revokes its `gs` devices unless you untick "Sign out
every device".

## Recovery links

When someone has lost every method and has no code left, an operator mints
a one-time recovery link. **Mint one only after proving, through a channel
you already trust, who is asking.** Whoever has the link can take over the
account.

Run the command where the server runs, since it opens the database
directly:

```sh
docker compose exec -u gitstack gitstack gitstack-server admin login-link alice
```

```
One-time link to @alice, valid until 15:04 UTC:
https://git.example.com/login/link#<token>
```

- The link works once, for 10 minutes. Minting another for the same
  account voids an unused one.
- The token sits in the URL's fragment, which browsers never send, so it
  stays out of access logs.
- `--admin` makes the account a site admin once the recovery completes.
- A disabled account is refused. Enable it first, from its admin page or
  with `gsadmin user enable alice`.

The link opens a page with Continue, so a link scanner that fetches it does
nothing. Continue starts a recovery session of 30 minutes that reaches only
"Add a sign-in method". Adding a method the account does not have yet (a
passkey, GitHub, or the OIDC provider) completes it. A used or expired link says
"This link has expired or was already used. Ask the server's operator for a
new one."

The command warns, and still prints the link, when the server offers no
method the account could add (passkeys off, and the account already holds
GitHub and the provider, or the server offers neither). Turn a method on,
restart, and reload the recovery page within its 30 minutes, or mint a new
link.

You can use the same command on your own account. It needs only the
server's environment, so it works when you have lost every way in,
including your admin access (add `--admin`).

Sign-in and signup are rate limited per client IP. Behind a proxy, set
`GITSTACK_TRUSTED_PROXIES` so the server sees the client's address; see
[HTTPS and proxies](/docs/self-host-https).
