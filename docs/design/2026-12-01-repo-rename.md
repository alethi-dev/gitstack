# Repo rename and read-only archive

## Status

Approved 2026-12-02, with Joel's answers to the six open questions under
[Limits and answered questions](#limits-and-answered-questions). Being
built as the stack below.

## Overview

GitStack cannot rename a repo, and it cannot freeze one. GitHub can do
both, people expect them, and we need them ourselves: an owner wants to
start a fresh repo under the old name and keep the old one, read-only,
under a new name.

This plan adds two settings to a repo. **Rename** changes its name within
its namespace. Everything the repo owns (commits, reviews and their
threads, issues, CI history, checks, grants, settings, the GitHub link)
stays with it, because almost all of it is stored under the repo's
permanent id, not its name. The old name keeps working as a redirect, as
on GitHub, until someone creates a repo with that name; from then on the
old name means the new repo. **Archive** makes a repo read-only: it can
be read, cloned, fetched and exported, and nothing can change it until an
owner unarchives it.

Three smaller pieces make "a new repo under the old name" safe. A new
repo can start its review numbers at a chosen value (R5000), so old
`Reviewed-on` links never land on an unrelated review. A push from an old
clone into a repo that took over a renamed repo's name is refused when
its history shares nothing with the new repo's. And `gs` can re-point a
clone at a renamed repo.

## How a repo is named today

A repo is one row in the app table `repos`
(`internal/server/db/migrations/00001_app_baseline.sql:59-84`), with two
identities:

- **The name**, `(namespace, name)`, the primary key. URLs, clone URLs
  (`internal/gs/clone/clone.go:22`), the API's `/repos/{ns}/{name}` and
  gs's idea of "this repo" (parsed from the origin URL,
  `internal/gs/repoutil/repoutil.go:21`) all use it.
- **The id**, `repos.id`, a ULID minted at create and never changed
  (`internal/server/repos/registry/repos.go:43-47`, unique index at
  baseline:84). The git side places the repo by it alone
  (`internal/server/gitserver/repoid.go:7-18`), and a repo deleted and
  created again under the same name gets a new one.

Everything the repo owns is keyed one of three ways:

1. **By id**: follows a rename with no work.
2. **By name, through a foreign key that cascades**: follows a rename in
   the statement that renames the row.
3. **By name, with nothing tying it to the row**: in-memory state, the
   name stamped into review records, lookups that turn a name back into a
   repo, and URLs. This is the work.

No rename path exists: `internal/server/db/queries/repos.sql` has no
update of `namespace` or `name`, and the scale-out design left it as "a
row update" with one catch, the name inside review records
(`docs/design/2026-09-30-scale-out.md:133-140`). Nothing is archived
either; the only "archived" in the code is GitHub's flag in the import
listing (`internal/server/githubapp/installation_repos.go:38`).

## What a rename touches

### Follows by id (test only)

- **Git data.** Cache folders are `core/cache/<repo id>.git`
  (`docs/operations/storage.md:64`); bucket packs are
  `repos/<repo id>/packs/` (`internal/storage/repocache/pack.go:36-39`),
  and the only other bucket object is the binding marker
  (`internal/storage/repocache/binding.go:384`). The ref store tables and
  the repo lease key on the id
  (`internal/server/repos/repolock/repolock.go:28-46`). Nothing in storage
  moves.
- **Review data tables.** All key on the repo id
  (`internal/server/review/reviewdb/migrations/00001_review_tables.sql:1-9`),
  including the review counter. The name inside each record is the
  exception, below.
- **App tables with `REFERENCES repos (id)`:** `checks` (00017),
  `integrations` (CI connectors and issue trackers, 00018),
  `ci_build_requests` (00019), `issue_links`, `issue_closes` (00024),
  `lane_ci_approvals` (00026), GitStack `issues` with their comments,
  labels, assignees, events and subscriptions (00028-00031),
  `namespace_pins` (baseline:598); and, with the id but no foreign key,
  `user_activity_days`, `repo_commit_index`, `server_commits`.
- **Live event topics** (`internal/server/events/eventbus.go:218-240`).
- **Inbound GitHub webhooks**, routed by GitHub's numeric repo id
  (`internal/server/httpapi/wiring.go:492-510`).
- **Code search and file caches**, keyed by the id path
  (`internal/codesearch/catfile.go:123`, `internal/server/repos/gitfile/gitfile.go:49-57`).

### Follows by cascade (one statement)

