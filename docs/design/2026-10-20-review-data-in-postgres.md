# Review data in Postgres

Companion to [2026-10-17-cloud-storage.md](2026-10-17-cloud-storage.md).
It is the plan for known limit 1 there: move comments, approvals, review
records and the rest of the review bookkeeping out of git refs and into
Postgres before the flip (step 6).

## Status

Revised 2026-10-20 after Joel's review and two adversarial reviews.
Step 1 (the backend interface, the handle, `Apply` and the git
implementation) landed at main `2a5fc45c` (R1969 to R1977). Step 2 (the
Postgres implementation in `internal/server/review/reviewdb` and the
contract suite in `review/store/storetest`) landed at main `0f270591`.
Step 3 (the Postgres wiring, R1989 to R1999) landed at main `5676054f`.
Step 4 (records onto the backend, R2007 to R2016) landed at main
`33c0b2ff`. Step 5 (ops onto the backend, R2017 to R2023) landed at main
`a1bec299`. Step 6 (descriptions, counters, land journals and CI requests
onto the backend, R2024 to R2031) landed at main `0486cb5e`. Step 7
(catch-up, R2032 to R2044) landed at main `f7c79a13`. Step 8 (units of
work and catch-up first, R2045 to R2056) landed at main `83c09e8b`. Step 9
(caches out, batches by kind, R2057 to R2066) landed at main `979d2104`.
Step 10 (ETags, fingerprints, audits, R2067 to R2075) landed at main
`d4ff84fb`. Step 11 (fixtures, seeds and goldens, R2076 to R2084) landed
at main `36abebb1`. Step 12 (cutover machinery and guards, R2085 to
R2102) landed at main `0f20bd3c`. Step 13 (copy and docs, R2103 to R2109)
landed at main `1615c5be`. The break-it pass fixes (R2111 to R2126) and
the pre-cutover checks landed. The production cutover ran on 2026-10-24
at 02:29 UTC: every repo, each in one pass with nothing reimported.
The watch period ended and Joel approved the cleanup. Cleanup
(2026-10-31, [as built](#cleanup-as-built)): the git implementation, the
chooser's git fallback and flag reads, the cutover lock, the import job
and its command, the rollback, `GITSTACK_REVIEW_DATA` and the
`review_ref_written` alarm are removed, deployed 2026-10-31 (`c1fb9b8`).
The old review refs were then deleted from git the same day with
`gsadmin reviews purge-refs`: 3,327 refs, after manual
backups of the app and Postgres volumes; a second dry run found none.
Line
numbers are as of main `d59ec7e3`; ref counts are from `git ls-remote`
against the gitstack repo on production the same day.

Decided in review: Railway Pro with point-in-time restore is a hard
prerequisite for the cutover; the "plain git refs" promise is dropped;
cutover is per repo and only moves forward; land journals and CI requests
move too; Postgres is required for local runs and every review test; the
server always starts, whatever Postgres is doing; stack operations keep
their current write order; a push is made durable by catching each
branch's records up to its manifest, not by pending rows.

## Why now, before the flip

1. **It shrinks the flip.** The lease work has to find every git writer
   that holds no lock today. Two of them are review writers: comment and
   LGTM appends (`AppendOps`, `local/reviewwrites.go:107`) and the CI
   request drop (`DropCIRequest`, `ci.go:160-176`), and review reads run
   the land journal check without a lock (`recoverlands.go:23`). Once
   these are Postgres rows, they are off that list and the flip has less
   to put under the lease.
2. **One migration instead of two.** Left in git, review refs and their
   objects move into `repo_refs` and the bucket at the flip, and would
   move out again later. Moving them first means they move once.
3. **Cold servers.** After the flip a server must fill a repo's cache
   from the bucket before it can read anything in it. With review data
   in git, that includes showing a comment.

Load is not the reason. A comment's pack upload after
the flip would cost about 100 ms.

## What is in git today

| Data | Ref | Format | Count (gitstack repo, prod) | `gs` fetches it over git? |
|---|---|---|---|---|
| Review record and its patchsets | `refs/gitstack/reviews/R<n>/meta` | One JSON blob, replaced on each save, no history (`review/store/reviewstore.go:63-114`) | 1,956 | No |
| Patchset pin | `refs/gitstack/reviews/R<n>/patchsets/<k>` | Points at the patchset's tip commit (`reviewstore.go:346`) | 5,079 | Yes, by name, after a server restack (`gs/syncop/syncop.go:766`, `syncop/partial.go:70`) |
| Op log (comments, replies, edits, deletes, resolves, LGTMs, withdrawals, re-review requests) | `refs/reviews/R<n>/users/<ulid>` | A commit chain; each append is one commit whose tree holds that bundle's ops as `op-001.json`... (`review/refs/store.go:59-139`) | 258 | No |
| Stack description | `refs/gitstack/branches/<b>/description` | One JSON blob (`review/store/branchdesc.go:31-36`) | 4 | No |
| Review and push id counters | `refs/gitstack/reviews/_next_id`, `refs/gitstack/branches/_next_push_id` | A blob holding a number (`review/refs/ref.go:53-58`, `refs/allocator.go:35`) | 2 | No |
| Land journal | `refs/gitstack/staging/land-<ulid>` | JSON blob, lives for one land (`review/landing/landing.go:433`) | 0 at rest | No |
| CI request | `refs/gitstack/ci/R<n>` | Points at the tip sent to GitHub (`gitserver/local/ci.go:25,80`) | 0 at rest | No |
| Manifest | `refs/gitstack/branches/<b>/manifest` | JSON blob pushed by `gs` with `--atomic` next to the branch (`gs/push/push.go:148-186`) | 620 | No: `gs` reads it over the API and keeps a local mirror ref (`gs/syncop/syncop.go:1332`, `gs/repostate/repostate.go:304`) |
| PR base | `refs/gitstack/github-base/<base>` | Keeps a PR's base commit reachable (`local/pullrequests.go:242-248`) | 1 | No |
| Fetch scratch | `refs/gitstack/github-incoming/*`, `refs/gitstack/prune-pull/*` | Fetch destinations, deleted after each pull (`repos/mirrorgit/pull.go:14,80`, `prune_content.go:171,252`) | 0 at rest | No |

The gitstack repo has 8,056 refs in all; the rest are 10 branches, 35
tags and about 90 `refs/pull/*` left from an early import.

None of this goes to GitHub. The mirror pushes and fetches `refs/heads/*`
only (`repos/mirrorgit/push.go:41`, `githubapp/mirror.go:1065`,
`mirrorgit/pull.go:72`). GitHub PR reviews and comments already live in
SQLite (`gh_pr_reviews`, `gh_pr_review_comments`, migration 00007);
`MaterializePR` writes a review record, pins and a manifest, never op refs.

### Who writes each kind

**Review records.** The store API is `LoadReview`, `SaveReview` (CAS on
the blob id), `Mutate`/`MutateRecord` (load, edit, CAS, 5 retries),
`AppendPatchset`, `DeleteReview`, `CompactOpenPositions` and
`ListReviewRecords` (`reviewstore.go:190-330,415`, `positions.go:31`).
Writers, all under `repolock`:

- Push post-receive: `CommitReviewPush` appends a patchset, creates a
  missing record, clears `needs_rebase` (`hooks/socket/allocate.go:333,
  346, 356`), and `ensureReviewRepos` stamps the repo name
  (`hooksocket.go:488,538`).
- Stack operations in `gitserver/local`: create (`create.go:293`), carve
  (`carve.go:53,87`), split, fold, reorder and retarget (`restack.go:165,
  271, 294, 334, 347, 354, 417`), server rebase (`landing/rebase.go:146,
  163, 208`), abandon (`abandon.go:123, 267, 300, 431`), revert
  (`revert.go:220`), settings proposals (`settings.go:280, 303, 307`), the
  GitHub PR paths (`pullrequests.go:283-746`, 8 sites), land
  (`land.go:102`, `ApplyJournal` `landing.go:519-534`).
- `EditReview` (title, merge kind, reviewers), under the repo lock
  (`local/reviewwrites.go:171-213`).
- Repair and audit: `repair.go:151`, `store/dangling.go:206`,
  `store/audit.go:270-358`; seeding (`local/seed.go:213`).

In numbers: 92 call sites in 29 non-test files, 19 of them in
`gitserver/local`.

**Op logs.** `AppendOps` takes no lock: each user writes only their own
ref, with a CAS retry (3 tries, then 409 `ref_contention`). It can check
op-id uniqueness by walking the last 200 commits of the ref
(`refs/tip.go:47-112`); `/submit` turns that off, so a retried bundle is
appended again (`httpapi/reviews_submit.go:172-174`). Callers: the HTTP
handlers for submit, edit, delete, reply, resolve, withdraw and re-review
(12 sites in 9 files), the auto-revert bot (`autorevert.go:434`) and the
demo seed (`demoseed.go:578`). Three more writers call `AppendBundle`
directly as the system user: the LGTM reset on a revised patchset
(`allocate.go:689-738`), resolves carried in a pushed manifest
(`allocate.go:740-789`, which finds each thread by listing every review
and replaying its ops, `:745-751`), and the LGTM reset on abandon
(`abandon.go:370-420`). An LGTM that races a push's reset can survive it
today, a known gap (`reviews_submit.go:76-79`).

**Descriptions** are set by `SetDescription` under the repo lock
(`local/reviewwrites.go:215`), the create form (`create.go:398`) and the
seed (`local/seed.go:82`), and deleted when a stack's manifest or branch
goes away (`allocate.go:238`, `hooksocket.go:420-431`, `land.go:397`,
`github.go:349`). The branch delete's description delete is best effort.

**Counters.** Review ids: create, carve, split, revert, PR materialize,
settings, seed (7 sites). Push ids: push post-receive, settings, PR sync
(3 sites).

**Land journals** are written before the base moves and deleted after the
records apply (`landing.go:433-470`); `ReconcilePending` finishes a
crashed land (`landing.go:648`), run from 4 places including review reads
(`recoverlands.go:23`). **CI requests** are written under the lock by
`RequestCI` and dropped without it by `DropCIRequest`, a compare-and-delete
(`ci.go:37-176`); everything above `ci.go` reads them through the
`gitserver` interface.

### Who reads it

Everything outside `gitserver/local` reads through the `gitserver.Reviews`
interface (`gitserver/reviews.go:18-98`, `reviewwrites.go:18-34`): 12 read
methods, 3 checks and 3 writes, plus the 11 stack operations and 3 PR
operations that also write records. The web UI and the `gs` API handlers
use only these. One exception: `gsadmin --data-dir`, the fallback for a
server that is down, reads records straight from the bare repos
(`internal/gsadmin/barerepos/barerepos.go:27-33,45-53`,
`cmd/gsadmin/direct.go:83,200,204`).

- **Records:** `Review`, `ListReviews` (ordered by review id as text, so
  R10 before R2, `reviewstore.go:383-385`), `Stack`, `Snapshot`,
  `RepoFacts` (`facts.go:138`), `ReviewIndex`, `ReviewForCommit`, and about
  40 internal reads in the stack operations. `ListReviewRecords` is one
  `for-each-ref` and one `cat-file --batch` over every record, uncached.
- **Ops:** the `projection` package replays a review's op refs
  (`rev-list --reverse`, then the commit's ops in `ls-tree` order, one
  `cat-file -p` each, `projection.go:101-137`) and folds them into
  comments, thread states, LGTMs and re-review requests. The fold
  functions are pure and work on one author's op list
  (`combined.go:80-138`, `lgtm.go:42`, `resolution.go:36`,
  `rerequest.go:45`). Batch reads for signals, the land gate and the
  contribution chart scan all of `refs/reviews/` and cache by ref tip
  (`lgtm_batch.go:140-177`, `approvals.go:13`). 13 read call sites.
- **Version tokens:** `ReviewRecord.Version` is the meta blob id
  (`gitserver/reviews.go:144-150`); it is the CAS token, stamps
  `ReviewsChanged`, and is the land plan's snapshot (`landing.go:529`).
  The review page ETag hashes the meta blob id, every op ref tip, the
  siblings' and the manifest (`local/snapshot.go:234-288`). The
  `RepoFacts` fingerprint hashes `refs/heads/` and `refs/gitstack/`
  (`facts.go:87-104`) and the `ReviewIndex` fingerprint hashes the record
  refs and descriptions (`reviews.go:201-238`); neither covers op refs, so
  a comment changes neither.

**The `gs` client** reads every piece of review data over the HTTP API
(review list, review show with comments and LGTMs, the branch manifest
with signals, descriptions) and writes it over the API too. Over git it
pushes the manifest and fetches patchset pins by name. It never fetches
or reads `refs/reviews/*`, meta refs or descriptions.

### Size and frequency

- A comment, reply, resolve or LGTM: one commit, one tree, one blob per
  op, one ref update. A body is capped at 64 KiB and a bundle at 1,000 ops
  (`ops/limits.go:8,23`).
- A title or reviewer edit: one blob and one meta ref update.
- A push of a k-review stack: one counter update, then per changed
  review a meta update, a pin, sometimes a `needs_rebase` clear and an
  LGTM-reset commit, plus one commit per resolve.
- A land of k reviews: journal, pins, base move, k meta updates, journal
  delete.
- A record grows by about 600 bytes per patchset. The largest blob is a
  few tens of KiB.

## What moves and what stays

**Moves to Postgres:** review records with their patchsets, op logs,
stack descriptions, the review and push counters, land journals and CI
requests. A journal is a blob that pins nothing, and a CI request's tip
is the review's latest patchset, which its pin already keeps.

**Stays in git:**

- **Patchset pins.** They keep old patchsets' commits reachable for gc
  and, later, compaction's garbage collection, and receive-pack's
  connectivity check walks them. `gs sync` fetches them by name.
- **The manifest.** `gs` pushes it atomically with the branch, and after
  the flip the commit step writes both rows in one transaction. It moves
  only on pushes and stack operations, which hold the lease anyway.
  Moving it would change the push protocol and need a client release.
- **`github-base`, `github-incoming`, `prune-pull`.** Reachability or fetch
  destinations that git itself needs.

No client release is needed for the data move: every reader in `gs` uses
the API, whose responses keep their shape. The `gitstack` skill text that
tells agents to `git ls-remote origin 'refs/reviews/*'`
(`internal/gs/skill/gitstack.md:348-350`) must change, and it ships with
the next `gs` release (v0.8.9 is current). An older `gs` keeps working;
only its skill text is out of date.

**The "plain git refs" promise goes.** The home page shows `git fetch
origin 'refs/reviews/*:refs/reviews/*' 'refs/gitstack/*:refs/gitstack/*'`
with "every review, patch, comment thread and LGTM, as plain Git refs"
(`ui/views/site_home.go:237-238`), and the README and
the operations docs say the same. After the move a fetch gets manifests
and pins only. The API already returns every review, comment and LGTM, so
there is no separate export; the copy is removed (step 13).

**`gsadmin --data-dir` stops reading reviews.** It is the fallback for a
server that is down and reads the volume. Review data is in Postgres,
which `mage storage psql` reaches, so its review listing and review audit
go away rather than learning to read Postgres.

## Code shape

- **A backend interface in `review/store`** covers everything that moves:
  records (load, save with CAS, list, ids, delete, position compaction),
  ops (append a bundle, ops of N reviews by kind, comment lookup by id),
  descriptions, counters, land journals, CI requests, and each branch's
  recorded manifest with its push results. About 30 methods.
- **A unit of work.** Writes go through `Apply(ctx, h, func(w Writer)
  error)`, where `h` is the repo's handle (below). The Postgres
  implementation runs the function in one transaction; the git
  implementation runs the same writes in order, one ref update each, as
  today. Code written against `Apply` therefore behaves the same on
  either side, except that only Postgres makes it atomic.
- **Two implementations.** The git one wraps today's code, which moves
  into it: the meta, description, counter, journal and CI ref code,
  `AppendBundle` (`refs/store.go`), `refs/tip.go` and the projection's git
  walkers. The Postgres one is new, about 35 queries hand-written on `pgx`
  like `refstore`; the `storage-postgres` depguard rule
  (`.golangci.yml:62-75`) gains it as a second allowed package. It never
  writes ref rows, so the storage rule that only `refstore.Commit` writes
  refs holds.
- **The handle.** `store.Open(ctx, repo)` takes the repo's cutover lock
  shared, then reads the repo's `cut_over` flag from Postgres (with a
  deadline), and returns a handle bound to one implementation. The operation passes the handle to every read and
  write it makes and closes it after its last write. Inner functions take
  the handle as a parameter; nothing inside an operation opens a second
  one, so the lock is never taken twice by one operation (a second shared
  take would deadlock once the flip is waiting for it exclusive).
- **The chooser.** `reviewdb` imports `store`, so `Open` cannot build a
  Postgres backend itself. The server installs a `store.Chooser` at start
  (`store.UseChooser`, from the review data node that `gitservernode`
  depends on), and `Open` asks it which backend serves the repo: a
  backend, nil for git, or an error that refuses the operation. With none
  installed, as with `GITSTACK_REVIEW_DATA=git`, every repo is served from
  git and nothing consults Postgres. `Open` stays the only way in: a
  forbidigo rule keeps non-test code outside `review/store` from calling
  `store.NewHandle`. The flag read, its cache and the cutover lock (step
  12) live behind the chooser, in `reviewdb.Conn.Choose`.
- **Inside a unit of work, read through the Writer.** On Postgres the
  handle's reads run on the pool, outside the unit's transaction: a read
  through the handle inside `Apply` would not see the unit's own writes,
  and would take a second connection while the transaction holds the
  repo's `review_repos` row, which exhausts the pool under concurrency. So
  while an `Apply` runs, the handle refuses its reads and a nested `Apply`
  with `store.ErrInsideApply`, on both implementations; the git-backed
  tests catch a unit that breaks the rule before any repo is on Postgres.
  A handle belongs to one goroutine while it runs an `Apply`; concurrent
  operations each open their own.
- **Shared folds.** Both implementations return ops as per-author lists,
  and the existing fold functions turn them into comments, threads, LGTMs
  and re-review requests, so the two cannot disagree on what a review
  says.
- **One contract test suite** runs against both implementations. It pins
  today's behaviors that are easy to change by accident: `ListReviews`
  orders ids as text, a retried `/submit` bundle is appended again, an
  edit only applies to its own author's comment.
- **The `gitserver` interface does not change,** so `ui/server` and
  `httpapi` do not either, beyond the `Version` spelling.
- **No projection caches.** The batch caches in `lgtm_batch.go` and
  `approvals.go` are deleted, not ported. The Postgres implementation
  fetches by kind in one query for N reviews: LGTM ops alone for the land
  gate, signals and the chart, and ops without bodies for thread counts. A
  test counts the queries made by a dashboard load, a review page, the
  history page's filters (`ui/server/history_filters.go:271-277`), the
  stacks list (`stacks_handler.go:161`) and the repo home
  (`repo_home_data.go:168-170, 282-283`), and fails if any count grows
  with the number of reviews.
- **Deadlines.** Every Postgres call made under the repo lock, and every
  call on a push's path, runs with a short deadline (2 seconds for a
  query, 5 for a push's recording transaction), so a hung Postgres
  refuses fast instead of holding the lock or a client's push open. As
  built, `reviewdb` puts every read outside a unit of work under 2
  seconds and every unit of work, commit included, under 5, whatever
  context the caller passes; a deadline that fires, or a database that
  cannot be reached or is shutting down, is `store.ErrUnavailable`, which
  the API answers with 503 `review_storage_unavailable` and pre-receive
  with "review storage is unavailable, try again".

Cleanup deletes the git implementation, the handle's chooser and the
cutover lock.

## Schema

New tables in the same Postgres as the ref tables, keyed by the repo's
ULID with no foreign key, like `repo_state` (see
[The database](2026-10-17-cloud-storage.md#the-database)). Records stay
JSON in the shape `store.Review` already marshals, so the store's
callers do not change. The columns queries filter on are generated from
the JSON, so they cannot drift from it.

This is the schema of the cutover. Migration 00003 (2026-10-31) changed
it: real columns, patchset and reviewer rows, and each review's summary
beside its op log; see
[the review data schema, as built](2026-10-24-storage-performance.md#the-review-data-schema-as-built).

```sql
-- One row per repo: the cutover record, the counters, and a version that
-- record and description writes bump.
review_repos (
  repo_id          text primary key,
  cut_over         boolean not null,  -- true: this repo's review data is here; see Cutover
  cut_over_at      timestamptz,
  records_version  bigint not null,   -- bumped by record and description writes, not by ops
  next_review      bigint not null,   -- last review number handed out (was _next_id)
  next_push        bigint not null,   -- last push number handed out (was _next_push_id)
  imported         text,              -- fingerprint of the git refs the import read
  import_error     text,              -- the last failed import, for the alarm and gsadmin
  import_failed_at timestamptz
)

-- One row per stacked branch: the manifest the review records reflect.
review_branches (
  repo_id            text,
  branch             text,
  recorded_manifest  text,          -- blob id; null before the first push and once the manifest is deleted
  recorded_body      jsonb,         -- that manifest, so a catch-up never needs the old blob
  catchup_failures   integer not null,  -- non-transient failures in a row; drives the alarm only
  catchup_error      text,
  failing_since      timestamptz,
  primary key (repo_id, branch)
)

-- One row per manifest push: who pushed it (written in pre-receive) and,
-- once recorded, the lines its client parses.
review_pushes (
  repo_id        text,
  push           text,            -- the push's own id: GITSTACK_PUSH_TOKEN, or a ulid a server push mints
  branch         text not null,
  manifest_blob  text not null,
  pusher_ulid    text,            -- from the push's GitEnv; null for a server write
  output         text,            -- gs-patchset / gs-resolved lines; null until recorded
  pushed         timestamptz not null,
  recorded       timestamptz,
  primary key (repo_id, push)
)
-- index: (repo_id, branch, manifest_blob, pushed) for the newest push of a blob

-- One row per review: the record that was the meta blob.
reviews (
  repo_id            text,
  num                integer,       -- R<num>
  version            bigint not null,  -- the CAS token: the repo's records_version, bumped by this save
  record             jsonb not null,   -- store.Review, patchsets included
  status             text generated always as (record->>'status') stored,
  branch             text generated always as (record->>'branch_name') stored,
  base_branch        text generated always as (record->>'base_branch') stored,
  landed_commit_sha  text generated always as (record->>'landed_commit_sha') stored,
  updated            timestamptz not null,
  primary key (repo_id, num)
)
-- indexes: (repo_id, status), (repo_id, branch), (repo_id, landed_commit_sha)

-- Every op, append-only. One AppendOps call is one bundle (was one commit).
review_ops (
  repo_id      text,
  num          integer,          -- the review
  seq          bigint generated always as identity,  -- total order
  author_ulid  text not null,    -- the op ref it used to live on
  bundle       bigint not null,  -- seq of the bundle's first op
  op_id        text not null,
  kind         text not null,    -- comment_created, lgtm_given, ...
  at           timestamptz not null,  -- bundle time (was the commit time)
  body         jsonb not null,   -- the op's fields (jsonb keeps neither key order nor spacing; nothing reads them)
  comment_id   text generated always as (coalesce(body->>'comment_id', body->>'thread_id')) stored,
  primary key (repo_id, num, seq)
)
-- indexes: (repo_id, num, author_ulid, op_id) for the uniqueness check;
-- (repo_id, comment_id) to find a thread's review without a scan

stack_descriptions (
  repo_id      text,
  branch       text,
  version      bigint not null,   -- the CAS token, as on reviews
  description  text not null,
  updated_at   timestamptz not null,
  updated_by   text,
  primary key (repo_id, branch)
)

land_journals (
  repo_id  text,
  ulid     text,
  body     jsonb not null,       -- landing.Journal, as the journal blob holds it today
  created  timestamptz not null,
  primary key (repo_id, ulid)
)

ci_requests (
  repo_id    text,
  num        integer,
  tip_sha    text not null,
  requested  timestamptz not null,
  primary key (repo_id, num)
)
```

Notes:

- **Ops keep their per-author grouping.** The fold runs per op ref today,
  so an edit only applies to a comment its own author wrote. Reads order
  by `author_ulid, seq` and fold each author's ops as before.
- **Duplicates are kept.** `/submit` appends a retried bundle again, so
  existing op logs hold repeated op ids. The uniqueness index is not
  unique, and the import keeps every op, so projections come out
  identical.
- **`version` replaces the blob id** as the CAS token and as
  `ReviewRecord.Version`, spelled `v<n>` so it never looks like an object
  id. Each record or description write bumps the repo's
  `records_version` and takes the new value as its row's version, so a
  token is never handed out twice, even when a review is deleted and
  created again. A review's op version is its last op's `seq`, also
  spelled `v<n>`.
- **`review_pushes` is keyed per push,** not per blob: the same blob comes
  back (a stack moved A, B, then A again; a retry after git refused a push
  that passed pre-receive, `gs/push/push.go:224-235`). A catch-up takes
  the newest row for the blob it records. Each row is pruned by its own
  age: a day after it was recorded, a week after it was written if it
  never was.
- **Migrations** live with the Postgres implementation and run with goose
  under their own version table, as `refstore`'s do (`refstore.go:36-42,
  111-127`). Step 5 of the storage design folds them into the app's
  baseline with the rest.
- **Repo delete** deletes the repo's review rows in the same operation
  that removes the bare repo today (`local/lifecycle.go:247-269`). After
  the flip the purge job does it, 45 days on, with the other rows.

## Writes

### Rules

1. **Stack operations keep their write order.** Create, carve, split,
   fold, reorder, rebase, abandon, revert, settings proposals, the PR
   paths and lands write records, pins, branches and manifests in the
   order they do today, with the same compensating rollbacks (for
   example `create.go:293-315`, `rebase.go:205-227`, `abandon.go:118-123`).
   Only the push recording changes its order: pins first, then one
   transaction (see A push).
2. **No git inside a transaction.** Git work comes first; the
   transaction after it is short and runs only SQL.
3. **Group what is already contiguous.** An operation's record writes go
   in one `Apply` when no git write sits between them: a push's
   recording, a land's record apply, split, fold, reorder, carve,
   `EditReview`, `SetDescription` and `AppendOps`. Create, abandon,
   rebase, revert, settings proposals and the PR paths interleave git and
   record writes, so each of their record writes stays its own `Apply`,
   where it is today.
4. **One lock order.** In-process: the repo lock, then the cutover lock.
   Code that holds a handle never calls `repolock.Acquire`: it closes the
   handle, takes the repo lock, and opens a new one. In Postgres: the
   repo's `review_repos` row, then `review_branches` rows, then `reviews`
   rows in ascending `num`. Every `Apply` that bumps `records_version`
   locks the `review_repos` row first, before any other row, as catch-up
   does. Nothing takes them in another order, so nothing deadlocks.
5. **Locks stay as they are, except for ops.** Ops (comments, replies,
   edits, deletes, resolves, LGTMs, withdrawals, re-review requests) take
   only the cutover lock shared and Postgres row locks, as they take no
   repo lock today. `EditReview`, `SetDescription` and every stack
   operation keep the repo lock (the lease after the flip), and lands and
   rebases keep their whole-record CAS against the version they planned
   with.
6. **Catch up first.** Every operation that takes the repo lock to act on
   a branch catches that branch up (see A push), and the stack's base
   branch where it reads it, before it reads anything else. Other
   branches are never touched or blocked.
7. **Server manifest writes record themselves.** The three manifest
   rewrite primitives (`RewriteManifestRef`, `ForceRewriteManifestRef`,
   `DeleteManifestRef`, `hooks/socket/manifestref.go:89-156`), through
   which every server-side manifest write goes (9 call sites, the seed's
   included), set the branch's `recorded_manifest` to the blob they wrote,
   with a CAS on the value the operation caught up to. The server already
   wrote the matching records, so nothing is owed. One exception: abandon
   rewrites the manifest (`abandon.go:255`) before it writes the absorbed
   patchset (`commitServerPatchset`, `:267`), so it sets
   `recorded_manifest` after that write instead. A crash between the two
   leaves the manifest ahead of the records, the same state as today; the
   next catch-up then records the absorbed review's new tip as an
   ordinary patchset, where today that patchset is lost. A server push
   (`CommitFiles`) is recorded through the push path itself.

### What still covers a crash mid-operation

Keeping the order means keeping today's crash states, and the repairs
that cover them must read and write records through the backend:

- A pin with no patchset row, or a row whose tip object is missing:
  `FindDanglingPatchsets` and `RepairDanglingPatchsets`
  (`store/dangling.go:50,206`), run in pre-receive
  (`hooks/socket/reconcile.go:63-91`) and by `Repair`.
- A record that fails validation, or a review whose meta is unreadable:
  `AuditReviews` and `PruneInvalidReviews` (`store/audit.go:107,270-358`).
- A branch or manifest out of step with the records after a server move
  (the #242 invariant): `advanceLandedBranch`, `healServerMovedStack` and
  `syncManifestToStore` (`stackheal.go:41-173`), and `Repair`'s
  `restore_base` (`gitserver/lifecycle.go:238`).
- A record with no manifest row (the #301 stray, also left by a create
  that died between its record and its manifest): `create.go:300`'s
  rollback today, the audit after.
- A server manifest write that died between the ref move and setting
  `recorded_manifest` (rule 7): the next catch-up runs over the server's
  own change. It finds every row's tip already recorded and writes
  nothing, because `serverRecordedTip` (`allocate.go:300-305, 553-560`)
  skips rows whose latest patchset already has that tip. Today that check
  applies only to rows the old manifest had; it must cover new rows too,
  or a create that died there would get a second patchset 1.

There is no general operation journal; the land journal stays the only
one.

### Comments, LGTMs and threads

`AppendOps` becomes one `Apply`: lock the repo's `review_repos` row,
check op-id uniqueness when asked (an index lookup instead of a
200-commit walk), refuse an `lgtm_given` when some patchset after the one
it names has a kind that resets LGTMs (`fast_forward` or `force_push`,
`allocate.go:373-374`), insert the bundle's ops. An LGTM on an older
patchset that only rebases followed stays allowed, so an explicit
`view_patchset` LGTM (`reviews_submit.go:94-100`) keeps working. Ops
bump no repo version, so a comment does not invalidate `RepoFacts` or
`ReviewIndex`; the review page ETag sees it through the review's last op
seq. On cut-over repos there is no CAS retry; the loop,
`ErrOpContention` and the 409 `ref_contention` answer go away with the
git implementation at cleanup. The handlers' pre-write checks (`Comment`, `OwnComment`,
`LGTMs`) read the same tables. Nothing touches git.

Because a push's recording transaction locks the same `review_repos` row
and computes its LGTM reset inside the transaction, an LGTM either
commits before the reset (and is withdrawn by it) or after the resetting
patchset exists (and is refused). That closes the race noted at
`reviews_submit.go:76-79`.

### A push

Today, if `CommitReviewPush` fails after git committed the refs, the
client sees "recording the push failed" and nothing retries
(`hooksocket.go:448-456`): the patchset is missing for good. On Postgres a
short outage would do that to every push. The fix is to make recording
something any later step can finish, idempotently.

**The recorded manifest.** For each stacked branch Postgres keeps
`recorded_manifest`, the manifest blob the review records reflect, and
its body. The branch's manifest ref is what git has. When the two differ,
the branch owes bookkeeping.

**Catch-up** brings a branch's records up to its manifest, under the
repo lock. It exists only for cut-over repos. On a repo still on git,
nothing changes: post-receive records from the push's old manifest to its
new one, as today.

1. Read `recorded_manifest` and the manifest ref. Equal: nothing to do.
   A branch whose ref is gone is skipped, so an abandon on such a branch
   runs no catch-up and acts on the records as they are, as it does
   today.
2. Classify from the recorded manifest to the current one, as
   `CommitReviewPush` does from a push's old manifest to its new one
   (`allocate.go:251-381`): the git reads, and the new pins written,
   first.
3. One `Apply`, with a 5-second deadline, taking locks in rule 4's order:
   lock the repo's `review_repos` row (it holds `next_push`), then set
   `recorded_manifest` to the current blob `WHERE recorded_manifest` is
   the value read in step 1 (no row updated: someone else recorded it;
   roll back and stop), allocate the push number, append the patchsets,
   create missing records, clear `needs_rebase`, compute and write the
   system LGTM resets, apply the resolves, bump `records_version`, and
   store the client's output lines on the newest `review_pushes` row for
   the blob.
4. Return what it recorded: the `ReviewsChanged` event and the records
   it touched.

Whoever gets there first records the push; anyone after finds the two
equal and does nothing, so a push can never be recorded twice.

Whoever runs a catch-up does what post-receive does after recording
today, once it has released the repo lock: `ensureReviewRepos`
(`hooksocket.go:488`), publish `ReviewsChanged` (as `recordReviewPush`
does at `hooksocket.go:461`), and rerun `cirun.Sweep`, since the sweep
that `BranchesMoved` triggered (`gitcallbacks.go:400`) ran before the
records existed.

**A catch-up from nothing** (a branch with no `recorded_manifest`, or no
`review_branches` row) records every row of the manifest as a first
patchset. The push's own path, the job and the locked operations all run
it, as long as the branch ref and the manifest ref both exist; a new
stack whose first recording failed is therefore caught up like any
other. That is safe because the import gives every manifest ref a
`review_branches` row, including the stale manifests left on deleted or
fully landed branches (post-receive leaves them on a branch delete,
`hooksocket.go:420-431`, and land leaves them on a landed stack,
`land.go:365`), so after the import a manifest with nothing recorded can
only be a stack's first push. Branches whose ref is gone are still
skipped.

**Who catches up**, always under the repo lock and only for the branch in
hand:

- The push's own post-receive. It sends its client the output stored on
  its own `review_pushes` row (found by its push id), whoever recorded
  it: itself, a catch-up by someone else, or, when the branch has moved
  on, a catch-up it ran for a later push.
- The next pre-receive for the branch, before it validates the new push,
  so each push is recorded on its own and two are never folded into one.
  Pre-receive reads records to validate anyway (`rejectNonOpenReviewRows`,
  `allocate.go:117,420`), so a Postgres that is down refuses manifest
  pushes there, as decided.
- Every repo-locked operation that acts on a branch (rule 6): land,
  abandon, restack, settings proposals, the PR paths, `RequestCI`.
- A job every minute for idle branches: one `for-each-ref` over the
  manifest refs against the repo's `review_branches` rows, skipping
  manifests whose branch is gone.

A push cut off by Ctrl-C, a killed receive-pack or a crash needs nothing
special: git kept the manifest (or did not), and the next catch-up
records what it kept.

**What a catch-up needs, checked against `CommitReviewPush`:**

- The old and new manifests: the recorded body from Postgres and the
  current blob from the ref. Storing the body means a catch-up never
  depends on an unreachable blob that gc may have pruned.
- The resolves: they travel inside the new manifest blob
  (`allocate.go:392-410`), so the blob carries them.
- The pusher: `CommitReviewPush` takes it from the push's `GitEnv`
  (`PusherULIDEnv`) for `PushedByULID` and for attributing resolves
  (`allocate.go:400`). A catch-up by someone else does not have it, so
  pre-receive writes it on the push's `review_pushes` row, with the push's
  own id and the manifest blob it carries, before git commits anything.
  The push id is the receive-pack's token, and a manifest push to a
  cut-over repo needs one: the transport fails the receive-pack when it
  cannot mint a token (today `transport.go:112` ignores the `ulid.New`
  error and runs without one), and pre-receive refuses a manifest push
  that arrives with no token. A catch-up reads the pusher from the newest
  row for the blob; with no row (after a restore) the patchset is
  attributed to the system user, as `snapshotPatchset` already does for
  an unknown pusher (`allocate.go:613-616`), and resolves are reported
  failed.
- The base branch: from the stored records and the repo's policy, as
  today (`recordedStackBase`).
- The branch tip: `checkManifestAgainstBranch` (`allocate.go:193-208`)
  compares the manifest's `branch_tip` with the pushed branch tip.
  Pre-receive already ran that check for the push, and a later plain
  branch push can have moved the branch since, so a catch-up skips it.
- The quarantine environment: not needed. By post-receive the objects are
  in the main object store, and catch-up reads them there.

**The client's output.** `gs` parses `gs-patchset` and `gs-resolved`
lines from the push (`internal/gs/push/push.go:255-330`). Missing
`gs-patchset` lines only change what it prints (`printPushResult`,
`cmd/gs/commands_change.go:549-553`); nothing is decided from them. Missing
`gs-resolved` and `gs-resolve-failed` lines matter more: the client
clears its pending-resolves file once the push is accepted
(`push.go:247`), so a resolve that failed would go unreported. Hence the
stored output. When a catch-up has not happened by the time
post-receive gives up (Postgres down or past its deadline), the client
gets "the push is saved; its review records will be written shortly"
and no lines; `gs sync` shows the patchsets later.

**A failed catch-up refuses.** Any catch-up failure refuses the push or
operation that ran it. Going ahead would fold the unrecorded push into
the next one and lose its resolves, which only the newest manifest blob
carries (`allocate.go:392-410`) and which its client has already
forgotten (`push.go:247`); an operation would plan on stale records. A
transient failure (Postgres unreachable, a deadline) refuses with
"review storage is unavailable, try again". Any other failure (an
unreadable manifest, a bug) refuses with "the last push to this branch
could not be recorded: <error>; an operator can run `gsadmin reviews
skip-push <repo> <branch>`" and counts a strike on the branch's row.
Strikes drive only the message and the alarm: after three in a row the
`review_catchup_failing` alarm holds. The minute job keeps retrying a
refusing branch, and a success clears its count. Nothing is dropped
silently, and no other branch is affected.

**`skip-push` force-records.** Stamping `recorded_manifest` alone would
leave the records behind the manifest, and a land plans from record tips
(`landing.go:138-146`, `store/stack.go:26-50`; `stackFullyCovered` checks
only the top review, `land.go:406-419`), so it would land stale content
without a word. Instead, after showing what it will write, `skip-push`
appends, for each manifest row whose tip differs from its review's latest
patchset, a system-attributed `force_push` patchset and its pin, without
`Classify`, and then sets `recorded_manifest`. The `force_push` kind
resets the review's LGTMs, as it should for content nobody classified.

**The land checks the records against the manifest.** `BuildPlan` refuses
when a landing review's latest patchset tip differs from its manifest
row's tip: "the review records are behind the manifest; push again". That
guards anything that leaves records behind, a restore included.

**A branch delete** deletes the branch's description in post-receive,
best effort, as today (`hooksocket.go:420-431`). The minute job also
deletes descriptions of branches that no longer exist. A branch
recreated before the job runs keeps its old description, which is
today's behavior. Plain branch pushes, deletes included, need no
Postgres and keep working while it is down.

**After the flip** the manifest ref is a `repo_refs` row, and catch-up
compares against it. The storage design's pending-push replay finishes
post-receive's work for a push whose post-receive never ran, from the
`repo_push_pending` rows `refstore.Commit` writes in the ref transaction
(`refstore/pending.go`). Its review half becomes a catch-up of the
branches whose refs such a `repo_push_pending` row lists, which is
idempotent, so it needs nothing else. Later, the recording could run in the same
transaction as the ref commit: classification before the transaction,
records written beside the ref rows. That needs a seam in
`refstore.Commit` for extra statements and is not part of this plan.

### Stack operations and lands

They keep holding the repo lock and their current order (rule 1), open
one handle after the lock, catch up their branch (rule 6), and group
their contiguous record writes (rule 3).

Two operations read through a handle before they take the repo lock
today and must close it first (rule 4): `RecoverLands` checks
`HasPending` (`recoverlands.go:23`) before `repolock.Acquire` (`:30`), and
`Rebase` loads its review (`restack.go:39`) before `repolock.Acquire`
(`:56`). Each closes the handle, takes the lock, and opens a new one.

A land with journals in Postgres:

1. Insert the journal row (its own `Apply`).
2. Pin restacked tips and push the mirror.
3. Move the base: still the linearization point, in git.
4. One `Apply`: the records, each with today's whole-record CAS against
   its plan-time version, and the journal row's delete.

`ReconcilePending` reads `land_journals` instead of listing staging refs,
so the check that runs on review reads (`recoverlands.go:23`) is a query
with no git and no lock. Finishing a journal it finds still takes the
repo lock.

### CI requests

`RequestCI` inserts the row under the repo lock, as today, after catching
up the review's branch. `DropCIRequest` becomes `DELETE ... WHERE num =
$1 AND tip_sha = $2`, the same compare-and-delete with no git and no repo
lock. The mirror still pushes the tip to `gitstack/ci/R<n>` on GitHub by
its sha; the patchset pin keeps that commit.

## Reads

The `gitserver.Reviews` methods keep their signatures. Behind them, for a
cut-over repo:

| Read | Today | After |
|---|---|---|
| One record | `rev-parse` + `cat-file` | one row |
| All records of a repo | `for-each-ref` + `cat-file --batch` | one query, filtered by status or branch in SQL, ordered by id as text |
| Comments, threads, LGTMs of a review | replay of every op ref, one process per op | one query ordered by author and seq, same fold |
| Signals and approvals of many reviews | scan of all `refs/reviews/`, cached by tip | one query for the reviews asked, by kind, no cache |
| Review page ETag | hash of meta blob id and every op ref tip | hash of the record versions and last op seqs, the manifest blob id and the base policy tree |
| `RepoFacts` fingerprint | hash of `refs/heads/` and `refs/gitstack/` | the same hash plus `records_version` |
| `ReviewIndex` fingerprint | hash of the record and description refs | `records_version` |
| `ReviewForCommit` | every landed record, then a range walk | indexed lookup on `landed_commit_sha`, the range walk only when that misses |

Reads that need code still read git: diffs, the uncovered commits of a
stack, the manifest, the base branch's policy files. After the flip,
review lists, comments and LGTMs need no cache sync, and the review page
needs one only for its diff.

Reads do not catch up. A branch with a push not yet recorded shows its
records as of the last catch-up until the push's post-receive, the next
operation or the minute job records it.

The parked review-state copy for the dashboard
([2026-10-10-review-state-copy.md](2026-10-10-review-state-copy.md),
#305) loses most of its reason: the review half of `RepoFacts`, `Signals`
and `ReviewIndex` becomes plain queries. Only the git half (manifests,
uncovered commits, policy files) would need a copy at step 7. Rewrite
#305 after this lands.

## When Postgres is down

The server always starts, whatever Postgres is doing (the lesson of the
2026-10-19 outage).
It reconnects in the background. Which side a repo is on comes from its
`cut_over` flag in Postgres. The server keeps each repo's flag in memory
once it has read it: it is the only writer of flags (the flip runs under
its own locks, and the rollback runs with the server in maintenance), so
the cached value cannot disagree with Postgres. A git-side repo whose
flag was read since the server started keeps working through an outage,
so a Postgres blip between a push's pre-receive and post-receive does not
lose a git-mode push's record. Only a repo whose flag has not been read
since start is refused while Postgres is unreachable. That is accepted
for the transition window: every repo is cut
over in one session. The cache also means a server that cached a repo as
cut over refuses to import it again (`Conn.Import` checks the cached flag
before Postgres's) until it restarts: after a point-in-time restore to
before a flip, the reimport waits for the restart the restore runbook
makes anyway.

| | `GITSTACK_REVIEW_DATA=git` | `postgres`, Postgres up | `postgres`, Postgres down |
|---|---|---|---|
| Review reads and writes | git | cut-over repos: Postgres; others: git | cut-over repos, and repos whose flag has not been read since start: refused with "review storage is unavailable, try again"; git-side repos already read: git |
| Manifest pushes | as today | cut-over repos: catch up, validate, record; others: as today | the same split as the row above |
| Plain branch pushes (deletes included), clones, fetches | as today | as today | as today |

This changes two statements in the storage docs, updated in step 13:

- `docs/operations/storage-shadow.md:27,35` says the server starts when
  Postgres is down and copies wait. Still true; add that review data on
  cut-over repos is unavailable meanwhile and manifest pushes there are
  refused.
- Known limit 6 (`2026-10-17-cloud-storage.md:1879`) says high
  availability is not needed while the volume is the truth. For review
  data Postgres is the truth from the first cutover. Point-in-time
  restore is required before it (Railway Pro); high availability stays
  at step 6, and until then a Postgres outage is a review outage.

## SQLite app tables

This does not need the app tables ported first. Nothing here joins with
them: today's joins (author handles, PR links, issue links, reverted
reviews, automerge, activity counts) happen in Go against git data, and
they keep happening in Go against Postgres data. Keys are the repo ULID,
review numbers and user ULIDs. The tables that point at reviews keep
doing so by id, with no foreign key, as they do now:

- `gh_pull_requests.review_id` and `gh_review_issue_links` (migrations
  00004, 00007)
- `reverted_reviews` (00041)
- `user_activity_days.approvals`, rebuilt from `gitserver.Approvals`
  (`activity/backfill.go:80`)
- `stack_automerge`, keyed by branch (00009)

No write needs to commit in both databases at once. `/submit` already
writes the op (git today, Postgres after) and then the activity count in
SQLite as two steps (`reviews_submit.go:165, 324`).

The review tables go in Postgres now, and the port (storage step 5) stays
as planned. At step 5 these tables are already where the app tables are
going.

## Cutover

The data is small (the gitstack repo has 1,956 records and 258 op refs),
so there is no backfill and no old-client support. Each repo moves on its own.

**Prerequisite:** production Postgres on Railway Pro with point-in-time
restore. Until then nothing is cut over: Postgres would hold the only
copy of review data.

### The setting and the flag

- `GITSTACK_REVIEW_DATA=postgres` means "use Postgres for repos that are
  cut over, and cut the rest over". `git` means every repo is served from
  git, whatever its flag says, and nothing is cut over; it is the
  default until cleanup.
- A repo is cut over when its `review_repos.cut_over` flag is true. The
  flag is the only routing state; nothing on the volume says which side a
  repo is on.
- Until cut over, a repo is fully on git, reads and writes. The server
  never clears a flag; only the rollback below does, by hand.
- The import job never imports a repo whose flag is true. After a
  point-in-time restore to before a repo's flip, the flag is false again
  and the job reimports the repo from git. That is correct: the restore
  already lost the Postgres writes made after that point, and git holds
  everything up to the flip.

### Cutting one repo over

1. **Import**, with no lock: one `for-each-ref` over the meta refs, op
   refs, descriptions, counters, journals, CI requests and manifests,
   hashed as the fingerprint; every record through `LoadReview`
   (validated as today), stored as is with version 1; every op ref in
   chain order, each commit's ops in the order the git reader uses
   (`ls-tree`, so `op-1000.json` sorts before `op-101.json`), which is
   what the parity check compares against; one bundle per commit, `at`
   from the commit time; descriptions; CI requests; for every stacked
   branch, `recorded_manifest` and its body set to the current manifest,
   unless a row of that manifest names a review with no record, in which
   case `recorded_manifest` stays null so the first catch-up records it;
   `next_review` above the highest review number in `_next_id`, the
   records, the pins, the manifests and the SQLite columns that name
   reviews (as `raise-counters` computes it), and `next_push` above
   `_next_push_id` and the highest `P<n>` in the records. An import
   replaces whatever rows the repo already had in Postgres, except that
   it never lowers an existing counter: after a restore to before a
   repo's flip, git's counters stopped at the flip, while `raise-counters`
   may already have raised Postgres's.
2. **Parity check**, in the same transaction: the git side is the data
   the import's pass read before the transaction began, and only the
   Postgres side is read inside it (rule 2). For every review, the record
   from Postgres equals the record from git, and the folded projection
   (comments, thread states, LGTMs, re-review requests) is equal; for the
   repo, `Signals`, `Approvals`, every description and every CI request
   are equal. Any difference rolls the import back.
3. **Repeat until stable.** Reread the fingerprint. If it moved, import
   again, still with no lock, until two passes in a row see the same
   fingerprint.
4. **Flip**, under the repo lock and the cutover lock held exclusive:
   refuse if any receive-pack for the repo is running (the transport
   counts them per repo, from start to `FinishPush`) or a land journal is
   pending in git (run `ReconcilePending` first). Reread the fingerprint;
   if it moved since step 3, reimport only the refs whose tips changed
   (ops after the imported tip of each op ref, the changed records,
   descriptions and manifests) and check only those reviews. Set
   `cut_over` and `cut_over_at`, and release.

A repo with audit findings (`gsadmin review-audit`) is refused until they
are repaired. That includes records and op logs whose text Postgres cannot
store (a NUL character, invalid UTF-8; see Step 5 as built): the import
reports each as a finding rather than failing partway through.

### The cutover lock

Between the last check and the flag, a git-side review write could
slip in and be lost. The handle closes that gap: `store.Open` takes the
repo's cutover lock shared before it reads the flag and holds it until
the operation closes the handle, so a write that chose git finishes
before the flip can start, and a write that starts after it sees the
flag. The flip holds the lock exclusive. Operations that take the repo
lock take it first and the cutover lock second, as the flip does;
`AppendOps` and `DropCIRequest` take only the cutover lock.

A receive-pack is not one operation: its pre-receive and post-receive
take the repo lock separately, with git committing the refs between
them (pre-receive at `hooksocket.go:362`, post-receive at `:430` and
`:450`). A flip in that gap would hand the
post-receive of a push validated on git to the Postgres side. So the
flip refuses while any receive-pack for the repo is running, and the job
retries it later. A post-receive that does land on the Postgres side
anyway would still be safe: its catch-up compares the imported
`recorded_manifest` with the ref and records what is owed.

Tests: a fault hook between `Open`'s flag read and the operation's
first write runs a flip there, and the test asserts the flip waited and
the write landed on the side the handle chose; a flip attempted between
a push's pre-receive and post-receive is refused; a stack operation that
holds a handle while the flip waits finishes without deadlock. In tests,
the handle records itself in the operation's context and the repo-lock
helper that every `gitserver/local` operation goes through panics if it
is called while that context holds an open handle, so a breach of rule
4 fails the suite.

The lock is in-process. Production runs one server until step 7, so that
is enough; by step 7 every repo is cut over and the git implementation,
with this lock, is gone.

### When it runs

- A job every 15 minutes tries every repo that is not cut over.
- `gsadmin reviews import <repo>` forces one, through an admin route.
- A failed import records its error on the repo's row and raises the
  `review_import_failed` storage alarm; the repo stays on git, fully
  working, and the job tries again.

### Shadow mode during the transition

A cut-over repo's review refs stop changing, so the shadow copies fewer
ref changes and its checks see the same stale review refs every time.
The shadow copies only refs; the review tables are not part of what it
copies or checks.

### Restore and rollback

**Maintenance mode.** The production image holds only `gitstack-server`
and `gs` (`Dockerfile:57-58, 72-73`), and its entrypoint always runs
`gitstack-server serve` (`Dockerfile:105`), so a changed start command
cannot stop the server and there is no `gsadmin` to run. Two additions,
both in step 12:

- `GITSTACK_MAINTENANCE=1` makes `serve` start without serving requests or
  running jobs; it only idles, so `railway ssh` works and nothing
  allocates a review or push number.
- `gitstack-server reviews rollback` and `gitstack-server reviews
  raise-counters`, beside its existing subcommands
  (`cmd/gitstack-server/main.go:156-192`). Run in the container, they
  reach the volume at `/data` and Postgres through
  `GITSTACK_DATABASE_URL` on the private network. (`mage storage psql`,
  through `railway connect`, is for looking, not for this.)

Setting the variable means a redeploy, so the outage lesson applies:
validate the config first (`gitstack-server check-config`, run by
`mage deploy`), and plan it as the outage it already is.

**Fix forward.** In the worst case, roll back by hand:

1. Set `GITSTACK_MAINTENANCE=1` and redeploy: nothing serves, nothing
   allocates, the jobs stop.
2. `railway ssh` into the container and run `gitstack-server reviews
   rollback` for each cut-over repo: it writes the Postgres counters into
   the git counter refs (`_next_id`, `_next_push_id`) with a margin of 100
   when they are higher, and clears `cut_over`. Its counter writes run with
   hooks off, so with the hook log on the storage shadow flags each moved
   counter ref once (`hook_missed`); that is the rollback, not a missed
   writer.
3. Set `GITSTACK_REVIEW_DATA=git`, clear `GITSTACK_MAINTENANCE`, and
   redeploy.

Review writes made since each repo's cutover are not carried into git:
reviews created since then have pins and manifests in git but no record,
and the review audit lists them. A later roll forward reimports from
git, keeping the git writes made in between. It replaces the Postgres
rows of every review git names (a record or an op log) and keeps the rows
of the reviews git names nowhere: those created on Postgres since the
cutover come back as Postgres left them, landed ones landed and titled
(their branches' manifests are recorded as nothing, and the catch-up that
records them finds every tip already recorded). What is lost is what
Postgres wrote to reviews git does name: comments, approvals, patchsets
and edits on reviews that existed at the cutover.

**After a Postgres restore** (point in time, or a rollback that loses
rows), the counters go back to the restore point while the volume keeps
pins and manifests for reviews created after it. A reused `R<n>` would
force-overwrite the old pin (`WritePatchsetPin`, `reviewstore.go:345-351`)
and the old stack's next push would append to the new review
(`allocate.go:305-333`). So the restore runbook adds one step before
serving, run the same way as the rollback (maintenance mode, `railway
ssh`; a restore is already an outage): `gitstack-server reviews
raise-counters` sets each repo's `next_review`
above the highest review number found anywhere: pins and manifests on
the volume (after the flip, in `repo_refs`), and the SQLite tables that
name reviews (`gh_pull_requests.review_id`, `gh_review_issue_links`,
`reverted_reviews.review_id` and `revert_review_id`). `next_push` goes
above the highest `P<n>` in the restored records; a push number reused
after that only merges two pushes in the activity backfill's count
(`activity/backfill.go:65`). `stack_automerge` is keyed by branch and is
unaffected.

After the restore, each branch's `recorded_manifest` is as old as the
restore point, and its manifest ref is current. The next catch-up records
the difference in one step: one patchset per review that moved, however
many pushes it stood for, and reviews whose records the restore lost come
back from the manifest as records with no title (`CommitReviewPush`
already creates a missing record, `allocate.go:333-346`). A branch whose
stack started after the restore point has no `review_branches` row; its
next push records it from nothing. Folding pushes together after a
disaster is acceptable. Comments and approvals written
after the restore point are lost.

This changes two statements in the storage design, updated in step 13:
"The volume is the truth, so nothing is lost"
(`2026-10-17-cloud-storage.md:987`) and "switching back is a config
change" (`:1824`). Neither holds for review data on cut-over repos.

### Missed writers

Two guards for git-side review writes that would be lost after a cutover:

- **Lint.** The review ref code (the meta, description, counter, op-log,
  journal and CI ref constructors and stores) moves into the git
  implementation's package, and a depguard rule lets only that package
  import it. Today 34 call sites in about 20 files reach that code
  directly (`UserRef` 8, `UsersScanPrefix` 3, `MetaRef` 4,
  `BranchDescriptionRef` 3, `refs.NewStore` 5, `RecentOpIDs` 1, the two
  allocators 10); they go through the backend instead. `review/refs`
  keeps what stays shared: pins, the manifest ref, the synthetic
  identities, the plumbing.
- **Alarm.** `review_ref_written` holds when the hook log
  (`repo_ref_log`) shows a committed write, since the repo's cutover, to
  `refs/reviews/*`, a meta ref, a description ref, a counter, a journal or
  a CI ref of a cut-over repo. It alarms; it does not refuse. It joins the
  storage alarm list (`docs/operations/storage-shadow.md:467-480`), so
  the existing "Storage: alarm" PostHog alert covers it, with
  `review_import_failed` and `review_catchup_failing`. It needs the hook
  log on in production, which it is, until cleanup.

### Cleanup

Once every repo has been cut over for a week with no
`review_ref_written` alarm, and before step 6:

1. Retire the `review_ref_written` alarm.
2. Delete the old refs with one declared bulk delete through `gsadmin`
   (2,220 in the gitstack repo). The shadow copies the deletes as
   tombstones, and the bucket keeps the objects 45 days or more.
3. Delete the git implementation, the chooser, the
   cutover lock and the flag cache, the import job, the setting,
   `gsadmin reviews import` and `gitstack-server reviews rollback`.
4. Update the storage design: known limit 1 done, the "How git's data
   splits" and "Comments, approvals and other review writes" sections,
   and the list of writers that hold no lock.

There is no daily git-versus-Postgres check: after a repo's first new
write the two differ by design.

### Cleanup as built

Built 2026-10-31, in the stack after the week of watching:

- **The alarm.** `review_ref_written` is gone from `server_health`, the
  storage alarm list, the storage-shadow runbook and refstore
  (`ReviewRefWrites`). It had to go before the purge: the purge's deletes
  are committed writes to review data refs, which it counted.
- **The cutover machinery.** The import (`review/cutover`,
  `store/git_import.go`), the import job, the flip and a new repo's
  cutover, the running receive-pack count, the cutover lock, `gsadmin
  reviews import` and its admin route, `gitstack-server reviews
  rollback`, git mode's start check, and the `review_import_failed`
  alarm. `gitstack-server reviews raise-counters` and
  `GITSTACK_MAINTENANCE` stay for a Postgres restore; raise-counters now
  reads the review numbers pins and manifests name
  (`store.PinnedReviewNumber`), since the git counters are going.
  `store.Cutover` shrank to `store.RepoAdmin` (state, delete, raise
  counters), which the review data node installs beside the Chooser.
- **The git implementation.** `review/store/git*.go`, `store/gitrefs`
  and the depguard rule that fenced it, the git push log stubs,
  `Handle.RecordsInRefs` and `Handle.CatchesUp` with every branch on
  them (the post-receive recording from the push's own manifests,
  `CommitReviewPush`; the facts' git descriptions; the git counter raise),
  and the contract suite's git side. `store.Open` asks the installed
  Chooser and refuses with `ErrUnavailable` when there is none; the
  server's Chooser (`reviewdb.Conn.Choose`) serves every repo from
  Postgres and reads no flag. A repo row the server makes is marked cut
  over (`review_repos.cut_over`), so a build from before the cleanup,
  rolled back to, serves a new repo from Postgres too. The column stays
  until the schema change.
- **The setting.** `GITSTACK_REVIEW_DATA` is no longer read for routing.
  A server with it still set starts as one without it and logs a
  warning; `check-config` reports it as a warning and fails nothing.
  Review data needs `GITSTACK_DATABASE_URL`, and a server without it
  refuses review data on every repo (the `config_error` alarm). Since
  2026-11-27 the variable is not read at all, and review data takes its
  database from `config.AppDBConfig`, as the app tables do.
- **The tests.** Every review test runs on Postgres: the store package's
  own tests moved to `store_test` over `reviewdbtest`, the integration
  suite and the browser e2e run on Postgres with no switch
  (`GITSTACK_TEST_REVIEW_DATA` is gone), and the git-only tests and
  goldens (`demo_refs.golden`, `pr_materialize_git_refs.json`,
  `review_writes_git*.json`, the git ETag inputs, corrupt description
  blobs) are deleted. `TestDeployedGitJournalRecovers` went with them:
  no land journal was in git at the cutover.
- **The purge.** `gsadmin reviews purge-refs <ns>/<name>... | --all`
  counts, per repo and by kind, the refs `store.OldReviewDataRef` names
  (op logs, record meta refs, descriptions, both counters, land journal
  and CI request refs), and with `--delete` (confirmed by `--yes`)
  deletes them through `POST /api/v1/admin/repos/{ns}/{name}/purge-review-refs`
  (`gitserver.RepairPurgeReviewRefs`), under the repo's write lock, 50
  refs per `update-ref` so a write under the storage core's lease stays
  within the commit step's per-process delete cap. Pins, manifests and
  branches are never touched. A repo with such refs whose rows were
  never marked cut over is refused. The deletes run through gitcmd, so
  the hook log records each and the shadow's copy commits them to the
  ref rows as tombstones; the bucket keeps their objects. With the purge
  done, the command, its endpoint and the repair were removed on
  2026-11-27.

## Order of work

Counted from the code at `d59ec7e3`. Steps 1 to 12 land on their own
with `GITSTACK_REVIEW_DATA=git`, so each leaves production working.

| Step | Work | Size |
|---|---|---|
| 1. Backend interface, handle, git implementation | The interface and `Apply` in `review/store`; `Open` and the handle; today's code moved behind it; the depguard rule | About 30 methods; the ref code in `review/refs` (`store.go`, `tip.go`, `allocator.go`, 4 constructors in `ref.go`) and the journal and CI ref code moved; 34 direct call sites in about 20 files rerouted |
| 2. Postgres implementation | Tables, goose migrations, queries; one contract suite over both implementations | 8 tables, about 35 queries, 1 goose set, 1 depguard edit |
| 3. Postgres wiring | Pool that reconnects in the background, deadlines, the per-mode refusals, `check-config`, sandbox, test wiring | 1 node, 1 config check, `mage sandbox up`; `pgtest.Main` in the 18 test packages that touch review data (139 test files import the review packages) |
| 4. Records onto the backend | `store` record functions; `v<n>` versions | 92 call sites in 29 files, 19 in `gitserver/local`, including `CompactOpenPositions` (`carve.go:53`, `restack.go:334`, `land.go:102`); `ReviewRecord.Version` and `ApplyJournal`'s snapshot map keep their meaning with the new token |
| 5. Ops onto the backend | `AppendOps` with the LGTM reset-kind check, the 3 system writers, the projection readers, resolves by `comment_id` | 1 write path, 3 direct `AppendBundle` callers, 13 read sites, `allocate.go:740-789`; the folds unchanged |
| 6. Descriptions, counters, journals, CI requests | | 15 description sites (with `local/seed.go:82`); 10 counter sites; the journal functions in `landing.go` (write, read, list, `HasPending`, delete) behind 4 `ReconcilePending` callers; `ci.go`'s 4 functions and the land check's read (`land.go:346-355`) |
| 7. Catch-up | `CommitReviewPush` split into classify (git) and record (`Apply`) driven by (recorded manifest, current manifest); `serverRecordedTip` for new rows; pusher rows in pre-receive; stored output; the minute job; failure counting, refusal, `gsadmin reviews skip-push` (force-recording), `BuildPlan`'s records-behind refusal | `allocate.go:228-413`, `allocate.go:553-560`, `handlePreReceive`, `handlePostReceive`, `recordReviewPush` and the server push (`serverpush.go:199`), the 3 primitives (9 call sites) setting `recorded_manifest`, 1 job, 1 command, 1 alarm, `landing.go:138-146` |
| 8. Units of work and catch-up first | `Apply` around contiguous record writes; catch-up after every repo lock that acts on a branch; the two handle-before-lock sites | Grouped: push recording, land apply (`landing.go:519-534`), split, fold, reorder (`restack.go:214-417`), carve (`carve.go:53-87`), `EditReview`, `SetDescription`. Kept per write: create, abandon, rebase, revert, settings, the PR paths. Catch-up first at the 22 `gitserver/local` operations that take the repo lock, pre-receive and `RequestCI`; `recoverlands.go:23-30` and `restack.go:39-56` reordered |
| 9. Caches out, batches by kind | Delete the projection caches; LGTM-only and body-less op queries; the query-count test | `lgtm_batch.go`, `approvals.go` (3 cached entry points); 1 test over the dashboard, review page, history filters, stacks list and repo home |
| 10. ETags, fingerprints, audits | Versions in ETags; `records_version` in the fingerprints (done in step 4); dangling-patchset finder, review audit and stack heals through the backend | `snapshot.go:234-288`, `facts.go:87-104`, `reviews.go:201-238`, `dangling.go`, `audit.go`, `stackheal.go` |
| 11. Fixtures, seeds and goldens | | `reviewfixture`, `ui/server/internal/fixtures` (3 files), `local/seed.go`, `demoseed` and its refs golden, `httpapi/testdata/review_writes.json`, `githubinbound/testdata/pr_materialize.json`, `test/integration/comments_test.go`; `magefiles/seed.go:245-262` checks only pins and stays |
| 12. Cutover machinery and guards | Flag and its in-process cache, running receive-pack count, stable-fingerprint import and parity check (counters never lowered), 15-minute job, `gsadmin reviews import`, `GITSTACK_MAINTENANCE`, `gitstack-server reviews rollback` and `raise-counters`, the lock-order assertion, 3 alarms with their docs rows; drop review reads from `gsadmin --data-dir` | 1 lock, 1 job, 1 command and admin route (`import`), 1 maintenance mode in `serve`, 2 `gitstack-server` subcommands (`main.go:156-192`), 3 alarms, 3 rows in the storage-shadow alarm table; `barerepos.go:27-53`, `direct.go:83,200,204` |
| 13. Copy and docs | Remove the plain-refs claim; fix the skill; the storage docs' statements | `site_home.go:237-238`, `README.md:55`, `docs/operations/production.md:233`, `docs/operations/backup-and-recovery.md:12,79`, `docs/operations/metadata-files.md:5-7`, `storage-shadow.md:27,35`, `2026-10-17-cloud-storage.md:987,1824,1879`; `internal/gs/skill/gitstack.md:348-350` and a `gs` release |
| 14. Railway Pro with PITR | Joel's change on Railway | Prerequisite for step 15 |
| 15. Cutover and cleanup | Before the first production flip: a forced `gsadmin reviews import` dry run on a copy of the gitstack repo first (the flip's lock wait and passes at about 2,000 records), then `GITSTACK_TEST_REVIEW_DATA=postgres mage test integration` and `GITSTACK_TEST_REVIEW_DATA=postgres mage ui e2e` on the exact commit being deployed (CI runs neither in postgres mode). Then set `postgres`; a week with no `review_ref_written`; retire the alarm; bulk delete; delete the git implementation | 1 setting, 1 bulk delete, the removals listed under Cleanup |

Notes from building the steps:

- **Step 2 as built.** The eight tables, one goose set
  (`reviewdb_goose_version`) and the queries behind every `Backend`
  method; `review_branches`, `review_pushes` and the cutover columns are
  created but have no queries until steps 7 and 12. Every write locks the
  repo's `review_repos` row first, not only those that bump
  `records_version`. The contract suite pins two git behaviors that were
  accidents (a kind-filtered `ReviewsOps` no longer returns empty author
  lists; `SetCIRequest`'s refusal is `ErrContention`). Known differences:
  Postgres keeps op logs only under `R<n>` ids (git also accepts legacy
  `I<change-id>` ones), refuses an op or journal body that is not JSON,
  checks a `Unique` bundle against every op of its author rather than
  the last 200 bundles, and returns a description's `updated_at` in UTC.
  One is reachable by a user: `jsonb` cannot store a `\u0000` escape, so a
  comment body holding a NUL character, which git stores today, would be
  refused. Step 5 decides between refusing NUL in op validation for both
  sides and keeping op bodies as `text`. Two more of the same kind: the
  `text` column `stack_descriptions.description` refuses a NUL and
  invalid UTF-8, and `jsonb` refuses invalid UTF-8 in a raw op body, all
  of which git stores. The recommendation already recorded for step 5:
  refuse NUL (and invalid UTF-8) in validation on both sides, for op
  bodies and descriptions alike, so the two sides refuse the same input.
- **Every write locks the repo's row.** Every `reviewdb` write takes the
  repo's `review_repos` row first, so units of work on one repo run one
  at a time: a comment append waits behind any unit in flight on its
  repo, a land's record apply included. Rule 2 (no git inside a
  transaction) keeps every unit short, and that is what keeps the wait
  cheap; a unit that ran git inside its transaction would hold every
  comment on the repo for as long. "Waits" assumes units of 5 seconds:
  a unit given more (a catch-up of a big stack, or a land of one, up to
  30 seconds, `store.WithUnitTimeout`, steps 7 and 8) can hold the row
  longer than a comment's own 5-second unit lasts, and a comment append
  on that repo meanwhile fails its unit and answers 503 "review storage
  is unavailable, try again" instead of waiting.
- **Step 3 as built.** `GITSTACK_REVIEW_DATA` is read by the config
  (`config.ReviewDataConfig`): unset or `git` is git, `postgres` needs
  `GITSTACK_DATABASE_URL` (the shadow's database). No value stops the
  server; one it cannot use (an unknown mode, `postgres` with no URL or a
  URL of another kind) is a `ConfigError`, and the server then refuses
  review data on every repo rather than guess a side, since serving a
  cut-over repo from git would show stale data. `gitstack-server
  check-config` reports `review_data` and fails on such a setting, so a
  deploy never ships it. The review data node
  (`internal/server/nodes/reviewdata`) installs nothing in git mode; in
  postgres mode it calls `reviewdb.Connect`, which tries once for up to 3
  seconds and then retries in the background with a backoff to 30
  seconds, and installs `Conn.Choose`. What step 3 refuses, by mode: with
  `git`, nothing. With `postgres` and Postgres answering since start,
  nothing: no repo is cut over before step 12, so `Choose` serves every
  repo from git. With `postgres` and Postgres not yet answering since
  start (no flag can have been read), or a review data setting in error,
  every `store.Open` refuses with `store.ErrUnavailable`: the API answers
  503 `review_storage_unavailable` (API commits included), the web UI a
  plain 503, and pre-receive refuses a manifest push (it opens the handle
  its post-receive will, with the repo's ID, so no accepted push loses its
  record); plain branch pushes, clones and fetches are untouched. A
  setting in error also raises the `config_error` storage alarm
  (`review_data_config_error` in `server_health`) and a failing Review
  data check on the admin console, since a variable changed on the
  Railway dashboard skips check-config; that alarm is what makes refusing,
  rather than falling back to git, safe to keep. The path-taking store
  functions (`store.LoadReview(ctx, bare, ...)` and the like) still open
  git handles directly and are not refused, until steps 4 to 6 move their
  callers onto `Open`. Once Postgres has answered, a later outage is not
  refused in step 3; the flag read in `Choose` (step 12) brings that, as
  the table under When Postgres is down says. Tests: `reviewdbtest.Main`
  gives a package a database of its own, migrates it and installs the
  postgres-mode chooser; the 18 in-process packages whose tests read or
  write review data call it (`review/projection`, `landing`, `aggregate`,
  `cirun`, `proposal`, `gitserver/local`, `gitserver/contracttest`,
  `hooks/socket`, `httpapi`, `githubinbound`, `demoseed`, `activity`,
  `adminstate`, `gitcallbacks`, `nodes/seednode`, `nodes/httpapi`,
  `ui/server`, `ui/designkit`), and the integration suite runs its server
  with `GITSTACK_REVIEW_DATA=postgres` on a database of its own.
  `review/store` keeps git only (its tests are the git implementation's
  own, and its internal `TestMain` cannot import `reviewdb`), `reviewdb`
  has its own `pgtest.Main`, and the browser e2e run stays on git.
  `pgtest` now sweeps `gst_*` databases older than a day that killed test
  runs left behind. Every sandbox runs with `GITSTACK_REVIEW_DATA=postgres`
  on its own database.
- **Step 4 as built.** The record functions take the operation's handle
  instead of a bare path: `SaveReview`, `Mutate`, `MutateRecord` and
  `AppendPatchset` take a `*store.Handle`, `DeleteReview` the handle and
  the bare path (the patchset pins stay in git), and the readers
  (`ListReviews`, `OpenStack`, `NextOpenPosition`, `StoredStackBase`,
  `BranchHasOpenReviews`, `CheckStackBase`, `DependentStacks`,
  `CheckStackHome`, `CanonicalManifest`) a `store.Reader`, so a unit of
  work can pass its Writer to them later (step 8); the ones that also read
  the manifest or branches take the bare path beside it.
  `CompactOpenPositions`, `FindDanglingPatchsets` and
  `RepairDanglingPatchsets` take both. `LoadReview`, `ListReviewRecords`
  and `ListReviewIDs` are the handle's own methods; their path forms are
  gone. The repo-wide dangling-patchset scan reads through the handle too:
  on git it still skips a record that fails to load, and Postgres checks
  every record on save. `landing`'s `BuildPlan`, `ApplyJournal`,
  `CommitLand`, `CommitLandPushing`, `RebaseReview`, `ReconcilePending`,
  `WriteJournal` and `HasPending`, and the hooks' `ValidateReviewPush`,
  `CommitReviewPush` and `ReconcileBranchPushState`, take the
  operation's handle, and `ReconcileRepoPushState` takes a `store.Repo`
  and opens one after the lock. Every `gitserver/local` operation opens
  one handle with the repo's ID after the repo lock and threads it through
  its helpers; a read without the lock opens one per call. Pre-receive
  opens its handle under the lock and keeps it through the reconcile and
  the validation (step 3 opened one to probe and closed it), post-receive
  opens one for the recording. `RecoverLands` and `Rebase` now close the
  handle they read through before `repolock.Acquire` and open a new one
  after it (rule 4), which the table gave to step 8. Path forms stay only
  for the descriptions (step 6) and the review audit and prune, which
  inspect the git meta refs themselves (step 10).

  Version tokens: `store.Record.BlobSHA` is `Record.Version`,
  `landing.Plan.Blob` is `Plan.Versions`, and `ApplyJournal` compares
  against the plan's versions; the journal keeps its `blob_snapshot` key,
  which now holds a version of either spelling. An operation reads a
  record, its CAS token, the land plan's snapshot, the `ReviewsChanged`
  records and the review page ETag's record versions through the one
  handle it holds, so a token is only ever compared with tokens from the
  same implementation. Git versions are still blob ids; nothing in git
  mode changes.

  Of the 7 `store.Open` sites with no repo ID, 6 are gone: the land
  journal functions and the push's counter now use the operation's handle
  (`landing.go:432,628,665,735`, `allocate.go:278`), and `reviewfixture`
  opens with the ID its directory is named for. `projection/combined.go`
  is the one left (step 5). The hooks open with the ID whenever the
  transport names the repo, which the server always does. Handles still
  opened while an operation holds one: the projection reads inside
  operations (abandon's and the push's LGTM resets, the push's resolves,
  the land's LGTM facts, `BranchManifest`'s signals, `Snapshot`'s
  projections), step 5; the description functions, which open git
  handles of their own (`CommitReviewPush`'s manifest delete, the land's
  and `FollowBranchDelete`'s branch delete, the create form's description,
  `SetDescription`), step 6. An API commit (`CommitFiles`) opens handles
  one after another (the carve, the server push's pre-receive and
  post-receive halves, the carve's rollback) but never one inside
  another; the push path's rework (step 7) can give it one.

  Fingerprints (moved here from step 10): `Reader.RecordsVersion` is a
  token that moves on every record and description write and not on an
  op append. Postgres returns `records_version` as `v<n>`; git returns the
  hash of the record and description refs that `ReviewIndex` always
  computed, so its value does not change. `ReviewIndex` takes it as its
  fingerprint (on git still one for-each-ref when unchanged), and
  `RepoFacts` adds it to its ref fingerprint when the records are not git
  refs (`Handle.RecordsInRefs`), so a warm dashboard on git still costs
  one git process per repo. A record that does not load is
  `store.ErrInvalidRecord` on both sides, and the narrowed dangling scan
  skips only those and absent records; any other failure (a closed
  handle, an outage) fails it.

  Tests: `reviewdbtest` installs a Chooser that serves the records from
  Postgres and the rest of the review data from git, for every handle
  opened with its repo's ID, so the moved call sites run against Postgres
  in all 18 review test packages, `ui/server` and `hooks/socket`
  included. A unit of work begins its Postgres transaction at its first
  record read or write, so one that touches no record holds none and git
  work before its first record runs outside it (rule 2); a unit whose
  function never returns (a panic, `t.FailNow`) rolls it back on the way
  out. The Chooser also fails the package on a leak: a record read or
  written through a handle opened without the ID on a repo whose
  directory is named for one, or a record ref in git in a repo it serves
  from Postgres, found by reading the ref files (no git process) on each
  open and, for every repo a test opened through `storetest`, when the
  test ends. Test repos reuse their
  names' ids in fresh directories, so the test rows are keyed by the id
  and the bare path (`id@hash(path)`) where production keys them by the
  id alone; that can make a test fail where production would not (a
  fixture that moves a repo moves its rows with `storetest.MoveRepo`), but
  it cannot hide a production bug, since every row a test reads was
  written under the same key. A test reads and seeds records by path
  through the shims in `storetest` (`LoadReview`, `SaveReview`,
  `MustOpen` and the like), which open with the id the repo's directory is
  named for (or one `storetest.UseRepoID` gave it) and fail the test for
  any other repo unless it called `storetest.UseGit`. The hook tests' repos
  are named for an id and their hook calls carry the repo's `RepoEnv`, so
  `ValidateReviewPush`, `CommitReviewPush`, `ReconcileBranchPushState` and
  `ensureReviewRepos` run on Postgres. Four tests run on git
  (`reviewdbtest.OnGit`): the demo refs golden and the PR materialize
  golden (step 11) and the admin review audit golden and prune (step 10).
  `gitserver/contracttest` runs its suite twice, `TestLocal` with the
  records on Postgres and `TestLocalGit` all in git, and
  `TestReviewRecordsOnTheBackend` pins that `gitserver/local`'s tests keep
  no record in git. A test's swap of the Chooser puts back the one it
  replaced (`store.UseChooser`'s release). The integration suite and the
  browser run stay on git. `store.GitBackend` serves the test Chooser and
  `storetest.MoveRepo`; forbidigo bans it everywhere else, with its own
  rule beside `NewHandle`'s.

  Found by the Postgres runs and left for later: the base-branch bootstrap
  check (`hasGitStackBranchState`, `hooksocket.go`) looks for
  `refs/gitstack/reviews/`, which on Postgres still holds the patchset
  pins but not a review carved and never pushed. It reads records through
  git refs, so step 7 (which reworks pre-receive around the recorded
  manifest) or at the latest step 12 (before any repo is cut over) moves
  it onto the handle.
- **Step 5 as built.** The `Backend` interface gained no method: its op
  half (`AppendOps`, `ReviewOps`, `UserOps`, `ReviewsOps`, `OpVersions`,
  `CommentReview`) was there since step 1, and step 5 moved the callers
  onto it. Every `projection` reader (`ProjectReview`, `LGTMState`,
  `LGTMStates`, `SignalStates`, `OpenThreadCounts`, `Approvals`,
  `ResolutionState`, `ReReviewRequests`, `LookupCommentByID`, the
  `Walk*` functions) and `aggregate.ReviewSignals` take a `store.Reader`
  (the operation's handle, or a unit of work's Writer) instead of a bare
  path, and nothing in `projection` opens a handle, so
  `projection/combined.go`'s ID-less `Open` is gone. The 13 read sites
  pass the handle they hold: the push's LGTM reset and resolves
  (`hooks/socket/allocate.go`), abandon's LGTM reset, the land's LGTM
  facts, `BranchManifest`'s signals, `Snapshot`'s two projections; the
  reads with no operation around them (`Signals`, `Approvals`,
  `Comment`, `OwnComment`, `LGTMs`) open one with the repo's ID per call.
  The folds are unchanged. The batch caches stay until step 9, keyed by
  review id and op version alone: a version already pins its ops (git's
  names the op refs' commit ids, Postgres's is a seq the table hands out
  once).

  The three system writers read and write in one unit of work, through
  its Writer: the push's and abandon's LGTM resets fold the LGTM state
  and append the withdrawals in one `Apply`, and a resolve a pushed
  manifest carries finds its review with `CommentReview` (an index
  lookup on Postgres, the same full walk as before on git), then folds
  that review to check the comment is live, so a deleted comment is
  still "not found on any review". Git's `CommentReview` walks every op
  log, legacy `I<change-id>` ones included, so a pushed resolve of a
  comment that lives on a legacy-id op log now appends its resolve there,
  where the old walk, which went through the review records, answered
  "not found".

  `AppendOps` on Postgres refuses an `lgtm_given` when a later patchset
  of a kind that resets LGTMs replaced the one it names
  (`store.ErrLGTMOutdated`; `store.ResetsLGTMs` is the kind check the push
  uses too). It reads the review's patchsets after it locks the repo's
  `review_repos` row, which recording a patchset takes too, so an LGTM
  either commits before the patchset that resets it (and the reset
  withdraws it) or sees that patchset (and is refused). Git does not
  check: its appends take no lock, so the check could not close the race
  there, and production keeps today's behavior until the cutover. The
  contract suite pins both sides (`OpsLGTMOnAResetPatchset`), and the API
  answers 409 `lgtm_outdated` naming both patchsets. The refusal is the
  whole bundle's: comments and resolves submitted with the LGTM are not
  written either. An LGTM that names no patchset cannot skip the check:
  Postgres refuses one below 1 (`ops.ErrInvalidLGTMOp`), and the submit
  API refuses a verdict whose `view_patchset` is below 1 on both sides
  (400 `invalid_lgtm_op`, "view_patchset must be 1 or more for a
  verdict"; `ops.ApplyLGTMGivenOverrides` refused it before too, worded
  differently).

  NUL and invalid UTF-8, as recommended in the step 2 note: `ops.CheckOpText`
  refuses an op holding a NUL character (`\u0000`), a lone surrogate
  escape or bytes that are not UTF-8, naming the field ("body cannot
  contain a NUL character"), and `ops.CheckString` does the same for a
  string. Both implementations' `AppendOps` and `SaveBranchDescription`
  call them, and `store.CheckReview`, which both run on every record save,
  checks a record's title, abandon reason and reviewer entries
  (`ops.ErrInvalidText`), so git and Postgres refuse the same input
  (contract tests `OpsRefuseUnstorableText`,
  `DescriptionsRefuseUnstorableText`, `RecordRefusesUnstorableText`).
  Git's record loads do not check it, so a record git already holds still
  reads.

  What users meet differs from what the store refuses. A JSON request
  never carries invalid UTF-8 or a lone surrogate to the store:
  `encoding/json` turns both into U+FFFD as it decodes, and U+FFFD is
  stored. So at the API only a NUL is ever refused, before anything is
  written: `ops.ApplyServerOverrides`, which every op the API takes
  passes, refuses it, and the comment, reply, edit, delete, resolve, LGTM
  and re-review handlers answer 400 `invalid_text` with the field's
  sentence (submit prefixes the op's index, "op 0: body cannot contain a
  NUL character"). The description API answers the same. The record
  writes check their text before they write anything: create, carve,
  split and fold (title), abandon (reason) and an API commit that opens a
  review (its title) answer 400 `invalid_text`, and so does any stack
  operation whose save the store refuses for it (`internalErr`);
  `EditReview` (retitle, reviewers) maps the store's refusal the same way.
  The web forms read form values, which `encoding/json` does not decode,
  so the description form and the two create forms refuse a NUL or
  invalid UTF-8 description or title with a plain 400. A GitHub pull
  request's title is scrubbed instead of refused (`ops.ScrubString`, NUL
  and invalid UTF-8 to U+FFFD), so a PR always syncs. The web islands
  show the API's message where they show any refusal; `gs` prints the
  API's error body, as it does for every refusal (a shell argument cannot
  hold a NUL anyway). This is the one change to git mode: a NUL in a
  comment, description, title, abandon reason or reviewer that git stored
  before is now refused (and a web form's invalid UTF-8 description, which
  git stored as U+FFFD).

  For step 12: records and op logs git already holds that fail the text
  check cannot be imported as they are. The import reports each as an
  audit finding (`gsadmin review-audit`), like a record that fails
  validation, rather than failing mid-import, and the repo waits for its
  repair like any repo with findings.

  Otherwise git mode is unchanged: the review page ETag's inputs, op
  order, op ids, commit metadata and LGTM resets are as before, and
  `TestCharacterizeReviewWrites` (responses, events, op commits, records,
  git process counts) passes on git with its golden untouched. Two edge
  cases of the resolve lookup differ: a comment whose review has an op
  log but no record now resolves (the old walk went through the records),
  and a read failure during the lookup is reported as itself rather than
  as "not found".

  Tests: `reviewdbtest` serves op logs from Postgres beside the records,
  in the same unit of work, and its leak check now flags an op read or
  write through a handle opened without the repo's ID and an op ref
  (`refs/reviews/<R>/users/<ulid>`) in git; descriptions, counters,
  journals and CI requests stay exempt until step 6. Tests that seeded
  ops through `gitrefs` write through the store. On git: the review
  writes golden (step 11), `TestAppendOps`'s commit pin and the git half of
  `TestLGTMOnAnOutdatedPatchset`; the projection package's fold tests
  keep their op logs in git (`storetest.UseGit`), some under legacy change
  ids only git keeps.

  For step 11: the projection tests left on `storetest.UseGit` are
  `TestLGTMState*` (6), `TestLGTMStatesMatchesPerReviewState`,
  `TestOpenThreadCounts`, `TestApprovals`, `TestWalkUserRef*` (7),
  `TestWalkReviewRefsByReviewID`, `TestWalkChangeRefs*` (3),
  `TestLookupCommentByID*` (4), `TestResolutionState*` (3) and
  `TestReReviewRequests*` (2). Until they move, the order Postgres hands
  ops to the folds in (author, then seq) is covered by the contract suite
  and by the `httpapi` and `gitserver/local` tests that read ops through
  Postgres, not by these.

  The only nested opens left are the description functions, which open a
  git handle of their own while the operation holds one (step 6):
  `CommitReviewPush`'s manifest delete (`hooks/socket/allocate.go`), the
  land's branch delete (`deleteLandedBranch`, `land.go`),
  `FollowBranchDelete`'s branch delete (`github.go`), the create form's
  description (`setBranchDescriptionIfUnset`, `create.go`) and
  `ReviewIndex`'s description reads (`reviews.go`), which the step 4 note
  missed. The other description reads and writes (`Stack`,
  `BranchManifest`, `StackDescription`, `SetDescription`, the seed, the
  branch-delete post-receive) and the review audit and prune (step 10)
  open their git handle with no other handle held.
- **Step 6 as built.** The `Backend` interface gained one method,
  `BranchDescriptions`: every stack description of a repo in one read. On
  git it is the for-each-ref and the load per description that
  `ReviewIndex` always made, and it leaves out (and logs) a description
  whose blob does not load, as `ReviewIndex` did; on Postgres it is one
  query. The contract suite covers it (`DescriptionsListed`) and the
  store's description functions over both implementations
  (`DescriptionsSet`).

  The description functions take the operation's handle:
  `SaveBranchDescription`, `SetBranchDescription`,
  `SetBranchDescriptionIfUnset` (the create form's check and write, now
  one unit of work) and `DeleteBranchDescription`. The path form of
  `LoadBranchDescription` is gone; reads go through the handle's
  `LoadBranchDescription`. The 15 sites: `CommitReviewPush`'s manifest
  delete, the branch-delete post-receive (a handle of its own, under the
  repo lock), the land's and `FollowBranchDelete`'s branch deletes, the
  create form, `SetDescription`, `Stack` (one handle now serves its
  description and its records), `BranchManifest`, `StackDescription`,
  `ReviewIndex` (through `BranchDescriptions`), `RepoFacts`, the seed
  (`local/seed.go`, one handle per stack) and the two fixtures in
  `reviewfixture`. `RepoFacts` keeps its description blobs in the
  snapshot's one cat-file batch when the descriptions are git refs, as
  before, and reads them through `BranchDescriptions` otherwise.
  `BranchManifest` opens its handle before the description read; a handle
  that cannot be opened costs the description there and fails the read at
  the records, the step that failed before. `openBare` now serves only the
  review audit and prune (step 10).

  Counters, land journals and CI requests needed no new call sites: step 4
  had already put the 10 counter sites, the journal functions behind the 4
  `ReconcilePending` callers, `ci.go`'s four functions and the land's CI
  read (`land.go`) on the operation's handle.
  Step 6 moves their tests onto Postgres (below).

  Counters stay monotonic. Nothing sets or lowers a counter on either
  side. Postgres hands out a review number past its counter and past
  every record the repo has (`GREATEST(next_review, max(num)) + 1`), so a
  counter that fell behind its records (an import that did not raise it,
  a restore) still cannot reissue a number a record holds
  (`TestReviewIDsPastEveryRecord`); git's counter is unchanged and does
  not look at the records. Numbers git issued that left only pins and
  manifests behind are not visible to Postgres: raising the counter past
  them is still the import's job (step 12). In production no repo
  allocates from Postgres before step 12, since every repo is served from
  git. Push numbers have only the counter.

  No operation opens a second handle while it holds one. The proof is a
  test-time check rather than a grep: `store.WatchHandles` tells a watcher
  of every handle `Open` returns and of its close, and `reviewdbtest`
  installs one that counts the handles each goroutine holds and fails the
  package when a goroutine opens one while it holds another. Handles a
  test holds itself (opened from a `_test.go` file or the `storetest`
  shims) do not count. Beyond the step 5 list it found one more nesting:
  the stack operations (land, abandon, rebase, revert, split, fold, and the
  abandon's stack heal) publish `BranchesMoved` while they hold their
  handle, and the app's CI sweep in that callback (`cirun.Sweep` from
  `gitcallbacks.stackMoved`) opened handles for `StaleCIRequests` and
  `DropCIRequest`.

  The sweep stays where it was, inside the callback and on the
  operation's goroutine: its read and its delete enqueue must come before
  any later `RequestCI`, the only order `cirun.Start` handles (a sweep
  after the operation could enqueue the delete of a CI branch after a new
  request's push of it, and the mirror queue would let the delete win).
  Instead the operation lends its handle for the publish
  (`store.Lend(ctx, h)` in `publishMoves`), and an `Open` under the lent
  context for the same repo (its ID and bare path) returns a borrowed
  view of the handle rather than a second one. The view reads and writes
  through the handle under its rules: inside a unit of work on the handle
  it refuses with `ErrInsideApply`, and its own `Apply` holds the
  handle's. Closing the view leaves the handle open, and the nesting check
  does not count it. The loan ends when the publish returns; from then on
  a view refuses with `ErrHandleClosed`, and an `Open` under the context
  (one derived with `context.WithoutCancel` that outlives the operation)
  opens a handle of its own, as it does once the handle is closed or for
  another repo. A goroutine the callback starts may use a view while the
  loan is out: reads through a handle are safe concurrently on both
  implementations (git runs a process per read, Postgres reads on the
  pool), and the shared `Apply` flag keeps a unit through the view and one
  through the handle from running at once. Tests: `TestLend` (the rules),
  `TestStackMovedSweepsBeforeItReturns` (the sweep runs on the publishing
  goroutine before `Publish` returns) and
  `TestStackOperationRetiresCIRequestBeforeItReturns` (an abandon over
  the API retires a stale request through the lent handle, under the
  nesting check).

  What the check does not see: a production open under a handle only a
  test holds (a test that hands its own handle to production code that
  then opens a second; counting tests' handles would fail every test that
  keeps a fixture handle open while it calls an operation, and production
  code always opens its outer handle itself), and another goroutine's
  handle (an operation that waits on another goroutine's `Open` while it
  holds a handle; none does today). Both are written down in
  `reviewdbtest/nesting.go`.

  Tests: `reviewdbtest` serves every kind of review data from Postgres
  (records, op logs, descriptions, counters, land journals, CI requests),
  with no exemption left. Its units of work still begin their transaction
  at the first read or write through the Writer. Any read or write
  through a handle opened without the repo's ID on a repo whose directory
  is named for one is a leak, and `storetest.GitRecordRefs` now flags
  description refs, the two counter refs, land journal refs
  (`refs/gitstack/staging/land-*`) and CI request refs as review data in
  git. Tests that wrote or read those refs go through new `storetest`
  shims (`LoadBranchDescription`, `SaveBranchDescription`,
  `SetBranchDescription`, `AllocateReviewID`, `KeepReviewIDsPast`,
  `LandJournals`, `CIRequests`, `SetCIRequest`, `DropCIRequest`).
  `KeepReviewIDsPast` replaces the fixtures' "allocate n times" after
  seeding records, which on Postgres would now skip past them twice. Four
  tests of a description blob that does not decode run on git
  (`reviewdbtest.OnGit`), since Postgres rows always decode: `Stack`'s
  (`TestStackCorruptDescription`), the manifest endpoint's, the branch
  page's and the create form's. `TestRepoFacts` now wants one git process
  for an unchanged repo on either side.

  Git mode is unchanged: description text and `updated_at`,
  counter values, the journal's format (its `blob_snapshot` key
  included), CI request semantics, and the `RecordsVersion` and
  `RepoFacts` fingerprints. `TestCharacterizeReviewWrites` passes on git
  with its goldens untouched, and its git process counts are the ones
  `a1bec299` makes. `TestDeployedGitJournalRecovers` writes a journal the
  way the deployed server does (its blob, its ref, its JSON) and checks
  that `ReconcilePending` finishes and removes it through a git handle.
  Keep it past cleanup (step 15) as the old-journal regression test: with
  the git implementation gone, rewrite it to import such a journal and
  recover it from Postgres, rather than delete it.

  Left as it was: `hasGitStackBranchState` (`hooksocket.go`) still lists
  `refs/gitstack/branches` and `refs/gitstack/reviews`; the description
  move did not touch it, so step 7 or 12 moves it onto the handle as
  planned.
- **Step 7 as built.** One fact picks a repo's path: `Handle.CatchesUp`,
  which is `RecordsInRefs` turned around. A repo served from git (every
  repo in production until the cutover) records each push in its
  post-receive from the push's old manifest to its new one, as before; a
  repo whose review data is in Postgres (every repo in the review tests)
  is caught up. The `Backend` interface gained the push log
  (`store/pushlog.go`): `RecordedBranch`, `RecordedBranches`, `Push`,
  `NewestPush`, `RecordPush`, `RecordManifest` (the compare and set),
  `SetPushOutput`, `NoteCatchupFailure`, `ClearCatchupFailures` and
  `PrunePushes`, on the step 2 tables (no migration). Git answers each with
  `store.ErrNoPushLog`. The contract suite pins both sides
  (`RecordedManifestCAS`, with six concurrent writers from one value of
  which one wins, `CatchupFailures`, `PushRows`).

  `CommitReviewPush` is split per row into `classifyRow` (git reads and the
  record read, nothing written) and `recordRowInRefs` (git mode's writes,
  in today's order); the LGTM reset and a pushed resolve have Writer forms
  (`withdrawLGTMs`, `threadOp`). On a repo that catches up,
  `CommitReviewPush` refuses (`errCatchesUp`). `CatchUpBranch`
  (`hooks/socket/catchup.go`) is the catch-up: refs and the recorded row
  read, every row classified from the recorded body to the manifest
  (`serverRecordedTip` extended to new rows), the new pins written, then
  one `Apply`: `RecordManifest` from the value read (a lost compare ends
  the unit, writing nothing), the pusher from the newest push row of the
  blob (none: the system user, and resolves reported failed), the push
  number, each record written in ascending review number with a version
  check against the one classification read (a moved record is a bug, and
  counts as one), needs_rebase cleared, the repo's name stamped (what
  `ensureReviewRepos` did after the recording, now in the same unit), the
  LGTM resets, the resolves as the pusher, and the client's lines stored
  on the newest push row of the blob. Output and events stay in manifest
  order. The unit's deadline is reviewdb's 5 seconds plus 100ms for each
  patchset and resolve it writes, at most 30 seconds
  (`store.WithUnitTimeout`): the unit holds the repo's `review_repos` row,
  which every comment on the repo waits for, so an ordinary push keeps the
  deadline every unit has and only a big stack gets more. A failure that
  is review storage being unavailable (no connection, the pool exhausted),
  or a caller that gave up, comes back as it is and counts nothing. A unit
  that began and ran past its deadline is `store.ErrUnitDeadline` (still
  `ErrUnavailable` to every other caller, which answers as before) and
  counts a strike, like any other failure: otherwise a stack too big for
  its unit would refuse forever with no alarm. A strike comes back as a
  `*CatchupError`, whose text is the design's refusal naming `gsadmin
  reviews skip-push <repo> <branch>`. The catch-up is callable by any repo-locked operation that
  holds a handle, so step 8 only adds the calls (and publishes
  `CatchUp.Events` after its lock).

  Who catches up in this step: the push's own post-receive, the branch's
  next pre-receive (before the reconcile, the gate and the validation),
  both halves of a server push (`AcceptServerPush`, which mints the push's
  id), the minute job and skip-push. Pre-receive on a repo that catches up
  refuses a manifest push with no push id ("the push arrived without a
  push id"), and writes the push's row with its pusher once it accepts it;
  the transport fails a receive-pack whose token cannot be minted only on
  such a repo (it opens a handle to ask). Post-receive replies with the
  output stored on its own row, whoever recorded it; when its manifest was
  recorded together with a later change it prints its catch-up's lines;
  a failed catch-up prints "the push is saved; its review records will be
  written shortly" (storage unavailable) or "the push is saved, but its
  review records could not be written: <error>; an operator can run ..."
  and releases the gate record. A pre-receive's catch-up publishes its
  `ReviewsChanged` and a `BranchesMoved` of the new `CauseCatchUp` (no
  moves, so only the CI sweep runs) after the lock, refused or not; a
  refused API commit publishes them after its lock and rollback. A server
  push whose own row went unrecorded reports a `RecordError`, as on git.

  A manifest deletion (`gs push --clear-manifest`) skips the pre-receive
  catch-up and needs no push id, so the user always has a way out of a
  branch whose catch-up keeps failing. It drops what the branch still
  owed: an unrecorded push before it loses its patchsets and its
  resolves. Its post-receive clears the recorded manifest only when that
  was the deleted manifest; otherwise it stays at the last manifest the
  records reflect, which is right in effect (nothing is owed with the
  manifest gone, and the next stack on the branch is classified against
  what the records reflect).

  The three manifest primitives take the operation's handle and, on a repo
  that catches up, move the recorded manifest from the blob they replaced
  to the one they wrote (`RecordServerManifest`; the forced write and the
  delete read the ref first, only on such a repo, so git mode runs no
  extra git). It is best effort: a lost compare (a push still owed) leaves
  it for the next catch-up, which records the push and finds the server's
  rows already recorded. Before step 8 that catch-up recorded the owed
  push together with the server's change, from a manifest with no push
  row: the owed push's patchsets were the system user's and its resolves
  were reported failed, to no client. Step 8 closed this: every
  repo-locked operation catches its branch up before it writes the
  manifest, so the owed push is recorded first, with its own pusher and
  resolves (`TestAbandonOverAnUnrecordedPushKeepsItsPusher`).
  Abandon rewrites with `RewriteManifestRefUnrecorded`
  and records after its absorbed patchset. All 9 call sites pass their
  handle.

  The minute job (`gitserver/local/catchupjob.go`, `jobs.PerRepo`, wired
  in the HTTP node with the stack operations' callbacks) looks at each
  repo without the lock (one handle open, which on git ends the look; one
  for-each-ref; the branch rows; the descriptions), then, one branch at a
  time and never with a handle held across the lock, catches up each
  branch that owes one, clears the strikes of a branch that is gone,
  deletes the description of a branch that no longer exists (rechecked
  under the lock), and prunes push rows (a day after recorded, a week
  after written). Pushes refused while a branch fails count a strike each,
  as does each minute's retry, so the alarm holds within about three
  minutes of a failure that stays.

  The alarm: `review_catchup_failing`, one of `health.StorageAlarms`, from
  `Snapshot.ReviewCatchupFailing`, which the server_health emitter reads
  with `GITSTACK_REVIEW_DATA=postgres` through the review data node
  (`reviewdb.Conn.CatchupFailing`: branches with 3 or more failures in a
  row, across repos; -1 when Postgres cannot be asked). It joins
  `storage_alarm` with or without the shadow, so the existing "Storage:
  alarm" PostHog alert covers it; its row is in
  `docs/operations/storage-shadow.md`. The admin console's Review data
  check warns from the same gauge ("N branches need gsadmin reviews
  skip-push").

  `gsadmin reviews skip-push <ns>/<name> <branch>` shows the branch's
  manifest, its recorded manifest, its last error and the patchsets it
  would write, and writes only with `--yes <ns>/<name>`, through
  `POST /api/v1/admin/repos/{ns}/{name}/skip-push` and the new repair
  `RepairSkipPush` (under the repo lock; audited as `repo.skip_push`). A
  review with no patchset gets an `initial` one, a record when it has
  none. A row whose slice git cannot read (a tip gc pruned after a long
  outage, which is what wedges both the catch-up and a skip-push that
  wrote a patchset for it) gets no patchset and is reported unreadable;
  the recorded body keeps that row at its review's latest recorded tip (or
  leaves it out when the review has none), so landing the review is
  refused `records_behind` until it is pushed again, and that push is
  classified against a tip git has. A manifest that cannot be read is
  recorded as one with no rows (body `null`), so the next push records
  from nothing. It refuses on a
  repo served from git. Runbook lines in `docs/operations/production.md`.

  `BuildPlan` refuses `records_behind` ("the review records are behind the
  manifest; push again") only on a repo that catches up: on git a push
  whose recording failed leaves its records behind today too, but adding
  the refusal there could refuse lands production makes now, so it waits
  for the cutover with everything else.

  Git mode is unchanged: the gs-patchset, gs-resolved and
  gs-resolve-failed lines, events, patchset and push numbering, LGTM
  resets and the order of git reads and writes per row. Checked by
  `TestPushRecordingOnGit` (the push recording tests run again on git),
  `TestLocalGit/Transport/ManifestPush` (a real `git push` through the
  transport and hook stubs prints the same lines on both sides),
  `TestCharacterizeReviewWrites` with its golden untouched, and the
  integration suite, whose server serves every repo from git. On git the
  primitives read nothing more, the job stops at one handle open per repo
  and minute, and a server push's minted id goes unread.

  Tests of the invariants (`hooks/socket/catchup_test.go` unless noted):
  a cut-off push is recorded by the next catch-up with its pusher and
  resolves (`TestCatchUpRecordsACutOffPush`, and the job's
  `TestCatchUpJobRecordsAPushItsPostReceiveDidNot`); no push row is the
  system user with resolves failed (`TestCatchUpWithNoPushRowIsTheSystemUsers`);
  a post-receive that lost the race prints its own lines
  (`TestPostReceiveThatLostTheRacePrintsItsOwnOutput`); the next
  pre-receive records the prior push on its own
  (`TestPreReceiveRecordsThePriorPushSeparately`); racing catch-ups record
  once (`TestConcurrentCatchUpsRecordOnce`, five handles with no repo lock;
  `TestCatchUpThatLosesTheCompareWritesNothing`, the race at its narrowest,
  after the pins); a transient failure refuses without a strike, three
  others count, and a success clears them
  (`TestCatchUpTransientFailureRefusesWithoutAStrike`,
  `TestCatchUpStrikesAndRecovery`, `reviewdb`'s
  `TestCatchupFailingCountsStruckBranches`, `health`'s
  `TestReviewCatchupFailingProperties`); a dead server write leaves no
  second patchset 1 (`TestCatchUpOverADeadServerWriteWritesNoSecondPatchset`);
  server writes record themselves (`TestServerManifestWritesRecordThemselves`);
  skip-push (`TestSkipPushForceRecords`) and skip-push then land, with the
  land refused `records_behind` before and the LGTMs reset
  (`gitserver/local`'s `TestSkipPushThenLand`); skip-push over a pruned
  tip, a land refused until the review is pushed again, then the land
  (`TestSkipPushOverAPrunedTip`); a unit past its deadline strikes, three
  times (`TestCatchUpPastItsUnitDeadlineStrikes`, `reviewdb`'s
  `TestApplyUnitDeadline`); a clear-manifest push goes through while the
  catch-up fails (`TestClearManifestWhileCatchUpFails`). Failures are
  injected with `socket.SetCatchUpFault` and the unexported hooks beside
  it, which forbidigo keeps out of non-test code. The race detector is clean on `hooks/socket`,
  `reviewdb` and `store`, and the nesting check on every review package.

  Not tested end to end: catch-up in a running server. The integration
  suite and the browser run serve every repo from git, and nothing can
  cut a repo over before step 12; the in-process runs (the hook tests, the
  contract suite's real `git push` through the transport, `gitserver/local`
  and `httpapi`) cover the path. A real Postgres outage during a push and a
  killed receive-pack are simulated (the fault hook; a post-receive that
  never runs), and the alarm reaching PostHog is not exercised.

  Left for step 8 (done there): catch-up first at the repo-locked
  operations and `RequestCI` (publishing `CatchUp.Events` after each
  lock), and the units of work. Left for step 12: the import sets `recorded_manifest` for every
  manifest ref, and the base-branch bootstrap check
  (`hasGitStackBranchState`) moves onto the handle.
- **Step 8 as built.** Catch-up first lives in
  `gitserver/local/catchupfirst.go`. An operation takes the repo lock,
  opens its handle, and catches up before it reads any record:
  `catchUpFirst` for branches it names, `catchUpReviews` for the branch a
  review id lives on (a review that only an unrecorded push carries has no
  record yet, so its branch is found among the owed branches whose
  manifest lists it), `catchUpStack` for a branch and then the base its
  recorded manifest names (skipped for the repo default, which never
  carries a stack), and `catchUpOwed` for every owed branch. What the
  catch-ups recorded (`CatchUp.Events`) is published once the lock is
  released, from a defer registered before the lock is taken, to the
  app's full callbacks (bus, mirror, CI sweep), where the stack
  operations and the minute job send theirs: the gitserver node's
  `Server` and the GitHub inbound node's PR side keep their own
  publisher, which takes only repo sizes, for their own events, and the
  HTTP node points their catch-up events at the stack operations'
  callbacks (`local.CatchUpEvents`, `routeCatchUps`; pinned by
  `nodes/httpapi`'s `TestCatchUpEventsReachTheBus`). On git no catch-up
  records anything, so those callbacks receive nothing new. A failure
  refuses: a stack operation answers 409 `review_catchup_failed`, whose
  message names `gsadmin reviews skip-push` (or 503
  `review_storage_unavailable` for a transient failure; a land marks it
  phase `stack`, so automerge waits quietly), and the other operations
  return a `*gitserver.Refusal` of the same code, which the API answers
  409 (retitle, merge kind, reviewers, the description API, a CI request)
  and the web UI as a plain 409. The repo's default branch comes from the
  request where it carries one, else from the repo's HEAD.

  The operations that catch up first, beyond pre-receive, post-receive,
  the server push and the minute job (step 7): land (its branch and its
  base), abandon, rebase (and a retarget's new base), split, fold (the
  branches of both reviews), reorder, carve (and a requested base),
  create (and a compare's base), an API commit (before its carve, through
  a handle of its own opened and closed under the lock), `EditReview`,
  `SetDescription`, `RequestCI`, a settings proposal, a PR's
  materialize (its `gh-pr/<n>` branch) and eject (the old branch and the
  new one), a GitHub pull (each branch it would force; one that cannot be
  caught up is kept as if it had open reviews), a prune (every owed
  branch; one that cannot be caught up is kept), a GitHub branch delete
  (one that cannot be caught up keeps the branch), and `restore_base`
  (every owed branch; any failure refuses). Rebase no longer reads its
  review before the lock: the read moved under it, after the catch-up,
  so neither of the design's two handle-before-lock sites reads through a
  handle before the lock any more (`RecoverLands` already closed its
  check's handle first in step 4), and no other operation holds a handle
  across `repolock.Acquire`.

  Not caught up, on purpose: revert (its branch must not exist yet, so it
  owes nothing, and the landed records it reads take no pushes),
  `RecoverLands` (it finishes a land already linearized at its base move
  and plans nothing from the records; a land, which runs the same
  recovery, catches its branch up first), skip-push (the way out of a catch-up that
  keeps failing), the other repairs (`prune_invalid` reads the git meta
  refs, step 10; `forget_push_gate` is in memory; `push_state` repairs
  dangling pins repo-wide and writes no record), and the jobs and
  lifecycle work that read no review data (gc, the scratch sweep, repo
  delete, the layout migration, the shadow copy). A branch delete's
  post-receive only drops the description.

  Units of work: a land's record apply writes the restacked pins first,
  then every record and the journal's delete in one unit, whose deadline
  grows with the records like a catch-up's (5 seconds plus 100ms a
  record, at most 30); a failure leaves the records as planned and the
  journal pending, which recovery finishes. Split (its number, the shift
  of the reviews above, the new record), fold (the position heal, the
  lower's title, the upper's abandon), reorder (the positions) and carve
  (the heal, the position, the number, the record) are one unit each, and
  `CompactOpenPositions` is one unit by itself. The git they need runs
  before: the manifest rows are read first (`store.ManifestRows`) and
  passed to `CompactOpenPositionsIn` and `NextOpenPositionIn`, and records
  are edited with `store.MutateIn` on the unit's Writer. On Postgres a
  fold that refuses `not_adjacent` rolls its heal back too. Already one
  unit before this step: a push's recording on Postgres (the catch-up),
  `EditReview`, `SetDescription` and `AppendOps`. Create, abandon,
  rebase, revert, settings and the PR paths keep a unit per write, as
  rule 3 says.

  Git mode: the operations' responses and events are unchanged, and so
  are their git processes but one. A carve reads its stack's manifest
  once instead of twice (2 fewer git processes; `create` in the review
  writes golden: 19 at `f7c79a13`, 17 here). Two orders changed with the
  same processes: a land's record apply now writes every restacked pin
  before the records, where each save used to be followed by its pin
  (recovery is no worse: it rewrites every restacked pin on each pass,
  already applied or not), and a rebase's refusals of an unknown review
  (404) and of a PR-synced one now wait for the repo lock, since its
  review is read under the lock. Checked by regenerating the
  characterization goldens (`httpapi`'s review writes, stack ops, review
  lists, branch manifest, diff reads and admin reads, `githubinbound`'s PR
  materialize, `aggregate`'s review) with `-update` on `f7c79a13` and on
  this stack and comparing them: every response and event is identical,
  and the git counts differ only there and in the Postgres-backed land
  counts, where a land's catch-up adds its two ref reads. The committed
  goldens are upper bounds and stay untouched. On git a catch-up helper
  returns before any git process or read, and a grouped unit applies each
  write as it is made.

  Tests: `TestOperationsCatchUpFirst` runs thirteen operations on a branch
  that owes a push and checks each recorded it first, with its pusher and
  its resolve, and published the catch-up's events with the lock
  released; `TestOperationOnAReviewOnlyAnOwedPushCarries`;
  `TestOperationsRefuseWhenTheCatchUpFails` (both kinds of failure, and
  nothing written); `TestAbandonOverAnUnrecordedPushKeepsItsPusher` (the
  owed push is the pusher's patchset 2 with the thread resolved by them,
  the abandon's absorbed patchset is 3, and nothing is owed after);
  `TestCatchUpFirstOnGitIsANoOp`. For the units, a save that fails part
  way (`reviewdbtest.FailSaves`) leaves every record at its version and
  spends no review number, then the operation succeeds:
  `TestSplitIsOneUnit`, `TestFoldIsOneUnit`, `TestReorderIsOneUnit`,
  `TestCarveIsOneUnit`, and `TestLandApplyIsOneUnitAndRecovers` (the base
  moved, the journal pending, then `RecoverLands` lands the reviews,
  restacks the upper with its pin and retires the journal). Each of these
  fails on the code before this step. Fixtures that write a branch's
  records and manifest themselves record that manifest, as the import and
  the server's own writes do (`storetest.RecordManifest`), or the next
  operation's catch-up would take the fixture for an unrecorded push;
  `TestSkipPushThenLand` now expects the land's catch-up refusal, and
  `records_behind` stays covered by `TestSkipPushOverAPrunedTip`. The
  nesting check stays clean (a catch-up uses the operation's handle, and
  an API commit's opens one after another), and `store.Lend` is as step 6
  left it.

- **Step 9 as built.** The projection package caches nothing. Its batch
  reads (`SignalStates`, `LGTMStates`, `OpenThreadCounts`, `Approvals`)
  each make one `ReviewsOps` read of the reviews asked, through a
  `store.OpFilter` of what their fold needs: the LGTM ops alone for the land
  gate and the contribution chart, the thread ops without their bodies for
  thread counts (`OpFilter.NoBodies`; `comment_edited` is left out too, since
  an edit changes only a comment's text), both for signals. `ReviewsOps`
  took the filter in place of its kinds; Postgres strips the body in SQL
  (`body - 'body'`), git after reading, and the contract suite pins both
  (`OpsWithoutBodies`). The version query that keyed the old caches is gone
  from these reads, so a batch is one query on Postgres; `OpVersions` stays
  for the review page ETag.

  Production serves every repo from git until step 15, and replaying op
  refs costs a process per commit and per op, so the cache moved instead of
  going: the git implementation's `ReviewsOps` keeps what it read of each op
  ref's chain by the chain's tip commit and the filter
  (`store/git_opcache.go`), behind the Backend method, and callers are
  cache-free. A tip commit fixes its chain (its id hashes the bundle's tree
  and its parent), so an entry can never be stale, and as in step 5 the key
  names no repo, ref or review: the author and review come from the ref the
  tip is listed under at each read. The chain is read by its tip, not its
  ref, so what is cached is what that tip holds even if the ref moves
  meanwhile; a read that had to skip an op blob it could not read is not
  cached. The cache is bounded at 16 MiB of op JSON, oldest out first, and
  goes with the git implementation at cleanup. Keyed per op ref rather
  than per review, an append rereads only its author's chain.

  Two more reads were a query per review on Postgres and now make one: the
  review page's sibling projections (`projection.ProjectReviews`, one
  `ReviewsOps` read of every kind for the stack's other open reviews, folded
  as `ProjectReview` folds one) and the manifest endpoint's signals
  (`BranchManifest` with `Signals`, through `SignalStates`). A sibling or
  manifest review whose author names no op log reports the error its
  projection did; a read that fails now fails every review in the batch
  rather than one. `ReviewForCommit` asks for a full commit id by its
  landed commit first when the records are in Postgres
  (`store.Filter.LandedCommitSHA`, a plain equality so the
  `reviews_by_landed_commit` index serves it; no migration), and scans the
  landed records and walks the ranges only when that misses. On git the
  scan is still the lookup.

  The query-count test (`ui/server`'s `TestReviewPagesQueryCount`) loads
  the dashboard, a review page in the middle of a long stack, the history
  page's Approved-by filter and approvers menu, the stacks list and the repo
  home over `reviewfixture.BuildMany` with 3 and with 30 of every review
  shape (landed on main, a stack of n, n one-review stacks, each with a
  comment, a reply and an LGTM), cold and warm, and wants the same count
  from both, at most what each makes now: cold 8, 8, 3, 2, 4 and 4. Before
  this step the review page made 9 queries with 3 of each and 36 with 30.
  Queries are counted by `reviewdbtest.CountQueries`, a pgx tracer on the
  tests' pool that counts the statements made under a marked context.

  Git mode: no response, event or order changed, and no page costs more
  git processes. `TestReviewPagesGitCostOnGit` pins each of the five pages
  on git at the counts main `83c09e8b` made, cold and warm; on this stack
  the cold dashboard, history and review page each cost one process fewer
  (the version for-each-ref) and every warm page the same. The
  characterization
  goldens (`httpapi`'s review writes, stack ops, review lists, branch
  manifest, diff reads and admin reads, `githubinbound`'s PR materialize,
  `aggregate`'s review, `ui/server`'s pages) regenerated with `-update` on
  `83c09e8b` and on this stack are identical, git counts included. The race
  detector is clean on `projection`, `reviewdb` and `store`.

  Left as they are: the dashboard reads a repo's facts twice on a cold
  load and the history and repo home pages list records twice; neither
  grows with the reviews. The dashboard and history read thread ops they
  do not use through `Signals`; narrowing that is a change to the
  `gitserver` interface, which this plan keeps.

- **Step 10 as built.** The ETags and fingerprints needed no code.
  `reviewETag` (`local/snapshot.go`) has hashed the versions the
  operation's handle hands out since step 4: on Postgres the review's
  record version and last op seq, each sibling's, the manifest blob and
  the base branch's `.gitstack` tree, which is the Reads table's row; on
  git the meta blob ids and the op refs' "ref tip" lines, as it always
  did, so the ETag a client holds is the same bytes.
  `TestSnapshotETagInputs` writes the hash out from its inputs on both
  sides, reading git's straight from git, and checks that a comment on the
  review or a sibling moves it. The fingerprints were step 4's
  (`Reader.RecordsVersion`); `TestFingerprintsFollowRecordsNotOps` pins
  that a comment moves neither the repo facts' nor the review index's and
  a record write moves both, on both sides.

  The `Backend` interface gained three methods. `ScanReviewRecords` reads
  every record, the ones that do not load included: it hands the loadable
  ones to its function and reports the others as audit findings (object,
  decode or validation). On git it is the meta ref walk the audit made,
  moved into the git implementation; on Postgres one query, each row
  checked as a load checks it (`CheckReview`, the step 5 text check
  included). `NextReviewID` reads what `AllocateReviewID` would hand out,
  and `DeleteReviewOps` removes a review's ops. The contract suite covers
  them (`RecordScan`, `NextReviewID`, `OpsDeleted`; a fixture can now plant
  a record without the checks a save makes, `Fixture.PlantRecord`).

  The repo-wide dangling-patchset scan reads through `ScanReviewRecords`,
  so `forEachRecord`'s `gitBackend` type assertion is gone, and a record
  that does not load is skipped on Postgres too, where the list it used
  failed closed (`TestRepoWideDanglingScanGetsPastABadRecord`).
  `AuditReviews` and `PruneInvalidReviews` take the handle the repair
  opens (the audit with no lock, the prune after the repo lock), and
  `openBare` is gone; gsadmin's `--data-dir` audit opens a git handle the
  way its review list does. On Postgres the prune deletes each flagged
  record and its ops in one unit of work that compares the version the
  audit saw (`ErrContention`, nothing deleted, when one moved), then the
  record's pins, and reports the records (`PruneReport.Records`, a
  `records` field in the endpoint's answer and gsadmin's output only when
  there are any).

  `prune_invalid` does not catch up first. It acts on what no owed push
  can change (records that fail their checks, pins and rows whose objects
  are missing) and plans nothing from a stack, and a record that fails
  its checks fails the catch-up of its branch too (the catch-up loads each
  row's record), so the repair that removes it must not depend on that
  catch-up, like skip-push.

  Where the records are not git refs the audit also reports drift
  (`AuditReport.Drift`, `store/audit_drift.go`): informational, never
  pruned, and listed by gsadmin in a section of its own. The kinds:
  `unpinned` (a patchset row with no pin, or a pin at another commit),
  `orphan_pin` (a pin of a review with no record, left by a prune whose
  pin delete failed after its records went, or a failed carve rollback; a
  pin of a review that an owed manifest lists is a catch-up still to come
  and is left out), `counter` (a pin or manifest row naming a review
  number at or past `NextReviewID`), `manifest` (on a live branch: a row
  naming a review with no record or a record on another branch, an open
  review the manifest lists at another tip or does not list, an open
  review on a branch with no manifest, a manifest that cannot be read)
  and `catch_up` (a live branch whose recorded manifest is not its
  manifest ref, with its failure count). An open review with no patchset
  is a carve not yet pushed, which no manifest lists until its push, and
  is not drift. The audit takes no lock, so a push in flight can look
  owed: the owed branches are read a second time and only those still
  owed are reported. Only the kinds that put data at risk (`unpinned`,
  `orphan_pin`, `counter`; `AuditReport.DriftAtRisk`) make gsadmin exit
  non-zero; `manifest` drift, the #301 stray included, and `catch_up`
  drift are listed and exit 0, unless something else was found. It costs
  one for-each-ref, one cat-file over the manifests, the recorded
  manifests and the next number, and a second for-each-ref and recorded
  manifest read when a branch looks owed. Not checked: the push counter
  against the records' `P<n>` (a reused push number only merges two
  pushes in the activity backfill, and the fixtures allocate none), and
  op logs and descriptions failing the text check, which their columns
  cannot hold. On git the list is always empty: the records and the refs
  are one store there. `TestReviewAuditDrift` makes each drift on both
  sides, with a stray and two carves not yet pushed reading as no data at
  risk, and checks the prune leaves it; `TestAuditExit` pins gsadmin's
  exits. The second read of an owed branch has no test of its own: the
  race it covers needs a push to commit between the audit's two reads.

  Tests: the admin repo reads golden (the review audit in it), the
  audit's invalid record test and the prune test leave `OnGit` and run on
  both sides (`onBothSides`), the golden's reads answering the same on
  each over the fixture as its pushes would have left it
  (`reviewfixture.RecordPushes`: every patchset pinned, every manifest
  recorded); the golden file is untouched. Running it on Postgres found one
  difference, pinned there and left as it is: a registered repo with no
  directory lists its reviews on Postgres (none), where git's scan fails
  and the admin listing shows them unknown. The prune test now also
  deletes the record's pin and ops. `reviewdbtest.PlantRecord` stores a
  record without the checks. adminstate's two audit tests run on git, as
  `diskRepos` models gsadmin's `--data-dir`, which serves git alone until
  step 12. The step 9 review's nit is a test: a chain read that skipped an
  op blob it could not read is not cached
  (`TestReviewsOpsDoesNotCacheAChainPastAnUnreadableBlob`).

  Git mode: no response, event, ETag or audit, prune or heal output
  changed. The stack heals already went through the handle
  (`OpenStack`, `CanonicalManifest`, the manifest primitives) and are
  unchanged. The characterization goldens (`httpapi`'s review writes,
  stack ops, review lists, branch manifest, diff reads with their ETags and
  admin reads, `githubinbound`'s PR materialize, `aggregate`'s review,
  `ui/server`'s pages) regenerated with `-update` on `979d2104` and on
  this stack are identical, git counts included, and
  `TestReviewPagesGitCostOnGit` passes as it was. The audit on git makes 3
  fewer git processes (it hands the records it read to the dangling scan
  instead of reading them again; 2 fewer on a repo with no records), a
  cost no golden counts.

  Left as it was: `hasGitStackBranchState` (`hooksocket.go`) still lists
  `refs/gitstack/reviews` through git; step 12 moves it onto the handle,
  before any repo is cut over. For step 11, `reviewfixture.Build` could
  pin and record what it writes itself, so `RecordPushes` folds in.

- **Step 11 as built.** No production code changed: the seeds already
  wrote through the store, and the rest of the step is tests, fixtures and
  goldens. `local/seed.go` saves its records, allocates its review numbers
  and writes its descriptions through the stack's handle (steps 4 and 6),
  and its manifests go through `socket.RewriteManifestRef`, which records
  them where the review data is in Postgres (step 7); `demoseed` appends
  its conversations through `gitserver.Reviews.AppendOps` and seeds the PR
  through the PR materializer. So `gsadmin demo reseed` builds the same
  visible demo on either side, which a test now pins.

  Fixtures. `reviewfixture.Build`, `BuildMany` and `BuildDiffs` pin every
  patchset and record every manifest they write, as the pushes that made
  their reviews would have; `RecordPushes` folded in and is gone, and the
  audit drift test starts from a fixture with no drift on either side. The
  UI fixtures (`ui/server/internal/fixtures`) record the manifests they
  write; they pin nothing, since their records name commits that do not
  exist. On git the pins are the only change, and no golden moved.

  Goldens. Each one that pinned git internals now has a shared golden that
  both sides must match and a git-only part for what only git has:

  - The demo: `TestSeedContentGolden` (`demo_content.golden`) seeds every
    demo repo on Postgres and again on git and pins the git refs that stay
    in git (branches, manifests, pins, the PR's base), every record, op log
    and description as the store reads them back, and the next review
    number; on Postgres it also checks every manifest the seed wrote is
    recorded. `TestSeedRefsGolden` stays on git as the git half: the
    review data refs, objects and op-log commits production writes. Its
    golden is untouched.
  - The PR materializer: `pr_materialize.json` drops the review data refs
    (the record's meta ref and the two counters) and runs on both sides;
    `pr_materialize_git_refs.json` names those refs, on git. Checked
    against the old golden: the two together hold what it held, up to the
    renumbering of the masked ids.
  - The review writes: `review_writes.json` replaces each scenario's
    op-log commits with its ops as the store reads them back and runs on
    both sides; `review_writes_git_oplog.json` keeps the commits (message,
    author, committer, op blobs), on git; the git process counts
    (`review_writes_git.json`) stay git's and untouched. Checked against
    the old golden: the responses, events, records and commits are the
    same, up to renumbering.

  Tests moved onto both sides: the projection fold tests listed in the
  step 5 note, and `TestProjectReviewsMatchesProjectReview` beside them,
  append their ops through the store under review ids, on a repo named for
  an id, and run on Postgres and on git (`reviewdbtest.BothSides`). The
  nine tests that ran both sides with a loop or two subtests of their own
  use it too: the review audit's drift and dangling-scan tests, the admin
  audit and prune tests, the ETag and fingerprint tests, `TestAppendOps`,
  `TestLGTMOnAnOutdatedPatchset` and `TestCharacterizeAdminRepoReads`;
  their git-only asserts stay, behind the side `BothSides` passes. One test
  stays on git for the legacy `I<change-id>` op logs only git keeps
  (`TestWalkUserRefLegacyChangeIDOnGit`). The integration suite's
  `TestStackDescriptionRetiredOnStackClose` read the description's git
  ref; it reads the description over the API, as `gs` does.
  `test/integration/comments_test.go`, which the table lists, reads only a
  patchset pin, which stays in git; it needed nothing. `magefiles/seed.go`'s
  `smokeCheckRefs` checks the manifest ref and the patchset 1 pins, both
  of which stay in git, and stays.

  Left on git, each for a reason:

  - The git half of a test that runs on both sides: `TestSeedRefsGolden`,
    the git goldens above, `TestAppendOps`'s commit pin,
    `TestLGTMOnAnOutdatedPatchset`'s git half (git keeps accepting the
    LGTM),
    `TestCharacterizeAdminRepoReads`, `TestPushRecordingOnGit` and
    `contracttest`'s `TestLocalGit` (the push path and the whole contract
    on git).
  - Git's own process costs: `TestReviewPagesGitCostOnGit`.
  - Behaviors only the git path has: `TestCommitReviewPushRefusesRewrittenManifest`
    and `TestPostReceiveErrorReleasesTheRecord` (post-receive's guard on
    git), `TestSkipPushRefusesAGitRepo`, `TestCatchUpFirstOnGitIsANoOp`
    and `TestCatchUpJobSkipsAGitRepo`.
  - Data only git can hold: the four corrupt-description tests from step
    6 (a blob that does not decode; Postgres rows always do), the legacy
    change-id op log above, and `TestDeployedGitJournalRecovers` (a journal
    as the deployed server writes it, kept past cleanup as step 6 says).
  - gsadmin's `--data-dir` mode, which serves git alone until step 12:
    adminstate's two audit tests.

  The `storetest` path shims stay. Each opens the handle the server would
  open for the repo (by the id its directory is named for), makes one
  call and closes it, so they already work on both sides; that is how the
  tests above run twice. Replacing them with `MustOpen` and the handle's
  methods would rewrite about 375 calls in about 100 files and change
  nothing that runs, and nothing in them depends on git, so they outlive
  the cleanup.

  Git mode is unchanged. The characterization goldens (`httpapi`'s,
  `githubinbound`'s, `aggregate`'s and `ui/server`'s pages and snapshots,
  `demoseed`'s refs) regenerated with `-update` on `d4ff84fb` and on this
  stack are identical, git counts included, but for the two files split
  above; `TestReviewPagesGitCostOnGit` passes as it was.

  Found and left: the seed writes no patchset pins, on either side (its
  tips are reachable from the branches and main). On git the audit reports
  no drift, but on Postgres it reports every seeded patchset as
  `unpinned` drift, which is data at risk, so `gsadmin review-audit`
  would exit non-zero on the demo repos once they are cut over. Pinning in
  the seed would change the demo's git refs, which this step keeps as they
  are. And a reseed on Postgres leaves the old repo's review rows behind:
  `DeleteRepo` removes the bare repo but not the rows (the Schema notes'
  repo delete, which no step in the table names yet); the new repo has a
  new id, so the demo reads correctly.

- **Step 12 as built.** Everything the cutover needs is in place and off
  by default: with `GITSTACK_REVIEW_DATA=git` (production today) no
  Chooser and no Cutover are installed and nothing below runs.

  The flag. `reviewdb.Conn.Choose` serves a repo from Postgres once its
  `review_repos.cut_over` is true and from git until then. It reads the
  flag the first time a repo is opened (2 seconds, `ErrUnavailable` when
  Postgres cannot answer) and caches it for the process: the flip and a
  new repo's cutover run in this process and set the cache with the flag,
  and the rollback runs with the server in maintenance. A cached git-side
  repo keeps working through an outage; a cut-over repo's reads and
  writes fail as unavailable; an unread repo is refused. A repo opened
  with no ID is refused in postgres mode (which side it is on cannot be
  told). The Postgres side of the cutover is `store.Cutover`
  (`store/cutover.go`), which `Conn` implements and the review data node
  installs beside its Chooser (`store.UseCutover`): state, import, flip,
  a new repo's cutover, the failure note, repo delete, counter raise and
  rollback (`reviewdb/cutover.go`; no migration, the columns were there
  since step 2). Tests: `TestFlipAndChoose`, `TestChooseDuringAnOutage`.

  The cutover lock (`store/cutoverlock.go`). With a Chooser installed,
  `Open` takes the repo's lock shared (by ID) before it asks the Chooser
  and the handle holds it until `Close`; `store.LockCutover` takes it
  exclusive. A waiting exclusive taker holds back new shared takers, so a
  flip is never starved, and it waits with a deadline (5 seconds in the
  flip): giving up lets the held-back opens through, so a leaked handle,
  a nested open or a repo lock taken while holding a handle costs one
  flip ("waiting"), never a stuck repo. Borrowed views (`Lend`) take no
  lock; neither does git mode. The lock-order assertion: `repolock.Acquire`
  runs an `OnAcquire` check that `reviewdbtest` installs, which fails the
  package when a goroutine takes the repo lock while it holds a counted
  handle, beside the nesting check of step 6. It notes the breach rather
  than panicking, as the nesting check does, so a breach on a handler
  goroutine that recovers panics still fails the run. Every review test
  package passes with it. Tests: `TestCutoverLock*`, `TestLockOrderCheck`.

  The running receive-packs (`local/receivepacks.go`): `Transport.ReceivePack`
  counts itself per repo path from its start until after `FinishPush`.

  The import (`review/cutover`, reading git through
  `store/git_import.go`, the one more file the review-refs depguard rule
  lets import `gitrefs`). One for-each-ref over `refs/reviews/`,
  `refs/gitstack/reviews/`, `refs/gitstack/branches/`, the staging and
  CI namespaces is the fingerprint; the records, descriptions, journals,
  manifests and counters are read by the blob ids it listed (one cat-file
  batch each); op chains are read as the git reader reads them (commit
  order, ls-tree order, one bundle per commit at its committer time), and
  a later pass reuses a chain whose tip did not move. Findings refuse the
  import and are recorded on the row: the review audit's (records that do
  not load, dangling patchsets), a record or op or description that fails
  the step 5 text check, an op that is not a JSON object with an op kind,
  an op blob git cannot read, a review id Postgres has no row for (`R07`),
  a CI request, journal or manifest that does not decode, a staging ref
  that is not a land journal (nothing would ever clear it, and the flip
  waits while one is there). Invalid UTF-8 inside a record blob is not a
  finding: decoding the record turns it into U+FFFD, so git's reader and
  Postgres show the same text. Op logs under
  legacy change ids are not imported and are listed in the report (nothing
  reads them by review id). The transaction (`ImportTimeout`, 2 minutes;
  it holds no repo lock and nothing else writes a not-cut-over repo's
  rows) refuses a cut-over repo (`ErrCutOver`), replaces the records and
  ops of every review git names (a record or an op log; with `Only`, of
  the reviews named) and every repo-wide table, keeps the rows of a
  review git names nowhere (one created on Postgres since a cutover that a
  rollback or a restore went back before; by the same rule, a review an
  earlier pass imported whose record and op logs git has since pruned,
  `PruneInvalidReviews`, keeps its rows, and the check skips it by
  design), gives every imported record
  and description one new `records_version` (`reviews.updated` and
  `ci_requests.requested` are the import's `now()`), raises `next_review` past `_next_id`, the records,
  the pins, the manifests, the op logs, the CI requests and the app's
  tables (`registry.HighestReviewNamed`: `gh_pull_requests`,
  `gh_review_issue_links`, both `reverted_reviews` columns) and
  `next_push` past `_next_push_id` and every `P<n>`, never lowering
  either, and sets `recorded_manifest` and its body for every manifest
  ref, null where a row names a review git has no record of. The parity
  check runs in it, and all of git's half is read before the transaction
  begins (rule 2): each record as read, every review's `ProjectReviews`
  fold, and the `SignalStates` and `Approvals` of the reviews checked
  (the whole repo on a full import; on the flip's incremental import,
  those of the reviews imported again, read by `Snapshot.Check` before
  `Import`). Inside it, only Postgres: the same reads through the
  transaction's Writer, plus every description (text, author, instant),
  CI request and journal. No record on one side only, except a review the
  import kept (git names it nowhere, and its version is not the import's).
  Any difference rolls back, with the differences named (`ParityError`).
  Tests: `TestImportMatchesGit`, `TestParityRefusesADifference` (a
  record, a dropped and a reordered op bundle, a description, an extra
  record), `TestFindings`, `TestFindingUnreadableOpBlob`,
  `TestIncrementalImport`, `TestImportCountersCoverEveryNumber`,
  `TestImportKeepsAReviewGitNamesNowhere`,
  `TestIncrementalCheckRunsNoGitInTheTransaction` (the repo's directory
  is gone while the transaction runs), `TestFindingStrayStagingRef`,
  reviewdb's `TestImportKeepsReviewsGitNamesNowhere`.

  The passes and the flip (`local/cutover.go`, `gitserver.RepairImportReviews`).
  Up to 5 passes with no lock, each read, imported and checked, until the
  refs read again after a pass still have its fingerprint (a check that
  fails while the refs moved is not a failure; the next pass reads
  again). Then the flip: refused at once while a receive-pack runs; the
  repo lock; a pending land finished as `RecoverLands` finishes it,
  through a handle of its own, closed (with the shadow copy queued);
  `LockCutover`; refused ("waiting") while a receive-pack runs, a land
  journal ref remains, or the handles stay open; the state reread (cut
  over meanwhile: already); if the fingerprint moved since the last pass,
  the repo is read again (the records, descriptions, manifests and the
  audit in full; op chains only where their tips moved: seconds on the
  gitstack repo, held under both locks), the reviews whose meta or op
  refs moved are imported again and checked with the repo-wide data
  (`Snapshot.Changed`); then `Flip`, which needs the import's own
  fingerprint. Real failures (findings, parity, git that cannot be read)
  go on the row (`import_error`, with the fingerprint of the refs read)
  and into the report; review storage unavailable is an error to retry.
  A flip that waits records why and since when on the row
  (`import_waiting`, `waiting_since`, migration 00002); a repo waiting
  more than an hour counts in the `review_import_failed` alarm, and the
  flip clears it. A second import of the same repo while one runs reports
  "waiting". Tests: `TestImportCutsARepoOver`,
  `TestFlipWaitsForAPush`, `TestFlipWaitsForAnOpenHandle` (the design's
  fault between a handle's flag read and its write: the flip waits, the
  write lands in git, the flip imports that review again),
  `TestFlipBehindALockedOperation`, `TestImportRefusesFindings` (with the
  job's skip), `TestRollForwardKeepsReviewsLandedOnPostgres` (a stack
  landed on Postgres, a rollback, a roll forward: both reviews stay
  landed and titled, and the catch-up of their branch writes no
  patchset), reviewdb's `TestImportWaiting`.

  When it runs. The import job (`local/importjob.go`, `jobs.PerRepo`,
  every 15 minutes and once at start) tries every registered repo on disk
  not cut over, except one whose last import failed on the very refs it
  would read now for a reason those refs would fail again (findings, a
  parity difference; one for-each-ref compares the fingerprint the
  failure recorded), so a repo with findings costs one git process per
  pass until it is repaired. Any other failure (a git process that died,
  a deadline, a database error) records no fingerprint and is tried again
  with the refs unchanged (`TestImportJobRetriesANonDeterministicFailure`).
  A failure also ends a wait, so a wait after it is repaired starts its
  hour afresh. `gsadmin reviews import <ns>/<name> --yes <ns>/<name>`
  forces one through `POST /api/v1/admin/repos/{ns}/{name}/import-reviews`
  (audited as `repo.import_reviews`; detached from the client's hang-up,
  10 minutes at most; 409 `review_data_git` in git mode).

  A new repo. Decided: a repo the git side creates while review data may
  live in Postgres is cut over at creation (`CreateRepo`, `ImportRepo`
  after it prunes foreign refs, and `SeedRepo` when it made the
  directory), under the cutover lock, only when git holds no review data
  refs for it (one for-each-ref, read under the lock) and Postgres no
  rows; otherwise, or when
  Postgres cannot be reached, it stays on git and the job cuts it over.
  A new repo has nothing to import, so waiting for the job would only
  write its first reviews to git and import them minutes later; cutting
  over at first open would put a write in `Choose`. The demo reseed
  therefore writes the demo straight into Postgres.

  Maintenance and rollback (`cmd/gitstack-server`). `GITSTACK_MAINTENANCE=1`
  makes `serve` create the config's directories (as loading the config
  does) and nothing else (no database, repo, job, hook socket, nor the
  instance lock), and answer only `/api/v1/health` (200, so the deploy
  goes live and the old server stops), everything else 503;
  `check-config` reports it and fails on a value other than 1 or unset.
  `gitstack-server reviews rollback <ns>/<name>...|--all` and
  `reviews raise-counters` take the instance lock (so they refuse beside
  a serving server), open the review database and run
  `RepairRollbackReviews` / `RepairRaiseCounters` through the git side.
  The rollback writes git's counters first (100 past Postgres's next
  review, records included, and next push, where Postgres is ahead) and
  clears the flag after, so a failure part way never leaves a repo on git
  behind numbers Postgres handed out.

  Alarms. `review_import_failed` (repos not cut over with an
  `import_error`) and `review_ref_written` join `review_catchup_failing`
  in `health.StorageAlarms`, with rows in the storage-shadow runbook. The
  latter counts, in the hook log, committed writes since each repo's
  cutover to its op logs, meta refs, descriptions, counters, journals or
  CI refs (pins and manifests excluded): the cut-over repos come from
  `reviewdb` (`CutOverRepos`), the count from `refstore.ReviewRefWrites`
  through the shadow (`Storage.StorageReviewRefWrites`), since only
  refstore may query the storage tables (`TestOnlyCommitWritesRefRows`
  caught a first version that joined them from reviewdb). -1 while the
  shadow or its hook log is off. The admin console's checks do not show
  the two new alarms.

  Guards and loose ends. `gsadmin --data-dir` reads no review data:
  `barerepos` answers `adminstate.ErrNoReviewData`, a repo report says
  "not read", and `review-audit` is refused there.
  `hasGitStackBranchState` asks the handle for records when git holds no
  manifest or pin ref (a review carved and never pushed), unless the push
  carries no repo ID (a push straight to the bare path, as the
  integration suite's bootstrap pushes are), which git alone answers;
  `TestBaseBranchBootstrapRefusedByARecordInPostgres`. `DeleteRepo`
  deletes the repo's review rows after its directory, so a failure leaves
  the app's row and a retry finishes; `TestDeleteRepoDeletesItsReviewRows`
  (which made `reviewdbtest`'s row keys resolve symlinks of the longest
  existing prefix, so a deleted directory keeps its key). The seed pins
  every seeded patchset (`refs/gitstack/reviews/R<n>/patchsets/1`, before
  the record), and `TestSeedContentGolden` now wants no audit finding or
  drift on Postgres.

  Git mode. The characterization goldens regenerated with `-update` on
  `36abebb1` and on this stack differ only by the added pins: 29 lines in
  `demo_refs.golden` (`<sha> refs/gitstack/reviews/R1/patchsets/1`
  through `R29`, the demo repo's twenty-nine seeded reviews) and 48 in
  `demo_content.golden` (the same pins across the four demo repos);
  nothing else in any golden, git counts included. `TestReviewPagesGitCostOnGit`
  passes as it was. In git mode `Open` takes no lock, a new repo runs no
  extra git, and the bootstrap check makes the same one for-each-ref.

  End to end. The integration suite runs its server with
  `GITSTACK_REVIEW_DATA=git` by default now, as production runs, and with
  `GITSTACK_TEST_REVIEW_DATA=postgres` it runs postgres mode, where every
  repo is cut over at creation; the run then fails unless every repo the
  server registered is cut over (192 were), and the test process serves
  its own review data reads the way the server does, for the three tests
  that seed review data behind the server. The browser e2e takes the same
  variable: its seeded repo is imported and flipped before the browser
  runs. All four runs pass. A hands-on sandbox pass: a repo with stacks,
  a comment and an LGTM in git was imported and flipped by the job at
  start (with the three demo repos, about 5 seconds); a new stack pushed,
  commented, approved and landed there moved only its manifest and pins
  in git; refusing the sandbox database's connections made comments and
  reads answer "review storage is unavailable, try again" while branch
  pushes went through (`gs` reads the manifest over the API first, so it
  sends no manifest push then, and says "HEAD is not at any review tip"
  where it could not read the stack); a push whose post-receive never ran
  was recorded 39 seconds later by the minute job, as its pusher's
  patchset 2; maintenance mode served only the health check; the rollback
  set git's counters 2 and 1 to 105 and 105 and cleared the flag;
  raise-counters raised every repo; on git the repo showed only its
  pre-cutover reviews and comment and handed out R106; back on postgres
  the job reimported it, kept the counters at 106, and the minute job
  then recreated the reviews git had no record of (R3 and R4 of a stack
  landed on Postgres whose branch was never cleaned up, R5) as open,
  untitled records from their manifests, as the restore section expects.

  Not done here: CI runs neither suite in postgres mode (each would double
  its job), so the step 15 row requires both runs on the commit being
  deployed before the first flip; the admin console's checks for the two
  new alarms.

  After the first review of this step: the roll forward keeps the reviews
  git names nowhere, the incremental check reads all of git before its
  transaction, a new repo reads its refs under the cutover lock, waits are
  on the row and alarm after an hour, the job skips refs that already
  failed, a stray staging ref is a finding, the flip refuses a running
  push before it waits, and the integration suite's check wants each repo
  cut over within 10 seconds of its creation.

- **Step 13 as built.** The copy and the docs say what is true after
  cutover: code, branches, manifests and patchset pins stay in git;
  review records, comments, approvals, descriptions, CI requests and land
  journals live in Postgres. Where it matters (operations docs, the
  README) they describe both states, since production still serves every
  repo from git until step 15 (`GITSTACK_REVIEW_DATA=git`).

  The row's statements, re-found on `0f20bd3c`: the home page's clone
  terminal (`site_home.go`) drops the `git fetch 'refs/reviews/*'` line
  and its "as plain Git refs" comment and shows the clone alone; the
  README's "Review state lives in git" paragraph names what each store
  holds; `production.md`'s state layout,
  `backup-and-recovery.md`'s inventory and retention line, and
  `metadata-files.md`'s intro say where review data is on each side;
  `storage-shadow.md` adds that a cut-over repo's review data is refused
  while Postgres is down and that the volume is the truth for git data
  only; the storage design's "nothing is lost", "switching back is a
  config change" and known limit 6 now except review data on cut-over
  repos, and limit 6's timing names point-in-time restore before the
  first cutover; the skill's "Review state lives in git refs" section is
  "Where review data lives" (ask gs, never `ls-remote` or `cat-file`),
  with what a storage outage means and a row in the refusals table.

  Found beyond the row: the home page's plain Git lede ("stored as refs
  beside it ... clone and fetch all of it") and its FAQ answer "What if I
  stop using it?" ("keep every commit and review thread"); the README's
  server-flow diagram, whose bare repos box said "review state in git
  refs" (now "code, manifests, patchset pins", relabelled in the
  Excalidraw source and both renders); the skill's detection step, which
  said the server keeps review metadata under `refs/gitstack/`;
  the deploy runbook's rollback, which now warns
  that a Railway Rollback or a build before `0f20bd3c` serves cut-over
  repos from git; the cloud storage guide's "review state is already git
  objects and refs". Left for cleanup, as its list says: the storage
  design's "How git's data splits" paragraph (`2026-10-17-cloud-storage.md:104`)
  and known limit 1.

  The launch post (`2026-07-17-introducing-gitstack.md`) now says reviews
  live on the server and come out through the API, with no correction note
  (Joel's call). The terms ("export all of your
  data") and the privacy policy's export line name both routes: repositories
  with `git`, reviews and comments through the API. No changelog entry
  claims review data in git.

  The runbook is in `backup-and-recovery.md` under Review data in
  Postgres, with pointers from `production.md` and
  `storage-shadow.md`: the setting and the flag (and a read-only query for
  which repos are cut over), the step 15 prerequisites (point-in-time
  restore, the hook log, the dry run on a copy of the gitstack repo, both
  suites in postgres mode on the deploy commit), cutting over (the job,
  `gsadmin reviews import`, findings and the alarm), two rules once any
  repo is cut over (never `GITSTACK_REVIEW_DATA=git` on its own; roll
  back only to a step 12 build with today's variables), maintenance mode,
  the rollback (and why leaving the setting on `postgres` is a roll
  forward), and raise-counters after a Postgres restore. The commands run
  in the container under `setpriv` as the server's user, since `railway
  ssh` is root and the counter refs they write must stay the server's.

  The dry run is a recipe tried on a sandbox, since a sandbox fights it at
  every turn: every sandbox is in postgres mode, a new repo is cut over at
  creation (`local/lifecycle.go:61`), pushes to review refs are refused
  (`hooks/socket/preprocess.go:58`), and the import job runs at start
  (`Immediate`, `importjob.go:40`). So: mirror the repo (a `git clone
  --mirror` over https carries every review ref while production serves
  from git), create an empty repo for the copy, stop the server and roll
  that repo back (`gitstack-server reviews rollback`, which clears the
  flag), fetch the mirror into its directory with hooks off and move the
  directory aside, restart, put it back and run `gsadmin reviews import`
  under `time`. The job's pass at start skips a registered repo whose
  directory is missing, so the forced import runs first. Tried with a
  repo made on a git-mode sandbox (two reviews, a comment, a stack
  description): the import reported 2 records, 1 op log, 1 description in
  1 pass, the review and its comment read back from Postgres, in 0.4
  seconds; the job's `review data cut over to Postgres` log line has the
  same counts and no time. A flag to skip the job's start pass, or a
  `gsadmin reviews import --dry-run` that imports and checks in a
  transaction it rolls back, would make the recipe two steps; neither is
  built.

  After a Postgres restore the storage shadow's `pause-deletes` goes
  through the serving API, which maintenance mode refuses, so the order
  is maintenance, `raise-counters`, serving, then the pause at once; the
  45-day delete age makes the minutes before the pause safe. The restore
  steps in `backup-and-recovery.md` and `storage-shadow.md` say so.

  `gs`, with a review storage outage: a sandbox whose review database was
  unreachable showed the API's raw JSON (`server returned 503:
  {"error":...}`) for `gs stack`, `gs review list` and `gs sync`; a
  refused manifest push latched as a rejection, so every later write verb
  said "last push was rejected ... next: gs sync", and the sync failed the
  same way; and a fresh clone's hydration failed silently, so `gs review
  create` carved the whole branch and pushed it before failing, and `gs
  checkout r1` said "manifest: not found". The "HEAD is not at any review
  tip" of the step 12 pass did not recur in these runs; it comes from the
  local manifest alone, so the likeliest source is the same thing, a verb
  acting on a stack gs could not read. Now `review_storage_unavailable` reads
  "the server's review storage is unavailable, so reviews cannot be read
  or changed right now; try again in a few minutes" in both API clients
  (`reviewclient.APIError`, `review.apiError`); the push refusal is a
  transient diagnosis ("nothing was pushed", next `gs push` in a few
  minutes) with no latch; and hydration returns that error, so `gs review
  create` and `gs commit --review` (`hydrateBeforeCarve`) stop before they
  commit, carve or push, and `gs checkout`, `gs status`, `gs switch` and
  `gs clone` say why the stack is missing. Tests:
  `TestReviewStorageUnavailableReadsPlainly`, the diagnose case from the
  sandbox's transcript, `TestEnsureHydratedSaysWhenReviewStorageIsDown`,
  `TestCommitReviewStopsWhileReviewStorageIsDown` (no commit is made). The
  import's findings hint and `gsadmin reviews import`'s named a
  `gsadmin review-audit` that does not exist; both say `gsadmin repo
  review-audit` now.
  Checked by hand against the same sandbox: the push says so and leaves
  no latch, and the next push after the database came back went through.
  It ships with the next `gs` release, which is not part of this step;
  the skill text ships with it too (the install stamp is computed from
  the embedded file, so nothing else changes with it).

- **Break-it pass fixes** (after step 13, R2111 to R2126). An
  adversarial pass tried to break the push path, the cutover and the
  client on a sandbox. What each finding became:

  - F10, a manifest pushed on branch a naming an open review of branch
    b. The push gave b's review a patchset at a's commit, classified
    initial, so b's LGTMs stood over code their approvers never saw.
    Pre-existing on git. Fixed: the push gate refuses a row whose record
    names another branch (R2111; no gs verb moves a review between
    branches by a push, and the PR eject rewrites the record's branch
    before it writes the new manifest), and a row the old manifest lacks
    on a review that already has patchsets is classified against its
    latest patchset, never initial, so the LGTM reset rules apply
    (R2112). Both tested on both sides.
  - F5, a row naming R2147483647 (or any number never handed out). It
    auto-created the record and the next allocation overflowed int4, so
    every create in the repo failed. Pre-existing on git, where the gate
    took the row and auto-created the record too; git's counter ignores
    records, so `gs review create` kept working there, but the web form's
    create (`allocateUnusedReviewID`) walks up to the planted number. Fixed:
    a row with no record must name a canonical number below the repo's
    counter (`NextReviewID`), so R5000 jumps are refused too (R2113).
    `raise-counters` after a restore still covers lost records, and a
    branch's own catch-up recreates them before the gate looks. One real
    flow pushed numbers a repo never handed out: `gs repo restore` into
    a repo made again. The restore now sends the stack's highest review
    number and the server raises the counter to it (R2125); an older gs
    cannot restore a stack into a recreated repo until it is updated.
    Test fixtures that pushed manifests naming unallocated reviews hand
    the numbers out first (`storetest.HandOut`).
  - F9, `GITSTACK_REVIEW_DATA=git` over cut-over repos. Fixed where the
    server can tell (R2114): in git mode with `GITSTACK_DATABASE_URL`
    set, `serve` refuses to start and `check-config` fails while any
    repo is cut over, naming the repos and the rollback. The question is
    one read-only query (`reviewdb.CutOverRepoIDs`, no migration); a
    database that does not answer is logged (serve) or listed as not
    checked (check-config), since the server always starts whatever
    Postgres is doing. Maintenance mode never asks, and the reviews
    subcommands run in postgres mode. Without the URL the runbook's rule
    is all there is; `backup-and-recovery.md` says so. A cut-over row
    whose repo no longer exists (`DeleteRepo` removes the directory
    before the rows, so a Postgres outage between the two leaves them,
    and its callers ignore the error) does not stop `serve`, which asks
    the registry; `check-config` cannot, and `reviews rollback --all`
    deletes such rows. `DeleteRepo` keeps its order: rows deleted first
    would leave a repo whose removal failed served from stale git.
  - F4, a land whose base moved before a Postgres outage stopped its
    record apply. Fixed: the minute job finishes pending land journals
    on cut-over repos (R2115), under the repo lock, after catching up the
    branches of the journals' reviews, and publishes a stack change for
    each branch it landed on, so open review pages read the landed state. The retried `gs submit` now says
    the review already landed (`already_landed`, R2116) instead of "no
    such open review".
  - F2, an interrupted `gs review rebase --stack --onto` leaving records
    ahead of the manifest. The land refusal now says which way they
    disagree (`records_ahead`) and gives the two recoveries that work,
    both tried on a sandbox: run the stack rebase again, or `gs sync`,
    which replays the rest of the stack and pushes (R2117). The minute
    job also brings a manifest level with records the server moved past
    it when the stack is whole (R2118, `syncManifestToStore`), which
    covers a server stopped before its own manifest write. A rebase
    stopped between reviews leaves the stack disconnected, which no
    manifest rewrite can make whole, so that case stays with the user.
  - F1, orphan push rows. Unrecorded rows were already pruned after a
    week; now an unrecorded row whose blob is not its branch's current
    manifest goes after a day, and one that is stays, however old,
    since a catch-up still needs it for the pusher (R2119). The
    `push_in_flight` refusal says to wait a few seconds and push again
    (R2120).
  - F3, `gs push` silent during an outage. It prints the server's "the
    push is saved; its review records will be written shortly" line,
    and the other post-receive record failures (R2121).
  - F8, a stale manifest mirror after `gs review abandon` of the top
    review. The abandon records the server's post-abandon manifest as
    the checkout's view of the server, so the slot is not read as an
    unpushed stack (R2122).
  - Terminal control characters in titles, comments, descriptions and
    names. `gs` prints them escaped (`\x1b`, `\u009b`) through
    `render.Safe` in the stack, review, list, log, revert and push views
    and in server error text, and one-line text (titles, subjects, names)
    through `render.SafeLine`, which escapes a newline too, so a title
    cannot print a row of its own; input is not refused (R2123). Review titles are capped at 500 bytes where one is
    set (gs review create, the web form's create, an API commit's
    review, split, fold, retitle), and refused there if it has a line
    break, on both sides, as `invalid_text` with a 400. The writes that
    take a title from elsewhere and must not fail (a GitHub pull
    request's, a revert's) clamp it instead: one line, cut to 500 bytes
    on a character boundary (`ops.ClampTitle`). A stored longer title
    still loads and saves, and comments and descriptions keep their
    64 KiB caps (R2124).
  - Not changed: writers may retitle another user's review (a product
    rule). F6 and F7 (a raw force push or delete of a branch or its
    manifest) stay documented hazards.

  Git mode. The characterization goldens regenerated with `-update` on
  `1615c5be` and on this stack are identical, git counts included. The
  client changes (F3, F8, the escaping, the `push_in_flight` hint and
  the restore's review number) ship with the next `gs` release, which
  should go out with the server deploy that carries R2113.

- **Before `Open` takes the cutover lock** (steps 3 and 12): 7
  `store.Open` sites pass no repo ID (`landing.go:432,628,665,735`,
  `hooks/socket/allocate.go:278`, `projection/combined.go:128`,
  `reviewfixture.go:227`), and operations still nest a second `Open`
  through the path-taking entry points (`store.LoadReview(ctx, bare, ...)`
  and the like open their own git handle). The ID has to be threaded
  into those sites, and the nesting removed as records, ops and the rest
  move onto the handle (steps 4 to 6), before `Open` can take the lock;
  otherwise one operation takes it twice and deadlocks against a waiting
  flip.

Doing this before the lease-backed `repolock` (open question 5 of the
storage design) shrinks that job: comment appends and `DropCIRequest`
leave the list of writers that hold no lock, and the read-side journal
check stops touching git.

## Risks

| Risk | Recommendation |
|---|---|
| Postgres holds the only copy of review data after cutover | Railway Pro with point-in-time restore first (step 14). HA stays at step 6 |
| A restore or a rollback reuses review numbers | `gitstack-server reviews raise-counters` in the restore runbook; the rollback runs in maintenance mode and copies counters into git with a margin; the import never lowers a counter |
| Records fall behind the manifest (a restore, `skip-push`) and a land ships stale content | `skip-push` force-records; `BuildPlan` refuses when a landing review's latest tip differs from its manifest row |
| A Postgres outage stops review reads and writes and refuses manifest pushes on cut-over repos and on repos whose flag has not been read since the server started (git-side repos already read keep working) | Accept for the transition window (every repo cut over in one session) and until step 6: plain pushes, clones and fetches keep working, the server keeps starting, and the "storage down" alarm watches the database |
| A manifest push commits and its recording fails | The branch's manifest and recorded manifest differ until a catch-up records it: the push's post-receive, the branch's next pre-receive or locked operation, or the minute job |
| A push is recorded twice, or two pushes are folded into one | The CAS on `recorded_manifest` lets only the first catch-up write; pre-receive catches up before validating, so each push is recorded on its own (only a restore folds them) |
| A branch whose catch-up keeps failing | That branch alone refuses manifest pushes and locked operations; the alarm after three strikes; the minute job retries; `gsadmin reviews skip-push` by hand; nothing is dropped silently |
| A server manifest write lands over a push not yet recorded | Closed in step 8: every repo-locked operation catches its branch up before it writes the manifest, so the push is recorded first with its own pusher and resolves. Before step 8 the next catch-up recorded it with the server's change as the system user's and failed its resolves, which is why step 8 lands before any cutover |
| A server manifest write dies before setting `recorded_manifest` | The next catch-up finds every tip already recorded (`serverRecordedTip`, extended to new rows) |
| An operation plans from records a push has not written yet | Catch-up first after every repo lock that acts on a branch |
| A hung Postgres holds the repo lock or a client's push | Short deadlines on every Postgres call under the lock and on the push path |
| A git-side review write races the flip and is lost | The handle holds the cutover lock shared from the flag read to the last write; the flip refuses while a receive-pack runs |
| A catch-up fails and the next push or operation goes ahead anyway | Any failure refuses; only the alarm waits for three strikes; transient failures refuse without a strike |
| A handle held across `repolock.Acquire` deadlocks against the flip | Rule 4, the two reordered sites, and the test-build assertion |
| A writer the inventory missed keeps writing review refs after cutover | The depguard rule at build time; the `review_ref_written` alarm at run time |
| The cutover lock and the receive-pack count are in-process | Prod is one server until step 7, and both are gone by then |
| Crashes mid-operation leave records and refs out of step | Stack operations keep today's order and rollbacks; the audits and heals that cover those states move onto the backend (What still covers a crash) |
| The import changes how a review reads | Ops imported in the git reader's order; the parity check compares folded projections and refuses the repo on any difference |
| Review queries grow with the number of reviews once the caches are gone | The query-count test over five pages |
| Every review test now needs Postgres | `pgtest` gives each package one database; CI already runs the container |

## Open questions

Resolved in review: durability (Railway Pro with PITR before cutover, no
export), the plain-refs claim (dropped), scope (journals and CI requests
move), Postgres everywhere (yes, no fake), the server always starts,
stack operations keep their order, push durability (catch-up to the
recorded manifest), routing by the Postgres flag alone (no marker file).
With pending rows gone, the question of keeping two pending tables after
the flip is gone too: the replay's review half is a catch-up.

Decided by default unless Joel says otherwise: **reads do not catch up.**
After a failed recording a branch's review data can be up to a minute
behind its manifest, until the minute job (or the branch's next push or
operation) records it. Reads stay lock-free.

**The hook log is on in production** (`GITSTACK_STORAGE_HOOKLOG=on` with
the shadow on; `gsadmin --env prod storage status` on 2026-10-20 showed
"hook log: on" with 0 gaps). `review_ref_written` reads `repo_ref_log`, so
the hook log must stay on until cleanup retires that alarm.

Nothing is open.

## Rejected

- **Review tables in SQLite first, ported at step 5.** No new runtime
  dependency now, but it ties review data to the volume step 7 removes,
  puts every comment behind the app's single SQLite writer connection
  (`db/connect.go:40`), writes the queries twice, and the two-server
  sandbox still could not share them.
- **Keep reviews in git and only drop the lease for op appends.** The
  objects would still move into the bucket at the flip and out again
  later, and a cold server would still need packs to show a comment.
- **Move the manifest too.** It changes the push protocol and needs a
  client release, and the manifest moves only under the lease anyway. The
  storage design keeps the atomic branch and manifest commit.
- **Move patchset pins.** They exist for reachability and `gs sync`
  fetches them by name.
- **Pending rows for pushes, keyed by push token and settled after the
  push ends** (ps2 and ps3 of this doc). Settling raced the push's own
  post-receive (a settle in `FinishPush` before post-receive ran
  recorded the push twice), "settle the repo first" refused operations
  on every branch for one branch's push, and a row that kept failing
  blocked the repo. Catching up to a recorded manifest needs no settling
  by token or boot id (the flip still counts running receive-packs per
  repo, for a different reason), is idempotent by its CAS, and only ever
  touches one branch. The second pass's N7 and N8 were about those
  rows and no longer apply.
- **Reorder stack operations so refs always precede records.** It would
  create new crash states (a manifest naming a review with no record, a
  branch moved past its records) that the current rollbacks and heals do
  not cover. Only the push recording is reordered.
- **Cut every repo over at boot, falling back to git on failure.** A boot
  that imports holds up the server, and a fallback for the whole process
  mixes repos that are already on Postgres with git. Per-repo flags with
  a retrying job keep each repo on one side.
- **A marker file in the bare repo for routing** (ps4 of this doc), so
  git-side repos would keep working through a Postgres outage. It can
  disagree with the flag: a rebuild from the bucket loses it
  (`storage/repocache/shadow.go:341`), a crash can lose an un-fsynced
  write, and a point-in-time restore to before the flip leaves a marker
  with no rows behind it, from which the job would create title-less
  records out of nothing. The flag alone has one truth; the cost is that
  a Postgres outage during the transition takes down review data on
  every repo.
- **Write to both git and Postgres after cutover.** It would keep git
  current, but it is a second write path to keep correct, and the
  rollback it buys is one Joel decided not to need.
- **Port the projection caches.** Batch queries by kind replace them, and
  the query-count test keeps them honest.
- **Make `/submit` idempotent on op id in this change.** It would change
  what retried bundles do and make the parity check fail on existing
  duplicates.
