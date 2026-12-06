# Running GitStack in production

This is the operator guide for self-hosting `gitstack-server`: supported
topology, installation, configuration, upgrades, and rollback. Backup,
secret rotation, and incident recovery live in
[backup-and-recovery.md](backup-and-recovery.md); reverse-proxy
requirements live in [reverse-proxy.md](reverse-proxy.md). Sign-in
methods and who may sign up are in [sign-in.md](sign-in.md), with
[oidc.md](oidc.md) for an OIDC provider and
[account-recovery.md](account-recovery.md) for recovery links.

## Supported topology: one server, two during a deploy

Run one `gitstack-server` per database. Git data is on the storage core
([storage.md](storage.md)): refs in Postgres, packs in a bucket or a
folder, and a cache of each repo on the server's own disk. Every write
takes the repo's lease in Postgres, the cluster jobs run on the one server
holding their lease, and sessions are read through to Postgres, so two
servers over one database stay correct: a deploy that starts the new
server before it stops the old one (Railway's, with no volume attached)
runs two for a few minutes ([no volume](../design/2026-11-15-no-volume.md),
"The one hard part"). Running two all the time is not supported yet: each
server's in-memory sign-in handshakes and live-refresh streams are its
own, and each keeps its own caches.

### The instance lock

At startup, before it touches the database, the server takes an exclusive
advisory lock (flock) on `gitstack-server.lock` in the storage core's
folder (`<GITSTACK_STORAGE_SCRATCH>/core`, default
`/tmp/gitstack-storage/core`) and holds it for the process lifetime. A
second `serve` on the same machine with the same scratch folder exits
immediately with an error naming the holder (pid, host, start time) and
this document, instead of sharing the repo caches and the lease holder id
kept there ([storage.md](storage.md#the-scratch-folder)). Servers on
different machines or containers each have a folder of their own.

- **Never delete the lock file.** The lock is the flock, not the file: the
  kernel releases it the moment the holding process exits, cleanly or by
  crash, so a stale file from a dead instance never blocks a restart and
  needs no cleanup. If startup reports the lock is held, another server
  process is alive on this machine: find and stop it, or give the second
  one a `GITSTACK_STORAGE_SCRATCH` of its own.
- Keep the scratch folder on a local disk: network filesystems (NFS/SMB)
  may not propagate flock.

Deployment guidance:

- **Kubernetes**: `replicas: 1`. A rolling update's overlap is safe for
  the data; a folder store on a ReadWriteOnce volume needs `Recreate`, since
  the new pod may not mount it while the old one runs.
- **Railway/Fly/etc.**: one service instance; disable autoscaling.
- Scale **up** (CPU/RAM/disk), not out. Current practical limits are those
  of one Postgres database and one server's git-subprocess concurrency,
  documented in [reverse-proxy.md](reverse-proxy.md).

## Installation (container)

The production artifact is the container image built by `Dockerfile`
(server + `gs` + built UI). Minimal run:

```sh
docker run -d --name gitstack \
  -p 8080:8080 \
  -v gitstack-data:/data \
  -e GITSTACK_DATABASE_URL=postgres://... \
  -e GITSTACK_OBJSTORE=file:///data/objects \
  -e GITSTACK_SECRET_KEY="$(openssl rand -base64 32)" \   # generate ONCE, then store it — see backup-and-recovery.md
  -e GITSTACK_PUBLIC_URL=https://git.example.com \
  -e GITSTACK_SIGNUP_MODE=allowlist \
  -e GITSTACK_AUTH_ALLOWLIST=alice,bob \
  <image>
```

Then put a TLS-terminating reverse proxy in front of it, configured per
[reverse-proxy.md](reverse-proxy.md), and list it in
`GITSTACK_TRUSTED_PROXIES`: the per-IP rate limits key on the client
address the proxy forwards, so the proxy setup is a correctness
requirement.

Container security model:

- The image starts as root **only** to repair ownership of mounted volumes
  (platform-provisioned volumes arrive root-owned), then drops to the
  dedicated `gitstack` user (UID/GID 10001) via `setpriv` with an emptied
  bounding set. The server itself never runs as root.
- On Kubernetes you can skip the root path entirely: set
  `runAsUser: 10001`, `runAsGroup: 10001`, `fsGroup: 10001` and the
  entrypoint execs straight through.
- Writable surfaces: `/data` (the storage core's objects folder with the
  shipped compose file, and nothing else), `/var/lib/gitstack` (git/ssh
  client state), `/tmp` (the storage core's scratch folder with its caches,
  lease holder id and instance lock; the hook socket; materialized signing
  keys). Everything else can be read-only.
- Verify a candidate image with `./test/docker-smoke.sh`, which asserts it
  boots healthy as non-root, including with a root-owned volume.

Git version floor: the server shells out to the system `git` for
receive-pack, and every `gs push` is an atomic push (the branch ref and the
manifest ref update together or not at all). That needs a server git of 2.4
or later with the `atomic` capability advertised, which is git's default;
do not set `receive.advertiseAtomic=false`. Against a server without it,
`gs push` refuses with "the receiving end does not support --atomic push"
and never falls back to a non-atomic push. The image's Debian git is well
past the floor.

## Configuration

Everything is environment variables (optionally loaded from an env file
via `GITSTACK_ENV_FILE`; real environment always wins). `.env.example`
documents the full surface, including GitHub OAuth/App integration and
landed-commit signing. The core set:

| Variable | Default | Notes |
|---|---|---|
| `GITSTACK_SECRET_KEY` | — | **Required**; server refuses to start without it. Signs sessions/tokens and encrypts stored GitHub credentials. Generate with `openssl rand -base64 32` and treat as unrotatable-without-consequences (see backup-and-recovery.md). |
| `GITSTACK_PUBLIC_URL` | `http://localhost:8080` | External URL; used for OAuth callbacks and links. On Railway, falls back to `https://$RAILWAY_PUBLIC_DOMAIN`. |
| `GITSTACK_SIGNUP_MODE` | `closed` | `open` \| `allowlist` \| `closed`. Fails safe: unset means no new signups. User-to-user invites admit new users in every mode (see "Signups and invites" below). Unset, an admin picks `closed` (invited only) or `open` (anyone) on Admin, Server; set, it wins and that page shows it read only. |
| `GITSTACK_SETUP_TOKEN` | made at boot | The setup wizard's token. A self-host with no users sends every page to `/setup`, which asks for this token and then makes the first account, an admin, with a passkey; the server prints a token it made to its log at every boot until then. A token you set must be at least 32 characters (`openssl rand -hex 32`); a shorter one is refused by `/setup` (the page and an error in the log say so) while the server serves everything else, and once the server has a user it is never read. The hosted service has no wizard and ignores it. See [the design](../design/2026-11-11-setup-wizard.md). |
| `GITSTACK_SIGNUP_USER_CAP` | `0` (off) | Total-account capacity gate. Once the server holds this many user accounts, signups the mode would otherwise admit are refused with an "at capacity" message and the waitlist form on `/login`. Invites keep admitting past the cap, exactly as they bypass `closed` mode. Runtime knob: the user count behind it is cached for about 30 seconds, so crossing the cap (or changing the value and restarting) takes effect without a rebuild. |
| `GITSTACK_HOSTED` | `false` | The hosted service (gitstack.sh). On, the server serves the public site (homepage, docs, blog, changelog, legal pages, `/install.sh`, the committed share cards under `/og/`, the newsletter endpoint and the sitemap), sends analytics when the PostHog and Ahrefs keys are set, and turns `GITSTACK_SEED_DEMO` and `GITSTACK_PLAN_ENFORCE` on unless they are set. It also turns `GITSTACK_PASSKEY_SIGNUP` off unless it is set, and silences that setting's open-mode warning: the hosted service admits every method in `open` mode on purpose, up to `GITSTACK_SIGNUP_USER_CAP`. Off (a self-host), `/` goes to sign-in or the dashboard, the console's docs, changelog and pricing links open on gitstack.sh, robots.txt is served without a sitemap, and the analytics keys are ignored. Boot and `check-config` warn about settings a self-host ignores or that turn on hosted behaviour: an analytics key, `GITSTACK_PLAN_ENFORCE=true`, a Stripe key. |
| `GITSTACK_SEED_DEMO` | `GITSTACK_HOSTED` | Seeds the read-only demo repos at boot. |
| `GITSTACK_PLAN_ENFORCE` | `GITSTACK_HOSTED` | Enforces the hosted plans' limits. A self-host has none. |
| `GITSTACK_PASSKEY_SIGNUP` | on without `GITSTACK_HOSTED`, else `false` | Lets a new account sign up with a passkey (on `/signup`), admitted like a GitHub signup: the mode, the cap, invites and the hourly cap. Boot and `check-config` warn when it is on in `open` mode without `GITSTACK_HOSTED`. Passkey sign-in and adding a passkey in Settings need only a domain public URL (`GITSTACK_PUBLIC_URL` on https, or `http://localhost`), not this. |
| `GITSTACK_AUTH_ALLOWLIST` | — | Comma-separated GitHub logins when mode is `allowlist`. |
| `GITSTACK_OIDC_ISSUER`, `GITSTACK_OIDC_CLIENT_ID`, `GITSTACK_OIDC_CLIENT_SECRET`, `GITSTACK_OIDC_NAME`, `GITSTACK_OIDC_SCOPES`, `GITSTACK_OIDC_TRUST_EMAILS` | unset (off) | One OpenID Connect provider for sign-in and signup. A malformed setting refuses to start. Setup, the redirect URI and the email rule are in [oidc.md](oidc.md). |
| `GITSTACK_TRUSTED_PROXIES` | unset | The proxies in front of the server, comma-separated: CIDRs, single addresses, `private` (RFC 1918 and IPv6 unique local, loopback, link-local, carrier-grade NAT) and `cloudflare` (Cloudflare's published edge ranges). Set, the server reads `X-Forwarded-For`, `Cf-Connecting-Ip` and `X-Forwarded-Proto` only from a listed peer: a peer that is not listed is the client, and from a listed one `X-Forwarded-For` is read from the right past listed hops. Unset, no peer is a proxy: those headers are ignored, a request's client IP is the address it connected from, and only the server's own TLS makes a request HTTPS (an `https://` `GITSTACK_PUBLIC_URL` makes every request HTTPS anyway: cookies keep `Secure`). Behind a reverse proxy every client then shares the proxy's address, so set it. Until it is set: on Railway, the rate limits key on `X-Real-IP`, which Railway's edge overwrites; elsewhere everyone behind the proxy shares one budget. Once 20 requests relayed by a private-network proxy arrive with none through a trusted proxy the server logs an error every 10 minutes and Admin, Overview warns; the server logs a warning at start and `check-config` reports it. An `X-Forwarded-For` entry that is not an address ends the walk at the listed hop to its right. List only your proxies: `private` also trusts any client on a private network as a proxy. One reverse proxy on the same host or private network: `private`. Behind Cloudflare: add `cloudflare`. IPv6 clients are rate limited by their /64. An entry that is not an address or a keyword refuses to start. |
| `GITSTACK_CLOUDFLARE_ORIGIN_SECRET` | unset | A secret your Cloudflare zone adds to every request it forwards, in the `X-GitStack-Origin-Secret` header (a Request Header Transform Rule; steps in [reverse-proxy.md](reverse-proxy.md#cloudflare)). A request that carries it came through your Cloudflare, so its client IP is `Cf-Connecting-Ip`, whatever proxies sit between Cloudflare and the server; use it when those proxies have no published addresses to list in `GITSTACK_TRUSTED_PROXIES`, as on Railway. Once set, a request without it, or with a wrong one, never has `Cf-Connecting-Ip` read: `GITSTACK_TRUSTED_PROXIES` (set or unset) decides its client IP. A request that carries it also has its `X-Forwarded-Proto` read, since it came through your Cloudflare and its proxies; one without it has HTTPS judged by `GITSTACK_TRUSTED_PROXIES`. At least 32 printable characters (`openssl rand -hex 32`); two comma-separated values are both accepted, for rotation; a shorter value or a third refuses to start. The server keeps only each value's SHA-256, compares in constant time, and removes the header from every request before anything else reads it, so it never reaches a log, page or proxied request. `check-config`, the boot log and the deploy log say how many values are set, never one. Admin, Client IP shows whether it is set and whether the request matched, and the public health check's `via_trusted_proxy` says whether the request that asked came through a trusted proxy (a yes or no, never the secret): `mage deploy` asks it through the site before deploying and refuses on no, and asks the new build again once it serves. On Railway it may be sealed, like production's other secrets ([Sealed variables on Railway](#sealed-variables-on-railway)). **Rotating:** set `<new>,<old>` and deploy; change the Cloudflare rule's value to `<new>`; check Admin, Client IP shows "Origin secret matched: yes"; then set `<new>` alone and deploy. |
| `GITSTACK_ADMIN_ACCOUNTS` | — | Comma-separated accounts promoted to site admin at startup and on sign-in, as `github:<numeric user id>` (look it up at `https://api.github.com/users/<login>`) or `user:<ulid>` (the GitStack account's ULID, shown on `/admin/users/<handle>`; for an account with no GitHub). Admins are named by account, not handle, because a handle freed by a deleted account can be taken by someone else. Promotion is one-way: removing an entry never demotes. A malformed entry refuses to start. The old `GITSTACK_ADMIN_HANDLES` is ignored, with a startup warning. |
| `PORT` / `GITSTACK_LISTEN` | `8080` / `0.0.0.0:$PORT` | Listen address. |
| `GITSTACK_TLS_CERT_FILE` / `GITSTACK_TLS_KEY_FILE` | off | PEM certificate and key for serving HTTPS (and so HTTP/2) directly. Set both or neither; one without the other refuses to start. Leave unset behind a TLS-terminating proxy such as Railway's. The local sandbox sets them from mkcert. |
| `GITSTACK_SOCKET` | `/tmp/gitstack.sock` | Hook socket (local filesystem). The pre-/post-receive hooks a push runs receive only this path (handed over as `GITSTACK_HOOK_SOCKET`, which is server-set and not an operator knob) and `GITSTACK_HOOK_CURL=1`, which tells them to reach it with one `curl` call; the rest of the server environment, secrets included, is never forwarded to them. Without `curl` on the server's `PATH` the hooks start the server binary instead, which works but costs a process start a hook (about 25 ms on Linux), and the server logs a warning at start. |
| `GITSTACK_MIN_CLIENT_VERSION` | the build's floor | Reject `gs` clients older than this with HTTP 426 (`client_upgrade_required`). Every build has a floor of its own (`MinClient` in `internal/buildinfo/release.go`, one minor behind its release); this variable can raise it, never lower it. A lower value, or one that is not a version, is ignored with a warning at start and in `check-config`. Applies only to API requests that send `X-GS-Client-Version` (gs does); the web UI, other API clients and git itself are not affected, and a `dev` gs build always passes. |
| `GITSTACK_MAX_PACK_BYTES` | unlimited | Per-push byte cap on `git-receive-pack`, enforced in the app so it holds regardless of proxy config. Accepts plain bytes or binary units (`1GiB`, `512M`). Unset means unlimited: the app relies on the reverse-proxy body cap, and a single oversized push can fill the scratch disk, which holds every repo's cache, taking all pushes down at once. Setting it is strongly recommended; `2GiB` is a generous starting point. |
| `GITSTACK_MAX_REPO_BYTES` | unlimited | Per-repository on-disk cap, same size syntax. A content push into a repo at the cap is refused with a clear message, while deletion-only pushes still work so branches can be pruned; below the cap, the remaining budget tightens the per-push limit so one push cannot blow through it. GitHub imports are held to the same cap (refused up front from GitHub's reported size where available, with the clone itself watched and cut off at the cap as the backstop), and a repo at the cap also stops the inbound GitHub webhook/reconcile fetches from growing it further. |
| `GITSTACK_MIN_FREE_BYTES` | `512MiB` | Low-disk read-only threshold, same size syntax. When free space on the scratch folder's disk (`GITSTACK_STORAGE_SCRATCH`) drops below it, pushes, review landing, imports, and inbound GitHub syncs are refused with a clear message instead of letting a full disk break the repos mid-write. An import whose GitHub-reported size cannot fit above the mark is refused before cloning, and an in-flight import clone is cut off if it drives the disk below the mark. Clone/fetch and repo deletion keep working, and writes resume automatically once space frees. Set `0` to disable (not recommended: all repos' caches share one disk). |
| `GITSTACK_LANE_MAX_BYTES` | `50MiB` | Unlanded lane storage per contributor per repo, same size syntax: the disk usage reachable from a contributor's lane tips (`refs/lanes/<ulid>/*`) and not from any branch, measured at each lane push over their open lanes. A push past it is refused. Lane objects never count toward the repo owner's storage. `0` turns it off. |
| `GITSTACK_LANE_MAX_PUSH_BYTES` | `10MiB` | Per-push cap for a pusher without write on the repo (a lane contributor), on top of `GITSTACK_MAX_PACK_BYTES`. Members keep the plan's pack cap. `0` turns it off. |
| `GITSTACK_LANE_MAX_STACKS` | `10` | Open lanes one contributor may have in a repo (a lane with an open review, or with no review yet); a push opening one more is refused. Landed and abandoned lanes free their slot. `0` turns it off. |
| `GITSTACK_NEW_ACCOUNT_DAILY_PUSHES` | `20` | Lane pushes an account in its first seven days may make a day on repos it cannot write. `0` turns it off. |
| `GITSTACK_NEW_ACCOUNT_DAILY_COMMENTS` | `20` | Comments and replies an account in its first seven days may post a day on repos it cannot write. `0` turns it off. |
| `GITSTACK_POSTHOG_API_KEY` | off | Optional product/error analytics. Ignored without `GITSTACK_HOSTED`. |
| `GITSTACK_AHREFS_ANALYTICS_KEY` | off | Optional [Ahrefs Web Analytics](https://ahrefs.com/web-analytics) on the public site pages (home, docs, blog, changelog, legal): the `data-key` from Ahrefs' install snippet. Cookieless; adds `https://analytics.ahrefs.com` to those pages' `connect-src`. Console pages never load it. |
| `GITSTACK_POSTHOG_PROJECT_URL` | off | PostHog project browser URL (e.g. `https://us.posthog.com/project/12345`). The PostHog button beside the last 24 hours' errors on the `/admin` Overview. |
| `GITSTACK_RESEND_API_KEY` | off | Outbound email (invites, security and billing notices) via [Resend](https://resend.com). Unset = log-only dev mode: rendered emails are logged, nothing is sent. Secret; never logged. |
| `GITSTACK_EMAIL_FROM` | `GitStack <notifications@gitstack.sh>` | Sender for outbound email. Its domain must be verified in Resend (see below). |
| `GITSTACK_SUPPORT_EMAIL` | unset | The help address emails name, and the Reply-To when `GITSTACK_EMAIL_REPLY_TO` is unset (gitstack.sh sets `support@alethi.dev`). |
| `GITSTACK_EMAIL_REPLY_TO` | unset | The Reply-To on every email. Unset, it is `GITSTACK_SUPPORT_EMAIL`, and with neither replies go to the sender. |
| `GITSTACK_ENTITY_CACHE` | on | The kill switch for the cache of users, org memberships, orgs, repos with their grants and plans that requests share. `off` (or `false`, or `0`) turns it off at startup, and every lookup then reads the database, once a request; any other value leaves it on. Every write clears what it changed before it returns, so it needs no tuning; turn it off only to rule it out while chasing a stale read. |
| `GITSTACK_DEV_AUTH` | `false` | Never set in production: it disables authentication. The server refuses it on Railway, with a `GITSTACK_PUBLIC_URL` off this machine, and with a `GITSTACK_LISTEN` that is not a loopback address (the default, `0.0.0.0:$PORT`, is refused). |
| `GITSTACK_GH_OAUTH_MODE` | off | Never set in production. `local` replaces GitHub sign-in with the local sandbox's stand-in for GitHub, where anyone signs in as any GitHub account they type. The server and `check-config` refuse it without `GITSTACK_DEV_AUTH`. |

The storage core's variables (`GITSTACK_OBJSTORE`,
`GITSTACK_STORAGE_SCRATCH` and the rest) are in [storage.md](storage.md).
The core is the server's only storage, so a storage setting the server
cannot use stops it from starting, and `check-config` fails on it.
`GITSTACK_STORAGE` and `GITSTACK_STORAGE_HOOKLOG` are no longer read, and
neither are `GITSTACK_DATA_DIR` and `GITSTACK_REPO_ROOT`: the server keeps
nothing on a data dir.

The app tables (users, sessions, devices, repos and their grants, orgs,
billing, the copy of GitHub issues and checks, feedback with its
screenshots) and every repo's review data live in the Postgres database
`GITSTACK_DATABASE_URL` names. The server needs it: without it, it starts
and answers 503 to every request but its health check, and
`check-config` fails. The server migrates the app tables itself
(`app_goose_version`), behind its ready gate, at every start.
`GITSTACK_MAINTENANCE` (`1`) makes `serve` answer only its health check.
The review data's restore steps are in
[backup-and-recovery.md](backup-and-recovery.md#review-data-in-postgres).

### Checking settings before a deploy

`gitstack-server check-config` reads the environment exactly as `serve`
does and runs the startup checks that need no database, network or file,
without starting anything or writing anything. It exits 0 when the server
would start and 1 when not, naming the bad variable and never printing a
value (every value of six characters or more in a message is replaced by
the variable's name). `--json` prints the result for scripts, `--railway`
checks as a server on Railway. A storage setting the core cannot use
fails it, as it stops the server. It names the trusted proxies, and warns
when `GITSTACK_TRUSTED_PROXIES` is unset. It says whether
`GITSTACK_CLOUDFLARE_ORIGIN_SECRET` is set and how many values it holds,
never a value.

```sh
GITSTACK_ENV_FILE=prod.env gitstack-server check-config
```

#### Sealed variables on Railway

Railway's API and CLI never return a sealed variable's value, so the
deploy's check (`mage deploy`, `cmd/proddeploy`) cannot see one. It keeps
a list of the variables production seals, `sealedVars` in
`cmd/proddeploy/configcheck.go`: `GITSTACK_STRIPE_SECRET_KEY`,
`GITSTACK_STRIPE_WEBHOOK_SECRET`, `AWS_ACCESS_KEY_ID`,
`AWS_SECRET_ACCESS_KEY`, `GITSTACK_CLOUDFLARE_ORIGIN_SECRET`,
`GITSTACK_GH_APP_CLIENT_SECRET`, `GITSTACK_GH_APP_PRIVATE_KEY`,
`GITSTACK_GH_APP_WEBHOOK_SECRET`, `GITSTACK_GH_CLIENT_SECRET`,
`GITSTACK_SECRET_KEY`, `GITSTACK_SIGNING_KEY` and
`UPSTASH_REDIS_REST_TOKEN`. One that Railway returns is checked with its
value. One it does not return is assumed set: the check gives it a
placeholder that passes the server's rules (a throwaway RSA key, made in
memory for each check, for `GITSTACK_GH_APP_PRIVATE_KEY`; text of 32
characters or more for the rest) and lists it as not checked. So each can
be sealed at any time, in any order, before or after a deploy.

The check names the variables it filled in `GITSTACK_CHECK_SEALED`. With
`GITSTACK_SECRET_KEY` among them, settings stored in Admin > Server (a
connected GitHub App, the sign-up mode) cannot be opened with the
placeholder, so `check-config` lists them as not checked instead of
failing. The value of a sealed variable still matters to the server: the
check only assumes it is right. Seal a variable on Railway, then add it to
`sealedVars` and to `productionSeals` in
`cmd/proddeploy/configcheck_test.go`.

## Signups and invites

Beyond the operator-managed gate (`GITSTACK_SIGNUP_MODE` +
`GITSTACK_AUTH_ALLOWLIST`), existing users can admit new users directly
with invites — no allowlist edit or redeploy:

- Invites are **link-first**: a user generates a single-use link
  (`$GITSTACK_PUBLIC_URL/invite/<token>`) from **Settings → Invites** and
  pastes it to the invitee directly. The link expires after 30 days; only
  a hash of the token is stored. The recipient lands on an onboarding
  page (who invited them, what GitStack is, the expiry) and signs up from
  there with GitHub, or with a passkey or the OIDC provider when the
  server offers them ([sign-in.md](sign-in.md#who-can-create-an-account)).
  Redeeming a valid invite admits a new user even when signup mode is
  `allowlist` or `closed`: invites are an additional admission path, not
  a replacement for the allowlist.
- The invitee **email is optional** record-keeping. Invites created
  without one show a "link only" delivery state. When an email was
  provided AND `GITSTACK_RESEND_API_KEY` is set, creating the invite also
  emails the link; the pending table shows per-invite delivery state, and
  a failed send can be re-sent from there — a re-send issues a **fresh**
  link (only the token's hash is stored, so the original cannot be
  re-emailed) and the old link stops working. Without the API key, invite
  emails are logged instead of sent and the link stays the only delivery
  path.
- The default per-user quota is **10** non-revoked, non-expired invites.
  Revoking a pending invite (or letting it expire) refunds the slot.
  There is deliberately no self-serve way to raise the quota — the UI
  tells users to contact you. Site admins have unlimited invites.
- Operator verbs:
  - `gsadmin user set-invite-quota <handle> <n>` — raise (or lower) a
    user's quota.
  - `gsadmin user invites <handle>` — a user's quota, remaining slots,
    and every invite they've issued, for support conversations.
- Accounts provisioned through an invite record the inviter in
  `users.invited_by`. Disabled accounts cannot send invites, and quota
  changes land in the admin audit trail like every other user mutation.

### Outbound email deliverability (one-time Resend setup)

Before enabling `GITSTACK_RESEND_API_KEY` in production, verify the sending
domain in the Resend dashboard and publish the DKIM and SPF DNS records it
generates for `gitstack.sh` (or whatever domain `GITSTACK_EMAIL_FROM` uses).
Without domain verification Resend rejects sends from that address, and
without DKIM/SPF invite mail lands in spam. This is a one-time DNS setup per
sending domain.

## Persistent state layout

What the server keeps lasts in two places: Postgres
(`GITSTACK_DATABASE_URL`: the app tables, review data and every repo's
refs) and the object store (`GITSTACK_OBJSTORE`: every repo's packs). With
the shipped compose file the object store is a folder on the
`gitstack-data` volume:

```
/data/objects/files/repos/<id>/   every repo's packs (its refs are in Postgres)
/data/objects/tmp/                uploads in progress
/data/objects/gitstack-binding    the marker naming the database the folder belongs to
```

Own it with UID 10001, mode 0700 (the entrypoint repairs this when the
container initializes as root). The scratch folder on the server's own
disk holds only what can be made again: the repo caches, the lease holder
id and the instance lock ([storage.md](storage.md#the-scratch-folder)).

A volume an older build used may also hold `repos/`, `gitstack.db`,
`feedback-assets/`, `storage-shadow/` and `gitstack-server.lock`. Nothing
reads them; delete them once a backup is taken. A server still on the
SQLite app tables (a build from before 2026-11-08) must first run a build
from before batch C of the no-volume plan, which imports `gitstack.db` at
its first start.

## Upgrades

Schema migrations (goose) run automatically at server startup; there is no
separate migration step. Procedure:

1. Take a backup (see backup-and-recovery.md) — this is what makes
   rollback possible.
2. Deploy the new image. Prefer stop-then-start over overlapping
   instances.
3. Verify `GET /api/v1/health` returns healthy, then exercise one real
   flow (`gs stack` against a repo, load a review page).

Moving production's git to a new version has its own checklist:
[git-upgrade.md](git-upgrade.md).

### Deploys and in-flight pushes: the drain window

On every deploy the platform sends SIGTERM to the old process, waits,
then SIGKILLs it; with no volume attached, Railway does that once the new
one is healthy and serving. The server treats SIGTERM as the start of a
drain, not a stop:

1. New git requests (clone, fetch, push) are refused at the advertise step
   with HTTP 503 and `Retry-After`. `gs` treats that status as transient
   and retries; the git CLI reports it and never starts a transfer.
2. Git operations already running are allowed to finish, for up to 120
   seconds. A normal push completes in seconds; the bound only matters for
   a very large transfer.
3. The HTTP and hook servers then shut down (5 seconds).
4. GitHub mirror pushes already queued (every land queues one) are allowed
   to finish, for up to 15 seconds, so a deploy does not leave the mirror
   behind.
5. The app database's pools close and the process exits.

**Set the platform's drain window to at least 150 seconds** so SIGKILL
cannot arrive before step 5. On Railway that is the service's "Draining
time" setting (`drainingSeconds` in Railway's config; gitstack.sh sets
150), or the `RAILWAY_DEPLOYMENT_DRAINING_SECONDS` variable; on
Kubernetes it is `terminationGracePeriodSeconds`. A window shorter than
the drain turns every deploy back into the failure this exists to
prevent: a push killed between its hooks and its ref commit
(issue #263).

Any push still running when the 120-second grace expires is logged as
`git drain grace expired; killing in-flight git subprocess` with the
service, repository, pusher, and running time, so an incident report can
name it. `git drain complete` marks a clean drain. Likewise
`mirror drain complete` marks step 4 finishing in time, and
`mirror drain grace expired; abandoning GitHub mirror pushes` names how many
were still queued; `gs repo resync-github` catches the mirror up.

If you self-host with a GitHub mirror or hosted-service parity in mind,
note that server and `gs` versions are released together, and each side
holds the other to a floor one minor behind it: server X.Y serves `gs`
X.(Y-1) and later, and `gs` X.Y works with servers X.(Y-1) and later. A
`gs` older than the server's floor (or than a higher
`GITSTACK_MIN_CLIENT_VERSION`) gets HTTP 426, `client_upgrade_required`,
telling its user to upgrade. A server older than a `gs`'s floor is refused
by that `gs` with `server_upgrade_required`, which asks the user to have the
server upgraded; upgrade the server before people install the next minor of
`gs`. The server's floor is for `gs` only: an API request that does not send
`X-GS-Client-Version` (the web UI, curl, an editor or agent tool calling
`/api/v1`) is served as before, and git clone, fetch and push are never
gated. Development builds (`dev`) pass both floors.

## Rollback

Down migrations exist but nothing runs them; do not rely on them. What a
rollback needs depends on the server:

- **New version misbehaves, no schema change involved** (check the
  release notes, or compare the newest `version_id` in
  `app_goose_version`, `reviewdb_goose_version` and
  `refstore_goose_version` before and after): redeploy the previous image
  over the same database and object store. Nothing else needed.
- **The new version ran migrations, on the hosted service**
  (`GITSTACK_HOSTED`): the previous image serves the newer schema and logs
  `serving a database migrated by a newer build`. That works when every
  migration it missed only added things, which is what the expand and
  contract rule below keeps true. Redeploy it over the same database.
- **The new version ran migrations, on a self-host**: the previous image
  refuses the newer schema at startup. Restore the pre-upgrade backup
  (database **and** object store together: they must stay consistent), then
  redeploy the previous image. Anything written between upgrade and
  rollback is lost; that trade-off is why step 1 of every upgrade is a
  backup.

### Schema changes: expand, then contract

gitstack.sh deploys a main commit by hand (`mage deploy <sha>`) and rolls
back by deploying an older build over the database the newer one
migrated. A migration is safe to roll back over when the build before it
can still run all of its queries:

- Safe: a new table, a new nullable column, a new column with a default,
  a new index.
- Breaks the previous build: `DROP TABLE`, `DROP COLUMN`, any `RENAME`,
  `ALTER COLUMN ... TYPE`, `SET NOT NULL`, and `ADD COLUMN ... NOT NULL`
  without a `DEFAULT` (the previous build's inserts leave it out).

To remove or tighten something, split the change across two deploys:

1. **Expand (stop using it).** A review changes the code so nothing reads
   or writes the column or table, with no migration. sqlc generates code
   from the migrations, so to hide a column from the generated queries
   before it is dropped, put the drop in
   `internal/server/db/pending_drops.sql` (listed after `migrations` in
   `sqlc.yaml`; goose never runs it). Land it and deploy it.
2. **Contract (drop it).** Once that build is live in production, a later
   review adds the migration and moves the statement out of
   `pending_drops.sql`. Its header names the expand review:

   ```sql
   -- Drops repos.checks_gate_kept: nothing has read it since policy.star.
   -- contract: R5101 stopped reading it, deployed before this

   -- +goose Up
   ALTER TABLE repos DROP COLUMN checks_gate_kept;
   ```

   A rollback now goes back to the expand build at most, which never
   touches what was dropped. R5101 and R5102 were such a pair (from
   before the contract line, so 00046 does not carry it).

The `-- contract: R<n>` line goes above `-- +goose Up`; anything after the
review id is free text. Two checks hold the rule:

- **The lint** (`internal/storage/schemaver/migrations_test.go`, part of
  the unit tests) reads the Up section of every migration in the three
  sets (app tables, review data, ref store) and fails one that drops,
  renames or tightens without a contract line. Migrations from before the
  lint are grandfathered by version. The same file fails two migrations in
  a set sharing a version, the collision two stacks make when each adds
  the next number.
- **The compat check**, `mage db compat [<sha>]`, needs `mage db up`. It
  exports the build production runs (its commit is the build metadata of
  the `X-Gs-Server-Version` header at `https://gitstack.sh/api/v1/`; pass
  a sha to pick another), swaps this tree's migrations in for its own, and
  runs a set of that build's integration tests and its page handler tests.
  Its servers then run the old queries against the new schema. A failure
  means a rollback to production's build would break; the fix is an
  expand review deployed first. A test that fails is run once more, so a
  flaky one does not fail the check. CI runs it as the `migration-compat`
  check, which policy.star asks for on every stack that adds or changes a
  migration, so a contract migration cannot land before its expand review
  is live. It does not cover a migration written in Go (it refuses one),
  or a query that only paths outside its tests run.

The lint and the compat check catch different mistakes: the lint flags
the statement whatever the code does, and the compat check catches a
change the lint does not know about (a new `CHECK`, a dropped unique
index an `ON CONFLICT` needs) as long as a test runs the query it breaks.

One platform-specific lesson learned the hard way: if the forge hosts its
own source (as gitstack.sh does), a broken deploy also takes down your
ability to `gs push` the fix. Restore service first — redeploy the
last-good image from the platform dashboard — and only then land the fix.

## Health and monitoring

- `GET /api/v1/ready` — the deploy's readiness check (the health check
  path of gitstack.sh's Railway service): 503 until the ready gate is open and the repo
  caches' first fill is done (capped at four minutes), then the health
  check's answer. Railway moves traffic to a new deployment only once it
  passes, so the old one keeps serving through the boot and the fill.
- `GET /api/v1/health` — anonymous liveness probe; safe to
  expose (it deliberately reveals nothing about internal state beyond
  bare numbers for the scratch folder's disk: `disk_total_bytes`,
  `disk_free_bytes`, `disk_used_pct`, and `disk: ok|low`). Point an
  external uptime check or platform alert at `disk_free_bytes` so you hear
  about disk pressure BEFORE the disk fills; `disk: low` means the free-space guard has
  tripped and the server is refusing writes. Low disk does not fail the
  probe (reads still serve, and a restart cannot free space).
- `GET /api/v1/admin/status` — admin-only counters: active/queued git
  subprocesses, shed work, request durations, pending auth-state sizes,
  rate-limit rejections, plus the same disk gauges with
  `disk_min_free_bytes` / `disk_read_only`. Requires a site admin's
  session (see `GITSTACK_ADMIN_ACCOUNTS`).
- Logs go to stdout/stderr — use the platform's log collection.
- Optional: PostHog (`GITSTACK_POSTHOG_API_KEY`) for product events and
  error history; `gsadmin` is the read-only operator CLI over repo,
  server, and identity state plus that PostHog history.
