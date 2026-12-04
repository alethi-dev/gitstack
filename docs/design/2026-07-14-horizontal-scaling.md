# Horizontal scaling: what it would actually take

Issue: #137

## Status

Not planned. This note exists so the cost of "just add a replica" is
written down, so future scaling pressure is answered with a scoped design
instead of a config change, and so the pieces can be sequenced if the day
comes. The supported topology is one active `gitstack-server` per data
directory, enforced at startup by an exclusive flock
(`internal/server/instancelock`, documented in
[../operations/production.md](../operations/production.md)). Everything
below is what that lock is standing in for.

## Why the runtime is single-node today

Four independent subsystems assume one process on one filesystem. Each is
a separate workstream; doing only some of them yields a system that is
*less* safe than today's, because the remaining process-local assumptions
become silent cross-node races instead of impossible-by-construction.

| Assumption | Where it lives | What breaks with two instances |
|---|---|---|
| One SQLite writer | `internal/server/db` (write pool capped at 1 conn, WAL on local disk) | Cross-node writes corrupt or `SQLITE_BUSY`-starve each other; WAL is not safe on network filesystems |
| Process-local repo mutation lock | `internal/server/repos/repolock` | Two nodes interleave push/land/reconcile on one bare repo: lost refs, torn land journals |
| Local bare repos + hook socket | `<data-dir>/repos/`, `GITSTACK_SOCKET`, `internal/server/hooks` | Hooks fire on whichever node received the push; the other node never observes it |
| In-process auth + event state | `internal/server/identity/*` (pending OAuth/CLI handshakes), `internal/server/events` | Handshake started on node A fails on node B; SSE misses events (Redis bridge mitigates only this last, best-effort) |

Background/startup work compounds it: land-journal reconciliation
(`reconcileAllRepos`), demo seeding, GitHub mirror sync, and automerge all
assume they are the only actor.

## Workstreams

### 1. Distributed repository locking

Replace `repolock`'s process-global mutex map with a lease-based lock
service keyed by repo (Redis `SET NX PX` + fencing tokens, or a
`lease(repo, holder, deadline)` table in a shared database). Requirements
that make this real work rather than a wrapper swap:

- **Fencing.** A node that loses its lease mid-land must have its
  subsequent git writes rejected, not merely be told it lost. That means
  every mutating git operation carries the fencing token and something
  (a pre-receive-style check on the storage node) validates it.
- **Crash recovery.** Today the land journal is reconciled at startup by
  the only node. With N nodes, journal recovery needs a single elected
  owner per repo, and "the node that crashed" is no longer "the node that
  restarts".
- Lock hold times are git-operation-shaped (seconds, occasionally tens of
  seconds for large lands), so lease renewal has to run *inside* long git
  subprocess calls.

### 2. Shared durable storage

Two sub-problems, different answers:

- **Relational state.** SQLite over NFS is not an option (WAL + POSIX
  locking semantics). The realistic move is Postgres. That is a schema
  port (goose migrations, sqlc dialect, `_txlock=immediate` idioms,
  `query_only` read-pool split) plus retuning every "single writer means
  no write contention" assumption in the store layer.
- **Repositories.** Bare repos need either a shared filesystem with
  correct POSIX semantics for git (rules out most NFS setups for
  concurrent writers — though with workstream 1 in place, writes to any
  one repo are single-writer at a time) or a routed-storage design: repos
  sharded across nodes, requests proxied to the owning node (the
  GitHub/Gitaly model). Routed storage is the credible endgame; it also
  subsumes workstream 1 for the common case, since the owning node can
  keep using a process-local lock.

### 3. External session and handshake state

Sessions, device-token nonces, pending OAuth handshakes, and CLI login
handshakes must move from process memory to the shared database (or a
shared cache with durability where required), keyed with TTLs. Mostly
mechanical, but security-sensitive: handshake state carries secrets, so
storage gets the same encryption treatment as stored GitHub credentials
(`GITSTACK_SECRET_KEY`), and TTL/cleanup moves from "process restart" to
explicit expiry.

### 4. Single-owner background work

Every background/startup job needs an explicit owner instead of an implied
one: land-journal reconciliation, GitHub mirror push/sync, webhook
processing, automerge evaluation, demo seeding. The standard shape is a
job table with leases (`claimed_by`, `claimed_until`, fenced like
workstream 1) or a designated singleton worker role deployed as its own
`replicas: 1` service. Idempotency audits come with it: "runs at most once
per process" becomes "runs at least once per cluster" the moment two nodes
race a claim.

### 5. Event fan-out (mostly done)

The Redis SSE bridge (`GITSTACK_REDIS_URL`) already forwards live-UI
events between processes, best-effort. In a multi-node world it stops
being optional and needs delivery guarantees revisited (missed-event
recovery on reconnect is client-side today via full refetch).

## Sequencing, if ever

1. Postgres port (workstream 2a) — highest leverage, prerequisite for 3
   and 4, and independently valuable for operational maturity.
2. External sessions/handshakes (3) and single-owner jobs (4) — after 2a,
   both are table-shaped problems.
3. Repo routing or shared-storage design (2b + 1) — the hard one; decides
   whether the fleet is "N stateless app nodes + storage nodes" or
   "N full nodes with a lock service".
4. Only then remove the instance lock — and replace it, since even routed
   designs need *per-repo* single-ownership enforcement of exactly the
   kind the flock provides per-volume today.

Until all of that exists, the honest scaling story stays: scale up, not
out ([../operations/production.md](../operations/production.md)).
