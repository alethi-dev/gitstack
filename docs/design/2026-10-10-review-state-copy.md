# Review-state copy for the dashboard and lists

Issue: #305. Part of wave 1 of [2026-09-30-scale-out.md](2026-09-30-scale-out.md).

## Status

Designed 2026-10-10. **Parked until wave 2:** build it when the
scale-out triggers start wave 2, or sooner if dashboard loads get slow.

The copy is required in wave 3, when app servers can no longer open
repos. Today it would only make pages faster, and they are already fast.
Server time for the largest real account on production (2026-10-10, from
the HTTP logs):

| Request | Server time |
|---|---|
| Dashboard (`/{handle}`), 5 loads | 25 to 28 ms |
| Org home (`/{org}`), 6 loads | 17 to 22 ms, one at 84 ms |
| Queue badge count, first load after a deploy | 260 ms |
| Nav search | 108 ms |

Building it now would add a refresh on every write, two tables, two
repair jobs and a fallback read path to maintain for no visible gain.

## Problem

Every page that lists reviews across repos reads review state out of git
on each request. The dashboard is the main one: `loadDashboardStates`
(`ui/server/dashboard_queue.go`) calls `RepoFacts` for every repo the
viewer can see, then `Signals` for each repo with open reviews, and the
Landed view calls `ReviewIndex` per repo. The nav queue badge, nav search,
the org home, the stack-card popovers and the stacks page run the same
engine.

- **Today:** each repo costs up to 28 git processes cold and 2 warm
  (`TestCharacterizeDashboardGitCost`). Caches keep the warm case cheap,
  and every push makes the next load of that repo cold. Total cost grows
  with the number of repos a viewer can see. There is no wall-clock
  measurement yet (see Status).
- **Wave 3:** once repos live on several git servers, an app server
  cannot open them. A dashboard would need a fan-out to every git server
  on each request, which the scale-out doc already rejected.

## Rules

These come from the scale-out doc and do not change here.

1. Git is the source of truth. The copy is for display only. The land
   gate, LGTM checks, push validation, stack order, and every API the
   `gs` client reads keep reading git.
2. Only the git side produces the copy. App code never derives review
   state and writes it.
3. The copy is written after the git write and before the reply, so a
   user sees their own change. If that write fails, the repo is marked
   dirty and rebuilt within a minute (see Repair).
4. Every row is stamped with what it was built from. Repair rebuilds rows
   whose stamp no longer matches git.

## Design

### What is copied

The copy holds what the git side already computes for these pages:

- **`RepoFacts`** for the repo's base branch: last push time, policy and
  checks config, the open reviews (`ReviewRecord`), and each branch's
  `StackSummary` (description line, author, uncovered commits).
- **`Signals`** for every open review: LGTMs (reviewer, status, granted-at
  patchset, client kind) and the open-thread count.
- **The review index**: one entry per review in any status, with the
  fields the Landed view, nav search, stacks page and closed-stack cards
  show (status, branch, title, author, base, PR number, landed at, landed
  by, merge kind, land id, description line).

The derivation stays on the git side and is not rewritten. Storing it
does need its own encoding: `RepoFacts.Err`, `ConfigErr`,
`StackSummary.UncoveredErr` and `SignalsErr` are Go `error` values, which
JSON cannot round-trip. A small stored form (`reviewcopy.Repo`) holds the
same fields with each error as its message, plus encode and decode
functions that a round-trip test covers.

What is not copied, because it is already in the database or depends on
the viewer:

- CI status (`gh_checks`), GitHub PRs and PR reviews (`gh_pull_requests`,
  `gh_pr_reviews`), users, the registry, and `repo_grants`. Readers join
  these at read time, as they do now. Grants and owners change without a
  git write, so copying them would go stale.
- Everything viewer-specific: Needs you, Mine, the viewer's own LGTM, the
  landable prefix, `CanLandReview`, the queue reasons and the badge.
  `evaluateDashboardRepo` keeps computing these per request, from the copy
  instead of from git.

