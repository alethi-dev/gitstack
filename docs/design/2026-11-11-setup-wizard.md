# Setup wizard

Builds item 4 of [open source](2026-10-31-open-source.md#first-boot-the-setup-wizard).
Sign-in is passkeys plus OIDC, never passwords
([sign-in](2026-11-01-sign-in.md)), so the admin step makes a passkey.

## Shape

A self-host (no `GITSTACK_HOSTED`) with no users sends every page to
`/setup`. The hosted service never shows it.

1. **`/setup`, token.** The page asks for the setup token. The server
   prints it to its log at every boot while it has no users, or takes it
   from `GITSTACK_SETUP_TOKEN`. A right token sets a cookie the setup
   requests carry. The token lives in memory only, so a restart prints a new
   one.
2. **`/setup`, admin.** A handle and a passkey, made by the passkey signup
   ceremony with a setup-only begin and finish
   (`/auth/passkey/setup/*`, beside the other ceremonies, whose cookie is
   scoped to `/auth`). Finish creates user 1 as an
   admin in one transaction that fails when any user exists, mints a fresh
   session and shows the recovery codes. From then on every `/setup` route
   answers 404.
3. **`/admin/server`, the rest.** Who can sign up, Connect GitHub and the
   usage ping need the admin session, so they live on an admin page the
   wizard continues to and the admin can come back to. Each control shows
   when an env variable sets it, and is read-only then.

Passkeys need a domain (`https://<name>` or `http://localhost`). On an
IP address the admin step says to set `GITSTACK_PUBLIC_URL` to a domain,
or to configure OIDC, which the step then offers.

## Settings in Postgres

`server_settings (name, value, sealed, updated_at, updated_by)`, one row a
setting, behind `internal/server/settings`:

- **Env wins.** Each setting names its env variable. Set, the variable
  decides and the stored row is ignored. The hosted service sets all of
  them, so it keeps running on env.
- **Secrets are sealed** with AES-GCM under a key derived from
  `GITSTACK_SECRET_KEY`, the setting's name as additional data, so a
  sealed value cannot be moved to another setting.
- **The boot check.** Startup opens every sealed row and refuses to start
  when one does not open, naming the setting and the fix (start with the
  `GITSTACK_SECRET_KEY` of the same backup set).
- **Changes apply without a restart.** A write rebuilds what reads the
  setting: the GitHub App provider (behind a swappable `githubapp.Provider`
  every consumer already holds), the GitHub sign-in client, the webhook
  secret and the signup mode. OIDC provider settings (sign-in stack 11.3)
  use the same store and the same rebuild.

Settings: `signup_mode`; the GitHub App's `gh_app_id`, `gh_app_slug`,
`gh_app_client_id`, `gh_app_client_secret`, `gh_app_private_key` and
`gh_app_webhook_secret` (the manifest app's OAuth client is also GitHub
sign-in's); `usage_ping` and `instance_id`.

## Connect GitHub

The admin page posts a [GitHub App manifest](https://docs.github.com/en/apps/sharing-github-apps/registering-a-github-app-from-a-manifest)
to GitHub, to the account's or an organization's new-app page. The
manifest is built in code: permissions and events, the webhook URL, the
setup and callback URLs, all from `GITSTACK_PUBLIC_URL`. The `state` is
bound to the admin's session. GitHub's redirect carries a code; the
callback converts it (`POST /app-manifests/{code}/conversions`), holds the
result in memory under the state, and shows the app's owner and URL. Only
Confirm stores it, sealed. The step is off while `GITSTACK_PUBLIC_URL` is
`localhost` or an IP address, except on a dev-auth server, where the
stand-in for GitHub (`fakegithub`) serves the new-app page and the
conversion.

## Usage ping

An unchecked opt-in. The page renders the payload with the function that
sends it: a random instance id made at first boot, the version, the user
count and the repo count, and names where it goes
(`GITSTACK_USAGE_PING_URL`, by default
`https://usage.alethi.dev/v1/ping/gitstack`). Once on, one server sends it
once a day at a random time (`internal/server/usageping`).
