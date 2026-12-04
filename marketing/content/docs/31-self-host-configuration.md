---
title: Server configuration
description: Every environment variable a self-hosted GitStack server reads, grouped, with its default and meaning, the settings changed in Admin > Server, and how to check them with check-config.
section: self-host
slug: self-host-configuration
date: 2026-11-15
tags: [self-hosting, reference, configuration]
draft: true
---

# Server configuration

This reference is for an operator changing how the server runs.
`gitstack-server` reads its settings from environment variables when it
starts. It also loads a `.env` file from its working directory, or the file
`GITSTACK_ENV_FILE` names, and a variable already set in the environment
wins over the same line in the file. A changed variable takes effect on the
next start.

With Docker Compose, add the variable to the `.env` beside `compose.yaml`,
which Compose passes to the server
([Other settings](/docs/self-host-install#other-settings)), and run
`docker compose up -d`, which recreates the container with the new value.
The Compose file fixes `GITSTACK_DATABASE_URL` and `GITSTACK_OBJSTORE`,
so change those in `compose.override.yaml`. Before a
change goes live, run [`gitstack-server check-config`](#check-the-settings)
with it to see whether the server would start.

Sizes take bytes or a binary unit, so `1073741824`, `1GiB` and `1024M` are
the same size (`K`, `M`, `G`, `T` and their `KiB`/`KB` spellings all count
in 1024s). Lists are comma-separated. Switches take `true` or `false`
unless the table names other values.

## Settings in Admin > Server

Three settings live in Postgres, and an admin changes them on the Admin >
Server page, where the setup wizard leaves you after you claim the server:

| Setting | Variable that decides instead | Values |
| --- | --- | --- |
| Who can sign up | `GITSTACK_SIGNUP_MODE` | Invited only (`closed`) or Anyone (`open`) |
| The GitHub App | `GITSTACK_GH_APP_*` | The App that Continue on GitHub registers, or none |
| The [usage ping](#usage-ping) | `GITSTACK_USAGE_PING` | Off (the default) or on |

A change on the page applies without a restart. When the variable is set,
it decides and the page shows the control read-only, marked
`Set by GITSTACK_SIGNUP_MODE` (or `Set by GITSTACK_GH_APP_*`). The
`allowlist` signup mode has no control on the page; set it with the
variable.

The stored App's client secret, private key and webhook secret are sealed
with a key derived from `GITSTACK_SECRET_KEY`, and a server started with
another key stays unavailable until it gets that key back
([The secret key](/docs/self-host-backups#the-secret-key)).

## Check the settings

`gitstack-server check-config` reads the environment (and the `.env` file)
exactly as the server does, runs the start-up checks that need no
database, network or file, and prints what the server would do. It exits 0
when the server would start and 1 when it would not. It writes nothing and
makes no folder, and its messages name variables but never print a
secret's value.

In compose, run it in a fresh container from the service's own settings,
which works even while the server is failing to start:

```bash
docker compose run --rm --no-deps --entrypoint gitstack-server gitstack check-config
```

To try a change first, pass the new value with `-e`:

```bash
docker compose run --rm --no-deps -e GITSTACK_PUBLIC_URL=https://git.example.com \
  --entrypoint gitstack-server gitstack check-config
```

The first line is the verdict, either
`ok: the server would start with these settings` or
`error: the server would not start:` followed by the reason. One line
follows for each area it checked:

| Line | Reports |
| --- | --- |
| `log level:` | The lowest level the server would log (`GITSTACK_LOG_LEVEL`). |
| `storage:` | Whether the storage core's deletes are on and its cache budget, or the setting the core cannot use. |
| `app tables:` | Shown when `GITSTACK_DATABASE_URL` is not usable. |
| `client ip:` | The trusted proxies, and whether a Cloudflare origin secret is set. |
| `gs floor:` | The oldest `gs` the server accepts. |
| `hosted:` | That the server is a self-host (no public site, no analytics). |
| `signup:` | The signup mode from the environment, and whether passkey signup is on. |
| `sign-in:` | The sign-in methods the server would offer, and why passkeys are off when they are. |
| `warning:` | A setting that deserves a look but does not stop the server. |
| `not checked:` | Settings that are files on the server, which the check cannot open. |

It fails the check when:

- `GITSTACK_SECRET_KEY` is unset, or a variable does not parse (a bad
  size, a malformed `GITSTACK_ADMIN_ACCOUNTS` entry, an unknown
  `GITSTACK_LOG_LEVEL`, a TLS certificate without its key).
- No sign-in method is usable. Any one is enough: passkeys (a
  `GITSTACK_PUBLIC_URL` on `https` with a domain name, or
  `http://localhost`), GitHub sign-in, or an OIDC provider. The error
  starts `no_sign_in_method:` and lists each fix.
- `GITSTACK_DATABASE_URL` is missing or not a Postgres connection string.
- A storage setting is one the storage core cannot use, such as a
  missing `GITSTACK_OBJSTORE`.
- A `GITSTACK_TRUSTED_PROXIES` entry or a `GITSTACK_CLOUDFLARE_ORIGIN_SECRET`
  value is not one the server reads.
- The GitHub sign-in or GitHub App variables are incomplete.
- `GITSTACK_DEV_AUTH=true` with a public URL that is not on this machine,
  or with a listen address other machines can reach.

It does not connect to Postgres or the object store, fetch the OIDC
provider's discovery document, read the TLS or GitHub App key files, or
read the settings stored in Admin > Server, so a stored GitHub App or
signup mode does not show in its output, and a GitHub App connected there
does not count toward its sign-in methods, though the server counts it when
it starts. `--json` prints the same result
as one JSON object, with `"ok"` and `"error"` fields, for scripts.

## Required

| Variable | Default | Meaning |
| --- | --- | --- |
| `GITSTACK_PUBLIC_URL` | none | The address people and `gs` reach the server at, without a trailing slash. Links, the GitHub App's callback and webhook URLs, OIDC's redirect URI and passkeys are all built from it, so set the final name before anyone signs up. Passkeys need `https` with a domain name, or `http://localhost`; an IP address turns them off. Unset, links fall back to `http://localhost:<PORT>` and passkeys are off. `compose.yaml` refuses to start without it. |
| `GITSTACK_SECRET_KEY` | none | The key the server seals stored secrets under: a connected GitHub App's keys and the GitHub tokens of linked accounts. Sessions and `gs` logins do not use it. The server refuses to start without it. Make one with `openssl rand -base64 32` and keep it with your backups, since a server with a different key cannot open what it stored. |
| `GITSTACK_DATABASE_URL` | none | The Postgres database. Without a usable one the server starts but answers 503 to every request except the health check. See [Database](#database). |

## Network and URLs

| Variable | Default | Meaning |
| --- | --- | --- |
| `PORT` | `8080` | The port the server listens on when `GITSTACK_LISTEN` is unset. |
| `GITSTACK_LISTEN` | `0.0.0.0:<PORT>` | The address and port to listen on, as `host:port`. |
| `GITSTACK_TRUSTED_PROXIES` | unset (`private` in compose) | The proxies whose `X-Forwarded-For`, `Cf-Connecting-Ip` and `X-Forwarded-Proto` the server reads to find a request's client IP and scheme. A list of CIDRs, single addresses, `private` (RFC 1918, IPv6 unique local, loopback, link-local and carrier-grade NAT ranges) and `cloudflare` (Cloudflare's published edge ranges). Unset, the headers are ignored: a request's client IP is the address it connected from, and only the server's own TLS makes it HTTPS. Behind a proxy that puts every client under the proxy's address for rate limits, so set it; the server logs a warning while it is unset. |
| `GITSTACK_CLOUDFLARE_ORIGIN_SECRET` | unset | A secret your Cloudflare zone adds to every request in the `X-GitStack-Origin-Secret` header, with a request header transform rule. Once it is set, `Cf-Connecting-Ip` is read only from requests that carry it. A request that carries it also has its `X-Forwarded-Proto` read, whether or not `GITSTACK_TRUSTED_PROXIES` is set. At least 32 printable characters (`openssl rand -hex 32` makes 64); give two, comma-separated, while you rotate it. |
| `GITSTACK_TLS_CERT_FILE` | unset | A PEM certificate the server serves HTTPS (and HTTP/2) with itself. Set it together with `GITSTACK_TLS_KEY_FILE`, or neither. Unset, the server speaks plain HTTP and expects a proxy in front to handle TLS; see [HTTPS and proxies](/docs/self-host-https). |
| `GITSTACK_TLS_KEY_FILE` | unset | The certificate's PEM private key. |

Two more variables belong to `compose.yaml` itself rather than the server:

| Variable | Default | Meaning |
| --- | --- | --- |
| `GITSTACK_BIND` | `127.0.0.1:8080` | The host address and port Docker publishes the server's port 8080 on. The default reaches it from this machine only, which suits a proxy on the same host. |
| `GITSTACK_IMAGE` | the release's, `ghcr.io/alethi-dev/gitstack:<version>` | The server image. A release's `compose.yaml` names that release's image, so leave this unset unless you run your own build or pin a digest; see [Upgrades](/docs/self-host-upgrades). |

## Database

`GITSTACK_DATABASE_URL` takes a `postgres://` or `postgresql://` URL, or a
`keyword=value` connection string. Compose points it at its own Postgres
service:

```text
postgres://gitstack:gitstack@postgres:5432/gitstack?sslmode=disable
```

Postgres holds every account, review and setting, and the branches and
tags of every repo. The server migrates the database when it starts.
Point one server at one database; see [Storage](/docs/self-host-storage).
To use a Postgres you run yourself, or a managed one, see
[Use your own Postgres](/docs/self-host-install#use-your-own-postgres).

When the value is missing or does not parse, the server still starts, so
its health check answers, but every other request gets a 503 and the log
names the variable. `check-config` fails on it.

## Storage

| Variable | Default | Meaning |
| --- | --- | --- |
| `GITSTACK_OBJSTORE` | unset (`file:///data/objects` in compose) | Where the server keeps every repo's git packs. `file:///absolute/path` is a folder; `s3://bucket` or `s3://bucket/prefix/` is an S3-compatible bucket, configured with the `AWS_*` variables below. |
| `GITSTACK_STORAGE_SCRATCH` | `/tmp/gitstack-storage` | The folder on the container's own disk for each repo's working cache, the hooks, an import's clone, the name the server holds repo leases under and its instance lock. One server runs on a scratch folder at a time. |
| `GITSTACK_STORAGE_CACHE_BUDGET` | `50%` | How much of the scratch disk the repo caches may use before the server evicts idle ones, as a size (`20GiB`) or a percentage of the disk from `1%` to `90%`. `0` is refused. The rest of the disk is room for integrity checks and compaction. |
| `GITSTACK_STORAGE_DELETES` | `off` | `on` lets the storage jobs delete what nothing uses any more (unfinished uploads, replaced packs, deleted repos) once it is older than `GITSTACK_STORAGE_DELETE_AGE`. Off, they log what they would delete and delete nothing, so the object store only grows. |
| `GITSTACK_STORAGE_DELETE_AGE` | `1080h` (45 days) | How old unused data must be before a delete, as a Go duration such as `1440h`. The server refuses to start with less than 45 days. |

For an S3-compatible bucket the server reads the usual variables:

| Variable | Meaning |
| --- | --- |
| `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY` | The bucket's credentials. |
| `AWS_SESSION_TOKEN` | A session token, for temporary credentials. |
| `AWS_REGION` (or `AWS_DEFAULT_REGION`) | The bucket's region. |
| `AWS_ENDPOINT_URL_S3` (or `AWS_ENDPOINT_URL`) | The endpoint of a provider other than AWS. With an endpoint set, the bucket is addressed path-style unless `GITSTACK_OBJSTORE` ends in `?path_style=false`. |

A bucket is linked to its database once, with
`gitstack-server storage bind` or `gsadmin storage bind`; a folder store
links itself on the first start. See
[Storage](/docs/self-host-storage) and
[Server commands](/docs/self-host-commands#gitstack-server-storage-bind).

## Sign-in and accounts

| Variable | Default | Meaning |
| --- | --- | --- |
| `GITSTACK_SETUP_TOKEN` | made at each start | The token `/setup` asks for while the server has no users. Unset, the server makes one and prints it to its log. A token you set must be at least 32 characters (`openssl rand -hex 32` makes one); `/setup` refuses a shorter one and says so, and the log names it as an error, until you set a longer one and restart. |
| `GITSTACK_SIGNUP_MODE` | `closed` | Who can create an account without an invite: `closed` (invited only), `open` (anyone) or `allowlist` (only the GitHub logins in `GITSTACK_AUTH_ALLOWLIST`, signing up with GitHub). Set, it overrides the choice in Admin > Server. |
| `GITSTACK_AUTH_ALLOWLIST` | empty | The GitHub logins `allowlist` mode admits, compared without case. |
| `GITSTACK_PASSKEY_SIGNUP` | `true` | Whether a new account can sign up with a passkey, through the same signup mode, invites and caps as every other method. Signing in with a passkey, and adding one to an account, need no setting. With `open` signup, set here or as Anyone in Admin, Server, this lets anyone create an account, and the server warns in its log, in `check-config` and on Admin, Server. |
| `GITSTACK_SIGNUP_HOURLY_CAP` | `60` | In `open` mode, how many new accounts the server admits an hour. `0` removes the cap. |
| `GITSTACK_SIGNUP_USER_CAP` | `0` | Once the server has this many accounts, signups the mode would admit are refused; invites still work. `0` means no cap. |
| `GITSTACK_ADMIN_ACCOUNTS` | empty | Accounts made site admins at every start and sign-in. Each entry is `github:<numeric GitHub user id>` or `user:<account id>`. A malformed entry stops the server rather than leaving it with no admins. |

The first account, made through `/setup`, is already an admin. See
[Claim the server and sign in](/docs/self-host-sign-in).

### OIDC

One OpenID Connect provider can be a sign-in method. Register a client with
the provider whose redirect URI is `<GITSTACK_PUBLIC_URL>/auth/oidc/callback`.
OIDC sign-in is off until `GITSTACK_OIDC_ISSUER` is set.

| Variable | Default | Meaning |
| --- | --- | --- |
| `GITSTACK_OIDC_ISSUER` | unset | The provider's issuer URL. It must be `https`, or `http` on this machine. The server fetches its discovery document at start; a provider it cannot reach then leaves OIDC sign-in unavailable while the server keeps running. |
| `GITSTACK_OIDC_CLIENT_ID` | none | The client id the provider issued. Required with an issuer. |
| `GITSTACK_OIDC_CLIENT_SECRET` | empty | The client secret the provider issued. |
| `GITSTACK_OIDC_NAME` | the issuer's host | The label on the sign-in button. |
| `GITSTACK_OIDC_SCOPES` | `openid email profile` | The scopes to ask for, separated by spaces or commas. |
| `GITSTACK_OIDC_TRUST_EMAILS` | `false` | Store the provider's verified email on the account, so commits with that address count as the user's. Turn it on only for a provider that verifies the addresses it vouches for. |

If the provider's issuer URL changes while its accounts stay the same,
`gsadmin oidc rewrite-issuer` moves existing sign-ins to the new one; see
[Server commands](/docs/self-host-commands#gsadmin-oidc).

## GitHub

GitHub is optional. The usual way to connect it is Continue on GitHub in
Admin > Server, which stores the App in the database; see
[Connect GitHub](/docs/self-host-github). The variables below configure an
App you registered yourself instead, and once any of
`GITSTACK_GH_APP_ID`, `GITSTACK_GH_APP_SLUG` or the private key is set, the
server uses the App they describe and ignores a stored one.

| Variable | Default | Meaning |
| --- | --- | --- |
| `GITSTACK_GH_APP_ID` | unset | The App's numeric id. Required with the App variables. |
| `GITSTACK_GH_APP_SLUG` | unset | The App's slug, as in `github.com/apps/<slug>`. Required with the App variables. |
| `GITSTACK_GH_APP_PRIVATE_KEY` | unset | The App's RSA private key, as PEM text. |
| `GITSTACK_GH_APP_PRIVATE_KEY_FILE` | unset | A path to the PEM key file, in place of `GITSTACK_GH_APP_PRIVATE_KEY`. |
| `GITSTACK_GH_APP_CLIENT_ID` | unset | The App's OAuth client id, used when a user links their GitHub account. |
| `GITSTACK_GH_APP_CLIENT_SECRET` | unset | The App's OAuth client secret. |
| `GITSTACK_GH_APP_WEBHOOK_SECRET` | unset | The secret GitHub signs the App's webhooks with. |
| `GITSTACK_GH_APP_SETUP_URL` | `<public URL>/github/install/callback` | Where GitHub sends someone after they install the App. |
| `GITSTACK_GH_APP_USER_CALLBACK_URL` | `<public URL>/github/app/user/callback` | The App's user authorization callback. |

Sign in with GitHub uses the OAuth client of the App stored in Admin >
Server. With an App set by the variables above, or to sign in through a
separate GitHub OAuth app, set:

| Variable | Default | Meaning |
| --- | --- | --- |
| `GITSTACK_GH_CLIENT_ID` | unset | The OAuth app's client id. |
| `GITSTACK_GH_CLIENT_SECRET` | unset | The OAuth app's client secret. |
| `GITSTACK_GH_CALLBACK_URL` | `<public URL>/auth/github/callback` | The OAuth app's callback URL. |

## CI services

A repository connects CI services such as [Buildkite](/docs/ci-with-buildkite)
in its settings; the server needs no variable for them. It calls only each
service's own API host (`api.buildkite.com`), so it needs outbound HTTPS
there, and the service needs to reach the server's webhook URL.

| Variable | Default | Meaning |
| --- | --- | --- |
| `GITSTACK_CI_POLL_INTERVAL` | `2m` | How often builds still running are read from their service again, for webhook deliveries that never came. At least `1s`. |
| `GITSTACK_CI_WEBHOOK_ALLOW_PRIVATE` | `false` | Lets Webhook CI integrations deliver to private addresses, for a builder on the server's own network. Loopback, link-local and cloud metadata addresses stay refused. |

## Email

The server sends invites, security notices (a sign-in method added or
removed, say) and billing warnings through [Resend](https://resend.com).
Without an API key it writes each email to its log instead of sending it,
and invites still work by link.

| Variable | Default | Meaning |
| --- | --- | --- |
| `GITSTACK_RESEND_API_KEY` | unset | A Resend API key. Set, emails are sent. |
| `GITSTACK_EMAIL_FROM` | `GitStack <notifications@gitstack.sh>` | The sender, as `Name <address>`. Change it to an address on a domain your Resend account can send from. |
| `GITSTACK_SUPPORT_EMAIL` | unset | The address the emails name for help. Replies go to it too, unless `GITSTACK_EMAIL_REPLY_TO` is set. |
| `GITSTACK_EMAIL_REPLY_TO` | unset | Where replies to the server's emails go. Unset, they go to `GITSTACK_SUPPORT_EMAIL`, or with neither set to the sender. |

## Limits

Setting a limit to `0` turns it off, and the first two are off unless you
set them.

| Variable | Default | Meaning |
| --- | --- | --- |
| `GITSTACK_MAX_PACK_BYTES` | `0` | The largest single push. A push that declares a larger body is refused before it uploads, and one that does not is cut off at the cap. |
| `GITSTACK_MAX_REPO_BYTES` | `0` | The largest a repository may grow. A push into a repo at the cap is refused, the room left tightens the cap on each push, and GitHub imports are held to it too. |
| `GITSTACK_MIN_FREE_BYTES` | `512MiB` | When the disk holding the scratch folder has less free space than this, the server refuses pushes, lands and imports with a message saying so, keeps serving reads, and takes writes again once space frees. |
| `GITSTACK_LANE_MAX_BYTES` | `50MiB` | How much unlanded data one contributor's lanes may hold in a repo they cannot write to. |
| `GITSTACK_LANE_MAX_PUSH_BYTES` | `10MiB` | The largest push from someone without write access to the repo. |
| `GITSTACK_LANE_MAX_STACKS` | `10` | How many lanes one contributor may have open in a repo. |
| `GITSTACK_NEW_ACCOUNT_DAILY_PUSHES` | `20` | Lane pushes a day for an account in its first seven days, on repos it cannot write to. |
| `GITSTACK_NEW_ACCOUNT_DAILY_COMMENTS` | `20` | Comments a day for an account in its first seven days, on repos it cannot write to. |

The lane limits apply to [contributions through a lane](/docs/contributing-through-a-lane).

## Logging and observability

The server writes its log as JSON lines to standard error, so
`docker compose logs gitstack` shows it. Its health and readiness
endpoints are covered in [Running the server](/docs/self-host-operations).

| Variable | Default | Meaning |
| --- | --- | --- |
| `GITSTACK_LOG_LEVEL` | `info` | The lowest level the server logs: `debug`, `info`, `warn` (or `warning`) or `error`, in any case. Another value stops the server at start. |

The server also polls GitHub for the newest `gs` release, which it passes
on to `gs` so the client can tell you an update is out:

| Variable | Default | Meaning |
| --- | --- | --- |
| `GITSTACK_UPDATE_CHECK_DISABLE` | `false` | `true` stops the poll, for a server that must make no calls to GitHub. |
| `GITSTACK_UPDATE_CHECK_INTERVAL` | `1h` | How often it polls, as a Go duration. |
| `GITSTACK_UPDATE_CHECK_REPO` | `alethi-dev/gitstack-releases` | The GitHub repository whose releases it reads. |
| `GITSTACK_MIN_CLIENT_VERSION` | the build's own floor | The oldest `gs` the server accepts; an older one is told to run `gs update`. It can raise the floor the server was built with but not lower it, and a lower value is ignored with a warning. |

### Observability

The server can export OpenTelemetry traces, metrics and logs over
OTLP/HTTP to a collector you run, once the first two variables below are
set ([Send telemetry to your own collector](/docs/self-host-operations#send-telemetry-to-your-own-collector)).
For a collector that asks for credentials, the OpenTelemetry SDK adds the
headers in `OTEL_EXPORTER_OTLP_HEADERS` (comma-separated `key=value`
pairs) to each request.

| Variable | Default | Meaning |
| --- | --- | --- |
| `GITSTACK_TELEMETRY_ENABLED` | `false` | `true` turns the export on. |
| `GITSTACK_TELEMETRY_OTLP_ENDPOINT` | unset | The collector's base URL, on `http` or `https`, such as `http://otel-collector:4318`. The server sends to `/v1/traces`, `/v1/metrics` and `/v1/logs` under it. Any other value leaves the export off, with a warning in the log. |
| `GITSTACK_TELEMETRY_SAMPLE_RATE` | `1` | The share of traces kept, such as `0.1` for one in ten. `1` keeps every trace, and so does `0` or less. |
| `GITSTACK_TELEMETRY_LOG_LEVEL` | `warn` | The lowest level of the log lines exported, from `debug` to `error`. A value it does not know is `warn`. |

## Usage ping

The usage ping is off until an admin turns it on in Admin > Server, or
you set `GITSTACK_USAGE_PING=on`. Once it is on, the server posts a ping
like this once a day, at a random time of day, to the collector Alethi runs
at `usage.alethi.dev`:

```json
{
  "instance_id": "0b6f6c1e-2a49-4d55-9f61-6f3c8a3f2d10",
  "version": "0.13.0",
  "users": 4,
  "repos": 17,
  "client_versions": {
    "0.12.4": 1,
    "0.13.0": 3
  },
  "http_5xx_24h": 2,
  "panics_24h": 0,
  "email_failures_24h": 1,
  "mirror_push_failures_24h": 0,
  "job_errors_24h": {
    "storage-check-all": 1
  },
  "os_arch": "linux/amd64",
  "postgres_major": "17",
  "storage": "s3",
  "servers": 1,
  "active_users_7d": 3,
  "pushes_7d": 41,
  "reviews_created_7d": 12,
  "reviews_landed_7d": 9,
  "schema_version": "16.5.19",
  "days_since_first_boot": 30
}
```

Admin > Server shows the exact payload your server would send. The ping
never carries the server's URL or host name, a bucket name, an email, or
the name or id of any user or repository. With more than one server
running, one of them sends it. A ping that fails is logged as a warning and
waits for the next day's. If the server cannot read one group of fields
below, it logs a warning and sends the ping without that group.

| Field | What it is |
| --- | --- |
| `instance_id` | A random UUID the server made on its first boot. It names the install and nothing else. |
| `version` | The server's version. |
| `users`, `repos` | How many accounts and repositories the server has. |
| `client_versions` | Which gs versions your users run: each gs release version, with how many gs logins (devices) seen in the last 7 days last reported it. Versions past the 31 most used, and any version that is not a gs release's, are added up under `other`. |
| `http_5xx_24h` | How many requests the server answered with a 5xx error in the last 24 hours. |
| `panics_24h` | How many crashes the server recovered from in the last 24 hours, in a request or a background job. |
| `email_failures_24h` | How many emails failed to send in the last 24 hours, each retry counted. |
| `mirror_push_failures_24h` | How many pushes to GitHub mirrors failed in the last 24 hours. |
| `job_errors_24h` | Each background job that logged errors in the last 24 hours, by its built-in name, with how many. At most 16, the rest under `other`. |
| `os_arch` | The operating system and CPU the server runs on, such as `linux/amd64`. |
| `postgres_major` | Your Postgres's major version, such as `17`. |
| `storage` | Where repositories are kept: `disk` for a folder (`file://`), `s3` for a bucket (`s3://`). |
| `servers` | How many server processes are running on your database now. |
| `active_users_7d` | Users who used a gs login in the last 7 days. |
| `pushes_7d` | Pushes in the last 7 days. |
| `reviews_created_7d`, `reviews_landed_7d` | Reviews created, and reviews landed, in the last 7 days. |
| `schema_version` | The database's schema version, three numbers: the app tables', the review data's and the repository storage's. |
| `days_since_first_boot` | Whole days since the server first set up its database. |

The error counts are kept by the hour in your database (the `error_counts`
table, a week of hours), so they cover every server and survive restarts,
except for up to a minute of counts on a server that crashed. The 24 hours
are the current hour and the 24 before it.

The collector keeps each ping for two years and keeps daily totals (how
many servers pinged, on which versions, and each field added up) after that.
It stores no IP addresses.

Turn it off in Admin > Server, or with `GITSTACK_USAGE_PING=off`.

| Variable | Default | Meaning |
| --- | --- | --- |
| `GITSTACK_USAGE_PING` | unset | `on` (or `true`) sends the ping and any other value, such as `off`, keeps it off, whatever Admin > Server says; the page then shows it read-only. Unset, the choice in Admin > Server decides. |
| `GITSTACK_USAGE_PING_URL` | `https://usage.alethi.dev/v1/ping/gitstack` | Where the ping goes, such as a collector of your own. A value that is not an `http` or `https` URL stops the server at start. |

## Advanced

| Variable | Default | Meaning |
| --- | --- | --- |
| `GITSTACK_ENV_FILE` | `.env` in the working directory | A file of `NAME=value` lines to load at start. Variables already in the environment win over it. |
| `GITSTACK_SOCKET` | `/tmp/gitstack.sock` | The unix socket git's hooks call the server on. At most 103 bytes long. |
| `GITSTACK_MAINTENANCE` | unset | `1` (or `true`) makes the server touch nothing (no database, no repo, no job) and answer every request with a 503, except the health check, which reports `maintenance`. `0` and `false` serve normally, and any other value stops the server, so a typo cannot start one that serves. |
| `GITSTACK_ENTITY_CACHE` | on | `off` turns off the in-memory cache of accounts and repos the server shares across requests, so every lookup reads the database. It is a kill switch for that cache. |

### Commits the server writes

The server writes commits of its own, such as a repo's first commit, a
land and a revert. A land's commit has the review's author as its author; the
committer is always the identity below.

| Variable | Default | Meaning |
| --- | --- | --- |
| `GITSTACK_SERVER_COMMIT_AUTHOR_NAME` | `gitstack` | The author of the server's own commits. |
| `GITSTACK_SERVER_COMMIT_AUTHOR_EMAIL` | `noreply@gitstack.local` | The author email of the server's own commits. |
| `GITSTACK_SERVER_COMMITTER_NAME` | `gitstack` | The committer of every commit the server writes. |
| `GITSTACK_SERVER_COMMITTER_EMAIL` | `noreply@gitstack.local` | The committer email. For GitHub to show signed commits as Verified, use a verified email of the GitHub account that holds the signing key. |
| `GITSTACK_SIGN_COMMITS` | `false` | Sign the commits the server writes. Needs `GITSTACK_SIGNING_KEY`, or the server refuses to start. |
| `GITSTACK_SIGNING_KEY` | unset | The key git signs with, given as a path, a key id, or the key's text starting `-----BEGIN`, which the server writes to a private temporary file. |
| `GITSTACK_SIGNING_FORMAT` | git's default | `openpgp`, `ssh` or `x509`. |
| `GITSTACK_SIGNING_PROGRAM` | git's default | The program git signs with, such as `gpg` or `ssh-keygen`. |

## Variables a self-host leaves unset

`GITSTACK_HOSTED` and the variables for the hosted service's plans,
billing and analytics (`GITSTACK_PLAN_ENFORCE`, `GITSTACK_SEED_DEMO`,
`GITSTACK_STRIPE_*`, `GITSTACK_POSTHOG_*`, `GITSTACK_AHREFS_ANALYTICS_KEY`)
exist for gitstack.sh, and a self-host leaves them unset. `check-config` warns when a
self-host sets plan enforcement, a Stripe key or an analytics key.

Development variables, such as `GITSTACK_DEV_AUTH` (a login that signs
anyone in as anyone), are for a laptop. The server refuses to start with
`GITSTACK_DEV_AUTH=true` unless `GITSTACK_PUBLIC_URL` is `localhost` or a
loopback address and `GITSTACK_LISTEN` is a loopback address, such as
`127.0.0.1:8080`. The default listen address, `0.0.0.0:<PORT>`, takes
connections from other machines, so it is refused.