### Tables

Two tables, keyed by the stable repo id from #304, so a rename never
touches them and wave 4's placement uses the same key. Both reference
`repos(id)` with `ON DELETE CASCADE`, so deleting a repo deletes its rows
in the same transaction. Every write that refreshes the copy runs on a
registered repo. Repo create, import and delete do not refresh: create
and import run before the repo row exists and leave no reviews (the
first page that finds no row reads git and marks the repo dirty, so it
gets its row within a minute), and delete's rows go with the cascade. Demo seeding registers the repo before it seeds.

```sql
-- One row per repo: the open-review state, rebuilt as a whole.
CREATE TABLE review_copy_repos (
    repo_id     TEXT PRIMARY KEY REFERENCES repos (id) ON DELETE CASCADE,
    stamp       TEXT NOT NULL,  -- see Stamps; '' never matches git
    base_branch TEXT NOT NULL,
    state       TEXT NOT NULL,  -- JSON: reviewcopy.Repo (facts and signals)
    format      INTEGER NOT NULL,  -- version of the JSON shape
    built_at    TEXT NOT NULL
);

-- One row per review, any status: the index for landed and closed lists.
CREATE TABLE review_copy_reviews (
    repo_id    TEXT NOT NULL REFERENCES repos (id) ON DELETE CASCADE,
    review_id  TEXT NOT NULL,
    version    TEXT NOT NULL,  -- meta blob id (ReviewRecord.Version)
    status     TEXT NOT NULL,
    branch     TEXT NOT NULL,
    landed_at  TEXT NOT NULL DEFAULT '',
    entry      TEXT NOT NULL,  -- JSON: the index entry
    PRIMARY KEY (repo_id, review_id)
);
CREATE INDEX review_copy_reviews_landed ON review_copy_reviews (repo_id, status, landed_at);
```

The open state is small and changes on every write, so it is one JSON row
per repo, replaced whole. The index grows with history (thousands of
landed reviews in an old repo), so it is one row per review and only
changed rows are written. Columns that a query filters or sorts on are
real columns; the rest stays JSON until a query needs it. Wave 2 moves
both tables to Postgres unchanged (TEXT JSON becomes JSONB).

### Stamps

- **Repo row:** a hash of one `for-each-ref` over `refs/heads/`,
  `refs/gitstack/` and `refs/reviews/`, plus the base branch. It extends
  the fingerprint `RepoFacts` already takes with the op refs under
  `refs/reviews/`, which hold LGTMs and threads. Any change to review
  state moves at least one of these refs.
- **The stamp is read first,** before any of the data. A write that lands
  while a row is being built then leaves a stamp older than git. That
  write's own refresh runs next (it waits on the copy mutex) and rebuilds
  the row, and if it never runs, the stamp still shows the row is stale.
  Read last, the stamp could be newer than the data, and a sweep would
  treat a stale row as current.
- **Partial facts get an empty stamp.** When a read behind `RepoFacts`
  fails, it sets `Partial` and assumes the blocked answer; today's cache
  refuses to keep those facts. The copy stores them, so pages show what
  they show today, but with stamp `''`, which never matches git, and the
  repo is marked dirty so it is rebuilt within a minute.
- **Index row:** the review's meta blob id, which `ReviewRecord.Version`
  already carries for this purpose. Syncing the index lists the meta refs
  (one `for-each-ref`), compares ids with the stored versions, reads only
  the changed bodies, and deletes rows whose review is gone.

### Write path

The git side gets one refresh step, `refreshCopy(repo)`, in
`gitserver/local`:

1. Take the repo's copy mutex (a per-repo mutex, separate from the repo
   lock).
2. Read the stamp, then build the repo row from git with the existing
   `RepoFacts` and `Signals` code, and sync the index.
3. Publish a `ReviewCopy` event through the app callbacks, as `RepoSize`
   is published today. The app stores it in one transaction.

