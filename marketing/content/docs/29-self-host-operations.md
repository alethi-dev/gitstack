---
title: Running the server
description: Watch a self-hosted GitStack's health and logs, use the admin pages and gsadmin, set up email, know what the server sends out, use maintenance mode, and fix the failures you are most likely to hit.
section: self-host
slug: self-host-operations
date: 2026-11-15
tags: [self-hosting, operations, troubleshooting]
draft: true
---

# Running the server

This page is for the day-to-day operator of a server, from health checks
and logs to fixes for the failures you are most likely to meet.

## Health and readiness

`GET /api/v1/health` is the server's health check. It needs no sign-in
and answers while the server is still starting, so point an uptime monitor
or a proxy's health check at it:

```sh
curl -fsS https://git.example.com/api/v1/health
```

| Field | Meaning |
| --- | --- |
| `version` | The server's release version, or `dev` for an unstamped build. |
| `app.ready` | `true` once the database is migrated and the boot work has run. Until then every other request gets a 503. |
| `app.waiting_on` | While `app.ready` is `false`, the boot step the server waits on, such as `database` or `settings`. The step's error is in the log. |
| `app.since` | When the server became ready, or when it started waiting. |
| `app.warm` | `true` once the server has also filled its repo caches after starting, or four minutes after it became ready if the fill is still running. |
| `app.warming` | While `app.warm` is `false`, what the server is still filling. |
| `db` | `ok`, `down`, or `waiting` while the server is not ready. |
| `repos` | `ok` or `down`, for the server's repo folder in its scratch folder. |
| `hooks` | `ok` or `down`, for the socket git's hooks call the server on. |
| `disk` | `ok`, or `low` once free space on the scratch folder's disk is under `GITSTACK_MIN_FREE_BYTES` and writes are refused. |
| `disk_total_bytes`, `disk_free_bytes`, `disk_used_pct` | The disk that holds the scratch folder (`GITSTACK_STORAGE_SCRATCH`). |

The check answers 200 while the server waits to become ready, so a
platform does not restart it into the same wait. A monitor that wants
"serving" should look for `"ready":true`. It answers 503 with
`"error":"component unavailable"` when the database, the repo folder or
the hook socket is down. Every API response also carries the version in
its `X-GS-Server-Version` header.

`GET /api/v1/ready` is the check for deploys and load balancers. It
answers 503 until both `app.ready` and `app.warm` are `true`, then answers
as the health check does. Point a rolling deploy's readiness check (a
Kubernetes `readinessProbe`, Railway's `healthcheckPath`) at it, so the old
server keeps the traffic until the new one is ready. Keep restart checks,
such as a Kubernetes `livenessProbe`, on `/api/v1/health`: a server
waiting on its database should be left to wait, not restarted.

## Logs

The server writes one JSON object per line to standard error, with
`time`, `level`, `msg` and the line's own fields, at level `info` and up.
`GITSTACK_LOG_LEVEL` sets another lowest level: `debug`, `info`, `warn` (or
`warning`) or `error`, in any case. A value the server does not know stops
it at start, and `check-config` prints the level it would use as
`log level: <level>`.

```sh
docker compose logs -f gitstack
docker compose logs --no-log-prefix gitstack | jq -c 'select(.level == "ERROR" or .level == "WARN")'
```

A healthy start logs, among others, `sign-in methods` with the methods the
server offers, `storage core on` with the object store and the cache
budget, `app database ready`, and `listening`.

Every request gets an ID in the `X-Request-Id` response header, and the
server's error page shows it. Search the log for that ID
(`"request_id":"<id>"`) to find what went wrong for someone who reports an
error.

## The admin pages

A site admin gets an Admin entry in the account menu, with a status dot
that shows when a check on the status board needs a look. To everyone else
every `/admin` page answers 404.

