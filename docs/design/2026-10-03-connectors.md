# Connectors: GitStack stands alone, other services plug in

## Status

Accepted 2026-10-04. Phase 0 landed 2026-10-04. Phase 2 (neutral checks
and Buildkite) was built ahead of Phase 1 on 2026-11-22 (R3071-R3087);
see [As built](#as-built-2026-11-22). Phase 1 is next.

Revised 2026-11-22 (Joel): the first CI service after GitHub Actions is
Buildkite, as a named connector, ahead of the generic checks API and tip
webhook. Other CI services are added the same way, as code behind one CI
interface, never through user-written request templates or config. See
[CI connectors](#ci-connectors-buildkite-first).

Revised again 2026-11-22 (Joel): any repo must be able to drop GitHub
Actions entirely. Phase 2b adds builds for every trigger, a `webhook`
connector for any builder, CI tokens that can write, auto-revert on any
builder, and per-step checks. See
[CI without GitHub Actions](#ci-without-github-actions).

Revised 2026-10-03 after checking every claim against main (`6a1fc9f2`).
The first draft predated mirror truth and GitHub-managed branches, kept
repo integrations in a reviewed `.gitstack/repo.toml`, let repo access
follow GitHub permissions, and gave every service area its own interface.
This version keeps integrations in the database, keeps only landing rules
in git, drops GitHub-permission access, simplifies membership, and builds
an interface only where two implementations ship.

Mocks: Repo onboarding
(design canvas, 11 screens; screen numbers below refer to it). The
repo blocks builder mock is
superseded (see Not doing).

Related: handle decoupling (prerequisite, see Phase 0), the scale-out doc
[2026-09-30-scale-out.md](2026-09-30-scale-out.md) (connectors run on the app
side and call the git side through the operations API).

## The user's model

GitStack hosts your code and runs your reviews. That is the whole product,
and it works with nothing else connected. Everything below is optional, and
each one is a separate choice:

| I want... | I connect... | Without it |
|---|---|---|
| to sign in | Google or GitHub | n/a, pick one |
| my company's people to show up in my org | a directory (a GitHub org) | owners add or invite people |
| CI to gate landing | a CI service | reviews land on approvals alone |
| a copy of my code elsewhere | a mirror | the code lives only in GitStack |
| `--fixes` to link and close tickets | an issue tracker | no ticket links |
| pull requests from outside my team | a GitHub mirror with contributions on | only GitStack members contribute |
| messages when things happen | a webhook | in-app only |

A new repo shows the repo-level ones as a setup checklist (screen 3): CI
checks, Mirror, Issues, and Outside contributions, each with a status and a
Connect button. Connect takes effect at once for a repo owner or org admin;
anyone else is told which people can. Sign-in belongs to the account; the
directory and webhooks are org settings. Importing from GitHub fills most
rows at once (screen 7), but each row stays its own switch.

The user sees "CI checks", "Mirror", "Issues", and the names of the
services they use, under Settings, Integrations (screen 10).

## Terms

- **Core**: what GitStack always does itself. Never delegated.
- **Connector**: our code for one outside service (GitHub, Google,
  Buildkite, a plain git remote).
- **Connection**: a namespace's credentials for one service (an app
  installation, an API token, an OAuth grant). Belongs to the org or
  personal namespace, not to the person who added it.
- **Integration**: a repo's use of a connection for one job (mirror, CI,
  issues, contributions), with its settings. A database row with a stable
  id. A repo can have several CI and mirror integrations, or none.
- **External account**: a person's own account on a service, linked to
  their GitStack user. Used only for sign-in, attribution, and acting as
  them.

## Core: never delegated

- Git hosting: clone, push, refs, history, code browse and search.
- Reviews, stacks, comments, approvals, landing, reverts.
- Accounts, handles, orgs, members, repo grants (database), landing policy
  (`.gitstack/policy.toml`).
- Email (Resend; invites only today).
- The land gate. It evaluates neutral records (check results) against
  policy in git, and never asks a service directly.
- Repair jobs. Push-state repair already runs on every push to any repo
  (`transport.PreparePush`, the pre-receive hook). Only the background pass
  lives in the GitHub reconcile poller (`reconcile_poll.go`) and skips
  unlinked repos, so an unlinked repo nobody pushes to is never repaired.
  The background pass moves to its own loop.
- Integration tokens. Today every credential that reaches GitStack is a
  person's device token. CI fetch tokens and check-post tokens are a new
  kind: they belong to an integration, not a person. Core owns them like
  device tokens: git transport and API auth, scoped to the integration's
  repo, rate-limited, revocable, shown with last use, and named in the
  audit log. Outbound secrets (a deploy key GitStack uses to push to a
  remote) are not tokens; they are sealed on the integration.
- Plans and quotas. Usage meters name the job, not the service:
  `sync_usage` counts per connection instead of counting every GitHub
  webhook as `mirror`. Writing back to GitHub is on every plan, with no
  plan gate.

## What lives where

**Git holds what decides whether a change lands.** `.gitstack/policy.toml`
(approvals, required checks, `[mirror] github_managed`, prune rules) stays
on the base branch and changes by review with an owner's LGTM. Landing rules
belong with the code, and a review is where changing them adds safety.

**The database holds access.** Who can read, write, or own a repo is a repo
grant row keyed by user id, not a file in git (Phase 0 moves
`.gitstack/owners.toml` out). Access in branch history has failure modes a
database row doesn't: moving the branch (a restore, a revert, a pull from
GitHub) changes who has access, revoking someone takes a review, grants
written as handles follow whoever holds the handle, grants are invisible to
org membership and seat counting, every ref move has to refresh a copy for
request paths, and a public repo publishes its access list. Repo owners and
org owners and admins change grants directly; each change takes effect at
once and is audited.

**The database also holds connections and integrations.** Which mirror a repo
pushes to, which CI reports to it, and which tracker it uses are settings
that owners change directly, the way GitHub and GitLab handle them:

- Only repo owners and org owners and admins add, change, or remove an
  integration. Each change takes effect at once, is audited with its actor,
  and emails the repo's owners.