**Where it runs.** Writes do not each call it. `gitserver/local` gets one
helper that every review-state write goes through: it runs the write, then
`refreshCopy`, before returning. The locked writes (create, carve, split,
fold, reorder, rebase, abandon, land, `EditReview`, `SetDescription`, the
GitHub paths, `RequestCI`, settings proposals, `RecoverLands`, `Repair`,
`SeedRepo`) take the repo lock inside that helper, and `AppendOps` uses
it without the lock. The push hook lives outside `gitserver/local` and
calls `refreshCopy` itself, at the end of `handlePostReceive` for every
accepted push, next to `publishPush`. It must not sit in
`recordReviewPush`: plain branch pushes, branch deletes and base-branch
pushes skip that function, yet they change what the dashboard shows
(commits not yet in a review, last push time, stack descriptions, and
the policy files on the base branch). That is the one hand-wired call
site. A write that skips the helper is not caught by any
test; the daily sweep heals its rows (see Repair).

Why this shape:

- **It builds from git, not from the write's result.** Writes report what
  they changed in different shapes, and many publish nothing today
  (create, carve, reorder, `EditReview`, `SetDescription`, `AppendOps`).
  Rebuilding from git after any write is one code path that cannot drift
  from what git says.
- **The mutex orders refreshes.** `AppendOps` takes no repo lock, so its
  refresh can overlap a locked write's. Both build and store inside the
  copy mutex, so they store in the order they built, and the last one
  stored read the newest git.
- **It is cheap after small writes.** An LGTM or a comment leaves the
  facts fingerprint unchanged (1 git process), `Signals` re-reads only the
  review whose op ref moved, and the index sync reads no bodies. A push
  pays roughly what one cold dashboard load of that repo pays today, once,
  instead of on every page view.
- **Failure does not fail the write.** The git write already happened. A
  failed refresh or store is logged and marks the repo dirty, and the old
  row stays until the dirty job rebuilds it.

This replaces the plan in the contract comments (`gitserver/reviews.go`,
`events.go`) to feed the copy from `ReviewsChanged`. Only pushes publish
that event, and it carries review records but no LGTMs or summaries.
`ReviewsChanged` stays for live updates.

### Read path

The readers switch from git to the copy:

| Reader | Today | After |
|---|---|---|
| Dashboard: Repositories, Reviews, Landed, Needs you, Your queue | `RepoFacts`, `Signals`, `ReviewIndex` per repo | one query per table for the visible repos |
| Org home, stack-card popovers, nav queue badge | same engine | same engine, from the copy |
| Nav repo menu, nav search (repos, reviews, recent) | `RepoFacts`, `ReviewIndex` | copy |
| Stacks page `/{ns}/{name}/stacks` | engine plus `ListReviews(all)` and a second `Signals` | copy |
| Namespace page open counts, admin repo listing | `ListReviews(open)` per repo | copy |

A small reader in `ui/server` decodes the stored form back into the
`gitserver.RepoFacts`, signals map and index entries the pages consume
now, so `evaluateDashboardRepo` and the views do not change.

These stay on git:

- The review page, and every check that decides something.
- The repo home. It already reads branches and commits from git, and it is
  one repo per request.
- History, which reads commits.
- The API (`reviews_list`, `GET /repos`). The
  `gs` client acts on these answers, so they read the source of truth.

**Missing rows.** If a repo has no row yet, or its `format` differs from
the one this build writes, the reader reads git as it does today, counts
it in a `review_copy_miss` metric, and marks the repo dirty. "Differs",
not "older": after a rollback, the older build must not decode rows a
newer build wrote. This covers the first deploy, format changes and
rollbacks. Wave 3 removes the fallback, because the app server can no
longer reach git; by then every row exists.

### Repair

Repair only looks at repos that might be wrong, so its cost grows with
how many repos had trouble, not with how many exist. Two jobs, both
scoped `PerRepo` (each git server repairs the repos it holds):

