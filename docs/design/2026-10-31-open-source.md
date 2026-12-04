# Open source with a paid hosted option

Decided 2026-10-31. Depends on
[2026-10-17-cloud-storage.md](2026-10-17-cloud-storage.md) and
[2026-10-30-app-tables-to-postgres.md](2026-10-30-app-tables-to-postgres.md).

## Why

We sell to individual developers: they can be reached without a sales
team, and they expect source they can run themselves plus a hosted option.
What they buy is fewer bugs shipped, because agents review small diffs in a
stack. (Companies, who would buy token efficiency for agents reading through
the API, are not the ICP.)

The packaging is already done. The server is one image with the UI embedded
(`Dockerfile`), and `test/docker-smoke.sh` proves it boots, migrates and
serves as a non-root user. The work is in licensing, self-host setup,
sign-in, contributions and releases.

## Decisions

| Area | Decision |
|---|---|
| What hosted sells | Setup (our GitHub App, domain, TLS and webhooks already work) and ops (uptime, backups with point-in-time restore, upgrades). Same features as self-hosted |
| License | AGPL-3.0 for the server, Apache-2.0 for `gs` and every package it imports, a CLA from day one |
| Repo | One public repo; hosted-only code stays in, behind `GITSTACK_HOSTED` |
| History | A new public repo starting from one squashed commit; the current repo is archived privately |
| Storage | Postgres only, plus the folder `objstore` backend on a single node. Launch waits for the whole cloud-storage plan |
| GitHub setup | A setup wizard creates the GitHub App with the manifest flow |
| Sign-in | Passwords, passkeys and GitHub. Accounts link only while signed in |
| Pricing | Self-hosting is free. Hosted is paid for private repos after a trial; public repos are free on hosted |
| Contributions | Contributor lanes in the upstream repo. GitHub is only a mirror |
| CLA | Built into GitStack as a `policy.toml` key, checked at land |
| Telemetry | Opt-in in the setup wizard, showing the exact payload |
| Releases | One semver for server and `gs`, an image on GHCR, forced upgrades in both directions |
| Launch gate | Everything in this document, lanes and the CLA gate included |

Pricing and the license may change later; the rest is settled. Self-host
setup still has to be easy: a self-hoster who fails setup does not come back
as a customer.

## License and CLA

- **Server: AGPL-3.0.** Anyone who runs a modified server as a service
  publishes their changes.
- **`gs`: Apache-2.0**, and so is every package `gs` imports
  (`internal/gs`, `internal/protocol`, `internal/manifest` and the rest of
  its import graph), so the CLI is Apache throughout. The server may include
  Apache code under the AGPL.
