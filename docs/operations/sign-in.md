# Sign-in on a self-hosted server

How people sign in to `gitstack-server`, how to turn each method on, and
who may create an account. Each variable's full definition is in the
configuration table in [production.md](production.md#configuration). The
OIDC provider has its own guide, [oidc.md](oidc.md), and an account whose
owner cannot sign in any more is recovered with a one-time link,
[account-recovery.md](account-recovery.md). The design and what was built
are in [the sign-in plan](../design/2026-11-01-sign-in.md).

## Methods

An account signs in with any of its methods, and can hold several. A
person adds and removes them in Settings, Sign-in methods; the last
method that works on the server cannot be removed.

| Method | Turned on by | Notes |
|---|---|---|
| Passkeys | `GITSTACK_PUBLIC_URL` on https with a domain name, or `http://localhost` (any port) | The passkey belongs to the public URL's host. A host that is an IP address gets no passkeys, since a browser offers WebAuthn only to a domain. A non-ASCII host must be written in its punycode form. |
| GitHub | `GITSTACK_GH_CLIENT_ID`, `GITSTACK_GH_CLIENT_SECRET`, `GITSTACK_GH_CALLBACK_URL`, or a GitHub App connected in Admin > Server | A GitHub OAuth app; setup in [github-app.md](github-app.md#sign-in-oauth-app). Signing in with GitHub is separate from connecting GitHub for imports and mirroring, which the GitHub App does. The App that Admin > Server's Connect GitHub makes does both: with no `GITSTACK_GH_CLIENT_ID`, its OAuth client signs people in. |
| OIDC | `GITSTACK_OIDC_ISSUER`, `GITSTACK_OIDC_CLIENT_ID` and the rest of `GITSTACK_OIDC_*` | One provider per server, such as Keycloak, Authentik or Google. Setup in [oidc.md](oidc.md). |
| Dev login | `GITSTACK_DEV_AUTH=true` | Signs anyone in as any handle they type, creating the account. For the local sandbox and tests only; never set it on a server other people can reach. The server refuses it on Railway, at a public URL off this machine, and on a listen address that is not loopback. An account cannot hold it as a method. |

The methods are environment variables, read at start, so a change takes
effect when the server restarts. The one exception is the GitHub App
connected in Admin > Server (`/admin/server`), stored in the database: it
signs people in from the moment it is connected, with no restart. Admin >
Server also sets who can sign up (below).

**Passkeys and a changed domain.** A passkey works only for the host it
was made for. When `GITSTACK_PUBLIC_URL` moves to another host, every
passkey made for the old one stops working: Settings shows it as
Unavailable, "for <old host>", and it does not count as a method the
account can sign in with. Before a domain change, make sure each account
has another method, or plan to send recovery links.

**Re-authentication.** Approving a `gs login`, adding or removing a
sign-in method (connecting a first GitHub account adds GitHub sign-in, so
it counts), changing the commit email and the admin user page's actions
need a sign-in from the last 10 minutes. Otherwise the browser
goes to "Sign in again as <handle>", which offers the account's own
methods, and a sign-in as another account is refused.

## Starting the server

The server refuses to start unless it offers at least one method:
passkeys, GitHub, the OIDC provider, or dev login. GitHub counts when
the variables set it or a GitHub App connected in Admin > Server brings
it: when the variables give no method, the server reads its stored
settings from the database before it decides. The refusal is
`no_sign_in_method` and names each fix with its variables; when the
stored settings could not be read, or hold an App the server cannot use,
it says so too. When it starts, the log line `sign-in methods` lists
what it offers.

`gitstack-server check-config` reports the same thing without starting
anything ([Checking settings before a deploy](production.md#checking-settings-before-a-deploy)):

```
signup: mode closed, passkey signup on, hosted rule off
sign-in: passkey, github
```

Like the server, it reads the stored settings from the database only
when it needs them: for a GitHub App connected in Admin > Server when the
variables give no method, and for the signup mode Admin > Server stored
when `GITSTACK_SIGNUP_MODE` is unset and passkey signup is on without
`GITSTACK_HOSTED`. A database it cannot read for the signup mode is listed
under `not checked`.

- `sign-in: NO USABLE METHOD` means the server would refuse to start, and
  the check exits 1.
- `sign-in: passkeys off (<reason>)` says why the public URL gets no
  passkeys: no public URL, an IP address, not https, or a non-ASCII host.
- A warning follows when passkeys are the only method and
  `GITSTACK_PASSKEY_SIGNUP` is off: accounts that already have a passkey
  can sign in, and no account can be created.
- A warning follows the `signup` line when passkey signup is on in open
  mode without `GITSTACK_HOSTED` (below), naming where open was chosen:
  `GITSTACK_SIGNUP_MODE` or Admin > Server.
- A malformed OIDC setting fails the check, as it fails boot.

With `--json` these are the `sign_in` object (`methods`, `passkeys_off`,
`warning`) and the `signup` object (`mode`, `hosted`, `passkey_signup`,
`warning`). Warnings never fail the check.

## Who can create an account

The signup mode decides who may create an account without an invite,
and it applies to every method. An admin sets it on Admin > Server, Who
can sign up: Invited only (`closed`) or Anyone (`open`). When
`GITSTACK_SIGNUP_MODE` is set it decides instead, and the page shows the
setting read only; `allowlist` is set only by the variable. A change on
the page takes effect at once.

| Mode | GitHub signup | Passkey or OIDC signup |
|---|---|---|
| `closed` (the default, Invited only) | Invite only | Invite only |
| `allowlist` | GitHub logins in `GITSTACK_AUTH_ALLOWLIST`, or an invite | Invite only: the allowlist holds GitHub logins, so only GitHub can say who is on it |
| `open` (Anyone) | Anyone | Anyone |

- **Invites** admit a new account in every mode and past the user cap.
  The invite page offers Create account beside Continue with GitHub when
  a passkey or OIDC signup would admit the invite. Creating and sending
  invites is in [production.md](production.md#signups-and-invites).
- **The user cap** (`GITSTACK_SIGNUP_USER_CAP`) applies to every method,
  and the hourly signup throttle to every `open` mode signup.
- **The handle** is picked at signup, on `/signup` before a passkey or on
  `/signup/confirm` after GitHub or the OIDC provider, which prefills it
  from the GitHub login or the provider's `preferred_username` when free.
- **GitHub on an account someone has.** After GitHub, `/signup/confirm`
  also offers "Add this GitHub to it" when the server has a method besides
  GitHub: the person signs in to their account with one of its methods,
  confirms on a page that names both accounts, and the GitHub account
  becomes its GitHub sign-in instead of a second account. A GitHub account
  someone else took meanwhile, or an account with a different GitHub
  account, is refused. When the signup mode refuses the GitHub account a
  new account (closed, the allowlist, the user cap, a dead invite), the
  login page's refusal comes first, waitlist included, with one line
  under it, "Already have an account? Add this GitHub to it", that leads
  to the same sign-in.
  On a server with no method besides GitHub the refusal is the login
  page's, as before.
- **Passkey signup is on** on a self-hosted server unless
  `GITSTACK_PASSKEY_SIGNUP=false`; with `GITSTACK_HOSTED` it is off
  unless `GITSTACK_PASSKEY_SIGNUP=true`. Passkey signup still follows the
  signup mode: in `closed` mode it needs an invite. Passkey sign-in, and
  adding a passkey to an existing account, need only the public URL.
  With passkey signup off, a passkey-only server creates its accounts by
  recovery link (below) or by turning signup on for a while.
- **OIDC signup** follows the mode alone: in `open` mode without
  `GITSTACK_HOSTED`, anyone with an account at the provider can create a
  GitStack account.

**Open signup admits anyone with a passkey** on a self-hosted server,
since passkey signup is on there by default: anyone can create an account,
with no invite and no GitHub account, and take any free handle. On a
server in `open` mode that should not admit strangers freely, set
`GITSTACK_PASSKEY_SIGNUP=false`, or bound it with
`GITSTACK_SIGNUP_USER_CAP`, past which only an invite admits. Boot,
`check-config` and Admin > Server's Anyone choice warn about that
combination, whether open was chosen by the variable or on the page; none
refuses it. The hosted service (`GITSTACK_HOSTED`) admits every method
this way on purpose, up to its cap, and gets no warning.

### The first account

A new server has no accounts, and the default `closed` mode admits no one
without an invite. Either:

- open `/setup` and enter the setup token the server prints to its log
  (or `GITSTACK_SETUP_TOKEN`): the setup wizard makes the first account,
  an admin, with a passkey, so it needs a public URL that gets passkeys
  ([production.md](production.md#configuration)); or
- mint a recovery link for the handle you want with
  `gitstack-server admin login-link <handle> --admin`. On a server with no
  accounts it creates the account; you add its first sign-in method on the
  recovery page, and the account becomes a site admin when you do
  ([account-recovery.md](account-recovery.md)); or
- on a server with GitHub sign-in or an OIDC provider, set
  `GITSTACK_SIGNUP_MODE=open` (or `allowlist` with your GitHub login),
  sign up, set the mode back, and make the account an admin through
  `GITSTACK_ADMIN_ACCOUNTS`.

## Site admins

`GITSTACK_ADMIN_ACCOUNTS` lists the accounts promoted to site admin at
start and at each sign-in, by any method:

- `github:<numeric GitHub user id>` for an account that signs in with
  GitHub (`https://api.github.com/users/<login>` shows the id);
- `user:<ulid>` for any account, GitHub or not. The ULID is on the admin
  user page, `/admin/users/<handle>`.

Promotion is one-way: removing an entry demotes no one. The admin user
page refuses to remove the admin of an account the variable lists
(`admin_from_config`), since its next sign-in would promote it again. A
malformed entry refuses to start. A recovery link minted with `--admin`
is the other way to make an admin.

## Client IPs

Sign-in and signup are rate limited per client IP, and the `gs login`
confirm page compares the IP a login started from with the approving
browser's. Behind a reverse
proxy, set `GITSTACK_TRUSTED_PROXIES` (or, behind Cloudflare with proxies
that publish no addresses, `GITSTACK_CLOUDFLARE_ORIGIN_SECRET`) so the
server reads the real client address: see the two rows in
[production.md](production.md#configuration) and
[reverse-proxy.md](reverse-proxy.md).

## Recovery codes and links

Each account can save a set of one-time recovery codes in Settings, and a
passkey signup makes the first set. A code is not a sign-in method: it
opens a session that can only add one, and it never counts as the method
that keeps another removable. The codes are in
[account-recovery.md](account-recovery.md#recovery-codes).

When someone has lost every way into their account and has no code, an
operator mints a one-time link with `gitstack-server admin login-link`.
**Mint one only after proving, by a channel you already trust, who is
asking: the link is the account.** The command, the rule and the
recovery steps are in [account-recovery.md](account-recovery.md).