| Page | What it shows |
| --- | --- |
| `/admin` | The status board: one verdict each for the server, the data disk, git processes, the webhook and mirror queues, the GitHub API budget, the GitHub reconcile, and signups, with a sentence for each that needs a look |
| `/admin/users` | Every account with its sign-in methods. An account's page lists its sessions, devices, invites and repos, with buttons to sign it out everywhere, make or remove an admin, and disable or enable it. |
| `/admin/repos` | Every repo by disk size, with visibility and mirror state. A repo's page shows its grants, review counts, mirror state and size. |
| `/admin/storage` | Every repo's storage state, leases and caches ([Storage](/docs/self-host-storage#checking-storage-health)) |
| `/admin/server` | Who can sign up, Connect GitHub ([Connect GitHub](/docs/self-host-github)), and the [usage ping](/docs/self-host-configuration#usage-ping) |
| `/admin/client-ip` | The request that loaded the page as it arrived, and the client address the server reads from it under `GITSTACK_TRUSTED_PROXIES` ([HTTPS and proxies](/docs/self-host-https)) |
| `/admin/feedback` | Bug reports and feature requests people sent from the feedback dialog |

## gsadmin day to day

`gsadmin` is the operator CLI. It runs on your own machine and talks to the
server's admin API with an admin's token. Each release has a `gsadmin`
download for macOS and Linux;
[gsadmin](/docs/self-host-commands#gsadmin) covers installing it and
`gsadmin login`. The commands you reach for most:

| Command | What it does |
| --- | --- |
| `gsadmin status` | The server's version and uptime, and counts of repos, users, admins and sessions |
| `gsadmin users`, `gsadmin repos` | Every account, every repo |
| `gsadmin audit` | The admin audit trail |
| `gsadmin webhooks stats` | GitHub webhook deliveries by type and status, with failure reasons |
| `gsadmin storage doctor` | Every storage invariant across all repos, each problem with its fix |

[Server commands](/docs/self-host-commands) lists the rest, and the
`gitstack-server` subcommands that run inside the container.

## Email

The server sends one kind of email, the invite. When someone creates an
invite for an email address, the server mails the link through
[Resend](https://resend.com). Set two variables:

| Variable | Default | Meaning |
| --- | --- | --- |
| `GITSTACK_RESEND_API_KEY` | unset | A Resend API key. Unset, the server sends no email. |
| `GITSTACK_EMAIL_FROM` | `GitStack <notifications@gitstack.sh>` | The sender. Use an address on a domain your Resend account has verified. |
| `GITSTACK_SUPPORT_EMAIL` | unset | The address the emails name for help, and where replies go. |
| `GITSTACK_EMAIL_REPLY_TO` | unset | Where replies go, when not to the support address. Unset, they go to the support address or the sender. |

Without a key the server logs
`outbound email disabled: GITSTACK_RESEND_API_KEY unset - emails will be logged, not sent`
at start, writes each email to the log instead, and the invite
form says you send the link yourself. The link shows once, after you create
the invite, so copy it then.

## Telemetry and outbound connections

A self-host sends no analytics, and no usage report unless an admin turns
on the [usage ping](/docs/self-host-configuration#usage-ping). The PostHog settings
are the hosted service's, and the server ignores them without
`GITSTACK_HOSTED`, logging
`GITSTACK_POSTHOG_API_KEY is ignored without GITSTACK_HOSTED: a self-host sends no analytics`.

The server connects out to these, and only when you set them up:

| Destination | When |
| --- | --- |
| `api.github.com` and `github.com` (the release list) | Every hour, the update check reads the newest releases of `alethi-dev/gitstack-releases` and verifies their signatures, so it can tell `gs` clients and admins about a newer release. `GITSTACK_UPDATE_CHECK_DISABLE=true` turns it off. |
| GitHub's API and git | Once GitHub is connected: mirroring, imports, checks, and sign-in with GitHub |
| Your bucket's endpoint | With an S3 store |
| Your OIDC provider | With OIDC sign-in |
| `api.resend.com` | With `GITSTACK_RESEND_API_KEY` set, for each invite email |
| `usage.alethi.dev` (or `GITSTACK_USAGE_PING_URL`) | Once a day, with the usage ping on: the instance id, version, user count and repo count. Admin > Server, or `GITSTACK_USAGE_PING=off`, turns it off. |
| Your OpenTelemetry collector | With `GITSTACK_TELEMETRY_ENABLED=true` and its URL set |

People's browsers load profile pictures of GitHub-linked accounts from
`avatars.githubusercontent.com`.

### Send telemetry to your own collector

The server can export OpenTelemetry traces, metrics and logs over
OTLP/HTTP to a collector you run. It is off until you turn it on, in
`.env`:

```sh
GITSTACK_TELEMETRY_ENABLED=true
GITSTACK_TELEMETRY_OTLP_ENDPOINT=http://otel-collector:4318
```

The endpoint is the collector's base URL, and the server sends to
`/v1/traces`, `/v1/metrics` and `/v1/logs` under it, as the service
`gitstack-server`. The metrics include `http.server.request.duration` by
route, and the logs are the lines at `warn` and up. For a collector that
asks for credentials, set `OTEL_EXPORTER_OTLP_HEADERS` to comma-separated
`key=value` pairs, such as `authorization=Bearer%20<token>`, which the
OpenTelemetry SDK adds to each request.
`GITSTACK_TELEMETRY_SAMPLE_RATE` and `GITSTACK_TELEMETRY_LOG_LEVEL` change
the share of traces kept and the lowest level exported
([Observability](/docs/self-host-configuration#observability)).

When it is on, the server logs `opentelemetry enabled` at start, with the
collector's URL. An endpoint that is not an `http://` or `https://` URL
leaves telemetry off, with a warning in the log, and the server starts as
usual.

## Maintenance mode

`GITSTACK_MAINTENANCE=1` makes the server serve nothing. Every request gets
a 503 with `GitStack is down for maintenance; try again shortly.`, and
`/api/v1/health` answers 200 with `{"status":"maintenance"}`. It opens no
database, runs no job and takes no lock, so people see a maintenance page
instead of a proxy error while you work, and commands such as
`gitstack-server reviews` can run in the container beside it.

Set it in `.env`
([Other settings](/docs/self-host-install#other-settings)):

```sh
GITSTACK_MAINTENANCE=1
```

Then `docker compose up -d`. Remove the line and run `docker compose up -d`
again to serve. The variable takes `1` or `true` (and `0` or `false` for
off); anything else stops the server with
`GITSTACK_MAINTENANCE="<value>": want 1 or unset`.

## Troubleshooting

A setting the server cannot use at start stops it with one log line at
level `ERROR` and `"msg":"gitstack-server"`, whose `err` field says why,
and compose restarts it into the same error. Check the settings without
starting the server:

```sh
docker compose run --rm --no-deps --entrypoint gitstack-server gitstack check-config
```

It exits 0 when the server would start, and lists the sign-in methods, the
storage and the other settings it would run with.

### GITSTACK_SECRET_KEY is required

`docker compose up` refuses with
`set GITSTACK_SECRET_KEY, made once with openssl rand -base64 32`, or the
server logs
`GITSTACK_SECRET_KEY is required: set it in the environment or env file (generate one with: openssl rand -base64 32)`.
The key did not reach the container. On a server that has run before, use
the key it ran with, not a new one.

### Stored server settings do not open

The health check reports `"waiting_on":"settings"`, every page answers 503
`The database is unavailable. Try again shortly.`, and the log repeats
`stored server settings do not open with this GITSTACK_SECRET_KEY (...)`.
The server runs with a different key from the one that sealed its stored
GitHub App. Start it with the key from the same backup set as the
database. If that key is lost, remove the stored App with
[`gitstack-server settings forget-github`](/docs/self-host-commands#gitstack-server-settings-forget-github)
([The secret key](/docs/self-host-backups#the-secret-key)).

### A schema is newer than this server's

The log names one of the three sets of tables in Postgres:

```text
<the app database|the review data|the ref store>'s schema is at version <n>, newer than this server's <m>: a newer GitStack ran on it. Run that release or newer, or restore the backup taken before upgrading
```

For the ref store the server stops at start. For the app database it
repeats `app database not ready; retrying` and `/api/v1/health` reports
`"waiting_on":"database"`. For the review data it logs
`review data: refused on every repo` and refuses every repo's reviews. A
newer release migrated the database, and migrations only go forward. Run
that release again, or restore the backup you took before upgrading
([Migrations go forward only](/docs/self-host-upgrades#migrations-go-forward-only)).

### The database is unavailable

Every page answers 503 `The database is unavailable. Try again shortly.`,
`/api/v1/health` reports `"waiting_on":"database"`, and the log has
`app database not ready; retrying` with the driver's error. Postgres does
not answer, or `GITSTACK_DATABASE_URL` is wrong. Check
`docker compose ps postgres` and its log. The server retries on its own and
serves once Postgres answers. After five minutes it also logs
`app database not ready: the server answers 503 to every request` once a
minute.

### The object store belongs to another database

After a restore the server stops with
`the bucket belongs to another database` and
`with the server stopped, run gitstack-server storage bind in its container: it names the id to adopt`.
The restored database is new, and the store still names the old one. Link
them as [Restore](/docs/self-host-backups#restore), step 4, does:

```sh
docker compose run --rm --no-deps --entrypoint gitstack-server gitstack storage bind
docker compose run --rm --no-deps --entrypoint gitstack-server gitstack storage bind --adopt <id>
```

### This folder has no marker

The server stops with
`this database is linked to an object folder, and this folder has no marker`
and `put back the folder from the same backup as the database, or fix GITSTACK_OBJSTORE`.
The database was restored and `/data` was not, or `GITSTACK_OBJSTORE`
points at an empty folder. Put back `/data` from the same backup set
([Restore](/docs/self-host-backups#restore), step 3). Run
`gitstack-server storage bind` here only if that folder is meant to be this
database's.

### That is not this server's setup token

Each restart before the server is claimed prints a new token, and `/setup`
refuses an older one with this message. Use the newest line from
`docker compose logs gitstack | grep "setup token"`
([Claim the server](/docs/self-host-sign-in#claim-the-server)).

### No sign-in method is usable

The server stops with `no_sign_in_method: no sign-in method is usable`.
Passkeys need `GITSTACK_PUBLIC_URL` on `https` with a domain name, or
`http://localhost`, and the message ends with the reason they are off, for
example `(passkeys are off for GITSTACK_PUBLIC_URL: public URL host is an IP address)`.
Put the server behind a proxy that gives it a name and TLS
([HTTPS and proxies](/docs/self-host-https)), or configure GitHub or OIDC
sign-in.

### Another gitstack-server holds the instance lock

The server stops with
`refusing to start: another gitstack-server ... already holds the instance lock`.
A second server process runs with the same scratch folder
(`GITSTACK_STORAGE_SCRATCH`), whose `core/gitstack-server.lock` the first
one holds. Stop it, because one server per database is the only supported
layout. The lock goes with the process that held it, crash included, so do
not delete the lock file.

### GitHub webhooks do not arrive

GitHub sends webhooks to `<GITSTACK_PUBLIC_URL>/hooks/github`, so the URL
has to be reachable from the internet over HTTPS. Open the App's Advanced
tab on GitHub for its recent deliveries and their responses:

| Response | Cause |
| --- | --- |
| Timeout or connection error | GitHub cannot reach the server. Check the proxy and that the public name resolves from outside. |
| `401` with `bad_signature` | The webhook secret the server holds differs from the App's. Set `GITSTACK_GH_APP_WEBHOOK_SECRET` to the App's secret, or unset it so the stored one applies. |
| `503` with `github_inbound_disabled` | The server has no GitHub App or no webhook secret. Connect GitHub on Admin, Server. |
| `202` | Accepted. `gsadmin webhooks stats` shows whether it applied. |

A background poll also re-syncs each linked repo, so a dropped webhook is
caught within the hour. The Reconcile check on `/admin` goes amber after
30 minutes without a poll and red after an hour.

### gs says the server needs a newer gs

`gs` prints
`this server needs gs <version> or newer, and this is gs <version>. Upgrade gs to continue: gs update`.
The server refuses clients older than its floor. Run `gs update`
([Upgrades](/docs/self-host-upgrades)).

### Pushes refused for low disk space

`git push` prints
`gitstack: the server data volume is low on free space, so writes are temporarily disabled.`
and `/api/v1/health` reports `"disk":"low"`. The disk that holds the
scratch folder has less free than `GITSTACK_MIN_FREE_BYTES` (512 MiB by
default). Free
space or grow the disk, and writes resume within seconds with no restart.
With a folder store the repo files are what grows there
([Growth and deletes](/docs/self-host-storage#growth-and-deletes)).

### The cache disk is full

The caches live on the container's own disk, which is Docker's storage on
the host. When it fills, git commands in the server fail with
`No space left on device`, and the checks and compaction wait with
`storage core: waiting for disk space: <path> has <n> bytes free; the job needs about <m>`.
The log may also show
`repocache: a fill takes the caches past their budget; every other cache is in use`.

The caches are disposable, so recreate the container to empty them:

```sh
docker compose up -d --force-recreate gitstack
```

Then set `GITSTACK_STORAGE_CACHE_BUDGET` to a size the disk can hold with
room to spare, or free space in Docker's storage on the host
([The cache disk](/docs/self-host-storage#the-cache-disk)).

### A storage setting the server cannot use

The server stops with
`the storage core cannot use a storage setting: ...` and the setting's
problem, for example
`GITSTACK_STORAGE_CACHE_BUDGET is not a size (like 20GiB) or a percentage of the scratch disk from 1% to 90% (like 50%)`
or `objstore: s3 needs a bucket and credentials`. The message names the
variable to fix and never its value.

### Locked out of the admin account

Mint a one-time recovery link in the container, valid for 10 minutes:

```sh
docker compose exec -u gitstack gitstack gitstack-server admin login-link alice
```

The link signs in to a page where the account adds a new sign-in method.
[Claim the server and sign in](/docs/self-host-sign-in) covers recovery in
full.