- Each integration says what it grants before it is added ("anyone who can
  push a review here can run GitHub Actions on github.com/acme-inc/api,
  with its secrets").
- A mirror pointed at a remote that already has history needs a typed
  confirm, since it pushes over that remote's branches.
- Keeping these out of git avoids three problems a reviewed file would
  have: an empty repo has no base branch to hold it, an import would have
  to commit a GitStack file into the customer's GitHub history, and the
  Connect button would open a review instead of connecting.

**Changes to landing rules never arrive unreviewed.** A pull from GitHub
used to fast-forward the default branch over changes to owner-controlled
`.gitstack` files, so a change made on GitHub took effect without a
GitStack owner's LGTM. The default branch never moves to a GitHub tip whose
owner-controlled files differ from its own: every pull reports it
`held-owner-files`, and a repo owner takes it with
`gs repo pull-github --accept-owner-files` (audited). Landed in R1363; once
access leaves git, the held files are `policy.toml` and `checks.toml`.

## Organizations and membership

Orgs are core. An org is a GitStack namespace with members, roles, repos,
connections, and a plan. It exists without any outside service. What
touches outside services are the connections it owns and the directory that
suggests or adds its people.

### What changes

| Today | After |
|---|---|
| An org is created from a GitHub org whose installation the creator holds (`CreateOrg`, or implicitly by importing a repo through `EnsureOrg`), and its handle is that org's lowercased login | Anyone signed in creates an org by picking a free name and becomes its owner. Linking a GitHub org is adding a GitHub connection, any time later, and the names never need to match |
| Members join through the installation sync (`SyncOrgMemberships`), by creating or importing into the org, by an owner or admin adding an existing user by handle (`POST /{org}/-/settings/members`), or through the site-admin API (`/api/v1/admin/orgs/{org}/members`, which skips the seat check) | Adding by handle stays. New: owners and admins invite people who aren't on GitStack yet by email, with a role. The site-admin path checks seats like every other |
| Invites admit a brand-new user to GitStack, not to an org, and still require GitHub sign-in | An org invite carries `(org, role)` and goes to one email. Following the emailed link proves the inbox; the person signs in by any method and joins. It is single-use, expires, and holds a seat while pending |
| The member who created or imported an org repo is its `OwnerULID`, which grants admin unconditionally (`authz/policy.go`); until R1362 it survived their leaving the org | Org repos have no personal owner. Repo owners on an org repo are the org's owners and admins plus people granted owner on it |
| Members can't leave; only owners and admins remove | Members can leave; the last owner can't |

### Rules

1. **GitStack is the system of record.** `org_members` decides who is in an
   org. A directory only adds people (and later, with SCIM, removes them).
2. **Access is checked on every request.** Memberships load per request
   (`withOrgMemberships` in `auth_middleware.go`, on bearer, git basic, and
   cookie auth), so a removal takes effect at once, `gs` device tokens
   included. This holds for membership today; the creator-ownership rule
   above is the gap.
3. **One guarded path.** Every change goes through the `namespace` package:
   an org always keeps an owner, only owners manage owners, only owners and
   admins manage members. The admin user-delete path
   (`admin_mutate_users.go`) removes memberships unguarded today; it must
   refuse until ownership moves, or delete the org when the person is its
   only member.
4. **Every change is audited** with its actor: a person, or a directory.
5. **Every way in counts seats.** Adds, accepted invites, pending invites,
   directory adds, and the site-admin API all check the plan's member cap.

### Roles and access

| Role | Can |
|---|---|
| Owner | Everything an admin can, plus manage owners, billing, connections, and deleting the org |
| Admin | Owner of every org repo (admin access, and counts as a repo owner for owner-LGTM and `owners_bypass`); manage members and admins; manage integrations |
| Member | The org's **default access** on every org repo |
| Outside collaborator | Not a member. Per-repo grants only |

Today an org admin has admin access on org repos but does not count as a
repo owner in review policy (`policy.go` counts only `OwnerULID` and
granted owners). Making org owners and admins repo owners replaces the
creator's personal ownership; a creator who should keep it gets an owner
grant or the admin role.

**Default access** is a new org setting: `write` (today's behavior and the
default) or `read`. With `read`, repo grants give write repo by repo.
That covers read-only members and contractors limited to one repo without
adding teams.

"Can Sam push to acme/api?" has one answer path: Sam's org role, else the
org's default access, else Sam's grant on that repo. Site
admins act as owners everywhere, as today.

### Membership and the directory

Each `org_members` row has a role and a **source**: `manual` (added by hand,
an accepted invite, or created the org) or `directory`. A directory has one
mode per org:

- **Off** (default without a GitHub connection).
- **Suggest** (default with one): people in the outside org show on the
  Members page with an Add button. Nothing joins on its own, so a directory
  never spends a seat without an owner's click.
- **Sync**: matched people join with source `directory`, subject to the
  member cap. This is today's `SyncOrgMemberships`, made opt-in. It only
  adds.

Removing someone deletes their row. If their source was `directory`, the
removal is recorded (`org_member_removals`, as today) so sync doesn't add
them back; adding them by hand clears it. A directory never grants admin or
owner; a role hint ("admin on GitHub") is shown, not applied.

When someone leaves the outside org, sync does not remove them: the row
shows "no longer in github.com/acme-inc" and owners get an email. Removal
driven by the outside system waits for SCIM (see Later).

**Per-person access page.** Read-only: role, source, every repo grant, and
site-admin status. It answers "why does Sam have access?" and is what an
owner checks after removing someone, since repo grants on org repos survive
removal (they name a person, not a membership). The removal dialog offers
to remove them too.

### Lifecycle edges

- **Leaving** and **deleting an account**: see What changes and Rule 3.
- **Existing orgs.** They keep their handles. Their installation becomes a
  GitHub connection; their membership sync becomes the GitHub directory in
  sync mode. Every existing member gets source `manual`: the row exists,
  and guessing which came from GitHub would let a later mode change remove
  the wrong people.
- **Verified badge.** An org with a GitHub connection shows "Verified:
  github.com/acme-inc", set only by the connection's install callback.
- **Org creation abuse.** Free creation takes names from the shared handle
  space: orgs per user are capped per plan and creation is rate-limited, as
  signups are (#201).
- **Seats.** Unchanged: a seat is an org member (`CountByOrg`), which is
  what Stripe bills. Repo grants to non-members count toward the
  separate collaborator cap, as today; both caps share `MaxMembers`.

## Who can connect

- Only namespace owners and admins add or remove a connection. Adding goes
  through the service's own install or OAuth flow, with state bound to the
  namespace and the person. The callback confirms with the service that the
  person holds what they connected: for GitHub, the installation must be in
  their own `/user/installations` (as `handleGitHubAppInstallCallback` does
  since R1334-R1340).
- One outside account belongs to one namespace: `connections` is unique on
  `(provider, external_key)`, where the key is the GitHub installation id.
- Repo owners and org owners and admins use the namespace's connections by
  adding integrations (see What lives where).

## Service areas

Each area lists what the user sees, which way data flows, the contract core
depends on, the neutral data core reads, and who implements it. A Go
interface exists only where two implementations ship: sign-in, CI checks,
and mirror. The others stay GitHub code behind neutral tables until a second
implementation is built, and the interface is extracted then.

### 1. Sign-in (account level, interface)

- **User sees:** "Continue with GitHub / Google" (screen 1); Settings,
  Account lists sign-in methods (screen 8).
- **Contract:** prove a person controls an identity at a provider. Returns
  provider, subject id, email, whether the provider verified it, display
  name, avatar.
- **Neutral data:** `external_accounts` rows with `sign_in` set (see
  Attribution).
- **Implementations:** GitHub OAuth (exists), Google OIDC.
- **Rules:** a new method is added only while signed in, never by matching
  email. The last method can't be removed. The handle is chosen at signup
  and never derived from a provider again, so a GitHub rename no longer
  renames the namespace.
- **Also moves with it:**
  - `gs login` is hard-wired to `/auth/github/start` (`cli_handshake.go`),
    which returns 503 without GitHub OAuth configured. The browser handshake
    lands on the provider picker instead.
  - The signup allowlist (`GITSTACK_AUTH_ALLOWLIST`) holds GitHub logins.
    It becomes emails or `provider:subject` entries.
  - User avatars come only from `github_avatar_url`. They come from the
    sign-in provider or an upload, served from our own origin. CSP
    `img-src` keeps `avatars.githubusercontent.com` for mirrored PR, issue,
    and comment authors.

### 2. Directory (org level, GitHub only)

- **User sees:** org settings, Members: "Suggest members from
  github.com/acme-inc", with the mode (off, suggest, sync).
- **Direction:** in only.
- **Contract (GitHub code, no interface yet):** is this external account an
  active member of the outside org, with an optional role hint; and list the
  outside org's members for suggestions.
- **Membership means the outside org's members only,** never "can see
  something it owns". The GitHub directory asks GitHub for active org
  membership with the person's own token (`ConfirmOrgMembership`, landed in
  R1339-R1340), which needs the app's Members read permission. An
  installation that hasn't approved it yet gets no automatic joins; owners
  add people by hand.

### 3. CI checks (repo level, interface)

- **User sees:** "Connect CI" (screen 4), an "Any CI" option (screen 5),
  and check results on the land bar (screen 11).
- **Direction:** both. Out: "this commit needs testing". In: "this check on
  this commit is pending / passed / failed".
- **Contract:**
  - Out: GitHub Actions runs on what the mirror pushes. The generic
    integration gets a signed webhook per new review tip and per land, with
    repo, review, SHA, and stack. `RequestRun(repo, sha)` covers on-demand
    runs (today's `gs review ci`).
  - Fetch: a read-only integration token that can fetch any review commit
    by SHA (a plain clone skips review refs).
  - In: check records `(repo, sha, integration, name, state, url,
    external_id)`. `integration` comes from the token or signature that
    authenticated the report, never from the payload.
- **Neutral data:** `checks`, replacing `gh_checks`, unique on
  `(repo, sha, integration, name)`. Today `gh_checks` is keyed by name, so a
  GitHub check run and a commit status with the same name overwrite each
  other.
- **Policy stays in git:** required names in `.gitstack/policy.toml`
  `[checks]` (as today). An unqualified name passes only when at least one
  integration reports it passing and none reports it failing, which keeps
  every existing policy file valid. A name may be pinned to a connector
  kind, `required = ["test", "buildkite:deploy-check"]`, so a token from
  another integration can't satisfy it. Kinds are stable; integration names
  are not, so policy never names an integration.
- **Default:** today checks are on by default only for repos with a GitHub
  link and mirroring enabled (`checkpolicy.go`); an explicit `enabled` key
  always wins. The default becomes "the repo has any CI integration".
- **Implementations:** GitHub Actions through a GitHub mirror (exists; any
  runner provider such as Blacksmith works unchanged), then Buildkite (see
  [CI connectors](#ci-connectors-buildkite-first)). The generic integration
  (webhook out plus checks API in) moved to Later on 2026-11-22 and back
  the same day as the `webhook` kind (see
  [CI without GitHub Actions](#ci-without-github-actions)).
- **Needs a mirror:** GitHub Actions runs only on what the mirror pushes.
  The mirror pushes every branch that moves, including stack branches and
  `gitstack/ci/*`, so removing the mirror marks the CI integration broken.
- **Gain:** a connector that GitStack calls directly can be asked to build
  any tip, so the mid-stack `checks_missing` refusal and `gitstack/ci/R<n>`
  branches remain only for GitHub Actions.

### CI connectors: Buildkite first

Added 2026-11-22. Repos that don't want GitHub Actions need a CI service
GitStack talks to directly. Buildkite comes first. Every CI service after it
is added the same way: as code in GitStack that implements one CI
interface, reviewed and shipped like any other change. Users never write
request templates, URLs or payload mappings.

**Why code and not config.** A config-driven "call any URL with this
template" was considered and dropped:

- **Secrets leave by review.** If the request template lived in the repo,
  a review could change it to send the CI token to its own server. If it
  lived in the database, an owner could still point a token at any host.
  A connector only ever sends its credentials to its own service's fixed
  host (`api.buildkite.com`).
- **Forged results.** A generic result endpoint has to trust whatever
  posts with a token. A connector checks its service's own signature and
  reads the result the service's way.
- **Server-side request forgery.** A user-supplied URL can aim the server at
  internal addresses. Fixed hosts remove that.
- **Mapping drift.** Each service names states and events differently.
  Mapping them once in tested code beats every user getting a template
  slightly wrong.

**The interface.** One Go interface in the `connect` package, with GitHub
Actions and Buildkite as its first two implementations (rule 3: an
interface needs two). Roughly:

```go
type CI interface {
    Kind() string // "github", "buildkite": stable, used in policy names
    // Setup is the fields the connect form asks for and how to check them.
    Setup() []Field
    Validate(ctx context.Context, settings Settings, secrets Secrets) error
    // Request asks the service to build one commit. It must be safe to
    // call twice for the same tip: it finds an existing run first.
    Request(ctx context.Context, in Integration, tip Tip) (Run, error)
    // Webhook verifies one inbound delivery and turns it into check
    // updates. It never trusts an integration named in the payload.
    Webhook(ctx context.Context, in Integration, r *http.Request) ([]CheckUpdate, error)
    // Poll reads a run's current state, for deliveries that never came.
    Poll(ctx context.Context, in Integration, run Run) ([]CheckUpdate, error)
}
```

Core calls only this. Adding CircleCI later means one new implementation,
its tests and its setup screen, with no change to the land gate, the
`checks` table or policy.

**Buildkite, end to end:**

- **Connect.** A repo owner picks Buildkite, then enters the Buildkite
  organization and pipeline slugs and an API token with `read_builds` and
  `write_builds`. GitStack checks the token against the pipeline before it
  saves anything. The token is sealed in `integrations.secrets_sealed`.
  GitStack then shows a webhook URL
  (`/hooks/buildkite/{integration}`) and a signing secret for the owner to
  add as a webhook notification in Buildkite, for `build.*` events.
- **Request.** When a land needs checks for a tip, and on
  `gs review ci`, GitStack calls Buildkite's create-build API with the
  commit SHA, a branch name, the review's title and author, and
  `GITSTACK_REPO`, `GITSTACK_REVIEW` and `GITSTACK_STACK` as build
  environment variables. No secret goes in the build environment. Before it
  creates a build, it looks for one it already made for that commit and
  integration, so a retry after a timeout doesn't start a second build.
- **Fetch.** The Buildkite agent runs on the customer's machines and clones
  from GitStack using a read-only integration token for that one repo
  (`integration_tokens`), which can fetch any review commit by SHA. The
  owner stores that token on their agents as a git credential. GitStack
  never sees or holds the agents' own secrets.
- **Results.** Buildkite's webhook is verified with its HMAC signature
  (`X-Buildkite-Signature`, over a timestamp and the body, with the
  timestamp checked for freshness). The integration comes from the URL and
  the secret that verified, never from the payload. A build becomes one
  check named after the pipeline: `scheduled` and `running` are pending,
  `passed` passes, and `failed`, `canceled` and `not_run` fail. Per-step
  checks are later. The existing reconcile loop also polls open runs, so a
  lost delivery doesn't leave a check pending forever.
- **Policy.** Required names in `.gitstack/policy.toml` work as they do
  today. `buildkite:<pipeline>` pins a name to Buildkite, so no other
  integration can satisfy it.
- **Untrusted code.** Buildkite runs on the customer's agents, so GitStack
  never starts a build for an outside contribution on its own. Those wait
  for a member to run `gs review ci` or to land, which is when CI runs
  today anyway.
- **Self-hosting.** The connector works the same on a self-hosted server.
  It needs outbound HTTPS to `api.buildkite.com`, and Buildkite needs to
  reach the server's webhook URL.

#### As built (2026-11-22)

Phase 2 was built before Phase 1, so a few pieces stand in for what
Phase 1 brings:

- **No connections yet.** An integration holds its own credentials:
  `integrations.secrets_sealed` (package `sealed`, bound to the
  integration's id) carries the Buildkite API token and the webhook
  signing secret, and `connection_id` stays `''` until connections exist.
  Integrations point at repos by `repo_id`. `repos.ci_integrations`
  counts a repo's CI integrations, kept in the same transaction as each
  add and remove, so the registry record says whether checks default on
  (`checkpolicy.HasCI`).
- **GitHub is not a row.** GitHub's checks are the repo's `'github'`
  integration in `checks`, standing in for the mirror's CI integration
  until Phase 3 makes mirror integrations rows. `gh_checks` stays as the
  GitHub connector's own table: every write to it projects the winning
  run into `checks` (one statement), and only the GitHub connector and
  the auto-revert watcher (which re-runs GitHub Actions jobs) read it.
  Core reads `checks` only, and a depguard rule keeps `githubinbound`
  out of `checks`, `checkpolicy` and `aggregate`.
- **GitHub Actions behind `connect.CI`.** Its `Request` is the dispatch
  of the policy's `[checks] dispatch` workflow, with the same 10-minute
  dedupe. Its results still arrive on the App's one webhook and the
  GitHub reconcile poll, so its `Webhook` and `Poll` are unsupported; the
  mirror-coupled remedies (mirror_pending, `gitstack/ci/R<n>`, cancel)
  stay GitHub code in `httpapi`.
- **The interface** adds `Label` and `CheckNames` (the checks an
  integration reports, so a land asks only the integrations whose checks
  are missing), and `Validate` returns the normalized settings and the
  remote id.
- **The poll** is its own cluster job (`GITSTACK_CI_POLL_INTERVAL`,
  default 2m), not the GitHub reconcile poller, which skips repos with no
  GitHub link.
- **Run checks.** The review page's Run checks (and `POST
  .../checks/run`) asks the CI integrations to build any review's tip;
  without it a person in the browser could not start a build, since Land
  stays disabled while a required check is missing.
- **Fetch token** is git fetch only (`gsi_` prefix): the upload-pack
  advertisement and exchange of its one repo. API auth with integration
  tokens is not built.
- **A broken integration** (Buildkite answered 401 or 403) reads its
  checks as missing, and a land names it. Changes are audited; the email
  to the repo's owners is not built.

Checked against Buildkite's API and webhook docs, the sketch above was
right on the signature (`X-Buildkite-Signature: timestamp=<unix>,
signature=<hex>`, an HMAC-SHA256 of `<timestamp>.<body>` keyed by the
webhook's token, with a 5-minute window), and needed these additions:

- Buildkite's build states also include `creating`, `waiting`,
  `waiting_failed`, `blocked` (a build stopped at a block step keeps its
  last state with `blocked: true`), `canceling`, `failing` and `skipped`.
  As built: `creating`, `scheduled`, `running`, `waiting`, `failing` and
  blocked are running; `passed` passes; `failed`, `canceled`,
  `canceling`, `not_run` and `waiting_failed` fail; `skipped` is no
  result, so the next request builds the commit again. An unknown state
  reads as running.
- Validation reads `GET /v2/access-token` (no scope needed) for the
  token's scopes, then lists one build of the pipeline. Reading the
  pipeline itself would need `read_pipelines`, which the token does not
  have, so `remote_id` is `<org>/<pipeline>` rather than the pipeline's
  UUID; a pipeline renamed in Buildkite needs connecting again.
- Create-build takes `ignore_pipeline_branch_filters: true`, since
  GitStack asks for that commit on purpose, and `meta_data`
  (`gitstack_integration`, `gitstack_review`), which the list endpoint
  filters on (`?commit=<sha>&meta_data[gitstack_integration]=<id>`) to
  find an existing build first.
- In Buildkite's webhook settings the signing secret is the webhook's
  **Token**, sent as `X-Buildkite-Signature`; GitStack refuses the
  plain-text `X-Buildkite-Token` mode.

### CI without GitHub Actions

Goal (Joel, 2026-11-22): any repo on GitStack can run all the automation
and CI it needs on Buildkite or another builder, with no GitHub and no
GitHub Actions. GitHub becomes an optional mirror.

The split: **GitStack** sends the events, gates landing on the results,
shows them, and issues the repo's tokens. **The builder** runs the jobs,
holds the pipeline definition and the secrets, and provides schedules
and manual runs. GitStack still never runs jobs itself (see Not doing).

#### What GitHub Actions gives a repo, and who provides it

| GitHub Actions gives | Without GitHub | Status |
|---|---|---|
| Runs on events: review updated, land, push to main, other branch or tag pushes | GitStack sends the event to the builder: an API call for a named connector (Buildkite), a signed webhook for any other builder | Built (items 1 and 2) |
| Scheduled and manual runs with inputs | The builder (Buildkite schedules, New Build in its UI or API) | Works today |
| Job definitions in the repo (`.github/workflows`) | The builder's own file (`.buildkite/pipeline.yml`) | Works today |
| Machines and secrets | The builder | Works today |
| Reading the code (checkout) | An integration token scoped to one repo | Built (fetch only) |
| Writing back (`GITHUB_TOKEN`: push tags, comment, post statuses) | The same token, with rights the owner chooses | Built (item 3) |
| Results on the review, one check per job | The builder reports to GitStack: Buildkite's webhook and poll, or the checks API for any builder | Built (items 2 and 5) |
| Merge gating (required checks) | The land gate and `policy.toml`, with names pinned to a kind | Built |
| Main's status, and reverting a red main | Checks recorded on main's commits; auto-revert reads every builder | Built (item 4) |
| Re-run failed jobs | Run checks asks the builder again | Built (item 5) |
| Safe builds for outside contributors | No outside lane builds unless an owner asks | Built |
| Release and package hosting (Releases, GHCR) | The builder publishes wherever the repo chooses | Not GitStack's job |

#### 1. Events for every trigger

- **Which events build.** Every CI integration builds:
  - `review`: a review tip, on a land, automerge, Run checks or
    `gs review ci` (built). Plain review pushes still don't build
    (CI on land, 2026-10-19).
  - `main`: the base branch's new tip after every land, always.
  - `push` and `tag`: a push to another branch or a new tag, when it
    matches the repo's rules in `.gitstack/policy.toml`, read from the
    base branch like `[checks]`:

    ```toml
    [ci]
    branches = ["release/*"]
    tags = ["v*"]
    ```

    Stack branches and the base branch never match (they build through
    `review` and `main`). No rules means no `push` or `tag` builds.
- **Durable.** An event is written to a `ci_requests` row (repo,
  integration, event, ref, sha, review, attempt, next_at, state) in the
  same step that moves the ref, then delivered by a `jobs.Cluster` job
  that claims rows with `FOR UPDATE SKIP LOCKED`, so one server sends
  each and a restart loses none. Failed deliveries retry with backoff
  for 24 hours. A 401 or 403 marks the integration broken. The land's
  own `review` request stays inline, since the land answers with it,
  and goes through the same row so the poll and retries see it.
- **What the builder gets.** For Buildkite, the build's branch is the
  ref (a tag build sets `tag`), and its env adds `GITSTACK_EVENT` and
  `GITSTACK_REF` beside today's `GITSTACK_REPO`, `GITSTACK_REVIEW` and
  `GITSTACK_STACK`. The webhook's payload carries the same fields.
- **Results.** Checks land on the event's commit. The repo home's ref bar
  shows the shown branch tip's checks as one status that opens the list,
  each check linking to its run, and each dashboard repo row shows its
  base branch tip's status, linking to that list (`?checks=open`).

#### 2. Any builder: signed webhook out, checks API in

Builders without a named connector use one more connector kind in code,
`webhook`, with a fixed contract. The only setting is a URL; there are no
request templates, so this keeps the rule that CI services are code, not
config.

- **Connect:** an HTTPS URL. GitStack makes the signing secret and the
  integration's token and shows both once.
- **Out:** `POST <url>` with JSON `{delivery, event, repo, ref, sha,
  review, stack, integration, clone_url}` and `X-GitStack-Signature:
  t=<unix>,v1=<hex>`, an HMAC-SHA256 of `<t>.<body>` with the signing
  secret. Any 2xx is delivered; anything else retries (item 1).
  `delivery` is stable across retries so the builder can dedupe.
- **SSRF:** HTTPS only, no redirects, a 10 s timeout, the response body
  unread. The dialer refuses loopback, private, link-local and cloud
  metadata addresses after DNS resolves, so a rebinding name can't reach
  them. A self-hosted server can allow private addresses with
  `GITSTACK_CI_WEBHOOK_ALLOW_PRIVATE=1`.
- **In:** `POST /api/v1/repos/{ns}/{name}/commits/{sha}/checks` with the
  integration token: `{name, outcome, url, external_id, summary}`,
  outcome one of `running`, `pass`, `fail`, `cancelled`, `skipped`. The
  integration comes from the token, never the body. Pinned as
  `webhook:<name>`.
- **No poll.** A check requested but never reported reads as missing, so
  a required one fails closed. Run checks sends a new delivery.

#### 3. CI tokens that can write

`integration_tokens` gets scopes the owner picks when making a token, all
limited to the token's one repo:

- `fetch`: clone and fetch by commit id (built; every token has it).
- `checks`: post checks through the checks API (every `webhook`
  integration's token has it).
- `tags`: create tags. Never move or delete one.
- `branches`: push branches matching patterns set on the token. Never
  the base branch or a stack branch: main moves only through a land.
- `comment`: post a review-wide comment, shown as the integration with a
  bot label.

API calls with a token use the same scopes; the token is refused
everywhere else. Every push and comment by a token is attributed to the
integration in the audit log and the push log. A token's pushes start
builds like any push, except a branch push never starts a build on the
same integration, which stops a job that pushes a branch from looping.
A tag can only be created once, so tags can't loop.

#### 4. Main's status and auto-revert on any builder

- Main's results come from item 1's `main` builds.
- The auto-revert watcher reads `checks` for the landed commit against
  the policy's required names, the way the land gate does, and stops
  reading `gh_checks`.
- Before it reverts, it re-runs the failed checks once to rule out a
  flake, through a new `connect.CI` method, `Rerun(ctx, in, run,
  failedOnly)`: GitHub Actions keeps today's re-run, Buildkite retries
  the failed jobs (`PUT .../jobs/{id}/retry`) or rebuilds the build, and
  `webhook` sends a new delivery.

#### 5. One check per step, and real re-runs

- **Steps.** Buildkite also sends `job.started` and `job.finished`, and
  the poll reads a build's jobs. Each command step with a `key` reports
  its own check, `<pipeline>/<key>` (pinned `buildkite:ci/lint`).
  Steps without a `key` report only through the build's check, since
  labels change. The build-level check stays.
- **Re-runs.** When a tip's newest run failed or was cancelled, Run
  checks and `gs review ci` retry it (failed jobs only for Buildkite)
  instead of returning it. A land never retries by itself: it refuses
  and names the failed check.

#### As built (2026-11-22)

The five items are built as planned, with these changes. Each says what
the code showed and what was built instead.

- **Table name.** The queue is `ci_build_requests`, not `ci_requests`:
  the review database, which shares the Postgres database, already has a
  `ci_requests` table.
- **Where events are queued.** Pushes run their callbacks on the hook
  socket's node and lands on the API node, so both build the same queue
  writer (package `cievents`) from the `BranchesMoved` event every ref
  move publishes. A request is written while that event is published,
  after the ref moved, not in the same transaction: the ref lives in
  git and the queue in Postgres, so they can't share one. A crash in
  between loses that one event; nothing else does.
- **Delivery.** The `ci-deliver` job runs every 10 seconds, and at once
  when its own node queues a request. A push queued on the hook-socket
  node waits for the next pass. A land's own `review` request is queued
  due a lease ahead and delivered inline, so the job can't send it a
  second time while the land does.
- **Tags.** Main's tag model is the source of truth
  (docs/design/2026-11-22-tags-and-git-verbs.md): a tag push carries only
  tags, a tag names a landed commit, never moves, and only owners delete
  one; tags mirror to GitHub. On top of it this stack adds
  `POST /api/v1/repos/{ns}/{name}/tags`, which goes through the same
  server push, so the same rules hold, and `BranchesMoved.StackPush`. A
  tag builds once, when it is created; a deleted tag builds nothing. An
  annotated tag builds the commit it peels to. Buildkite's create build
  API has no tag field, so a tag build's branch is the tag name.
- **Stack branch** means a branch whose push carries a stack manifest.
  Those never build as `push`.
- **Check times.** Two reports of one run are ordered by their
  `updated_at` text. RFC 3339 with trimmed fractions does not sort as
  text ("05.04Z" sorts after "05.041Z"), so a late `build.scheduled`
  could overwrite a result. Connectors now write a fixed-width stamp, and
  on an equal stamp a result beats running.
- **Webhook kind.** Beside dev login,
  `GITSTACK_CI_WEBHOOK_ALLOW_PRIVATE` also allows loopback and plain
  `http`, for a receiver on the same machine (tests, the sandbox).
  CGNAT addresses (100.64.0.0/10) count as private. A webhook
  integration may report any check name (`CheckNames` is nil). The
  checks API also takes `summary`, kept in a new `checks.summary`
  column. A re-run's delivery has the event `rerun`, and carries `rerun`
  (the check) and `failed_only`.
- **Token rights.** The API routes a token may call are the tags route,
  the checks API and `POST .../reviews/{id}/integration_comments`
  (review-wide comments for the `comment` scope); people keep their own
  comment routes. A comment is authored by the integration's id, which
  is a ULID like a person's, and shows as "<Label> <remote>" with a bot
  label. Token pushes are written to the admin audit log
  (`integration.push`); the push activity feed, which is per person,
  leaves them out.
- **Auto-revert.** The watcher tells a re-run from the original by the
  GitHub check run id, or elsewhere by the run's external id and finish
  time, since a Buildkite job retry keeps the build number. GitHub's
  full check history and Actions job steps (setup failures) stay
  GitHub-only. A commit status's external id in `checks` is now
  `status:<id>`, so it is never taken for a check run.
- **Steps.** `CheckNames` can end in `/*` (Buildkite's `<pipeline>/*`),
  which the land gate reads as every name under it. A soft-failed step
  counts as passing; a skipped or broken one is no result.
- **Re-runs.** Buildkite retries a failed step while the build's other
  steps still run, and never rebuilds a build that is still going.

### 4. Mirror (repo level, interface)

- **User sees:** "Add mirror" on the checklist; Settings, Integrations
  shows each mirror with its switches (screen 10).
- **Direction:** out, plus bringing in changes made on the remote.
- **Contract (what exists for GitHub, generalized):**
  - Import: copy history once from a remote. Creates no integration by
    itself.
  - Push out: every ref GitStack moves (pushes, lands, restacks, abandons,
    deletes) is pushed, strictly: a branch changed on the remote is never
    overwritten. `gs repo resync-github --force <branch>` keeps GitStack's
    version.
  - Bring in: the default branch fast-forwards from the remote, and the
    reconcile pass fast-forwards other branches; `gs repo pull-github
    --force <branch>` keeps the remote's version. Branches in
    `[mirror] github_managed` always follow the remote and refuse pushes
    and lands on GitStack. Owner-controlled `.gitstack` changes are held
    (see What lives where). This is a per-integration setting, on for
    GitHub imports; at most one integration per repo brings changes in.
  - Health: per-ref status (`repo_mirror_refs`), failures, and warnings
    (GitHub branch protection that would reject a push becomes a generic
    warning).
- **Neutral data:** `repo_mirror_refs` gains an integration id; status and
  warnings are per integration.
- **Implementations:** GitHub (exists: create, import, push, pull, prune,
  managed branches, protection), plain git remote over SSH or HTTPS with a
  deploy key GitStack generates. `github_managed` keeps its name; a plain
  remote gets the same rule under a neutral key when it ships.
- **Rule:** a failing mirror never fails a land. The land succeeds, the
  mirror retries, the push hook's `gs-mirror-failing` lines and the land
  reply say so per integration, and the repo shows a banner. The one
  coupling is CI: when required checks come through the mirror, a stale
  mirror means they never report, and the land is refused `checks_missing`
  with `mirror_stale` details (as today).
- **Import size:** the GitHub import reads `SizeKB` before cloning
  (`github_app.go`) and passes it to the cap helpers (`size_caps.go`,
  `disk_guard.go`). A plain-git import has no size up front, so the cap is
  enforced while fetching and the import aborts when it crosses.
- **CLI:** `gs init --github`, `gs repo import github`,
  `gs repo mirror-github`, `gs repo resync-github`, `pull-github`,
  `mirror-status`, `prune` gain
  `gs repo import <url>` and `gs repo mirror add|status|resync|pull|prune`,
  with GitHub as one kind of URL. The old spellings stay as aliases. Land
  and mirror-status replies carry one `github_mirror` object today; they
  become a list per integration, behind a gs version floor.

#### Removing the mirror

Built 2026-11-22. A repo owner removes the GitHub mirror from Settings,
GitHub (Remove mirror), or with `DELETE /api/v1/repos/{ns}/{name}/mirror/github`;
`GET .../mirror/github/removal` says what removal would meet. Both read
one check (`httpapi.Server.GitHubMirrorRemoval`), and the Settings strip
shows its blockers before anyone presses Remove.

- **What the link is.** A repo's GitHub mirror is its `GitHubLink` (owner,
  repo, GitHub repo id, installation id, `MirrorEnabled`, last push
  bookkeeping). A site admin could already clear it
  (`PUT /api/v1/admin/repos/{ns}/{name}/github-link` with an empty owner
  and repo); owners now can too, behind the blockers below.
- **What blocks it (option A, Joel 2026-11-22).** Removal answers 409
  `mirror_removal_blocked`, naming each blocker, while either exists:
  - **`[mirror] github_managed` entries** in the base branch's policy. The
    pre-receive hook refuses every push to those branches and lands into
    them, linked or not, because GitHub is their source; unlinked they
    would freeze. Remove them from `github_managed` first.
  - **Open reviews made from pull requests** (`origin = github-pr`). They
    merge on GitHub and refuse rebase and split on GitStack; unlinked they
    could neither merge nor move. Merge or close the pull requests on
    GitHub, or abandon the reviews, first.
- **What removal does.** It clears the link, the star count and the
  per-branch mirror status, and audits `repo.github_mirror.remove` with
  the old link. With the link cleared, `Configured()` is false in the 48
  places that read it: no mirror push or pull, no reconcile poll, no
  GitHub webhook lands on the repo (events find a repo by its GitHub repo
  id, so a cleared id ignores them), so no PR or issue import, no Actions
  dispatch or Actions re-run, no branch protection banner. Nothing on
  GitHub is touched.
- **What it keeps.** `gh_checks` rows and their copies in `checks` stay
  as history. Imported issues, and closed reviews made from pull
  requests, stay as they are. `[checks] dispatch` and `[mirror]
  pull_requests` turn inert. A required check only GitHub reports (pinned
  `github:`, or unpinned with no other CI integration reporting it) fails
  closed: it never reports again, so lands that require it are refused
  until the policy changes, and auto-revert can't re-run it and only
  notifies. Clearing a link that mirrored sets `repos.checks_gate_kept`,
  which `checkpolicy.HasCI` counts, so the required-check gate stays on
  even with no CI left (it would otherwise default off and let those
  checks stop counting). The confirm names each one, and the API answers them as
  `github_only_checks`.
- **Re-linking.** A repo with no link mirrors again through the usual
  paths (`gs repo mirror-github`, Settings' Mirror to GitHub), which
  create a new GitHub repository; the old one stays on GitHub as it was.

### 5. Issues (repo level, GitHub only for now)

- **User sees:** "Connect tracker" on the checklist; `--fixes` in gs.
- **Direction:** both. In: resolve a reference to title, state, URL. Out:
  close it (with a back-link) when the stack lands.
- **Today:** GitHub Issues through the mirror (`gh_issues`,
  `gh_review_issue_links`, `stack_fixes.go`), with in-app issue pages.
- **When Linear ships** (the second implementation): extract
  `Resolve(ref)` and `OnLanded(ref, reviews)`; add `issue_refs (repo,
  branch, integration, ref, title, state, url)` for core reads; `--fixes`
  values in the branch manifest change from `[]int` to strings so `ENG-123`
  fits. Manifests reject unknown fields and types (`DisallowUnknownFields`),
  so older gs fails on them the way it failed on `base`: this ships behind
  a gs version floor, and readers accept both forms. Refs from a non-GitHub
  tracker link out instead of rendering a GitStack page.
- **No generic issue integration.** A script that closes tickets reads the
  raw `--fixes` refs from the `branch.landed` webhook (area 7).

### 6. Outside contributions (repo level, GitHub only by choice)

- **User sees:** "Pull requests become reviews" (screens 6, 10). Disabled
  unless the repo has a GitHub mirror.
- **Direction:** both. In: PRs, PR reviews, comments become GitStack reviews
  and threads. Out: replies post back; landing closes or merges the PR.
- **No interface.** This is GitHub-shaped (forks, PR reviews, suggestions,
  merge buttons) and stays part of the GitHub connector. Core reads the
  resulting reviews and comments like any others, never the PR tables.
- **The origin checks move behind one function.** Reviews built from PRs
  carry `Origin="github-pr"` (`materialize.go`, `pullrequests.go`), and core
  branches on it in `aggregate/capabilities.go`, `local/restack.go`,
  `local/diffbase.go`, `local/ci.go`, and `httpapi/reviews_ci.go`. Those
  call sites ask one `externalOrigin(review)` helper what the review can do,
  so the GitHub string appears in one place.

### 7. Webhooks (org level)

- **User sees:** "Send events to" in org settings: a URL and a signing
  secret.
- **Events:** `review.created`, `review.tip_changed`, `review.approved`,
  `comment.created`, `branch.landed` (with raw `--fixes` refs), delivered
  with retries and a signature. The generic CI integration uses the same
  delivery.
- **Not built yet:** nothing outbound exists today (no webhooks, no Slack;
  email sends invites only). Delivery needs a durable outbound queue with
  retries, which does not exist in code; the mirror queue
  (`githubapp/mirror.go`) is in-process and GitHub-specific. The internal
  event bus (`internal/server/events`) is the source. Slack is a formatter
  on top, later.

### Attribution (cross-cutting)

- **External accounts:** `external_accounts (user, provider, subject,
  login, email, email_verified, sign_in, tokens)`, unique on
  `(provider, subject)`, replacing the `users.github_*` columns. One table
  for sign-in methods and linked accounts, so one outside account can never
  be user A's sign-in and user B's linked account. A user may link several
  per provider (two GitHub accounts). Linking always goes through the
  provider's OAuth; a typed username never links anything.
- **Inbound:** connectors map an external actor to a GitStack user through
  this table. No match means the actor shows as `github:login`, not as a
  guess.
- **Outbound:** "post as" per namespace (screen 8) picks which external
  account acts for the user on that namespace's integrations; the fallback
  is the connector's app identity. Commit authors for mirrored lands follow
  the same choice: the GitHub noreply address when post-as-self is on and a
  GitHub account is linked, the server's own identity otherwise, as
  `commitAuthor` (`gitcallbacks/land.go`) does today. Never a person's
  private email.

## Rules that keep core agnostic

1. **Core reads neutral tables only:** `checks`, `external_accounts`,
   integration status, and later `issue_refs`. Connector tables
   (`gh_pull_requests`, `gh_issues`) are read only by their connector. A
   lint rule enforces it, as depguard does for the git boundary today.
   Today the land gate, review page, dashboard, stacks list, and
   `checkpolicy` all import `githubinbound`.
2. **Core never branches on a provider name.** It asks what an integration
   supports (`SupportsRequestRun`, `SupportsBringIn`). Policy may name a
   connector kind (`buildkite:test`), never an integration.
3. **An interface needs two implementations.** One-implementation areas
   stay connector code behind neutral tables.
4. **Connections belong to namespaces, integrations to repos, external
   accounts to people.** Members of an org never need their own account on
   a connected service.
5. **Git holds landing rules; the database holds credentials and
   integrations.** See What lives where.
6. **Failures degrade, they don't spread.** A broken connection marks its
   integrations broken and shows on the checklist. Only policy blocks a
   land: a required check from a broken CI integration reads as missing,
   the land is refused with a message naming the integration, and owners
   keep `--skip-checks`.

## Shape in code

```
core (reviews, land gate, UI)
   | reads neutral tables, emits events
   v
interfaces:  SignIn          CI                     Mirror
               github          github (Actions)       github
               google          buildkite              plain git

GitHub-only connector code: directory, issues, contributions
```

- One small Go interface per area that has two implementations, in a
  `connect` package, in-process. No plugin runtime.
- `githubapp.Provider` (29 methods today) splits as each interface is
  extracted: sign-in and installations, mirror, checks. Directory, issues,
  and contributions stay on the GitHub connector.
- The git-side operations API is GitHub-named today: `gitserver.GitHub`
  (`MirrorPush`, `MirrorHeads`, `Pull`, `PruneMerged`, `FollowBranchDelete`,
  `RequestCI`, `CIRequests`, `StaleCIRequests`, `DropCIRequest`) plus
  `PullRequests` and `PullRequestCallbacks`. The mirror and CI methods get
  neutral names when the plain-git mirror and generic CI ship; the PR
  interfaces stay GitHub-named.
- Inbound webhooks arrive at `/hooks/{provider}` (today `/hooks/github`).
  A GitHub App has one webhook secret for all its installations, so the
  connector checks its own signature, then maps the payload's external key
  (the installation id) to a connection. Unknown keys are dropped. The
  durable `webhook_events` inbox and worker (`githubinbound/webhookqueue.go`,
  `worker.go`) become shared, keyed by connection.
- The UI server duplicates GitHub token refresh, repo creation, and install
  bookkeeping from `httpapi/github_app.go` (`githubAppUserAccessToken`,
  `storeGitHubAppUserToken`, `createGitStackRepoLinkedToGitHub`,
  `rememberGitHubInstallation`, `confirmGitHubOrgMember`, and helpers, in
  `ui/server/github_create_handler.go` and `github_import_handler.go`).
  They fold into the connector before connections land, so the backfill
  has one writer.

## Data model

New:

- `external_accounts` (sign-in methods and linked accounts; replaces
  `users.github_*`)
- `connections (id, namespace, provider, external_key, display_name,
  credentials_sealed, status, created_by)`, unique on
  `(provider, external_key)`
- `integrations (id, repo, connection, kind, remote_id, settings_json,
  secrets_sealed, status, created_by)`. `remote_id` is the service's stable
  id (the GitHub repo id), not its name, so a rename on GitHub doesn't break
  it.
- `integration_tokens (id, integration, kind, hash, created_by, last_used)`
- `checks` (replaces `gh_checks`)
- `org_directories (org, connection, mode)` with mode
  `off | suggest | sync`
- `invites` gains `org`, `role`, and the invited email

Changed:

- `repo_grants` is the source of repo access (Phase 0, migration 00031):
  one row per `(repo, user)` with role `owner | write | read`, replacing
  the old `repo_owners_grants` copy of `.gitstack/owners.toml`
- `org_members` gains `source` (`manual | directory`)
- `org_namespaces` gains `default_access` (`write | read`)
- `org_member_removals` stays as is
- Later, with Linear: `issue_refs`

New tables point at namespaces and repos by stable id, never by handle, so
a rename can't strand them.

Backfill from today:

- `org_namespaces.installation_id` and `repos.gh_installation_id` become
  GitHub `connections` in the namespace that owns them.
  `users.github_installations` is not ownership (it lists every
  installation a person can see), so it creates no connections.
- `repos.gh_owner / gh_repo / gh_repo_id / gh_installation_id` become a
  mirror integration (plus a CI integration when the repo has required
  checks, and contributions when PRs were synced).
- `users.github_id / github_login / tokens / github_avatar_url` become an
  `external_accounts` row with `sign_in` set.
- Every `org_members` row gets source `manual`.
- Org repos drop `OwnerULID` as an ownership grant (see Organizations).

## Sharp edges

- **Check name collisions.** Two integrations reporting `test`. An
  unqualified required name passes only when none reports it failing; pin
  with `kind:name` when that isn't enough.
- **Fetching review commits.** CI integrations need fetch-by-SHA for
  reachable review tips, scoped to the integration's read-only token.
- **Removing a connection.** Its integrations go broken, never silently
  deleted. The checklist shows them; required checks fail closed.
- **Namespace names.** Never derived from a provider: `acme` can link to
  GitHub org `acme-inc`. Code that falls back from GitHub owner to handle
  goes away.
- **Tokens.** CI fetch tokens are read-only; check tokens can only post
  results; both rotate from the integration's settings and show last use.
- **Webhook trust.** An inbound event is trusted only after its connector
  checked the signature, only for the connection its external key maps to,
  and can only write records for that connection's integrations.
- **Operator views.** The admin health rollup, GitHub API budget, webhook
  stats, and per-repo mirror columns become per-connection health and rate
  budget, with GitHub as one row.
- **Demo repos and the sandbox.** `demoseed` fakes a GitHub link
  (`demoseed/pr.go`) and writes `gh_*` rows; the dev sandbox fakes GitHub
  (`GITSTACK_GH_APP_MODE=local` in `magefiles/env.go`, served from the fake
  upstream in `magefiles/seed.go`). Both switch to seeding integrations and
  neutral rows, and each generic implementation gets a local fake too.

## Not a seam

Things that call GitHub but are about running GitStack, not about a
customer's repos. They stay as they are:

- The release checker reads `alethi-dev/gitstack-releases` on
  `api.github.com` to tell gs users about upgrades.
- Operator config for the GitHub App (`GITSTACK_GH_APP_*`) becomes that
  connector's config. Each connector gets its own env block.

## Phases

0. **Prerequisites and live fixes.** Landed 2026-10-04.
   - The handle is fixed at signup and no longer re-derived on login, so
     nothing renames a namespace any more (the rename path is deleted,
     which also settles plans, billing, and usage following a rename). A
     new GitHub user whose login is already a handle is refused with a
     message; choosing a handle at signup comes with Google sign-in in
     Phase 1. Bootstrap admins are named by sign-in account
     (`GITSTACK_ADMIN_ACCOUNTS=github:<id>`), not handle. No code uses a
     handle as a GitHub owner.
   - **Access leaves git.** Repo grants are database rows keyed by user
     id (`repo_grants`, imported once from the old copy of each repo's
     `.gitstack/owners.toml`). The
     collaborators page and API change them directly, owner-only, audited,
     effective at once. The ref-move refresh paths and the file reader are
     deleted; a leftover `owners.toml` is ignored and the repo page says
     so. See What lives where.
   - Removing someone from an org hands the org repos they are the recorded
     owner of (`OwnerULID`) to the org's longest-standing owner, in the same
     transaction (landed in R1362). The full change to org-admin ownership
     comes in Phase 1.
   - Pulls from GitHub hold commits that change owner-controlled `.gitstack`
     files (see What lives where; landed in R1363).
   - Admin account deletion refuses to leave an org ownerless and deletes
     an org whose only member was the account; members can leave from the
     members page; the site-admin member API checks seats.
   - Already landed 2026-10-03 (R1334-R1340): installations are recorded
     only from the person's own `/user/installations`, removals stick, sync
     respects the member cap, and only confirmed GitHub org members join.
1. **Usable without GitHub.** `external_accounts` and Google sign-in;
   `gs login` provider picker; `connections` with the GitHub backfill (after
   folding the UI server's duplicate GitHub handlers); native org creation;
   email invites with a role; member source and directory modes; default
   access; org owners and admins as repo owners.
2. **Neutral checks and Buildkite.** Built 2026-11-22 (R3071-R3087),
   before Phase 1; see As built above. `checks` table; land gate, review
   page, dashboard, stacks list, and `checkpolicy` stop importing
   `githubinbound`; `integrations` and `integration_tokens`; pinned check
   names; the `CI` interface with GitHub Actions moved behind it; the
   Buildkite connector (connect form, create-build request, signed webhook,
   reconcile poll, read-only fetch token). Its one outbound call happens
   when a land or `gs review ci` asks for it, so it needs no outbound queue.
   2b. **CI without GitHub Actions.** The five items in
   [CI without GitHub Actions](#ci-without-github-actions): `main`,
   `push` and `tag` builds with the durable `ci_requests` queue; the
   `webhook` connector and checks API; token scopes; auto-revert and
   `Rerun` on `checks`; per-step checks and re-runs. The `ci_requests`
   queue is CI's own; org webhooks (Phase 5) can reuse its delivery code.
3. **Mirror integrations.** Mirror rows on `integrations`, per-integration
   status, the plain-git mirror with deploy keys, neutral git-side names,
   the background repair loop out of the reconcile poller, CLI aliases and
   the per-integration reply list behind a gs version floor.
4. **Setup checklist and new-repo flow** (screens 2, 3, 6, 7).
5. **Outbound.** A durable outbound queue, then org webhooks.
6. **Named connectors** as customers ask: more CI services behind the `CI`
   interface, Linear (with the issues interface and string `--fixes`),
   Slack.

## Not doing

- A plugin runtime or third-party connectors. Connectors are our code,
  in-process.
- Running CI ourselves (an Actions-compatible runner, as Gitea did).
- Two-way code sync with a mirror beyond what exists (strict pushes,
  bring-in, managed branches).
- Generalizing outside contributions before a second provider needs it.
- Self-hosting.
- **Repo access that follows GitHub permissions.** It would be a second
  permission system fed by cached GitHub data, leak private issues until
  reads were enforced, and tie seats to state GitStack can't cap. Directory
  sync plus repo grants cover the need.
- **Integrations as blocks in `.gitstack/repo.toml`.** Rejected for the
  reasons in What lives where; blocks also had no stable identity for
  tokens and check sources to point at.
- **Membership as a set of reasons with removal plans.** Replaced by one
  source per member, a removal record, and the read-only access page.
- **A generic issue integration.** The `branch.landed` webhook carries the
  refs.
- **Recipes** (saved sets of integrations).

## Later

- SCIM and SSO group sync: a managed directory mode that also removes
  people, which GitStack can't override.
- Email-domain directory: suggest only, with a DNS TXT proof of the domain
  and emails checked by a code GitStack sends (a provider's "verified"
  flag doesn't prove someone still works there).
- Org-level integration defaults.
- Company SSO (Enterprise) and generic OIDC/SAML sign-in. Decide first how
  long-lived `gs` device tokens get re-checked against the identity
  provider.
- Several issue trackers on one repo.

## Appendix: every GitHub touchpoint today

From a sweep of the tree on 2026-10-03, checked against main `6a1fc9f2`.
Each row says where it goes.

| Area today | Where | Goes to |
|---|---|---|
| GitHub OAuth sign-in, signup gate, invites, `UpsertByGitHubID` | `identity/githuboauth`, `identity/users` | Sign-in |
| `gs login` handshake to `/auth/github/start` | `httpapi/cli_handshake.go`, `internal/gs/login` | Sign-in |
| Signup allowlist of GitHub logins | `githuboauth/config.go`, `signup.go` | Sign-in |
| Handle = GitHub login, renamed on login | `users/sqlitestore.go`, `githuboauth/callback.go` | Removed (Phase 0) |
| App install, user auth, installations, token refresh | `githubapp/provider.go`, `httpapi/github_app.go`, `ui/server/github_*_handler.go` | Connection |
| Org created from a GitHub org, or implicitly on import | `namespace/create_org.go`, `EnsureOrg`, `ui/server/org_create_handler.go` | Organizations (native create) + Connection |
| Members synced from the installation | `SyncOrgMemberships`, `ConfirmOrgMembership` | Directory (sync mode) |
| Members added by owners and admins by handle, or by the site-admin API | `ui/server/handlers_org_settings.go`, `httpapi/admin_org_members.go` | Organizations (stays; email invites added) |
| Org repo creator as `OwnerULID` | `httpapi/github_app.go` (`validateOrgRepoCreateOwner`), `authz/policy.go` | Organizations (org admins own org repos) |
| Create repo, find repo, remote URL, names | `githubapp/provider.go`, `names.go` | Mirror |
| Mirror push queue, per-ref status, retries | `githubapp/mirror.go`, `repo_mirror_refs` | Mirror |
| Git-side operations API named for GitHub | `gitserver/github.go`, `gitserver/local/github.go`, `gitserver/local/ci.go` | Mirror and CI checks (neutral names, Phase 3) |
| Pull, prune, managed branches, follow branch delete, sync now | `mirrorgit/*`, `repos_pull.go`, `repos_prune.go`, `github_branch_delete.go` | Mirror (bring in) |
| Owner grants republished after a pull | `gitserver/local/github.go` (`publishOwnersAfterPull`) | Mirror (hold owner-controlled changes, Phase 0) |
| Branch protection reads and banner | `githubapp/protection.go`, `ui/server/repo_handler.go` | Mirror (integration warnings) |
| Import size from GitHub `SizeKB` | `httpapi/github_app.go`, `size_caps.go`, `disk_guard.go` | Mirror (import) |
| `--github` create/import, mirror-status, resync, pull, prune verbs | `cmd/gs/commands_repo*.go`, `internal/gs/repo*` | Mirror (CLI) |
| Land and mirror-status replies carry one `github_mirror`; gs prints "GitHub mirror" and knows `gh-pr/<n>` labels | `internal/gs/review/lifecycle.go`, `cmd/gs/commands_repo_mirror_status.go`, `commands_change.go`, `internal/gs/cleanup` | Mirror (per-integration list, gs version floor) |
| `check_run` / `status` webhooks, check polling, backfill, rollup | `githubinbound/receiver.go`, `poll.go`, `backfill.go`, `rollup.go` | CI checks |
| Land gate, review page, dashboard, stacks list, repo page, `checkpolicy` read `gh_checks` types | `reviews_land.go`, `land_gate.go`, `check_capabilities.go`, `checkpolicy.go`, `ui/server/review_handler.go`, `dashboard_queue.go`, `stacks_list.go`, `repo_handler.go` | CI checks (neutral `checks`) |
| `gs review ci` records a CI request; the mirror pushes `gitstack/ci/R<n>` | `review/cirun`, `gitserver/local/ci.go`, `githubapp/ciref.go` | CI checks (`RequestRun`) |
| Push hook reserves `gitstack/ci/`; pull skips it | `hooks/socket/preprocess.go`, `mirrorgit/pull.go` | CI checks (GitHub Actions) |
| Issues and comments webhooks, issue pages | `githubinbound`, `ui/server/issues_*` | Issues |
| `--fixes` numbers in the manifest, close on land | `manifest.go`, `stack_fixes.go`, `reviews_land.go` | Issues |
| PRs, PR reviews and comments to reviews, merge/close, eject | `materialize.go`, `pullrequests.go`, `pr_handlers.go`, action panel widgets | Outside contributions |
| Core branches on `github-pr` origin | `aggregate/capabilities.go`, `local/restack.go`, `local/diffbase.go`, `local/ci.go`, `httpapi/reviews_ci.go` | Outside contributions (`externalOrigin` helper) |
| Comment and state write-back | `githubinbound/writeback.go` | Issues, outside contributions |
| `githubinbound.Actor` as the actor for lands, automerge, and issue actions | `reviews_land.go`, `automerge_eval.go`, `stack_fixes.go`, `issues_handlers.go` | Neutral actor type in core |
| Post as self, user tokens | `post_as_self_handler.go`, `writeToken` | Attribution |
| Noreply commit author, committer for GitHub "Verified" | `gitcallbacks/land.go`, `config.go` | Attribution |
| User avatars, mirrored author avatars, CSP `img-src` | `aggregate/identity.go`, `ui/server/nav*.go`, `review_pr_comments.go`, `issues_data.go`, `securityheaders.go` | Sign-in (profile); mirrored authors stay |
| Repo list and dashboard read GitHub fields | `handlers_repos.go`, `dashboard_facts.go` | Neutral tables |
| Webhook route, inbox, and worker | `/hooks/github`, `githubinbound/webhookqueue.go`, `worker.go`, `webhook_events` | Shared connector inbox, routed by provider |
| Reconcile poller (also runs the background repair pass) | `reconcile_poll.go` | Split: core repair loop + per-connector sync |
| `sync_usage` `mirror` kind (write-back is on every plan, not gated) | `account/syncmeter` | Meters name the job, per connection |
| Admin health, API budget, webhook stats, per-repo mirror columns | `adminhealth`, `adminstate`, `admin_*` | Per-connection health |
| SSE events for synced comments | `events_publish.go` | Unchanged (core) |
| Demo repos with a fake GitHub link, sandbox fake GitHub | `demoseed/pr.go`, `magefiles/env.go`, `magefiles/seed.go` | Seed integrations |
| Release checker on `api.github.com` | `release/checker.go` | Not a seam |