Every table that references `repos (namespace, name)` does so with
`ON UPDATE CASCADE ON DELETE CASCADE`: `repo_grants`, `repo_mirror_refs`,
`repo_blocks`, `cla_agreements`, `hidden_comments`, `stack_automerge`,
`land_reds`, `land_red_commits`, `reverted_reviews`, `gh_issues`,
`gh_issue_comments`, `gh_checks`, `gh_pull_requests`, `gh_pr_reviews`,
`gh_pr_review_comments` (baseline:150-667) and `repo_icons`
(`00037_repo_identity.sql:22`). `repo_sizes` has no foreign key, but a
trigger moves its row on `UPDATE OF namespace, name` (baseline:448-465).
The statement-level `entity_cache_bump` triggers on `repos` and
`repo_grants` drop the entity cache's copies on every server
(baseline:685-706, `internal/server/entitycache/invalidation_test.go:477`).

So the app-table part of a rename is one
`UPDATE repos SET name = $new WHERE id = $id`. Grants, CLA agreements,
blocks and the GitHub issue and PR copies all stay with the renamed repo,
and a new repo under the old name starts with none of them.

### Keyed by name: must be handled

**1. The name inside review records.** Each record stores the name it
was written under (`store.Review.Repo`,
`internal/server/review/store/reviewstore.go:62`, kept in the jsonb
`reviews.record`). This is more than a label:

- `Filter.Repo` is matched in SQL as `record->>'repo' = $4`
  (`internal/server/review/reviewdb/records.go:413`), and 21 call sites
  pass the current name, among them the land and stack core
  (`OpenStackRecords`, `internal/server/review/store/stack.go:41`, used by
  `internal/server/gitserver/local/land.go`, `restack.go`, `carve.go`),
  review lists (`internal/server/httpapi/reviews_list.go:89`), revert,
  auto-revert, issue closes and the history pages. After a rename, every
  review not touched since would drop out of these reads: open stacks
  could not land.
- `effectiveReviewRepoRecord`
  (`internal/server/review/aggregate/capabilities.go:617-626`) turns the
  stored name back into a repo to compute every capability and the
  landing policy on a review page. After a rename it finds nothing; after
  the name is reused it finds the **new** repo and applies its grants.
- The history jump refuses a record whose name differs
  (`ui/server/history_jump.go:90`); PR avatars look up by it
  (`ui/server/history_data.go:231`).
- Today only a new patchset re-stamps a record
  (`internal/server/hooks/socket/catchup.go:385`), and repair stamps only
  records with no name and skips mismatched ones
  (`internal/server/gitserver/local/repair.go:244`).

**Recommendation: rewrite the stored name as part of the rename**, in
the review database, in one statement:
`UPDATE reviews SET record = jsonb_set(record, '{repo}', to_jsonb($new)) WHERE repo_id = $id`,
and bump `review_repos.records_version` so cached pages refresh. That
fixes all 21 filter sites and the UI checks without touching them, and it
matches what the code already assumes (that the stored name is the
current one). Change repair to re-stamp mismatched records instead of
skipping them, so a rename interrupted between its two databases writes
is finished by `repair`. Separately, switch `effectiveReviewRepoRecord`
to the repo record the caller already resolved by id: a lookup by a
stored name should never decide permissions.

One read wants the old name: `namesReview`
(`internal/server/review/landing/rebasebase.go:111-127`) checks that a
rebase-landed commit's `Reviewed-on` trailer names the review, and old
trailers carry the old name. Since rename stays in one namespace, compare
the namespace and the `/reviews/<id>` end and accept any repo name in
between; the commits were already matched to the review by id.

**2. App lookups that turn a `RepoID` back into a repo by name.** The
git side places repos by id, but the app's callbacks resolve the
`RepoID` they are handed with `Repos.Get(ns, name)`
(`internal/server/gitcallbacks/gitcallbacks.go:329-337` and about a dozen
direct calls: `AuthorizePush`, `automerge.go:25`, `land.go:45`,
`lanes.go:141`, `pullrequests.go:184`, `reposize.go:18`,
`internal/server/httpapi/land_gate.go:37`). A `RepoID` built before the
rename and used after it carries the old name:

- a queued mirror push asks for credentials by name
  (`internal/server/gitcallbacks/mirror.go:25-44`). After the old name is
  reused it gets the **new** repo's GitHub remote, so a stale push of the
  archive could reach the new repo's GitHub repository;
