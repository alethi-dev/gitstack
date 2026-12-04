# OIDC sign-in

A server can offer sign-in through one OpenID Connect provider: Keycloak,
Authentik, Google, a company's single sign-on, or anything else with a
standard issuer. GitStack is the relying party. People sign in, sign up
and re-authenticate with the provider, and add it to an existing account
in Settings, Sign-in methods. The other methods and the signup rules are
in [sign-in.md](sign-in.md).

## Register the client

At the provider, create an OIDC client (often called an application) for
the authorization code flow:

- **Redirect URI:** `<public URL>/auth/oidc/callback`, with the public URL
  exactly as `GITSTACK_PUBLIC_URL` sets it, for example
  `https://git.example.com/auth/oidc/callback`. It is the only one
  GitStack uses.
- **PKCE:** GitStack always sends an S256 challenge. A provider whose
  discovery document lists PKCE methods without `S256` is refused.
- **Signing:** an asymmetric algorithm (RS256, ES256, PS256, EdDSA and
  their larger sizes). ID tokens signed with HMAC or `none` are refused.
- **Client secret:** use one when the provider issues one.

## Settings

```
GITSTACK_OIDC_ISSUER=https://sso.example.com/realms/acme
GITSTACK_OIDC_CLIENT_ID=gitstack
GITSTACK_OIDC_CLIENT_SECRET=<secret>
GITSTACK_OIDC_NAME=Acme SSO
```

| Variable | Default | Notes |
|---|---|---|
| `GITSTACK_OIDC_ISSUER` | unset (OIDC off) | The issuer URL, as the provider's discovery document names it. A trailing slash is ignored. https, or http only on `localhost` or a loopback address. |
| `GITSTACK_OIDC_CLIENT_ID` | | Required with an issuer. |
| `GITSTACK_OIDC_CLIENT_SECRET` | | The client's secret. |
| `GITSTACK_OIDC_NAME` | the issuer's host | The provider's name on the buttons ("Sign in with Acme SSO") and in messages. |
| `GITSTACK_OIDC_SCOPES` | `openid email profile` | Split on spaces and commas; `openid` is added when missing. |
| `GITSTACK_OIDC_TRUST_EMAILS` | `false` | Store the provider's verified email for commit matching. See [Provider emails](#provider-emails). |

`GITSTACK_PUBLIC_URL` must be set too, on https (or http on this
machine), since the redirect URI is built from it.

A malformed setting refuses to start the server, and `check-config`
reports it: an issuer that is not https or loopback http, no client id,
no public URL. A provider that cannot be reached does not stop the
server. Discovery runs in the background at start and again on a sign-in,
at most every 30 seconds while it fails; until it succeeds, the buttons
answer `oidc_unavailable`. Every endpoint the discovery document names
must be https (or http on this machine), and the document's issuer must
equal the configured one.

These are environment variables only. The admin settings page for OIDC
(issuer, client, secret, name and email trust, with a discovery check) is
not built yet, so a change needs a restart.

## What GitStack reads from the provider

- **`iss` and `sub` are the identity.** An account is found by its issuer
  and subject, never by email.
- **`preferred_username`** prefills the handle on `/signup/confirm` when
  it is free, cleaned to the handle rules.
- **`name`** becomes the new account's display name.
- **`email` and `email_verified`** are stored only with
  `GITSTACK_OIDC_TRUST_EMAILS` on.

GitStack checks the ID token's signature, `iss`, `aud` (and `azp` when
there are several audiences), `exp`, `iat` and `nonce`, and RFC 9207's
`iss` parameter on the callback when the provider sends it. The ID token
is dropped after the check, and no access or refresh token is kept.
Signing out of GitStack leaves the person's session at the provider
alone.

## Re-authentication: `auth_time`

When an action needs a recent sign-in, GitStack sends the person to the
provider with `prompt=login` and `max_age=0` and accepts the answer only
when the ID token carries an `auth_time` from the last 5 minutes. A
provider that leaves `auth_time` out, or signs the person in silently from
an older session, is refused as `oidc_reauth_stale` ("Acme SSO did not ask
you to sign in again. Use another method."). Check that your provider
sends `auth_time` when asked with `max_age`. With a provider that never
sends it, someone whose only method is the provider cannot pass
re-authentication: they sign out and sign in again to get a recent
sign-in, and a passkey as a second method saves them that step.

Google is the exception. It accepts no `prompt=login` or `max_age`, and it
sends `auth_time` only to a verified app that turns on "Session age
claims"; its docs say it does not support reauth requests. So with
`GITSTACK_OIDC_ISSUER=https://accounts.google.com`, re-authentication asks
for Google's account picker (`prompt=select_account`) and passes when the
same Google account comes back, whatever its `auth_time`: the bar a GitHub
re-authentication is held to (`oidc.GoogleIssuer`).

## Changing the issuer

Accounts are tied to the issuer string, so a new `GITSTACK_OIDC_ISSUER`
(a renamed realm, a new provider) leaves existing identities at the old
one. They stop counting: Settings shows each as "Single sign-on",
Unavailable, "for <old issuer>", and the admin user page shows the same.
They neither sign in nor pass re-authentication, and they can be removed
while another method works. Their owners sign in another way, or by a
[recovery link](account-recovery.md), and add the new provider in
Settings.

When the new issuer is the same provider and gives every person the same
subject (only the issuer's URL changed), the identities can be moved
instead:

```sh
gsadmin oidc rewrite-issuer https://old-sso.example.com/realms/acme --dry-run
gsadmin oidc rewrite-issuer https://old-sso.example.com/realms/acme --same-provider-same-subjects
```

- The dry run counts the identities and users that would move.
- The real run needs `--same-provider-same-subjects`, then asks you to
  type the old issuer again (`--yes <old issuer>` without a terminal). It
  sends the server the phrase "same provider, same subjects", which the
  server requires.
- It always moves to the configured issuer, never one a request names,
  and renames the old issuer's stored emails with it. It moves nothing
  when any subject already has an identity at the new issuer
  (`identity_taken`).
- It is audited as `auth.oidc_issuer_rewrite` with the counts.
- `gsadmin` needs a reachable server and a site admin's token
  (`gsadmin login --env <name>`).

Never run it for a provider that could give a subject to someone else:
the rewrite would hand that person the account.

## Provider emails

Off by default. With `GITSTACK_OIDC_TRUST_EMAILS=true`, each sign-in,
signup, link and re-authentication replaces the account's emails from
this provider with the `email` the ID token marks verified, or none when
it is not marked. Turn it on only for a provider that verifies the
addresses it vouches for: a verified email counts for the contribution
chart, the CLA gate and the commit email choices.

- **Stored per issuer**, with the source `oidc:<issuer>`. Removing a
  person's last identity at an issuer drops that issuer's emails. At every
  start the server drops every issuer's emails but the configured,
  trusted one's, so turning trust off or changing the issuer takes effect
  on the next restart.
- **A GitHub holder always wins.** When someone holds an address from
  GitHub (a verified GitHub email or their account email), another
  account's provider claim to it is ignored, so a provider cannot take a
  maintainer's address away from them. Two provider claims to one address
  cancel each other.
- **Never a way in.** An email never links or signs in an account,
  whatever `email_verified` says, and the account email (`users.email`)
  stays GitHub's.