- **CLA from day one**, so a commercial license or a license change later
  does not need every past contributor's permission. GitStack collects it
  (see [The CLA gate](#the-cla-gate)).

The license and CLA text need Joel's sign-off.

## The public repo

**One repo, everything in it**, with the hosted-only parts behind
`GITSTACK_HOSTED`.

**`GITSTACK_HOSTED=true` turns on, and its absence turns off:**

- the marketing site, blog, docs, changelog, `/install.sh`, `/og/*` and the
  newsletter endpoint (`/api/subscribe`), all mounted unconditionally today
  (`httpapi/routes.go:15,58-70`). Self-hosts land on sign-in or the
  dashboard;
- plan enforcement (`GITSTACK_PLAN_ENFORCE` becomes implied) and billing;
- the demo seed. `GITSTACK_SEED_DEMO` defaults to true today
  (`config/runtime.go:70`), so every self-host would seed the demo repo;
- PostHog, the hosted admin links and signup caps tuned for the public
  internet.

Stripe, PostHog and Resend stay key-gated as they are.

**Moves to a private repo before publishing:** `marketing/brain`,
`marketing/marketing-voice-unified.md`, and the production-specific runbooks
in `docs/operations`. These stay public because self-hosters need them:
`docs/operations/github-app.md` (manual app setup), `backup-and-recovery.md`
and `git-upgrade.md`, edited to drop Railway specifics.

**Before the first public commit:**

- Replace `LICENSE` (today a proprietary EULA) and add the Apache license to
  the `gs` tree. Done in the private repo: `LICENSE` is the AGPL,
  `LICENSE-APACHE` and `LICENSING.md` cover `gs`, and a test in `cmd/gs`
  keeps `gs` inside the Apache paths. Released `gs` still ships the EULA
  (`release/eula/LICENSE`); at launch, point `.goreleaser.yml`'s archive and
  nfpm license files at `LICENSE-APACHE`, set its three `license:` fields to
  `Apache-2.0`, delete `release/eula/`, and change section 1 of the Terms,
  which says `gs` is under the EULA.
- Rewrite the module path. Done 2026-11-15: `go.mod` says
  `github.com/alethi-dev/gitstack`, the public org.
- Run gitleaks or trufflehog over the tree, and **rotate every credential
  that ever appeared in the private history** (GitHub App keys, webhook
  secrets, Stripe, PostHog). The squash hides history from the public repo,
  not from everyone who has cloned the private one.
- `GITSTACK_DEV_AUTH=true` mints a session for any handle, and readers of the
  source will know it. The server refuses it unless `GITSTACK_PUBLIC_URL` is
  loopback.
- The git-surface audit issues (#254 to #261) are closed.

**Fresh history.** The public repo starts from one `Initial public release`
commit. The current repo keeps its 3,018 commits and its issues, archived
privately. Old SHAs in production review records stop resolving; nobody
depends on them.

## Self-hosting

### Storage

- **Postgres is required**
  ([app tables to Postgres](2026-10-30-app-tables-to-postgres.md) lists the
  self-hosting changes).
- **Repos use the folder `objstore` backend** (`file://`) on a single node
  and S3 on hosted. Both exist in `internal/storage/objstore/open.go`. The
  data-dir lock (`internal/server/instancelock`) keeps a folder-backed
  server to one node.
- **Redis stays optional** on a single node.
- **A single Postgres container is enough** for a self-host.

**Launch waits for the whole cloud-storage plan**, so self-hosters start on
the final layout and their first upgrades never migrate storage.

The compose file has two services:

```yaml
services:
  gitstack:
    image: ghcr.io/alethi-dev/gitstack:latest
    ports: ["127.0.0.1:8080:8080"]   # put Caddy or Tailscale in front
    volumes: ["gitstack-data:/data"]
    environment:
      GITSTACK_DATABASE_URL: postgres://gitstack:gitstack@postgres/gitstack
      GITSTACK_PUBLIC_URL: https://git.example.com
      GITSTACK_SECRET_KEY: ${GITSTACK_SECRET_KEY}   # openssl rand -base64 32
      GITSTACK_TRUSTED_PROXIES: 172.16.0.0/12
    depends_on: [postgres]
  postgres:
    image: postgres:17
    volumes: ["postgres-data:/var/lib/postgresql/data"]
    environment:
      POSTGRES_USER: gitstack
      POSTGRES_PASSWORD: gitstack
volumes:
  gitstack-data:
  postgres-data:
```

The values are illustrative; the real file ships with the release. The
server refuses to boot without `GITSTACK_SECRET_KEY` (`runtime.go:305`).

### Backups and restore

**Postgres, the `/data` volume and `GITSTACK_SECRET_KEY` are one backup
set.** The key seals the wizard-stored GitHub credentials and signs device
tokens, so a restore under a new key loses GitHub and signs every `gs` out.
The server checks at boot that stored credentials open with the current key,
and refuses to start with a named error if they do not.

The public self-host docs give the order (`pg_dump`, then a copy of
`/data`, whose `objects` folder holds the packs: the core uploads a file
before Postgres names it, so a copy taken after the dump holds everything
the dump names) and the restore: load the dump, put `/data` back, then
`gitstack-server storage bind --adopt <id>` in the container, since a dump
loaded into a new Postgres is a new database to the folder's marker and the
core refuses to start on it. `test/docker-smoke.sh` runs that restore.

Since 2026-11-15, compose runs the storage core with
`GITSTACK_OBJSTORE=file:///data/objects`, and its first start over an empty
database and an empty folder links the two (`repocache.BindNew`; a bucket
is still linked by hand). Deletes are off by default on a self-host: a folder has no
soft delete to catch a wrong delete, so the folder keeps every file, and a
Postgres backup of any age restores against it. The cost is disk: packs a
compaction replaced stay.

### First boot: the setup wizard

A server with no users shows the setup wizard, and nothing else, to anyone
holding the setup token.

1. **Setup token.** First boot prints a one-time token to the container log
   (or reads `GITSTACK_SETUP_TOKEN`). The wizard refuses without it. A
   scanned VPS cannot be claimed by whoever reaches it first.
2. **Admin account** (password or passkey, and a handle). Creating user 1
   is one transaction that fails if any user exists; the wizard routes return
   404 afterwards; the session is minted fresh.
3. **Who can sign up:** invited only (the default) or anyone. A closed server
   gets no lane contributors unless they already have accounts.
4. **Connect GitHub (optional).** "Create GitHub App" posts a
   [GitHub App manifest](https://docs.github.com/en/apps/sharing-github-apps/registering-a-github-app-from-a-manifest)
   built in code (permissions and events come from code, not from
   `github-app.md`), with webhook and callback URLs from
   `GITSTACK_PUBLIC_URL`. The callback requires the admin session and a
   `state` bound to it. After converting the code, the wizard shows the new
   app's owner and URL, and stores the credentials (sealed with the secret
   key) only when the admin confirms. The manifest app's OAuth client also
   serves GitHub sign-in, so the wizard covers both credential sets
   (`GITSTACK_GH_APP_*` and `GITSTACK_GH_CLIENT_*`).
   The step is disabled while `GITSTACK_PUBLIC_URL` is `localhost` or an IP
   address, because GitHub could not reach the webhook or callbacks.
5. **Usage ping opt-in** (see [Telemetry](#telemetry)).

The GitHub provider, OAuth client and webhook receiver are built from a
settings source in Postgres that env vars override (hosted stays on env
vars), and are rebuilt after the wizard without a restart. Today they are
read once from env at boot (`runtime.go:82-99`).

**Changing the domain** later: update the app's webhook URL (the API allows
it), edit its callback URLs on GitHub (the API does not), and re-register
passkeys through the recovery link (passkeys are bound to the domain).

### The public URL requirement

A self-host that mirrors to GitHub needs a public HTTPS URL, or a tunnel, for
live updates: GitHub sends pushes, check results and installation changes by
webhook. Without one, mirroring out still works and the reconcile loops catch
up slowly. The docs recommend Caddy (automatic TLS) or Tailscale Funnel.

## Sign-in

Today GitHub OAuth is the only sign-in. We add methods that need no outside
service, and keep GitHub.

| Method | Notes |
|---|---|
| Password | argon2id; per-account exponential backoff; one message for unknown user and wrong password |
| Passkey | WebAuthn; the server stores only public keys. RP ID and allowed origin come only from `GITSTACK_PUBLIC_URL`, never from the request's `Host` |
| GitHub | The existing OAuth sign-in, now optional |

Rules:

- **Identities live in their own table** (`(method, subject) -> user`). A
  user can have several. `github_id` stops being the user row's identity key
  (`identity/users/sqlitestore.go:18`).
- **Linking happens only while signed in**, from Settings, Sign-in methods.
  A provider sign-in never matches an existing account by email, which is how
  account takeovers happen when a provider vouches for an unverified email.
- **The last sign-in method cannot be removed.**
- **Signup picks a handle.** Today the handle comes from the GitHub login
  (`githuboauth/callback.go:54-63`). The signup gate, allowlist, caps and
  invites (`githuboauth/signup.go`) become method-agnostic, and so does the
  CLI handshake's pending store (`clihandshake` hangs off
  `githuboauth.PendingStore`). `gs login` keeps its browser handshake.
- **Admins are named by account.** `GITSTACK_ADMIN_ACCOUNTS` accepts
  `user:<ulid>` as well as `github:<id>` (`runtime.go:313` parses only the
  latter). The wizard's first account is the admin.
- **Connecting GitHub for repos stays separate from signing in with GitHub.**
  The user-to-server authorization that proves which installations a user may
  attach (`discoverUserInstallations`, `httpapi/github_app.go:209`), syncs
  org memberships and powers post-as-self stays a "Connect GitHub" step.
- **Commit identity is decoupled from GitHub.** Each user has a commit name
  and email, defaulting to `<handle>@users.noreply.<public host>`. Lands,
  rebases, agent commits and the contribution chart use it. Today a land is
  authored as the user only with a GitHub identity and post-as-self
  (`gitcallbacks/land.go:136-145`), and the chart matches by GitHub login
  (`activity/match.go`).
- **Client IPs come from `GITSTACK_TRUSTED_PROXIES`.** `X-Forwarded-For` is
  honored only from listed proxies. Today a client talking to the origin
  directly can set its own IP (`clientip/clientip.go:55`), so per-IP limits
  are advisory and per-account backoff is the real control.
- **Recovery** is `docker exec gitstack gitstack-server admin login-link
  <handle> [--admin]`. It prints to the invoking terminal, not the server
  log. The link is single-use, expires in 10 minutes, and signs in only on a
  POST from the page it opens (link scanners do nothing). The session must
  add a password or passkey before anything else, and the use is audit
  logged. `--admin` restores the admin flag after a restore or when the only
  admin leaves.

About 50 files read `GitHubID` or `GitHubLogin` today
(`grep -rl 'GitHubLogin\|GitHubID' internal cmd`).

Deferred: generic OIDC (Google, Okta, Keycloak), which is company SSO and
brings harder account-linking problems; email magic links, which make an
email provider required.

## Pricing

- **Self-hosting is free**, with no plan limits.
- **Hosted is paid for private repos.** The 14-day trial starts at the first
  private repo and needs no card. At the end, private repos go read-only:
  clone and fetch work, and `gs push` and land return a machine-readable
  error with the `/buy` link. Making a repo public, or paying, lifts it at
  once. Billing today only knows Stripe's `trialing` status
  (`billing/store.go:430`), so the trial clock is ours.
  It applies only while an admin has it switched on (Admin > Server,
  stored as `private_trial`, off by default), so it starts and stops
  without a deploy; switching it on starts each namespace's clock at its
  next private repo check.
- **Public repos are free on hosted.**
- **$12 a month per user** for now, for personal namespaces and
  organizations alike. The price will be revisited.

This replaces the 2026-10-15 model, under which a solo developer on Free
never paid. The Terms promise 30 days' notice for changes to published plan
limits; the notice or a Terms edit is Joel's call.

## Contributions: lanes

GitHub is only a mirror. Outside contributors propose changes on GitStack:
any signed-in user who can read a **public** repo may push stacks into their
own **lane** in it. A lane stack has an owner and its own ref namespace;
review, landing, `gs` and the agent API treat it as a stack once the server
resolves its refs. Gerrit (`refs/for/main`) and AGit-Flow (Gitea, Gitee)
use the same model. Private repos do not get lanes: flipping a repo to
private drops its open lanes, and the confirm says how many. Open lane
reviews with no counted LGTM show in writers' dashboard Queue.

### Refs

Lanes are keyed by the owner's ULID, never the handle, so a re-registered or
look-alike handle cannot inherit or race for a lane. Users see `@handle/branch`.

```
refs/heads/main                                base branch          every clone; mirrored
refs/heads/<branch>                            maintainers' stacks  every clone; mirrored
refs/lanes/<ulid>/<branch>                     contributor stacks   own lane only; never mirrored
refs/gitstack/lanes/<ulid>/<branch>/manifest   lane manifests
refs/gitstack/branches/<branch>/manifest       unchanged
```

Lane manifests get their own namespace so `@` never enters the branch
grammar (`review/refs/ref.go:64`, `internal/manifest/manifest.go:78`).

Review data (records, push log, recorded manifests) keys a lane stack as
`@<ulid>/<branch>`. No branch name can start with `@`, and pre-receive
refuses owner branches that do, so a lane and an owner branch with the same
name stay separate stacks. The manifest's `branch` field holds the plain
branch name.

### Stack ref resolution

The code assumes a stack's tip is `refs/heads/<branch>` and that the branch
name is the manifest key. Lanes need one resolver,
`StackRef(stack) -> refs/heads/<b> | refs/lanes/<ulid>/<b>` (and the matching
manifest ref), used everywhere that builds those refs today: about 60 server
files and 74 places in `internal/gs`. The main sites:

- **pre-receive** (`hooks/socket/preprocess.go:25-58`) admits a third
  namespace and checks it by pusher ULID (already passed to the hook,
  `hooksocket.go:154`): a lane push must be the pusher's own lane, or the
  pusher has `write`; `refs/heads/*` still needs `write`;
- **post-receive allocation** (`allocate.go:204,530,661`);
- **land and landing** (`land.go:406-467`, `landing.go`), including
  delete-after-land;
- abandon, restack, stack heal, uncovered-commit detection, repair,
  auto-revert, review-list signals;
- **`gs`**: push (`push.go:161,196`), checkout, sync, clone's fetch rule.

The mirror push only moves `refs/heads/*` (`mirrorgit/push.go:41`), but
abandon, restack and land on a lane publish stack moves under its lane key.
The mirror skips lane keys when it collects updates and refuses a move under
one, so a lane never becomes `refs/heads/@<ulid>/...` on GitHub.

### Permissions and transport

- **New tier `PermLanePush`:** signed in and able to read a public repo.
  `receive-pack` admits it (today `routes.go:385` and `git.go:32` require
  `PermWrite`); pre-receive enforces which refs it may touch.
- **`gs` learns the caller's role** from a `permission` field on
  `GET /api/v1/repos/{ns}/{name}`. A caller without `write` on a public repo
  is a lane contributor: `gs submit`, `gs push` and `gs review create` target
  their lane. A direct push to `refs/heads/*` without `write` is refused
  with a hint to use `gs submit`.

### Cloning and fetching

`gs clone` is a plain `git clone`, whose default fetch rule covers only
`refs/heads/*`; over protocol v2 the server lists only matching refs.

- **Anyone** gets `main` and the maintainers' stacks.
- **A contributor's** clone also fetches their own lane
  (`+refs/lanes/<me>/*`).
- **A maintainer** fetches a lane on demand: `gs checkout @alice/fix-parser`,
  or opening the review.
- **Agents** read lanes through the API with no clone.

### What a non-member can do on a public repo

| Action | Allowed | Today |
|---|---|---|
| Read reviews, stacks and code | Yes, signed out too | Already (`authz/policy.go:18-23`) |
| Push to their own lane | Yes | New |
| Comment, reply | Yes | Already (`reviews_submit.go:64`) |
| LGTM | Shown; does not count toward `policy.toml` | Counting already ignores non-writers (`policy.go:55-104`) |
| Resolve threads | Only on their own lane | New restriction |
| Land, approve their own lane, start CI | No | |

New moderation: the repo owner can **block a user** (drops their lanes,
hides their comments, refuses their pushes, comments and LGTMs on the repo;
never yourself or someone with `write`), and any maintainer can **hide a
comment**. Blocks and hidden comments are app data applied when comments are
served, not ops in the review log, so unblocking shows the comments again.
Deleting or blocking an account deletes its lane refs and manifests.

### Maintainer edits

A maintainer with `write` may push to a lane. The new patchset is recorded
as the maintainer's. Lane pushes always force-with-lease on the manifest; the lease comes
from what `gs` last fetched, since the server cannot know it. On the
contributor's side, `gs sync` fast-forwards when they have nothing beyond the
last pushed patchset; otherwise it names the maintainer's patchset and offers
an explicit take-remote. (Today `gs sync` refuses when local carries
unpushed commits, `syncop.go:640`.)

### Abuse and storage

Lane objects count against the contributor, never the repo owner, until
they land: the owner's sync quota, repo-size cap and plan read-only gate
leave unlanded lane objects out. `receive.fsckObjects` already runs. The
caps count open lane stacks (abandoned and landed lanes free their slot)
and are checked under the repo lock, so racing pushes cannot both pass. The orphan sweep reclaims the
objects of dropped lanes.

| Limit | Default | Setting |
|---|---|---|
| Unlanded lane storage, per contributor per repo | 50 MiB, measured in pre-receive as the disk usage reachable from their lane tips and not from `refs/heads/*` (`git rev-list --objects --disk-usage`) | `GITSTACK_LANE_MAX_BYTES` |
| One lane push | 10 MiB (`receive.maxInputSize`); members keep the plan's pack cap | `GITSTACK_LANE_MAX_PUSH_BYTES` |
| Open lane stacks, per contributor per repo | 10 | `GITSTACK_LANE_MAX_STACKS` |
| An account's first 7 days | 20 lane pushes and 20 comments a day | `GITSTACK_NEW_ACCOUNT_DAILY_PUSHES`, `GITSTACK_NEW_ACCOUNT_DAILY_COMMENTS` |

New accounts get rate limits instead of a waiting period, so someone can
sign up and send a fix in one sitting. The signup cap
(`GITSTACK_SIGNUP_HOURLY_CAP`, 60) still applies. The limits are
server-wide; per-repo overrides wait until someone asks. The new-account
caps apply only on repos the user cannot write. The per-contributor hold
that keeps racing lane pushes apart is in process memory, like the manifest
gate, and moves to the shared lease with the rest of the gates in the cloud
storage flip.

### CI

Lane code reaches GitHub only through a land, and only a maintainer starts a
land. That matters because a push to the mirror runs the pushed tree's own
workflow files, with every repository secret; no branch prefix can exclude
them. So:

- `gs review ci`, `gs checks run` and checks dispatch refuse lane reviews.
- When a writer lands a lane, the normal land-time CI runs on it. Automerge
  never starts a lane land.
- **A lane that changes `.github/**` needs an owner's LGTM** (the path joins
  the owner-controlled paths, like `.gitstack/policy.toml`).
- The self-host and maintainer docs recommend keeping deploy secrets in
  GitHub Environments limited to protected branches, and read-only default
  workflow permissions.

### GitHub pull requests

Contributors who find the project on GitHub will open PRs there, and today a
GitHub push to the base branch fast-forwards GitStack's
(`githubinbound/receiver.go:74-82`), so a merge on GitHub would bypass lanes,
the land policy and the CLA. So:

- The mirror carries a `CONTRIBUTING.md` and a PR template that point to
  lanes, and the GitHub App closes new PRs with a comment linking the lane
  instructions.
- Maintainers never merge on GitHub: the docs ship a ruleset (the #297
  snippet) that lets only the GitStack App push the base branch.
- Bug reports stay as GitHub issues on the mirror; `--fixes` keeps closing
  them there.

### The CLA gate

General purpose, so any open-source project on GitStack can use it:

- `policy.toml` gets `cla = "CLA.md"`. The named file joins the
  owner-controlled paths, so a lane cannot rewrite it with a writer's LGTM.
- The lane's review page asks the contributor to agree and shows everyone a
  banner until they do; `gs submit` prints that page's link.
- Agreeing stores the lane owner's account, the repo, the **base branch's**
  CLA blob hash and a timestamp. Land compares against the base branch's
  hash at land time, so editing the CLA asks contributors to agree again.
- **Every lane land needs the lane owner's agreement**, whoever pushed the
  last patchset and whoever authored the commits. Keying it on the pusher
  let server rebases and maintainer amends switch it off, and keying it on
  commit authors let a contributor skip it by writing a maintainer's email
  into the author header.
- Each lane commit must also be authored with one of the lane owner's
  emails or a writer's verified email. Any other author, including an empty
  email, is refused, and the refusal lists the accepted emails
  (`gs amend --reset-author` fixes it). A maintainer who rewrote a
  contribution and doesn't want to wait on the CLA lands it from their own
  branch.
- Agreement is keyed on the lane owner's account, never on the commit
  author header, which the contributor controls. `gs cla agree` agrees from
  the CLI.

Landed lane commits keep the contributor as author (their commit identity,
see [Sign-in](#sign-in)) and GitStack as committer. A squash land of a lane
is authored as the lane owner, with `Co-authored-by:` trailers for the
other authors in the range.

## Telemetry

A self-hosted server sends Alethi nothing unless its admin opts in: PostHog
needs our key, OTLP is off by default, and the update check asks GitHub
releases.

The opt-in is the usage ping, off by default, on Admin, Server or as
`GITSTACK_USAGE_PING` (`GITSTACK_TELEMETRY_*` already means OTLP): a daily
ping, at a random time of day, over TLS to
`https://usage.alethi.dev/v1/ping/gitstack` (`GITSTACK_USAGE_PING_URL`
points it elsewhere), with a random instance UUID created at first boot, the
version, the user count and the repo count, and five optional groups of
fields. Never the public URL, host names, bucket names, emails, or user or
repo names or ids. The page renders the payload with the same function that
sends it (`internal/server/usageping`). A cluster job sends it: one server
claims each day's ping in Postgres, and a failed ping waits for the next day.

The field names and their rules are the collector's, listed once in
gitstack-internal's `docs/design/2026-11-21-usage-ping-service.md` ("GitStack's
fields"); `usageping`'s tests build that doc's example ping byte for byte
(`testdata/collector-example.json`). The collector takes a new field before
any server sends it, so it deploys first. Every field past users and repos
is optional, and a group the server cannot read is left out with a warning.
Each group is read once a day by the pass that sends, from the database:

| Group | Fields | Where it comes from | Cost |
|---|---|---|---|
| gs clients | `client_versions` | `devices.last_client_version` (the API writes it only when a device's `X-GS-Client-Version` changes) of the devices whose `last_seen_at` (written at most once a minute a device) is in the last 7 days, grouped by version. A version that is not a gs release's counts as `other`, and past 32 keys the least used go there too. | one grouped scan of `devices`; nothing new on the request path |
| Errors, last 24 hours | `http_5xx_24h`, `panics_24h`, `email_failures_24h`, `mirror_push_failures_24h`, `job_errors_24h` | `internal/server/errcount`: the request log counts each 5xx answer; the HTTP recoverer, the job runner and the goroutines that recover panics count each one; the email client counts each failed send (one per `Send`, however many attempts it made, so an outbox retry counts again); the GitHub mirror counts each failed push; `log.OnError` counts each Error line logged in a background job's context under the job's name (a panicked pass logs one). Each server counts in memory and adds its counts to `error_counts` (hour, kind, job) every minute and at shutdown; the ping sums the current hour and the 24 before it. server_health and the OTLP metrics count none of these on a self-host (both are off without Alethi's keys), so this table is new. | a lock and a map increment per error; one upsert per hour, kind and job a minute, only when something was counted; one indexed delete an hour past a week |
| Environment | `os_arch`, `postgres_major`, `storage`, `servers` | `runtime.GOOS/GOARCH`; `server_version_num`; the scheme of `GITSTACK_OBJSTORE` (`file` is `disk`, `s3` is `s3`; never the bucket or path); the sessions of the database whose `application_name` is `gitstack-server-listener`. Each serving server holds exactly one, its live-update listener, so it counts the servers on the database now; one reconnecting at that moment is missed. | three tiny queries |
| Activity, last 7 days | `active_users_7d`, `pushes_7d`, `reviews_created_7d`, `reviews_landed_7d` | active users as the admin overview counts them: users with a device seen in the 7 days (a web-only sign-in leaves no device, so it does not count); the contribution chart's `user_activity_days.pushes`, from the UTC day 7 days ago on (each row's day is in its user's time zone, so the edge is off by up to a day); reviews whose `created`, and landed reviews whose `landed_at`, fall in the 7 days (`reviewdb.ReviewActivity`). | a scan each of `user_activity_days` and `reviews` |
| Upgrade state | `schema_version`, `days_since_first_boot` | the newest applied version in `app_goose_version`, `reviewdb_goose_version` and `refstore_goose_version`, as `app.review.refs`; whole days since the oldest row of `app_goose_version`, which goose writes when the server first migrates the database on its first boot. A database restored from a backup keeps its first boot; the instance id is newer on servers from before the ping existed, so it is not used. | four tiny queries |

## Releases and upgrades

- **One version for both.** The `release` workflow tags `vX.Y.Z`, publishes
  `gs` as today, and builds, signs and publishes a multi-arch (amd64, arm64)
  `ghcr.io/alethi-dev/gitstack:X.Y.Z` and `:latest`. Today the workflow
  builds `gs` only and Railway builds the server image.
- **Order:** tag, publish the image, deploy hosted from the tag, publish
  `gs`. Hosted deploys `main` between releases and reports the last tag plus
  build metadata (`0.12.0+2026.10.31.a1b2c3d`). Today the server is stamped
  `YYYY.MM.DD-sha7`, which `protocol.Compare` treats as equal to every
  version (`protocol/protocol.go:26-29`); it learns build metadata, and only
  an unstamped build counts as dev.
- **Compatibility:** `gs` X.Y works with servers X.Y and the minor before it.
- **Migrations run on boot and only go forward.** A server several releases
  behind applies them all in order. **A server refuses to start on a database
  whose schema is newer than it knows**, naming the version and "restore the
  backup taken before upgrading". The docs say to back up before
  `docker compose pull`.
- **One `gs`, several servers.** `gs clone` and `gs login` pin the repo to
  the profile whose server matches the remote, and `gs` refuses with a named
  error when no profile matches. Today nothing checks the remote against the
  profile (`gs/config/profile.go`), so a self-host clone can silently talk to
  gitstack.sh.
- The "sole user, no old-client hedges" rule ends when the repo is public.

### Forced upgrades

- **Server requires a newer `gs`.** Each server release builds in a minimum
  `gs` version; `GITSTACK_MIN_CLIENT_VERSION` can raise it but not lower it.
  An older client gets the existing 426 (`version_middleware.go:46`), with
  the code renamed from `client_outdated` to `client_upgrade_required`, the
  minimum version, and "run `gs update`".
- **`gs` requires a newer server.** Each `gs` release builds in a minimum
  server version, at most the previous release, never its own, so a `gs`
  release never refuses hosted. An older server is refused before any work
  starts, with code `server_upgrade_required` and the minimum version.
- **Release assets carry `min_server` and `min_client`.** The server's update
  nudge (`X-GS-Latest-Client-Version`) advertises the newest `gs` this
  server supports, not the newest release.
- **Server payloads carry a bare version, nothing else.** `gs update`
  installs only from the release repo compiled into it and verifies the
  checksum file against a public key compiled into it. Neither the `gitstack`
  skill nor agents run an update unprompted.

Deferred: `gs update --match-server` (installing an older `gs` for an old
server) and an admin banner for releases that need a newer server. The first
needs a real self-updater with a downgrade floor and must rewrite the
installed skill to match; the error message covers both cases until then.

## Order of work

Lanes (6) and the CLA gate (7) depend on nothing else here, so they can be
built alongside the storage work.

| # | Work | Size |
|---|---|---|
| 1 | Cloud storage, all steps: app tables to Postgres (nothing built yet), the flip, no volume | Its own documents |
| 2 | Folder `objstore` as the single-node backend; compose file; `docker-smoke.sh` on compose; schema-newer refusal; secret-key boot check | Small after 1 |
| 3 | `GITSTACK_HOSTED`: marketing and SEO routes, newsletter, demo seed default, plan enforcement, PostHog, admin links | About 10 route groups and settings |
| 4 | Setup wizard: setup token, admin account, signup mode, GitHub App manifest flow with `state` and owner confirm, DB-backed settings rebuilt without restart, usage ping opt-in | Medium |
| 5 | Sign-in: identities table, passwords, passkeys, linking, handle picker, method-agnostic signup gate and CLI pending store, `user:` admins, commit identity, trusted proxies, recovery link | About 50 files read the GitHub identity fields |
| 6 | Lanes: `StackRef` resolver, pre-receive namespace, `PermLanePush`, `permission` field, `gs` routing and fetch rules, maintainer edits and sync, caps, block and hide, CI refusal, `.github/**` owner path, PR auto-close | About 60 server files and 74 `gs` sites build stack refs |
| 7 | CLA gate | One table, one policy key, one land check, one banner |
| 8 | Releases: semver stamping, `protocol.Compare` build metadata, multi-arch signed GHCR image, release order, `min_server`/`min_client` assets, signed `gs update`, profile pinning, 426 rename | Medium |
| 9 | Repo prep: license files, module path, private material out, gitleaks and credential rotation, dev-auth loopback guard, public self-host and backup docs, ruleset snippet and CONTRIBUTING | Small; legal text is Joel's |
| 10 | Pricing: trial clock, private read-only at trial end, Terms notice | Small code; copy is Joel's |
