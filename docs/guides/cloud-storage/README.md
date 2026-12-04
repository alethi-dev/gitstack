# Cloud storage: a teaching guide

A guide to GitStack's new storage layer: repos in a bucket, refs in
Postgres, servers that keep only caches. It is written to make you an
expert fast. Read the diagrams first; the text explains them.

Written 2026-10-18 against `main` at `009934b9`, where the shadow
(R1835 to R1843) has landed. Every claim was checked against that code.
Updated 2026-10-18 for the simpler deletion safety: deletes come from
rows and wait 45 days, the bucket is linked by hand (`gsadmin storage
bind`), a whole-bucket listing is only an audit report, and the restore
counter is gone ([section 9](#9-deletion-safety)).
Updated 2026-11-17 for the end of the volume
([no volume](../../design/2026-11-15-no-volume.md)): the storage core is
the only storage, and the shadow, its hook change log, the volume and its
data dir are gone. Their walkthrough (5e), their labs (2, 5, 6, 10 and 13)
and their playbook entries went with them; section 10's "Shadow today"
column, lab 12 and the glossary's shadow terms describe that era and are
kept for the record. The runbook is [storage.md](../../operations/storage.md).
Tags used throughout:

- **[main]**: landed code.
- **[design]**: only in
  [the design doc](../../design/2026-10-17-cloud-storage.md); not built.

## Read this first: the 10-minute version

1. [The mental model](#1-the-mental-model) (3 minutes)
2. [The rules](#4-the-rules) (4 minutes)
3. [Leases and fencing](#6-leases-and-fencing) (3 minutes)

Then pick sections as you need them, and do the
[labs](#12-hands-on-labs). When something is wrong, start at the
[debugging playbook](#16-debugging-playbook).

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
14. [What is not built yet](#14-what-is-not-built-yet)
15. [Doc vs code](#15-doc-vs-code)
16. [Debugging playbook](#16-debugging-playbook)

---

## 1. The mental model

**TL;DR.** Git's data is two kinds of thing. Objects never change, so
they go in a bucket as pack files. Refs change, so each is a row in
Postgres. Servers keep a local git repo per active repo, but only as a
cache they can throw away. Today the Railway volume is still the only
truth; the shadow keeps a second, checked copy.

![Three stages: today, shadow, end state](diagrams/01-mental-model.svg)

*Figure 1. What moved where, in three stages.
([source](diagrams/01-mental-model.excalidraw))*

### Why split git this way

Git stores four things:

| Thing | Changes? | Where it goes |
|---|---|---|
| Blob (file contents) | Never: named by its hash | Bucket, inside packs |
| Tree (folder listing) | Never | Bucket, inside packs |
| Commit | Never | Bucket, inside packs |
| Ref (a name pointing at a hash) | Yes | Postgres, one row each |

Things that never change are trivially safe to copy and cache: a cached
object is right forever. Only "where does `refs/heads/main` point" can go
stale. So the hard problem shrinks to keeping one small table of names
correct, and Postgres is very good at that.

GitStack's review state was git objects and refs when this was written
(`refs/gitstack/...`), so it splits the same way with no special case.
Review records, comments and approvals are moving out of git into
Postgres tables before the flip
([review data in Postgres](../../design/2026-10-20-review-data-in-postgres.md));
the manifests and patchset pins stay refs.

### The three stages

| Stage | Truth | Copy | Status |
|---|---|---|---|
| 1. Today | The Railway volume: bare repos (the app tables move to Postgres at step 5) | None | Production |
| 2. Shadow | Still the volume | Postgres rows + bucket packs, copied after each write and checked | [main], off by default, not in prod |
| 3. End state | Postgres + bucket | Disposable caches on N servers | [design] plus library code on [main] |

**Why move at all** (from the design doc): the volume is a single point
of failure. It caps at 5 GB on the current plan, it cannot be attached to
a second replica, every deploy of it has a short outage (the `gs submit`
502s), and losing it loses everything (the R152 outage). Agents also need
any server to answer reads and commits for any repo.

**What "shadow mode" means right now.** The server writes the volume
exactly as before. After each write, a background worker copies the repo
into Postgres and the bucket and checks the copy. Nothing reads the copy
yet. Its job is to prove, for weeks, that the copy could replace the
volume. A shadow failure never fails or slows a request.

**What is built, in one line each:**

- [main] `objstore` (bucket client), `refstore` (Postgres tables, `Commit`,
  leases), `repocache` (cache sync, the commit step, all five background
  jobs). Library code, wired into no request.
- [main] `gitcmd`: housekeeping off for every git command, hook policy
  under a lease, lease token plumbing.
- [main] The shadow: a copy queue, a worker, a reconcile pass,
  the three check speeds, admin endpoints, `gsadmin storage`,
  `mage sandbox up --storage`, `mage storage e2e`.

---

## 2. Setup and topology

**TL;DR.** Locally: two containers under Colima (`gitstack-pg`,
`gitstack-minio`), shared by every worktree, plus a per-worktree sandbox
whose database and bucket prefix are named by its port. In production
today: one Railway service with a volume. Planned: Railway Postgres, a
bucket, N stateless servers.

### Local

![Local setup](diagrams/02-local-setup.svg)

*Figure 2. The laptop: worktree sandbox on the left, Colima containers on
the right. ([source](diagrams/02-local-setup.excalidraw))*

| Piece | What it is | Command |
|---|---|---|
| Colima | The docker VM. Must be running. | `colima start` |
| `gitstack-pg` | `postgres:17` on 127.0.0.1:5432, data in volume `gitstack-pg-data`, user and password `gitstack` | `mage db up` / `down` / `reset` [main] |
| `gitstack-minio` | `bitnamilegacy/minio:2025.4.22` on 127.0.0.1:9000, volume `gitstack-minio-data`, user `gitstack`, password `gitstack-secret` | `mage minio up` / `down` / `reset` [main] |
| Storage sandbox | The normal sandbox with `GITSTACK_STORAGE=shadow` | `mage sandbox up --storage` [main] |
| Scripted run | Its own server, own database, own MinIO container | `mage storage e2e` [main] |

What `mage sandbox up --storage` adds [main] (`magefiles/storage.go`):

- A database `gitstack_sandbox_<port>` on `gitstack-pg`.
- A prefix `sandbox-<port>/` in bucket `gitstack-sandbox` on
  `gitstack-minio`.
- The storage lines in `dev/sandbox/server/sandbox.env`:
  `GITSTACK_STORAGE`, `GITSTACK_DATABASE_URL`, `GITSTACK_OBJSTORE`,
  `GITSTACK_STORAGE_SCRATCH`, and the `AWS_*` credentials for MinIO.
- `./dev/sandbox/gsadmin`: gsadmin as the site admin `ops`, with the
  storage variables set (for `gsadmin storage rebuild`).
- A run of `./dev/sandbox/gsadmin storage bind` once the server is up,
  which links the sandbox's bucket prefix to its database (the step an
  operator runs by hand once per environment).

Later `up`, `reload` and `reset` keep the shadow on; `--no-storage` turns
it off and keeps the data; `mage sandbox destroy` drops the database and
the prefix.

**The scratch folder.** Everything a server keeps on its own disk is
under `GITSTACK_STORAGE_SCRATCH` (default `<temp>/gitstack-storage`; the
sandbox's is `dev/sandbox/server/storage-scratch`): the repo caches,
which eviction keeps within `GITSTACK_STORAGE_CACHE_BUDGET` (half the disk
by default), the hooks folder, compaction builds and check rebuilds, the
server's lease holder id (`core/holder`) and its instance lock
(`core/gitstack-server.lock`). All of it can be deleted with the server
stopped; the caches fill again from the truth. There is no data dir.

### Production

![Production today and planned](diagrams/03-prod-topology.svg)

*Figure 3. Production today (left) and the planned shape (right).
([source](diagrams/03-prod-topology.excalidraw))*

Planned, in order (design "Going remote"): add Railway Postgres and a
bucket, deploy with the shadow on, flip after two clean weeks, then port
the app tables, remove the volume and run two replicas. Going remote is
configuration only: the same binary reads `GITSTACK_DATABASE_URL` and
`GITSTACK_OBJSTORE` (`file:///path` or `s3://bucket/prefix/` plus the
usual `AWS_*` variables).

---

## 3. Table structure

**TL;DR.** `repo_state` is the hub: one row per repo with its version,
default branch, write lease and swap counter. `repo_refs` and
`repo_packs` are the truth. Every other table exists to say what a
delete may delete, record a check, or show status.

![The storage tables](diagrams/04-tables.svg)

*Figure 4. Every storage table and the bucket layout.
([source](diagrams/04-tables.excalidraw))*

All of these live in `internal/storage/refstore/migrations/` and only
`refstore` touches them (a depguard rule bans the Postgres driver
elsewhere; `TestOnlyCommitWritesRefRows` keeps ref-row writes inside
`Commit`). Goose's version table is `refstore_goose_version`, so the app
tables can later share the database.

### The core three

**`repo_state`** [main, 00001 + 00007]. One row per repo. A row means
"this database knows this repo".

| Column | Meaning |
|---|---|
| `repo_id` (PK) | The app's `repos.id`, a ULID. Never reused. No FK until the app tables move. |
| `version` | Bumped by every `Commit` that changes something, and by `SetDefaultBranch`. The cache's sync key. |
| `default_branch` | What `HEAD` names. `HEAD` is never a row. |
| `tombstone_horizon` | Caches older than this cannot sync incrementally; they read everything. |
| `deleted_at` | Soft delete. Reads and writes refuse; the purge removes the repo 45 days on. |
| `lease_holder`, `lease_epoch`, `lease_expires` | The write lease. There is no separate leases table. |
| `swaps` | Bumped by every compaction swap. Checks and the tombstone cleanup compare it. |

**`repo_refs`** [main, 00001 + 00005]. PK `(repo_id, name)`; `name` must
start with `refs/`.

| Column | Meaning |
|---|---|
| `target` | The object id. **NULL means a tombstone**: the ref was deleted at `version`. |
| `version` | The repo version that last set this row. Index `(repo_id, version)` makes "what changed since V" cheap. |
| `changed` | `clock_timestamp()` at `Commit`, under the row lock. The tombstone cleanup ages by it. |

Why tombstones: a cache at version 10 asks "what changed after 10?". A
deleted ref must appear in that answer, so the delete leaves a row.

**`repo_packs`** [main, 00001 + 00003 + 00007]. PK `(repo_id, file)`.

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
| `repo_pack_uploads` [main] | "An upload of this file started and has not committed" | `BeginUpload`, before the first byte | The orphan sweep: its work list (`OldUploads`) |
| `repo_pack_sweeps` [main] | "The sweep claimed this file; no row may ever name it" | `ClaimOrphans` | `Commit` and the compaction swap refuse such a file |
| `repo_purged` [main] | "The purge removed this repo id"; `files_deleted_at` once its files are gone too | `Purge`, in the same transaction that deletes its rows; `PurgeFinished` | The purge pass (finishes a purge whose files are not all gone); `CreateRepo` refuses the id |
| `storage_binding` [main] | "This database, with this cluster system identifier and name, owns the bucket with this id" (at most one row) | `gsadmin storage bind`, by hand | Every deleting job, via `VerifyBinding`; the storage core's start, via `CheckLink` |
| `storage_guard` [main] | The delete pause: who, when, why (one row) | `gsadmin storage pause-deletes` / `resume-deletes` | Every deleting job, right before it deletes |
| `storage_schedule` [main] | When each daily job last ran: the bucket audit, the full check, the orphan sweep, the tombstone cleanup and the purge (one row each) | Each job's claim; `gsadmin storage check --full` over every stored repo | The same jobs, at start and hourly; `gsadmin storage doctor` |

### Tables that record checks and status

| Table | Row means |
|---|---|
| `repo_checks` [main] | The last passing integrity checks: `passed_version`, `passed_swaps`, `full_swaps`, plus `generation`, bumped by every failed check. |
| `repo_ref_anomalies` [main] | A delete the truth took while git kept the ref in the cache. An open row fails the integrity check until an operator resolves it. |
| `repo_push_pending` [main] | A push whose refs committed but whose post-receive work is not done. Only the end-state hook writes it. |
| `repo_shadow` [main, 00008] | The shadow's status per repo: last copy, last copy error, last check failure. Decides nothing. No FK, since a first copy can fail before the repo has a row. |
| `repo_ref_log` [main, 00009] | One ref line the hook saw (old, new, phase, git dir, command id), kept 14 days. Hook log only. |
| `repo_ref_log_gaps` [main] | A hook call whose lines were lost, kept 14 days. |
| `repo_ref_log_missed` [main] | A ref change a copy saw that no committed line explains: hook missed, or unverified (a gap in the same window). Kept. |

### The bucket

```
<prefix>/gitstack-binding                         the binding marker (holds an id; written by gsadmin storage bind)
<prefix>/repos/<repo_id>/packs/<sha1>-<ulid>.pack  a pack, written once
<prefix>/repos/<repo_id>/packs/<sha1>-<ulid>.idx   its index
```

- Every put sends `If-None-Match: *` (refuse to overwrite) and signs
  the body's SHA-256 (the bucket refuses damaged bytes). `objstore/s3.go` is a
  hand-written SigV4 client: five calls, no SDK.
- The ULID makes every upload's name unique, even for identical bytes,
  so a retry never shares a file with an attempt the sweep may be
  deleting.
- `<sha1>` is the pack's own trailer checksum. A download is checked
  against it before git ever sees the file.
- The binding marker holds the same id as `storage_binding.bucket`.
  [Section 9](#9-deletion-safety) explains why.
- An older sandbox may also hold `gitstack-seq/<number>` objects from
  the removed restore counter. Nothing reads them; the audit reports
  them as known leftovers.

---

## 4. The rules

**TL;DR.** Store objects before any row points at them; change refs in
exactly one function, as a compare-and-swap, fenced by a lease; never
let git tidy or delete on its own; never delete without a row that
proves it is safe.

Each rule: what, why, and the bug it prevents.

| # | Rule | Why | Bug it prevents | Where |
|---|---|---|---|---|
| 1 | **Bucket + Postgres is the truth.** A cache is never the only copy. | Caches are disposable. | Losing a server loses a ref's objects. | [design] |
| 2 | **Objects before refs.** Upload the pack, then commit the rows. | A crash at any point leaves old refs, or new refs with every object present. | A ref pointing at an object no one stored. | `CommitStep.prepared`, `Manager.Copy` [main] |
| 3 | **One commit point.** Every ref change goes through `refstore.Commit`. | One place to get atomicity, CAS and fencing right. | A writer that skips the checks. | lint + `TestOnlyCommitWritesRefRows` [main] |
| 4 | **Every ref change is a compare-and-swap.** "Move A to B only if it is still A." No row counts as absent. | A stale cache can only cause a refusal. | A stale server overwriting a newer ref. | `pendingUpdates` in `commit.go` [main] |
| 5 | **Writes hold the repo's lease, and `Commit` checks it** (holder, epoch, unexpired by Postgres's clock) in the same transaction. | One writer per repo; a paused server cannot commit after losing it. | Two servers interleaving writes; a zombie commit. | `lockFenced` [main] |
| 6 | **The hook fails closed.** Under a lease, git runs the lease's hooks folder and nothing else; the hook refuses without a token, or from another repo. | A writer that forgot to take the lease fails loudly. | Ref moves the truth never hears about. | `gitcmd.hooksFor`, `WriteForHook`, `RunHook` [main] |
| 7 | **Git never tidies on its own.** Every server git command gets `gc.auto=0`, `receive.autogc=false`, `maintenance.auto=false`; `gc`, `pack-refs`, `repack`, `maintenance` never run a hook. | `gc` and `pack-refs` send the hook a delete line for every loose ref they pack. | Housekeeping erasing every ref in Postgres. | `gitcmd.HousekeepingConfig`, `housekeepingCommands` [main] |
| 7b | **Delete cap.** One git process may delete at most 50 refs under a lease unless the operation declared a bulk delete. | A second guard behind rule 7. | Something that slips past rule 7. | `DefaultDeleteCap` [main] |
| 8 | **No object is deleted** except a purged repo's, a pack compaction fully copied into a newer one, or an upload that never committed, and none until it is 45 days old. | Deleting objects is where the dangerous race lives. | A push that saw an object, then cleanup deletes it. | [design], jobs [main] |
| 9 | **Every read checks its own work.** Each downloaded pack is verified (SHA-1 trailer, index checksum) before use. | Bytes can rot or get cut. | Serving damaged objects. | `fetchPack` [main] |
| 10 | **Deletes come from rows, never from a bucket listing**, and only from a bucket linked to this database by hand. | The deleting jobs ask Postgres what files are for; a wrong database must not mean "delete everything". | A dev database wiping the prod bucket. | Section 9 [main] |
| 11 | **Counters, not clocks, decide.** Checks and the tombstone cleanup compare `swaps` and `generation`; lease expiry is judged by Postgres's clock. | A clock that steps back must not make an old check look new. | Deleting a replaced pack before a check read its replacement. | `repo_checks` [main] |

Two smaller rules worth knowing:

- **Idempotent lines.** A ref line whose ref already holds its new value
  is dropped as done. git 2.39 sends a packed ref's delete through the
  hook twice; the second call must not fail its CAS.
- **`$old` comes from the cache, not from git.** A forced update sends
  all zeros as the old value. The commit step reads the cache's current
  value instead, so even a forced push is a real CAS.

The git behaviors these rules lean on are pinned as tests in
`internal/gitbehavior` [main], so a git upgrade that changes them fails
loudly.

---

## 5. Request flows

**TL;DR.** In the end state every write ends in the same commit step:
pack the new objects, upload, then one Postgres transaction. Every read
starts with one version check. Today, none of that is wired; the shadow
copies after the fact.

### 5a. End-state write: a push [main library, not wired]

![End-state push sequence](diagrams/05-write-flow.svg)

*Figure 5. A push in the end state. Steps 5 to 12 repeat for every ref
transaction git makes. ([source](diagrams/05-write-flow.excalidraw))*

Step by step, in words:

1. The client's POST reaches any server.
2. The server takes the repo's write lease (`BeginWrite` ->
   `AcquireLease`): `lease_epoch + 1`, expires in 30 s, renewed every
   10 s in the background.
3. It syncs its cache (section 7).
4. `git receive-pack` runs on the cache, as today: quarantine,
   pre-receive. [design] Pre-receive should check each pushed ref's CAS
   first, so a stale push gets a normal per-ref refusal; not built.
5. When git is about to move refs, it runs the `reference-transaction`
   hook in state `prepared`. The stub POSTs the lines, the lease token
   (`GITSTACK_LEASE_TOKEN`), the git command id and its git dir to the
   server's hook socket (`repocache.RunHook` -> `CommitStep.ServeHTTP`).
6. The commit step drops names it does not store (anything outside
   `refs/`, plus `refs/worktree/`, `refs/rewritten/`, `refs/bisect/`),
   applies the delete cap, and reads `$old` from the cache.
7. It reads every stored ref target from Postgres (never from the cache:
   the cache may hold a ref no row has).
8. `git rev-list --objects <new> ^<stored>` lists only what the bucket
   lacks; `pack-objects` packs it. If an object is missing, rev-list
   fails and the write is refused. That doubles as a connectivity check.
9. `BeginUpload` records the upload before the first byte.
10. Put `.pack`, then `.idx`.
11. `refstore.Commit`, one transaction: lock the `repo_state` row
    (`FOR UPDATE`), check the lease (fencing), read the named refs and
    check each CAS, bump `version`, upsert the refs, insert the
    `repo_packs` row, delete the upload record, insert a
    `repo_push_pending` row for receive-pack.
12. The hook exits 0. On any refusal it answers 409 and git aborts with
    `fatal: ref updates aborted by hook`. `Write.Refusal`/`Explain` say
    why (ref moved, lease lost, object missing, ...).
13. git moves the cache's refs and runs the hook again as `committed`.
    The cache's version advances only if the new version is exactly one
    more; otherwise the cache is marked dirty (section 7).
14. Post-receive's own `update-ref` calls go through 5 to 12 too. When
    it finishes it deletes the pending rows. If it never runs, the next
    lease holder is meant to replay them [design; not built].
15. `End` releases the lease. 16. The client gets its answer.

**A crash between steps 11 and 13** leaves Postgres moved and the cache
behind. The client may see an error for a write that happened (already
possible today if the server dies right after `update-ref`). The cache is
dirty, so the next sync rereads it.

### 5b. A land [today's code; end state per design]

![Land flow](diagrams/06-land-flow.svg)

*Figure 6. A land's ref writes and crash recovery.
([source](diagrams/06-land-flow.excalidraw))*

Today `landing.CommitLandPushing` [main] does: journal ref
(`refs/gitstack/staging/land-<ulid>`), pin restacked patchsets, optional
mirror push, then **the CAS on the base branch, the linearization
point**, then apply the journal's review records, then delete the
journal. `ReconcilePending` finishes or discards a half-done land from
its journal.

In the end state nothing inside changes: the same code runs on a cache
under the lease, and each `update-ref` is one commit step. The cost is
one upload plus one Postgres transaction per ref write; the design's
fallback, if lands get slow, is grouping them into one `update-ref
--stdin` transaction.

With the shadow today, the land ends with `settleSize`, which marks the
repo; one copy pass follows, however many refs moved.

### 5c. A read or clone: sync by version [main library, not wired]

![Read and sync flow](diagrams/07-read-sync.svg)

*Figure 7. How a read brings its cache up to date.
([source](diagrams/07-read-sync.excalidraw))*

The common case is one indexed read: `repo_state.version` equals the
version in the cache's `gitstack-cache` file, the cache is clean, and
the read proceeds. Otherwise one `REPEATABLE READ` snapshot gives the
version, the packs added since, and the ref rows changed since
(tombstones included), all from the same moment. Packs download to temp
names and are verified, `.pack` moves in before `.idx` (git ignores a
pack until its index exists), refs apply in two `update-ref --stdin`
transactions (deletes first, because one transaction cannot delete
`refs/heads/a` and create `refs/heads/a/b`), `HEAD` is set, and the new
version is recorded.

Clone and fetch run `upload-pack` on the synced cache. The two HTTP
halves of a fetch may hit different servers; a server that lacks a
wanted object syncs and tries again.

### 5d. Cold fill on a new server [main library, not wired]

![Cold fill](diagrams/08-cold-fill.svg)

*Figure 8. A server's first use of a repo, and eviction.
([source](diagrams/08-cold-fill.excalidraw))*

No state file means cold: `git init --bare`, then a full sync of every
live pack and every live ref. A repo with no row (purged) is refused and
its cache dropped. `Evict` deletes idle caches, least recently used
first, past `Options.Budget`, and never one in use or under this
server's lease. The design estimates the gitstack repo at about 10,000
refs and expects a cold fill in seconds; that is not measured yet.

---

## 6. Leases and fencing

**TL;DR.** A lease is three columns on `repo_state`: holder, epoch,
expiry. Taking it bumps the epoch. Every write checks holder + epoch +
"unexpired by Postgres's clock" inside its own transaction, so a server
that lost its lease cannot write, even if it does not know yet.

![Lease timeline](diagrams/10-lease-timeline.svg)

*Figure 10. Server A stalls and loses the lease; B takes it with a
higher epoch; A's late write is refused.
([source](diagrams/10-lease-timeline.excalidraw))*

| Operation | SQL shape | Code |
|---|---|---|
| Acquire | `UPDATE repo_state SET lease_holder=$me, lease_epoch=lease_epoch+1, lease_expires=clock_timestamp()+30s WHERE repo_id=$1 AND deleted_at IS NULL AND (lease_holder IS NULL OR lease_expires < clock_timestamp()) RETURNING lease_epoch` | `refstore.AcquireLease` |
| Renew | same holder and epoch, and still unexpired; extends by 30 s | `RenewLease` |
| Release | clears holder and expiry when holder and epoch still match | `ReleaseLease` |
| Fence | inside every write: `SELECT ... FOR UPDATE`, then compare | `lockFenced` (`Commit`, `ReplacePacks`), `SetDefaultBranch`, `DeletePendingPushes` |

How the holder side behaves (`repocache/lease.go`):

- `acquire` retries `ErrLeaseHeld` with jittered backoff, 5 ms doubling
  to 250 ms.
- `renew` runs every TTL/3 (10 s). A renewal refused as lost marks the
  hold lost. A renewal that just fails (network) retries every 2.5 s.
- `hold.Err()` reports lost once `validUntil` passes, where `validUntil`
  is the TTL counted from when the last renewal was **sent**. So the
  server gives up early, never late.
- Losing a lease never cancels work mid-commit: the commit step runs
  with `context.WithoutCancel`. The next git command fails to start
  (`gitcmd` checks `Lease.Err()`), and the fence refuses any commit.
- A late renewal never revives a lease: `RenewLease` requires the lease
  to be unexpired.

**Two outcomes people mix up:**

- **Lost** (A's own view): A's renewals stopped or were refused. A stops
  at its next git command.
- **Taken** (the row's view): after expiry, B's acquire bumped the epoch.
  Nothing can take a live lease. A's commits now fail the fence with
  `ErrLeaseLost`.

**Restart** [main]: the lease holder id is kept beside the caches
(`<scratch>/core/holder`, `hostname-<random>`), and a process writes as
that id plus its deployment (on Railway) or boot id. At start, after the
link check passes (`CheckLink`), a server frees every lease under its own
name (`refstore.ReleaseHolderLeases`), so a write its dead process left
does not wait out the 30 s TTL. Safe because the folder's instance lock
allows one live server per scratch folder. Never copy `holder` to another
server's scratch folder.

**Why not Postgres advisory locks:** they belong to a connection, so a
dropped connection frees the lock without the holder knowing, and they
give no epoch to fence with.

---

## 7. The cache

**TL;DR.** A cache is a bare repo plus a tiny state file
`{version, dirty}`. Sync makes it match one Postgres snapshot. If
anything is uncertain, the cache marks itself dirty and its next sync
rereads everything. Being wrong costs time, never correctness. [main
library; no cache serves requests yet.]

**What it holds:** `<root>/<repo id>.git`, a bare repo with the live
packs and refs; `gitstack-cache` with `{"version":V,"dirty":false}`.
In memory: in-use count, the current writer, and in-flight versions.

**A sync**, precisely (`syncLocked` + `syncFrom`):

1. One indexed read of `repo_state`. Clean, equal version, nothing in
   flight: done.
2. Otherwise a `REPEATABLE READ`, read-only snapshot: `PacksSince(V)`
   (packs with `seq > V`, each replaced pack swapped for the live end of
   its `replaced_by` chain) and `RefsSince(V)` (tombstones included).
3. Full read instead (`LivePacks` + `LiveRefs`, plus deleting cache refs
   that have no row) when the cache is cold, dirty, older than
   `tombstone_horizon`, or newer than the truth (a restored database).
4. If an incremental apply fails (say a ref with no row in a D/F
   conflict), retry as a full sync.

**Syncs and writers.** Syncs of one repo on one server run one at a
time. While this server's write holds a cache, reads skip syncing it (the
writer synced at the start and keeps it current). A writer whose lease
is lost stops counting as the writer.

![Cache version state machine](diagrams/13-cache-version.svg)

*Figure 11. How a cache's version moves during a write.
([source](diagrams/13-cache-version.excalidraw))*

**The dirty mark** is persisted to the state file before the commit
step answers git, so a server that dies mid-write leaves a cache its
successor rereads. Things that mark dirty: a commit whose `committed`
callback never comes, an `aborted` after Postgres committed, a version
gap, a CAS refusal, and refs that did not land as committed.

**When it is wrong:**

| Wrong how | What catches it | Result |
|---|---|---|
| Behind the truth | Version check on the next sync | Incremental sync |
| Holds a ref with no row | CAS refusal (marks stale) or full sync | Ref deleted from the cache |
| Missing objects the truth has, under a live lease | `whyMissing` in the commit step | `ErrInconsistent` (a fault, not retried) |
| Damaged pack bytes | Checksums on download | `ErrDamagedPack`, never placed |
| Housekeeping ran with hooks on and the truth lost a ref the cache kept | `landed` check after `committed` | A `repo_ref_anomalies` row, logged at error level with the old value; the check fails until resolved. The truth is never patched from a cache. |

---

## 8. Background jobs

**TL;DR.** Five jobs keep the bucket tidy and the truth honest:
compaction merges small packs, the orphan sweep deletes failed uploads,
the tombstone cleanup drops old tombstones and replaced packs, the purge
removes deleted repos, and the integrity checks rebuild repos from the
truth at three speeds. The three that delete work from rows only and
wait 45 days. A daily audit lists the bucket and only reports. All are
library code on [main]; the shadow runs them on schedules [main].

![Life of a pack file](diagrams/11-pack-lifecycle.svg)

*Figure 12. Every state a pack file passes through.
([source](diagrams/11-pack-lifecycle.excalidraw))*

| Job | Every | What it does | Code |
|---|---|---|---|
| Compaction | 1 h | Merge packs; tiered | `Manager.Compact`, `refstore.ReplacePacks` |
| Orphan sweep | 1 h check, runs daily | Delete uploads that never committed, 45 days old, from their upload records | `SweepOrphans`, `OldUploads`, `ClaimOrphans` |
| Tombstone cleanup | 1 h check, runs daily | Drop ref tombstones older than 7 days; delete replaced packs 45 days after their swap, once covered | `CleanTombstones` |
| Purge | 1 h check, runs daily | Remove repos deleted 45 days ago; finish purges that died midway | `Manager.Purge`, `refstore.Purge` |
| Audit | 1 h check, runs daily | List the whole bucket and log the files no row names, once a day by its last run in `storage_schedule`; deletes nothing | `Audit`, `Manager.AuditJob`, `refstore.ClaimSchedule` |
| Connectivity check | 15 min | Rebuild each due repo, `git fsck --connectivity-only` | `Checker.CheckWritten` |
| Full check | 1 h check, runs daily | Rebuild every repo, `git fsck --full`, once a day by its last run in `storage_schedule` | `Checker.CheckAll`, `Checker.CheckAllIfDue` |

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

One run: plan with no lock; download the chosen packs into a scratch
repo and verify each; list every object in their indexes and
`pack-objects` exactly that union (unreachable objects included: this is
copying, not garbage collection); run `git index-pack` on the result in
an empty repo, which decodes every object, and require the same object
list; record and upload under a fresh name; then **take the lease for
the swap only**. `ReplacePacks` inserts the new row, marks the old ones
`replaced_by`, bumps `swaps`, and refuses unless every old pack is still
live (`ErrPacksChanged`) or if the sweep claimed the upload.

The new pack's `seq` is the highest `seq` it replaces. That one trick
keeps caches right: a cache that lacks any old pack has a version below
that pack's `seq`, so it finds the new pack among "packs added since";
a cache that has all of them already holds every object. Compaction
changes no ref and no version.

### Orphan sweep

An upload whose commit never came leaves files no pack row lists. The
sweep never lists the bucket. It reads the upload records older than 30
days (`OldUploads`, by Postgres's clock) and, per repo, calls
`ClaimOrphans` under the repo's row lock: a recorded file that no pack
row (live or replaced) names is **claimed** into `repo_pack_sweeps`.
Only then does it delete the two files each claimed record names
(`.pack` and `.idx`), then the records. A file no record names is never
touched; the audit reports it. The claim
closes the race with a stalled writer: its late `Commit` sees the claim
and is refused (`ErrPackSwept`, retryable, with a fresh name).

### Tombstone cleanup

Ref half: drop tombstones older than 7 days (by `changed`) and raise
`tombstone_horizon` to the newest version dropped. A ref tombstone is a
row, so it keeps this shorter age. Pack half: for each pack replaced
more than 45 days ago, delete the two files its row names and then the
row, but only if a full check has passed on a snapshot that already
showed the swap (`replaced_swap <= repo_checks.full_swaps`), and the
`replaced_by` chain ends at a live pack whose files are present. The
age covers any sync still reading the old files.

### Purge

For a repo with `deleted_at` older than 45 days and no live lease: one
transaction deletes all its rows (refs, packs, pending, uploads, sweeps,
anomalies, checks, shadow record, state) and inserts `repo_purged`; then
every file under `repos/<id>/` is deleted; then `repo_purged.files_deleted_at`
is set and the local cache dropped. That prefix listing is the one
listing any delete follows: the rows that named the files are gone by
then, `repo_purged` is the evidence, and repo ids are never reused. A
purge that dies between rows and files leaves `files_deleted_at` unset,
and the next purge pass finishes it (`UnfinishedPurges`). `Restore`
(clear `deleted_at`) and `Purge` cannot both win: both take the row
lock.

### Integrity checks: three speeds and the generation counter

Each check rebuilds the repo in a throwaway bare repo from Postgres and
the bucket alone (never a cache, never the volume), checks every live
ref's target is in a pack, runs fsck, and fails on any open anomaly. It
also counts the repo's bucket files with neither a pack row nor an
upload record (`Unrecorded`): they fail nothing, and nothing deletes
them.

| Speed | When due | Check |
|---|---|---|
| After copy | Every copy | Rows == snapshot; counts on two misses in a row |
| 15 min | Never passed, failed since, `version` moved, or `swaps` rose | `fsck --connectivity-only` |
| Daily | Always | `fsck --full` |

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
about the bucket: a dev database pointed at the prod bucket, two
environments sharing a bucket, a restore. Those are rare, so the answer
is cheap settings and simple rules: soft delete and per-environment
buckets at the provider; in the code, deletes from rows only, one
45-day age, a manual pause, a link made by hand, and a listing that
only reports.

![Deletion safety layers](diagrams/12-deletion-safety.svg)

*Figure 13. Each layer a delete must pass, and which are built.
([source](diagrams/12-deletion-safety.excalidraw))*

**At the provider** [design, step 6]:

1. **Soft delete, 30 days.** The bucket keeps every deleted object for
   30 days (Tigris soft delete). The main net: any wrong delete can be
   undone, and the integrity checks notice a file a row names going
   missing within 15 minutes.
2. **A bucket and keys per environment.** Dev and sandbox never get
   production keys. The app servers' key cannot delete; only the
   cleanup jobs' key can.

**In the code** [main]:

3. **Rows, never a listing.** The sweep deletes the files its upload
   records name; the tombstone cleanup, the files of the replaced pack
   rows; the purge, everything under a purged repo's own prefix, once
   its rows are gone and `repo_purged` lists it. A file no row names is
   never deleted. `TestDeletingJobsListOnlyAPurgedPrefix` fails if any
   deleting job lists anything else.
4. **One age: 45 days.** Unfinished uploads, replaced packs and deleted
   repos all wait `repocache.MinDeleteAge`, by Postgres's clock. It is
   Railway's PITR window ("roughly 4 weeks") plus two weeks, so even a
   restore to the far end of the window leaves two weeks before a
   restored database's wrong rows come due.
   `GITSTACK_STORAGE_DELETE_AGE` shortens it for tests and labs.
5. **The pause.** `gsadmin storage pause-deletes --reason ...` stops
   all three jobs; each checks right before it deletes, and logs what
   it would have deleted. `resume-deletes` lists that, then asks. Only
   an operator sets it: before using a restored database.
6. **Linking by hand, to one database.** The marker `gitstack-binding`
   and `storage_binding` hold one id and the identity of the database
   the link was made for (its cluster's system identifier and its
   name), so a copy of the database, which carries the row, is not
   linked. Only `gsadmin storage bind` writes them: whichever half is
   missing. It refuses when both exist and differ, refuses a marker
   that is not this database's own unless you `--adopt` it by typing
   its id back, and needs `--force` for a bucket with no marker whose
   first `repos/` key no row names. The server reads the marker by name
   at start: another database's marker, or a copy's, stops the storage
   core; no marker starts it unlinked, with every delete refused,
   `NOT LINKED` in the status and a Not linked banner on
   `/admin/storage`. Every deleting job calls `VerifyBinding` first.
   The sandbox and the e2e run bind themselves.
7. **The audit.** `Audit` lists the whole bucket, once a day (by its
   last run, kept in Postgres) and on `gsadmin storage doctor`, and
   reports what no row names (and old `gitstack-seq/` objects as known
   leftovers). It never deletes or blocks.
8. **Caps.** A sweep that would delete more than 10,000 files, or touch
   more than half the database's repos (above a floor of 3), deletes
   nothing and logs an error.
9. **Deletes on per deployment.** Nothing is deleted unless
   `GITSTACK_STORAGE_DELETES=on` (production, the sandbox and the e2e
   run). Off, every deleting job runs dry and logs what it would
   delete, and the status, the doctor and `/admin/storage` say "deletes
   off (this deployment)". A database copy must never run with the real
   bucket and deletes on.
10. **A purge looks first.** Before purging a due repo it lists that
    repo's own prefix; a file newer than the delete (a restored
    undelete) makes it refuse, log an error and record a
    `used-after-delete` anomaly the doctor shows, until an operator
    restores the repo or resolves the anomaly.
11. **The age has a floor.** `GITSTACK_STORAGE_DELETE_AGE` under 45
    days needs `GITSTACK_DEV_AUTH`; the server logs the age and the
    deletes switch at start.

**The restore counter is gone.** An earlier version detected a restore
itself, with a storage sequence in Postgres mirrored into the bucket as
`gitstack-seq/` objects. It was a lot of moving parts for a rare event
that rules 1, 4 and 5 already cover, so it was removed.

`TestADatabaseThatDoesNotKnowTheBucketDeletesNothing`
(`repocache/emptydb_test.go`) points a fresh database at a full bucket,
binds it by mistake, even gives it rows for the same repos, and checks
that every file survives. `TestARestoredDatabaseDeletesNothing`
(`repocache/guard_test.go`) does the same with a copy of the database
from an earlier moment.

One consequence you should know: **the shadow never re-uploads a pack it
thinks the bucket has.** A copy decides what to upload against the rows,
not the bucket. If a file vanishes from the bucket, the copy will not
notice; the integrity check will (lab 9). The repair today is restoring
the file by hand (from the soft delete, after the flip).

---

## 10. Failure modes

**TL;DR.** In shadow mode every failure leaves the volume (the truth)
untouched and requests unaffected; the shadow waits, retries, and says
so in `gsadmin storage status`. In the end state, failures turn into
refusals and retries, never a ref pointing at a missing object.

| Failure | Shadow today [main] | End state [design + main library] | How you see it |
|---|---|---|---|
| Postgres down at start | Server starts; shadow retries the connection with backoff (to 30 s); markers queue | Every read and write fails (Postgres is the truth) | status header `not connected: ...`, repos `behind`; log `storage shadow: cannot reach the storage` |
| Postgres down mid-run | Copies fail, keep markers, back off to 1 min | Same as above | status `behind`, `failed copies` counter, `repo_shadow.copy_error` |
| Bucket down at start | Same as Postgres: the link check cannot read the marker, so the core does not start; pushes still succeed | Writes refused at upload; reads of warm caches still work until a sync needs a pack | status `not connected: ... binding marker ...` |
| Bucket down mid-run | Copy fails at the upload, retries; requests unaffected (`mage storage e2e` measures pushes at ~0.56 s during its outage) | Commit step refuses with `upload failed`; git aborts the push | status `behind; the last copy failed: ... upload ...` |
| Crash after upload, before commit | Upload record + files remain; marker remains; the restart frees the lease and copies again under a new file name | Same: the truth is unchanged, the upload is the sweep's after 45 days | `repo_pack_uploads` row, two files with the same sha1 in the bucket |
| Crash after Postgres commit, before git updates the cache | n/a (the copy has no cache) | Truth moved, cache dirty; caller may see an error for a write that happened; pending-push rows remain | Next sync is full |
| Lease lost mid-operation | Copy's commit refused (`ErrLeaseLost`), retried | `hold.Err()` stops the next git command; fence refuses any commit | Refusal reason `write lease lost` |
| A bucket file vanishes | Copies do not notice; checks fail and stay failing | Sync or check fails on download | status `mismatched`, `connectivity check: ... not found` (lab 9) |
| Disk fills | Copies, checks and maintenance wait while the volume has < 2x low-water free, or scratch lacks room; scratch on the volume disables the shadow | Cache eviction budget | log `copy postponed`, `check postponed` |
| Clock jumps | Leases and every delete age use Postgres's clock; checks and pack deletes use counters | Same | A server clock that jumps changes no delete decision. Data stays safe. |
| Database restored to the past | Rows behind the bucket: caches newer than the truth read everything; unrecorded files are never deleted; nothing the wrong rows name comes due for 45 days; the operator pauses deletes by hand | Same, plus the soft delete; a ref journal is optional (design: Recovering after a Postgres restore) | status `DELETES PAUSED ... by <admin>`; the audit's unrecorded counts |
| Bucket never linked | Copies and checks run; every delete refused | Same | status `NOT LINKED: ...`, doctor `not_linked` |

---

## 11. Where is the code

**TL;DR.** Three storage packages, one git-command package and one
shadow package. One line each.

### [main] `internal/storage/objstore`

| File | What |
|---|---|
| `objstore.go` | `Store` interface: `Put` (write-once, SHA-256), `Get`, `GetRange`, `List`, `Delete` |
| `open.go` | `Open(GITSTACK_OBJSTORE)`: `file://` or `s3://` |
| `s3.go` | The SigV4 S3 client, `If-None-Match: *`, checksums, stall watchdog |
| `dir.go` | Folder-backed store for tests |
| `faulty.go` | Fault injection wrapper |
| `contract_test.go`, `s3_fault_test.go` | One contract for every backend; MinIO fault tests |

### [main] `internal/storage/refstore`

| File | What |
|---|---|
| `refstore.go` | `Open` (+ migrations), `CreateRepo`, `State`, `SetDefaultBranch`, `MarkDeleted`, `StoredTargets` |
| `commit.go` | **`Commit`**, `pendingUpdates` (the CAS), `lockFenced` (the fence) |
| `lease.go` | `AcquireLease`, `RenewLease`, `ReleaseLease`, `LeaseLive` |
| `snapshot.go` | `Snapshot` (REPEATABLE READ): `RefsSince`, `LiveRefs`, `PacksSince`, `LivePacks`, `AllPacks` |
| `compact.go` | `LivePacksAged`, `ReplacePacks` (the swap) |
| `sweep.go` | `BeginUpload`, `OldUploads`, `ClaimOrphans`, `EndUploads`, binding rows |
| `tombstones.go` | `DropTombstonesOlderThan`, `ReplacedPacksOlderThan`, `DropReplacedPack` |
| `purge.go` | `PurgeDue`, `Purge`, `IsPurged`, `PackFilesNamed`, `UnfinishedPurges`, `PurgeFinished` |
| `guard.go` | The delete pause: `DeletesPause`, `PauseDeletes`, `ResumeDeletes` |
| `checks.go` | `CheckBasis`, `RecordCheck`, `FailCheck`, `CheckDue` |
| `anomalies.go`, `pending.go`, `repos.go` | Anomaly rows, pending pushes, repo listing |
| `seam_test.go` | `TestOnlyCommitWritesRefRows` |
| `shadow.go` [main] | `repo_shadow` records, `Connect` (no migrations, for gsadmin), `ReleaseHolderLeases` |
| `inspect.go` [main] | Read-only views for the debugging tools: raw rows, file accounts, the hook-log slice, and the queries an operator runs by hand |

### [main] `internal/storage/repocache`

| File | What |
|---|---|
| `repocache.go` | `Manager`, `New` (checks the link first), `Open`, the sync |
| `binding.go` | `Bind` (the manual link), `CheckLink` (at start), `VerifyBinding`, `BindingKey` |
| `deletes.go` | The rules every deleting job follows, and `MinDeleteAge` |
| `guard.go` | `pauseStands`: the pause check right before a delete |
| `audit.go` | `Audit` and `AuditJob`: the one whole-bucket listing, a report only |
| `write.go` | `BeginWrite`, `Write` (token, `Refusal`, `Explain`, `Resync`, `End`), the dirty mark |
| `commitstep.go` | **`CommitStep`**: the hook handler, upload, refusal reasons, crash points |
| `hookhttp.go` | Hook HTTP route and `RunHook`, the stub's side |
| `lease.go` | `hold`: acquire with backoff, renew, lost detection |
| `pack.go` | Pack names, `fetchPack` + verification, `putFile` |
| `compact.go`, `sweep.go`, `tombstones.go`, `purge.go` | The four maintenance jobs |
| `integrity.go` | `CheckIntegrity`, `CheckIntegrityFull`, `CheckCopy` |
| `jobs.go` | `MaintenanceJobs`, `Checker` and its schedules |
| `evict.go` | `Sync`, `Evict` |
| `shadow.go` [main] | `ReadVolume`, `Copy`, `Rebuild`, `DiffRefs` |
| `emptydb_test.go` | The wrong-database test |
| `deletes_test.go` | `TestDeletingJobsListOnlyAPurgedPrefix` |

### [main] `internal/storage/pgtest`

A fresh database per test package on `GITSTACK_TEST_DATABASE_URL`
(default: `gitstack-pg`), dropped afterwards.

### [main] `internal/gitcmd`

| File | What |
|---|---|
| `lease.go` | `Lease` interface, `WithLease`, `GITSTACK_LEASE_TOKEN`, `GITSTACK_GIT_COMMAND` |
| `run.go` | `HooksDisabled`/`HooksEnabled`/`HooksOff`, `hooksFor` (fail closed), `housekeepingCommands`, `HousekeepingConfig`; `WithBackground` (nice, one pack thread) |

Also [main]: `internal/gitbehavior` (git probes) and
`gitserver/local/gcjob.go` (`StartScheduledGC`: gc under the repo lock,
hooks off, instead of automatic gc).

### [main] the operator view and the tools

| Path | What |
|---|---|
| `internal/server/gitserver/local/storageview/` | `Open`, `StorageStatus`, `explain`, `doctor` and `history` (read only), and every problem's fix and playbook link |
| `internal/server/gitserver/local/storagecore/` | `Install`, the commit step, the jobs' wiring, `HolderID` and `ProcessHolder` |
| `internal/server/gitserver/storage.go` | The `Storage` contract and report types |
| `internal/server/httpapi/admin_storage.go` | `GET /api/v1/admin/storage`, `POST .../check`, `.../maintain`, `.../pause-deletes`, `.../resume-deletes`, `.../bind`, `GET .../pending-deletes` (admin only) |
| `internal/server/httpapi/admin_storage_inspect.go` | `GET .../explain`, `.../doctor`, `.../history` (admin only, read only) |
| `ui/server/admin_storage_handler.go`, `ui/views/admin_storage.templ` | The admin console's `/admin/storage` pages |
| `cmd/gsadmin/commands_storage.go` | `gsadmin storage status / check / maintain / pause-deletes / resume-deletes / pending-deletes / bind / rebuild` |
| `cmd/gsadmin/commands_storage_inspect.go` | `gsadmin storage explain / doctor / history` |
| `magefiles/storage_shell.go` | `mage storage psql` and `mage storage bucket`, sandbox and `--env prod` |
| `internal/server/config/runtime.go` | `GITSTACK_STORAGE*` variables |
| `magefiles/storage.go` | the sandbox's storage settings (and its `gsadmin storage bind`), `storage e2e` |
| `test/integration/storage_core_e2e_test.go` | `TestStorageCoreE2E` |

---|---|
| `internal/server/gitserver/local/shadow/shadow.go` | `Start`, `Changed`, `Deleted`, `copyRepo`, `Reconcile`, `StorageStatus`, `HolderID` |
| `internal/server/gitserver/local/shadow/queue.go` | Marker files, settle, backoff, first-copy pacing |
| `internal/server/gitserver/local/shadow/inspect.go`, `history.go`, `problems.go` | `explain`, `doctor` and `history` (read only), and every problem's fix and playbook link |
| `internal/server/gitserver/local/sizes.go` | The four hook points |
| `internal/server/gitserver/storage.go` | The `Storage` contract and report types |
| `internal/server/httpapi/admin_storage.go` | `GET /api/v1/admin/storage`, `POST .../copy`, `.../check`, `.../maintain`, `.../pause-deletes`, `.../resume-deletes`, `.../bind`, `GET .../pending-deletes` (admin only) |
| `internal/server/httpapi/admin_storage_inspect.go` | `GET .../explain`, `.../doctor`, `.../history` (admin only, read only) |
| `ui/server/admin_storage_handler.go`, `ui/views/admin_storage.templ` | The admin console's `/admin/storage` pages |
| `cmd/gsadmin/commands_storage.go` | `gsadmin storage status / check / copy / maintain / pause-deletes / resume-deletes / bind / rebuild` |
| `cmd/gsadmin/commands_storage_inspect.go` | `gsadmin storage explain / doctor / history` |
| `magefiles/storage_shell.go` | `mage storage psql` and `mage storage bucket`, sandbox and `--env prod` |
| `internal/server/config/runtime.go` | `GITSTACK_STORAGE*` variables |
| `magefiles/storage.go` | `sandbox up --storage` (and its `gsadmin storage bind`), `storage e2e` |
| `test/integration/storage_e2e_test.go` | `TestStorageShadowE2E` |
| `gitserver/contracttest/shadow_test.go` | `TestLocalShadowed`: the contract suite with the shadow on |

---

## 12. Hands-on labs

**TL;DR.** Nine labs (2, 5, 6, 10 and 13 were the shadow's and went with
it; the rest keep their numbers), about 90 minutes. Labs 1 to 11 were first run on
2026-10-18 against the shadow branch's tip `0730e056`; labs 13 and 14,
and every command that now uses `mage storage psql`, `mage storage
bucket`, `gsadmin storage explain`, `doctor` or `history`, were run on
2026-10-18 against the `storage-tools` stack. The outputs quoted are
real; ids, hashes and times will differ on your machine. Run them from
the root of a worktree on current `main` (never a subfolder). Docker
commands need Colima running.

**Two shortcuts replace the old setup block.** `mage storage psql
[flags] [query]` runs psql on this worktree's sandbox database (no query
opens a shell), and `mage storage bucket [mc args]` runs MinIO's `mc` on
the sandbox's bucket prefix: every path you give it is relative to the
prefix, and no arguments lists it. Both read the database name, the
bucket and the prefix from `dev/sandbox/server/sandbox.env`, so there is
nothing to paste. The runbook's
[Looking at the storage by hand](../../operations/storage.md#looking-at-the-storage-by-hand)
has the details, and the production design.

**Setup for the labs that need the repo's id and its volume path**
(paste once per shell, after lab 1; zsh or bash):

```sh
RID=$(mage storage psql -tA "SELECT id FROM repos WHERE namespace = 'dev' AND name = 'sandbox'")
REAL=$(GITSTACK_ENV_FILE=dev/sandbox/server/sandbox.env \
       dev/bin/gitstack-server dev repo-path --repo dev/sandbox)
echo "$RID"; echo "$REAL"
```

`REAL` is the volume's bare repo of `dev/sandbox`; `RID` its repo id.
(mage prints an `elapsed:` line on stderr; `$(...)` keeps only stdout.)

### Lab 1. Bring it up (5 min)

```sh
mage db up && mage minio up
mage sandbox up --storage
./dev/sandbox/gsadmin storage status
./dev/sandbox/gsadmin storage doctor
```

Expect the last lines of `up` to include
`storage: shadow on (database gitstack_sandbox_<port>, s3://gitstack-sandbox/sandbox-<port>/)`,
and the status:

```
storage shadow: ready
  queued 0, copies 5, failed copies 0, unreported changes 0 (since the server started)
  hook log: on since 26s ago; 14 calls, 14 lines, 0 queued; 8 changes checked
  hook log: 14 entries and 0 gaps in the last 14 days; hook missed 0, unverified (hook gap) 0 (ever)

REPO             STATE     REFS  VERSION  LAST COPY  LAST CHECK  LAST FULL CHECK
demo/acme-infra  matching  22    1        23s ago    never       never
demo/acme-pay    matching  79    1        25s ago    never       never
demo/acme-web    matching  27    1        23s ago    never       never
dev/sandbox      matching  9     2        13s ago    never       never
```

The doctor checks every invariant and starts with
`storage doctor: healthy; 19 checks, 0 failed, 0 problems`, then one
`ok` line per check, among them `bucket linked  the bucket's marker
equals storage_binding`: `up` ran `gsadmin storage bind` for you, and
its last lines include
`ok: linked: wrote the bucket's marker and the database's binding, id <id>, database <system identifier>/gitstack_sandbox_<port>`
(a later `up` prints `ok: already linked, ...`). The sandbox also sets
`GITSTACK_STORAGE_DELETES=on`, so its jobs delete for real; without it
the status would open with `deletes off (this deployment)`.

Look at: `VERSION 2` for `dev/sandbox` (sometimes 1), even though the
seed made many git writes. The seed creates the repo, then pushes the
demo stack and carves its reviews in one burst. When the create's copy
runs before the push, that is two copies, versions 1 and 2; when the
whole seed settles into one copy, it is version 1 (a `mage sandbox
reset` for this guide gave 1, a first `up` gave 2). Either way the
version counts commits to Postgres, not git writes. Also run
`grep '"storage shadow' dev/sandbox/server/server.log` to see
`connected`, `first copy of a repo` and `copied` lines.

### Lab 3. Read the rows (10 min)

```sh
mage storage psql '\dt'
mage storage psql "SELECT s.name, r.version, r.default_branch, r.lease_holder, r.lease_epoch, r.swaps
   FROM repo_state r LEFT JOIN repo_shadow s USING (repo_id) ORDER BY s.name"
mage storage psql "SELECT version, name, left(target, 12) AS target, changed
   FROM repo_refs WHERE repo_id = '$RID' ORDER BY version DESC, name"
mage storage psql "SELECT file, seq, bytes, objects, replaced_by FROM repo_packs
   WHERE repo_id = '$RID' ORDER BY seq"
mage storage psql "SELECT * FROM storage_binding"
mage storage psql "SELECT name, copied_at, copied_version, copy_error, check_kind FROM repo_shadow"
mage storage psql "SELECT * FROM repo_pack_uploads"
./dev/sandbox/gsadmin storage explain -v dev/sandbox
```

What to notice:

- `\dt` lists 17 tables: the 16 of [section 3](#3-table-structure) plus
  goose's `refstore_goose_version`.
- `lease_holder` is empty between copies; `lease_epoch` equals the
  number of times the lease was taken (one per copy).
- The refs at your push's version (3 with the seed at 2) are exactly
  what your push changed; the seed's versions hold the rest.
- One `repo_packs` row per copy that uploaded, `seq` = that version.
- `repo_pack_uploads` is empty: every upload committed.
- `explain -v` prints the same rows as tables (REFS, PACK ROWS, UPLOAD
  RECORDS, REPO_CHECKS), plus every bucket file matched to its row, the
  newest hook-log lines with their git command ids, and the queue's
  marker and memory. Use it instead of the queries once you know what
  they show.

### Lab 4. Look in the bucket (5 min)

```sh
mage storage bucket ls --recursive
mage storage bucket cat gitstack-binding
mage storage psql -tA "SELECT bucket FROM storage_binding"
# list the objects in one pack's index (pick any .idx key from the listing):
mage storage bucket cat repos/$RID/packs/<file>.idx | git show-index | head -3
```

Expect `gitstack-binding` at the top (the bind `up` ran wrote it), then
`repos/<id>/packs/<sha1>-<ulid>` pairs. The marker's id equals
`storage_binding.bucket`. A sandbox made before the restore counter was
removed also has `gitstack-seq/` objects; the doctor lists them under
`known leftovers`, and nothing reads them. `show-index` prints
`<offset> <object id> (<crc>)` lines. `explain -v`'s BUCKET FILES table
lists the same keys with the row that accounts for each (`live`,
`replaced`, `upload`, `swept`, or `UNRECORDED`).

Now take the link away and put it back, the way an operator links a new
environment:

```sh
mage storage bucket rm gitstack-binding
./dev/sandbox/gsadmin storage status | head -1
./dev/sandbox/gsadmin storage maintain
grep "refused: the bucket is not this database's" dev/sandbox/server/server.log | tail -1
./dev/sandbox/gsadmin storage bind
./dev/sandbox/gsadmin storage bind
```

Expect the status to open with

```
NOT LINKED: every delete is refused until `gsadmin storage bind` links the bucket to the database (repocache: not linked: run gsadmin storage bind: marker "", database "<id>")
```

then `maintain` succeeding while each deleting job logs that it refused, then
`ok: linked: wrote the bucket's marker with the database's binding id <id>, database <system identifier>/<name>`
and, the second time, `ok: already linked, ...`. The bucket already holds
the sandbox's copies, which this database recorded, so no `--force` is
needed; a bucket holding files no row names would need it. The server never
writes the marker itself; only the bind does.

### Lab 7. Run the checks and the jobs on demand (5 min)

```sh
./dev/sandbox/gsadmin storage check                 # the 15-minute check, every repo
./dev/sandbox/gsadmin storage check --full dev/sandbox
./dev/sandbox/gsadmin storage maintain              # compaction, sweep, tombstones, purge
mage storage psql "SELECT s.name, c.generation, c.passed_version, c.passed_swaps, c.full_swaps, c.full_at
   FROM repo_checks c JOIN repo_shadow s USING (repo_id) ORDER BY s.name"
```

Expect `LAST CHECK 0s ago` for every repo, `LAST FULL CHECK` only for
`dev/sandbox`, and a `repo_checks` row per repo with `generation 0`.
`explain dev/sandbox` now reads
`15-minute check: passed 0s ago (version N); full check: passed 0s ago (swaps 0)`.
`maintain` prints `ok: ran compaction, the orphan sweep, the tombstone
cleanup and the purge`; on a fresh sandbox it changes nothing (no pack
is an hour old, nothing is 45 days old). To see compaction, come back
after an hour with four or more small copies of one repo and run
`maintain` again, then look for `replaced_by` in `explain -v`'s PACK
ROWS (not verified for this guide).

### Lab 8. Rebuild a repo from the truth alone (5 min)

```sh
T=$(mktemp -d "${TMPDIR:-/tmp}/lab.XXXX")
./dev/sandbox/gsadmin storage rebuild --compare "$REAL" dev/sandbox "$T/rebuilt.git"
git -C "$T/rebuilt.git" log --oneline -3 main
rm -rf "$T"
```

Expect:

```
rebuilt dev/sandbox (<id>) into <T>/rebuilt.git from Postgres and the bucket alone:
  12 refs, 3 packs, version 3, HEAD main; git fsck --full clean
a clone of the rebuild matches <REAL>: all 12 refs equal, HEAD main
```

This is the flip's promise in one command: the volume could be rebuilt
from Postgres and the bucket.

### Lab 9. Break a pack and watch the check fail (10 min)

```sh
KEY=$(mage storage bucket ls repos/$RID/packs/ | awk '/\.pack$/ {print $NF; exit}')
mage storage bucket cp repos/$RID/packs/$KEY lab-backup/x.pack
mage storage bucket rm repos/$RID/packs/$KEY
./dev/sandbox/gsadmin storage check dev/sandbox; echo "exit=$?"
./dev/sandbox/gsadmin storage explain dev/sandbox
mage storage psql "SELECT generation, passed_version, full_swaps FROM repo_checks WHERE repo_id = '$RID'"
```

Expect `mismatched`, `connectivity check: repocache: integrity check
failed: ... objstore: not found: repos/.../<KEY>`, exit 1, and
`generation 1` with `passed_version` and `full_swaps` NULL (coverage
withdrawn). `explain` names it as a problem with its fix:

```
  FAIL  dev/sandbox: The connectivity check failed 0s ago: ... objstore: not found: repos/<RID>/packs/<KEY>. A bucket file a row names is missing; restore it from a backup, then check again.
        run:  gsadmin storage check dev/sandbox
        read: docs/guides/cloud-storage/README.md#an-integrity-check-failed
```

Note that a new push will **not** heal this: copies trust the rows.
Restore the file and check again:

```sh
mage storage bucket cp lab-backup/x.pack repos/$RID/packs/$KEY
mage storage bucket rm --recursive --force lab-backup/
./dev/sandbox/gsadmin storage check dev/sandbox
./dev/sandbox/gsadmin storage check --full dev/sandbox
mage storage psql "SELECT generation, passed_version, full_swaps FROM repo_checks WHERE repo_id = '$RID'"
```

Expect `matching`; `generation` stays 1 (it only rises), the pass is
recorded against it.

### Lab 11. Delete and purge (10 min)

Shorten the delete age first (default 45 days; it is one age for the
sweep, the tombstone cleanup and the purge alike):

```sh
echo 'GITSTACK_STORAGE_DELETE_AGE="1m"' >> dev/sandbox/server/sandbox.env
mage sandbox reload
D=$PWD; T=$(mktemp -d "${TMPDIR:-/tmp}/lab.XXXX")
(cd "$T" && "$D/dev/sandbox/gs-as" dev repo create lab-purge)
```

`gs repo create` runs in an empty temporary folder, so it does not touch
the sandbox checkout. Then:

```sh
sleep 4; ./dev/sandbox/gsadmin storage status dev/lab-purge     # matching, 0 refs
./dev/sandbox/gs-as dev repo delete --force dev/lab-purge
sleep 4; ./dev/sandbox/gsadmin storage status | tail -3
mage storage psql "SELECT s.name, r.repo_id, r.deleted_at FROM repo_state r JOIN repo_shadow s USING (repo_id)
   WHERE r.deleted_at IS NOT NULL"
```

Expect `dev/lab-purge  deleted` and
`gone from the volume; the purge removes it after <time>`. After a
minute:

```sh
./dev/sandbox/gsadmin storage maintain
mage storage psql "SELECT * FROM repo_purged"
grep "repocache: purged" dev/sandbox/server/server.log | tail -1
sed -i '' '/GITSTACK_STORAGE_DELETE_AGE/d' dev/sandbox/server/sandbox.env && mage sandbox reload
rm -rf "$T"
```

Expect a `repo_purged` row for the id with `files_deleted_at` set (the
purge finished its files too) and no `repo_state` row; the log line
reads `repocache: purged` with the repo id and `"files":0` (an empty
repo uploads no pack).

### Lab 12. The scripted end-to-end run (5 min, mostly waiting)

```sh
mage storage e2e
```

About 90 s. It boots its own storage-on server over its own database and
its own MinIO container, and drives: repo creates, a three-review stack,
a mid-stack amend, a lock-free comment, a squash land and a rebase land,
a server revert, a clone-free API commit, a GitHub import and pull, many
concurrent pushes, a kill mid-copy, a MinIO outage while pushing, a
delete and purge, and finally a full check and a rebuild of every repo
compared ref for ref. Expect `--- PASS: TestStorageShadowE2E` and the
step lines (`=== ...`). Read `test/integration/storage_e2e_test.go` next
to the output; it is the best map of what the shadow promises.

### Lab 14. Pause deletes (10 min)

The pause stops the three deleting jobs; while it stands they report
what they would delete and delete nothing
([section 9](#9-deletion-safety), rule 5). Only an operator sets it,
before using a database restored from a backup, say. To have something
to delete, make a repo due for purge, as in lab 11:

```sh
echo 'GITSTACK_STORAGE_DELETE_AGE="1m"' >> dev/sandbox/server/sandbox.env
mage sandbox reload
D=$PWD; T=$(mktemp -d "${TMPDIR:-/tmp}/lab.XXXX")
(cd "$T" && "$D/dev/sandbox/gs-as" dev repo create lab-pause)
sleep 4; ./dev/sandbox/gs-as dev repo delete --force dev/lab-pause
sleep 62
```

Pause, then let the jobs run:

```sh
./dev/sandbox/gsadmin storage pause-deletes --reason "lab 14"
./dev/sandbox/gsadmin storage maintain
grep "the purge deleted nothing" dev/sandbox/server/server.log | tail -1
./dev/sandbox/gsadmin storage doctor | grep -E 'deletes|PAUSED|paused'
```

Expect the first line `DELETES PAUSED since 0s ago by ops: lab 14`,
`maintain` succeeding, the log line
`repocache: deletes are paused; the purge deleted nothing` with the
repo's id, and the doctor's `FAIL  deletes allowed  paused by ops: lab
14` with a `WARN  Deletes are paused (storage-wide) ...` problem whose
fix is `gsadmin storage resume-deletes`. The admin console's
`/admin/storage` page shows the same pause as a banner.

Resume. It lists what the jobs would delete first, and refuses without a
terminal or `--yes`:

```sh
./dev/sandbox/gsadmin storage resume-deletes </dev/null; echo "exit=$?"
./dev/sandbox/gsadmin storage resume-deletes --yes
./dev/sandbox/gsadmin storage maintain
grep "repocache: purged" dev/sandbox/server/server.log | tail -1
sed -i '' '/GITSTACK_STORAGE_DELETE_AGE/d' dev/sandbox/server/sandbox.env && mage sandbox reload
rm -rf "$T"
```

Expect `pending deletions: 0 files ... purge: 1 repos` with the repo's
id and `(0 files)`, then
`refusing to resume deletes without confirmation; ... pass --yes` and
`exit=1`; the second run ends `ok: deletes resumed (they were paused by
ops: lab 14)`, and the next `maintain` purges the repo
(`repocache: purged`).

### Clean up

```sh
mage sandbox destroy     # drops gitstack_sandbox_<port> and the bucket prefix
```

Leave `gitstack-pg` and `gitstack-minio` running; other worktrees use
them.

### Optional: the unit tests

```sh
mage test unit ./internal/storage/...
```

About 40 s; all four packages passed on `main` for this guide. Needs
`gitstack-pg` (and `gitstack-minio` for the S3 tests). The commit
step tests (`commitstep_test.go`), the sync tests (`sync_test.go`) and
the wrong-database test are the best reading for the end-state flows,
since nothing in a request path runs them yet.

---

## 13. Glossary

| Term | Meaning |
|---|---|
| Object | A blob, tree or commit. Named by its hash; never changes. |
| Pack | A file holding many objects (`.pack`) plus its index (`.idx`). The unit stored in the bucket. |
| Ref | A name (`refs/heads/main`) pointing at an object. One `repo_refs` row. |
| Truth | Whatever the system treats as the real data: Postgres + bucket (the volume until 2026-11-14). |
| Shadow | The background copy into Postgres + bucket while the volume was the truth, until 2026-11-14. Gone. |
| Copy | One shadow pass over a repo: read the volume, upload what is missing, commit the differing refs. |
| Cache | A server's disposable bare repo of one repo, plus its `gitstack-cache` state file. |
| Version | `repo_state.version`: bumped by every changing `Commit`. A cache's sync key. |
| Cache version | The version a cache last synced to, in its state file. |
| Dirty | A cache whose refs may differ from the truth at its version; its next sync reads everything. |
| Cold fill | A cache's first sync: every live pack and ref. |
| Tombstone (ref) | A `repo_refs` row with NULL target: a delete caches must learn about. |
| Tombstone horizon | `repo_state.tombstone_horizon`: caches older than it cannot sync incrementally. |
| Tombstone (pack) | A `repo_packs` row with `replaced_by` set. |
| Commit step | The `reference-transaction` hook handler: upload then `refstore.Commit`. |
| CAS | Compare-and-swap: move a ref only if it still has the expected old value. |
| Lease | Per-repo write permission: holder, epoch, expiry on `repo_state`. |
| Epoch | `lease_epoch`: rises on every acquire, so an old holding never passes for a new one. |
| Fencing | Checking holder + epoch + expiry inside the write's own transaction. |
| Holder id | A server's lease identity, kept beside its caches (`<scratch>/core/holder`). |
| Token | `GITSTACK_LEASE_TOKEN`: ties a git process (and its hooks) to its `Write`. |
| Binding, link | The id shared by `storage_binding` and the bucket's `gitstack-binding` marker. Only `gsadmin storage bind` writes it; until then every delete is refused. |
| Upload record | A `repo_pack_uploads` row: the sweep's work list. |
| Claim | A `repo_pack_sweeps` row: the sweep owns this file; no commit may name it. |
| Orphan | An uploaded pack whose commit never came. |
| Unrecorded | A bucket file no row names. Never deleted, only reported by the audit, `explain` and the integrity checks. |
| Audit | The one listing of the whole bucket (daily by its last run in `storage_schedule`, and in `gsadmin storage doctor`): a report of unrecorded files, never a delete. |
| Known leftover | A `gitstack-seq/` object from the removed restore counter. Nothing reads it. |
| Minimum delete age | `repocache.MinDeleteAge`, 45 days: how old an unfinished upload, a replaced pack or a deleted repo must be before a job deletes it. |
| Delete pause | `storage_guard.deletes_paused_at`, set by `gsadmin storage pause-deletes`: every deleting job deletes nothing while it stands. |
| Swap | Compaction's transaction replacing old packs with a merged one. |
| Swap counter | `repo_state.swaps`; each replaced row stores its swap in `replaced_swap`. |
| Fold | A compaction that merges the base pack itself. |
| Generation | `repo_checks.generation`: rises on every failed check; a pass records only if it has not moved. |
| Coverage | A full check passed on a snapshot that saw the swap (`replaced_swap <= full_swaps`): the replaced files may go. |
| Purge | Final removal of a repo deleted 45 days ago: its rows, then everything under its prefix; leaves a `repo_purged` row, with `files_deleted_at` once the files are gone. |
| Anomaly | A `repo_ref_anomalies` row: a delete the truth took while the cache kept the ref. |
| Pending push | A `repo_push_pending` row: a push whose post-receive work is not done. |
| The flip | Step 6: the hook decides writes, caches fill from the bucket, the volume goes read-only. |
| Scratch | Big temporary files for copies, rebuilds and compaction; must not be on the data volume. |

---

## 14. What is not built yet

**TL;DR.** Five things stand between the shadow and the flip. Each
closes a gap the shadow cannot. A sixth, a ref history table, is
proposed for debugging.

1. **The hook's record mode, a ref-change log table** [design step 4].
   Built after this guide was written, behind its own flag
   (`GITSTACK_STORAGE_HOOKLOG=on`, shadow only, off by default): see
   [The hook change log](../../design/2026-10-17-cloud-storage.md#the-hook-change-log)
   in the design doc and the runbook's section of the same name. Code:
   `gitcmd.SetRecordHooks`, `stubs.InstallRecordStubs`, the shadow's
   `hooklog.go` and `hookcheck.go`, and `refstore/reflog.go`. Why it
   matters: the reconcile count catches writes that moved refs and
   reported nothing, but not a writer that moves refs **without going
   through git's ref transactions at all**. After the flip the hook would
   never see such a writer, and its changes would never reach the truth.
   Only the log can find them before the flip, and it now counts them as
   "hook missed" in `gsadmin storage status`.
2. **`repolock` to leases** [design open question 5]. 29 call sites
   outside tests use `repolock.Acquire(barePath) func()`. That signature
   cannot carry a context (the lease token reaches git only through the
   context), cannot return an error (acquiring can fail), and cannot tell
   pre- and post-receive to reuse the push's lease. Proposed shape:
   `Acquire(ctx, repoID) (*repocache.Write, error)`, with hooks looking
   the write up by token. Why it matters: until every writer holds a
   lease, rule 6 would refuse their writes at the flip.
3. **App tables in Postgres** [design step 5]. Built (stack 3 of
   [the plan](../../design/2026-10-30-app-tables-to-postgres.md)), switched
   in production at its stack 4: 263 queries on sqlc's postgresql engine,
   one baseline migration, the SQLite file copied in once by
   `gitstack-server appdb import`. Why it matters: a second server needs the app
   state too, and the "two servers in the sandbox" test that exercises
   stale caches and leases on every run waits for it.
4. **The flip itself** [design step 6]. Wire the commit step to the hook
   socket, hooks on under the lease for every write, reads through
   `repocache.Open`, pending-push replay, the pre-receive CAS check, the
   bucket's 30-day soft delete, a bucket and keys per environment with
   delete rights only in the cleanup job's key, and `gsadmin storage
   bind` run once in production. Why it matters:
   it is the switch; the volume stays as a read-only fallback until
   step 7.
5. **S3 on Railway** [design open questions 1 and 2, step 4 in prod].
   Pick the provider (the research recommends Tigris, with R2 as the
   runner-up: `docs/design/2026-10-18-bucket-providers.md`). It must refuse
   an overwrite with `If-None-Match: *` and verify the signed payload
   hash; run the S3 contract suite against it, including
   `TestS3BucketRefusesDamagedBytes`. Check whether the plan includes
   point-in-time restore. Why it matters: write-once keys and refused
   damaged bytes are what the storage core's safety rests on, and the
   two-week clean shadow in production cannot start without it.

6. **A ref history table** [proposed, not built]. `gsadmin storage
   history` builds a repo's timeline from what is recorded today:
   `repo_refs` keeps only each ref's current value, so a version shows
   only the refs that have not moved since; old values and writers come
   from the hook log, which keeps 14 days and exists only with
   `GITSTACK_STORAGE_HOOKLOG=on`; copies and checks keep only their
   latest record. A real history needs one append-only table,
   `repo_ref_history (repo_id, version, name, old, new, at)`, written by
   `refstore.Commit` in the same transaction as the ref rows (the one
   commit point, so nothing can skip it), and pruned like the hook log.
   It costs one row per ref change. Not built: it changes `Commit`, so
   it waits for a decision.

The `server_health` readings and alarms were built after this guide;
[storage.md](../../operations/storage.md#alerts) lists
them and the PostHog alerts to create. The delete pause was built after this guide (section 9,
rule 5); the restore counter built with it was later removed.

---

## 15. Doc vs code

The code wins where the two disagree. Writing this guide turned up
eight places where the design doc and the code did not match. R1857
("design: cloud storage doc matches the code") fixes all of them: rule
6's hook default, the lease and `Commit` SQL (`clock_timestamp()`,
`changed`, the upload record), the full `repo_checks` columns and the
other table listings, the pre-receive compare-and-swap and the pause
after a restore (both now marked not built yet, planned in step 6), and
the lost-bucket-file case (only the integrity checks notice; nothing
re-uploads). No known disagreement remains.

Not verified for this guide: compaction and the tombstone cleanup
running for real in a sandbox (they need packs an hour or a week old),
the purge via `gsadmin storage maintain` by hand (covered by the e2e
run instead), cold fill timing on a large repo, and anything about
Railway or a real S3 provider.

---

## 16. Debugging playbook

**TL;DR.** Start with `gsadmin storage doctor` (every invariant, one
line each, non-zero exit unless healthy), then `gsadmin storage explain
-v <repo>` on the repo it names, then `gsadmin storage history <repo>`
for when and by what. Every problem those print ends with the command to
run and a link to one heading below. All three only read; add `--env
prod` (or any gsadmin environment) to ask another server, and `--json`
for the raw report. The admin console shows the same at
`/admin/storage`.

| Symptom | Likely cause | Run | Read |
|---|---|---|---|
| `not connected`, every repo `behind` | Postgres or the bucket is down or misconfigured | `gsadmin storage doctor` | [The storage is not connected](#the-storage-is-not-connected) |
| `mismatched: connectivity check: ...` | A bucket file is missing or damaged | `gsadmin storage check <repo>` | [An integrity check failed](#an-integrity-check-failed) |
| `DELETES PAUSED` | An operator paused them | `gsadmin storage resume-deletes` | [Deletes are paused](#deletes-are-paused) |
| `NOT LINKED`, doctor `not_linked` | Nobody ran the one-time bind for this environment | `gsadmin storage bind` | [The bucket is not linked](#the-bucket-is-not-linked) |
| `unrecorded` files | Files no row knows: a restore, another database | `mage storage bucket ls --recursive repos/<id>/` | [Unrecorded bucket files](#unrecorded-bucket-files) |
| `behind: N pushes wait for their replay` (storage core) | A server died or lost its lease between a push's ref commit and its post-receive | `gsadmin storage explain <repo>` | [A push waits for its replay](#a-push-waits-for-its-replay) |
| `mismatched: the app lists this repo but the truth has no row` (storage core) | A repo written after the shadow's last copy, or purged | `gsadmin storage doctor` | [The app and the truth disagree on a repo](#the-app-and-the-truth-disagree-on-a-repo) |

### The storage is not connected

**Symptom.** The status header reads `not connected: ...`; every repo is
`behind` with the same reason; `doctor` fails `postgres reachable` or
`bucket reachable` (or reports `not_connected`). **Likely cause.**
Postgres or the bucket is down, or a URL or credential in
`GITSTACK_DATABASE_URL`, `GITSTACK_OBJSTORE` or the `AWS_*` variables is
wrong. Requests are unaffected; copies wait in the queue. **Run.**
`mage db up && mage minio up` locally, then `gsadmin storage doctor`;
`mage storage psql "SELECT 1"` and `mage storage bucket ls` test each
half. **Read.** [Failure modes](#10-failure-modes).

### An integrity check failed

**Symptom.** `mismatched: connectivity check: ...` or `full check: ...`;
`explain` shows `FAILING ... check`. **Likely cause.** `objstore: not
found` is a file a row names that the bucket lost; `refs point at
objects no pack holds` or an fsck error is a pack that is wrong; an
`unresolved ref anomalies` failure is [an open anomaly](#a-ref-anomaly-is-open).
Copies trust the rows, so a push does not heal it. **Run.** Restore the
file from a backup (`mage storage bucket cp ...`), then `gsadmin storage
check <repo>` (or `--full`). **Read.** Lab 9, [Integrity checks](#integrity-checks-three-speeds-and-the-generation-counter).

### A ref anomaly is open

**Symptom.** `anomalies: N open`, and the integrity check fails until
each is resolved. **Likely cause.** A delete Postgres took while git kept
the ref in a cache: housekeeping run with hooks on (end-state code
only). **Run.** If the delete was not meant, put the ref back at the old
value `explain` prints; then mark the anomaly resolved with the exact
`mage storage psql "UPDATE repo_ref_anomalies ..."` command `explain`
prints. In production that is a manual step with `--env prod --write`,
which warns and asks for `prod` typed back: production psql is read only
otherwise. **Read.** [The cache](#7-the-cache), "When it is wrong".

### Deletes are paused

**Symptom.** `DELETES PAUSED since ... by ...: ...` on the status's
first line, a banner on `/admin/storage`. **Likely cause.** An operator
paused (`gsadmin storage pause-deletes`), for example before using a
restored database. Nothing pauses on its own. The jobs log what they
would delete and delete nothing.
**Run.** `gsadmin storage resume-deletes` (it lists what the jobs would
delete, then asks). **Read.** Lab 14, the runbook's
[Pausing deletes](../../operations/storage.md#pausing-deletes).

### Unrecorded bucket files

**Symptom.** `N unrecorded` in `explain`, `UNRECORDED` in its BUCKET
FILES table, or the doctor's `files_without_repo`. **Likely cause.**
Files no pack row, upload record or claim knows: a restored database
(uploads after the restore point), or files from another database. (A
purge that died before its files is not counted: the next purge pass
finishes it.) Nothing deletes them; they cost space. The doctor lists
old `gitstack-seq/` objects separately, as known leftovers. **Run.**
`mage storage bucket ls --recursive repos/<id>/packs/`.
**Read.** [Deletion safety](#9-deletion-safety).

### An upload never finished

**Symptom.** The doctor fails `orphan sweep on time` with a
`sweep_overdue` problem per repo: unfinished uploads past the 45-day
delete age are still recorded. **Likely cause.** The sweep is not
running, or its deletes fail; deletes are on and not paused, or the
doctor would not ask. The uploads themselves are normal: a copy that
failed or died between its upload and its commit, or a
compaction that lost its swap, leaves an upload record, and the doctor's
`uploads waiting for cleanup` line only counts them. Whatever made them
shows up in its own checks (failing copies, integrity checks). **Run.**
`gsadmin storage maintain`, then look for `orphan sweep` in the server
log. **Read.** [Orphan sweep](#orphan-sweep).

### A lease is stuck

**Symptom.** `lease: held by ... EXPIRED`, or `held by ... (another
server)`. **Likely cause.** Expired: a process died holding it; the next
writer takes it over, and a restart of the same data dir frees it at
once. Another server's live lease: a second server writes to this
database, which shadow mode never should. **Run.** `gsadmin storage copy
<repo>` for an expired one; for another server's, find what else has
this `GITSTACK_DATABASE_URL`. **Read.** [Leases and fencing](#6-leases-and-fencing).

### A push waits for its replay

**Symptom.** Under the storage core: `behind: N pushes wait for their
replay`, the doctor's `pending pushes replayed` line, a `replay_waiting`
or `replay_stuck` problem, or the `replays_stuck` alarm. **Likely
cause.** A push's refs are in the truth but its post-receive work (the
review records, the events, the mirror push, the CI sweep) never ran:
the server died, or lost the repo's lease, between the two. The repo's
next write finishes it, and so does the replay job (every minute, for a
push over a minute old). One that waits 15 minutes is not being
finished: the replay cannot take the lease, or the app's callbacks are
not wired. **Run.** `gsadmin storage explain <repo>` lists the pushes
and their refs; `grep "replay a pending push"` in the server log says
why each replay failed. **Read.** The design's "A push"
(docs/design/2026-10-17-cloud-storage.md).

### The app and the truth disagree on a repo

**Symptom.** Under the storage core: `mismatched: the app lists this
repo but the truth has no row for it` (`not_in_truth`), `the app lists
this repo but the truth marks it deleted` (`deleted_in_truth`), or `the
truth holds a live repo the app does not list` (`truth_only`). **Likely
cause.** A repo created or written after the shadow's last copy before
the switch (the switch copies every repo and checks to zero difference
first, so this means it was skipped), or one the purge removed while
the app kept it. A repo the truth marks deleted while the app lists it
had a delete that ended between the two, or a mark made by hand: delete
it in the app if it is gone. A live repo the app does not list lost its
registry row. **Run.** The read the problem prints (`repo_purged` or
`repo_state` for the repo's id); `gsadmin storage doctor` for the rest.
**Read.** The runbook's [The status, the doctor and the other views](../../operations/storage.md#the-status-the-doctor-and-the-other-views).

### Disk space is low

**Symptom.** The doctor fails `scratch free space`, `/api/v1/health`
reports `"disk":"low"`, or `check postponed` and `waiting for disk space`
in the log. **Likely cause.** The scratch disk is under
`GITSTACK_MIN_FREE_BYTES`, or lacks room for the repo at hand's rebuild.
**Run.** `df -h` on the path the doctor names; lower
`GITSTACK_STORAGE_CACHE_BUDGET` if the caches take it. **Read.**
[Setup and topology](#2-setup-and-topology), "The scratch folder".

### The bucket is not linked

**Symptom.** `NOT LINKED: every delete is refused until gsadmin storage
bind ...` near the top of the status, a Not linked banner on
`/admin/storage`, or the doctor fails `bucket linked` with
`not_linked`. **Likely cause.** Nobody has linked this
environment's bucket to its database yet. The server never writes the
bucket's marker; an operator links the pair once, by hand. Copies and
checks run meanwhile; the orphan sweep, the tombstone cleanup and the
purge refuse. **Run.** Check that `GITSTACK_DATABASE_URL` and
`GITSTACK_OBJSTORE` name this environment's pair, then `gsadmin storage
bind`. If it refuses with `marker_exists`, the bucket has a marker this
database never made: the wrong-database case. Fix the URLs; only when
this database is truly meant to own that bucket, `gsadmin storage bind
--adopt` and type the marker's id back. **Read.** [Deletion safety](#9-deletion-safety), the runbook's
[Binding a store](../../operations/storage.md#binding-a-store).

### The bucket binding does not match

**Symptom.** The doctor fails `bucket linked` with `binding`, or the
status says `not connected: ... the bucket belongs to another database`
or `... linked to a database that is not this one`. **Likely cause.** The
database and the bucket belong to different setups (a wrong URL), or
the database was restored from before the bind. A marker naming another
database keeps the storage core from starting; every deleting job
refuses. **Run.** The two reads the doctor prints (`mage storage bucket
cat gitstack-binding` and `mage storage psql "SELECT * FROM
storage_binding"`), then fix the URL. Only when this database has no
binding row and the bucket is meant for it does `gsadmin storage bind`
adopt the marker, and only with `--adopt` and the marker's id typed
back; it refuses when both exist and differ. **Read.**
[Deletion safety](#9-deletion-safety), rule 6.