- a push recovered after a crash replays with the name it was received
  under (`internal/storage/repocache/commitstep.go:136-140`,
  `internal/server/hooks/socket/replay.go:45-49`);
- a size report that flushes late writes an orphan `repo_sizes` row under
  the old name (`internal/server/gitserver/local/sizes.go:162-208`).

**Recommendation: the app resolves a `RepoID` by its id** (a new
`registry.ByID`, one query on the unique index), using the name only as
a label. One helper plus its call sites, and the whole class goes away,
including the reuse hazards. Size reports record under the id's current
name the same way.

**3. In-memory state keyed by name.**

| State | Where | After a rename | Handle |
|---|---|---|---|
| Mirror push queues, lease bases, queued-push snapshots | `internal/server/githubapp/mirror.go:129, 268, 790-844` | old queue leaks; two drains may push the same refs | `ForgetRepo(old)`, re-enqueue under the new name |
| Mirror pending-push markers, `"ns/name ref"`, 15 min | `githubapp/mirror.go:203-213` | a land may answer `mirror_stale` | drop with the queue |
| Storage usage counter, 30 s | `internal/server/account/storage/storage.go:78, 328`; two instances (`httpapi/server.go:624`, `gitcallbacks.go:180`) | re-measures | `Invalidate(old)` on both |
| Auto-revert watcher slots | `internal/server/autorevert/watcher.go:161, 199-222` | old slot leaks; pending SHAs dropped until `Sweep` | move the slot key to the id |
| CI dispatch stores, 10-20 min | `StartKey`, `internal/server/connect/githubactions/githubactions.go:60`; `internal/server/httpapi/checks_dispatch.go:34-67` | a run may be dispatched twice | key on the id |
| SSE access re-check | `internal/server/httpapi/events_access.go:114-117` | open streams end; the browser reconnects to the old URL | redirect (decision 2) |
| Git governors, reconcile schedule | `httpapi/git_governor.go:77`, `httpapi/reconcile_poll.go:268` | brief double cap, backoff reset | none: self-heal |

Nothing in the push hooks is keyed by name beyond the `GITSTACK_REPO_NAME`
variable (covered by 2). With more than one server, each process holds
its own copy of these, so the rename's forget step runs on the repo event
the rename publishes, which the cross-server bridge delivers
(`internal/server/events/bridge.go`).

**4. URLs and copies of the name.** The `Reviewed-on` trailer
(`internal/server/httpapi/reviews_land.go:641-646`), the webhook
connector's `repo` and `clone_url`
(`internal/server/connect/webhook/webhook.go:177-179`), Buildkite's
`GITSTACK_REPO` (`internal/server/connect/buildkite/buildkite.go:416`),
the HTTP tracker (`internal/server/connect/httptracker/httptracker.go:380`),
share cards (`ui/server/og_cards.go:51`, versioned by name, so a rename
is a new URL), emails already rendered, and links in comments, issues and
posts. New copies carry the new name at once; old ones are what redirects
are for.

**5. Name-keyed tables with no foreign key.** `import_batch_items`
(import history; its backfill looks results up by name,
`internal/server/importbatch/worker.go:295`: a renamed result is
reported missing, acceptable), `admin_audit.target_id` (free text,
history), `sync_usage` and the billing tables (namespace only, unaffected).

