# Scoped tokens: credentials narrower than an account

Status: accepted and built (2026-12-25). The open questions are answered,
and what changed during the build is listed, in
[Decided during the build](#decided-during-the-build).

## The problem

Every credential `gs` holds today is a device token, and a device token
can do anything its account can: every repo, every branch, land, approve,
settings. That is the right default for a person at a terminal and the
wrong one for unattended work.

The motivating case is a scheduled CI job in one repo (`alice/dotfiles`)
that syncs files from upstream and proposes them for review. It needs to:

- clone and fetch `alice/dotfiles`;
- push one branch, `sync-upstream`;
- open a review on that branch, or push a new patchset to it
  (`gs review create`, `gs push`, `gs sync`);
- list open reviews on that branch
  (`gs review list --branch sync-upstream --status open --json`);
- delete that branch once its review has landed
  (`gs cleanup sync-upstream --force`).

It must not be able to land, approve, push the base branch or any other
branch, touch other repos, change settings, or reach the account's other
credentials. Today it would hold a `gs login --agent` token in a CI secret,
and anyone who reads that secret holds the whole account. On a GitHub
mirror that secret reaches every workflow that runs there, a review
branch's included (`internal/server/httpapi/checks_api_oidc.go:25`).

This document designs the smallest token that covers that job without
being a dead end for later scopes.

**Non-goals.** Land, approve and admin scopes; tokens for more than one
repo; tokens that act as a bot instead of a person; tokens obtained by
exchanging a CI provider's identity. Each can be added later on the
record this design adds.

Claims about the code cite `file:line`. Anything marked *(inferred)* was
reasoned, not read.

## What exists

- **A plan.** `docs/design/2026-10-17-cloud-storage.md:1522`: "Scoped
  tokens for unattended agents can come later."
- **Device tokens.** 32 random bytes, stored as `sha256:<hex>`
  (`internal/server/identity/auth/token.go:10-23`) in `devices`, which has
  no expiry and no scope (`internal/server/db/migrations/00001_app_baseline.sql:43-54`).
  They are minted only by the CLI browser handshake
  (`internal/server/httpapi/routes.go:220-221`,
  `internal/server/nodes/httpapi/httpserver.go:845-889`) and by an
  admin-only route (`internal/server/httpapi/users_admin.go:81`). They are
  listed and revoked through `GET`/`DELETE /api/v1/devices`
  (`routes.go:205-206`) and Settings > Devices
  (`ui/server/handlers_settings_devices.go:100,125`). Creating or revoking
  one writes no audit row.
- **Agent tokens** are device tokens with `Agent` set. The only difference
  is attribution: ops are stamped `client_kind = "agent"` and pushes
  `pushed_by_agent` (`internal/server/httpapi/server.go:104-113`,
  `internal/server/httpapi/git.go:428`). Their permissions are the
  account's.
- **Integration tokens** (`gsi_`, `internal/server/integrations/integrations.go:129`)
  are already scoped: one repo, scopes `fetch`, `checks`, `tags`,
  `branches` with globs, `comment` (`integrations.go:60-125`). The auth
  middleware refuses them outside git and a short route list
  (`internal/server/httpapi/integration_token_auth.go:51-135`), and
  pre-receive judges each ref they push
  (`internal/server/gitcallbacks/integration_push.go:29-83`).

  They do not fit this job. They never push a branch that carries a stack
  and never delete a branch (`integration_push.go:74,76`), and they act as
  the integration with no user, so a review they opened would have no
  author. Their mechanics are the template for this design: a prefix the
  middleware recognizes before any lookup, a refuse-by-default route list,
  scopes stored as a string list, branch globs with `path.Match`, and a
  per-ref push rule.

## Decisions

1. **A new credential with its own table and prefix**, `gst_`, not a scope
   column on `devices`. Many paths resolve a device row and treat it as
   the full account: the auth middleware, the event stream's second lookup
   (`internal/server/httpapi/events_access.go:84-96`), `gs whoami`, and
   `gs logout`, which deletes every device of the account
   (`internal/gs/login/logout.go:140-151`). A scope column would have to
   be remembered at each of them, and a missed one fails open. A token
   those paths cannot resolve fails closed.
2. **It acts as the user who made it, narrowed by its scope.** Every
   request must pass both the user's own permission and the token's. If
   the user loses write on the repo, the token loses it on the next
   request, as integration tokens re-check their creator
   (`integration_token_auth.go:66-83`).
3. **One repo, bound by repo id**, so a rename keeps the token working and
   a new repo that takes the old name never inherits it.
4. **Two scopes in v1: `read` and `push`.** Stored as a string list, so
   `land`, `approve` or `admin` can be added later without a migration.
   None of those are offered now.
5. **Always an agent token.** Its ops and pushes are attributed as an
   agent's, so `policy.star` rules such as `lgtms(1, by = HUMANS)` apply
   to what it writes.
6. **Expiry is required.** Proposed: 90 days by default, one year at most.
7. **Refused by default.** The auth middleware admits a scoped token only
   to a fixed set of paths; per-route gates then narrow it further.

## Scopes

**`read`** (every token has it): git fetch of the token's repo, and `GET`
routes under `/api/v1/repos/{ns}/{name}/` whose gate is `PermRead`. A `GET`
gated by `PermWrite` or `PermAdmin` (mirror status, reviewer candidates,
integrations) stays refused.

**`push`**, with one or more branch patterns (globs with `path.Match`,
validated as `integrations.TokenSpec.Normalize` does, `integrations.go:90`):

- git: create, move, force-move and delete `refs/heads/<b>` and
  `refs/gitstack/branches/<b>/manifest` where `<b>` matches a pattern and
  is not the repo's base branch;
- API: the stack operations on a matching branch: create a review, set the
  branch description, abandon and retitle a review on it.

How the job's steps map:

| Step | Calls | Scope |
|---|---|---|
| `gs clone` | git clone; `GET /repos/{repo}` for `permission` (`cmd/gs/commands_lane.go:104-149`); manifest read | read |
| `gs review list --branch b` | `GET .../reviews?branch=b&status=open`, after reading the current branch's manifest (`cmd/gs/commands_review.go:296`) | read |
| `gs switch`, `gs sync` | fetch, manifest reads; a restack force-pushes `b` | read, push |
| `gs review create` | `POST .../reviews` (`internal/gs/review/lifecycle.go:159-172`), `POST .../branches/{b}/description` (`internal/gs/reviewclient/manifest.go:244`), then a manifest push | push |
| `gs push` | one atomic git push of `refs/heads/b` and `+refs/gitstack/branches/b/manifest` (`internal/gs/push/push.go:206-220`) | push |
| `gs cleanup b --force` | `GET .../reviews?branch=b`; `git push origin --delete b` (`internal/gs/cleanup/cleanup.go:951-960`); may abandon an unpushed carve | read, push |

The manifest goes over git, not the API, and the branch delete is a git
push. A rule written only for API calls would miss both.

## The record

`scoped_tokens`:

| Column | |
|---|---|
| `id` | ULID |
| `user_ulid` | the maker; the token acts as them |
| `repo_id` | the repo's stable id |
| `name` | shown in lists and the audit log |
| `hash` | `auth.HashToken` of the plaintext, unique |
| `scopes`, `branches` | comma-joined, as `integration_tokens` |
| `expires_at` | required |
| `created_at`, `last_used_at`, `last_used_ip` | |

The plaintext is `gst_` plus `auth.NewToken()`, shown once. `agent` needs
no column while every scoped token is one.

## Enforcement

There is no single choke point today. About a hundred routes each pick a
gate (`requirePerm`, `requireAuthPerm`, `requireWriteOrOwnLane`,
`requireAdmin`), and every gate asks what the *user* may do. A scoped
token must therefore be stopped before those gates, and narrowed inside
the few it is let through.

### Authentication

- `authDeviceToken` (`internal/server/httpapi/auth_middleware.go:133-163`)
  dispatches on the `gst_` prefix before the device lookup, as it does for
  `gsi_` at `:138`. The new `authScopedToken` resolves the hash, refuses an
  expired token (`401 token_expired`), a missing or disabled user, and any
  request outside the admitted paths. It sets the user, an agent flag
  (as `:159` does) and a `scopedPrincipal{TokenID, RepoID, Scopes,
  Branches}`.
- The admitted paths, matched on the raw path as `integrationAPIRoutes` is
  (`integration_token_auth.go:123`): the git smart-HTTP routes, `GET`
  under `/api/v1/repos/`, and the `POST` routes in the table above. chi's
  route pattern is not known yet in a root middleware *(inferred from
  chi's design)*, so the fine checks happen per route.

### API

- **`resolveReadableRepo`** (`internal/server/httpapi/authz_middleware.go:80-110`)
  serves a scoped token only its own repo, compared by id; any other repo
  is a 404, as for a reader. This must be an explicit comparison. `authz`
  grants everything to a site admin (`internal/server/identity/authz/policy.go:35,47,57`),
  so a site admin's scoped token would read every repo if the check went
  through `authz`.
- **`requirePerm`** (`authz_middleware.go:121-137`): `PermRead` passes
  (after the user's own check). `PermWrite` and `PermAdmin` are refused
  with `403 token_scope`.
- **`requireWriteOrOwnLane`** (`internal/server/httpapi/lane_routes.go:33-60`)
  already resolves the stack a request acts on: from the URL
  (`urlBranchStack`, `:82`), the JSON body (`bodyStack`, `:93`, which
  already refuses a second spelling of the field, `:107`) or the review
  (`reviewStack`, `:64`). For a scoped token it requires the `push` scope,
  that the user can write, and that the key matches a branch pattern. Of
  the routes behind this gate, only create, description, abandon and
  retitle are admitted in v1; `/commits` (`routes.go:372`), rebase, split,
  reorder and ready stay refused.
- **`requireAdmin`** (`authz_middleware.go:162-175`) refuses any scoped
  principal, whatever `u.IsAdmin` says.
- **Routes that stay refused**, by the admitted-path list and again by
  their gates: land (`routes.go:386,399`), automerge (`:409`), PR merge
  (`:429`), review submit and LGTM (`:396,398,467-468`), comments and
  threads (`:461-465`), repo delete, patch, collaborators, mirror
  (`:332-351`), integrations and builders (`:313-314`), and the account
  routes `/me` and `/devices` (`:192-206`). Without the last, a scoped
  token could revoke every other credential of its account.

### Git

- **Admission.** `requirePush` (`internal/server/httpapi/git.go:118-127`)
  admits receive-pack for a scoped token with `push` whose user can write.
  A refusal is a `403` with a plain-text body, as `refusePush` does
  (`:129-148`), never a `401`: git would read a 401 as bad credentials and
  its helpers would erase the token.
- **Who pushed.** `gitTransportRequest` (`git.go:420-433`) carries only the
  actor's ULID and agent flag to the git side, which the local transport
  sets as `GITSTACK_PUSHER_ULID` and `GITSTACK_PUSHER_AGENT` for the hooks
  (`internal/server/gitserver/local/transport.go:88`,
  `internal/server/hooks/socket/hooksocket.go:157,162`). Add the token id
  to `gitserver.TransportRequest` (`internal/server/gitserver/transport.go:27`),
  pass it the same way as a third variable, `GITSTACK_PUSHER_TOKEN`, and
  read it into a new `PushAuthorization.TokenID`
  (`hooksocket.go:236`, `internal/server/gitserver/callbacks.go:77-114`).
- **Each ref.** `AuthorizePush` (`internal/server/gitcallbacks/gitcallbacks.go:194-212`)
  sends a push with a token id to a new `scopedPushAccess`, a sibling of
  `integrationPushAccess`, before `refAccess`. Its rule, per update:
  - parse the ref with `stackref.ParseRef` (`internal/stackref/stackref.go:168`),
    never by string prefix;
  - `refs/heads/<b>` and `refs/gitstack/branches/<b>/manifest`: allowed
    when `<b>` matches a pattern and is not the base branch; create, move,
    force-move and delete all allowed;
  - everything else refused: other branches, the base branch, tags, lanes
    (`refs/lanes/*`, `refs/gitstack/lanes/*`), notes, other
    `refs/gitstack/*` refs.

  It then runs `refAccess` (`internal/server/gitcallbacks/lanes.go:42`) for
  the user, so the block list and the writer rules still apply, and the
  plan gates after it as for any push.
- **Server stack operations** go through `AuthorizeStack` (`lanes.go:140`)
  with the actor's ULID only. The API gate above covers them; passing the
  token id there too is defense in depth, not needed for v1.

### Other paths

- **HTML pages** read only the session cookie
  (`ui/server/handlers_login.go:22-28`), so a bearer token cannot drive
  them.
- **CSRF** is skipped for non-cookie requests (`internal/server/httpapi/csrf.go:76`);
  harmless once the admitted paths are fixed.
- **The event stream** looks credentials up again (`events_access.go:84-96`)
  and will not resolve a `gst_` token, so a scoped token cannot open a
  stream. None of the job's commands is known to need one *(inferred;
  confirm in the integration test)*.

## Minting, listing, revoking

- **API.** `POST /api/v1/tokens` `{repo, scopes, branches, name,
  expires_in}` returns the plaintext once. `GET /api/v1/tokens` lists the
  caller's tokens (never the hash). `DELETE /api/v1/tokens/{id}` revokes at
  once. All need a signed-in user who can write the repo; a scoped token
  is refused on all three.
- **CLI.**
  ```
  gs token create --repo alice/dotfiles --push sync-upstream --expires 90d --name dotfiles-sync
  gs token list
  gs token revoke <id>
  ```
  `create` prints the token and the line to store it as `GS_TOKEN`.
- **Web.** A Tokens section in Settings beside Devices: create, list with
  last use, revoke. Repo settings lists the tokens that reach the repo, so
  a repo owner can see and revoke a writer's token there.
- **Audit.** `token.create`, `token.revoke` and `token.expired_use` rows,
  and the push log records the token id. Integration tokens set the
  pattern (`internal/server/httpapi/ci_connectors.go:530`,
  `gitcallbacks.go:727`).

## CLI

- **`GS_TOKEN` and `GS_SERVER` work unchanged**
  (`internal/gs/config/profile.go:395-427`), as do the per-run credential
  helper and the auth header gs adds for git (`cmd/gs/main.go:286,320`).
- **`gs clone`** reads `permission` from `GET /repos/{repo}` and takes the
  lane path on `"lane"` (`cmd/gs/commands_lane.go:104-149`). The server
  answers `"write"` for a token with `push`, `"read"` otherwise.
- **`gs whoami`** calls `/me` and `/devices`
  (`internal/gs/login/status.go:50,71`), both refused. Add
  `GET /api/v1/tokens/self`, which a scoped token may call, and have
  `whoami` show the token's repo, scopes, branches and expiry.
- **Errors.** `clierr.APICode` keeps a server's own code
  (`internal/gs/clierr/clierr.go:68`), so `token_scope` and `token_expired`
  reach the user as sent. Hints follow the `next:` form
  (`internal/gs/repostate/recovery_err.go:22`):
  ```
  gs: this token may push only sync-upstream on alice/dotfiles, not main
    next: push sync-upstream, or make a token that allows main: gs token create
  ```
  ```
  gs: this token expired on 2027-03-24
    next: make a new one: gs token create --repo alice/dotfiles --push sync-upstream
  ```
  Push refusals start with a machine tag, `gs-token-scope:`, as
  `gs-plan-readonly:` does (`gitcallbacks.go:335`), and `push.Diagnose`
  (`internal/gs/push/diagnose.go:36`) gets a case for it.

## Policy and authorship

A scoped token is an agent token in everything the agent rules read
(`docs/design/2026-12-08-agent-authored-reviews.md`):

- Reviews and patchsets made with it are authored by its user and
  recorded as an agent's (`pushed_by_agent`), so `r.agent` and
  `author.agent` are true for them.
- Under `lgtms(1, by = HUMANS, self = True)` the person behind the token
  can approve the review with their own credentials, as for any
  agent-written review, while no content patchset was pushed with a
  person's token.
- It cannot LGTM at all, so the agent LGTM refusals (`agent_own_review`,
  `person_lgtm`, `internal/server/httpapi/agent_lgtm_guard.go:21-22`) never
  come up for it; its LGTM routes are refused before them with
  `token_scope`.
- It cannot land, so `OWNERS_BYPASS` and `AGENTS_BYPASS`
  (`internal/server/review/policy/agent_bypass.go`) never apply to it,
  even when its user owns the repo. A person lands the review with their
  own credentials. When `land` is added as a scope later, it should be
  judged as an agent's land, `AGENTS_BYPASS` included.

## Risks

- **A new route fails open.** Every route not on the admitted list is
  refused by the middleware, and a test walks the whole route table
  (below) so a new route is refused until someone admits it on purpose.
- **Site admin inheritance.** A token of a site admin carries
  `u.IsAdmin`, which every `authz` check honors. Covered by the explicit
  repo comparison, the `requireAdmin` refusal and the admitted paths;
  tested directly.
- **Manifest and delete over git.** Covered by the per-ref rule, which
  judges the manifest ref and deletes, not only branch updates.
- **Branch names with `/`.** `path.Match`'s `*` does not cross `/`, and
  refs are parsed with `stackref`, so `sync-upstream/x` and its manifest
  match only a pattern that names them.
- **Pushing into an armed automerge.** If someone arms automerge on the
  token's review, a later push changes the review under it. Automerge is
  pinned to the review tips and a stale tip disarms it
  (`internal/server/httpapi/automerge_pin.go:19-40`). Whether every way of
  arming pins is not verified.
- **Hook environment.** The token id must reach pre-receive only through
  the environment the server sets, never from push options or anything
  else the client sends.
- **The secret itself.** A scoped token in a CI secret can still be read
  by any workflow that can read the secret. Scope limits what a leak can
  do. On GitHub, keeping the secret in an environment that only the
  default branch may use narrows who can read it *(inferred from GitHub's
  environment rules)*.

## Open questions

1. Default and maximum expiry, and whether an email warns before a token
   expires (the transactional email outbox exists).
2. Branch delete: always allowed for a matching branch, or only when the
   branch has no open review?
3. `read` breadth: the whole repo (proposed), or only the base branch and
   the token's branches? Hiding refs from upload-pack is more work.
4. May an agent device token mint a scoped token, or only a person's
   session or non-agent token?
5. On an org's repo, should a writer's new token need an owner's
   approval, or is listing it in repo settings enough?
6. Should the token's minter be able to choose a non-agent token later?

## Decided during the build

**The open questions.**

1. Expiry is required: 90 days by default, from one hour to 365 days. No
   email before a token expires.
2. A token may delete any branch its patterns match, open review or not.
3. `read` covers the whole repo.
4. Any signed-in credential that is not a scoped token may mint one: a
   session, a device token or an agent device token. A scoped token may
   not mint, list or revoke tokens.
5. A writer's token on an org repo needs no owner's approval. Repo
   settings lists every token that reaches the repo, and its admins may
   revoke them.
6. Every token is an agent's. There is no non-agent choice.

**Refused that the design did not name.**

- **Resolving threads.** A manifest pushed with a token may not carry
  `resolves`. The design refused the thread routes, but a manifest push
  resolved threads through git. For every pusher, a push now resolves only
  threads on reviews in the stack it pushes. Lane contributors could
  resolve any thread in a repo the same way before.
- **Another base.** A token's stack lands only into the repo's default
  branch, through the API (`base` on create) and through git (a manifest's
  base).
- **Site-admin and owner standing.** A site admin's token gets no admin
  bypass: plan gates, sync quota, push size and the API rate limit apply.
  A repo owner's token abandons only reviews its user wrote. On
  `/vouch?user=`, a token is answered as a non-admin.
- **The event stream** is refused by the admitted-path list. It would
  have opened until its first recheck.
- **Address shape.** Git requests are recognized by the whole path
  (`/<ns>/<name>.git/...`, as chi routes it), not a suffix, and an encoded
  `/` is refused before the repo's name. Integration tokens use the same
  classifiers.
- **Review rows with no branch** may not appear in a token's manifest.
- **Server-built pushes** (the commits API, tag creation) carry the token
  id, so the per-ref rule judges them too if those routes are admitted
  later.

**Revocation.** Admin sign-out, account recovery and the "Sign out every
device and token" box on removing a sign-in method revoke the user's
scoped tokens. `gs logout` does not: it signs out one machine, and a CI
secret is not on it.

**Allowed on purpose.**

- A token's manifest may name issues in `fixes`, and a land that
  completes the stack closes them, as for any writer.
- A pattern such as `release/*` may push a branch that other stacks land
  into. Only the repo's default branch is protected, as for writers.

**Errors and records.**

- An expired, revoked or unknown token on git gets a `403` whose body
  starts `gs-token-scope:`, so git shows the reason instead of
  "Authentication failed". The API keeps `401 token_expired` and a plain
  `401`.
- Token use is recorded in the audit log (`token.create`, `token.revoke`,
  `token.push` with every ref update, `token.expired_use` at most hourly),
  not in the push records.
- Token names may not hold control characters. `GET /api/v1/tokens/self`
  leaves out the last-use IP, which the owner's list shows.
- Device tokens are drawn again if they start with `gst_` or `gsi_`.

**Billing.** A token is not a member. It acts as its user, so it adds no
private-repo collaborator and no org seat.

## Size

Counted from the code:

- **Server.** One migration and its sqlc queries; a new
  `internal/server/identity/scopedtokens` package (store, spec
  validation, branch matching); in `httpapi`: `auth_middleware.go`, a new
  `scoped_token_auth.go`, `authz_middleware.go`, `lane_routes.go`,
  `git.go`, `handleRepoGet`'s permission, and the token routes and
  handlers; on the git side: `gitserver/transport.go`,
  `gitserver/callbacks.go`, `hooks/socket/hooksocket.go`, the
  `gitserver/local` transport environment, and a new
  `gitcallbacks/scoped_push.go`; graft wiring for the store; audit rows.
- **UI.** A Settings section (templ, handler, routes) and the repo
  settings list.
- **CLI.** `cmd/gs` token commands and their package, `diagnose.go`, the
  review client's hints, `whoami`.
- **Docs.** A docs page on tokens for CI, the agent skill
  (`internal/gs/skill/gitstack.md`), a changelog entry.

About 25 to 35 files.

## Tests

Existing ones to extend or copy:

- `internal/server/httpapi/integration_token_auth_test.go`
  (`TestFetchTokenClonesItsRepoOnly`, `TestFetchTokenRefusedOutsideGitFetch`,
  `TestTokenScopesOnTheAPI`);
- `internal/server/gitcallbacks/integration_push_test.go`
  (`TestIntegrationRefRule`, a table of ref updates);
- `internal/server/httpapi/agent_token_test.go`
  (`TestAgentTokenStampsClientKind`);
- `internal/server/httpapi/authz_middleware_test.go`;
- the `devices` store contract test, as the model for the new store's.

New:

- **A route-table walk** (`chi.Walk`) that sends each route a scoped
  token's request and requires a refusal unless the route is on the
  admitted list. This is the guard against new routes.
- **The ref rule as a table**: matching branch create, move, force-move,
  delete; its manifest; the base branch; another branch; tags; lanes;
  other `refs/gitstack/*`; a branch with `/`.
- **An integration test** of the whole job with a scoped token: clone,
  list, create a review, push a patchset, sync, clean up.
- **Refusals**: land, LGTM, push the base branch and another branch,
  another repo (404), settings, `/me`, `/devices`, the event stream.
- **Lifecycle**: expiry, immediate revocation, a renamed repo, the user
  losing write, a site admin's token staying inside its repo.
- **CLI**: `diagnose.go` on a `gs-token-scope:` refusal; `whoami` with a
  scoped token.

## Prior art

- **GitHub fine-grained personal access tokens**: chosen repos, required
  expiry, last use shown. Worth copying. Their permission matrix is large
  and has no branch limit; branch limits live in rulesets.
- **Deploy keys**: one repo, read or read-write, but every branch and no
  expiry, the gap this design closes.
- **GitLab project access tokens**: one project, a role, required expiry,
  but a bot user per token. Reviews here need a person as author, so this
  design keeps the maker as the actor.
