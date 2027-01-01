# Cloud storage: a teaching guide

How GitStack stores repos: objects in a bucket, refs in Postgres, and
servers that keep only caches. It is written for someone new to the
system. Read the diagrams first; the text explains them.

To run the storage, read the [runbook](../../operations/storage.md). For
why it is built this way and how it got here, read
[the design](../../design/2026-10-17-cloud-storage.md) and
[no volume](../../design/2026-11-15-no-volume.md).

## Read this first: the 10-minute version

1. [The mental model](#1-the-mental-model) (3 minutes)
2. [The rules](#4-the-rules) (4 minutes)
3. [Leases and fencing](#6-leases-and-fencing) (3 minutes)

Then pick sections as you need them, and do the
[labs](#12-hands-on-labs). When something is wrong, start at the
[debugging playbook](#14-debugging-playbook).

## Contents

1. [The mental model](#1-the-mental-model)
2. [Setup and topology](#2-setup-and-topology)
3. [Table structure](#3-table-structure)
4. [The rules](#4-the-rules)
5. [Request flows](#5-request-flows)
6. [Leases and fencing](#6-leases-and-fencing)
7. [The cache](#7-the-cache)
8. [Background jobs](#8-background-jobs)
9. [Deletion safety](#9-deletion-safety)
10. [Failure modes](#10-failure-modes)
11. [Where is the code](#11-where-is-the-code)
12. [Hands-on labs](#12-hands-on-labs)
13. [Glossary](#13-glossary)
14. [Debugging playbook](#14-debugging-playbook)

---

## 1. The mental model

**TL;DR.** Git's data is two kinds of thing. Objects never change, so
they go in a bucket as pack files. Refs change, so each is a row in
Postgres. Those two together are the truth. A server keeps a local git
repo for each repo it serves, but only as a cache it can throw away.

### Why split git this way

Git stores four things:

| Thing | Changes? | Where it goes |
|---|---|---|
| Blob (file contents) | Never: named by its hash | Bucket, inside packs |
| Tree (folder listing) | Never | Bucket, inside packs |
| Commit | Never | Bucket, inside packs |
| Ref (a name pointing at a hash) | Yes | Postgres, one row each |

Things that never change are safe to copy and cache: a cached object is
right forever. Only "where does `refs/heads/main` point" can go stale. So
the hard problem shrinks to keeping one small table of names correct, and
Postgres is very good at that.

GitStack's own refs split the same way: a stack's manifest and the pin of
each patchset are refs, so they are rows too. Review records, comments and
approvals are not git data. They have
[their own tables](../../design/2026-10-20-review-data-in-postgres.md) in
the same Postgres.

### What each part does

| Part | Holds | If you lose it |
|---|---|---|
| Postgres | The refs, which pack files each repo has, and who may write | Restore it. Every read and write fails until then. |
| The bucket | The pack files, each written once and never changed | Restore the files. The integrity checks notice a missing one. |
| A server's cache | A bare git repo per repo, brought up to date before each use | Nothing. The next request fills it again. |

Git itself never learns about any of this. A push, a clone or a land runs
ordinary git commands in the cache. A read first brings the cache up to
the truth. A write goes further: just before git moves a ref, a hook
uploads the new objects and changes the row in Postgres. If either fails,
git does not move the ref.

This buys three things. Any server can serve any repo, a deploy can start
the new server before it stops the old one, and losing a machine loses no
data.

---

## 2. Setup and topology

**TL;DR.** A server needs three things: a Postgres
(`GITSTACK_DATABASE_URL`), a store for packs (`GITSTACK_OBJSTORE`: a
folder or an S3 bucket) and some local disk for caches
(`GITSTACK_STORAGE_SCRATCH`). The same binary runs everywhere; only the
settings differ.

| Where | Postgres | Pack store |
|---|---|---|
| Sandbox | A database per worktree on the `gitstack-pg` container | A prefix per worktree in a MinIO bucket |
| Self-host | The compose file's Postgres | A folder, `file:///data/objects` |
| Production | Railway Postgres | A Tigris bucket |

### Local

![Local setup](diagrams/02-local-setup.svg)

*Figure 1. The laptop: worktree sandbox on the left, Colima containers on
the right. ([source](diagrams/02-local-setup.excalidraw))*

| Piece | What it is | Command |
|---|---|---|
| Colima | The docker VM. Must be running. | `colima start` |
| `gitstack-pg` | `postgres:17` on 127.0.0.1:5432, data in volume `gitstack-pg-data`, user and password `gitstack` | `mage db up` / `down` / `reset` |
| `gitstack-minio` | `bitnamilegacy/minio:2025.4.22` on 127.0.0.1:9000, volume `gitstack-minio-data`, user `gitstack`, password `gitstack-secret` | `mage minio up` / `down` / `reset` |
| Sandbox | A whole GitStack for this worktree | `mage sandbox up` |
| Scripted run | Its own server, own database, own MinIO container | `mage storage e2e` |

Every worktree shares the two containers, so a `reset` of either wipes
every sandbox. What `mage sandbox up` makes for this worktree alone
(`magefiles/storage.go`):

- A database `gitstack_sandbox_<port>` on `gitstack-pg`. It holds the
  storage tables, the app tables and the review data.
- A prefix `sandbox-<port>/` in the bucket `gitstack-sandbox`.
- The storage lines in `dev/sandbox/server/sandbox.env`.
- `./dev/sandbox/gsadmin`: gsadmin as the site admin `ops`, with the
  storage variables set (`gsadmin storage rebuild` needs them).
- The link between the bucket prefix and the database, by running
  `gsadmin storage bind`. [Section 9](#9-deletion-safety) says why that
  exists.

`mage sandbox destroy` drops the database and the prefix.

### The scratch folder

Everything a server keeps on its own disk is under
`GITSTACK_STORAGE_SCRATCH` (default `<temp>/gitstack-storage`; the
sandbox's is `dev/sandbox/server/storage-scratch`): the caches
(`core/cache/`), the hooks folder, uploads on their way, check rebuilds,
the server's lease holder id (`core/holder`) and its instance lock
(`core/gitstack-server.lock`). All of it can be deleted while the server
is stopped. The runbook lists
[every path](../../operations/storage.md#the-scratch-folder).

Eviction keeps the caches within `GITSTACK_STORAGE_CACHE_BUDGET`, half the
disk by default.

### Two servers at once

A deploy runs the old and the new server side by side for a few minutes,
over the same Postgres and bucket. Nothing special happens in the storage:
the lease ([section 6](#6-leases-and-fencing)) lets one of them write a
repo at a time, and each syncs its own caches.

---

## 3. Table structure

**TL;DR.** `repo_state` is the hub: one row per repo with its version,
default branch, write lease and swap counter. `repo_refs` and `repo_packs`
are the truth. Every other table says what a job may delete, or records
work left to do or a check's result.

![The storage tables](diagrams/04-tables.svg)

*Figure 2. The storage tables and the bucket layout.
([source](diagrams/04-tables.excalidraw))*

The tables are made by `internal/storage/refstore/migrations/`, and only
the `refstore` package touches them. They share a database with the app
tables, so goose keeps their version in a table of its own,
`refstore_goose_version`.

### The core three

**`repo_state`**. One row per repo. A row means "this database knows this
repo".

| Column | Meaning |
|---|---|
| `repo_id` (PK) | The app's `repos.id`, a ULID. Never reused. |
| `version` | Bumped by every `Commit` that changes something, and by `SetDefaultBranch`. The cache's sync key. |
| `default_branch` | What `HEAD` names. `HEAD` is never a row in `repo_refs`. |
| `tombstone_horizon` | Caches older than this cannot sync incrementally; they read everything. |
| `deleted_at` | Soft delete. Reads and writes refuse; the purge removes the repo 45 days on. |
| `lease_holder`, `lease_epoch`, `lease_expires` | The write lease. There is no separate leases table. |
| `swaps` | Bumped by every compaction swap. Checks and the tombstone cleanup compare it. |

**`repo_refs`**. PK `(repo_id, name)`; `name` must start with `refs/`.

| Column | Meaning |
|---|---|
| `target` | The object id. **NULL means a tombstone**: the ref was deleted at `version`. |
| `version` | The repo version that last set this row. Index `(repo_id, version)` makes "what changed since V" cheap. |
| `changed` | `clock_timestamp()` at `Commit`, under the row lock. The tombstone cleanup ages by it. |

Why tombstones: a cache at version 10 asks "what changed after 10?". A
deleted ref must appear in that answer, so the delete leaves a row.

The table keeps only each ref's current value. No table keeps a ref's
history, so `gsadmin storage history` says what it cannot show.

**`repo_packs`**. PK `(repo_id, file)`.

| Column | Meaning |
|---|---|
| `file` | `<pack sha1>-<ulid>`. The bucket holds `.pack` and `.idx` under it. |
| `seq` | The repo version that added it. A cache at V needs packs with `seq > V`. |
| `bytes`, `objects`, `added` | Size, count, and when (compaction only merges packs older than an hour). |
| `replaced_by` | Set by compaction: the pack that now holds these objects. NULL = live. |
| `replaced_at`, `replaced_swap` | When, and which swap (value of `repo_state.swaps`). |

### Tables that make deletes safe

| Table | Row means | Written by | Read by |
|---|---|---|---|
| `repo_pack_uploads` | "An upload of this file started and has not committed" | `BeginUpload`, before the first byte | The orphan sweep: its work list (`OldUploads`) |
| `repo_pack_sweeps` | "The sweep claimed this file; no row may ever name it" | `ClaimOrphans` | `Commit` and the compaction swap refuse such a file |
| `repo_purged` | "The purge removed this repo id"; `files_deleted_at` once its files are gone too | `Purge`, in the same transaction that deletes its rows; `PurgeFinished` | The purge pass (finishes a purge whose files are not all gone); `CreateRepo` refuses the id |
| `storage_binding` | "This database, with this cluster system identifier and name, owns the bucket with this id" (at most one row) | `gsadmin storage bind`; the server itself for a new folder store | Every deleting job, via `VerifyBinding`; the storage core's start, via `CheckLink` |
| `storage_guard` | The delete pause: who, when, why (one row) | `gsadmin storage pause-deletes` / `resume-deletes` | Every deleting job, right before it deletes |
| `storage_schedule` | When each daily job last ran: the bucket audit, the full check, the orphan sweep, the tombstone cleanup and the purge (one row each) | Each job's claim; `gsadmin storage check --full` over every stored repo | The same jobs, hourly; `gsadmin storage doctor` |

### Tables that record checks and unfinished work

| Table | Row means |
|---|---|
| `repo_checks` | The last passing integrity checks: `passed_version`, `passed_swaps`, `full_swaps`, plus `generation`, bumped by every failed check. |
| `repo_shadow` | The last **failed** integrity check of the repo: `check_kind` (`connectivity` or `full`), `check_error`, `check_failed_at`. The status and the `mismatch` alarm read it. The name, and an unused `copied_version` column, are left over from an older design. |
| `repo_ref_anomalies` | Something an operator must look at: a delete the truth took while git kept the ref (`delete-not-applied`), or a repo due for purge that was used after its delete (`used-after-delete`). An open row fails the integrity check. |
| `repo_push_pending` | A push whose refs committed but whose post-receive work is not done. It keeps the push's refs and who pushed, so another server can finish it. |

### The bucket

```
<prefix>/gitstack-binding                         the binding marker
<prefix>/repos/<repo_id>/packs/<sha1>-<ulid>.pack  a pack, written once
<prefix>/repos/<repo_id>/packs/<sha1>-<ulid>.idx   its index
```

- Every put sends `If-None-Match: *` (refuse to overwrite) and signs
  the body's SHA-256 (the bucket refuses damaged bytes).
  `internal/storage/objstore/s3.go` is a hand-written client with no SDK.
- The ULID makes every upload's name unique, even for identical bytes,
  so a retry never shares a file with an attempt the sweep may be
  deleting.
- `<sha1>` is the pack's own trailer checksum. A download is checked
  against it before git ever sees the file.
- The binding marker is a small JSON file with the same id and database
  identity as the `storage_binding` row.

---

## 4. The rules

**TL;DR.** Store objects before any row points at them; change refs in
exactly one function, as a compare-and-swap, fenced by a lease; never
let git tidy or delete on its own; never delete without a row that
proves it is safe.

| # | Rule | Why | Bug it prevents | Where |
|---|---|---|---|---|
| 1 | **Bucket + Postgres is the truth.** A cache is never the only copy. | Caches are disposable. | Losing a server loses a ref's objects. | The whole design |
| 2 | **Objects before refs.** Upload the pack, then commit the rows. | A crash at any point leaves old refs, or new refs with every object present. | A ref pointing at an object no one stored. | `CommitStep.prepared`, `Manager.Copy` |
| 3 | **One commit point.** Every ref change goes through `refstore.Commit`. | One place to get atomicity, CAS and fencing right. | A writer that skips the checks. | `TestOnlyCommitWritesRefRows` |
| 4 | **Every ref change is a compare-and-swap.** "Move A to B only if it is still A." No row counts as absent. | A stale cache can only cause a refusal. | A stale server overwriting a newer ref. | `pendingUpdates` in `commit.go` |
| 5 | **Writes hold the repo's lease, and `Commit` checks it** (holder, epoch, unexpired by Postgres's clock) in the same transaction. | One writer per repo; a paused server cannot commit after losing it. | Two servers interleaving writes; a zombie commit. | `lockFenced` |
| 6 | **The hook fails closed.** Under a lease, git runs the lease's hooks folder and nothing else; the hook refuses without a token, or from another repo. | A writer that forgot to take the lease fails loudly. | Ref moves the truth never hears about. | `hooksFor`, `WriteForHook`, `RunHook` |
| 7 | **Git never tidies on its own.** Every server git command gets `gc.auto=0`, `receive.autogc=false`, `maintenance.auto=false`; `gc`, `pack-refs`, `repack`, `maintenance` never run a hook. | `gc` and `pack-refs` send the hook a delete line for every loose ref they pack. | Housekeeping erasing every ref in Postgres. | `HousekeepingConfig`, `housekeepingCommands` |
| 8 | **Delete cap.** One git process may delete at most 50 refs under a lease unless the operation declared a bulk delete. | A second guard behind rule 7. | Something that slips past rule 7. | `DefaultDeleteCap` |
| 9 | **No object is deleted** except a purged repo's, a pack compaction fully copied into a newer one, or an upload that never committed, and none until it is 45 days old. | Deleting objects is where the dangerous race lives. | A push that saw an object, then cleanup deletes it. | [Section 9](#9-deletion-safety) |
| 10 | **Every download is checked.** Each pack is verified (SHA-1 trailer, index checksum) before use. | Bytes can rot or get cut. | Serving damaged objects. | `fetchPack` |
| 11 | **Deletes come from rows, never from a bucket listing**, and only from a bucket linked to this database. | The deleting jobs ask Postgres what files are for; a wrong database must not mean "delete everything". | A dev database wiping the production bucket. | [Section 9](#9-deletion-safety) |
| 12 | **Counters, not clocks, decide.** Checks and the tombstone cleanup compare `swaps` and `generation`; lease expiry is judged by Postgres's clock. | A clock that steps back must not make an old check look new. | Deleting a replaced pack before a check read its replacement. | `repo_checks` |

Two smaller rules worth knowing:

- **Idempotent lines.** A ref line whose ref already holds its new value
  is dropped as done. git 2.39 sends a packed ref's delete through the
  hook twice; the second call must not fail its CAS.
- **`$old` comes from the cache, not from git.** A forced update sends
  all zeros as the old value. The commit step reads the cache's current
  value instead, so even a forced push is a real CAS.

The git behaviors these rules lean on are pinned as tests in
`internal/gitbehavior`, so a git upgrade that changes them fails loudly.

---

## 5. Request flows

**TL;DR.** Every write ends in the same commit step: pack the new
objects, upload them, then one Postgres transaction. Every read starts
with one version check.

### 5a. A push

![Push sequence](diagrams/05-write-flow.svg)

*Figure 3. A push. Steps 5 to 13 repeat for every ref transaction git
makes. ([source](diagrams/05-write-flow.excalidraw))*

1. The client's POST reaches any server. The upload is written to the
   server's disk first (`core/spool/`), so a slow client holds no lock
   while its bytes arrive. A very large upload, or one that meets a nearly
   full disk, streams on into step 4 instead.
2. The server takes the repo's write lease (`BeginWrite`):
   `lease_epoch + 1`, expires in 30 s, renewed every 10 s in the
   background. Writes on the same server wait in a line in memory, so only
   the first asks Postgres. A push that waits longer than 30 s gets a 503.
3. It syncs its cache ([section 7](#7-the-cache)). If an earlier push of
   this repo never finished its post-receive work, that work is done now.
4. `git receive-pack` runs in the cache: quarantine, then pre-receive.
   Pre-receive checks each pushed ref against its row (`MovedRefs`), so a
   stale push gets git's normal per-ref refusal.
5. When git is about to move refs, it runs the `reference-transaction`
   hook in state `prepared`. The hook sends the ref lines, the lease token
   (`GITSTACK_LEASE_TOKEN`), the git command id and its git dir to the
   server's hook socket (`RunHook` to `CommitStep.ServeHTTP`).
6. The commit step drops names it does not store (anything outside
   `refs/`, plus `refs/worktree/`, `refs/rewritten/`, `refs/bisect/`),
   applies the delete cap, and reads `$old` from the cache.
7. Only when step 8 fails: read every stored target from Postgres, to tell
   a bad push from a cache that is behind.
8. `git rev-list --objects <new> ^<known>` lists what the bucket lacks,
   and `pack-objects` packs it. `<known>` is the cache's branches and tags
   and the moved refs' old values: all of it is in the bucket already. If
   an object is missing, rev-list fails and the write is refused, so this
   doubles as a connectivity check.
9. `BeginUpload` records the upload before the first byte.
10. Put `.pack` and `.idx`, side by side.
11. `refstore.Commit`, one transaction: lock the `repo_state` row
    (`FOR UPDATE`), check the lease (fencing), check each ref's CAS, bump
    `version`, upsert the refs, insert the `repo_packs` row, delete the
    upload record, and for receive-pack insert a `repo_push_pending` row.
12. The hook exits 0. On any refusal it answers 409 and git aborts with
    `fatal: ref updates aborted by hook`. `Write.Refusal` and
    `Write.Explain` say why (ref moved, lease lost, object missing, ...).
13. git moves the cache's refs and runs the hook again as `committed`.
    The cache's version advances only if the new version is exactly one
    more; otherwise the cache is marked dirty.
14. Post-receive records the reviews and updates more refs, each through 5
    to 13. When it finishes, the push's pending row is deleted.
15. `End` releases the lease. 16. The client gets its answer.

**A lost answer at step 11.** If the connection drops during the COMMIT,
the server does not guess. It reads the outcome back
(`refstore.Outcome`) until Postgres answers or the lease's 30 s run out.
After that the refusal is `outcome unknown`, and nothing retries it.

**A crash between steps 11 and 14** leaves Postgres moved and the work
after it undone. The client may see an error for a write that happened.
The cache is dirty, so its next sync rereads it. The pending row stays, and
the repo's next write or the `storage-replay-pushes` job (every minute)
does the push's post-receive work.

### 5b. A land

![Land flow](diagrams/06-land-flow.svg)

*Figure 4. A land's writes and its crash recovery.
([source](diagrams/06-land-flow.excalidraw))*

A land moves a branch and updates several review records, and must do both
or neither. The branch move is one commit step; the records are rows that
transaction does not cover. So `landing.CommitLandPushing` first writes a
**journal** that says what it is about to do. Then it pins the restacked
patchsets, pushes to the GitHub mirror if there is one, and does **the CAS
on the base branch, the moment the land happens**. Last, one Postgres
transaction applies the review records and deletes the journal.

If the server dies anywhere in there, `ReconcilePending` finds the journal
and looks at the base branch. If the base holds the land, it applies the
records. If not, it discards the journal, unless the land had already
turned to the mirror push: GitHub may have the commits, so the land is
finished.

### 5c. A read or clone: sync by version

![Read and sync flow](diagrams/07-read-sync.svg)

*Figure 5. How a read brings its cache up to date.
([source](diagrams/07-read-sync.excalidraw))*

The common case is one indexed read: `repo_state.version` equals the
version in the cache's `gitstack-cache` file, the cache is clean, and
the read proceeds. Otherwise the cache catches up from one snapshot of
Postgres, as [section 7](#7-the-cache) describes.

**The promise.** A read sees every write that committed before the read
arrived. Within that rule, checks are shared: reads that waited on the
same sync use its result, and the reads of one request share one check.

**A missing object.** If `upload-pack` reports an object the cache should
have, the cache is marked stale and synced in full, and the read runs once
more, unless part of the answer already went to the client.

### 5d. Cold fill on a new server

![Cold fill](diagrams/08-cold-fill.svg)

*Figure 6. A server's first use of a repo, and eviction.
([source](diagrams/08-cold-fill.excalidraw))*

No state file means cold: `git init --bare`, then every live pack and
every live ref. A repo with no row, or one marked deleted, is refused and
its cache dropped.

---

## 6. Leases and fencing

**TL;DR.** A lease is three columns on `repo_state`: holder, epoch,
expiry. Taking it bumps the epoch. Every write checks holder + epoch +
"unexpired by Postgres's clock" inside its own transaction, so a server
that lost its lease cannot write, even if it does not know yet.

![Lease timeline](diagrams/10-lease-timeline.svg)

*Figure 7. Server A stalls and loses the lease; B takes it with a
higher epoch; A's late write is refused.
([source](diagrams/10-lease-timeline.excalidraw))*

| Operation | What it does in SQL | Code |
|---|---|---|
| Acquire | Sets holder, `lease_epoch + 1` and an expiry 30 s on, only where the repo is not deleted and the lease is free or expired | `AcquireLease` |
| Renew | Same holder and epoch, and still unexpired: extends by 30 s | `RenewLease` |
| Release | Clears holder and expiry when holder and epoch still match | `ReleaseLease` |
| Fence | Inside every write: `SELECT ... FOR UPDATE`, then compare | `lockFenced` |

How the holder's side behaves (`internal/storage/repocache/lease.go`):

- A held lease is retried with jittered backoff, 5 ms doubling to 250 ms.
- Renewal runs every 10 s. One refused as lost marks the hold lost. One
  that just fails (network) retries every 2.5 s.
- `hold.Err()` reports lost once 30 s have passed since the last good
  renewal was **sent**. So the server gives up early, never late.
- Losing a lease never cancels work mid-commit. The next git command fails
  to start, and the fence refuses any commit.
- A late renewal never revives a lease.

**Two outcomes people mix up:**

- **Lost** (A's own view): A's renewals stopped or were refused. A stops
  at its next git command.
- **Taken** (the row's view): after expiry, B's acquire bumped the epoch.
  Nothing can take a live lease. A's commits now fail the fence with
  `ErrLeaseLost`.

**Hooks and the lease.** Pre-receive, post-receive and the commit step run
inside an operation that already holds the lease. Git passes them the
lease token in their environment, and they rejoin that write instead of
taking the lease again.

**Restart.** A server's lease name is the id in its scratch folder
(`core/holder`, `<hostname>-<random>`) plus its deployment (on Railway) or
the machine's boot id. At start it frees every lease under its own name,
so a write its dead process left does not wait out the 30 s. A new
deployment has another name, so it never frees the old one's leases while
that one drains. This is safe because the instance lock allows one live
server per scratch folder. Never copy `holder` to another server.

**Why not Postgres advisory locks:** they belong to a connection, so a
dropped connection frees the lock without the holder knowing, and they
give no epoch to fence with.

---

## 7. The cache

**TL;DR.** A cache is a bare repo plus a tiny state file. Sync makes it
match one Postgres snapshot. If anything is uncertain, the cache marks
itself dirty and its next sync rereads everything. Being wrong costs
time, never correctness.

**What it holds:** `core/cache/<repo id>.git`, a bare repo with the live
packs and refs, and in it `gitstack-cache`, which says
`{"version":V,"dirty":false,"packs":[...]}`.

**A sync**, precisely (`syncLocked` and `syncFrom` in
`internal/storage/repocache/repocache.go`):

1. One indexed read of `repo_state`. Clean, equal version, nothing in
   flight: done.
2. Otherwise a `REPEATABLE READ`, read-only snapshot, so everything read
   is from one moment: `PacksSince(V)` (packs with `seq > V`, each
   replaced pack swapped for the live one that took its objects) and
   `RefsSince(V)` (tombstones included).
3. Everything instead (`LivePacks` and `LiveRefs`, and cache refs with no
   row deleted) when the cache is cold, dirty, older than
   `tombstone_horizon`, or newer than the truth (a restored database).
4. Packs download to temporary names and are verified. `.pack` moves in
   before `.idx`, because git ignores a pack until its index exists.
5. Refs apply in one `update-ref --stdin` transaction, hooks off. When a
   delete and a create clash by name (`refs/heads/a` and
   `refs/heads/a/b`), git needs two: deletes first. A cold cache writes a
   packed-refs file instead.
6. `HEAD` is set, then the state file is written.

If an incremental sync cannot apply, it runs again as a full one.

**Syncs and writers.** Syncs of one repo on one server run one at a
time. While this server's write holds a cache, reads skip syncing it (the
writer synced at the start and keeps it current). A writer whose lease
is lost stops counting as the writer.

![Cache version state machine](diagrams/13-cache-version.svg)

*Figure 8. How a cache's version moves during a write.
([source](diagrams/13-cache-version.excalidraw))*

**The dirty mark** is written to the state file before the commit step
answers git, so a server that dies mid-write leaves a cache its successor
rereads. Things that mark dirty: a commit whose `committed` callback never
comes, an `aborted` after Postgres committed, a version gap, a CAS
refusal, and refs that did not land as committed.

**Eviction.** `Evict` runs every 5 minutes and deletes idle caches, least
recently used first, until they fit the budget. A cache in use, by a long
clone or a write, is never touched. A fill that would pass the budget
evicts first. The budget is a target: a fill goes ahead even when every
other cache is busy.

**When it is wrong:**

| Wrong how | What catches it | Result |
|---|---|---|
| Behind the truth | Version check on the next sync | Incremental sync |
| Holds a ref with no row | CAS refusal (marks stale) or full sync | Ref deleted from the cache |
| Missing objects the truth has, seen by a read | git's error, in `Recover` | Full sync, and the read runs once more |
| Missing objects the truth has, under a live lease | `whyMissing` in the commit step | `ErrInconsistent` (a fault, not retried) |
| Damaged pack bytes | Checksums on download | `ErrDamagedPack`, never placed |
| The truth took a delete and git kept the ref | `landed` check after `committed` | A `repo_ref_anomalies` row, logged at error level with the old value; the check fails until it is resolved. The truth is never patched from a cache. |

---

## 8. Background jobs

**TL;DR.** Compaction merges small packs. Three jobs delete: the orphan
sweep (uploads that never committed), the tombstone cleanup (old
tombstones and replaced packs) and the purge (deleted repos). They work
from rows only and wait 45 days before they delete a file. The integrity
checks rebuild repos from the truth. A daily audit lists the bucket and
only reports.

![Life of a pack file](diagrams/11-pack-lifecycle.svg)

*Figure 9. Every state a pack file passes through.
([source](diagrams/11-pack-lifecycle.excalidraw))*

| Job | When | What it does | Code |
|---|---|---|---|
| Compaction | Hourly | Merge packs; tiered | `Manager.Compact`, `refstore.ReplacePacks` |
| Orphan sweep | Daily | Delete uploads that never committed, 45 days old, from their upload records | `SweepOrphans`, `ClaimOrphans` |
| Tombstone cleanup | Daily | Drop ref tombstones older than 7 days; delete replaced packs 45 days after their swap, once covered | `CleanTombstones` |
| Purge | Daily | Remove repos deleted 45 days ago; finish purges that died midway | `Manager.Purge`, `refstore.Purge` |
| Audit | Daily | List the whole bucket and log the files no row names; deletes nothing | `Audit`, `Manager.AuditJob` |
| Connectivity check | 15 min | Rebuild each due repo, `git fsck --connectivity-only` | `Checker.CheckWritten` |
| Full check | Daily | Rebuild every repo, `git fsck --full` | `Checker.CheckAll` |
| Replay | 1 min | Do the post-receive work of pushes that died before it | `Manager.ReplayPending` |
| Eviction | 5 min | Keep this server's caches within the budget | `Manager.Evict` |

The daily jobs look every hour whether a day has passed since their last
run, which `storage_schedule` keeps, so deploys do not reset their day.
Eviction runs on every server. The others run on one server at a time. The
runbook has [the full list](../../operations/storage.md#the-jobs) with job
names.

### Compaction

Every write adds a small pack. Compaction is **tiered** so the bucket
does not hold a fresh copy of the whole repo every hour:

- The biggest live pack is the base.
- The others fall into size tiers: under 256 KiB, then each tier 4x the
  one below. Four packs of one tier (each at least an hour old) merge
  into one.
- Only when the packs beside the base reach half its size are they all
  folded into it (the "fold"), and never into a base younger than an
  hour.

One run:

1. Plan, with no lock.
2. Download the chosen packs into a scratch repo and verify each.
3. List every object in their indexes and `pack-objects` exactly that
   union, unreachable objects included. This is copying, not garbage
   collection.
4. Run `git index-pack` on the result in an empty repo, which decodes
   every object, and require the same object list.
5. Record and upload it under a fresh name.
6. **Take the lease for the swap only.** `ReplacePacks` inserts the new
   row, marks the old ones `replaced_by`, and bumps `swaps`. It refuses
   unless every old pack is still live (`ErrPacksChanged`), or if the
   sweep claimed the upload.

The new pack's `seq` is the highest `seq` it replaces. That one trick
keeps caches right: a cache that lacks any old pack has a version below
that pack's `seq`, so it finds the new pack among "packs added since";
a cache that has all of them already holds every object. Compaction
changes no ref and no version.

### Orphan sweep

An upload whose commit never came leaves files no pack row lists. The
sweep never lists the bucket. It reads the upload records older than 45
days (`OldUploads`, by Postgres's clock) and, per repo, calls
`ClaimOrphans` under the repo's row lock: a recorded file that no pack
row (live or replaced) names is **claimed** into `repo_pack_sweeps`.
Only then does it delete the two files each claimed record names
(`.pack` and `.idx`), then the records. A file no record names is never
touched; the audit reports it.

The claim closes the race with a stalled writer: its late `Commit` sees
the claim and is refused (`ErrPackSwept`), and a retry uploads under a
fresh name.

### Tombstone cleanup

Refs: drop tombstones older than 7 days (by `changed`) and raise
`tombstone_horizon` to the newest version dropped. A ref tombstone is a
row, not a file, so it keeps this shorter age.

Packs: for each pack replaced more than 45 days ago, delete the two files
its row names and then the row. Two things must hold first. A full check
has passed on a snapshot that already showed the swap (`replaced_swap <=
repo_checks.full_swaps`), and the `replaced_by` chain ends at a live pack
whose files are present. The age covers any sync still reading the old
files.

### Purge

For a repo with `deleted_at` older than 45 days and no live lease:

1. List the repo's own prefix. A file newer than the delete means the repo
   was used after it, so the purge refuses and records an anomaly.
2. One transaction deletes all the repo's rows and inserts `repo_purged`.
3. Every file under `repos/<id>/` is deleted. That prefix listing is the
   one listing any delete follows: the rows that named the files are gone
   by then, `repo_purged` is the evidence, and repo ids are never reused.
4. `repo_purged.files_deleted_at` is set and the local cache dropped.

A purge that dies between its rows and its files leaves
`files_deleted_at` unset, and the next pass finishes it. `Restore` (clear
`deleted_at`) and `Purge` cannot both win: both take the row lock.

### Integrity checks

Each check rebuilds the repo in a throwaway bare repo from Postgres and
the bucket alone, never a cache. It checks that every live ref's target is
in a pack, runs fsck, and fails on any open anomaly. It also counts the
bucket files that no row names; they fail nothing.

| Check | When a repo is due | Runs |
|---|---|---|
| Every 15 min | Never passed, failed since, `version` moved, or `swaps` rose | `fsck --connectivity-only`, reusing packs it kept from the last check when the bucket still lists them at their recorded sizes |
| Daily | Always | `fsck --full`, downloading everything |

A check that could not read Postgres or the bucket is not a failure. It
records nothing, and the next pass tries again.

**The generation counter.** `repo_checks.generation` rises on every
failed check. A check reads it with its snapshot and records a pass only
if it has not moved. Why: a full check that started before a
15-minute failure, and passes after it, must not erase that failure. A
failure also sets `passed_version` and `full_swaps` to NULL, so no
replaced pack is deleted until a full check passes again (the replaced
packs may be the only good copy).

---

## 9. Deletion safety

**TL;DR.** Three jobs delete from the bucket, and each decides what to
delete by asking Postgres. So the danger is a Postgres that is wrong
about the bucket: a dev database pointed at the production bucket, two
environments sharing a bucket, a restore. Those are rare, so the defense
is a few cheap settings and simple rules.

![Deletion safety layers](diagrams/12-deletion-safety.svg)

*Figure 10. The layers a delete must pass.
([source](diagrams/12-deletion-safety.excalidraw))*

**In the code:**

1. **The link.** The bucket's `gitstack-binding` marker and the
   `storage_binding` row must hold the same id and name this very
   database (its cluster's system identifier and its name). A copy of the
   database carries the row but has another name or cluster, so it is not
   linked. Every deleting job checks this first (`VerifyBinding`).
   An operator makes the link once per environment with `gsadmin storage
   bind`. It refuses a marker this database did not make unless you
   `--adopt` it by typing its id back. The server links only a new, empty
   folder store by itself. At start, a marker that names another database
   stops the server; no marker starts it unlinked, with every delete
   refused.
2. **Rows, never a listing.** The sweep deletes the files its upload
   records name; the tombstone cleanup, the files of the replaced pack
   rows; the purge, everything under a purged repo's own prefix. A file
   no row names is never deleted. `TestDeletingJobsListOnlyAPurgedPrefix`
   fails if any deleting job lists anything else.
3. **One age: 45 days.** Unfinished uploads, replaced packs and deleted
   repos all wait `MinDeleteAge`, by Postgres's clock. It is the
   database's restore window (about 4 weeks on Railway) plus two weeks, so
   even a restore to the far end of the window leaves two weeks before its
   wrong rows come due. `GITSTACK_STORAGE_DELETE_AGE` shortens it, for
   tests and labs only: it needs `GITSTACK_DEV_AUTH`.
4. **A gate per job.** The sweep claims files under the row lock. The
   tombstone cleanup waits for a full check that covered the swap. The
   purge looks at the repo's files first ([Purge](#purge)).
5. **Caps.** A sweep that would delete more than 10,000 files, or touch
   more than half the database's repos (above a floor of 3), deletes
   nothing and logs an error.
6. **A switch and a pause.** Nothing is deleted unless
   `GITSTACK_STORAGE_DELETES=on`; otherwise the jobs run dry and log what
   they would delete. `gsadmin storage pause-deletes --reason ...` stops
   them while the server runs, and `resume-deletes` lists what they would
   delete, then asks. Pause before using a restored database: nothing
   detects a restore for you. A copy of the database must never run with
   the real bucket and deletes on.

**At the provider:**

7. **Soft delete, 30 days.** Production's bucket keeps every deleted
   object for 30 days, so a wrong delete can be undone.
8. **A bucket and keys per environment.** Dev and sandbox never get
   production keys. Production's app key can delete an object, but cannot
   purge what soft delete kept.

**The audit** lists the whole bucket once a day, and on `gsadmin storage
doctor`, and reports what no row names. It never deletes or blocks.

Two tests hold the line.
`TestADatabaseThatDoesNotKnowTheBucketDeletesNothing` points a fresh
database at a full bucket, binds it by mistake, even gives it rows for the
same repos, and checks that every file survives.
`TestARestoredDatabaseDeletesNothing` does the same with a copy of the
database from an earlier moment.

**No write repairs the bucket.** A push uploads only the objects the rows
do not have. If a file vanishes from the bucket, pushes will not notice;
the integrity check will ([lab 6](#lab-6-break-a-pack-and-watch-the-check-fail)).
The repair is to restore the file.

---

## 10. Failure modes

**TL;DR.** Failures turn into refusals and retries, never into a ref
pointing at a missing object.

| Failure | What happens | How you see it |
|---|---|---|
| Postgres or the bucket down at start | The server does not start | The error names what it could not reach |
| Postgres down mid-run | Every read and write fails: without the version check, a cache may be stale | Doctor `postgres_down`; the `down` alarm |
| Bucket down mid-run | Reads of current caches work. Writes with new objects are refused, and git aborts the push. A sync that needs a pack fails. | Refusal reason `upload failed`; doctor `bucket_down`; the `down` alarm |
| Crash after upload, before commit | The truth is unchanged. The files are the sweep's after 45 days. | A `repo_pack_uploads` row |
| Crash after commit, before git moved the cache's refs | The truth moved; the cache is dirty and its next sync is full. The caller may see an error for a write that happened. | `behind: N pushes wait for their replay`, for at most a minute or two |
| Postgres's answer to the COMMIT is lost | The server reads the outcome back, then goes on or refuses | Refusal reason `outcome unknown` only when Postgres stays silent |
| Lease lost mid-operation | The next git command does not start; the fence refuses any commit | Refusal reason `write lease lost` |
| Two pushes to one ref | The second waits for the lease, then fails its CAS | git's per-ref refusal |
| A bucket file vanishes | Warm caches still serve; a sync that needs it, and the checks, fail | `mismatched`, `connectivity check: ... not found` |
| Disk fills | Caches are evicted to their budget; checks and compaction wait for room; below the low-water mark the server refuses writes | Doctor `scratch_low`; log `waiting for disk space` |
| A server's clock jumps | No delete decision changes: ages use Postgres's clock, checks use counters | Nothing |
| Database restored to the past | Caches newer than the truth reread everything. Files written since are unrecorded and never deleted. Nothing the old rows name comes due for about two weeks. Pause deletes and follow [the runbook](../../operations/storage.md#after-a-postgres-restore). | The audit's unrecorded files |
| Bucket never linked | Everything works except deletes, which are refused | Status `NOT LINKED: ...`, doctor `not_linked` |

---

## 11. Where is the code

**TL;DR.** `objstore` is the bucket, `refstore` is Postgres, `repocache`
is the cache and everything that uses both. The server wires them together
in `storagecore`.

### `internal/storage/objstore`

| File | What |
|---|---|
| `objstore.go` | `Store` interface: `Put` (write-once, SHA-256), `Get`, `GetRange`, `List`, `First`, `Delete` |
| `open.go` | `Open(GITSTACK_OBJSTORE)`: `file://` or `s3://` |
| `s3.go` | The S3 client: signing, `If-None-Match: *`, checksums, stall watchdog |
| `dir.go` | The folder store: self-hosts and tests |
| `counted.go`, `faulty.go` | Wrappers: request and byte counts, and fault injection |
| `contract_test.go`, `s3_fault_test.go` | One contract for every backend; MinIO fault tests |

### `internal/storage/refstore`

| File | What |
|---|---|
| `refstore.go` | `Open` (runs the migrations), `CreateRepo`, `State`, `SetDefaultBranch`, `MarkDeleted`, `Restore` |
| `commit.go` | **`Commit`**, `pendingUpdates` (the CAS), `lockFenced` (the fence) |
| `outcome.go` | `Outcome`: did a commit whose answer was lost happen? |
| `lease.go` | `AcquireLease`, `RenewLease`, `ReleaseLease`, `ReleaseHolderLeases` |
| `snapshot.go` | `Snapshot` (`REPEATABLE READ`): `RefsSince`, `LiveRefs`, `PacksSince`, `LivePacks` |
| `compact.go` | `LivePacksAged`, `ReplacePacks` (the swap) |
| `sweep.go` | `BeginUpload`, `OldUploads`, `ClaimOrphans`, `EndUploads`, binding rows |
| `tombstones.go`, `purge.go` | The rows behind the tombstone cleanup and the purge |
| `guard.go`, `schedule.go` | The delete pause; when each daily job last ran |
| `checks.go`, `records.go` | Passing checks (`repo_checks`); failed ones (`repo_shadow`) and the status's per-repo records |
| `anomalies.go`, `pending.go`, `replays.go` | Anomaly rows, pending pushes |
| `inspect.go`, `health.go` | Read-only views for the operator tools and the health events |
| `seam_test.go` | `TestOnlyCommitWritesRefRows` |

### `internal/storage/repocache`

| File | What |
|---|---|
| `repocache.go`, `freshness.go` | `Manager`, `New` (checks the link first), `Open`, the sync, and when a read may skip it |
| `readview.go`, `read.go` | A read's view of the cache, and recovery from a missing object |
| `locker.go` | `Locker`: what the server's repo lock (`repolock`) runs on |
| `write.go`, `queue.go`, `lease.go` | `BeginWrite` and `Write`, the line of waiting writers, the lease's renewal |
| `commitstep.go`, `hookhttp.go` | **`CommitStep`**: the hook's handler, upload and refusal reasons; the hook's own side, `RunHook` |
| `replay.go` | Finishing a dead push's post-receive work |
| `pack.go`, `packrefs.go`, `commitgraph.go` | Pack names, downloads and verification; packed-refs and commit-graph files |
| `copy.go` | `Copy` (an import's way into the truth) and `Rebuild` |
| `compact.go`, `sweep.go`, `tombstones.go`, `purge.go` | The four maintenance jobs |
| `integrity.go`, `kept.go` | The checks, and the packs the 15-minute one keeps |
| `jobs.go`, `schedule.go` | The jobs' schedules, `Checker`, `PendingDeletes` |
| `evict.go`, `cachescratch.go` | Eviction, and sweeping what a killed git left behind |
| `binding.go`, `deletes.go`, `guard.go`, `audit.go` | The link, the rules every deleting job follows, the pause check, the audit |
| `emptydb_test.go`, `guard_test.go`, `deletes_test.go` | The deletion-safety tests |

### Around them

| Path | What |
|---|---|
| `internal/storage/pgtest` | A fresh database per test package, dropped afterwards |
| `internal/storage/schemaver` | What an older build does with a database a newer one migrated: a self-host refuses it, the hosted service warns |
| `internal/gitcmd` | Every git command: the lease token (`lease.go`), the hook policy and the housekeeping settings (`run.go`) |
| `internal/gitbehavior` | Tests that pin the git behavior the rules lean on |
| `internal/server/repos/repolock` | `Acquire`: how the rest of the server takes a repo's write |
| `internal/server/gitserver/local/transport_core.go` | A push: the spool, the lease, receive-pack |
| `internal/server/gitserver/local/storagecore/` | `Install`: the hooks folder, the commit step's route, the jobs, the lease holder's name |
| `internal/server/nodes/storagenode/` | Starts the core from the server's settings; `InstallForTool` for operator commands |
| `internal/server/gitserver/local/storageview/` | Status, `explain`, `doctor` and `history`, and every problem's fix and playbook link |
| `internal/server/httpapi/admin_storage.go`, `internal/server/httpapi/admin_storage_inspect.go` | The admin API under `/api/v1/admin/storage` |
| `ui/server/admin_storage_handler.go`, `ui/views/admin_storage.templ` | The admin console's `/admin/storage` pages |
| `cmd/gsadmin/commands_storage.go`, `cmd/gsadmin/commands_storage_inspect.go` | `gsadmin storage` |
| `magefiles/storage.go`, `magefiles/storage_shell.go` | The sandbox's storage and `mage storage e2e`; `mage storage psql` and `mage storage bucket` |
| `test/integration/storage_core_e2e_test.go` | `TestStorageCoreE2E` |

---

## 12. Hands-on labs

**TL;DR.** Nine labs. They use only this worktree's sandbox, so break
what you like. Run them from the root of a worktree, with Colima running.
Ids, hashes and times will differ on your machine.

Two shortcuts save setup. `mage storage psql [query]` runs psql on the
sandbox's database, and `mage storage bucket [mc args]` runs MinIO's `mc`
on the sandbox's bucket prefix. Paths are relative to the prefix, and no
arguments lists it. The runbook's
[Looking at the storage by hand](../../operations/storage.md#looking-at-the-storage-by-hand)
has the details, and how to read production.

### Lab 1. Bring it up

```sh
mage sandbox up
./dev/sandbox/gsadmin storage status
./dev/sandbox/gsadmin storage doctor
```

`up` starts the two containers if they are not running. The status looks
like this:

```
storage core: on: Postgres and the bucket are the truth
  this server writes as laptop-696be546125d781f-b9DC3B720; leases held 0 (0 this server's), 0 expired
  replays: no push waits for its replay
  caches: 177.9 KB in 4 repos, of a 463.2 GB budget; 0 evicted (0 B) since the server started
  last runs: audit 30s ago, full check 30s ago, orphan sweep 30s ago, tombstones 30s ago, purge 30s ago

REPO             STATE     REFS  VERSION  WAITING REPLAY  LAST CHECK  LAST FULL CHECK
demo/acme-infra  matching  11    11       0 pushes        29s ago     29s ago
demo/acme-pay    matching  41    41       0 pushes        30s ago     30s ago
demo/acme-web    matching  14    14       0 pushes        29s ago     29s ago
dev/sandbox      matching  5     6        0 pushes        never       never
```

`VERSION` counts commits to Postgres. The doctor starts with
`storage doctor: healthy`, then prints one line per check. Among them is
`bucket linked`, because `up` ran `gsadmin storage bind` for you.

Most labs use the seeded repo's id. Paste this once per shell:

```sh
RID=$(mage storage psql -tA "SELECT id FROM repos WHERE namespace = 'dev' AND name = 'sandbox'")
echo "$RID"
```

(mage prints an `elapsed:` line on stderr; `$(...)` keeps only stdout.)

### Lab 2. Push, then read the rows

The sandbox's clone is `dev/sandbox/checkout/sandbox`. Commit there, not
in the folder above it, which belongs to your worktree's own repo.

```sh
D=$PWD
(cd dev/sandbox/checkout/sandbox &&
 "$D/dev/sandbox/gs-as" dev switch -c lab-rows &&
 echo hello > lab.txt &&
 "$D/dev/sandbox/gs-as" dev add lab.txt &&
 "$D/dev/sandbox/gs-as" dev commit -m "lab: one file" &&
 "$D/dev/sandbox/gs-as" dev push)
mage storage psql "SELECT version, default_branch, lease_holder, lease_epoch, swaps
   FROM repo_state WHERE repo_id = '$RID'"
mage storage psql "SELECT version, name, left(target, 12) AS target, changed
   FROM repo_refs WHERE repo_id = '$RID' ORDER BY version DESC, name"
mage storage psql "SELECT file, seq, bytes, objects, replaced_by FROM repo_packs
   WHERE repo_id = '$RID' ORDER BY seq"
mage storage psql "SELECT * FROM repo_pack_uploads"
./dev/sandbox/gsadmin storage explain -v dev/sandbox
```

What to notice:

- `refs/heads/lab-rows` is the row with the highest version: your push.
- `lease_holder` is empty between writes. `lease_epoch` counts how often
  the lease was taken.
- The last `repo_packs` row has your push's version as its `seq`, and
  holds only the three objects the push added: a commit, a tree and a
  blob.
- `repo_pack_uploads` is empty: every upload committed.
- `explain -v` prints the same rows as tables, plus every bucket file
  matched to its row. Use it instead of the queries once you know what
  they show.

### Lab 3. Look in the bucket, and unlink it

```sh
mage storage bucket ls --recursive
mage storage bucket cat gitstack-binding
mage storage psql "SELECT * FROM storage_binding"
# the objects in one pack's index (pick any .idx key from the listing):
mage storage bucket cat repos/$RID/packs/<file>.idx | git show-index | head -3
```

Expect `gitstack-binding`, then `repos/<id>/packs/<sha1>-<ulid>` pairs.
The marker's id equals `storage_binding.bucket`. `show-index` prints
`<offset> <object id> (<crc>)` lines.

Now take the link away and put it back, the way an operator links a new
environment:

```sh
mage storage bucket rm gitstack-binding
./dev/sandbox/gsadmin storage status | grep "NOT LINKED"
./dev/sandbox/gsadmin storage maintain
grep "refused: the bucket is not this database's" dev/sandbox/server/server.log | tail -1
./dev/sandbox/gsadmin storage bind
./dev/sandbox/gsadmin storage bind
```

The status says every delete is refused. `maintain` still succeeds, while
the deleting jobs log that they refused. The first `bind` prints `linked:
wrote the bucket's marker with the database's binding id ...` and the
second `already linked`. The bucket already holds repo files, but this
database has rows for them, so no `--force` is needed.

### Lab 4. Run the checks and the jobs on demand

```sh
./dev/sandbox/gsadmin storage check                 # the 15-minute check, every repo
./dev/sandbox/gsadmin storage check --full dev/sandbox
./dev/sandbox/gsadmin storage maintain              # compaction, sweep, tombstones, purge
mage storage psql "SELECT r.namespace, r.name, c.generation, c.passed_version, c.passed_swaps, c.full_swaps
   FROM repo_checks c JOIN repos r ON r.id = c.repo_id ORDER BY 1, 2"
```

Expect a fresh `LAST CHECK` for every repo and a `repo_checks` row per repo
with `generation` 0. `maintain` changes nothing on a new sandbox: no pack
is an hour old and nothing is 45 days old. To see compaction, come back
after an hour with four or more small pushes to one repo, run `maintain`
again, and look for `REPLACED BY` in `explain -v`'s PACK ROWS.

### Lab 5. Rebuild a repo from the truth alone

```sh
T=$(mktemp -d "${TMPDIR:-/tmp}/lab.XXXX")
./dev/sandbox/gsadmin storage rebuild dev/sandbox "$T/rebuilt.git"
git -C "$T/rebuilt.git" log --oneline -3 main
```

```
rebuilt dev/sandbox (01MAQGHACHN8V7Y3Y3CNC2MDNP) into /tmp/lab.x7Qp/rebuilt.git from Postgres and the bucket alone:
  5 refs, 4 packs, version 6, HEAD main; git fsck --full clean
```

This reads Postgres and the bucket directly and never asks the server. It
is the storage's promise in one command: those two alone hold every repo.
Delete `$T` when you are done.

### Lab 6. Break a pack and watch the check fail

```sh
KEY=$(mage storage bucket ls repos/$RID/packs/ | awk '/\.pack$/ {print $NF; exit}')
mage storage bucket cp repos/$RID/packs/$KEY lab-backup/x.pack
mage storage bucket rm repos/$RID/packs/$KEY
./dev/sandbox/gsadmin storage check --full dev/sandbox; echo "exit=$?"
./dev/sandbox/gsadmin storage explain dev/sandbox
mage storage psql "SELECT generation, passed_version, full_swaps FROM repo_checks WHERE repo_id = '$RID'"
mage storage psql "SELECT check_kind, check_error FROM repo_shadow WHERE repo_id = '$RID'"
```

Expect `mismatched`, `exit=1`, and `generation` 1 with `passed_version` and
`full_swaps` NULL: the old passes no longer count. `explain` names the
problem with its fix (the error is shortened here):

```
problems (1):
  FAIL  dev/sandbox: The full check failed 2s ago: ... objstore: not found: repos/.../2e215983...pack. A bucket file a row names is missing; restore it from a backup, then check again.
        run:  gsadmin storage check --full dev/sandbox
        read: docs/guides/cloud-storage/README.md#an-integrity-check-failed
```

The sandbox still serves the repo, because its cache has the pack. A new
push would not heal the bucket: it uploads only what the rows lack.
Restore the file and check again:

```sh
mage storage bucket cp lab-backup/x.pack repos/$RID/packs/$KEY
mage storage bucket rm lab-backup/x.pack
./dev/sandbox/gsadmin storage check --full dev/sandbox
mage storage psql "SELECT generation, passed_version, full_swaps FROM repo_checks WHERE repo_id = '$RID'"
```

Expect `matching`. `generation` stays 1 (it only rises), and the pass is
recorded against it.

### Lab 7. Delete and purge

Shorten the delete age first, or the purge waits 45 days. It is one age
for the sweep, the tombstone cleanup and the purge:

```sh
echo 'GITSTACK_STORAGE_DELETE_AGE="1m"' >> dev/sandbox/server/sandbox.env
mage sandbox reload
D=$PWD; T=$(mktemp -d "${TMPDIR:-/tmp}/lab.XXXX")
(cd "$T" && "$D/dev/sandbox/gs-as" dev repo create lab-purge &&
 "$D/dev/sandbox/gs-as" dev repo delete --force dev/lab-purge)
mage storage psql "SELECT repo_id, deleted_at FROM repo_state WHERE deleted_at IS NOT NULL"
```

The gs commands run in an empty temporary folder so they touch no clone.
The repo is gone from the app, but its row is still here, marked deleted.
After a minute:

```sh
./dev/sandbox/gsadmin storage maintain
mage storage psql "SELECT * FROM repo_purged"
grep "repocache: purged" dev/sandbox/server/server.log | tail -1
```

Expect a `repo_purged` row for the id with `files_deleted_at` set, and no
`repo_state` row. Keep the short age for the next lab.

### Lab 8. Pause deletes

The pause stops the three deleting jobs
([section 9](#9-deletion-safety)). Make another repo due for purge, then
pause:

```sh
(cd "$T" && "$D/dev/sandbox/gs-as" dev repo create lab-pause &&
 "$D/dev/sandbox/gs-as" dev repo delete --force dev/lab-pause)
sleep 65
./dev/sandbox/gsadmin storage pause-deletes --reason "lab 8"
./dev/sandbox/gsadmin storage maintain
grep "the purge deleted nothing" dev/sandbox/server/server.log | tail -1
./dev/sandbox/gsadmin storage doctor | grep -i paused
```

Expect `DELETES PAUSED since 0s ago by ops: lab 8`, a `maintain` that
succeeds, a log line that says the purge deleted nothing, and a failed
`deletes allowed` check in the doctor. The admin console's
`/admin/storage` page shows the pause too.

Resume. It lists what the jobs would delete first, and refuses without a
terminal or `--yes`:

```sh
./dev/sandbox/gsadmin storage resume-deletes </dev/null; echo "exit=$?"
./dev/sandbox/gsadmin storage resume-deletes --yes
./dev/sandbox/gsadmin storage maintain
grep "repocache: purged" dev/sandbox/server/server.log | tail -1
```

The first run lists `purge: 1 repos` and exits 1. The second ends `deletes
resumed (they were paused by ops: lab 8)`, and the next `maintain` purges
the repo.

### Lab 9. The scripted end-to-end run

```sh
mage storage e2e
```

It boots its own server over its own database and its own MinIO container,
so it never touches your sandbox. It drives pushes, stacks, lands, an
import and a delete, wipes every cache, kills the server in the middle of a
push and of a land, stops MinIO, and runs two servers at once. Read
`test/integration/storage_core_e2e_test.go` next to the output (`===`
marks each step); it is the best map of what the storage promises.

### Clean up

```sh
mage sandbox destroy     # drops gitstack_sandbox_<port> and the bucket prefix
```

Leave `gitstack-pg` and `gitstack-minio` running; other worktrees use
them.

The unit tests are worth reading next. In `internal/storage/repocache`,
`commitstep_test.go`, `sync_test.go` and the `fault_*_test.go` files cover
the flows in [section 5](#5-request-flows). `mage test unit
./internal/storage/...` runs them.

---

## 13. Glossary

| Term | Meaning |
|---|---|
| Object | A blob, tree or commit. Named by its hash; never changes. |
| Pack | A file holding many objects (`.pack`) plus its index (`.idx`). The unit stored in the bucket. |
| Ref | A name (`refs/heads/main`) pointing at an object. One `repo_refs` row. |
| Truth | Postgres and the bucket. |
| Cache | A server's disposable bare repo of one repo, plus its `gitstack-cache` state file. |
| Version | `repo_state.version`: bumped by every changing `Commit`. A cache's sync key. |
| Dirty | A cache whose refs may differ from the truth at its version; its next sync reads everything. |
| Cold fill | A cache's first sync: every live pack and ref. |
| Tombstone (ref) | A `repo_refs` row with NULL target: a delete caches must learn about. |
| Tombstone horizon | `repo_state.tombstone_horizon`: caches older than it cannot sync incrementally. |
| Commit step | The `reference-transaction` hook handler: upload, then `refstore.Commit`. |
| CAS | Compare-and-swap: move a ref only if it still has the expected old value. |
| Lease | Per-repo write permission: holder, epoch, expiry on `repo_state`. |
| Epoch | `lease_epoch`: rises on every acquire, so an old holding never passes for a new one. |
| Fencing | Checking holder + epoch + expiry inside the write's own transaction. |
| Holder | A server process's lease name: the id in its scratch folder plus its deployment or boot id. |
| Token | `GITSTACK_LEASE_TOKEN`: ties a git process (and its hooks) to its `Write`. |
| Pending push | A `repo_push_pending` row: a push whose post-receive work is not done. |
| Replay | Doing a pending push's post-receive work after the server that took it died. |
| Binding, link | The id and database identity shared by `storage_binding` and the bucket's `gitstack-binding` marker. Until both exist, every delete is refused. |
| Upload record | A `repo_pack_uploads` row: the sweep's work list. |
| Orphan | An uploaded pack whose commit never came. |
| Claim | A `repo_pack_sweeps` row: the sweep owns this file; no commit may name it. |
| Unrecorded | A bucket file no row names. Never deleted, only reported. |
| Audit | The one listing of the whole bucket: a report of unrecorded files, never a delete. |
| Delete age | 45 days (`MinDeleteAge`): how old an unfinished upload, a replaced pack or a deleted repo must be before a job deletes it. |
| Delete pause | Set by `gsadmin storage pause-deletes`: every deleting job deletes nothing while it stands. |
| Swap | Compaction's transaction replacing old packs with a merged one. `repo_state.swaps` counts them. |
| Fold | A compaction that merges the base pack itself. |
| Generation | `repo_checks.generation`: rises on every failed check; a pass records only if it has not moved. |
| Coverage | A full check passed on a snapshot that saw the swap (`replaced_swap <= full_swaps`): the replaced files may go. |
| Purge | Final removal of a repo deleted 45 days ago: its rows, then everything under its prefix. |
| Anomaly | A `repo_ref_anomalies` row: something only an operator can settle. |
| Scratch | The folder on a server's own disk for its caches and temporary files. |

---

## 14. Debugging playbook

**TL;DR.** Start with `gsadmin storage doctor` (every invariant, one
line each, non-zero exit unless healthy), then `gsadmin storage explain
-v <repo>` on the repo it names, then `gsadmin storage history <repo>`
for when. Every problem those print ends with the command to run and a
link to one heading below. All three only read; add `--env prod` (or any
gsadmin environment) to ask another server, and `--json` for the raw
report. The admin console shows the same at `/admin/storage`.

| Symptom | Likely cause | Run | Read |
|---|---|---|---|
| Every read and write fails; doctor `postgres_down` or `bucket_down` | Postgres or the bucket is down or misconfigured | `gsadmin storage doctor` | [The storage is not connected](#the-storage-is-not-connected) |
| `mismatched: connectivity check: ...` | A bucket file is missing or damaged | `gsadmin storage check <repo>` | [An integrity check failed](#an-integrity-check-failed) |
| `DELETES PAUSED` | An operator paused them | `gsadmin storage resume-deletes` | [Deletes are paused](#deletes-are-paused) |
| `NOT LINKED`, doctor `not_linked` | Nobody ran the one-time bind for this environment | `gsadmin storage bind` | [The bucket is not linked](#the-bucket-is-not-linked) |
| `unrecorded` files | Files no row knows: a restore, another database | `mage storage bucket ls --recursive repos/<id>/` | [Unrecorded bucket files](#unrecorded-bucket-files) |
| `behind: N pushes wait for their replay` | A server died or lost its lease between a push's ref commit and its post-receive | `gsadmin storage explain <repo>` | [A push waits for its replay](#a-push-waits-for-its-replay) |
| `mismatched: the app lists this repo but the truth has no row` | A purged repo, or a lost row | `gsadmin storage doctor` | [The app and the truth disagree on a repo](#the-app-and-the-truth-disagree-on-a-repo) |

### The storage is not connected

**Symptom.** Every read and write fails, or the server does not start.
`doctor` fails `postgres reachable` (`postgres_down`) or `bucket reachable`
(`bucket_down`). **Likely cause.** Postgres or the bucket is down, or a URL
or credential in `GITSTACK_DATABASE_URL`, `GITSTACK_OBJSTORE` or the
`AWS_*` variables is wrong. With only the bucket down, reads of current
caches still work. **Run.** `mage db up && mage minio up` locally, then
`gsadmin storage doctor`; `mage storage psql "SELECT 1"` and `mage storage
bucket ls` test each half. **Read.** [Failure modes](#10-failure-modes).

### An integrity check failed

**Symptom.** `mismatched: connectivity check: ...` or `full check: ...`;
`explain` shows `FAILING ... check`. **Likely cause.** `objstore: not
found` is a file a row names that the bucket lost; `refs point at
objects no pack holds` or an fsck error is a pack that is wrong; an
`unresolved ref anomalies` failure is [an open anomaly](#a-ref-anomaly-is-open).
A push does not heal it: it uploads only what the rows lack. **Run.**
Restore the file from a backup or the bucket's soft delete (`mage storage
bucket cp ...` in the sandbox), then `gsadmin storage check <repo>` (or
`--full`). **Read.** [Lab 6](#lab-6-break-a-pack-and-watch-the-check-fail),
[Integrity checks](#integrity-checks).

### A ref anomaly is open

**Symptom.** `anomalies: N open`, and the integrity check fails until
each is resolved. **Likely cause.** `delete-not-applied`: Postgres took a
delete while git kept the ref in a cache. `used-after-delete`: a repo is
due for purge but has files newer than its delete, most likely because it
was restored and the database then lost that. **Run.** For the first, if
the delete was not meant, put the ref back at the old value `explain`
prints. For the second, decide whether the repo should live. Then mark the
anomaly resolved with the exact `mage storage psql "UPDATE
repo_ref_anomalies ..."` command `explain` prints. In production that is a
manual step with `--env prod --write`, which warns and asks for `prod`
typed back. **Read.** [The cache](#7-the-cache), "When it is wrong", and
[Purge](#purge).

### Deletes are paused

**Symptom.** `DELETES PAUSED since ... by ...: ...` in the status, and a
failed `deletes allowed` check in the doctor. **Likely cause.** An operator
paused them (`gsadmin storage pause-deletes`), for example before using a
restored database. Nothing pauses on its own. The jobs log what they would
delete and delete nothing. **Run.** `gsadmin storage resume-deletes` (it
lists what the jobs would delete, then asks). **Read.**
[Lab 8](#lab-8-pause-deletes), the runbook's
[Pausing deletes](../../operations/storage.md#pausing-deletes).

### Unrecorded bucket files

**Symptom.** `N unrecorded` in `explain`, `UNRECORDED` in its BUCKET
FILES table, or the doctor's `files_without_repo`. **Likely cause.**
Files no pack row, upload record or claim knows: a restored database
(uploads after the restore point), or files from another database. A purge
that died before its files is not counted, since the next pass finishes
it. Nothing deletes unrecorded files; they cost space. The doctor may also
list `gitstack-seq/` objects as known leftovers: an older design wrote
them, and nothing reads them. **Run.** `mage storage bucket ls --recursive
repos/<id>/packs/`. **Read.** [Deletion safety](#9-deletion-safety).

### An upload never finished

**Symptom.** The doctor fails `orphan sweep on time` with a
`sweep_overdue` problem per repo: unfinished uploads past the 45-day
delete age are still recorded. **Likely cause.** The sweep is not running,
or its deletes fail; deletes are on and not paused, or the doctor would
not ask. The uploads themselves are normal: a write or an import that died
or was refused between its upload and its commit, or a compaction that
lost its swap, leaves an upload record. The doctor's `uploads waiting for
cleanup` line only counts them. **Run.** `gsadmin storage maintain`, then
look for `orphan sweep` in the server log. **Read.**
[Orphan sweep](#orphan-sweep).

### A lease is stuck

**Symptom.** `lease: held by ... EXPIRED` in `explain`, or the doctor
fails `no stuck leases`. **Likely cause.** A process died holding it. The
repo's next write takes it over, and a restart of the same server frees it
at once. A live lease held by another server is normal: two servers run
during every deploy. **Run.** `gsadmin storage explain <repo>` names the
holder and when the lease expired. **Read.**
[Leases and fencing](#6-leases-and-fencing).

### A push waits for its replay

**Symptom.** `behind: N pushes wait for their replay`, the doctor's
`pending pushes replayed` line, a `replay_waiting` or `replay_stuck`
problem, or the `replays_stuck` alarm. **Likely cause.** A push's refs are
in the truth but its post-receive work (the review records, the events,
the mirror push, the CI sweep) never ran: the server died, or lost the
repo's lease, between the two. The repo's next write finishes it, and so
does the replay job (every minute, for a push over a minute old). One that
waits 15 minutes is not being finished: most likely the replay cannot take
the lease, or fails each time. **Run.** `gsadmin storage explain <repo>`
lists the pushes and their refs; `grep "replay a pending push"` in the
server log says why each replay failed. **Read.** [A push](#5a-a-push).

### The database forgot a history rewrite

The database was restored to a moment before an owner rewrote a repo's
history. Its rows name the old store, which has a `replaced-<id>.json`
marker in the bucket, so no server fills a cache from it: the repo is
offline rather than wrong. The marker holds the new store's refs and
packs and the rewrite's commit map. `gsadmin rewrite recover <ns/name>`
reads it, moves the repo to the new store again and updates the review
data in the same transaction. Until then the purge refuses the new store
(`a repo is on this store, and the database does not know of it`).

### The app and the truth disagree on a repo

**Symptom.** `mismatched: the app lists this repo but the truth has no row
for it` (`not_in_truth`), `the app lists this repo but the truth marks it
deleted` (`deleted_in_truth`), or `the truth holds a live repo the app does
not list` (`truth_only`). The first two read as not found. **Likely
cause.** `not_in_truth`: the purge removed the repo while the app kept it,
or its row was lost. `deleted_in_truth`: a delete that ended between the
two, or a mark made by hand; delete the repo in the app if it is gone.
`truth_only`: the app lost its registry row, so nothing serves the repo.
**Run.** The read the problem prints (`repo_purged` or `repo_state` for the
repo's id); `gsadmin storage doctor` for the rest. **Read.** The runbook's
[The status, the doctor and the other views](../../operations/storage.md#the-status-the-doctor-and-the-other-views).

### Disk space is low

**Symptom.** The doctor fails `scratch free space`, `/api/v1/health`
reports `"disk":"low"`, writes are refused, or `waiting for disk space` is
in the log. **Likely cause.** The scratch disk is under
`GITSTACK_MIN_FREE_BYTES`, or lacks room for a check's rebuild. **Run.**
`df -h` on the path the doctor names; lower `GITSTACK_STORAGE_CACHE_BUDGET`
if the caches take it. **Read.** [The scratch folder](#the-scratch-folder).

### The bucket is not linked

**Symptom.** `NOT LINKED: every delete is refused until gsadmin storage
bind ...` in the status, or the doctor fails `bucket linked` with
`not_linked`. **Likely cause.** Nobody has linked this environment's bucket
to its database yet. The server links only a new, empty folder store; an
operator links a bucket once, by hand. Everything else works meanwhile; the
orphan sweep, the tombstone cleanup and the purge refuse. **Run.** Check
that `GITSTACK_DATABASE_URL` and `GITSTACK_OBJSTORE` name this
environment's pair, then `gsadmin storage bind`. If it refuses because the
bucket already has a marker, this database never made that marker: the
wrong-database case. Fix the URLs; only when this database is truly meant
to own that bucket, `gsadmin storage bind --adopt` and type the marker's id
back. **Read.** [Deletion safety](#9-deletion-safety), the runbook's
[Binding a store](../../operations/storage.md#binding-a-store).

### The bucket binding does not match

**Symptom.** The doctor fails `bucket linked` with `binding`, or the
server does not start and says the bucket belongs to another database.
**Likely cause.** The database and the bucket belong to different setups (a
wrong URL), or this database is a copy or a restore of the one the link was
made for. Every deleting job refuses. **Run.** The two reads the doctor
prints (`mage storage bucket cat gitstack-binding` and `mage storage psql
"SELECT * FROM storage_binding"`), then fix the URL. Only when the bucket
is meant for this database, `gsadmin storage bind --adopt` and type the
marker's id back. **Read.** [Deletion safety](#9-deletion-safety), "The
link".