**6. Outbound GitHub calls**, under [decision 3](#3-the-github-link).

## Decisions

### 1. Who, and where

**Who.** Rename, archive and unarchive need `PermAdmin`, as delete and
visibility do (`internal/server/httpapi/routes.go:328-329`): site admins,
the repo's recorded owner, owner-collaborators, and org owners and admins
(`authz.CanAdmin`, `internal/server/identity/authz/policy.go:53-59`).
Reason: both are less destructive than delete, which these people can
already do, and one rule is easier to explain than two.

**Same namespace only.** Moving between namespaces is the same row update
mechanically, but it is not free: the namespace decides the plan and its
storage and member limits (`internal/server/billing`), org default access
and org-member writes (`authz.CanWrite`), `sync_usage`, the GitHub App
installation, and the `connections` integrations hang from. Each needs a
rule for "a repo arrives". Recommendation: rename within the namespace
only; transfer is a later design.

**Surfaces.** All four call one server operation.

- **HTTP API.** Extend `PATCH /api/v1/repos/{ns}/{name}`
  (`handleRepoSetVisibility`, `internal/server/httpapi/repos_handlers.go:276`),
  which takes `visibility` today, with `name` and `archived`, one field
  per request. A rename answers the repo envelope under the new name.
- **gs.** `gs repo rename <new-name> [ns/name]`, `gs repo archive
  [ns/name]`, `gs repo unarchive [ns/name]`, shaped like `gs repo
  visibility` (`cmd/gs/commands_repo_visibility.go`): a confirmation
  prompt unless `--force`. Run in a clone of the repo, `gs repo rename`
  also re-points `origin` (decision 6).
- **Repo settings.** The Danger zone
  (`ui/views/repo_settings.templ:429-451`) holds only Delete repository.
  Add **Rename repository** (a name field; the confirm dialog says the
  old name redirects until someone reuses it) and **Archive repository**
  or **Unarchive repository**, above Delete, in the same `danger` button
  and confirm-dialog pattern.
- **gsadmin.** `gsadmin repo rename <ns>/<name> <new-name>` and `gsadmin
  repo archive|unarchive <ns>/<name>`, beside `gsadmin repo delete` and
  `visibility` (`cmd/gsadmin/commands_write.go:188-240`), calling the
  same PATCH with the admin token; rename takes `--yes <ns>/<name>`.

**Audit.** Unlike visibility, which is audited only when a site admin
acts (`auditIfAdmin`, `internal/server/httpapi/admin_mutate_repos.go:17-21`),
record every rename and archive in `admin_audit`, targeting the repo
**id**, with `{from, to}` or `{archived}`. A rename is the change that
makes old links mean something else; it should always leave a trace.

### The rename, step by step

1. Validate the new name (`repo.Validate`,
   `internal/server/repos/repo/repo.go:36`); refuse `name_taken` (409) if
   a repo holds it. A redirect row holding it does not block.
2. Take the repo's write lease, so no push, land or stack operation is in
   flight. App code cannot hold a lease (AGENTS.md, Git Access Boundary),
   so this is a new git-side operation, `Lifecycle.RenameRepo(ctx, repo,
   newName)`. It takes the lease and calls back into the app through a
   new `Callbacks.CommitRename` for steps 3-5. The git side has no
   name-keyed state of its own to clear. Refuse `repo_busy` while the repo
   has unreplayed pushes (`repo_push_pending`), so no push replays with
   the old name.
3. In the review database: re-stamp the records and bump
   `records_version`.
4. In the app database, one transaction: `UPDATE repos SET name`; insert
   a redirect row for the old name; take over any redirect row for the
   new name.
5. Publish a repo event. Every server drops the name-keyed in-memory
   state on it, and open pages reload.
6. Audit and answer.

Archive and unarchive are the same shape with step 4 setting
`archived_at` and no steps 3 or 5's forgetting: the lease makes sure
nothing that started before the archive finishes after it.

### 2. Redirects

**Recommendation: do what GitHub does.** The old name redirects to the
renamed repo for pages, the API and git, until a repo is created at (or
renamed to) the old name. Then the new repo wins and the redirect stops
in the same transaction.

- **Where.** Per-repo requests resolve their repo in two places:
  `resolveReadableRepo` for the API and git
  (`internal/server/httpapi/authz_middleware.go:69-87`, under `repoCtx`
  and `gitRepoCtx`) and `gateRepoRead` for pages (`ui/server/gate.go:28-47`).
  On a miss, both look up the redirect, check the caller can read the
  target, and redirect. A caller who cannot read it gets today's
  not-found answer, so a redirect never reveals a private repo.
  `gateRepoRead` already does this for a wrong-case name
  (`canonicalRepoURL`, `ui/server/canonical_case.go:24-54`).
- **Status codes.** Temporary everywhere, because the redirect ends when
  the name is reused and browsers keep a 301: **302** for pages (as the
  case redirect does), **307** for the API, which keeps the method and
  body (gs sends a replayable body, `internal/gs/reviewclient/client.go:79`,
  so Go's client follows it), and **302** on git's `info/refs`. Git
  follows a redirect on that first request and uses the new base for the
  rest of the clone, fetch or push (`http.followRedirects=initial`, the
  default), printing `warning: redirecting to ...`.
- **gs.** Redirected answers carry `X-GS-Repo-Moved: <ns>/<new>`. gs
  prints once per command: `acme/web is now acme/web-archive` and
  `next: gs remote set-url origin <clone url>`.
- **Chains.** A redirect row points at an id, not a name: A to B to C
  leaves two rows that both point at the repo.
- **Delete.** Redirect rows go with the repo (`ON DELETE CASCADE`).

### 3. The GitHub link

A GitStack rename does **not** touch GitHub. The link keeps
`gh_repo_id`, `gh_installation_id`, `gh_owner` and `gh_repo`: the GitHub
repository did not change. Inbound webhooks route by id and keep
arriving.

The risk is a rename on GitHub. Every outbound REST call and the mirror
push URL use the link's stored owner and name, never the numeric id
(`internal/server/githubapp/provider.go:1521-1555, 1955-2621`,
`actions.go:205-391`, `protection.go:282-381`, `stats.go:31`). GitHub
redirects the old name until someone creates a repository there; then
GitStack's calls by name reach the new repository. Installation tokens
are scoped to the stored repo id (`repository_ids`,
`provider.go:1725-1781, 1925-1930`), so such a call should fail rather
than act. That scoping is the only guard and it is unproven; the
rehearsal must show it. Two gaps: a link with `gh_repo_id = 0` gets an
unscoped mirror token (`provider.go:1530-1534`), and PR fork detection
compares GitHub full names (`internal/server/githubinbound/domain.go:149-151`),
so every PR looks like a fork until the link is updated.

**Recommendation: keep the link's name current from GitHub's id.**

- **Handle GitHub's `repository` event**, actions `renamed` and
  `transferred`: find the repo by `repository.id` as every other event
  does, and set `gh_owner`/`gh_repo` from `repository.full_name`. Today
  the receiver drops it (`internal/server/githubinbound/receiver.go:499-500`)
  and the App does not subscribe to it
  (`internal/server/githubapp/manifest.go:37-44`,
  `docs/operations/github-app.md:116-133`). It needs only `metadata:read`,
  which the App has: a subscription change in the App's settings, and the
  manifest for new installs.
- **Repair from the poll.** Deliveries get lost, and the reconcile poll
  does not recover `repository` events
  (`docs/design/2026-10-30-app-tables-to-postgres.md:545-557`). The repo
  stats read (`stats.go:31`) runs periodically; switch it to
  `GET /repositories/{id}` and update the name when `full_name` changed.
- **A gsadmin verb for the manual case.** `gsadmin repo github-link
  <ns>/<name> --owner <o> --repo <r>` over the existing
  `PUT /api/v1/admin/repos/{ns}/{name}/github-link`
  (`internal/server/httpapi/admin_mutate_repos.go:60-125`, no gsadmin
  command today). The endpoint replaces the whole link and never asks
  GitHub; the verb reads the link first and sends it back with only the
  name changed, and the endpoint gains a check that the id and name agree
  on GitHub.
- **Refuse to rename a repo whose link has no id**
  (`github_link_unpinned`, with the fix: `gs repo resync-github`), so the
  token scoping always holds for a renamed repo.

Not in this plan: renaming the GitHub repository from GitStack. The App
has `administration:write`, so it could, but that reaches into another
system; the owner renames on GitHub and the event follows.

### 4. Read-only archive

**What it refuses.** Every write to the repo's content and discussion:

- git push for everyone: writers, lane contributors, integrations and
  site admins (unlike the plan read-only gate, which lanes and admins
  skip, `internal/server/httpapi/git.go:48-60`,
  `internal/server/gitcallbacks/gitcallbacks.go:207-215`);
- API commits and tags (`gs repo commit`, `gs tag`);
- stack operations: review create, carve, split, fold, reorder, retitle,
  abandon, rebase, reviewers, stack descriptions;
- lands of every kind (user, automerge, auto-revert) and revert;
- comments, replies, resolves, LGTMs, hides;
- GitStack issue create, edit, comment, close; GitHub issue and PR
  write-back;
- CI: dispatch, run, re-run, cancel, lane CI approval;
- mirror pushes to GitHub, pulls from it (`gs repo pull-github`, resync,
  webhook branch and tag sync), prune and restore-main.

**What still works.** Every read: pages, API GETs, clone, fetch,
`gs repo cat/ls/search/log/get`, export. The repo's own settings:
unarchive, rename, visibility, delete, grants, blocks, profile, and
removing the GitHub mirror. Inbound GitHub webhooks keep updating the
local copies of GitHub issues, PRs and checks: they mirror GitHub's
state, and refusing them only makes the copy stale.

**Where it is enforced.** No single write gate exists today: roughly 60
write handlers sit behind `requirePerm` with mixed perms (comments and
issues are `PermRead` routes), plus git-side callbacks and background
jobs. Archive is enforced at the few points they all pass, and fails
closed:

1. **API.** In `repoCtx` (`internal/server/httpapi/authz_middleware.go:18-27`):
   an archived repo refuses every method but GET and HEAD under
   `/api/v1/repos/{ns}/{name}/`, except an explicit allowlist (PATCH and
   DELETE of the repo, collaborators, blocks, profile, mirror removal). A
   new write route is refused until someone allowlists it.
2. **Pages.** The same rule on the web routes under `/{ns}/{name}/`
   (`ui/server/routes.go`), allowlisting settings; `gateRepoWrite`
   (`ui/server/gate.go:63-89`) refuses too.
3. **Git side.** `RepoPolicy` (`internal/server/gitserver/callbacks.go:116-121`)
   gains `Archived`; `AuthorizePush`, `AuthorizeStack` and `ApproveLand`
   refuse on it first, before the lane and admin branches. That covers
   receive-pack, server-built pushes (API commits, tags), stack
   operations and every land, including automerge and auto-revert, which
   have no HTTP request. The transport also refuses receive-pack at
   `info/refs`, so git fails before it sends a pack.
4. **Background jobs skip archived repos:** mirror enqueue
   (`internal/server/githubapp/mirror.go:307`), automerge evaluation
   (`internal/server/httpapi/automerge_eval.go`), the auto-revert watcher,
   CI dispatch (`internal/server/review/cirun`, `internal/server/cievents`),
   inbound branch sync (`admitInboundFetch`, `internal/server/httpapi/wiring.go:631`),
   and the reconcile poll's branch sync.
5. **Display.** `computeCapabilities`
   (`internal/server/review/aggregate/capabilities.go:239-470`) derives
   every `Can*` from `canWrite`; on an archived repo it is false, so
   review pages and `gs stack` offer nothing that would be refused.

Archive does not change `authz`: it is a state of the repo, not a
permission, and settings still need `CanAdmin` on an archived repo.

**Errors.** One stable code, `repo_archived`, HTTP 409, in the standard
envelope (`internal/server/httpapi/server.go:866-913`, listed in
`docs/api/error-codes.md`). Git gets the pre-receive verdict text with a
machine tag, `gs-repo-archived:`, as the plan gate does
(`gitcallbacks.go:246-248`), and the transport's `info/refs` refusal
carries the same line. gs maps both, as it maps `plan_read_only`
(`internal/gs/push/diagnose.go:62-83`):

```
$ gs push
gs: acme/web-archive is archived, so it is read-only
  next: gs repo unarchive acme/web-archive   (repo owners)
```

and `--json` gives `{"error":{"code":"repo_archived","message":...,"hint":"gs repo unarchive acme/web-archive"}}`.

**In the UI.** A banner on every repo page, in the slot the billing
banner uses (`ui/server/billing_banner.go:123-139`): "This repository is
archived. It is read-only.", with Unarchive for admins. An `archived` tag
beside the visibility tag in the repo header and the settings rail head
(`ui/views/repo_settings.templ:190-193`), and in repo lists.

**Visibility.** Independent. An archived repo may be public or private,
and its visibility can change while archived (making it private still
drops lanes, `repos_handlers.go:324-358`). Archiving never changes
visibility; our own case is two steps, archive then private.

**Billing.** An archived repo still counts toward its namespace's
storage and repo count. Changing that is a pricing decision.

### 5. First review number for a new repo

**Recommendation: yes, in this plan; it is small.** An owner or site
admin sets the first review number of a repo that has no reviews yet:

- `gs repo create <name> --first-review 5000` (a field on
  `POST /api/v1/repos`), so the repo never exists without it; and
  `PATCH /api/v1/repos/{ns}/{name}` `{"first_review": 5000}` while the
  repo has no reviews, refused `repo_has_reviews` after.
- It raises `review_repos.next_review` to 4999. The counter only goes up,
  and allocation is past both the counter and every record
  (`internal/server/review/reviewdb/bookkeeping.go:154-176`);
  `raiseCounters` (`internal/server/review/reviewdb/repoadmin.go:58-73`,
  behind the operator's `gitstack-server reviews raise-counters`) is the
  same raise. No schema change.

Reason: old commits, posts and issues carry `Reviewed-on:
<host>/<ns>/<name>/reviews/R123`. Once the name is reused, R123 on the new
repo would be an unrelated review. Starting above the old repo's highest
number makes R123 a clean not-found there instead.

Optional: on a repo that took over a renamed repo's name, a missing
review below its first number could say so and link to the renamed repo
for readers who can see it. Cheap with the redirect history below, not
needed.

### 6. Old clones

After a rename, old clones keep working through the redirect. After the
old name is reused they point at the new repo, and a `gs push` from one
goes there (and, through the mirror, to its GitHub repository).

**Recommendation: a narrow server guard and a gs re-point, both in.**

- **Server guard.** On a repo created at a name a renamed repo used to
  have, refuse a push that creates a branch whose tip shares no history
  with the default branch, with `unrelated_history` and a message naming
  where the old repo went ("this name belonged to the repo now at ns/new;
  your clone may still point here"). It runs in `AuthorizePush`, costs one
  merge-base per new branch, and only on such repos, so ordinary repos and
  their orphan branches never see it. To know which repos took over a
  name, the redirect row is kept on reuse and marked `taken_by = <new
  repo id>`; it stops redirecting at that moment. Reason: it catches raw
  git and older gs builds, which nothing client-side can, in exactly the
  case we have (a fresh repo with its own root commit). It does not catch
  a new repo seeded from the old history; the redirect warning does
  before the reuse.
- **gs re-point.** `gs remote set-url <name> <url>` joins the allowed
  forms of `gs remote` (`cmd/gs/passthrough.go:66-130`, read-only today):
  it rewrites the remote URL in `.git/config` and never touches a commit,
  ref or manifest. `gs repo rename` in a clone of the repo re-points
  `origin` itself, and the redirect warning prints the command for every
  other clone.
- **Later: pin the repo id in the clone.** gs could record the id at
  clone and send it with each request, so the server refuses a clone made
  from a different repo. Precise, but it only covers clones a new gs
  touched before the rename.

### 7. Migration and rollout

**Schema.** One app migration:

- `repos.archived_at text NOT NULL DEFAULT ''` and
  `repos.archived_by text NOT NULL DEFAULT ''` (text timestamps, like the
  table's other columns), read with the row, so the entity cache and
  every gate see the flag with no extra query.
- `repo_redirects (namespace, name, repo_id, created_at, taken_by)`,
  primary key `(namespace, name)`,
  `repo_id REFERENCES repos (id) ON DELETE CASCADE`; `taken_by` is empty
  while the row redirects.

Both are additions with defaults, so a build from before the migration
runs beside it. No review-data migration: the record re-stamp is a data
write at rename time, and the first review number uses the existing
counter.

**Size**, counted from the code:

| Area | Changes |
|---|---|
| Schema and registry | 1 migration (2 columns, 1 table); about 6 queries; `registry` gains `Rename`, `SetArchived`, redirect lookup and take-over, `ByID` |
| Git side | 1 lifecycle operation, 1 callback, `RepoPolicy.Archived` checked in 3 callbacks, repair re-stamps mismatched records |
| Review data | 1 re-stamp statement; `effectiveReviewRepoRecord` (2 callers) and `namesReview` (1) |
| RepoID by id | 1 helper in `gitcallbacks` plus about 12 call sites; mirror credentials and PR remote; size reports |
| In-memory state | 4 stores forgotten or re-keyed on the rename event |
| Redirects | 2 resolution points, 1 response header |
| Archive | 2 route guards (API, web), 1 transport check, 5 background skips, capabilities, banner, tag |
| GitHub | 1 event handler, the stats poll on the id endpoint, 1 gsadmin verb, 1 endpoint check |
| gs | 3 `gs repo` verbs, `--first-review`, `gs remote set-url`, 3 error diagnoses, skill and help |
| UI | 2 Danger zone rows, banner, tag |

**Tests.**

- Integration (`test/integration`): rename, then push, land an open
  stack, review page capabilities, history, issue, comment, CI request,
  mirror push; clone, fetch and push through the old name; recreate the
  old name and check: a fresh id, none of the old repo's rows, the
  redirect stopped, an old clone's push refused `unrelated_history`, a
  stale queued mirror push not reaching the new repo, the archive's
  review pages not showing the new repo's grants. Archive: one table
  test over every registered write route (so a new route that is neither
  refused nor allowlisted fails the test), plus reads, clone and
  settings still working. First review number.
- Unit: redirect resolution (caller can and cannot read the target),
  `namesReview` across a rename, the `repository` event, repair
  re-stamping.
- Browser e2e: Danger zone rename and archive, the banner.
- Sandbox drive: a repo with a stack, a thread, an issue and the local
  GitHub stand-in mirror; rename; push from the old clone; reuse the
  name; push from the old clone again (refused); `gs remote set-url`;
  archive, then try every gs write verb.

**Rehearsal before using it on a real repo.** On a throwaway repo on the
target server with a real GitHub mirror: a few commits, a review with a
thread, a GitStack issue, a GitHub issue. Rename it on GitHub and check
the link followed. Rename and archive it on GitStack; check reviews,
threads and both kinds of issue are intact and GitHub webhooks still
arrive. Create a new repo under the old name with `--first-review` and
its own GitHub repository; check that an old clone's push is refused,
that the archive's mirror push and a GitHub API call by the old GitHub
name cannot reach the new GitHub repository, and that the redirect
stopped. Delete all four repositories after.

## Proposed review stack

One idea per review, bottom-up. Two batches: 1-10 are server-only and
safe to deploy alone (nothing renames or archives until the API takes
the fields in 6 and 8); 11-16 are the clients and docs.

1. **repos: archived columns and the redirects table** (migration,
   queries, `registry.Repo` fields, `ByID`).
2. **gitcallbacks: resolve a RepoID by its id** (the helper, its call
   sites, mirror credentials, PR remote, size reports).
3. **review: a review's stored repo name is not its identity**
   (`effectiveReviewRepoRecord` takes the resolved repo; `namesReview`
   accepts any name in the namespace; repair re-stamps mismatched
   records).
4. **in-memory state: forget or re-key per repo on a rename event**
   (mirror queue and markers, storage counters, auto-revert slots, CI
   dispatch keys).
5. **gitserver: RenameRepo under the write lease** (the operation, the
   `CommitRename` callback, the record re-stamp).
6. **repos: rename through PATCH /repos/{ns}/{name}** (validation,
   GitHub-link check, audit, event).
7. **repos: old names redirect** (`resolveReadableRepo`, `gateRepoRead`,
   `X-GS-Repo-Moved`, take-over on reuse).
8. **archive: refuse writes** (PATCH field, route guards, transport,
   `RepoPolicy` in the three callbacks, background skips, capabilities,
   audit).
9. **push: refuse unrelated history on a reused name** (and the PATCH
   field that lets an owner turn the guard off).
10. **reviews: first review number** (create field and PATCH).
11. **github: follow the repository renamed event and repair from the
    id** (plus the github-link endpoint's check).
12. **gs: repo rename, archive, unarchive and --first-review**.
13. **gs: remote set-url and the moved, archived and unrelated-history
    errors**.
14. **gsadmin: repo rename, archive and github-link**.
15. **settings: rename and archive in the Danger zone; archived banner
    and tag**.
16. **docs: renaming and archiving a repo** (user docs, skill, and a
    changelog entry proposed to Joel).

## Limits and answered questions

**Limits.**

- Redirects end when the name is reused. Every old link, clone and CI
  setting with the old URL then means the new repo. GitHub has the same
  rule; decisions 5 and 6 are the mitigation.
- External CI configured by URL (a Buildkite pipeline's repository) is
  not updated; its owner edits it. Archived repos dispatch no CI anyway.
- The rename writes two databases' worth of data (app row and review
  records) under one lease, not one transaction. A crash between them
  leaves records under the old name until `repair` re-stamps them.
- The first review number applies only to an empty repo.
- Archive is not a billing state: archived repos still count.

**Answered questions (Joel, 2026-12-02).**

1. **Who can rename and archive:** the same people who can delete the
   repo (its owner, org owners and admins, site admins).
2. **A GitHub link with no repo id:** rename refuses and says how to fix
   the link. It does not look the id up.
3. **The GitHub repository's name:** left to the owner, on GitHub. Rename
   does not offer to change it.
4. **How long the unrelated-history guard holds:** until an owner turns
   it off. The repo's settings show the guard only on a repo that took
   over a renamed repo's name, with a button to turn it off; the PATCH
   field behind it clears the redirect row's `taken_by` marker. It ships
   in the push review (9) and the settings review (15).
5. **A friendlier page for an old review number:** later, not in this
   stack.
6. **Limits:** archived repos keep counting toward storage and repo
   limits.

## Not in this plan

- Moving a repo to another namespace.
- Renaming a namespace (handles are fixed at signup).
- Renaming the GitHub repository from GitStack.
- Pinning the repo id in clones.