- **`review-copy-dirty`, every minute and on wake.** The git side keeps
  an in-memory set of dirty repos. A repo goes in when its refresh or the
  store fails, when it was stored from partial facts, or when the app
  calls `MarkCopyDirty(repo)` on the contract: after registering a new
  repo, and when a reader finds no usable row. The job runs `refreshCopy`
  for each repo in the set and removes the ones that succeed; failures
  stay for the next run. Normally the set is empty and the job does
  nothing.
- **`review-copy-sweep`, at boot (`Immediate`) and once a day.** It reads
  every repo's stamp (1 git process each, 8 at a time) and runs
  `refreshCopy` on a mismatch, an empty stamp, a missing row or a
  different format. The first sweep after deploy is the backfill.

What each one covers:

| Way a row goes stale | Caught by |
|---|---|
| Refresh or store fails, partial facts | dirty job, within a minute |
| New repo, or a reader finds no usable row | dirty job, within a minute |
| Process dies between a git write and its refresh | boot sweep (the dirty set is lost with the process, and every crash is followed by a boot) |
| A write that skips the helper, or a ref changed outside GitStack | daily sweep |
| Volume restored from a snapshot (wave 5) | the restore runs a sweep |

The dirty set lives in memory, not in the database. A database mark
written before each git write would only add crash safety, and the boot
sweep already gives that, so the mark would cost a database write per git
write for nothing.

Cost: the dirty job is idle unless something failed. A sweep at 100,000
repos is 100,000 `for-each-ref` calls, roughly a minute or two at 8 in
parallel, once a day and at boot. In wave 4 each git server sweeps only
its own repos.

### Rollout and rollback

- Two new tables, written by new code. The previous build ignores them,
  so rolling back is safe.
- Rolling forward again after a rollback can show rows that went stale
  while the old build ran. The boot sweep finds and rebuilds them.
- A later format change rolls back safely too: the older build sees a
  different format and reads git (see Missing rows).
- Readers switch behind the missing-row fallback, so a deploy never shows
  an empty dashboard while the backfill runs.

## Done when

- The dashboard, org home, stack cards, nav queue, nav search and stacks
  page open no repo when every row is present. Extend
  `TestCharacterizeDashboardGitCost` to assert 0 git processes for the
  dashboard with a warm copy.
- The existing dashboard HTML goldens render the same from the copy as
  from git.
- The stored form round-trips: facts and signals with every error field
  set decode to the same page output.
- Each write path listed under Write path, plus a plain branch push, a
  branch delete and a base-branch push, leaves the stored stamp equal to
  git's. This checks the listed writes only; a new write that bypasses
  the helper is caught by the daily sweep, not by this test.
- A failed store and a row stored from partial facts both heal on the
  next dirty-job run. A row made stale on purpose (a ref moved behind the
  copy's back) heals on the next sweep.
- With nothing dirty, the dirty job runs no git process.

## Out of scope

- Cross-repo indexed queries, such as "every review where I am a
  requested reviewer" across 10,000 repos. Today the pages load the
  visible repos' rows and filter in memory, as they do now from git. Move
  fields into columns when a query needs an index.
- Live updates. SSE keeps its current events. A later change could
  publish from `refreshCopy`, since it is now the one place every write
  passes through.
- The rename catch from #304: review records in git carry the name they
  were written under. The copy is keyed by id, so it is unaffected.

## Rejected

- **Feeding the copy from `ReviewsChanged`.** Most writes do not publish
  it, and it lacks LGTMs, threads and stack summaries. Adding all of that
  to every write is more code paths than one rebuild step.
- **Per-review rows for the open state.** Approvals and stack summaries
  depend on the whole stack, so they would be rebuilt together anyway.
  Per-row upserts would add diffing for no gain.
- **App-side caching only** (longer-lived `repoFactsCache`). It keeps the
  pages fast on one server, but every cache miss still opens the repo, so
  wave 3 would still need the copy.
- **Fully columnar tables now.** Every field as a column, ready for any
  query. It doubles the schema work and the queries it enables are not
  needed yet.
