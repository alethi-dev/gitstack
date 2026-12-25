# Cloud storage: repos in a bucket, refs in Postgres

Replaces waves 3 to 5 of [2026-09-30-scale-out.md](2026-09-30-scale-out.md).
Background: Anthropic's
[Redesigning source control](https://www.anthropic.com/engineering/redesigning-source-control)
(Scion).

## Progress

Where each step of the [order of work](#order-of-work) stands. Updated
2026-11-17; update it whenever a step moves.

| Step | State | Notes |
|---|---|---|
| 1. Agent API and partial clones | Done | `gs repo cat`, `ls`, `search`, `log`, `diff` and partial clones (R1743 to R1754) |
| 1b. Land model | Done | Linear history, land first, revert on red. Rebase lands can be reverted too (R2149 to R2158, gs 0.8.12) |
| 2. Seams | Done | One `gitserver` implementation with a contract suite; git pinned and probed daily; git's own gc replaced by a scheduled job |
| 3. Storage core | Built | `objstore`, `refstore`, `repocache`, the commit step and the five jobs, used only by the shadow. The lease-backed `repolock` is built (2026-10-25, R2177 to R2187, [open question 5](#open-questions)): every write takes a `repolock.Write` handle, production runs it on the volume lock as before, and `repocache.Locker` is the lease-backed backend. Pending-push replay is built (2026-10-25, R2211 to R2214, [A push](#a-push)): the next write of a repo, or `ReplayJob`, finishes a push whose post-receive never ran, through the hook socket's `socket.Replay`. `storagecore.Install` (2026-10-27, R2221) installs all three, the Locker with the replay and `ReplayJob`; only tests call it until the flip |
| 4. Shadow in production | Running since 2026-10-19 | Every repo is copied to the bucket and checked every 15 minutes and nightly. On 2026-10-24 every repo matched and the hook log had no gaps in 14 days. Deletes still run dry |
| Review data in Postgres ([known limit 1](#known-limits-and-the-plan-for-each)) | Done 2026-10-31 | Cut over 2026-10-24, every production repo ([review data design](2026-10-20-review-data-in-postgres.md)). 2026-10-31: the git code path, the cutover machinery and the `review_ref_written` alarm are removed and deployed, and the old review refs are deleted from git. `GITSTACK_REVIEW_DATA` stays at `postgres` on prod until a rollback past this build is ruled out |
| 5. App tables to Postgres | Done 2026-11-08 | Plan and sizes in [app tables to Postgres](2026-10-30-app-tables-to-postgres.md), which replace the sizes in the order of work below. Its prerequisites from step 5.5, the local delay test and the budgets, are in place (2026-10-30). 2026-11-01: stack 1 (prepare on SQLite), R2440 to R2466, is deployed (2026-11-01 17:34Z): request contexts through the user, device, registry, org, session and feedback stores; the single-writer writes in transactions with race tests; the `handles` table (migration 00046); the ready gate, which `mage deploy` now waits on; webhook retention (R2456) ([as built](2026-10-30-app-tables-to-postgres.md#stack-1-as-built)). Stack 2, R2478 to R2481, is deployed (2026-11-01 18:43Z): the Postgres baseline for the 43 SQLite tables (after migration 00048) beside the SQLite migrations, held to them by a parity test; `dbtest.Main` in the 39 test packages that open an app database; and `gitstack-server appdb import --dry-run`, which copies and verifies inside a Postgres transaction and rolls it back ([as built](2026-10-30-app-tables-to-postgres.md#stack-2-as-built)). The production dry run (step 4.1) passed on 2026-11-01: 32,690 rows in 43 tables copied and verified in 7.5 s, nothing refused ([the result](2026-10-30-app-tables-to-postgres.md#the-production-dry-run)). Step 5.5's retake with every app query counted is done (2026-11-01, below), and high availability is decided: not yet ([open question 6](2026-10-30-app-tables-to-postgres.md#open-questions)). The retake's two fixes that go before the switch (a per-request memo for the repo, user, membership and plan lookups; the admin snapshot out of the request) are built (2026-11-01, step 5.5). 2026-11-03: stack 3 (the port), R2561 to R2564 and R2567, is built and pushed, not landed: the queries in Postgres SQL on sqlc's postgresql engine, the app tables' pgx pools, serializable `db.Tx` with retry, tests on template databases; `GITSTACK_DATABASE_URL` required for the app tables, the entity cache's listener wired; the real `appdb import` with `--replace` and the gate's import step; feedback screenshots in Postgres; the docs ([as built](2026-10-30-app-tables-to-postgres.md#stack-3-as-built)). It switched production on 2026-11-08: landed at main `9a801a2f` and deployed at 04:37Z; the server copied the SQLite file in at boot (31,053 rows in 43 tables, 9 s) and opened, and the site was down about 13 s ([the switch](2026-10-30-app-tables-to-postgres.md#the-production-switch)). `/data/gitstack.db` stays on the volume for a rollback until cleanup (stack 5), two weeks on |
| 5.5. Performance | Budgets met but for lands (accepted) | Baseline and plan 2026-10-24; instrumentation deployed 2026-10-24; local delay test (`mage sandbox perf`) built 2026-10-24. 2026-10-30: baseline retaken over the cutover's first week and budgets set. Pages and API reads held; lands are 75% GitHub; lands, the user page, the review queue count, search and both push hooks pass 20 Postgres round trips. 2026-10-31: the review data schema change is built (summaries beside the op logs, real columns, patchset rows, records versions read once per page), tested on a point-in-time restore of production (every review read back unchanged, no summary drift) and landed, since deployed ([as built](2026-10-24-storage-performance.md#the-review-data-schema-as-built)); its migration is one way. 2026-11-01: the push and land round trip fixes are built: a unit of work sends its BEGIN with its first statement, its lock as one statement with its first write, and its COMMIT with the writes nothing waits for, and a record save bumps its version in its own statement. In the local delay test a push makes 24 Postgres round trips (was 37), a land 21 (was 31), a comment or approval 10 (was 15) ([as built](2026-10-24-storage-performance.md#the-round-trip-fixes-as-built)). Reusing reads within a request is skipped: the repeated reads are made outside the lock. Lands and pushes of big stacks still pass 20 round trips. 2026-11-01, later: retaken with every app query counted (request contexts deployed 17:34Z), from production only, 17:41 to 21:15Z. Counting SQLite and Postgres together, the review read (27 at p50, every request over 20), the review pages (40 to 47), lands (53; a stack 67), the feedback writes (41 to 43), the repo home (57), the user page (66) and the review queue count (35, most 69) pass 20; `gs review list --all` made 696 queries, a manifest read of a long stack 84. Most of it is the repo with its grants, the user and their memberships read again by each layer (3 to 7 times a request), then per-row loops. Seven fixes are sized: a per-request memo for those lookups and the admin snapshot moved out of the request go before the app table switch (without them the review list and review read pass their time budgets); batched record reads, batched dashboard reads, one plan resolution, bookkeeping after the response and small merges can follow. Routes production did not run (settings, org pages, admin, comments, approvals, big stacks) are not measured ([the retake](2026-10-24-storage-performance.md#the-retake-with-app-queries-counted-2026-11-01)). 2026-11-01, later: the two fixes that go first are built (R2514 to R2520), not yet landed: the memo, read through decorators over the user, repo, org member and plan lookups and cleared by every write (the app database's driver clears it too, for writes that go round the decorators), and the admin snapshot refreshed by a job instead of a page load. In the local tests the review read goes from 26 queries to 14, the review page from 37 to 17 (a site admin's from 49 to 21), the repo home from 23 to 18, a land from 41 to 27 and pre-receive from 13 to 10. Each request span now counts repeated queries (`gs.db.repeats`, `gs.pg.repeats`), and the core flows have query budgets in the test suite that fail on a repeat ([as built](2026-10-24-storage-performance.md#fixes-1-and-2-as-built), [keeping query counts down](2026-10-24-storage-performance.md#keeping-query-counts-down-2026-11-01)). 2026-11-01, later still: a cache of the same lookups shared across requests is built (R2535 to R2544), not yet landed. Every write to a table it reads clears that table's values before the write returns; another process's writes are heard through per-table versions that triggers bump and each request reads once; on Postgres the same triggers send `NOTIFY`, and a listener, built and tested but wired at the switch, clears every server's cache. With fixes 3 to 7 in and the cache warm, the review read takes 6 queries (10 with the memo alone), the review page 7 (13), the repo home 8 (14), a land 19 (22) and pre-receive 7 (9); `GITSTACK_ENTITY_CACHE=off` turns it off ([as built](2026-10-24-storage-performance.md#the-entity-cache-as-built)). 2026-11-04: deployed with the cache and retaken in production (01:30Z, 33 minutes, every app query counted): the review API made 15.5 queries at p50 (most 21), the review page 14 (18), the review queue count 10 (16), a land 22 (25) and the admin pages 22 (27); the cache answered 93% of lookups. Lands stay over 20, mostly GitHub calls, and that is accepted. 2026-11-09: measured under the storage core, where pushes and lands are over their budgets and the reads are inside theirs (row 6, [the core against the budgets](2026-10-24-storage-performance.md#the-core-against-the-budgets-2026-11-09)) |
| 6. Flip | On in production since 2026-11-14 | Needed Postgres high availability and step 5.5's budgets; on 2026-11-14 the budgets were accepted as they stand and high availability left off (below). 2026-11-08: the list left for the flip is built, not landed (R2611 to R2616, R2621 to R2623, [open question 5](#open-questions)): `GITSTACK_STORAGE=core`, checked by `check-config` and off by default and in production, makes the storage node install the core with its caches and hooks on the server's own disk and the shadow's checks and maintenance as its jobs; `RepoExists` reads the truth's row; pre-receive checks each pushed ref against the rows; imports clone off the volume and sizes come from the truth's packs; a push takes the lease twice; the holder is per process; a push waits 30 seconds at most for the lease, then gets a 503; a commit-step refusal reaches the client on the sideband. The core sandbox mode and its end-to-end run are built (2026-11-08, `mage sandbox up --core`, `mage storage e2e --core`, [open question 5](#open-questions)); the run and the sandbox found four bugs, fixed: the commit step's hook could not reach a hook socket path past macOS's limit, the review catch-up job read the stale volume, `gsadmin storage` under the core said the shadow was off and to turn it on, and boot work's git waited on a hook socket served only after the ready gate. Cache eviction and the volume's jobs turned off under the core are built, not landed (2026-11-08, R2646, R2647, R2649, R2651 to R2653, R2661, [open question 5](#open-questions)): `GITSTACK_STORAGE_CACHE_BUDGET`, half the scratch disk by default, an eviction job and eviction under pressure, a sweep of the caches' scratch, and `storage_cache_*` in server_health. The lossless way back is built (2026-11-08, `gitstack-server storage restore-volume` in maintenance mode, then the shadow, [open question 5](#open-questions)): it rebuilds each repo's volume folder from the truth, and the core's end-to-end run takes it, then finds the shadow over the restored volume copying nothing. The admin storage views, the server_health storage reading and the alerts under the core, and `reviews raise-counters` under the core, are built, not landed (2026-11-08, R2668 to R2675, [open question 5](#open-questions)): the storage node hands out the core's view of the truth, every `gsadmin storage` command and the console's storage pages read it (a copy refuses with `storage_core`), the reading raises `mismatch` on a check failure and the new `replays_stuck` on a push left 15 minutes without its replay, and the repair installs the core in its own process. Step 5.5's budgets were measured under the core on 2026-11-09 (R2687 to R2694, [the core against the budgets](2026-10-24-storage-performance.md#the-core-against-the-budgets-2026-11-09)): the reads, the pages, comments and approvals, and clones and fetches from a warm cache are inside their budgets, at one Postgres round trip more than off each; pushes (+751 ms server time at the test's delays, against 100 ms) and lands (+63%, against 20%) are not, mostly from work the delays do not explain: the commit step's hook stub starts the server binary for each run (60 ms on a laptop, six runs a push), the commit step packs each push again, and a push takes the lease five times. Built with it: a request's reads share one check of the truth, an upload's record is one statement, a fill downloads eight packs at a time, a push takes its lease once its upload has landed, and the catch-up job skips a repo whose version has not moved, so it no longer fills every cache each minute (R2700; drift in review data alone, such as a description for a deleted branch, records a dead server rebase left ahead of the manifest, or the push log's pruning, is caught by its hourly full look). Still open before switching it on: Postgres HA, the push and land budgets with production's delays (P1 to P7, L1, L2, the narrower commit-step walk and the caches' commit-graph are landed, R2814 to R2833; with no delay a push is now +96 ms and a land +21 ms on the fixture, inside budget, and delayed +295 and +115, [the remeasure](2026-10-24-storage-performance.md#the-commit-steps-walks-and-the-commit-graph-2026-11-13)), no request waiting on a cold fill after a deploy (the goal since 2026-11-11, [the plan](2026-10-24-storage-performance.md#the-first-request-on-an-empty-cache)), the bucket's real latency, and the bucket checklist; the switch itself runs the shadow's checks to zero difference first. 2026-11-14, each of these settled (Joel): the push and land budgets are accepted as they stand, at about +310 ms a push and +120 ms a land at production's latencies, to iterate on after the flip ([the remeasure](2026-10-24-storage-performance.md#results-of-measurement-3-puts-and-the-remeasure-2026-11-13)); high availability is not turned on for the flip; no request waits on a cold fill after a deploy, by the warm-up at boot (C1, C2, C4), which the first deploy under the core checks with `storage_cache_request_cold_fills`; the bucket's latency is measured (measurement 3); the shadow has run two weeks without a mismatch (the last, 2026-10-31 20:14 UTC, in the outage); and on the bucket checklist, production's app key is refused `DeleteObject` and `ListObjectVersions` outright, so it cannot purge a soft-deleted file either (a key for the deleting jobs opens the question again). `mage storage mode core` makes the switch in one write and one redeploy. Switched on 2026-11-14 at 16:31 UTC (commit ffc7bca, cache budget 3 GiB), after the doctor passed and no repo had a copy difference: the command took 71 seconds, the new server filled every repo's cache (343.5 MB) before it served, and a repo create, a push, a land and a clone of this repo right after all worked (a push's `receive-pack` about 285 ms, a land 264 ms). The one request cold fill counted was the new test repo's first, which had nothing to download. Three of its pieces are built under the storage core, which tests select (`repocachetest`, 2026-10-25, R2207 to R2210): a land whose base the commit step refused for a moved ref abandons as a lost race, `CommitFiles` builds its commit in the write's cache, and `DeleteRepo` marks the repo deleted in the truth; the push path is built too (2026-10-27, R2216 to R2224): `receive-pack` runs in the cache under the push's write, with the commit step served on the hook socket; post-receive deletes the push's pending rows, and its events go out once the write has ended; `CreateRepo` and `ImportRepo` write the truth; `storagecore.Install` is the one way in; and the reads are built (2026-10-27, R2225 to R2236, [Reads, as built](#reads-as-built)): every git read, clone and fetch included, runs in the repo's cache synced to the truth, never on the volume. What is left is in [open question 5](#open-questions). The fault-injection suite is built (2026-10-25, [as built](#fault-injection-as-built)) and every scenario ends whole. Its three findings are fixed: dead ref locks wedging a restarted server's cache, a lost answer to the commit step's `COMMIT` reported to git as a refusal (now read back; a land keeps its journal on any outcome it cannot be sure of), and a cache that lost its packs passing for current |
| 7. No volume | Done 2026-11-17 (batch C built, not deployed) | One server whose deploys overlap, made safe for two processes at once (step 2, deployed), then the volume removed (2026-11-16) and the volume-only code deleted in three batches: the core as the only storage (A) and the shadow, the volume jobs, the manifest gate, the volume backend and the volume commands (B), both deployed (prod f05da52); the SQLite import, the data dir and the Redis bridge (C, [as built](2026-11-15-no-volume.md#step-4-batch-c-as-built)), with the runbook rewritten as [storage.md](../operations/storage.md). Two servers all the time waits for a reason. The plan: [no volume](2026-11-15-no-volume.md) |
| 8. `gs mount` | Not started | |

## Status

The history of the plan; [Progress](#progress) is the current state.

Direction agreed 2026-10-17. The agent API (step 1) and the seams (step
2) come first; see [Order of work](#order-of-work). Step 4's local half,
the shadow, is built and off by default (see [As built](#as-built) under
Shadow mode), and so is its hook change log, behind a flag of its own
(see [The hook change log](#the-hook-change-log)). Step 3 is built and tested locally in `internal/storage`,
wired into nothing but the shadow: `objstore` (a folder and an S3
backend), `refstore`, `repocache` with the commit step, and the five jobs
(compaction, orphan sweep, tombstone cleanup, purge, and the integrity
checks at their three speeds) as library code, which the shadow runs on
their schedules. A review of it found one
configuration that loses data (a database that does not know the bucket's
repos could have the sweep delete them) and several cost problems; the
fixes are in the sections below: deletes need positive evidence and the
bucket is linked to its database by hand (see [Deletion safety](#deletion-safety)),
compaction is tiered, and replaced packs wait for a full integrity check.
On 2026-10-18 deletion safety was made simpler: every delete comes from
rows and waits 45 days, linking the bucket is a manual command, a bucket
listing is only an audit report, and the restore counter is gone (see
[Deletion safety](#deletion-safety)).
The lease-backed `repolock`
was blocked on `repolock.Acquire`'s signature, which could not carry what
a lease needs; on 2026-10-25 the signature changed and the lease-backed
backend was built behind it (see [Open questions](#open-questions),
question 5).

Decisions from 2026-10-17:

1. **No machine owns repo data.** Repo objects live in a bucket, refs and
   everything else in Postgres. Servers keep only a cache they can lose.
2. **Git's programs stay for v1.** `receive-pack`, `upload-pack`, rebase
   and the plumbing commands keep doing the hard parts, on a local copy
   built from the bucket. Each use sits behind a small Go interface, so
   any one of them can be replaced by Go code later without touching the
   rest (see [Encapsulation](#encapsulation)).
3. **Two ways in.** An API (`gs repo ...`) for looking and small edits
   with no clone, and partial clones for building (see [Clones](#clones)).
4. **Linear history, land first, revert on red** by default, configurable
   per repo (see [Landing model](#landing-model)).

This reverses one call in the scale-out doc. That doc rejected "git
storage off disk" because it read as a rewrite of git's server side. This
design avoids the rewrite: git's server side still runs, on a cache. The
new code is the layer that keeps the cache and the bucket in step.

## Why

- **The volume is the weak point.** Repos, SQLite and feedback uploads
  share one Railway volume. Hobby caps it at 5 GB. A volume service
  cannot run a second copy, and every deploy of it has a short outage
  (the `gs submit` 502s). Losing the volume loses everything, as the R152
  outage showed.
- **Sharding keeps the weak point.** The scale-out plan splits repos
  across several git servers, each still owning a volume. It adds
  capacity but keeps every one of those problems per shard, and adds repo
  moves and placement on top.
- **Agents.** The product bet is agents working on repos without full
  clones: reading files, trees and diffs, and committing edits through an
  API, later through a virtual checkout. That needs reads and commits that
  any server can answer, which a repo-per-machine layout makes awkward.

## End state

```
        browser / gs / git / agents (API through gs)
                       |
          servers (stateless, N replicas)
          each: app + git programs + a disposable repo cache
             |                |                 |
         Postgres          bucket          Redis (events)
   refs, repo versions,   git packs,
   leases, all app data   feedback assets
```

- **Bucket** (S3-compatible: Cloudflare R2 or a Railway bucket). Holds
  git pack files, named by their checksum and never overwritten.
- **Postgres** (managed, with point-in-time restore). Holds every ref,
  each repo's version number and pack list, the per-repo write lease, and
  all of today's SQLite tables.
- **Servers.** Any server can serve any repo. Each keeps a local bare
  repo per active repo as a cache, filled from the bucket. Deleting a
  cache loses nothing.
- **Redis.** Already optional today for live events. It becomes required
  once there are two servers.

## How git's data splits

Git stores four things. Three of them never change once written, because
each is named by the hash of its contents:

| Thing | Changes? | Lives in |
|---|---|---|
| Blob (file contents) | Never | Bucket, inside packs |
| Tree (directory listing) | Never | Bucket, inside packs |
| Commit | Never | Bucket, inside packs |
| Ref (a name pointing at a hash) | Yes | Postgres, one row each |

GitStack's stack state in git (manifests and patchset pins under
`refs/gitstack/`) is refs too, so it splits the same way with no special
handling; review records, comments and approvals are Postgres rows
([review data in Postgres](2026-10-20-review-data-in-postgres.md)) and
never reach the bucket. A push still moves the branch and its manifest
together: `gs push` uses `--atomic`, git hands both ref updates to the
commit step at once, and that step writes both rows in one Postgres
transaction. That is the property the scale-out doc's "reviews stored as
truth in Postgres" rejection was protecting, and it is kept.

## Rules

1. **The bucket plus Postgres is the truth.** A cache is never the only
   copy of anything a ref points at.
2. **Objects before refs.** New objects are stored in the bucket before
   any ref row points at them. A crash at any point leaves either the old
   refs (the write did not happen) or the new refs with every object
   present.
3. **One commit point.** Every ref change goes through one Go function,
   `refstore.Commit`. Under git it is reached from git's
   `reference-transaction` hook. Code that does not use git calls it
   directly. Nothing else writes ref rows, and a lint rule enforces it.
4. **Every ref change is a compare-and-swap.** It says "move this ref from
   A to B, only if it still points at A". A stale cache can therefore
   cause a refusal, never an overwrite.
5. **Writes hold the repo's lease.** One server at a time writes a repo.
   The lease carries a number (the epoch) that `Commit` checks in the same
   transaction, so a server that lost its lease cannot commit.
6. **The hook fails closed.** In `gitcmd`, hooks are on by default only
   under a write lease: a command started under one runs the lease's
   hooks folder and no other, and only the storage core's own git (cache
   sync, the integrity checks' rebuilds, compaction, the shadow copy)
   turns them off with `HooksOff`. A command with no lease runs no hook
   at all (`HooksDisabled`), except receive-pack's own hooks. No live
   request path holds a lease until the flip, so today no live git
   command runs the `reference-transaction` hook, except in the
   shadow's record mode (`GITSTACK_STORAGE_HOOKLOG=on`), where every
   unleased command runs a recording hook that never refuses (see
   [The hook change log](#the-hook-change-log)). The hook accepts a change to a stored ref only when the git
   command carries the lease token of the operation that ran it (a
   transaction that names no stored ref moves nothing in the truth, and
   the stub accepts it without asking). A write
   from code that does not hold the lease is refused, never let through.
7. **Git never tidies a cache on its own.** Every server git command gets
   `-c gc.auto=0 -c receive.autogc=false -c maintenance.auto=false` from
   `gitcmd` (landed with the scheduled gc job), and a gc only ever runs
   with hooks off: `gitcmd` never runs a hook for `gc`, `pack-refs`,
   `repack` or `maintenance`, whatever its caller asks. In git 2.39, `gc` and `pack-refs` send the hook a
   packed-refs transaction and then a `<oid> 0000 <ref>` delete line for
   every loose ref, the same line a compare-and-swap `update-ref -d <ref>
   <oid>` sends (a forced delete sends zeros as the old value). Run with
   hooks on, they would erase every ref in Postgres. The probes in
   `internal/gitbehavior` pin this and the hook's other behaviors.
8. **No object is deleted in v1** except when a whole repo is purged, or
   when compaction has copied every object of a pack into a newer one
   (see [Compaction](#compaction)).
9. **Every read checks its own work.** Objects are named by their hash.
   Every pack is verified when downloaded, so damaged bytes are refused,
   never served.

## Postgres tables

Four new tables, in Postgres from the start (see
[The database](#the-database)), plus small ones. The write lease is three
columns on `repo_state` (`lease_holder`, `lease_epoch`, `lease_expires`);
there is no table of leases. `repo_ref_anomalies`
records a delete the truth took while git kept the ref in the cache
(housekeeping run with hooks on). Nothing ever patches the truth from a
cache, since that could undo a delete that was meant; a row is logged
with the old value for an operator, and the integrity check fails until
it is resolved. `repo_pack_uploads`, `repo_pack_sweeps`,
`storage_binding`, `repo_purged` and `storage_guard` keep the deleting jobs safe (see
[Orphaned uploads](#the-commit-step)); `repo_checks` keeps the last
passing integrity checks (see [Integrity checks](#integrity-checks)):

```sql
-- One row per repo: its version, default branch and write lease.
repo_state (
  repo_id            text primary key,  -- repos.id; foreign key after step 5
  version            bigint not null,  -- bumped by every Commit
  default_branch     text not null,    -- what HEAD points at
  tombstone_horizon  bigint not null,  -- caches older than this cold-fill
  deleted_at         timestamptz,      -- set on delete, purged 45 days on (MinDeleteAge)
  lease_holder       text,             -- server instance id, null when free
  lease_epoch        bigint not null,  -- bumped on every acquire
  lease_expires      timestamptz,
  swaps              bigint not null   -- bumped by every compaction swap
)

-- Every ref. A delete leaves a tombstone so caches can sync by version.
repo_refs (
  repo_id   text,
  name      text,                      -- refs/heads/main, refs/gitstack/...
  target    text,                      -- object id; null = deleted
  version   bigint not null,           -- repo version that last changed it
  changed   timestamptz not null,      -- when; tombstone cleanup goes by it
  primary key (repo_id, name)
)

-- Every pack file in the bucket that belongs to the repo.
repo_packs (
  repo_id      text,
  file         text,                   -- <pack checksum>-<ulid>, unique per upload
  seq          bigint not null,        -- repo version that added it
  bytes        bigint not null,
  objects      int not null,
  replaced_by  text,                   -- set by compaction
  added        timestamptz not null,   -- compaction merges packs an hour old
  replaced_at  timestamptz,            -- files deleted 45 days after
  replaced_swap bigint,                -- repo_state.swaps of that swap
  primary key (repo_id, file)
)

-- A push whose refs are committed but whose post-receive work is not done.
repo_push_pending (
  repo_id   text,
  push      text,                      -- ulid
  refs      jsonb not null,            -- the ref lines git committed
  env       jsonb not null,            -- the push's pusher, id and repo (00017)
  created   timestamptz not null,
  primary key (repo_id, push)
)

-- Uploads started and not yet committed: the sweep's evidence. Written
-- before the first byte is put; deleted by the commit that records the pack.
repo_pack_uploads (
  repo_id   text,
  file      text,
  started   timestamptz not null,
  primary key (repo_id, file)
)

-- Upload files the orphan sweep claimed; no row may ever name one.
repo_pack_sweeps (
  repo_id   text,
  file      text,
  swept     timestamptz not null,
  primary key (repo_id, file)
)

-- The bucket this database owns; the bucket's marker file holds the same
-- id and identity.
storage_binding (
  one               boolean primary key, -- at most one row
  bucket            text not null,       -- the link id
  created           timestamptz not null,
  system_identifier text,                -- the database it was made for:
  database_name     text                 -- null for a link from before identities
)

-- The delete pause (Deletion safety, rule 5). One row, made by the
-- migration; only an operator sets it.
storage_guard (
  one                  boolean primary key,
  deletes_paused_at    timestamptz,      -- set: the deleting jobs delete nothing
  deletes_paused_by    text,             -- the admin who set it
  deletes_pause_reason text
)

-- When each daily job last ran: the bucket audit (Deletion safety,
-- rule 7), the full integrity check, and the deleting jobs. One row per
-- job.
storage_schedule (
  name     text primary key,           -- 'audit', 'full_check', 'orphan_sweep', 'tombstones', 'purge'
  last_run timestamptz                 -- null: never; the job runs once a day after it
)
-- storage_audit (00014), the audit's old one-row schedule, is no longer
-- read; 00016 drops it.

-- Repos the purge removed. Their ids are never created again.
repo_purged (
  repo_id          text primary key,
  purged_at        timestamptz not null,
  files_deleted_at timestamptz         -- null: the purge's file phase is not finished
)

-- The last passing integrity checks of each repo.
repo_checks (
  repo_id        text primary key,
  generation     bigint not null,    -- bumped by every failed check
  passed_version bigint,             -- null: the 15-minute check is due
  passed_swaps   bigint,             -- swap count that check's snapshot saw
  passed_at      timestamptz,        -- when that check passed
  full_swaps     bigint,             -- the same, for the last full check
  full_at        timestamptz         -- when the last full check passed
)

-- Ref changes that may have lost data: a delete the truth took while git
-- kept the ref in the cache. An open row fails the integrity check.
repo_ref_anomalies (
  id          bigint primary key,      -- generated identity
  repo_id     text not null,
  name        text not null,
  old_target  text,                    -- the value the cache still holds
  kind        text not null,
  detail      text not null,
  seen        timestamptz not null,
  resolved_at timestamptz              -- null while open
)

-- The hook change log (shadow record mode only; decides nothing): each
-- ref line the reference-transaction hook saw, kept 14 days.
repo_ref_log (
  seq        bigint primary key,       -- generated identity
  repo_id    text not null,            -- '' for a git dir that is no repo's
  ref        text not null,
  old        text,                     -- null: absent
  new        text,                     -- null: deleted
  phase      text not null,            -- prepared, committed or aborted
  git_dir    text not null,
  command_id text not null,            -- <git subcommand>-<id>
  at         timestamptz not null
)

-- Hook calls whose lines were lost (the hook could not reach the server,
-- or the server's queue was full), kept 14 days.
repo_ref_log_gaps (
  id      bigint primary key,
  repo_id text not null,
  git_dir text not null,
  phase   text not null,
  lines   integer not null,
  source  text not null,               -- hook or server
  at      timestamptz not null
)

-- Ref changes a copy saw with no committed log line: hook missed. Kept.
repo_ref_log_missed (
  id      bigint primary key,
  repo_id text not null,
  name    text not null,
  ref     text not null,
  old     text,
  new     text,
  writer  text not null,               -- the likely writer
  detail  text not null,
  seen    timestamptz not null
)

-- The shadow's status per repo (shadow mode only; decides nothing).
repo_shadow (
  repo_id         text primary key,    -- no foreign key: a first copy can fail first
  name            text,                -- ns/name at the last copy
  copied_at       timestamptz,
  copied_version  bigint,
  copy_error      text,
  copy_failed_at  timestamptz,
  copy_diff       text,
  check_kind      text,                -- the last failed check: connectivity or full
  check_error     text,
  check_failed_at timestamptz
)
```

Bucket layout: `repos/<repo_id>/packs/<file>.pack` and `.idx`. Repo ids
are ULIDs that are never reused, so a deleted repo's files can never be
mistaken for a new repo's. Pack files get a fresh name on every upload,
even when two uploads have identical bytes, so a retried write or a rerun
compaction never shares a file with an earlier attempt that the orphan
sweep might be deleting.

## The repo cache

Every server keeps a bare repo per active repo on local disk.

**Sync** brings a cache up to the truth. It runs before every operation:

1. Read `repo_state.version`. If it equals the cache's version and the
   cache is not marked dirty, the cache is current. This is one indexed
   read.
2. Otherwise read everything in one `REPEATABLE READ` transaction, so the
   version, packs and refs come from the same moment: version `V`, the
   packs with `seq` in (cache version, `V`] (a replaced pack is swapped
   for its replacement), and the ref rows with `version` in that range.
   A cache older than `tombstone_horizon`, or marked dirty, reads every
   live pack and every ref instead.
3. Download each pack to a temporary name, check its checksum, then move
   the `.pack` into `objects/pack/` before its `.idx`. Git ignores a pack
   until its index is there, so a reader never sees half of one.
4. Apply the refs with hooks off, in two `update-ref --stdin`
   transactions: deletes first, then creates and updates. One transaction
   cannot delete `refs/heads/a` and create `refs/heads/a/b`.
5. Point `HEAD` at `default_branch`. `symbolic-ref` runs no hook in git
   2.39 and ref rows cannot hold a symref, so `HEAD` is never a row.
6. Record `V`.

Syncs of one repo on one server run one at a time. A server never syncs a
cache that one of its own operations is writing under the lease; that
operation synced when it started and keeps the cache current itself.

**How the cache's version moves during a write.** The hook also runs in
git's `committed` state, after git has moved the cache's refs. Only then
does the cache's version advance, and only if the new version is exactly
one more than the cache's. Anything else marks the cache dirty: a gap, a
`committed` callback that never comes because git died after the
Postgres commit, or a git error after a `prepared` hook succeeded. A
dirty cache rereads every ref on its next sync. Reapplying rows is
harmless, so this costs time, never correctness.

**A cold cache** (first use on this server) downloads every live pack and
writes every ref. The gitstack repo itself has about 1,700 reviews, so
roughly 10,000 refs. It should fill in seconds; step 2 times the largest
production repo. A large repo takes longer; see
[Large repos](#large-repos).

**Readers during a sync.** Git's readers pick up packs added while they
run, and `gitserver/local` opens go-git repos per call (`local.go`), so
those see new packs too.

**No gc in a cache.** Nothing gc's or repacks a cache: compaction
replaces packs in the bucket, and a cache only ever adds the packs its
syncs download, which its state file records. The scheduled `gc` that
runs on the volume today must not run on caches after the flip.

**Eviction.** Each cache counts the requests using it. A cache is deleted
only at a count of zero, when no lease is held on it, and when disk use
passes a budget. A long clone therefore never loses its folder. This
replaces today's low-disk guard.

## Writes

### The commit step

Every write ends the same way, whatever started it:

1. Git prepares a ref transaction (from `receive-pack`, `update-ref`, a
   rebase in a temporary worktree, a fetch) and runs the
   `reference-transaction` hook in the `prepared` state. At that moment
   the new objects are in the cache and the refs have not moved.
   `receive-pack` has already moved the pushed objects out of quarantine
   by then.
2. The hook is a stub (`exec gitstack-server hook reference-transaction`)
   that hands the ref lines and the lease token to the server over the
   existing hook socket. The handler never takes `repolock`: post-receive
   holds it while its own `update-ref` calls run the hook.
3. The handler drops lines it does not store: every name outside `refs/`
   (`HEAD`, `ORIG_HEAD`, `REBASE_HEAD`, `CHERRY_PICK_HEAD`, `REVERT_HEAD`)
   and the per-worktree `refs/worktree/`, `refs/rewritten/` and
   `refs/bisect/`. A transaction with nothing left is accepted as is.
   The stub accepts such a transaction itself, without calling the
   server, and answers every state but `prepared`, `committed` and
   `aborted` (newer gits' `preparing`) the same way (built 2026-11-16,
   [below](#hook-calls-for-refs-the-truth-does-not-store-2026-11-16)).
4. It refuses once one git process would have deleted more than 50
   distinct refs, counted across all its transactions, unless the
   operation declared a bulk delete. This is a second guard behind rule
   7; a per-transaction count would miss gc, which sends one transaction
   per loose ref. `gitcmd` gives every leased git process an id, which
   its hooks pass on. Counting per process, not per operation, leaves
   multi-command work alone: a land deletes about k+3 refs for k landed
   reviews and a stack abandon up to one per review, each in a git
   process of its own. The single-process bulk deletes (prune of foreign
   refs on import, the admin's invalid-review prune, dangling pin repair)
   declare a bulk delete.
5. It collects the objects the bucket lacks:
   `git rev-list --objects <new targets> --not <stored targets>`, fed to
   `git pack-objects`. The stored targets come from Postgres
   (`repo_refs.target` for the repo), never from the cache. The cache can
   hold a ref with no row (a writer the hook never saw, or a shadow copy
   that failed), and trusting it would leave that ref's objects out of
   every later upload. If any object is missing, `rev-list` fails and the
   write is refused, which doubles as a connectivity check.
6. It uploads the pack and its index under a fresh file name, with a
   checksum on the upload so the bucket rejects damaged bytes. A
   transaction that adds no objects (a delete, or a ref moved to a commit
   already stored) uploads nothing.
7. It runs one Postgres transaction:

   ```sql
   BEGIN;
   SELECT lease_holder, lease_epoch, lease_expires > clock_timestamp()
     FROM repo_state
     WHERE repo_id = $1 FOR UPDATE;          -- must be ours and live, else abort
   SELECT name, target FROM repo_refs
     WHERE repo_id = $1 AND name = ANY($names);
   -- per ref line, against that read (no row counts as a null target):
   --   target IS NOT DISTINCT FROM $new: already done, drop the line
   --   target IS DISTINCT FROM $old: abort
   -- nothing left: COMMIT here, with no version bump
   UPDATE repo_state SET version = version + 1
     WHERE repo_id = $1 RETURNING version;   -- $v
   -- per remaining ref line ($new is null for a delete):
   INSERT INTO repo_refs (repo_id, name, target, version, changed)
     VALUES ($1, $ref, $new, $v, clock_timestamp())
     ON CONFLICT (repo_id, name) DO UPDATE
       SET target = excluded.target, version = excluded.version,
           changed = excluded.changed
       WHERE repo_refs.target IS NOT DISTINCT FROM $old;  -- 0 rows: abort
   INSERT INTO repo_packs (...) VALUES (...);
   DELETE FROM repo_pack_uploads WHERE repo_id = $1 AND file = ANY($files);
   -- for receive-pack only:
   INSERT INTO repo_push_pending (...) VALUES (...);
   COMMIT;
   ```

   The compare-and-swap is the read under the row lock, not the upsert.
   When a ref has no row, the upsert's INSERT finds no conflict and never
   compares, so on its own it would create a row for an update that
   expected the ref to exist, and the answer would change once that ref's
   tombstone was dropped. The read refuses such an update: no row is a
   null target, so only an old value of null (a create) matches it. A
   refusal also marks the cache dirty, so its next sync rereads every ref.
   The upsert's `WHERE` stays as a second check.

   `IS NOT DISTINCT FROM` and the upsert let a ref be created again after
   it was deleted (its tombstone has a null target). GitStack does that
   constantly: GitHub pulls reuse `refs/gitstack/github-incoming/*`, and
   land journals and CI refs come and go. A line whose ref already holds
   its new value is done: git 2.39 sends a packed ref's delete through
   the hook twice, and the second call finds the first already applied.
8. If the transaction commits, the hook exits 0 and git moves the cache's
   refs. If anything fails, the hook exits non-zero and git aborts.

`$old` is the cache's current value, not the value the caller passed,
which is all zeros for a forced update. Under the lease the cache was
synced at the start of the operation, so `$old` matches unless the lease
was lost. The compare-and-swap is the second guard behind the lease check.

**A refusal kills the git command.** In git 2.39 a `prepared` hook that
exits non-zero makes git stop with `fatal: ref updates aborted by hook`
(exit 128). So:

- The handler records why it refused (ref moved, lease lost, object
  missing) against the operation, and `refs.UpdateRef` turns that into a
  sentinel error. Today's compare-and-swap retry loops look for git's
  "cannot lock ref" text (`refs/objects.go`); they treat the sentinel the
  same way, so they keep retrying instead of failing hard.
- The lease's context is never cancelled while a commit step is
  uploading or in its transaction. A failed renewal marks the lease lost;
  the fencing check refuses the next commit.

**A crash between the Postgres commit and git's local update** leaves the
truth moved and the cache behind. The caller may see an error for a write
that happened, which can already happen today if the server dies right
after `update-ref`. The `committed` callback never comes, so the cache is
dirty and the next sync rereads it. Land journals (`ReconcilePending`)
already finish half-done lands, and pending pushes are finished as below.

**Orphaned uploads.** An upload whose transaction rolled back leaves a
file no row lists. A daily sweep deletes such files once they are 45 days
old, and only on positive evidence: every uploader (the commit step,
compaction, import) records the upload in `repo_pack_uploads` before it
puts a byte, under the repo's row lock, so a repo with no row refuses the
record and nothing is uploaded for it. The commit that records the pack
deletes the record in the same transaction, so a record only ever stands
for an upload that has not committed. The sweep never lists the bucket:
its work list is the upload records older than the minimum age (45 days,
see [Deletion safety](#deletion-safety)), and it deletes the two files
each names, only when no pack row (live or replaced) names the file. A
file no record names is never deleted, only reported (the audit and the
integrity check count them).

Age and evidence do not make a delete safe on their own: a server that
stalls between its upload and its transaction could still commit a row
for a file the sweep has deleted, and unique names do not help there,
since it is the same upload. So the sweep first claims each file: in one
transaction under the repo's row lock (the lock `Commit` takes), it
checks that the record is there and no row names the file, and records
it in `repo_pack_sweeps`. `Commit` and the compaction swap refuse a
claimed file, so the late commit is refused (a retryable refusal: the
retry uploads under a fresh name) and never points a ref at a deleted
file. Then it deletes the file, then the record. Unique names keep a
retry, or a rerun compaction, clear of the claimed file.

The other deleting jobs, and what keeps all of them from deleting what
they must not, are in [Deletion safety](#deletion-safety).

#### Hook calls for refs the truth does not store (2026-11-16)

git runs the reference-transaction hook for every ref transaction, and
most of a restack's are on names the truth does not store: rebasing a
review in a temporary worktree moves that worktree's `HEAD`,
`ORIG_HEAD`, `REBASE_HEAD` and `CHERRY_PICK_HEAD` several times. On
production's git 2.39 a land that restacks six reviews runs the hook
120 times for those (54 transactions) and none of them stores anything;
git 2.54 on a Mac runs it 279 times (it adds `AUTO_MERGE` and a
`preparing` call for every transaction). Each run started `sh` and
`curl`, about 10 ms a transaction on Linux and 20 ms a run on macOS.

The stub now reads git's lines with the shell's own `read` and calls the
server only for a transaction that names a stored ref, in the
`prepared`, `committed` or `aborted` state. The rule is
`repocache.Stored`'s: `stubs.InstallLeaseStubs` writes its prefixes
(`repocache.StoredNamespaces`) into the stub's `case` patterns, and a
test runs the stub on a table of names and checks it calls the server
exactly when `Stored` says the name is stored. A line it cannot split
into three fields goes to the server, which refuses it. Measured:
the six-review restack on git 2.39 in Linux (Colima) took 1.1 to 1.7 s
before and 0.28 to 0.35 s after (0.15 s with no hook at all); the
same land in `gitserver/local`'s test on a Mac went from 309 calls to
the commit step to 30, and from about 6.2 s to 3.9 s. Production saw it only in
lands that rebase: since the flip, pushes and single-review lands made
no such transaction, stack lands 4.2 on average and 49 at most, about
half a second of a 7.8 s land.

Why what the commit step guarantees still holds:

- Only stored refs reach the truth, and every transaction that names one
  still goes to the server, all its lines included, so step 3 to 8 run
  as before on it. The stub and `Stored` cannot drift apart: the stub is
  built from the same prefixes, and the agreement test fails if they
  disagree.
- For an unstored transaction the server did nothing but answer: the
  delete cap counts stored deletes only, a prepared transaction with no
  stored name was noted with no version and no names and only its own
  `committed` or `aborted` call took it back, and `handOver` passes a
  check only to a transaction with a stored name of the same command.
  git sends the same lines in every state of one transaction, so the
  stub skips all of its calls or none.
- Such a transaction is no longer refused when the lease is lost, the
  token is missing or names an ended write, or the hook runs in another
  repo. Each of those refusals guards the truth, and these transactions
  never write it. A command that lost its lease is still stopped before
  it starts (`gitcmd`), and its first stored ref change is refused.
- Rule 6 is unchanged for stored refs: no curl, no socket, no answer in
  time or any answer but 2xx refuses.

### A push

1. The client's `info/refs` request reaches any server. It syncs the cache
   and advertises refs from it. Today this step also repairs dangling
   patchset pins (`PreparePush`), which is a write, so it takes the lease
   for that repair; under the core the advertise takes the lease anyway,
   and runs the repair in that write (2026-11-08).
2. The `POST git-receive-pack` request may reach a different server. It
   reads the client's upload into a file first (up to 256 MiB, built
   2026-11-09, R2693), so a slow client holds no other writer up; then it
   takes the repo's lease, syncs, and runs `git receive-pack` on the cache
   as today: quarantine, pre-receive checks, post-receive review
   bookkeeping.
3. **Pre-receive checks the compare-and-swap first.** Built
   2026-11-08 (R2621) under the core: `Write.MovedRefs` reads the rows
   under the push's lease (`refstore.RefTargets`). For each pushed
   ref, the old value the client sent must equal the ref's row. A stale
   push is refused here with a normal per-ref message, not by the hook
   killing `receive-pack`, which the client would see as a dropped
   connection. After this check only a lost lease can make the hook
   refuse.
4. Git's ref update goes through the commit step, which also writes a
   `repo_push_pending` row in the same transaction. A push without
   `--atomic` (plain `git push`; `gs push` always sends `--atomic`) runs
   one ref transaction per ref, so it writes one pending row per ref.
5. Post-receive's own writes (patchset pins, review metadata, push ids)
   are ordinary `update-ref` calls, so each goes through the commit step.
   When post-receive finishes, it deletes the pending rows.
6. The lease is released when `receive-pack` exits.

**A push whose post-receive never ran** (the server died, or the lease
was lost after the refs committed) leaves pending rows. The next operation
that takes the repo's lease runs post-receive's bookkeeping for rows older
than a minute, then deletes them. That bookkeeping must be safe to run
twice; step 2 checks it is.

As built (2026-10-25, `repocache/replay.go`, `hooks/socket/replay.go`):

- The row keeps what post-receive reads besides the ref lines: the
  reference-transaction stub forwards receive-pack's pusher, push id and
  repo id and name (`repocache.PushEnv`), and the commit step stores them
  in the row's `env`.
- `BeginWrite` learns from the sync's one read of `repo_state` whether
  the repo has pending rows at all (`State.PendingPushes`), so a write
  pays nothing more when it has none. With rows, it lists those older
  than `ReplayAfter` (a minute; a writer that lost its lease may still be
  running a younger one's post-receive, so `repocache.New` refuses one
  shorter than the lease's TTL, and a negative one, which replays any
  age, is for tests only) and never one of its own write,
  then, oldest first, runs `Options.Replay` under the new write and
  deletes the row under the write's lease. It stops at the first replay
  that cannot run, so a repo's pushes finish in order.
- `socket.Replay` is post-receive's own work (`postReceive`, which
  `handlePostReceive` now calls too) on the row's lines and environment:
  the review records of a manifest push, the description retire of a
  branch delete. It runs as a hook inside the write, rejoining it by its
  token (`repolock.ForHook`), so it never takes the lock, and refuses when
  there is no write to rejoin. Its events (ReviewsChanged, and the
  BranchesMoved the app turns into the meter, the mirror push and the CI
  sweep) are returned, not published: the write ends first, the events go
  out, and the operation takes a write afresh, since the app's handlers
  write the repo back. What the client would have read is logged.
- So a push's post-receive work is finished once. A row whose delete
  fails (the lease lost) is replayed again by a later write, which
  records nothing twice: with review data in Postgres the catch-up
  records each push once. Its events go out only after a delete
  succeeded, so at most once; a server that dies between the delete and
  the publish loses them.
- A repo no write comes to has its pushes finished by `ReplayJob`
  (`ReplayPending` every minute and at start, over
  `refstore.PendingPushRepos`), which is also how a restarted server
  finishes its dead predecessor's. The pass waits at most
  `ReplayRepoTimeout` (10 seconds) for each repo's lease: a repo whose
  lease is held waits for the next pass, and the others go on. A push without `--atomic` on git 2.39
  leaves one row per ref, each replayed as a post-receive of its own, so
  such a push is metered once per ref.

The whole push holds the lease, so nothing can write the repo between
pre-receive and post-receive. That closes the lock gap the in-memory
manifest gate covers today (`hooks/socket/manifestref.go`), and the gate
can go.

### A land, and other stack operations

These are unchanged inside: under the lease, after a sync, the existing
code in `gitserver/local` runs against the cache. Squash builds a commit
with `commit-tree`, rebase lands use a temporary worktree, the journal ref
is written first and `ReconcilePending` heals a crash. Every `update-ref`
along the way goes through the commit step. Today `ReconcilePending` also
runs from review reads (`landing.go`); in this design it takes the lease
when it has something to finish.

A land makes many single-ref updates today, and each one now also costs
an upload and a Postgres write. Step 2 measures this. If lands get slow,
the fix is grouping a land's ref writes into one `update-ref --stdin`
transaction, which is also more atomic than today.

### Comments, approvals and other review writes

They are Postgres rows ([review data in Postgres](2026-10-20-review-data-in-postgres.md)),
written in a unit of work that locks the repo's `review_repos` row. They
move no ref, so they take no lease and never reach the commit step.

### Agent commits through the API

A new operation, `CommitFiles(repo, base ref, file edits, message)`, built
the way settings proposals already build commits (`local/settings.go`): a
temporary index, `read-tree`, `update-index`, `write-tree`, `commit-tree`,
then `update-ref`, which goes through the commit step. Under git it needs
no checkout. Without git it is plain Go: hash the new blobs, rebuild only
the trees on the changed paths, write the commit, call `refstore.Commit`.

### Repo create, import and delete

- **Create:** a `repo_state` row with the default branch, then the
  initial refs through the commit step, as today's seed does.
- **Import:** `git clone --mirror` into a temporary cache, then upload its
  packs and insert its refs in one transaction instead of renaming the
  folder into place. The `repo_state` row is created first: the orphan
  sweep deletes files of a repo with no row.
- **Delete:** set `deleted_at`. Ref rows and packs stay, reads and writes
  refuse, and clearing `deleted_at` undoes it. After 45 days a purge job
  removes the rows and then every file under the repo's bucket prefix. Its transaction takes the
  repo's row lock and refuses while a write lease is live; deleting the
  row ends every lease, so a server that held one commits nothing after,
  and a restore racing the purge either wins or finds no row. The same
  transaction records the repo in `repo_purged`, and `CreateRepo`
  refuses an id listed there (checked after its insert, so a create
  racing the purge of the same id waits for it and then sees the record).
  A server that still holds a cache of the repo finds no row on its next
  sync, refuses, and drops the cache. A purge checks the binding first; one
  that dies between the rows and the files leaves `repo_purged.files_deleted_at`
  unset, and the next purge pass finishes it.
- **Default branch change:** a `refstore` call that updates
  `default_branch` and bumps the version, so every cache resets `HEAD`
  on its next sync.

## Reads

Every read syncs first (one version check when warm), then runs the
existing code in `gitserver/local` against the cache: go-git object reads,
`git log`, `diff`, `rev-list`, code search with its `cat-file --batch`
pools. Nothing in the read code changes.

Objects never change, so every cache of an object (the diff caches, the
search blob cache) stays correct forever. Only "where does this ref
point" goes stale, and sync answers that.

**Clone and fetch** run `git upload-pack` on the cache. The `info/refs`
and `POST` halves of a fetch may reach different servers. A server whose
cache lacks a wanted object syncs and tries again. Objects are never
deleted, so a synced cache always has them.

### Reads, as built

Built 2026-10-27 under the storage core, which only tests install
(`repocachetest`, `storagecore.Install`); production runs the volume
backend and reads the volume exactly as before.

**One choke point.** Every read in `gitserver/local` finds its repo through
`readRepo` (`local/readview.go`), and the reads that hand back a stream
through `viewRepo`; nothing reads through `Server.path` any more.
`readRepo` asks the backend in use for a read view
(`repolock.OpenRead`), runs the read in `View.Dir()`, and runs it once more
when `View.Recover` says the failure may have been a missing object and
the folder is whole again. Under the volume backend the view is the
volume's folder and `Recover` always says no, so nothing changes there.
Under the storage core `repocache.Locker.OpenRead` is `Manager.Open`: the
repo's cache, synced to the truth, held for the read.

**Freshness rule.** A read sees every write the truth committed before
the read began, except that on the server holding the repo's write, a
read may lag that write's own in-flight commit. (`repolock.Reader` and
`repocache/freshness.go` state it in the same words.) Each read syncs:
one indexed read of `repo_state` when the cache is current. Reads that
arrive while another read's sync of the same cache runs wait for it
(syncs of a cache run one at a time), and a read is served by a sync that
began reading the truth after the read arrived (`syncRead`), so a burst
of reads of one repo costs one or two version checks, and a read never
reuses one that began before it. There is no time window: a write
committed on another server just before a read is always seen.

The exception is the writing server's own. A read there does not sync
(the write keeps the cache), so it reads the refs as the write moves
them, which lag the truth in two places. Between the commit step
committing a transaction and git renaming the ref, the truth has the new
value and the cache the old one. And when the commit step resolves a lost
`COMMIT` answer as committed and git then aborts the transaction, the
cache misses that commit for the rest of the write: the cache is marked
stale, so the first sync after the write rereads every ref. Resyncing the
write's cache before its next git command would close that second gap,
but a write's git commands get no hook between them (the lease is only
consulted as each command is built, and some run side by side), so it is
left: every ref change the write makes after it is a compare-and-swap
against the truth, so the stale cache can cause a refusal (which
`Write.Explain` turns into a resync), never an overwrite.

**Reads and writes in one cache.** Reads take no lease and never wait for
a write. On the server that is writing a repo, a read does not sync (the
write keeps the cache current) and reads the cache as the write moves it;
the cache's refs move only once the commit step has committed them, so a
read never sees a ref the truth has not taken, though it may lag one
(the freshness rule's exception). A read on any other server
syncs from the truth. A write whose lease is lost stops counting as the
cache's writer, so reads sync again.

**A sync's refs.** A sync applies its ref deletes and updates in one
`update-ref` transaction, so a read in the cache never sees the deletes
done and the updates not yet. Git refuses one transaction that deletes
`refs/heads/a` and creates `refs/heads/a/b` (or the other way round), so
when a sync's deletes and updates clash as a directory and a file they go
in two, deletes first, and a read in between briefly sees the deleted
refs gone and their replacements not yet there. A read whose sync finds a
ref locked (a git of a write that lost its lease here may still hold the
lock) syncs once more after 200 ms; a second refusal is the read's
error, which the caller may retry.

**Eviction.** A read view counts as a use of the cache until it is closed,
and eviction passes over a cache in use. A read that returns a stream
(`OpenBlob`, `DiffBlob`) closes its view when the stream is closed.
Eviction's size walk used to fail on a file that vanished mid-walk (a
sync's lock files come and go); it now counts it as gone.

**A missing object.** `View.Recover` marks the cache stale and syncs it in
full (every ref, every live pack it lacks) when the read reported
`repocache.ErrMissingObject` (only the upload-pack exchange reports it,
from git's stderr) or the cache
has lost a pack it synced (a stat per recorded pack, paid only by a failed
read). Other failures, an unknown revision or a missing path, are the
repo's answer and are not retried: a client can ask for them at will, and
a full sync would not change them. A read runs at most twice. A read that
writes to its caller as it goes (`FileDiff`, `AuthorLog`, upload-pack)
runs again only when it had written nothing; the cache is repaired either
way, so the client's next request finds it whole. Reads that swallow
errors (`Commits` skips a revision it cannot resolve, `CountCommits`
answers -1) do not trigger the repair; the next failing read does, and so
does the server's next start.

**Clone and fetch** (`local/uploadpack.go`). Under the storage core the
upload-pack advertise and exchange run in the read view. The
advertisement is the cache's refs, which the sync made the truth's, and
`HEAD` is `repo_state.default_branch` (sync step 5). The two halves of a
fetch may reach different servers; each syncs, so the exchange's cache is
at least as new as the advertisement. Partial clones use the same filter
settings as on the volume, and their lazy fetches are ordinary
exchanges. An exchange that failed on a missing object runs again when
nothing was written to the client yet and the request (wants and haves)
was under 1 MiB, kept as it was read. `RepoExists` asks the truth through
a read view of its own: the advertise that follows arrived after its sync
began, so it checks the truth again. Sharing one check across a request
is a later step.

**Postgres down.** A read fails while Postgres cannot answer its version
check: the server cannot tell how far its cache is behind, so it never
serves the cache as if it were current. Serving the last synced cache
through an outage was the earlier plan (known limit 6); it is dropped for
now, because nothing bounds how stale that cache is, and a stale read can
feed a write's unlocked check (`RecoverLands`, `FollowBranchDelete`,
`SetDescription`). High availability at the flip keeps outages short.
Serving a stale cache, bounded and marked as such, can be revisited.

**Deleted and purged repos** read as not found: `OpenRead` refuses a repo
that is deleted, purged or never stored (`repolock.ErrRepoGone`, which the
reads turn into `gitserver.ErrRepoNotFound`), and drops the cache. The
volume folder a delete leaves is never read.

**Inventory.** Everything that reads a repo's folder, and where it reads
under the storage core:

| What | Where | Under the core |
|---|---|---|
| Object and ref reads (`Refs`, `ResolveRev`, `ListTrees`, `StatBlob`, `OpenBlob`, `Commits`, `Log`, `CountCommits`) | `local/reads.go` | Read view |
| History (`ResolveCommit`, `BranchLog`, `DescribeCommits`, `CommitStats`, `CountReachable`, `PathCommits`, `CommitsByPrefix`, `FirstParentNeighbors`, `LastChange`, `AuthorLog`) | `local/history.go`, `authorlog.go` | Read view |
| Diffs (`FileList`, `FileDiff`, `DiffBlob`, `CommitDiff`, `CommitTree`, `MergeBase`, `ReviewDiffBase`, `UncoveredDiff`, `UncoveredSegment`, `PreviewBranchDelta`) | `local/diffs.go`, `diffbase.go`, `uncovered.go`, `branchdelta.go` | Read view |
| Code search (`Search`, `Symbols`, `References`, `Paths`, `File`) | `local/search.go` | Read view. The engine's caches are keyed by commit or blob and never go stale; its pooled `cat-file` processes keep a cache's open packs readable after an eviction until they are reaped |
| `RepoFacts` | `local/facts.go` | Read view |
| Review reads (`Review`, `ListReviews`, `Signals`, `Approvals`, `Stack`, `ReviewIndex`, `Comment`, `OwnComment`, `LGTMs`, `TouchesConfig`, `ChangedFiles`, `ReviewForCommit`, `BranchManifest`, `Manifest`, `Snapshot`, `StackDescription`, `CIRequests`, `StaleCIRequests`, `ReadConfig`, `PendingProposal`) | `local/reviews.go`, `reviewwrites.go`, `manifestreads.go`, `uncovered.go`, `snapshot.go`, `commitreview.go`, `ci.go`, `settings.go` | Read view, the review data handle opened on it |
| Lock-free review data writes (`AppendOps`, `DropCIRequest`) | `local/reviewwrites.go`, `ci.go` | Read view, never retried. They write only review data in Postgres: under the core a repo whose review data is still in git is refused (`review_data_in_git`), since its refs would reach only the cache, with no lease, and the next full sync would delete them |
| Mirror pushes and remote heads (`MirrorPush`, `MirrorHeads`) | `local/github.go` | Read view |
| Clone and fetch (`RepoExists`, the upload-pack advertise and exchange) | `local/transport.go`, `uploadpack.go` | Read view |
| Writes' unlocked checks: `RecoverLands`'s journal check, `FollowBranchDelete`'s policy read, `SetDescription`'s branch check | `local/recoverlands.go`, `github.go`, `reviewwrites.go` | Read view |
| Stack operations, review writes under the lock, settings proposals, CI requests, pulls and prunes from GitHub, pull request materialize and eject, repair, the cutover steps, the catch-up job, `CommitFiles` | `gitserver/local` | Already under a write: they run in the write's `Dir()`, the cache |
| Pre- and post-receive, `ReconcileRepoPushState` (`PreparePush`), server pushes, the replay | `hooks/socket` | Already under a write (`repolock.Acquire` or `ForHook`). `admit`'s policy and branch-state reads run before the lock today; under a lease they run inside the push's write (the push side of the flip) |
| `gc`, the temp and scratch sweeps, the layout migration | `local/gcjob.go`, `scratchsweep.go`, `layoutmigration.go` | Volume, under `AcquireVolume`; replaced or removed at the flip |
| The shadow's read and copy, `Inventory` (volume against registry), the hook backfill at boot (walks the repo root, installs stubs, sweeps `refs/for/`), the health check's stat of the root, the disk guard | `local/shadow`, `local/inventory.go`, `hooks/backfill`, `httpapi` | Volume: work about the volume itself, gone at step 7 |
| `gsadmin --data-dir` (`DirBytes`, `storage rebuild --compare`) | `cmd/gsadmin` | Volume, an operator's offline view |
| App code, `ui/server`, `gs repo` routes, jobs (commit index, automerge, autorevert, size backfill) | `httpapi`, `ui/server`, `nodes` | Through `gitserver` operations only, so covered by the rows above |

**Tests** (all with the core installed): `repocache/readview_test.go`, `freshness_test.go` and
`fault_read_test.go` (reads across another server's writes with eviction
running flat out, and a read with Postgres away); `local/readcore_test.go`
(the truth not the volume, a second server, a read during a write, lost
packs, a deleted repo, the lock-free review data writes on Postgres and
their refusal on git, `SetDescription`'s errors); and
`contracttest/core_test.go`, which runs the whole contract suite,
Transport's pushes included, with the core installed by
`storagecore.Install` and review data in Postgres keyed by repo id alone,
as in production (`reviewdbtest.KeyByID`), plus a real git client's
clone in both protocol versions, a partial clone, a fetch of a write the
core committed with a lazy fetch of its new file, and a deleted repo. The
push tests (`storagecore/push_test.go`) clone what they pushed, a partial
clone included, and find a deleted repo neither pushable nor clonable.

**Left for the read side at the flip:**

- Review data in Postgres: done (2026-10-31, the git path removed).
- Size and quota: built 2026-11-08 (R2615). Under the core
  `MeasureRepo`, the size reports after writes and `Repair`'s remeasure
  are the sum of the repo's live `repo_packs.bytes`, less its lanes.
- `RecoverLandsAtStartup`: built 2026-11-08 (R2614). Under the core it
  checks the truth for a pending journal and takes the lease and the
  cache for one.
- The CLI `gitstack-server reviews repair` builds its own `local.Server`
  in another process; under the core it needs a storage core of its own,
  on a cache root no server uses (one manager per root). Not built.
- Every read costs one Postgres round trip when the cache is current.
  `RepoExists` now reads the repo's row without a sync (2026-11-08), so
  admitting a request and its advertise cost two indexed reads and fill
  no cache. The reads of one request share one check (built 2026-11-09,
  R2690): they count as arriving when the request began, for its first
  5 seconds, so the repo home makes one state read, not 12. Sharing the
  admission's read with the first sync is sized, not built
  ([the core against the budgets](2026-10-24-storage-performance.md#the-core-against-the-budgets-2026-11-09)).

## Leases

Per-repo write leases replace `repolock`'s in-process mutex map.
`repolock.Acquire` returns a `Write` handle whose lease-backed backend is
`repocache.Locker` (open question 5, as built).

- **Acquire:** `UPDATE repo_state SET lease_holder = $me, lease_epoch =
  lease_epoch + 1, lease_expires = clock_timestamp() + interval '30
  seconds' WHERE repo_id = $1 AND deleted_at IS NULL AND (lease_holder IS
  NULL OR lease_expires < clock_timestamp()) RETURNING lease_epoch`.
  `clock_timestamp()` is the time at that statement, not the
  transaction's start; renewals, releases and the fencing check use it
  too. Waiters retry with a jittered backoff from 5 ms up to 250 ms. A
  Postgres `NOTIFY` wake-up on release is not built.
- **Renew** every 10 seconds while held. A failed renewal marks the lease
  lost. The operation stops at its next git command; it is never killed
  in the middle of a commit step.
- **Fencing:** `Commit` checks holder and epoch inside its transaction, so
  a server that paused past its expiry cannot commit, even if it does not
  yet know it lost the lease.
- **Getting the token to the hook.** `gitcmd` builds each git process's
  environment from scratch (`run.go`), so nothing inherited reaches the
  hook. The lease token rides in the operation's `context`, and
  `gitcmd.Command` adds it to the environment of every git process it
  starts, with `core.hooksPath` pointed at the lease's hooks folder. That
  folder is the only one a leased command may run: it holds every stub
  the write paths need (`reference-transaction`, and `pre-receive` and
  `post-receive` for `receive-pack`), a command naming another folder
  fails, and only the cache's own sync and integrity check turn hooks
  off (lint enforces it). The hook refuses a transaction without a token
  (rule 6). git hands the folder and the token to its child processes,
  so every stub also sends its absolute git common dir, and the server
  refuses a stub running in any repo but the leased cache.
- **Nested operations.** Pre-receive, post-receive and the
  reference-transaction hook run inside an operation that already holds
  the lease. They use the token they were handed instead of acquiring
  again.

**Writers that hold no lock today** and must take the lease: the pin
repair on `info/refs` (`PreparePush`), `ReconcilePending` run from reads,
the unlocked compare-and-delete in `gitserver/github.go`, comment appends,
the GitHub mirror push, and demo seeding. Rule 6 makes any writer missed
here fail loudly in the sandbox instead of slipping through.

Postgres advisory locks were considered and rejected: they belong to a
connection, so a dropped connection frees the lock without the holder
knowing, and they give no epoch to fence with.

## Compaction

Each write adds a small pack, so a busy repo collects thousands. A job
merges them, without rewriting the whole repo each time. It is tiered:
the biggest live pack is the base; the other packs fall into size tiers,
each four times the one below from 256 KiB; four packs of one tier merge
into one. Only when the packs beside the base add up to half of it are
they folded into it, and never into a base younger than an hour. One run:

1. On any server, with no lock, read the repo's live packs and plan: the
   fold if it is due, else the lowest tier holding four packs older than
   an hour, else nothing.
2. Download them into a scratch repo, never a cache, each checked as sync
   checks every download. List every object in their index files
   (`git show-index`) and feed the whole list to `git pack-objects`, so
   the new pack holds exactly the union, unreachable objects included.
   That is copying, not garbage collection.
3. Run `git index-pack` on the new pack in an empty folder. That decodes
   every object, so it proves the bytes are good, not only that the index
   lists the right names. Check that its object list equals the union. If
   either check fails, stop.
4. Record the upload, then upload it under a fresh file name. Then take
   the write lease for the swap alone: in one transaction, fenced by the
   lease like `Commit`, insert its row, drop the upload record, and set
   `replaced_by` and `replaced_at` on the old ones. The transaction refuses unless every old pack is still live, and
   refuses a file the orphan sweep claimed. A compaction that loses that
   recheck to another one stops; its upload is the sweep's.
5. Delete the old pack files 45 days later, once a full integrity check
   has passed since the swap, then their rows.

Compaction changes no refs and does not move the repo's version. Writers
wait only for the swap.

The new pack's `seq` is the highest `seq` among the packs it replaces.
Caches that still hold the old packs keep working; a cache current at
the swap stays current. A cache that lacks any old pack has a version
below that pack's `seq`, so the new pack is among the packs added after
its version and it downloads that instead; a sync never downloads a
replaced pack. That holds whether or not the old rows still exist, so
dropping them later is safe. A crash before the swap leaves the truth as
it was, plus files no row lists, for the orphan sweep.

**What it costs in the bucket.** Take a repo of size B pushed hourly, each
push adding p bytes. Each merge takes four packs into one about four
times bigger, so before the fold a pushed byte is rewritten about
log4(B / 2p) times; the replaced copies stay 45 days. So the bucket
holds about B, plus 45 days of pushes (1080p) times that count, plus at
most one replaced base of about 1.5B for 45 days after each fold, which
comes once per B/2 bytes pushed. For B = 100 MB and p = 10 KB: about
100 MB, plus 1080 x 10 KB x 6, about 65 MB, and a fold only every five
thousand hours or so. The first version rewrote the whole repo every
hour and kept each copy a week: about 168B, 17 GB.

**Tombstones** are cleaned up by one daily job. Ref tombstones older than
a week (by `repo_refs.changed`, which `Commit` stamps under the row lock)
are dropped and `tombstone_horizon` rises to the newest one dropped; a
cache older than the horizon cold-fills instead of syncing. A replaced
pack's files are deleted 45 days after its swap (the minimum age of
[Deletion safety](#deletion-safety)), oldest swap first, then its row. The job checks the binding first, waits for a full integrity
check that passed on a snapshot already showing the swap (so the pack
that took its objects has been read back from the bucket and checked;
it compares the repo's swap counter, recorded on the replaced row and by
the check, never timestamps, so a clock that steps back changes nothing),
and checks that its chain of `replaced_by` ends at a live pack whose
files are in the bucket; otherwise the files stay and the job logs it.
A failed check withdraws that coverage until a full check passes again,
since the replaced packs may then be the only good copy, and raises the
repo's check generation: a check records its pass only if the generation
is the one it read with its snapshot, so a full check that started
before a 15-minute failure and passes after it never brings the coverage
back. The 45 days cover
any sync or integrity check whose snapshot predates the swap and is still
downloading the old files; one that finds them gone fails or retries from
a new snapshot, and never records a version it lacks objects for. A
Postgres point-in-time restore reaches back about four weeks, less than
the age, so a restored database names a pack whose files are gone only
as a replaced row, which nothing reads; the bucket's soft delete keeps
those files 30 days more anyway (see [Deletion safety](#deletion-safety)).

## Deletion safety

Three jobs delete from the bucket: the orphan sweep, the tombstone
cleanup and the purge. Each decides what to delete by asking Postgres,
so the danger is a Postgres that is wrong about the bucket: a dev
server's database pointed at the production bucket, two environments
sharing a bucket, a wrong URL, or a database restored to an earlier
time. All of these are rare, so the defense is a few cheap settings and
simple rules, not machinery. The two provider settings are requirements
for the flip (step 6); the rules in the code are built.

**Provider settings** (see the provider checklist below):

1. **Soft delete for 30 days.** The bucket keeps every deleted object
   for 30 days (Tigris soft delete, which allows 7 to 90 days). This is
   the main safety net: a wrong delete of any kind is undone by
   restoring the object, and the integrity checks notice a file a row
   names going missing within 15 minutes.
2. **A bucket and keys per environment.** Production, staging and each
   developer's setup get a bucket of their own, and no environment holds
   another's keys. The app servers' key can read and write but not
   delete; only the cleanup jobs' key can delete.

**Rules in the code:**

3. **Deletes come from rows, never from a bucket listing.** The sweep
   deletes exactly the two files each upload record names (see
   [Orphaned uploads](#the-commit-step)). The tombstone cleanup deletes
   exactly the files of the pack rows compaction replaced, once a full
   integrity check read the replacement back. The purge deletes the
   repo's rows first, in the transaction that inserts its `repo_purged`
   row, then every file under the repo's own prefix, `repos/<repo_id>/`.
   That is the one listing a delete follows, and only for a repo this
   database positively purged. It is a listing rather than the rows
   because the rows must go first (so a restore of the repo or a stale
   writer cannot race the files going), and it is safe because repo ids
   are never reused: everything under a purged id is that repo's, files
   a restored database never recorded included. `repo_purged.files_deleted_at`
   marks the purge finished, so one that dies between its rows and its
   files is finished by the next purge pass. A file no row names is never
   deleted. `TestDeletingJobsListOnlyAPurgedPrefix` (`repocache`) pins
   that no deleting job lists anything else.
4. **One minimum age: 45 days.** An unfinished upload, a replaced pack
   and a deleted repo must each be 45 days old, by Postgres's clock,
   before any job deletes it (`repocache.MinDeleteAge`;
   `GITSTACK_STORAGE_DELETE_AGE` shortens it for tests and the
   sandbox). That is Railway's Postgres point-in-time recovery window
   plus two weeks: Railway keeps the last four weekly full backups, "a
   restore window of roughly 4 weeks"
   ([Railway's docs](https://docs.railway.com/volumes/point-in-time-recovery)).
   A database restored inside that window has rows that are wrong about
   the bucket (an upload record whose commit came after the restore
   point reads as an orphan; a repo deleted and then restored reads as
   due for purge), and the age means none of those deletes comes due
   until 45 days after the event that recorded it. Even a restore to the
   far end of the window leaves about two weeks before the first one is
   due, time for the operator's pause, with the soft delete behind it.
   `TestMinDeleteAgeOutlastsTheRestoreWindow` pins the margin. Ref
   tombstones keep their own 7 days: they are rows, and dropping one
   deletes no file.
5. **A manual pause.** `gsadmin storage pause-deletes --reason "..."`
   sets `storage_guard.deletes_paused_at` (with who and why). Every
   deleting job checks it right before it deletes, and the purge's row
   transaction checks it too. While it stands they claim nothing and
   delete nothing, rows included, and log what they would have deleted;
   compaction still swaps, and the files it replaces wait for the
   tombstone cleanup. `gsadmin storage resume-deletes` prints what the
   jobs would delete and asks (or `--yes`). Both are admin-only routes
   with an audit record (`POST /api/v1/admin/storage/pause-deletes`,
   `resume-deletes`, `GET .../pending-deletes`), and `gsadmin storage
   status` puts a standing pause on its first line. An operator pauses
   before pointing servers at a restored database.
6. **Linking by hand, to one database.** A marker file at the bucket's
   root (`gitstack-binding`) holds a link id and the identity of the
   database it was made for: the Postgres cluster's system identifier
   (`pg_control_system()`) and the database's name. `storage_binding`
   holds the same (storage migration 00013). Every deleting job checks
   that the marker, the row and the database it is connected to all
   agree before it deletes. The identity is what tells a copy apart: a
   copy carries the binding row, but `CREATE DATABASE ... TEMPLATE`
   gives it another name, and a dump restored into another cluster
   another system identifier. (A physical restore keeps the system
   identifier and, on Railway, the name; rule 9 covers that.) Only an
   operator writes the link, once per environment, with `gsadmin
   storage bind` (`POST /api/v1/admin/storage/bind`, admin-only,
   audited). It writes whichever half is missing, the marker
   write-once, and refuses when both exist and disagree. It also
   refuses (409 `marker_exists`) a marker that is not this database's
   own: one this database has no row for, one a copy of it or a
   restore left, or one from before identities were recorded. Only
   `gsadmin storage bind --adopt`, with the operator typing the link id
   back (or `--yes-adopt <id>`), takes such a marker over, records this
   database's identity in both halves, and is audited as
   `storage.bind.adopt`. A bucket with no marker whose first `repos/`
   key (one `max-keys=1` probe, never a listing) no row of this
   database names needs `--force` (409 `bucket_not_empty`); a server's
   own copies made before the bind do not count. The server never
   writes the marker: at start it reads it by its exact name. A marker
   naming another database, or a copy's, stops the storage core from
   starting, so it neither deletes from that bucket nor uploads into
   it. No marker yet, or a link from before identities, starts the
   core unlinked: copies run, every delete is refused, the status says
   `not linked: run gsadmin storage bind`, and `/admin/storage` shows a
   Not linked banner. The sandbox and `mage storage e2e` bind fresh
   buckets through the same command, so dev needs no setup and never
   adopts. The storage database's user needs EXECUTE on
   `pg_control_system()` (superusers and `pg_monitor` have it; Railway's
   `postgres` user does).
7. **Listing is an audit only.** `repocache.Audit` lists the whole
   bucket, reads the rows, lists the suspects again (so a file deleted
   in between is not miscounted) and reports the files no row names. It
   runs at most daily (the `storage-audit` job, which looks at start and
   hourly and runs once a day has passed since its last run, kept in
   Postgres in `storage_schedule`, storage migration 00015, so restarts
   do not stop it; it logs what
   it found) and when an operator runs `gsadmin storage doctor`. It never
   deletes and never blocks anything. `explain -v` and the integrity
   checks report the same per repo, from the repo's own prefix.
8. **Caps.** A sweep that would delete more than 10,000 files, or from
   more than half of the database's repos (above a floor of three),
   deletes nothing, fails and logs an error for an alert. These are
   loose backstops; both are settings.
9. **Deletes on only where the deployment says so.** The three deleting
   jobs delete nothing unless `GITSTACK_STORAGE_DELETES=on`, which only
   production sets; elsewhere they run dry and log what they would
   delete, and the status, the doctor and `/admin/storage` say
   "deletes off (this deployment)". So a copy of the production
   database that passes the link check (a physical restore into a new
   service, say) still deletes nothing from the real bucket. A
   database copy must never run with the real bucket and deletes on.
   The sandbox and `mage storage e2e` turn deletes on for their own
   buckets.
10. **A purge looks before it leaps.** Before it purges a repo that is
    due, the purge lists that repo's own prefix once (cheap, and scoped
    to a repo this database knows). A file newer than the delete it
    remembers (beyond a 10-minute allowance for the clocks) means the
    repo was used after that delete, most likely restored in a history
    this database lost. The purge then refuses, logs at error level,
    and records a `used-after-delete` anomaly, which the doctor and
    `explain` show, until an operator restores the repo or resolves the
    anomaly.
11. **The age has a floor.** `GITSTACK_STORAGE_DELETE_AGE` below the
    45-day minimum is refused unless `GITSTACK_DEV_AUTH` is on (tests and
    the sandbox), and the server logs the age in effect, and whether
    deletes are on, at start.

**The restore counter was removed.** An earlier version detected a
restore on its own: a storage sequence in `storage_guard`, raised by
every change a deleting job's decision depends on, queued in an outbox
table and written into the bucket as `gitstack-seq/<n>` objects by a
background publisher; a database whose number fell below the bucket's
had been restored, and the detector paused deletes. That was a column,
a table, a publisher, a detector and their failure modes (a bucket
outage stretched the window it could see), all for a rare event that
the age rule, the soft delete and a manual pause already cover. It is
gone (storage migration 00012). Its `gitstack-seq/` objects only ever
existed in sandboxes; the audit reports them as known leftovers.

**Tested** by `TestADatabaseThatDoesNotKnowTheBucketDeletesNothing`
(`repocache/emptydb_test.go`), which points a fresh database at a full
bucket, then binds it by mistake, then gives it rows for the same repos,
and checks that every file survives each stage; and by
`TestARestoredDatabaseDeletesNothing` (`repocache/guard_test.go`), which
copies the database at one moment (`CREATE DATABASE ... TEMPLATE`), lets
the real one move on (an upload that had started commits, a deleted repo
is restored), starts a server on the copy, and checks that at the
default ages nothing is due, and that with the operator's pause and
microsecond ages every job deletes nothing and lists what it would have.

**Wiring checklist for step 6.** The server builds the storage core
only through `repocache.New`, which checks the link and fails on a
marker that names another database; a failure there stops the storage
core from starting, and the server does not serve repos from it. An
operator runs `gsadmin storage bind` once per environment before the
deleting jobs can run, and only production sets
`GITSTACK_STORAGE_DELETES=on`.

**Provider checklist for step 6.** The research is in
[2026-10-18-bucket-providers.md](2026-10-18-bucket-providers.md), which
recommends Tigris, one Single-region bucket per environment. The
provider must offer: soft delete or versioning with a 30-day retention
(Tigris soft delete); keys scoped so the app's cannot delete (as
built, production's one key may `DeleteObject` but not
`DeleteObjectVersion`, so a delete waits out the soft delete; tested
2026-11-14); conditional
writes with `If-None-Match: *`; and verification of the signed payload
hash (see open question 1). Still to verify there: whether a key without
`s3:DeleteObjectVersion` is blocked from Tigris's soft-delete purge
(`X-Tigris-Soft-Delete: true` bypasses the retention), and the contract
suite against the real bucket.

## Recovering after a Postgres restore

A Postgres restore, point-in-time or from a backup, takes the database
back to a moment T while the bucket keeps everything written after T.
Nothing detects it on its own; whoever restores pauses deletes first.

### In shadow mode (today)

The volume is the truth for git data, so no repo or ref is lost; the copy
is just behind. Review data is the exception once a repo's is cut over to
Postgres ([review data in Postgres](2026-10-20-review-data-in-postgres.md#restore-and-rollback)):
Postgres holds its only copy, so the comments, approvals and other review
writes made after T are lost, and the review and push counters go back to
T while the volume keeps pins and manifests for reviews created after it.
Before serving, the restore runs `gitstack-server reviews raise-counters`
in maintenance mode, so no review number is handed out twice
([backup-and-recovery.md](../operations/backup-and-recovery.md#review-data-in-postgres)).

1. **Pause deletes by hand** before starting servers on the restored
   database: `gsadmin storage pause-deletes --reason "restored
   Postgres"`. Even unpaused, the 45-day age means nothing the restored
   rows got wrong is due soon after T; the pause removes the question.
   A restored database in a new cluster, or under a new name, does not
   match the link's identity, so the storage core will not start on it
   until the operator, once satisfied it is the database to keep, runs
   `gsadmin storage bind --adopt`.
2. **The reconcile pass recopies every repo from the volume.** It
   compares each repo's volume refs with the restored rows; every repo
   written after T differs, gets a copy, and is counted as an
   unreported change (expected after a restore, not a missed write
   path). A copy decides what to upload against the rows, so it uploads
   again whatever the restored rows do not cover; the bucket may then
   hold the same objects twice, which costs space, never correctness.
   `gsadmin storage copy` and `check --full` do the same on demand.
3. **Files uploaded after T are unrecorded.** The restored database has
   no `repo_packs` row and no `repo_pack_uploads` record for them, so no
   job ever deletes them; the audit and the integrity checks count them.
   They are only space. An `adopt` step (not built) could verify them
   and register them as live packs, which only saves space and upload
   time.
4. **A person resumes deletes**, after reading what the jobs would
   delete (`gsadmin storage resume-deletes` prints it). The dangerous
   entries are files the restored database thinks are garbage but a
   repo needs: an upload record from before T whose commit came after T
   (the sweep would delete a committed pack) and a repo deleted before T
   and restored after it (the purge would delete a live repo). In shadow
   mode a wrongly deleted file is recopied from the volume by the next
   copy that misses it, and the soft delete keeps it for 30 days anyway.

### After the flip (step 6)

Postgres is the truth, so every ref change after T is gone from
Postgres, though the packs those refs point at are in the bucket, and
the soft delete keeps anything deleted. The same steps apply: pause
deletes by hand, check with `gsadmin storage doctor` and `check --full`,
read what the jobs would delete, then resume. The age rule keeps the
restored rows' mistakes from coming due while that happens.

Getting the lost ref changes back is a separate question, and the tools
for it are optional, not required for the flip. A Postgres restore is
rare and Postgres's own point-in-time recovery reaches the moment before
the trouble, so the default answer is the sources there are already,
in the order to trust them:

- **Server caches ahead of Postgres.** A cache whose recorded version is
  above the restored `repo_state.version` holds refs written after T;
  read them before any sync rolls the cache back to the restored truth.
- **The GitHub mirror.** It holds every mirrored branch as of its last
  push. It covers branches and landed history, not GitStack's own refs
  (reviews, manifests, comments).
- **Users re-pushing.** A clone or a `gs` checkout with the lost commits
  can push them again; `gs push` with the branch manifest restores the
  stack.

**Optional, if restores turn out to matter more:** a bucket-side ref
journal, or periodic ref manifests. The journal is one small write-once
object per committed `Commit`, after the Postgres commit
(`journal/<repo id>/<version, 20 digits>-<ulid>.json` with the version,
lease epoch, ref updates, packs and default branch), pruned once a full
check has covered its versions. A manifest is coarser: every repo's refs
written to the bucket now and then. Either feeds a `gsadmin storage
recover --since <T>` that adopts the packs the entries name and replays
the ref changes through `refstore.Commit`, each as a compare-and-swap,
reporting conflicts and gaps instead of forcing anything. None of it is
built, and the flip does not wait for it.

## Garbage collection

Not in v1. Unreachable objects (rejected pushes, abandoned stacks) stay
until their repo is purged. Storage is cheap, and deleting objects is
where the dangerous race lives: a push sees an old object exists,
cleanup deletes it, the push's ref then points at nothing. If it is ever
built, it gets its own design with git's two-week grace period.

## Integrity checks

- **On write:** the connectivity check in the commit step, plus the
  bucket's upload checksum.
- **On download:** every pack's checksum is checked before a cache uses
  it.
- **A file lost from the bucket:** only these checks notice a pack file
  that disappears after its row committed. Nothing re-uploads it: the
  shadow copy and the commit step both decide what to upload from the
  rows, which still name the file. The failed check withdraws the swap
  coverage (see Tombstones) and repeats every 15 minutes until an
  operator restores the file.
- **Continuous:** the shadow mode checks keep running after the flip.
  Every 15 minutes, each repo written since the last run is rebuilt from
  the bucket and Postgres alone (never from a cache) and checked with
  `git fsck --connectivity-only`; daily, every repo gets a full
  `git fsck`, with the same fsck downgrades a push or fetch gets. The
  15-minute check keeps the packs it downloaded (as built, 2026-11-22:
  every pass downloaded each written repo's every pack again, most of
  the server's bucket reads), so a pass downloads only the packs written
  since. A kept pack is bucket bytes that passed the download checks,
  never a cache's, and is used only while the bucket's listing shows its
  files at their recorded sizes, so a lost or replaced file still fails
  the next pass; bytes damaged in place at the same size wait for the
  daily check, which downloads everything. A failed check empties the
  repo's kept packs. The
  daily check looks at start and hourly and runs once a day has passed
  since its last run, kept in `storage_schedule`, so deploys do not reset
  its day; a run that does not reach every repo (the listing fails, or
  the server stops it) gives its claim back, and a full check by hand
  counts as the run when it covered every repo the storage holds. An
  unresolved row in `repo_ref_anomalies` fails the check too. Any failure
  alerts. What passed is kept in `repo_checks`, so it outlives a server:
  the 15-minute check is due when a ref row changed after the last pass
  (a version bump that moves no ref, such as a pack recorded ahead of its
  refs, does not count), the swap counter rose (compaction moves no
  version), or the last check failed, so a
  repo that fails is checked again every 15 minutes until it passes. A
  pass is recorded only if no check failed since its snapshot (the check
  generation).
  `repocache.Checker` runs all three speeds; the after-copy check
  compares the ref rows with the copy's snapshot, and its hook-log half
  (the shadow's, with `GITSTACK_STORAGE_HOOKLOG=on`) compares the
  copy's ref changes with the hook change log (see
  [The hook change log](#the-hook-change-log) under As built).
- **Independent copies:** the GitHub mirror keeps running, and a nightly
  job copies new bucket files to a second bucket.

## Encapsulation

Moving off git's programs later should mean replacing one operation at a
time, with no change to stored data and no change to the app. Three
layers make that possible.

**1. The `gitserver` contract (exists).** About 100 operations, plain data
only, and lint already keeps app code away from git. The app keeps seeing
only this.

**2. Storage seams (new).** Only these packages know about the bucket and
Postgres:

| Package | Job | v1 implementation |
|---|---|---|
| `objstore` | Put, get, list and delete immutable files | S3-compatible client (five SigV4-signed HTTP calls, no SDK); a folder on disk for dev and tests |
| `refstore` | `Commit` (rule 3), refs by version, packs, leases | Postgres |
| `repocache` | Sync, cold fill, eviction | Local bare repos |

Git's programs never talk to the bucket or Postgres. They write to a
cache, and the hook adapter turns their ref transactions into
`refstore.Commit` calls. A future operation written in plain Go reads
objects through `objstore`, calls `refstore.Commit` itself, and never
touches a cache. Both kinds commit through the same function and read the
same truth, so git-backed and Go-backed operations can run side by side
while operations move over one at a time.

**3. Engine interfaces (new, inside `gitserver/local`).** The four uses of
git's programs that are hardest to replace get a named interface when the
code around them is touched. The v1 implementation of each is today's
code:

| Interface | Job | v1 | Without git |
|---|---|---|---|
| `Ingest` | Take a pushed pack and run push checks | `git receive-pack` on the cache | Go pack parser plus the same checks |
| `Serve` | Answer clone and fetch | `git upload-pack` on the cache | Send stored packs and bundles directly |
| `ObjectWriter` | Write blobs, trees and commits | `hash-object`, `mktree`, `commit-tree` | Plain Go; the format is simple |
| `Merger` | Rebase, squash onto a moved base, revert | Temporary worktree and `git rebase` | The hardest; likely last |

Reads (trees, blobs, logs, diffs, search) stay the existing go-git and git
calls on the cache. Their non-git future is reading packs from the bucket
directly (see [Large repos](#large-repos)).

Rules that keep the seams real:

1. A lint rule (depguard, like the `gitserver` boundary's) bans the
   Postgres driver outside `refstore`, and a test keeps the ref tables'
   SQL inside it and ref-row writes inside `refstore.Commit` (plus
   tombstone cleanup and purge, which only drop rows). The S3 client is
   `objstore`'s own code, with no SDK, so there is no package to ban.
2. The truth format is git's: packs in the bucket, ref rows in Postgres.
   Replacing git's programs changes no stored data. Leaving git's object
   format would be a data migration and is out of scope.

## What else moves off the volume

| Today | Becomes |
|---|---|
| SQLite (`/data/gitstack.db`, 40 migrations, sqlc on the sqlite engine) | Postgres. The largest piece of prep: every query and migration is checked against Postgres. Built in step 5 (stack 3, [app tables to Postgres](2026-10-30-app-tables-to-postgres.md#stack-3-as-built)), switched at its stack 4 |
| Feedback assets (`/data/feedback-assets/`) | Postgres (`feedback_screenshots`), not the bucket ([open question 3](2026-10-30-app-tables-to-postgres.md#open-questions)) |
| `instancelock` flock (one server per volume) | Removed; leases cover repos, a leased job runner covers cluster jobs |
| `repolock` in-process mutexes | Repo leases |
| In-memory manifest gate | Removed (the push holds the lease end to end) |
| Per-repo hook stubs with an absolute binary path | One server-wide hooks folder set with `core.hooksPath` |
| `gitcmd` sets `core.hooksPath=/dev/null` for everything but receive-pack | Write calls point at the server's own hooks folder so `reference-transaction` runs. Still never a repo's own hooks. The shadow's record mode already does this for every unleased command, with a hook that only records. |
| Detached `gc --auto` | Off everywhere from step 2 (rule 7): a scheduled `gc` job while the volume is the truth, compaction after the flip |
| Quota from a disk walk (`diskusage`) | Sum of `repo_packs.bytes` for live packs |
| Low-disk guard (statfs) | Cache eviction budget |
| `jobs` cluster-scope jobs in-process | Leased runner (planned) |
| `ttlstore` in memory | Postgres-backed store (planned) |
| App caches invalidated by local events | Keyed by repo version, or invalidated over Redis |

## Large repos

A cold fill downloads the whole repo, which is fine for today's repos and
too slow for a multi-gigabyte one. The later answers, in order:

1. Fill caches in the background for recently active repos when a server
   starts.
2. Answer agent and UI reads straight from the bucket: keep each pack's
   index in memory and read single objects with byte-range requests. This
   is `engine/read` without git.
3. Point clones at a periodic snapshot in the bucket with git's
   bundle-uri feature. Clients need `transfer.bundleURI=true`, which
   `gs clone` can set.

None of these are v1.

## Agent access

Built first, on today's backend. It sits above the `gitserver` contract,
so the storage move later changes nothing an agent sees.

Agents authenticate with the same bearer token `gs login` stores (the
`devices` table). Scoped tokens for unattended agents can come later.

**Already in the API** (`internal/server/httpapi/routes.go`), usable as
is:

| Route | Gives |
|---|---|
| `GET /tree/{rev}/*` | A folder listing |
| `GET /blob/{rev}/*` (`?raw=1`) | A file |
| `GET /commit/{sha}/diff` | One commit's diff |
| `GET /reviews/{id}/diff` | A review's diff, per patchset |
| `GET /branches/{branch}/manifest` | A stack and its reviews |
| `POST /reviews`, `/submit`, `/land`, `/abandon` | Review lifecycle |

**New:**

| Route | Backed by |
|---|---|
| `GET /search?q=&rev=` | The in-process code search engine (`internal/codesearch`), which the web UI already uses |
| `GET /log?rev=&path=` | `BranchLog` and `PathCommits` on the contract |
| `GET /compare/{base}...{head}` | The diff operations on the contract |
| `POST /commits` | A new contract operation, `CommitFiles` |

`CommitFiles(repo, branch, base commit, file edits, message)` builds a
commit with no checkout: a temporary index, `read-tree`, `update-index`,
`write-tree`, `commit-tree`, the way settings proposals already work
(`local/settings.go`). The open question is the stack manifest: a
commit on a branch with reviews must keep the manifest's tips right. v1
handles this the way a push does. The server builds the commit and a new
manifest, then runs the same acceptance code a `gs push` runs
(`ValidateReviewPush`, then `CommitReviewPush`). So an API commit and a
pushed commit end up in exactly the same state. v1 supports a new branch
and the top review of a stack; mid-stack edits stay with `gs`.

**The agent's interface is `gs` plus its skill.** Agents with a shell
already drive GitStack through `gs` and the skill that ships inside it
(`internal/gs/skill`). The new routes get `gs` commands that work outside
a clone, taking the repo as an argument (names to confirm):

```
gs repo cat    acme/web main:src/auth.go
gs repo ls     acme/web main:src
gs repo search acme/web "func Login"
gs repo log    acme/web main -- src/auth.go
gs repo diff   acme/web main...fix-login
gs repo get    acme/web main src/auth.go src/auth_test.go --into ./work
gs repo commit acme/web --from ./work --branch fix-login -m "..." [--review -t "..."]
```

`get` and `commit` are the editing loop. `get` downloads only the named
files into a folder and records the commit they came from. The agent
edits them with its ordinary file tools. `commit --from` sends only the
changed files (and `--delete <path>` for removals), and the server builds
the commit on the recorded commit, not on whatever the branch holds now.
So an agent never overwrites work it did not see. If the base moved, the
review lands like any other: squash lands replay onto the new base and a
real conflict is refused. A second `commit` to the same branch adds a
patchset to its top review. Tests run in CI (`gs review ci`), not on the
agent's machine.

The skill gains a section on working without a clone. Landing stays a
human action in v1. An MCP server waits until an agent with no shell
(claude.ai, a hosted agent without `gs`) needs one; it would wrap the
same routes.

**Later: `gs mount`,** a virtual checkout. Listing a folder calls the tree
route, opening a file calls the blob route, edits stay in a local layer,
and `gs commit` sends them through `POST /commits`. Linux (FUSE) first,
for agent sandboxes and CI. macOS needs NFS loopback or FSKit and comes
after.

## Clones

Agents and people get two ways in, for two kinds of work:

| | The API (`gs repo ...`) | A partial clone |
|---|---|---|
| For | Looking and small edits | Building and running |
| Setup | None | A clone: seconds to minutes, plus disk |
| Downloads | Only what is asked for | Every current file |
| Needs git and a folder | No | Yes |
| Builds and tests | In CI | Locally: `go build`, tests, editors, Claude Code's own tools |
| Many repos or many agents | Cheap | One clone each |

An agent can start with the API to find the right place and clone only
when the task needs a build.

**A partial clone** (`git clone --filter=blob:none`) downloads every
commit and folder listing in the history, but file contents only for the
files it checks out. An older version of a file is fetched from the
server the first time a command needs it (`git blame`, `git log -p`,
checking out an old commit). The files on disk are real, so every tool
works, on every platform git runs on, with no GitStack code on the
client.

**A sparse checkout** (`git sparse-checkout set <folders>`) limits which
folders appear on disk. It is independent of partial clone and combines
with it: partial clone skips old versions, sparse checkout skips
folders. Together (`git clone --filter=blob:none --sparse`, then
`sparse-checkout set`), only the current contents of the chosen folders
are downloaded. Adding a folder later fetches it then. Sparse alone, with
a normal clone, still downloads everything and only writes less to disk.
A Go build needs every package it imports from the repo inside the
sparse set, so sparse mainly helps large repos made of independent
parts.

**What GitStack does:**

- The server sets `uploadpack.allowFilter`, which GitStack does not set
  today. The step 1 spike checks which other `uploadpack` settings the
  on-demand fetches need.
- `gs clone` makes a partial clone by default (`--full` opts out), and
  takes `--sparse <folders>`. Plain `git clone` gets the same thing with
  the flags.
- `gs` itself is tested in a partial clone and a sparse checkout: sync,
  restack, submit and revert read old file versions, which then arrive
  on demand.
- On the new storage, on-demand fetches are ordinary fetches: any server
  answers them from its cache.

`gs mount` (a virtual checkout) stays a later step. For a repo whose build
reads most of its files, it would save little over a partial clone.

## Landing model

Decided 2026-10-17.

**History on every base branch is linear.** Every land puts commits on
top of the current base, never a merge commit.

- Two land kinds stay: **squash** (the default: one commit per review)
  and **rebase** (the review's commits as they are). The **merge** kind
  goes. A review whose stored default is merge lands as squash.
- Both kinds replay onto the current base at land time, so a base that
  moved needs no preparation. Today only squash does this; rebase lands
  are refused `behind_base`. Only a real textual conflict refuses now.
- This is Piper's model: a review is a change against a base, and
  landing applies it on top of head.

**Land first, test after, revert on red.** By default a land does not
wait for CI on its exact result. CI runs on the base branch after the
land, and a land that turns it red is reverted automatically:

1. A required check fails on a base-branch commit that a land created.
2. The check runs once more, to rule out a flake.
3. If it fails again and the commit before it passed, the server reverts
   that land: a forward revert through the existing `Revert` operation,
   landed straight away by the server, which is allowed to skip
   approvals for its own reverts. The original reviews are marked
   reverted and their author is notified with the failing check.
4. If the commit before it has no result (CI skipped or merged runs),
   the server runs CI on earlier land commits until it finds the first
   red one, then reverts that land and everything landed after it that
   depends on it. Until then it only notifies.

How the server finds the red land, re-runs the check and lands its own
revert: [2026-10-17-auto-revert-on-red.md](2026-10-17-auto-revert-on-red.md).

Required checks on the review before land keep working as today; this
changes only what happens when two changes pass alone and break
together.

**Configurable per repo** in `.gitstack/policy.toml`:

```toml
[landing]
on_red = "revert"   # default; "notify" only reports
```

A third mode, `"test_first"`, is a merge queue: land only after CI passes
on the exact result. Main never goes red, but lands wait in line. It is
designed when someone needs it, not in v1.

**Independent of storage.** The land model is about which commits a land
makes and when it is undone, not where refs are kept. It can be built
before, during or after the storage steps.

## The database

**What it has to do.** The load is tiny (a few writes a second), so the
requirements are about correctness, not speed:

1. Transactions with row locks (`SELECT ... FOR UPDATE`), so one repo's
   commits happen one at a time.
2. Conditional updates (`UPDATE ... WHERE target = $old`) for
   compare-and-swap.
3. A commit is durable when it returns. Nothing eventually consistent.
4. Reachable from several servers at once, so not a file on one machine.
5. Point-in-time restore.
6. Nice to have: `LISTEN`/`NOTIFY` (lease wake-ups, cache invalidation)
   and low latency to the servers (same region, private network).

**Options:**

| Option | Fit |
|---|---|
| **Railway Postgres** (recommended) | One step: `railway add --database postgres`. Private network to the app, one bill. The CLI has point-in-time restore (`railway postgres pitr`, with scheduled backups and restore to a new service), an HA conversion (`railway postgres ha`) and PgBouncer pooling. Check which of these the plan includes before relying on them. It runs on a Railway volume, but Railway runs the backups and restores, which is the part a single app volume lacks. |
| Neon | Serverless Postgres with built-in point-in-time restore and branching (a database per test run or sandbox is handy). Outside Railway, so public-network latency, and scale-to-zero adds cold starts. A good second choice. |
| Supabase, Crunchy Bridge, RDS | Work, but more setup and nothing this design needs that Railway lacks. |
| Turso / libSQL (SQLite over the network) | Would skip most of the SQLite port. Writes lock the whole database and remote interactive transactions are less proven. Not worth betting the commit point on. |
| SQLite plus Litestream (streams the file to the bucket) | Durable, but still one writer on one machine, which is the thing we are leaving. |

**Two databases for a while.** The new tables (`repo_state`, `repo_refs`,
`repo_packs`, `repo_push_pending`) live in Postgres from the first line
of code. The app's existing tables stay in SQLite until the port (step 5
below). Nothing joins across the two: the new tables key on `repos.id`, a
ULID the app already mints, with no foreign key until `repos` moves too.
That lets the storage core be built and tested before the port is done.

## Shadow mode

Before the bucket becomes the truth, it runs as a copy that is checked
continuously. Shadow work never blocks a request.

**Copying.** After any request that wrote to a repo, the repo is marked
dirty. The write already publishes a `BranchesMoved` or `ReviewsChanged`
event; the shadow listens to those. A background worker takes a dirty
repo after a two-second pause (so a burst of writes becomes one copy) and:

1. Reads the volume repo's refs under its lock.
2. Uploads the objects those refs reach that the shadow lacks, as one
   pack (as built: packs of at most 64 MiB, each kept once stored; see
   "A failed copy keeps what it stored" under As built). "Lacks" is
   decided against the ref rows in Postgres, never the
   volume, so an upload whose commit failed last time is retried this
   time. A pack file that goes missing from the bucket after its row
   committed is a different case: the rows still name it, so nothing
   re-uploads it. Only the integrity checks notice (the 15-minute and
   nightly rebuilds fail on the download), and the repair is restoring
   the file by hand, from the second bucket once there is one.
3. Writes the ref rows to match the snapshot in one transaction.

The volume stays the truth the whole time. A shadow failure is logged,
counted, and retried; the request that caused it has already returned.

**Recording.** The `reference-transaction` hook runs in record mode: it
writes each ref change it sees to a small log table and changes nothing
else. Built behind its own flag; see
[The hook change log](#the-hook-change-log). That is how we find writers that move a ref without going through
git's ref transactions, which the hook would never see after the flip.

**Git's housekeeping changes first.** Rule 7 applies from step 2 on, on
the volume too: the `gc` and `pack-refs` delete lines would otherwise
flood the log with deletes that never happened. Automatic `gc` stops, and
a scheduled job runs `git gc` per repo instead, under the repo lock with
hooks off, so volume repos stay packed during the weeks of shadowing.

**Checking**, at three speeds:

| When | Check | Cost |
|---|---|---|
| After every copy (seconds after the write) | Ref rows equal the snapshot; every ref change on the volume since the last copy appears in the hook log | A few queries |
| Every 15 minutes, for repos copied since the last run | Build a fresh copy from the bucket and Postgres alone, set its refs, `git fsck --connectivity-only` | Seconds per repo |
| Daily, every repo | The same with a full `git fsck` | Minutes in total today |

Comment appends write without the repo lock today, so a snapshot can
catch one mid-write and differ from the rows for a moment. A mismatch
counts only if it is still there after the next copy. Each one is a log
line and a counter in `server_health`, with a PostHog alert on any
non-zero count. The flip waits for two weeks with no mismatches.

### As built

**Status (2026-10-17).** Built and run locally, off by default
(`GITSTACK_STORAGE=shadow` turns it on; runbook in
[storage.md](../operations/storage.md)). Production does not
run it; the Railway wiring is the production half of step 4. What it
does, as built:

**Where a copy starts.** Every git-side write already ends by reporting
the repo's size (`gitserver/local/sizes.go`: `reportSize`, `touchSize`,
`settleSize`, `forgetSize`); that is how quota hears of pushes, every
kind of land, restacks, reverts, API commits, review and manifest writes,
creates, imports, deletes, GitHub pulls and repairs. That report is the
shadow's one hook point: `shadow.Changed` runs from each of the four,
with or without a publisher wired, so every `local.Server` over the root
reports. The two writers that report no size (land recovery and the demo
seed) call it themselves. A write path that reports nothing is caught by
the scheduled reconcile pass below, which counts it.

| Write | How it reaches the shadow |
|---|---|
| Push (`receive-pack`, with its hooks' pins, records and manifest writes) | `Transport.ReceivePack` reports after receive-pack exits, refused pushes included |
| Land (squash, rebase replay, and auto-revert's lands, which call `Land`) | `Stacks.Land` settles its size, on success and failure |
| Revert (the server's, and auto-revert's) | `Stacks.Revert` touches its size |
| Clone-free commit (`POST /commits`) | `Stacks.CommitFiles` touches its size |
| Review and manifest writes: create, carve, split, fold, reorder, abandon, rebase, comments and LGTMs (lock-free op appends), edits, descriptions, CI markers, settings proposals, diff-base pins | each operation touches its size |
| Create, import | `CreateRepo` and `ImportRepo` report |
| Delete | `DeleteRepo` reports the removal (`forgetSize`); the copy marks the repo deleted, and the purge removes it later |
| GitHub mirror pulls, prunes, branch-delete follows, PR fetches and materializes | `Pull`, `PruneMerged`, `FollowBranchDelete`, the PR paths report or touch |
| Repairs (prune, remeasure, dangling-pin repair before a push) | `Repair` reports; `PreparePush` touches when it repaired |
| Land recovery, the demo seed | `RecoverLands` and `SeedRepo` call `shadow.Changed` |

**The queue.** A mark writes a marker file,
`<data dir>/storage-shadow/queue/<repo id>`, before the operation that
changed the repo returns, and wakes a worker; it never waits for Postgres
or the bucket. A copy waits two seconds for more writes (ten at most), so
a burst becomes one copy. A copy that succeeds removes the marker unless
the repo was marked again while it ran; one that fails keeps it and
retries with a backoff up to a minute. After five failed copies of a
repo in a row its retries come hourly until one succeeds, so a repo
that fails every time (as every repo did on the first production run)
stops costing an upload attempt a minute. A write to the repo does not
shorten that wait; an operator's `gsadmin storage copy` runs at once;
copies held back (low disk) or not started (storage not reached) do not
count; and when the server_health reading finds the storage back after
a down reading, every failing copy starts its count of failures over
and retries, its start spread at random over 30 seconds, with the
workers (two) bounding how many run at once (at most once in 15
minutes, so storage that comes and goes does not undo the hourly wait).
Before 2026-10-31 the wake kept the count, so a copy that failed once
more after the outage went straight back to the hour: that is how
alethi-dev/gitstack stayed stuck until 21:06 after the bucket outage
below. The `copies_stuck`
alarm still counts from the first mark. The markers sit on the volume
beside the repos, so they are exactly as durable as the writes they stand
for: a server killed mid-copy finds its markers at start and copies again.
They are written without an fsync; a power cut that loses one is caught by
the reconcile pass.

**A copy** (`repocache.Manager.Copy`) reads the volume repo's refs and
HEAD under its repo lock (a gc packing refs at the same moment could
otherwise hide one, and the copy would delete its row), then, under the
repo's write lease: uploads the objects those refs reach that the rows'
targets do not, as packs of at most 64 MiB, each recorded before its
first byte and registered as soon as it is stored (below), and commits
every ref that differs, deletes included, in one `refstore.Commit`, then
sets the default branch. It is its own way into `refstore` and
`objstore`, never the `reference-transaction` hook: no live git command
runs a hook, so live behavior is unchanged. Copies read current state, so
they are idempotent and converge whatever order they run in.

**Deletes.** A repo's delete reports itself (`forgetSize` calls
`shadow.Deleted`), and that positive evidence, kept in its marker across a
restart, marks the repo deleted in the storage at once. A repo found gone
from the volume with no delete reporting it (a half-mounted volume, an
operator) is marked deleted only once it has also been missing from the
app's repo list on two passes at least five minutes apart, and never
while that list cannot be read: a registry error must not read as "every
repo deleted". One still registered is reported, never marked.

**Load and disk.** Only the queue's markers and the lease identity live
on the volume. The copies' packs, compaction's builds and the checks'
rebuilds go in a scratch folder on the container's own disk
(`GITSTACK_STORAGE_SCRATCH`, default `<temp dir>/gitstack-storage`). At
start the shadow compares the scratch folder's device id with the data
dir's: the same device, when the data dir is not on the root disk, is the
data volume, and the shadow logs an error and does not start, so the
server runs without it (a laptop or the sandbox, with everything on the
root disk, passes). Copies, checks and maintenance wait, logged and
retried, while the volume has less than twice its low-water mark
(`GITSTACK_MIN_FREE_BYTES`) free, or the scratch disk lacks room for the
repo at hand. All the shadow's git runs as background work: `-c pack.threads=1 -c pack.windowMemory=64m`, under `nice` where
the system has it (the ref read under the repo lock excepted, since a
write may be waiting for that lock). First copies run one at a time with
a pause between them, and the check passes never overlap, each walking
its repos one at a time.

**Git across the two disks.** No git command the storage runs may write
a temporary file on one disk and rename it onto the other: the rename
fails with EXDEV. The first production run (2026-10-19, build c99c992)
hit this on every copy. A copy ran `git pack-objects <scratch>/pack` on
the volume repo, and git writes the pack and its index under temporary
names in the repo's own `objects/pack`, then renames them to the name it
was given. Each failed attempt also left that full-size temporary pack
and index on the volume. A copy now runs pack-objects with an empty
object folder in the scratch as its own and the volume repo's objects as
an alternate (`GIT_OBJECT_DIRECTORY`, `GIT_ALTERNATE_OBJECT_DIRECTORIES`),
so it writes nothing on the volume. The pack is the same, built from the
same reused deltas, at no extra cost; writing it with `--stdout` and
running `index-pack` would hash and resolve every object a second time.
The copy's other git (`for-each-ref`, `symbolic-ref`, `cat-file`,
`rev-list`) only reads. Compaction, the checks' rebuilds and `gsadmin
storage rebuild` run all their git inside one scratch folder, and the
commit step after the flip packs inside the cache repo, so none of them
crosses disks. The scheduled git gc job (`gitserver/local`) removes
git's temporary pack files (`tmp_pack_*`, `tmp_idx_*`, `tmp_rev_*` and
the like) over an hour old from every repo's `objects/pack`, once as
the server starts and then on each hourly pass, under the repo lock,
which clears what the failed copies left: git gc's own
prune removes them only after two weeks, and the job runs gc only on a
repo past a threshold. Tests: `TestCopyWithTheScratchOnAnotherDisk`
(repocache) and `TestTheScratchOnAnotherDisk` (the shadow) put the
scratch on `/dev/shm`, a disk of its own on Linux, and fail under CI
rather than skip when there is none; `mage storage e2e` uses it too where
it exists.

**A 412 for the put's own bytes.** On 2026-10-31 the production bucket
(Tigris) timed out and failed requests for about 25 minutes. Afterwards
alethi-dev/gitstack's copy kept failing with `objstore: key already
stored` on a pack name minted seconds earlier, while other repos copied
again. Under a name no other upload uses, a 412 means the bucket already
held that put's own bytes: stored by an attempt whose answer was lost,
or by the same request sent on again inside the bucket's front end. The
client turned such a 412 into `ErrExists` in two ways: on a first
attempt without looking at the bucket at all, and on a resend whenever
the HEAD's checksum header was not an exact match. Both give the message
production logged, so the log cannot say which one it was. `S3.Put` now asks the
bucket on every 412: the same bytes are success, other bytes are
`ErrExists`, and a check that cannot be made yet is retried. The Store
contract says the same for every backend. Each failed copy left its
`.pack` (recorded by `BeginUpload`) for the orphan sweep. Tests:
`TestS3PutStoredButAnsweredWithAFailure` (a proxy in front of MinIO),
`TestS3Put412BeforeTheFileShows`, the contract's `PutIsWriteOnce`.

**A failed copy keeps what it stored.** During the outage each retry of
a failing copy packed everything since the repo's last good copy, so the
biggest repo's upload grew with every write that came in meanwhile, and
each failed attempt left its whole pack for the orphan sweep. Now a copy
runs `git pack-objects --max-pack-size=64m`, so a big upload goes up as
several packs, and registers each one with `refstore.AddPacks` as soon as
both its files are stored, before the refs commit: one transaction under
the write lease, fenced like `Commit`, that refuses a file the sweep has
claimed, inserts the pack row, deletes its upload record, and bumps the
repo's version (the pack's seq, so a cache behind fetches it). No ref
moves. The 15-minute check is due when a ref row changed after its last
pass (or compaction swapped packs), not on any version bump, so a failed
attempt's recorded packs do not make the repo's rebuild due on every
pass while it stays stuck; the refs that reach them do when they commit.
`AddPacks` is for the copy only: the commit step under git's hook keeps
a cache that marks itself dirty when its write commits at any version
but its own plus one. The next attempt lists the packs added since the repo's refs last
changed (`PacksAheadOfRefs`: seq above the newest ref row's version),
reads their indexes from the bucket, and leaves every object they hold
out of its upload, so a retry uploads only what is still missing. It is
safe with the deleting jobs because a registered pack is an ordinary
live pack: the sweep deletes only files no row names (and `AddPacks`, like
`Commit`, refuses a claimed one), compaction copies every object of the
packs it merges whether a ref reaches them or not, and the tombstone
cleanup and the purge are unchanged. Rule 2 holds: the refs commit only
after every object they reach is in a pack with a row, and leaving out
an object is safe whenever any live pack holds it, so a pack wrongly
counted as ahead only costs a look at its index. `MinDeleteAge` and the
orphan rules are untouched; only the part of an attempt that failed
before its registration is left for the sweep. Rejected: keeping the
last attempt's pack file in the scratch to reuse (lost on a restart, and
no help when the bucket failed the put), and recording each pack's tip
commits instead of reading indexes (needs a schema change and a split of
the upload by commits). Tests: `TestCopyResumesWhatAFailedAttemptStored`,
`TestCopyKeepsItsPackWhenTheRefCommitFails`, `TestAddPacks`.

**A check that cannot read the storage is no mismatch.** During the
same outage the 15-minute checks could not download packs and recorded
a failed check for many repos, so `mismatch` fired beside `down`.
Only a check that found something wrong with the repo now fails it
(`ErrIntegrity`: a pack file the bucket does not have, damaged bytes, a
ref whose object no pack holds, an fsck error, an open anomaly). A check
that could not run (`ErrNotChecked`: Postgres or the bucket could not be
read, a cut transfer, the scratch work failed) records nothing: no check failure, no generation bump, so the
repo stays due. The pass goes on past such a repo, so one that can never
be checked (a key the bucket refuses, a scratch disk too small for it)
holds up no other, and stops after three in a row, the shape of an
outage, when every repo after them would fail the same way. Only a pass
that stopped gives the daily full check's claim back, so the next hourly
look runs it again; a repo it went past waits for the next day's run. A download that ends short of its row's size, with no
read error, is settled by asking the bucket for the file's stored size
(`First` on the key, its one-file probe): stored at another size, or
gone, the pack is damaged and the check fails (a truly truncated file
still raises `mismatch`); stored at the row's size, the transfer was cut,
and a probe that fails gives no answer either, so both are not checked.
The after-copy check that cannot read the rows back
fails the copy, which retries; `gsadmin storage check` returns an error.
`down` stays the outage's alarm, and `checks_stale` catches a repo that
can never be checked. Tests: `TestAnOutageIsNoMismatch`,
`TestAnUncheckableRepoHoldsUpNoOther`, `TestATruncatedPackIsAMismatch`.

**A restart.** The lease holder is an identity per data dir
(`<data dir>/storage-shadow/holder`, made once), and a starting server
frees every lease under it at once (`refstore.ReleaseHolderLeases`), so a
copy its dead process left mid-way does not wait out the 30-second TTL.
The data dir's instance lock allows one live server per data dir, so any
such lease belongs to a process that is gone; fencing is unchanged, since
a freed lease has no holder and the next acquire bumps the epoch.

**Checks.** After every copy, `Checker.Copied` compares the rows with the
copy's snapshot. The scheduled jobs (started once the shadow reaches
Postgres and the bucket) run the reconcile pass and the 15-minute
connectivity check every 15 minutes, the full check daily, and the
storage core's maintenance jobs (compaction, orphan sweep, tombstones,
purge) on their schedules, so a long shadow does not pile up packs.
Compaction runs hourly from the start; the three deleting jobs, like the
full check and the audit, look at start and hourly and run once a day by
their last run in `storage_schedule`, so deploys do not reset their day.
A run that did not finish (its repo listing failed, Postgres or the
bucket could not be read, or the server stopped it) gives its claim back;
anything else it meets (a failed repo, an unlinked or mislinked bucket,
the sweep's cap, a pause, deletes off) is that day's result, so a sweep
that hit its cap deletes no more that day. A start's run is the same pass as any other, with the same
age floor, pause and deletes-off checks. `gsadmin storage maintain` runs
every pass at once, due or not, and moves no schedule. The
reconcile pass compares every repo's volume refs with its rows: a repo
with no rows yet gets its first copy (this is how existing repos are
copied in), and one that differs with no copy queued is copied and
counted as an unreported change, once a settle window with no write
reporting it has passed (a write racing the comparison reports itself in
that window). The comparison covers HEAD as well as the refs. `gsadmin storage status` shows each repo
as matching, behind (a copy queued or failing) or mismatched (differs
with no copy queued, or a check failed), with the refs that differ, the
last copy, the last checks and the failing check's error; `repo_shadow`
keeps the last copy and the last failures. In the sandbox all three
speeds run on demand (`gsadmin storage copy`, `check`, `check --full`).
`gsadmin storage rebuild` builds a repo from Postgres and the bucket
alone and compares a clone of it with the real one.

**In CI.** `TestLocalShadowed` (`gitserver/contracttest`) runs the
gitserver contract suite with the shadow on and checks, before and after
every write operation, that nothing is queued and every repo matches: a
write path that bypasses the size reports fails the plain unit run.
`mage storage e2e` (crash, outage, every repo rebuilt) is local only, for
its docker containers.

**What this taught the design.**

1. The design had the shadow listen to `BranchesMoved` and
   `ReviewsChanged`. Those come from the push hooks and a few stack
   operations only; comments, CI markers, settings proposals, pin
   repairs, imports, creates and deletes publish neither. The size
   report is the git side's real after-write signal.
2. The hook's record mode is built behind its own flag,
   `GITSTACK_STORAGE_HOOKLOG=on`, off by default, because it turns the
   `reference-transaction` hook on in live paths (see
   [The hook change log](#the-hook-change-log)). With it off, the
   reconcile pass's unreported-change count is the only check: it
   catches a write that moved refs and reported nothing, though not a
   writer that bypasses git's ref transactions, which only the hook log
   can find.
3. The after-copy check compares the rows with the snapshot the copy
   just wrote, and only the shadow writes the rows, so in shadow mode it
   can fail only on a bug in the copy itself. The check with teeth is
   volume against rows, which the status, the reconcile pass and
   `gsadmin storage check` run.
4. Comment appends take no repo lock, but each is one ref's atomic
   update, so a snapshot sees it whole or not at all. The two-strike rule
   for the after-copy check stays, for the same reason it was written.
5. A server that dies mid-copy holds the repo's write lease until it
   expires (30 seconds), so its restart would wait that long; hence the
   per-data-dir lease identity above. Servers side by side (step 7) each
   have their own disk and so their own identity; once `instancelock`
   goes, the same argument needs each server's identity file to stay on
   its own disk and never be copied.
6. The volume's gc can prune a row's target after its ref is deleted.
   A copy leaves such targets out of rev-list's exclusions (it uploads a
   little more) instead of failing forever.
7. The storage core's maintenance jobs run in shadow mode too, not from
   the flip: without compaction a weeks-long shadow piles up a pack per
   copy.
8. The storage jobs' scratch must not share the data volume: a first
   copy or a rebuild needs about a repo's size free, and on a small volume
   that is enough to cross the low-water mark that turns writes away. The
   flip's repo caches have the same need, and want the same rule.
9. The `server_health` event carries the shadow's state and an alarm
   count (built 2026-10-19; see limit 10 under [Known limits](#known-limits-and-the-plan-for-each)).
   Not built yet: the production wiring, and with it the PostHog
   alerts.

### The hook change log

**Status (2026-10-18).** Built and run locally behind
`GITSTACK_STORAGE_HOOKLOG=on`, which the server accepts only with the
shadow on and which is off by default. With it off, live behavior is
exactly as before: no live git command runs a hook but receive-pack's
own. Its purpose is the evidence step 6 needs before the hook becomes
the commit point: that git's `reference-transaction` hook sees every ref
change on the live server, and that no writer moves a ref around it.

**Which commands run the hook.** Record mode is a process-wide setting in
`gitcmd` (`SetRecordHooks`): every git command the server starts with no
write lease runs the hooks in the shadow's own folder,
`<data dir>/storage-shadow/hooks`, instead of none. That covers every
live writer without listing them, since all server git goes through
`gitcmd.Command`: receive-pack, land, rebase and revert, `update-ref`
anywhere (review writes, comment appends, pins, manifests), the
clone-free commit path, mirror pulls and fetches, repairs, imports and
creates. Read-only commands never call the hook. receive-pack runs the
same folder in place of the repo's own, so the folder also holds the
pre-receive and post-receive stubs. Three things are unchanged:
housekeeping (`gc`, `pack-refs`, `repack`, `maintenance`) still runs no
hook (rule 7), `HooksOff` still turns hooks off for the storage core's
own git, and a leased command still runs only its lease's folder.

**The hook never refuses.** It is a shell stub
(`stubs.InstallRecordStubs`) that exits 0 in every state. It sends only
the `committed` state of a transaction with a line under `refs/` (the
check reads nothing else; a transaction that moves only `HEAD`, and the
`preparing`, `prepared` and `aborted` calls, cost a shell and nothing
more), posting the lines with `curl` to the hook socket's
`/storage/hook-log` route with a one-second connect and two-second total
timeout. When the server does not answer in time it drops the lines and
appends one line to a spool file
(`<data dir>/storage-shadow/hooklog-gaps`), which the server reads and
records as a gap; the append writes nothing to stderr, so a spool it
cannot open never shows a pushing client a `remote:` line. The server's route only queues the lines in memory and
answers at once; a writer stores them in Postgres in the background
(`repo_ref_log`), so no git command waits for Postgres. With Postgres
away the lines wait in memory, up to 100,000; past that a call's lines
are dropped and counted as a server-side gap (`repo_ref_log_gaps`). The
server needs `curl` on its `PATH` (the image has it); without it the
shadow logs an error and runs without the log. Lines and gaps are kept
14 days.

**The check.** After every copy, the ref changes the copy committed
(from the rows, which hold the copy before's snapshot, to the volume
now) are compared with the committed log lines for the same refs
received since the copy before read the volume (minus five seconds for
clock steps). A change with no committed line whose new value matches is
**hook missed**: logged at error level and stored in
`repo_ref_log_missed` with the ref, its old and new values, the time and
the likely writer, which is the git-side operations that reported a
write to the repo since the copy before (or "no write reported it" when
the reconcile pass found the change). A committed line can reach the
server a moment after git's disk commit, so a change that looks missed
is checked again two seconds later before it counts. A change the log
does not explain while the log had a gap for the repo in the same window
(a spool line, mapped to its repo by its git dir, or a server-side gap)
is recorded as **unverified (hook gap)** instead, and counted apart: the
hook may have seen it and lost the line, so it is not evidence of a
writer around git, though it is not evidence of coverage either.

The match is on the ref and its new value only, among the committed
lines since the copy before read the volume; old values and which git
command sent the line are not compared. That bounds what the check can
miss: a bypass that leaves a ref at a value some committed line in the
same window also gave it (a ref moved by git to B, then away and back to
B around git, between two copies), or a bypass whose effect a later
logged write in the window overwrites before the copy reads. Each needs
two writers to the same ref within one copy's window, seconds apart; the
reconcile pass and later copies do not catch it either. Only consecutive
copies made by one process with record mode on are compared: a repo's
first copy after a start is a baseline, since nothing recorded the
writes before it. The reconcile pass feeds the same check: a change it
finds on the volume triggers a copy, which compares it. `gsadmin storage
status` shows the calls, lines, checked changes, stored entries, gaps and
the hook-missed and unverified counts, and the last hook-missed change
overall and per repo.
Missed rows are never pruned: zero of them over weeks of real use is the
evidence the flip waits for.

**What it found.** The gitserver contract suite with the log on
(`TestLocalShadowedHookLog`) checks 83 ref changes across every write
operation and finds none missed; `mage storage e2e` runs with the log on
and asserts zero hook missed and zero gaps. Newer gits than production's
2.39 also call the hook in a `preparing` state, which the stub skips. A
ref written with hooks off (the deliberate bypass in
`TestHookLogCatchesABypass`) is caught, whether a write reported it or
only the reconcile pass found it, and one written while the hook could
not reach the server is unverified, not missed
(`TestHookLogGapMakesAChangeUnverified`).

**What it costs.** One `curl` call per ref transaction that touches
`refs/` (a shell, `curl` and a socket round trip, about 10 ms on a
laptop), plus a shell for each other state git calls the hook in.
`TestHookLogPushLatency` measures, on a loaded laptop: a plain push
(about one hook call each) 105 to 121 ms at best without the log and
119 to 133 ms with it, about 12 to 15 ms more (medians are noisier);
rebasing each review of a 20-review stack (20 operations) 7.8 s without
and 7.9 s with, and landing that stack 3.2 s without and 3.1 s with,
inside the run-to-run noise (108 hook calls over the rebases and the
land). Sending only
`committed` halved the calls; the first version, which also sent
`prepared`, measured about 19 ms a push.

## Local first

Everything runs on one laptop before anything touches Railway.

**`mage sandbox up` gains a cloud mode:**

- **Postgres:** a `postgres:17` container, `gitstack-pg`, under the
  owner's Colima docker (Colima's VM, not the 2 GB podman VM that builds
  strain). `mage db up` starts it on 127.0.0.1:5432 with its data in a
  named volume, and says to run `colima start` when docker is not
  answering; `mage db down` stops it and keeps the volume, `mage db reset`
  starts over. Tests read `GITSTACK_TEST_DATABASE_URL`, which defaults to
  the container, and each test package gets a fresh database on it
  (`internal/storage/pgtest`), dropped afterwards. A package that needs
  Postgres fails with "run `mage db up`" instead of skipping. CI runs the
  same image as a service container in the `build-and-test` job. The
  server will read `GITSTACK_DATABASE_URL`, with the same default.
- **Bucket:** `objstore` has a folder-backed implementation for the
  sandbox and unit tests. It can inject faults on demand: latency, failed
  uploads, a crash between upload and commit, a download held at a chosen
  moment. The S3 backend runs the same contract tests against MinIO:
  `mage minio up` starts a container, `gitstack-minio` on
  127.0.0.1:9000, beside `gitstack-pg`, and CI runs the same image as a
  service. MinIO no longer publishes images on Docker Hub or anonymously
  on quay.io, so it is Bitnami's build of RELEASE.2025-04-22 from the
  `bitnamilegacy` archive. The S3 tests skip with the fix when nothing
  answers, and fail in CI.
- **Two servers:** the sandbox can start two `gitstack-server` processes
  with separate cache folders, sharing the Postgres and the bucket folder,
  behind a small round-robin proxy in the magefiles. A push's `info/refs`
  and its `POST` then land on different servers, which exercises stale
  caches and leases on every run. This needs the app tables in Postgres
  (step 5), until then the cloud mode runs one server.

**Going remote** is configuration only. The same binary reads
`GITSTACK_DATABASE_URL` and `GITSTACK_OBJSTORE` (`file:///path` locally,
`s3://bucket` remotely, with the usual S3 credential variables). Remote
steps, in order:

1. Add Railway Postgres and a bucket to the project. Turn on point-in-time
   restore, and the bucket's 30-day soft delete.
2. Deploy with shadow mode on and `GITSTACK_STORAGE_DELETES=on`, then
   run `gsadmin --env prod storage bind` once to link the bucket to the
   database. Production keeps the
   volume as the truth.
3. Port the app tables (step 5) and keep inside step 5.5's budgets.
4. After two clean weeks of the shadow, flip production (step 6).
5. Remove the volume, run two replicas (step 7).

Railway environments give a staging copy for steps 2 and 3 if wanted.

## Order of work

Sizes are counted from the code as of 2026-10-17, not guessed in time.
Each step lands on its own and leaves production working.

| Step | Work | Size |
|---|---|---|
| 1. Agent API and partial clones | Four routes, `CommitFiles`, `gs repo` commands, a skill section; partial and sparse clones | 4 new routes, 1 new contract operation, 7 `gs repo` commands, 1 skill section; reuses 6 existing routes. 1 server setting (`uploadpack.allowFilter`), `gs clone` defaults plus `--full` and `--sparse`, 1 test suite running `gs` in a partial and a sparse clone |
| 1b. Land model | Linear only; land first, revert on red | 27 references to the merge and rebase kinds in 19 files; 18 `behind_base` sites; rebase lands replay like squash; 1 `[landing]` policy setting; 1 post-land watcher (flake retry, first-red search, auto-revert through the existing `Revert` operation) |
| 2. Seams | Build the `gitserver` implementation in one place. A contract test suite. The hook in record mode, plus timing of ref transactions per operation. Spikes: the hook on git 2.39 for every writer (receive-pack, update-ref, worktree rebase, fetch, packed-ref deletes, symrefs); whether go-git repos see packs added after they open | 27 construction sites outside `gitserver/local` move to 1; 1 suite over about 100 operations (the ~30 the app calls most first); 32 `update-ref` sites, 6 `worktree add` sites, receive-pack and fetch to confirm through the hook log; `gitcmd` changes (hooks on by default, the housekeeping `-c` set, the lease token from `context`); 6 writers that hold no lock today put under `repolock`; automatic `gc` replaced by 1 scheduled job; `refs.UpdateRef` maps a hook refusal to a sentinel error |
| 3. Storage core, locally | `objstore`, `refstore` (Postgres), `repocache`, `Commit`, leases, compaction, the integrity check | 3 new packages, 10 tables (the four, `repo_ref_anomalies`, `repo_pack_uploads`, `repo_pack_sweeps`, `storage_binding`, `repo_purged`, `repo_checks`), 1 hook handler (prepared and committed states), 5 jobs (compaction, tombstone cleanup, orphan sweep, purge, integrity), an S3 backend with a local MinIO, pending-push replay in post-receive, a lease-backed `repolock`. Built in two stacks, 3a (landed) and 3b, wired into nothing: everything but the pending-push replay, which needs the flip's post-receive, and the lease-backed `repolock`, whose 40 `Acquire` call sites (29 outside tests) needed a new signature first; both were built 2026-10-25 (open question 5) |
| 4. Shadow, locally then in production | The async copy, the hook log and the three checks; copy existing repos in | 1 dirty-set worker, 1 log table, 3 checks, 1 `server_health` counter set; every production repo to copy. Local half built (see [As built](#as-built)): the worker, its queue, the checks, the hook change log, the operator commands and the `server_health` readings |
| 5. Port the app tables to Postgres | sqlc engine switch, one Postgres baseline migration, driver swap | 216 queries in 20 files; 41 migrations collapse to 1 baseline; 12 SQLite-only constructs to rewrite (`INSERT OR IGNORE` x4, `json_each` x3, `WITHOUT ROWID` x2, `json_group_array`, `json_array`, `AUTOINCREMENT`); timestamps stay `TEXT` for now; 3 hand-written SQL files; 30 test files that open a database switch to a helper |
| 5.5. Performance | Measure, set budgets and keep the app inside them through steps 5 to 7; see [Performance on cloud storage](2026-10-24-storage-performance.md) | A pgx query tracer for 2 stores (`reviewdb`, `refstore`); per-request totals on the request span; spans inside a land, a push, `RepoFacts`, `objstore` calls and cache fills; 1 `server_health` reading (the Postgres round trip); 1 mage target running a fixed script with and without injected Postgres and bucket delays; fixes sized from what that test finds |
| 6. Flip, locally then in production | The hook decides the write; caches fill from the bucket; the volume kept read-only | Config switch plus the fault-injection suite passing; the bucket's soft delete on for 30 days, a bucket and keys per environment, delete rights only in the cleanup job's key (see the provider checklist in [Deletion safety](#deletion-safety)), and `gsadmin storage bind` run once in production; the ref journal and `gsadmin storage recover` are optional (see [Recovering after a Postgres restore](#recovering-after-a-postgres-restore)) |
| 7. No volume | Leased job runner, Postgres `ttlstore`, Redis required, two replicas | Remove `instancelock` and the manifest gate; 1 leased runner; 1 store backend; app caches audited for cross-server invalidation |
| 8. `gs mount` | Virtual checkout on Linux | 1 FUSE filesystem over 3 routes |

Steps 1 and 1b are independent and can run alongside the others. Steps 3 and 4 do
not need step 5, which is why the port comes later. Step 5.5's instrumentation and delay test come before step 5, so the
port lands measured; its budgets gate steps 5, 6 and 7.

Rollback: until step 7, the volume holds a full, current copy of every
repo and switching back is a config change. That holds only until the
core takes writes: from then on the volume falls behind, switching to
the shadow would copy the stale volume over the truth, and `off` alone
serves the stale volume. The way back is `gitstack-server storage
restore-volume` in maintenance mode, which rebuilds the volume from the
truth, then the shadow or `off` (open question 5, built 2026-11-08). Review data on repos cut over
to Postgres is not on the volume: rolling it back to git is
`gitstack-server reviews rollback` in maintenance mode, and the review
writes made on Postgres since each repo's cutover stay behind
([review data in Postgres](2026-10-20-review-data-in-postgres.md#restore-and-rollback)).
After step 7, rollback means rebuilding a volume from the bucket, which
the integrity check already does for every repo.

## Testing

- The step 2 contract suite runs against `local` and against the new
  backend with a folder-backed `objstore` and a local Postgres.
- The existing characterization goldens and integration tests run against
  the new backend unchanged.
- Fault injection: kill the server between upload and transaction, and
  between transaction and git's local update; lose the lease in the middle
  of a land and of a push; two servers pushing the same repo; a stale
  cache serving a fetch. Each must end with a refusal or a retry, never a
  ref pointing at a missing object. Built 2026-10-25; see
  [Fault injection, as built](#fault-injection-as-built).
- Git behavior probes, kept as tests so a git upgrade that changes them
  fails loudly: `gc` and `pack-refs` delete lines, packed-ref deletes
  calling the hook twice, a refusing hook killing the command, forced
  updates passing an all-zero old value, symrefs running no hook, a
  delete-then-create of `refs/heads/a` and `refs/heads/a/b` in one
  transaction failing.
- Sync tests: a snapshot taken while a commit lands, two syncs of one
  repo at once, a tombstone older than the horizon, a ref deleted and
  created again.
- The integrity check runs in CI against the sandbox.

### Fault injection, as built

Built 2026-10-25 in `internal/storage/repocache/fault_*_test.go`, the
`TestFault*` tests. They drive the write path the flip will run: writes
through `repocache` with a `Faulty` bucket and the local Postgres, git
under the write's lease running the real hook stub, and pushes through
`receive-pack` with that stub. They are ordinary tests of the package,
so they run in `mage test` and in CI's build-and-test job, which has
Postgres; together they take about 35 seconds on a laptop, run in
parallel with the package's other tests. The bucket is the folder backend behind `Faulty`:
the storage core sees the bucket only through the `objstore.Store`
interface, and the S3 client's own faults have their own suite against
MinIO (`s3_fault_test.go`).

**How a fault is made.** A crash is real where it matters: the writer
runs in a child process (the test binary run as a server), stops at the
chosen point, and the test kills its process group with SIGKILL, so the
server and every git and hook it started die at once, as in a killed
container. A child's lease lives 3 seconds, so its renewals hold on a
loaded machine and the next server waits it out quickly. That is the only way to leave what a crash leaves: the lease
held until it expires, no `End` or aborted callback, and the cache
folder as it was on disk at that instant, ref lock files included. The
other faults come from outside a writer that keeps running (another
server takes its lease, the bucket fails, Postgres goes away, a cache is
behind or damaged), so they run in process. Where a scenario needs a
lease to expire it makes the expiry (the lease freed in Postgres and the
writer's view of it put in the past) instead of sleeping past a short
TTL, so the result does not depend on the machine's speed. Postgres is taken away on
the wire, through a proxy that refuses connections or cuts one at a
chosen message, before Postgres sees it or after it answered.

**What every scenario ends with** (`checkFault`):

1. The repo rebuilt from the bucket and Postgres alone passes the daily
   check (`CheckIntegrityFull`: every ref's object in a pack, everything
   it reaches there and well formed, no ref anomaly), and every bucket
   file is named by a pack row or an upload record, so the sweep can
   delete what a failed write left.
2. Every ref a client was told it wrote holds that value, and every
   object it was told is stored is in the bucket.
3. A fresh cache filled from the bucket matches the ref rows exactly and
   passes `git fsck --connectivity-only`, and so does every surviving
   cache of the scenario once synced.
4. The repo takes the next write on each of those servers, waiting out a
   dead holder's lease: the write moves the scenario's own ref (main) on
   top of the truth's value, so a cache wrong about it is refused, and
   creates a fresh ref. The truth stays whole after it.
5. No pending-push row is left unless the scenario expects one.

| Scenario | How | Result |
|---|---|---|
| Killed mid-upload (the `.pack` stored, not the `.idx`) | child | Refused; one orphan, named by its upload record |
| Killed between upload and transaction | child | Refused; the old refs; two orphans, recorded |
| Killed between transaction and git's local update | child | The truth moved and the client heard nothing, as the design accepts; the cache was marked dirty on disk, and the restarted server rereads it |
| Killed after git moved the cache's refs, before the committed callback | child | The same |
| Killed in a land between its ref updates: after the restacked pin, after the base moved, after the stack branch moved | child | The truth holds the land up to the kill, every ref on stored objects; finishing it is the land journal's job. A kill inside one update is the write rows above |
| Killed in a push after `receive-pack`'s transaction committed | child | The push is in the truth with its pending-push row; the next write (the fresh server's probe) finishes its post-receive once, with the push's refs and environment, and deletes the row; the restarted server's write finds nothing left |
| A whole server (`storagecore.Install`, the hook socket and the transport) killed in a push's post-receive, after it deleted the push's pending rows and before the events went out (`storagecore/fault_test.go`) | child | The push's refs are in the truth and no row is left; its events died with the server, and no later write publishes them: lost once, never twice |
| The same, killed in post-receive before the rows were deleted | child | The row is left; the next write, on another server once the dead one's lease ran out, replays the push and publishes its events once |
| Lease stolen in a land before the base moves, the thief moving main to a commit the bucket already holds | in process | The writer's cache still has every stored object, so its base compare-and-swap reaches `Commit`, whose fencing check refuses it (`refstore.ErrLeaseLost`, naming the epoch); the next step never starts; `End` reports `repolock.ErrLost` |
| Lease expired in a land after the base moved (made, not waited for) | in process | The land's later steps never start; `End` reports the loss |
| Lease lost in a push between upload and transaction | in process | The push fails, the truth never sees it, the upload is a recorded orphan |
| Lease lost in a push without `--atomic`, after its first ref transaction committed | in process | Checked on any git: every ref the client was told landed is in the truth, no ref it was told failed is, and the pending rows of the transactions that committed are left. On git 2.39 (one transaction per ref) the first ref lands, the second is refused, and `receive-pack` dies before reporting, so the client hears nothing of either; later git sends one transaction, all or nothing. `gs push` always sends `--atomic` |
| Two servers pushing one repo at once | in process | The lease serializes them; a push that is no longer a fast forward is told so, fetches and retries; every acked push is in main's history |
| A stale cache serving a fetch (behind on a fast forward, a rewind, a delete, a directory/file swap) | in process | The read syncs first; the fetch through `upload-pack` gets the truth's refs exactly |
| The same, with the sync failing: the bucket refusing a download, a damaged download, Postgres away | in process | The read is refused, never served stale; the cache keeps its version; the next read serves the truth. A sync that fails once retries as a full one, so a single bucket error is absorbed |
| The bucket failing an upload: the `.pack` put, the `.idx` put, either stored with its reply lost | in process | Refused; the orphans recorded; the retry lands under a fresh name |
| The bucket slower than the lease's TTL (1.5 seconds a call, a 2 second TTL renewed every half second) | in process | The renewals hold the lease through the 3 second upload; the write lands |
| Postgres cut at the start of the transaction, or as its rows are written | proxy | Rolled back; `Commit` knows nothing committed (`ErrNotCommitted`), so the refusal is immediate and retryable, with no read-back; the retry lands |
| Postgres cut after `COMMIT`, its answer lost | proxy | The read-back finds the transaction committed and git goes on: the client is told its write landed (finding 2) |
| The same, Postgres then away past the lease's TTL | proxy | No read-back answers: refused as `ReasonUnknown`, not retryable, the cache marked stale and the lines logged; once Postgres is back the truth shows the write and the cache syncs to it |
| The hook's answer to git dropped after the commit | in process | git aborts though the truth moved; its aborted callback marks the cache stale and the next resync matches the truth (finding 2's remainder) |
| Postgres away longer than the lease | proxy | The lease counts as lost, the next git command never starts, `End` reports it; the repo takes the next write once Postgres is back |
| A cache across a restart: wiped, its state file torn or lost, far behind | in process | The restarted server reaches the truth from the bucket and Postgres |
| A cache across a restart that lost its pack files and kept its state file | in process | The sync sees the packs it recorded are gone and syncs in full (finding 3) |

**Findings.**

1. *Fixed:* a git killed with its server, in the middle of a ref
   transaction, leaves `refs/heads/<ref>.lock` and `HEAD.lock` in the
   cache, and git refuses every later change of those refs while they
   exist. A server restarted on that cache folder failed every sync and
   write of the repo ("cannot lock ref 'refs/heads/main': Unable to
   create '.../refs/heads/main.lock': File exists"), with no way out but
   deleting the files by hand. `repocache.New` now removes the lock files
   in its caches (no git of the process runs yet, and no other process
   uses the folder) and marks those caches dirty.
   A git killed alone, with its server left running, does the same. In
   production a lost job lease canceled a GitHub fetch, and the locks it
   left failed every sync of two repos until the next restart. A git
   whose context ends now gets SIGTERM, on which it removes its locks,
   and SIGKILL only if it still runs after a grace (`gitcmd`). For one
   killed some other way, a sync that finds a ref locked, and each write
   before it starts, remove the ref locks left in a cache that no write
   of this server holds, and the cache syncs in full (`reflocks.go`).
2. *Fixed:* when Postgres's answer to the commit step's `COMMIT` was
   lost, the commit step refused and git aborted though the transaction
   had committed (`update-ref` exited 128 while `refs/heads/main` moved
   in Postgres). A land whose base compare-and-swap was refused that way
   ran its abandon path, deleting the restacked pins and the journal,
   so the base stayed moved with its reviews open and nothing to finish
   them; a Postgres failover answers in-flight commits this way. Two
   changes close it:
   - `refstore.Commit` marks every error raised before its `COMMIT`
     was sent `ErrNotCommitted` (Postgres cannot commit a transaction it
     never got a `COMMIT` for), and the commit step refuses those at
     once as retryable, so Postgres being away at the start of a write
     costs no wait. Only an error from the `COMMIT` itself leaves the
     outcome open.
   - For those, the commit step reads the outcome back before it answers
     git (`refstore.Store.Outcome`): in one transaction that first waits on
     `repo_state`'s row lock (so a transaction Postgres is still running
     has ended), it reads the transaction's pack row (each upload's name
     is unique), its pending-push row, or else the ref rows. Committed
     is the success `Commit` would have returned; not committed is a
     refusal callers may retry (`ErrRetry`); rows that show neither old
     nor new values are `ErrInconsistent`. It retries the read for up to
     the lease's TTL, whatever the operation's own cancellation; with no
     answer by then the refusal is `ReasonUnknown`, which matches no
     `ErrRetry`, the cache is marked stale and the ref lines are logged.
     It reads rather than committing again: after an outage the lease
     may be gone, and a second `Commit` would be refused as lease-lost
     though the first one landed.
   - A land abandons only on a lost compare-and-swap: git's own ("is at
     X but expected Y", a missing ref, or a create of a ref that exists)
     or, under the commit step, its refusal for a ref the truth holds
     elsewhere (`ReasonRefMoved`, refused before anything committed),
     both `landing.ErrRefNotAtOld` (the second built 2026-10-25,
     `gitcmd.HookRefusal`). Any other failure of the base update
     keeps the journal and pins and returns an internal error.
     `ReconcilePending`, which the next land runs under the lock, then
     applies the journal when the base is at the new main, or has it in
     its history (a push or a GitHub pull moved the base on since: the
     new main is a commit only that land built), and discards it
     otherwise, or when the base branch is gone. A discard deletes the
     journal's restacked pins too, each only while it still names the
     journal's tip (a compare-and-swap delete), since a push may have
     taken that patchset number since. This path runs on the volume
     today, where the only change is that a failure other than a moved
     base (a lock file in the way, a git that died) now leaves the
     journal for recovery instead of deleting it.

   What is left: the hook's answer can still be lost between the server
   and git (the socket drops, or the hook's client gives up after its 5
   minutes): git aborts though the truth moved, its aborted callback
   marks the cache stale, and the operation hears only git's failure.
   A land then keeps its journal, as above. Other callers treat that
   failure as a failed write, as they would after a crash.
3. *Fixed:* a cache whose pack files were lost while its state file
   survived (disk damage, a partial delete) passed for current: its
   syncs never downloaded the lost packs again (an incremental sync
   reads only the packs since its version, and `fetchPack` skipped a
   pack whose `.idx` was there), every ref matched the truth, `git fsck
   --connectivity-only` failed on the cache, and a fetch it served died
   in `upload-pack` ("Could not read <oid>", "Failed to traverse parents
   of commit"). Now the state file records the packs the syncs placed,
   and the first sync of a cache in a process (after a start, or after
   `MarkStale`) checks them: one missing (either file) makes it a full
   sync, which downloads it again. It is checked once, not on every
   sync, because only damage from outside loses a pack, and a restart
   is when that shows. `fetchPack` skips a pack only when both its
   files are there. For what that cannot see (a state file from before
   the record), `Manager.Read` is the read path's hook: a read that
   reports a missing object (`ErrMissingObject`; `MissingObject`
   recognizes git's messages) marks the cache stale (`Manager.MarkStale`)
   and runs once more on a cache synced in full. No read path runs on
   caches until the flip, so nothing calls it yet; it is tested in
   `repocache`.
4. *Fixed:* a push whose post-receive never ran kept its pending row and
   its work was never done. The next write now replays it ([A
   push](#a-push), as built), and `checkFault` expects no row left.

The storage core also runs under other packages' tests now
(`repocache/repocachetest`: a refstore on the package's Postgres, a
bucket folder, a manager whose hooks folder reaches its commit step, and
`repocache.Locker` installed as repolock's backend for the test). The
land under the commit step, `CommitFiles`, `DeleteRepo` and the hook
socket's replay are tested through it (`landing/storagecore_test.go`,
`gitserver/local/storagecore_test.go`, `hooks/socket/replay_test.go`),
the last including a manifest push whose pre-receive ran on one server
and whose replay runs on another, restarted on the same caches and
truth with none of the first one's memory.

## Risks

| Risk | Mitigation |
|---|---|
| A write path moves a ref without going through git's ref transaction, so the hook never sees it | The hook log in shadow mode, compared after every copy, catches it before the flip |
| The hook behaves differently than expected on git 2.39 | Probed during review (see Testing) and kept as tests. A duplicate call is harmless: a line whose target already equals the new value is done |
| Git housekeeping erases refs (`gc` and `pack-refs` look like deletes to the hook) | Rule 7 turns it off in every hooked command; the 50-delete cap refuses what slips through |
| A refused hook leaves a push half done (git 2.39 kills the command) | Pre-receive checks the compare-and-swap first (built 2026-11-08 under the core); pending-push rows finish post-receive's work later; the refusal's reason reaches the client on the sideband |
| A cache falls behind the truth without knowing it | Its version moves only on git's `committed` callback, contiguously; anything else marks it dirty |
| Lands and pushes get slower (an upload and a Postgres write per ref update) | Step 2 timing; group a land's ref writes into one transaction if needed |
| Every request pays a version check | One indexed read, about a millisecond. Redis invalidation later if it shows up |
| Postgres outage stops everything | Same as any app on Postgres today. Managed Postgres with point-in-time restore |
| A cold cache on a big repo makes the first page slow | Background fills at boot; direct bucket reads later |
| Railway's ephemeral disk is too small for caches | Open question below |
| Moving repos drops or garbles something | Shadow mode with checks after every copy, every 15 minutes and nightly; the flip waits for two clean weeks; the volume kept read-only after |
| Running two databases during steps 3 to 6 | Nothing joins across them; the new tables key on the repo ULID only |

## Known limits and the plan for each

What this design does not do well, and when each gets addressed (decided 2026-10-19). None of these bites at today's size; the timing column says when it starts to matter.

| # | Limit | Plan | When |
|---|---|---|---|
| 1 | One busy repo queues on its single lease: pushes, lands, and also comments and approvals, while those were refs | Done: comments, approvals and review metadata are Postgres tables (cut over 2026-10-24, git path removed 2026-10-31), so only code pushes and lands take the lease. Later, if needed, group a land's ref writes into one transaction | Done |
| 2 | Pushes get slower after the flip (an upload and a Postgres write before the push returns) | Upload the pack while receive-pack is still checking the push, so only the Postgres write is left at the commit point | At step 6 |
| 3 | A fresh server must fill a repo's cache before serving it | Route each repo's requests to the same server (by repo id; planned as a proxy in front, [repo routing](2026-11-21-repo-routing-proxy.md)); keep caches on a volume used only as a cache so restarts keep them; warm the busiest repos on deploy. Compaction keeps a fill to a few large downloads | Step 7 |
| 4 | Every server can end up caching every repo | The same routing as #3, with the existing size-based eviction | Step 7 |
| 5 | Git work (serving clones, rebases, compaction, checks) uses the serving machines' CPU | Run compaction and integrity checks in a separate worker service; keep commit-graph and bitmaps in caches; add servers | When load shows it |
| 6 | Postgres is in the write path after the flip | Point-in-time recovery (Railway's default) and a tested restore before shadow mode goes to production. For git data, high availability is not needed while the volume is the truth: a Postgres outage in shadow mode only pauses copies, which resume from the on-disk queue. Review data is different: Postgres is its truth from a repo's cutover ([review data in Postgres](2026-10-20-review-data-in-postgres.md#when-postgres-is-down)), so point-in-time restore (Railway Pro) is required before the first cutover, and until high availability a Postgres outage is a review outage on cut-over repos (reviews, comments and approvals refused, manifest pushes refused; plain pushes, clones and fetches keep working). Turn on high availability at step 6, when Postgres decides writes. Reads fail during an outage under the storage core (decided 2026-10-27, [Reads, as built](#reads-as-built)): nothing bounds how stale the last synced cache is, and a stale read can feed a write's unlocked check, so HA's short outages are the answer; serving a bounded stale cache can be revisited | Restore drill before production shadow; point-in-time restore before the first review data cutover; HA at step 6 |
| 7 | Deleted data never fully goes away: unreachable objects are kept (no garbage collection in v1), and deletes wait 45 days plus 30 days of soft delete | Garbage collection during compaction: drop objects no ref reaches once older than a grace period (git's own default is 2 weeks). A "purge secret" admin tool that rewrites the affected packs and deletes the old ones at once, with confirmation, skipping the wait and soft delete. That gives secret removal and privacy requests a clear, short path | Design before step 6; build soon after |
| 8 | Huge repos: one pack per single PUT (about 5 GB), and compacting a huge repo is heavy | Multipart upload; cap packs at about 1 to 2 GB in compaction. Fair-use limits (1 GiB free, 20 GiB Pro) keep repos far below the ceiling today | When a repo nears the limits |
| 9 | The commit point depends on git's reference-transaction hook, whose behavior changes between git versions (a newer git already sends a `preparing` state) | Built: the Dockerfile pins one Debian package (`ARG GIT_VERSION`, git 2.39.5) in a `runtime-base` stage the runtime image builds on; CI's `git-probes` job runs the `internal/gitbehavior` probes in that stage, where a probe fails instead of skipping on any other git, and its daily scheduled run fails when Debian has a newer git; a test fails if the Dockerfile and the probes' `pinnedGit` disagree; the upgrade checklist is [git-upgrade.md](../operations/git-upgrade.md) | Done |
| 10 | Many moving parts for one operator | Alerts on any mismatch, missed hook change, failed copy, pause or unlinked bucket (`server_health` counters and a PostHog alert); delete shadow mode and the hook log after the flip. **Built (2026-10-19):** with the shadow on, `server_health` carries `storage_alarm`, the names of the alarms that hold now: storage down (5 of the last 15 readings), bucket not linked, a mismatch, a hook-missed or unverified change, the hook log asked for but off, an unreported change, a copy waiting 30 minutes, a pause standing a day, no passing check for 48 hours, no reconcile pass for an hour. Each reading costs a ping, one query of small tables, the delete pause, the binding row, the database's identity and one read of the binding marker. The PostHog alerts are in [storage-shadow.md](../operations/storage.md#alerts). PostHog's plan allows five alerts, so the storage has two: "Storage: alarm" (hourly, any alarm except `deletes_paused` and `not_linked`, created 2026-10-20) and the shadow not reporting (created when the shadow goes on); hook-log gaps and the alarms of the last day are dashboard charts | Done |
| 11 | Uploads leave Railway at $0.05/GB, and Tigris is a young provider | The nightly second copy to Cloudflare R2 (see [the provider research](2026-10-18-bucket-providers.md)); the S3 client is provider-neutral, so leaving is a copy plus a config change | After shadow mode is stable |
| 12 | Code pushes and lands still take one lease per repo (#1 moved only review writes off it), so agents pushing unrelated branches of one repo wait on each other. OpenAI's Pando ([Scaling Git at OpenAI](https://openai.com/index/scaling-git-at-openai/), 2026-11-02) orders writes per ref for this reason | A lease per stack (the branch and its `refs/gitstack/branches/<branch>/` refs), with the repo lease held shared by them and exclusive by repo-wide work (settings, delete, the compaction swap, the dangling pin repair). A land also takes its base branch's key, so lands into one base stay one at a time. `repo_state.version` stays one counter, raised inside each commit transaction, so versions keep commit order; a cache sync applies a version gap's range instead of rereading every ref; the `_next_id` and `_next_push_id` counter refs move to Postgres sequences; pending push replay is ordered per key | When lease waits show in one repo's push latency |
| 13 | Every push looks through the whole repo for dangling patchset pins first (158 ms at p50, 960 at p95, [2026-10-30 baseline](2026-10-24-storage-performance.md)), because git 2.39's connectivity check walks every ref, hidden ones too | Pins are hidden from a push's ref advertisement (`receive.hideRefs`, 2026-11-29), which cuts this repo's from 890 KB to about 100 KB. The look goes on a git whose check skips hidden refs: `TestReceivePackHiddenRefs/dangling` fails then ([upgrading git](../operations/git-upgrade.md)) | At the next git upgrade |

Before shadow mode runs in production: #6's restore drill (#9 and #10 are built).

## Open questions

1. **Bucket provider:** a Railway bucket (same platform and bill) or
   Cloudflare R2 (no egress fees). Only `objstore`'s configuration
   differs. Needed by step 4 in production. Whichever we pick must refuse
   a put with `If-None-Match: *` over an existing key, and must verify the
   signed payload hash against the bytes it receives (the
   `x-amz-checksum-sha256` header is a bonus; Tigris ignores it): write-once keys and refused damaged bytes are what the
   storage core's safety rests on. Before trusting it, run the S3
   contract suite against a bucket of that provider
   (`GITSTACK_TEST_S3_ENDPOINT` and its credentials), including
   `TestS3BucketRefusesDamagedBytes`, which sends a mismatched body past
   the client's own check and expects the provider to refuse it.
2. **Railway plan features:** whether point-in-time restore and HA are
   included on the current plan. Needed by step 4 in production. The
   PITR window, where it is on, is "roughly 4 weeks" (the last four
   weekly full backups,
   [Railway's docs](https://docs.railway.com/volumes/point-in-time-recovery)),
   which the 45-day minimum delete age is set against (four weeks plus
   two of margin).
3. **Cache disk:** how much ephemeral disk a Railway service gets, and
   whether that is enough for active repos' caches. Needed by step 7.
4. **The scale-out doc:** mark waves 3 to 5 superseded by this doc once
   it is agreed. Waves 1 and 2 (the boundary, stable ids, Postgres, leased
   jobs, Redis) are still prerequisites.
5. **`repolock.Acquire`'s signature.** Decided and built 2026-10-25
   (R2177 to R2187).
   The plan was to keep `Acquire(barePath) func()` and back it with a
   lease, so its call sites needed no edits. It could not carry what a
   lease needs: the token reaches git only through the operation's
   `context` (rule 6), and `Acquire` took no context and returned none;
   taking a lease can fail (a deleted or purged repo, Postgres down, a
   lease lost midway), and `Acquire` returned no error; and pre-receive
   and post-receive take the lock inside a `receive-pack` that would
   already hold the lease, with nothing telling them to reuse it. As
   built:
   - `repolock.Acquire(ctx, repolock.Repo{ID, Bare}) (repolock.Write,
     error)`. Call sites run git in `w.Dir()` under `w.Context(ctx)` and
     end with `w.End(ctx)`. End's error (`repolock.ErrLost`, the lock was
     lost before the end) becomes the operation's, and so does a failed
     acquire: a deleted or purged repo (`repolock.ErrRepoGone`) is not
     found, anything else a 503. `Repo` carries the volume path beside
     the id because the volume backend keys on the path, and hook
     fixtures and the volume jobs have no id.
   - Two backends. `repolock.Volume` is the default and the only one
     production runs: today's in-process mutex per bare path, with Dir
     the volume repo, Context returning ctx, and an End that never fails.
     `repocache.Locker` is the lease-backed one: its Acquire is
     `Manager.BeginWrite` (the Postgres lease with its fencing epoch,
     renewed while held, git run in the cache). Writes on one server wait
     for each other in an in-process line in front of the lease, so only
     the head polls Postgres; a head whose lease is lost stops holding
     the line. End reports a lease lost before the end, including one the
     release finds taken over. `repolock.Use` swaps the backend, and lint
     keeps it to tests until the flip installs the Locker.
   - Hooks. Until the flip `receive-pack` holds no lock, so there is no
     write for the hooks to reuse: pre- and post-receive take the lock
     for their own half of the push, as before. A hook that carries a
     lease token (`GITSTACK_LEASE_TOKEN`, which the stub now forwards)
     rejoins that write with `repolock.ForHook` (`WriteForHook`: the same
     token, in the same cache) and never acquires again; a token that
     names no write is refused. `reconcile.go`'s repo-wide repair is an
     operation of its own and acquires like one.
   - Volume-only work takes `repolock.AcquireVolume`, the volume's own
     lock whatever backend is in use: the scheduled `gc` (replaced by
     compaction at the flip), the layout migration (removed at the
     flip), the scratch sweep (cleanup of a server's own cache at the
     flip) and the shadow's read of the volume.

   Call sites as built, 35 outside tests (the count grew from 29 with
   the review data cutover and the catch-up job): 30 in `gitserver/local`
   (the stack operations, review writes, settings, CI, repair, land
   recovery, lifecycle, the three cutover steps, the GitHub and pull
   request paths, the catch-up job, and the four volume jobs), 4 on the
   hook socket, and the shadow's read. Tests hold the lock with
   `repolocktest.Hold`.

   Built 2026-10-25 (R2207 to R2215) under the storage core, which only
   tests select (`repocachetest`), production unchanged:
   - The commit step's `ReasonRefMoved` refusal is `landing.ErrRefNotAtOld`:
     `UpdateRefCAS` asks the lease why the hook refused
     (`gitcmd.HookRefusal`, forgetting an earlier command's first), so a
     land whose base the truth holds elsewhere abandons as `base_moved`
     instead of keeping its journal as an unknown outcome.
   - `CommitFiles` takes the write first when the backend is not the
     volume (`repolock.OnVolume`) and does everything in the cache: its
     reads, the quarantine (inside the cache's object folder), the
     migration and the ref move, whose commit step uploads the objects.
     Its events go out with the caller's context once the write ended.
     On the volume the order is as before.
   - `DeleteRepo` deletes through the backend when it keeps repos itself
     (`repolock.Remover`): `Locker.Remove` marks the repo deleted
     (`refstore.MarkDeleted`, which fences every write and refuses every
     lease from then on) and drops this server's cache, with no lease and
     no sync, and a repo already marked or purged is no error, so a retry
     after the review rows failed finishes the delete instead of a 404.
     The volume folder is left: the flip keeps the volume read-only, and
     step 7 removes it. The rows and packs go with the purge. A repo the
     truth never stored (one made after the flip, while `CreateRepo` and
     `ImportRepo` still write the volume) is `repolock.ErrNotKept`, and its
     volume folder is removed under the volume's lock as before. A cache
     of a deleted repo is dropped at its next sync, not at the purge.
   - Pending-push replay ([A push](#a-push), as built).

   Built 2026-10-27 (R2216 to R2224), again under the storage core only,
   production unchanged:
   - `storagecore.Install` (`gitserver/local/storagecore`) is the one way
     in, for the tests now and the flip later. It writes the core's hooks
     folder (`stubs.InstallLeaseStubs`: the pre- and post-receive stubs
     and a reference-transaction stub with the hook socket written in,
     which runs `gitstack-server hook reference-transaction <state>`,
     `repocache.RunHook` through `hookcli`), builds the `Manager` with
     `Options.Replay` set to `socket.Replay`, frees the leases a dead
     process of the server left, makes the Locker repolock's backend
     (`repolock.Use`, which lint allows there and in tests only) and
     starts `ReplayJob` with whatever other storage jobs it is given.
     `storagecore.ServeCommitStep` serves the installed core's commit
     step on the hook socket (`repocache.HookPath`); the hooksocket node
     routes it, and it answers 503 while no core is installed. No setting
     turned any of it on until `GITSTACK_STORAGE=core` (2026-11-08,
     below).
   - A push (`local/transport_core.go`): the receive-pack advertise and
     the push each take the repo's write, which syncs its cache, and run
     `receive-pack` there with the lease's hooks folder. The push holds
     its write from before `receive-pack` starts until it exits; its
     environment carries the repo, the pusher, the push id and
     `repocache.ReceivePackEnv`, so its ref transactions write the
     pending rows with the push's `RepoEnv` and pusher. Whether the repo
     exists is the lease's answer, not the volume's.
   - Post-receive, which rejoins the push's write by its token, deletes
     the push's pending rows (`Write.FinishPushes`, through the Locker's
     hook write) once its work is done, then holds its events, and
     pre-receive its catch-up's, by the lease token
     (`socket/leasedpush.go`). The transport ends the write, then
     publishes them (`socket.PublishAfterWrite`). A post-receive whose
     delete fails holds nothing, so the replay that finishes the push
     publishes it, once. A volume push publishes as before.
   - `CreateRepo` and `ImportRepo` (`local/lifecycle_core.go`) make the
     repo where the backend keeps repos (`repolock.Maker`). Create adds
     the `repo_state` row with the default branch, then, under the
     repo's first write, the seed commit (`gsrepo.Seed`) through the
     commit step and the review data cutover. Import clones as before,
     then the Locker adds the row and stores the clone's packs and refs
     in one transaction (`Manager.Copy`), marking the repo deleted if
     that fails. Neither touches the repo's volume folder, so such a
     repo deletes through `Locker.Remove`.
   - Tests (`storagecore/*_test.go`): a real git client pushing over the
     transport with the core installed, a stacked push recording its
     review, every event published once after the write ended (the
     tests' app takes the repo's write on each `BranchesMoved`), a push
     whose rows stay replayed once by the next write, create, push and
     delete, import then push; and two fault scenarios (see
     [as built](#fault-injection-as-built)).

   Built 2026-11-08 (R2611 to R2616, R2621 to R2623), the list that was
   left for the flip. The setting is off by default and in production;
   nothing is switched on:
   - `GITSTACK_STORAGE=core` (R2612) is the third storage mode. It takes
     the shadow's URLs and delete settings, and ignores (and names in a
     warning) the shadow's hook log and crash drill. Unlike the shadow, a
     core asked for with a setting the server cannot use stops the
     server, and `check-config` fails: under the core the volume is not
     the truth, so running on it would serve and write stale repos.
   - The storage node installs the core in place of the shadow (R2613,
     `nodes/storagenode/core.go`): the ref tables and the bucket from the
     shadow's settings, and under the storage scratch folder
     (`GITSTACK_STORAGE_SCRATCH`, refused on the data volume) the caches,
     the hooks folder and the checks' rebuilds. Its other jobs are the
     shadow's checks, maintenance and audit (`storagecore.StorageJobs`),
     with the shadow's scratch-room guard: a repo's check or compaction
     waits for the next pass while the disk has less than twice its packs
     free, plus 256 MiB.
     The git side's node depends on the storage node, so the core is
     repolock's backend before any git-side operation runs. The app's
     callbacks are built later, by the hook socket's node, which hands
     them over (`Core.SetCallbacks`); a replay before then refuses and
     its row waits for a later write. A core that cannot start stops the
     server. The shadow and its record mode do not run.
   - `RepoExists` reads the repo's row (R2614, `repolock.Exists`, the
     Locker's `Keeper`) instead of syncing a read view, so admitting a
     request fills no cache; the git routes answer 503, not 404, when
     Postgres cannot answer. `RecoverLandsAtStartup` under the core is
     `RecoverLands` per repo: a read of the repo's review data in
     Postgres for a pending journal, which opens no read view, so a repo
     with none takes no lease and fills no cache; only one with a journal
     takes the repo's write. Repair's existence checks and its audit read
     the truth too (R2615).
   - Pre-receive's compare-and-swap against the rows is built (R2621,
     [A push](#a-push), step 3). No row and a tombstone both read as
     absent, so a create over a deleted ref passes and an update of one
     is refused. A ref found moved says the client is behind, not the
     cache, so the cache is left as the push's write synced it.
   - An import clones into a work folder under the cache root
     (`repolock.WorkDir`, `Manager.WorkDir`) and makes nothing on the
     volume. A repo's size under the core (the report after any write,
     `MeasureRepo`, a remeasure) is the bytes of its live packs in the
     truth (`refstore.PackBytes`) less its lanes' objects, measured in
     the read view; the report state is keyed by repo id. A truth that
     cannot answer reports nothing rather than a zero (R2615).
   - A push takes the lease twice, not three times (R2616): the
     receive-pack advertise runs `PreparePush`'s repair inside its own
     write (`ReconcileRepoPushStateIn`), and `PreparePush` does nothing
     under the core.
   - The lease holder is per process (R2611, `storagecore.ProcessHolder`):
     the data dir's holder id joined to `RAILWAY_DEPLOYMENT_ID` and, when
     set, `RAILWAY_REPLICA_ID` (replicas share a deployment id), else the
     boot id, else a random id of the process. A new deploy's process
     frees none of the draining one's leases; a crashed process restarted
     in the same deploy still frees what it left. Leases the shadow left
     under the bare id are not freed at start; they expire by their TTL.
   - A push's advertise and receive-pack wait at most 30 seconds for the
     repo's write (R2622, `repolock.WithLeaseWait`, which the Locker
     passes on as `WriteOptions.LeaseWait`), then fail with
     `gitserver.ErrRepoBusy` having written nothing. The bound is per
     wait: a write that finds pushes to replay finishes them and waits
     again, so the whole can take twice the bound plus the replays. The git routes note
     whether the transport wrote, and answer a failure before the first
     byte with 404 or a 503 with `Retry-After` instead of an empty 200.
   - A commit-step refusal reaches the pushing client (R2623,
     `local/pushrefusal.go`): receive-pack's output passes through a
     pkt-line reader that puts the refusal's reason
     (`gitcmd.HookRefusal`) on sideband band 2 before the closing flush.
     On git 2.39 receive-pack dies on the refusal without reporting, so
     the lines then follow its output, with the flush it never wrote
     (without it the client's http helper waits and the push hangs): the
     client prints the reason, then that the remote end hung up. Only a
     push that negotiated a sideband gets the lines, and only when there
     is a refusal: a receive-pack that died of something else (the pack
     cap, the timeout, index-pack) is left as git left it.

   Still open, notes rather than work:
   - The hook socket's in-memory manifest gate keys on the repo's path,
     which under the core is its cache, so a deleted repo restored keeps
     its gate state until the gate goes at step 7. The push holds its
     write throughout, so the gate is redundant under the core.
   - The events a push's hooks hold for after its write live in process,
     keyed by the lease token, and only the transport collects them
     (`socket.PublishAfterWrite`). A receive-pack started under a lease
     anywhere else would leave them uncollected; none is.
   - The push held its write from before the pack upload until
     `receive-pack` exits, so a slow upload held up every other writer
     of the repo, for at most 30 seconds each before they got a 503.
     Measured 2026-11-09: a writer arriving a quarter into a 16 MiB push
     at 1 MiB/s waited 12.9 s. Built the same day (R2693): the push reads
     the client's upload into a file before it takes the lease (up to 256
     MiB), and the same writer waits 8 ms. The lease still covers
     receive-pack's checks, the commit step's re-pack and upload, and
     post-receive (0.3 to 0.9 s for 1 to 16 MiB with the bucket on local
     disk); known limit 2's plan takes the upload out too
     ([the lease hold](2026-10-24-storage-performance.md#the-lease-hold)).

   Rollback once the core takes writes. Every write under the core goes
   to the truth alone, so the volume falls behind from the first one, and
   the two settings that go back behave very differently:
   - `GITSTACK_STORAGE=shadow` after core writes is destructive. The
     shadow treats the volume as the truth, finds the stale volume and
     the newer rows different, and copies the volume over them: every
     ref the core moved goes back, with no warning.
   - `GITSTACK_STORAGE=off` is the only safe immediate fallback. It
     serves the stale volume, so the writes made under the core are
     missing from what clients see, but the truth is left untouched, and
     the core can be switched on again over it.
   - The lossless way back, built 2026-11-08 (below): `gitstack-server
     storage restore-volume` run in maintenance mode, which rebuilds each
     repo from the truth into its volume folder (`repocache.Rebuild`),
     then the shadow, which then finds nothing to copy.

   The switch-on procedure must run the shadow's checks to zero
   difference immediately before flipping (`gsadmin storage check` and a
   copy of every repo, then confirm nothing is queued or differs). A repo
   created or written after the shadow's last copy has no row, or old
   rows, in the truth; under the core it reads as not found, or as it was
   at that copy.

   A `GITSTACK_STORAGE=core` that cannot start stops the server. On
   Railway the volume's old container has already stopped when the new
   one starts, so a bad core setting crash-loops the service. The gate is
   `check-config`, which `mage deploy` runs with production's variables
   before every deploy and which fails on such a setting.

   Built 2026-11-08, the core sandbox mode and its end-to-end run, the
   precondition that was listed here:
   - `mage sandbox up --core` runs the switch-on procedure on the
     sandbox: up in shadow mode, `gsadmin storage copy` of every repo,
     every repo matching with nothing queued, `gsadmin storage check`,
     then a restart under `GITSTACK_STORAGE=core`; a sandbox that does
     not reach zero difference stays in shadow mode. Once the core has
     run, `--storage` is refused (the shadow would copy the stale volume
     over the truth), `--no-storage` serves the stale volume with a
     warning, and `--core` goes back to the truth with no copy.
   - `mage storage e2e --core` (`TestStorageCoreE2E`) runs a real server
     through the same switch from a shadow holding repos, reviews, a land
     and an import, checks every repo reads the same under the core, then
     takes every kind of write under it (push, new branch, force push,
     branch delete, a review stack with an amend, a land and a stacked
     land, repo create, import and pull, repo delete) and checks after
     each that the ref rows equal what the server serves and that a
     rebuild from the truth alone matches. It wipes every cache and a
     repo's volume folder, kills the server mid-push before and after
     receive-pack's commit and mid-land before and after the truth took
     main, stops its MinIO (cached reads work, a push fails with the
     upload's refusal on the sideband and moves nothing), races two
     pushes to one branch (the compare-and-swap refuses the loser), and
     runs a second server over the same truth (a push to it waits for
     the first's lease, gets a 503 once the wait passes 30 seconds, and a
     stale one is refused). The crashes use the core's crash drill:
     `GITSTACK_STORAGE_STALL_AFTER_UPLOAD` and
     `GITSTACK_STORAGE_STALL_AFTER_COMMIT`, dev auth only, hold each
     commit step before or after its Postgres transaction.
   - What it found, fixed: the commit step's hook dialed the hook socket
     by its full path, so on a path past macOS's 103 bytes every ref
     change under the core was refused (`unixsock.Dial` now, as the push
     hooks); the review catch-up job read each repo's refs from the
     volume, so under the core it missed every unrecorded push, failed
     every minute on repos with no volume folder and pruned push rows
     against stale manifests (it reads through `readRepo` now); and under
     the core `gsadmin storage status` said "storage shadow: off" and the
     storage commands said to start the shadow, the destructive switch
     after core writes (the status now reports mode `core`, the commands
     refuse with `storage_core`, and gsadmin warns off the shadow).
   - Found driving the sandbox, fixed: the server served its hook socket
     only once the ready gate opened, so the boot work behind the gate
     (the demo seed, land and import recovery) ran git whose hook calls,
     the hook log's records and the core's commit steps, went unanswered:
     each hook-log call waited out its 2 second timeout, and a fresh
     `mage sandbox up --storage` took two minutes and failed its 30
     second health wait. The socket is now served before the gate, with
     the push hooks, which read the app database, held behind it.
   - What it shows still open: the two servers differ by their data
     dirs' holder ids, not `RAILWAY_REPLICA_ID`, since a server with dev
     auth refuses Railway's variables; and under the core the volume's
     layout migration still walks the volume at every start and warns of
     each repo it has no folder for (the volume's own jobs, built below).

   Built 2026-11-08 (R2646, R2647, R2649, R2651 to R2653, R2661, not landed),
   cache eviction and the volume's jobs off under the core, two of the
   preconditions that were listed below:
   - The budget is `GITSTACK_STORAGE_CACHE_BUDGET`, a size or a share of
     the scratch disk, half when unset: the other half is room for the
     checks' rebuilds and compaction, which wait for twice a repo's live
     packs plus 256 MiB free, so a repo up to about a quarter of the disk
     can always be checked. Zero or a value it cannot read stops the core,
     and `check-config` fails it. Production sets a size: on Railway the
     scratch path's reported size can be the host's disk, so a share
     warns in `check-config` and at the core's start.
   - `Manager.EvictJob` measures the caches every 5 minutes and at start
     and evicts idle ones, least recently used first, down to the budget;
     a sync about to download packs past the budget evicts idle caches
     first (`makeRoom`), and goes ahead even when it cannot get under. A
     fill bigger than the whole budget evicts nothing, and once a fill's
     pass found every other cache in use, later fills skip the walk while
     the caches stay over the budget, until the job's next pass.
     Idleness is the in-use count and the writer, both counted under the
     manager's lock that the eviction's rename holds, so no read or write
     can start in a cache being evicted; a race test runs eviction flat
     out against writes and reads. What it found, fixed: a pass failed as
     a whole when a folder went during it (a `Drop`, a purge, or a second
     pass, which nothing kept from running beside the first), and one
     cache it could not measure stopped all eviction. Passes now run one
     at a time and pass over such a folder.
   - Under the core `git gc` and its temporary-pack sweep, the volume's
     scratch sweep, the layout migration (which warned at every start of
     each repo with no volume folder) and the boot hook backfill do not
     run. Compaction replaces gc, and `Manager.ScratchJob` replaces the
     scratch sweeps: it removes the quarantine and `tmp_*` files a killed
     git left in an idle cache.
   - server_health carries `storage_cache_bytes`, `_budget_bytes`,
     `_used_pct`, `_repos`, `_evictions_*` and `_evicted_bytes_*`.
   - `mage storage e2e --core` checks that no volume job runs or warns
     after alpha's volume folder is wiped, then restarts with a 1 KiB
     budget: idle caches are evicted, every repo reads as before, and a
     clone and a push of an evicted repo refill it from the truth.

   Built 2026-11-08, the lossless way back, another precondition that
   was listed below (docs/operations/storage.md, "Going back", then
   storage-shadow.md):
   - `gitstack-server storage restore-volume`
     (`gitserver/local/volumerestore`) plans every repo the truth, the
     volume or the app knows: create (the truth has it, the volume has no
     folder), rebuild (the folder differs, or cannot be read), remove
     (deleted in the truth, or purged since), matches, keep (a folder the
     truth never stored) and refuse (the app lists a repo the truth
     deleted, or one neither has). It is a dry run unless `--yes`. A
     create or rebuild builds the repo with `repocache.Rebuild` beside
     the old folder (`<id>.git.restore-new`), carries over the old
     folder's config, description, hooks and info files, installs the
     hook stubs, checks the result against the truth's rows and default
     branch, swaps it in (the old folder becomes `<id>.git.restore-old`),
     checks it again in place, and removes the old folder only then. The
     next run undoes or finishes a swap a stopped one left half done.
     The run ends by reading the whole volume against the truth again.
   - It never drops writes the truth never saw unasked: a volume served
     under `GITSTACK_STORAGE=off` after core writes may take pushes of
     its own, and a ref the volume moved looks like one the core moved.
     A ref with no row and no tombstone refuses the repo in the plan, and
     a ref whose commit the rebuild lacks (`git cat-file`) fails its
     restore before the swap; `--discard-volume-writes` restores both
     from the truth. The plan cannot check commits cheaply (the truth's
     objects are in the bucket), so a moved ref shows as `rebuild` there
     and is refused at the restore.
   - It is a `gitstack-server` subcommand, not gsadmin and an endpoint as
     first planned: it writes the data volume, which only the server's
     container has; maintenance mode serves no endpoint and opens no
     database; and the production image holds only `gitstack-server`
     and `gs`. Like `gitstack-server reviews raise-counters` it runs over
     `railway ssh` in maintenance mode, and its gates are the instance
     lock (no server serves the volume) and no live write lease (no
     server elsewhere writes the truth). Without `--yes` it runs beside
     a serving server as a preview.
   - `mage sandbox up --storage` after the core runs it with the server
     stopped, clears the record that the core ran, starts the shadow and
     checks it to zero difference; a failed restore keeps the record. The
     core's end-to-end run deletes a shadow-era repo under the core, then
     runs the way back: the restore refused beside the server, its dry
     run, the restore, the shadow over the restored volume (every repo
     matching, nothing copied, every core write served from the volume),
     a push under the shadow and the core again.
   - The shadow refuses to undo the core (`repocache.ErrTruthAhead`),
     production's stand-in for the sandbox's record that the core ran:
     a copy that would overwrite or delete a ref whose row a writer other
     than a copy changed after the last copy fails, changing nothing,
     unless `CopyOptions.Force`. Each copy's commit records its version
     as `repo_shadow.copied_version` in the same transaction
     (`CommitRequest.Copy`), and a ref row past it
     (`refstore.ChangedSinceCopy`) was written by the core. Comparing the
     repo's version with `copied_version` alone would refuse after a copy
     that died between its pack registration (which bumps the version)
     and its record, and asking whether the truth's target is on the
     volume would refuse after a force push whose dropped commits gc
     pruned, and miss a core delete or a branch made at an old commit; a
     row's version is neither. `restore-volume` records what it restores
     as copied.
   - Left as it is: a push whose post-receive work the core had not
     replayed gets a note in the plan, since neither the volume nor the
     shadow runs that work; the runbook says to wait for the replay
     first.

   Built 2026-11-08 (R2668 to R2675, not landed), the admin views, the
   health reading and the alerts under the core, and the reviews repair
   under the core, two of the preconditions that were listed below:
   - The storage node hands out the core's operator view
     (`shadow.OpenCore`) as the server's `gitserver.Storage`: the
     shadow's views with no copy queue, reconcile pass or hook log,
     reading the truth alone. A repo is `matching` when the truth holds
     it and no check failure stands, `behind` while pushes wait for their
     replay, `mismatched` while a check failure stands or when the app
     and the truth disagree on whether it exists (the truth has no row,
     or marks deleted a repo the app lists), and `deleted` once marked
     so and gone from the app. `gsadmin storage status` adds the core's
     lease holder, the leases, the pending-push replays, this server's
     caches and each scheduled job's last run; `check` runs the integrity check from the
     truth alone and records a failure as the core's own 15-minute and
     daily jobs do; `explain` lists a repo's pending pushes; `doctor`
     checks the replays, the caches and the lease holder beside the
     shadow's shared invariants; `history`, `maintain`, the delete
     switches and `bind` work over the truth. `copy` has no meaning
     under the core and refuses with 409 `storage_core`. The console's
     `/admin/storage` pages read the same view. Shadow and off keep
     their responses: the new fields are empty in shadow mode.
   - The server_health reading under the core carries `storage_mode` =
     `core`, the readings it shares with the shadow (down, the link, the
     pause, `storage_mismatched_repos`, `storage_check_oldest_seconds`),
     the pending pushes past the replay's delay
     (`storage_replays_waiting`, `_replay_repos`,
     `_replay_oldest_seconds`) and `storage_leases_held`, and none of the
     shadow's queue, copy, reconcile or hook-log properties. A shadow-era
     after-copy difference does not count there (nothing copies, so it
     would stand for good; the switch-on reads and clears them). A check
     failure raises `mismatch` and a push left 15 minutes without its
     replay raises the new `replays_stuck`; the existing "Storage: alarm"
     alert covers both unchanged, and "Storage: shadow not reporting"
     counts the core's events unchanged and is to be renamed "Storage:
     not reporting" at the switch (docs/operations/storage.md, then
     storage-shadow.md, "The PostHog alerts").
   - `gitstack-server reviews raise-counters` (the reviews repair) under
     the core installs the core in its own process
     (`storagenode.InstallForTool`): the server's caches, a hooks folder
     and hook socket of its own serving the commit step, a holder of the
     data dir's id with `-tool`, and none of the core's jobs. Each repo
     is read in its cache synced to the truth under its lease, never
     from the volume.
   - `mage storage e2e --core` checks the views answer for every repo,
     takes a pack out of the bucket (the check fails and the next
     server_health event, to a fake PostHog, carries `mismatch`, which
     clears once the pack is back), and runs raise-counters with the
     server stopped over a repo with no volume folder.

   Preconditions of switching the core on in production, still open:
   - Postgres high availability, as before.
   - Step 5.5's budgets for pushes and lands, which the core does not
     meet yet; the reads' budgets are met (2026-11-09,
     [the core against the budgets](2026-10-24-storage-performance.md#the-core-against-the-budgets-2026-11-09)).
     The cheapest fixes are sized there: the commit step's hook stub as
     a `curl` call, the push's advertise without the lease, and the
     commit's transaction in fewer round trips. A budget for the first
     request on an empty cache (proposed 1.5 s) and the bucket's real
     latency from Railway are to be set and measured.
   - The bucket's provider checklist in [Deletion safety](#deletion-safety).

   Needed by step 6.

## Rejected

- **An MCP server in step 1:** agents with a shell already use `gs` and
  its skill, so an MCP server would be a second interface to maintain for
  the same routes. It comes back when a shell-less agent needs it.
- **Spanner, FoundationDB, DynamoDB, CockroachDB:** built for scale this
  load does not have (a few writes a second), and Spanner and DynamoDB
  sit outside Railway on one cloud. Postgres-compatible distributed
  databases (CockroachDB, YugabyteDB, Spanner's Postgres dialect) are the
  upgrade path if Postgres is ever the limit: only `refstore` knows the
  ref tables and the app's queries are ordinary SQL.
- **Merge lands:** they break linear history and nothing needs them;
  squash and rebase lands cover every case.
- **A merge queue by default:** it keeps the base branch green but makes
  every land wait for CI. Land first and revert on red is faster, and the
  queue stays possible as `on_red = "test_first"` later.
- **Leaving git's object format** (a Scion- or Mononoke-style changeset
  model): needs a translation layer to keep GitHub mirroring and git
  clients working. That pays off at Meta's size, not ours.
- **Replacing git's programs in v1:** the push and fetch protocol, pack
  building and three-way merge would all be rewritten in Go, and merge is
  where subtle corruption hides. The encapsulation above keeps this open
  for later, one engine at a time.
- **Shared filesystem** (NFS, EFS, JuiceFS): rejected again for the
  scale-out doc's reason. Git on a network filesystem gives durability,
  not safe concurrent writes.
- **Sharded git servers** (the scale-out doc's waves 3 to 5): keeps a
  volume per shard and adds placement and repo moves.
- **Postgres advisory locks for leases:** no fencing (see Leases).
