# App tables to Postgres

Companion to [2026-10-17-cloud-storage.md](2026-10-17-cloud-storage.md).
It is step 5 there: move every table in the SQLite app database to
Postgres, so that afterwards only git repos live on the server's volume.

## Overview

The app keeps its users, sessions, repo registry, grants, orgs, billing,
GitHub mirror data, webhooks and the rest in one SQLite file on the
Railway volume (`/data/gitstack.db`). Review data and the storage
tables already live in Postgres. This step puts the app tables in that
same Postgres database, next to them.

The plan is a port, then one short planned outage:

1. **Prepare on SQLite.** Small reviews that ship on their own: pass
   request contexts into the stores (so every query is traced, counted
   and given a deadline), put the few writes that rely on SQLite's single
   writer into real transactions, and let the server start and wait when
   its database is not ready.
2. **Port.** Point sqlc at Postgres, write one Postgres schema that
   matches today's 43 tables, and rewrite the 233 queries in Postgres
   SQL. The Go code above the query layer keeps its types and calls, except
   for two known type changes.
   Tests get a fresh Postgres database where they get a fresh SQLite file
   today.
3. **Switch.** Deploy the Postgres build; it waits while it sees an
   unimported SQLite file. One command copies the SQLite file into
   Postgres in a single transaction, checks row counts and hashes on both
   sides, and the server starts serving. The outage is a restart plus the
   copy. The SQLite file stays untouched for two weeks as the way back.

The plan skips dual writes and backfills. A few minutes of planned downtime is simpler than keeping two
databases in step. Step 5 ships to production only when `mage sandbox
perf` is inside the budgets of
[step 5.5](2026-10-24-storage-performance.md).

## Status

Plan written 2026-10-30, counted from the code at main `3cbfd5a9`, and
revised the same day after review (retried transactions, cross-table
handles, a second switch, webhook recovery, test harness, counts).

2026-11-01: stack 1 (prepare on SQLite), R2440 to R2466, is landed on
main, step 1.8's webhook retention (R2456) included, and not yet
deployed. What changed from the plan while building it is in
[Stack 1, as built](#stack-1-as-built). Stack 2 (schema, test harness
and the dry run) is built on branch `appdb-stack2`, R2478 to R2481,
pushed and not landed; see [Stack 2, as built](#stack-2-as-built).
Stacks 3 to 5 are not started. Production row counts were not read: the
`server_health` lookup through PostHog was blocked by the agent sandbox,
and this plan does not touch production. Sizes below are classes reasoned
from the code; the production dry run (step 4.1 of the order of work)
measures them.

2026-11-01, later: step 5.5's retake with every app query counted is
done, from production only, and sizes the round trip fixes this switch
needs ([the retake](2026-10-24-storage-performance.md#the-retake-with-app-queries-counted-2026-11-01)):
a per-request memo for the repo, user, membership and plan lookups, and
the admin snapshot moved out of the request, land before stack 3.
High availability is decided: not yet ([open question 6](#open-questions)).

2026-11-03: stack 3 (the port), R2561 to R2564 and R2567, is built on branch
`appdb-stack3` over main `1f7d9b1c`, pushed and not landed. It lands in
the session that switches production (stack 4). What changed from the
plan is in [Stack 3, as built](#stack-3-as-built).

2026-11-08: production is switched. Stack 3 landed at main `9a801a2f`
and deployed, and the server copied the SQLite file in at boot; see
[the production switch](#the-production-switch). Stack 5 (cleanup) is
left, two weeks on.

2026-11-09: a correction. The [sign-in plan](2026-11-01-sign-in.md#where-the-tables-go-postgres-only-after-the-switch)
expected step 3.3's import to hash `sessions.id` as it copied. It does
not: the column was still the cookie value in Postgres. 2026-11-15: fixed
by migration 00009; see [Session ids at rest](#session-ids-at-rest).

Line numbers are as of `3cbfd5a9`.

## What is in SQLite today

`internal/server/db` owns the database: 42 SQL migrations and one Go
migration (`migrations/00034_repo_ids_backfill.go`), run by goose at
startup; 233 sqlc queries in 23 files under `queries/`; sqlc on the
`sqlite` engine (`sqlc.yaml`). `db.Open` (`connect.go:27`) opens a write
pool capped at one connection with `_txlock=immediate`, WAL, a 5-second
busy timeout, foreign keys and `synchronous=NORMAL`; `db.OpenRead`
(`connect.go:59`) opens a read pool with `query_only(1)`. The `dbnode`
graft node (`internal/server/nodes/db/dbnode.go:34,38`) hands both pools
to 8 nodes. `traced.go` wraps the modernc driver so each query is a
`db.<QueryName>` span counted as `tally.SQLite`.

The queries are called from about 20 store packages and nothing else:
app code above them sees store interfaces, not SQL. That boundary keeps
the port inside `internal/server/db` and the stores.

### Tables

43 tables after migration 00048 (45 created, `repo_collaborators` and
`repo_owners_grants` dropped), 29 indexes and 5 more behind UNIQUE
constraints (7 partial, one of them unused), 24 foreign keys, 8 CHECK
constraints and 2 triggers, counted from the migrations on 2026-11-01.
The plan's first count, 37, missed `user_emails` (00044); `handles`
(00046, step 1.6) and the lane tables (00047 and 00048) came later. The
table below is the first count's, with those six added at its end. The
list the port works from is the migrations', which the parity test
(step 2.1) checks the baseline against.

Rows: "few" is under 100, "hundreds" under 1,000, "large" is more and
growing. Hot means read or written on most requests or pushes.

| Table | Rows (from the code) | Queries | Prod / test call sites | Hot? | SQLite-isms |
|---|---|---|---|---|---|
| `users` | capped by the signup user cap (#249) | 13 in `users.sql`, 4 in `user_activity.sql`, joins in `repo_grants.sql` and `invites.sql` | 26 / 21 | Read on every authenticated request (`auth_middleware.go:57`) | `BOOLEAN` columns; `lower(email) = lower(?)` |
| `devices` | few | 10, plus 1 in `admin_activity.sql` | 10 / 4 | `ByTokenHash` on every API and git call; `Touch` debounced | correlated subquery in a `GROUP BY` (`devices.sql:16`) |
| `sessions` | few (7-day TTL, swept every 5 minutes) | 6 | 8 / 2 | Writes on login and renewal; reads from an in-memory map loaded at boot | `expires_at` is unix seconds |
| `repos` | one row per repo | 12 of `repos.sql`, `HandOffOrgRepos`, `ListReposWithoutSize` | 27 / 14 | Read on every repo request | `id` added with `DEFAULT ''` and made unique in Go (00033, 00034) |
| `repo_mirror_refs` | hundreds (a row per mirrored branch) | 4 | in `repos` | Written on every mirror push | |
| `repo_grants` | few | 4 | 6 / 1 | Read on repo requests | migration 00031 used `json_each` and `INSERT OR IGNORE` (gone with the baseline) |
| `repo_sizes` | one row per repo | 5 | 5 / 0 | Written after every push and land | 2 triggers on `repos` (00025) |
| `namespace_pins` | few | 3 | 3 / 0 | | FK to `repos(id)` |
| `org_namespaces`, `org_members`, `org_member_removals` | few | 7 and 16 | 10 / 12 and 19 / 1 | memberships read on every authenticated request | guarded writes that count owners in a subquery (below) |
| `account_plans` | few | 5 | 6 / 6 | read through a tier cache | |
| `billing_customers`, `billing_subscriptions`, `billing_events`, `billing_checkout_sessions` | few; events grow per Stripe event | 25 | 26 / 2 | | read-then-write checkout swap (below) |
| `sync_usage` | namespaces x months x 2 | 4, plus 2 in `admin_activity.sql` | 4 / 1 | Added to on every push and mirror event | `CAST(SUM(...) AS INTEGER)` |
| `feedback`, `feedback_votes` | few | 13 | 18 / 2 | | `INSERT OR IGNORE` (`feedback.sql:30`); screenshots are files |
| `invites` | few | 17 | 22 / 0 | | recursive CTE (portable); count-then-insert in one transaction (below) |
| `admin_audit` | hundreds | 2 | 2 / 3 | | |
| `webhook_events` | large: every GitHub delivery with its payload, never pruned | 7 | 7 / 0 | Insert and mark per delivery, in bursts after each mirror push | `INTEGER PRIMARY KEY AUTOINCREMENT`, `BLOB` payload, `CAST(... AS REAL)`; `webhook_events_parked` index has no query |
| `gh_issues`, `gh_issue_comments`, `gh_pull_requests`, `gh_pr_reviews`, `gh_pr_review_comments` | hundreds to thousands per linked repo | 29 in `github_inbound.sql` | 29 / 0 | Upserts per webhook | `json_group_array(json_array(...))` (`github_inbound.sql:232`); integer flags `deleted`, `merged`, `draft` |
| `gh_checks` | large: a row per commit and check, pruned only for renamed checks | in `github_inbound.sql` | | Upsert per check event | `sqlc.slice` x2 (`:110`, `:115`) |
| `gh_review_issue_links` | few | 3 | | | integer flag `close_on_land` |
| `stack_automerge` | few | 4 | 4 / 0 | | integer flag `enabled` |
| `user_activity_days`, `repo_commit_index` | hundreds to thousands (user x day x repo, history included) | 10 of `user_activity.sql` | 17 / 4 | Added to on push, land, approve | `WITHOUT ROWID`; partial index |
| `import_batches`, `import_batch_items` | few | 18 | 18 / 0 | | `UPDATE ... WHERE id = (SELECT ... LIMIT 1) RETURNING *` claims (below) |
| `land_reds`, `land_red_commits`, `reverted_reviews` | few | 11 | 11 / 0 | | `sqlc.slice` (`land_reds.sql:58`) |
| (union) `review_numbers.sql` | | 1 | 1 / 0 | | |
| `user_emails` | few (each user's verified emails) | 5 in `user_emails.sql` | not counted | Written at sign-in; read by the commit index | `WITHOUT ROWID`; a `SELECT EXISTS` (`EmailHeldByOthers`) |
| `handles` | few (one per user and org) | 2 in `handles.sql` | not counted | Written with every user and org insert, rename and delete; never read | |
| `account_daily_usage`, `repo_blocks`, `hidden_comments` | few | 11 in `lanes.sql` | not counted | Lane pushes and comments | `CAST(COALESCE(SUM(n), 0) AS INTEGER)` |
| `cla_agreements` | few | 3 in `cla.sql` | not counted | Read when a lane lands | |

Totals: 233 queries, 286 call sites in production code and 73 in tests.
Five queries had no production caller at `3cbfd5a9`
(`DeleteDevicesByUser`, `ListGitHubChecksForCommit`, `GetImportBatchItem`,
`CountReposInNamespace`, and `CountUsers`). `CountUsers` has one since
(the signup user cap, #249), so step 1.1 deleted the other four.

The two biggest tables are `webhook_events` and `gh_checks`. They decide
how long the copy takes; nothing else is likely to pass a few thousand
rows.

### SQLite-isms

In the queries:

| Construct | Count | Postgres form |
|---|---|---|
| Positional `?` | 601 in 184 queries | `$n` or `sqlc.arg`; mechanical |
| `CAST(... AS INTEGER)` | 12 | `::bigint` (Postgres `integer` would make sqlc emit `int32`) |
| `SUM(...)` over integers | 5 | cast to `bigint` (Postgres returns `numeric`) |
| `CAST(... AS REAL)` | 2 (`webhook_events.sql`) | `double precision` (`real` is 4 bytes) |
| `sqlc.slice` | 3 | `= ANY($n::text[])`, `<> ALL(...)` |
| `json_group_array(json_array(...))` | 1 | `json_agg(json_build_array(...))` |
| `INSERT OR IGNORE` | 1 | `ON CONFLICT DO NOTHING` |
| Integer as boolean parameter (`actor_is_owner`, `org_members.sql:70,79`) | 2 | a `boolean` parameter; `boolToInt64` goes |
| Subquery with no alias (`SELECT MAX(at) FROM (...)`, `github_inbound.sql:251`) | 1 | add an alias (needed before Postgres 16) |
| `ops = ops + excluded.ops` style upserts | 3 | qualify the existing row by table name, as the other upserts do |

29 `ON CONFLICT` clauses (some with `DO UPDATE ... WHERE`), 2
`RETURNING`, the recursive CTE, `EXISTS`, `excluded.` and the partial indexes port as they
are.

In the schema: `AUTOINCREMENT` (1, `webhook_events`), `WITHOUT ROWID`
(1, `user_activity_days`), 2 triggers in SQLite's syntax, the Go
migration, 7 data-moving statements, `BLOB` (1), and the `DEFAULT ''`
that SQLite needed to add `repos.id`. The baseline replaces all 43
migrations, so the data-moving ones and the Go migration go away with
their 5 tests (`internal/server/db/*_migration_test.go`).

In the Go code:

- PRAGMAs, `_txlock=immediate`, the one-connection write pool and
  `Checkpoint` (`connect.go:27-84`).
- `IsUniqueViolation` reads SQLite's extended codes 1555 and 2067
  (`errors.go`); 4 callers.
- The traced driver wrapper (`traced.go`) is modernc-specific.
- `server_health` carries `db_size_bytes`, `wal_size_bytes`,
  `db_write_in_use`, `db_write_wait_count` and `db_write_wait_ms`
  (`health/snapshot.go:348-357`, `httpapi/health_collect.go:62-75`), and
  the admin console shows the file path and size
  (`httpapi/admin_state.go:43-44`).
- Opening the file directly: 4 `gitstack-server dev` and serve paths
  (`cmd/gitstack-server/main.go:49,90,117,280`), `gitstack-server reviews
  raise-counters` (`reviews.go:90`), and `gsadmin --data-dir`'s direct
  mode (`cmd/gsadmin/direct.go:55-70`).

Not found anywhere: `datetime`, `strftime`, `julianday`, `LIKE`, `GLOB`,
`group_concat`, rowid use, `COLLATE NOCASE`.

Two behaviors that are easy to miss:

- **Collation.** SQLite compares text byte by byte. Postgres compares
  with the database's collation, and the official image (and so Railway's,
  most likely) initializes `en_US.utf8`, which sorts `a-b` after `ab` and
  ignores case at first. Many queries `ORDER BY` handles, ids, branches
  and refs, and compare RFC 3339 strings with `<` and `>`. Review data
  already hit this and sorts with `COLLATE "C"`. The baseline declares
  every `text` column `COLLATE "C"`. That also keeps `lower()` ASCII-only,
  as SQLite's is.
- **Text Postgres refuses.** A `text` column cannot hold a NUL or invalid
  UTF-8; SQLite stores both. GitHub bodies and webhook-derived strings
  are the likely place. The copy checks every text value first and
  reports the table and key of any it cannot store (as the review data
  import does).

### Code that assumes one writer

The write pool has one connection and every transaction is `BEGIN
IMMEDIATE`, so today every write transaction runs alone. Postgres runs
them at once, at `READ COMMITTED` by default. Seven places are correct
only because of the single writer:

| Where | What breaks under concurrency |
|---|---|
| `SetOrgMemberRoleGuarded`, `DeleteOrgMemberGuarded` (`org_members.sql:70,79`) | Two owners demoted at once each see two owners, and the org ends with none |
| `UpsertOrgMember` (`org_members.sql:31`) racing `RemoveGuarded` (`orgmember_store.go:100`) | The sync does not see the uncommitted removal, waits on the deleted row, then inserts: the removed user comes back |
| `ClaimImportBatchItem`, `ClaimImportBackfill` (`import_batches.sql:26,103`), with 2 worker slots (`importbatch/worker.go:40`) | Both slots pick the same row; the second update re-checks only the id, so one item runs twice |
| `invites.Service.Create` (`invites.go:234`) | Two creates for one email both pass the duplicate and quota counts |
| `billing.Store.SwapCheckoutSession` (`billing/store.go:451`) | Two checkouts read the same predecessor; one session is never expired, which is the double-billing case the table exists for |

`RotateToken` racing `ClaimInvite` (`invites.go:543`) stays safe:
Postgres re-checks an updated row's `WHERE` against its new version.

The fix is one rule rather than seven locks: `db.Tx` begins each
transaction with `BeginTx(ctx, &sql.TxOptions{Isolation:
sql.LevelSerializable})` and retries it, up to three times, on a
serialization failure (SQLSTATE `40001`) or a deadlock (`40P01`); the
guarded single statements above move inside `db.Tx`. That is SQLite's
behavior, kept, with no per-site lock analysis that could miss a case; at
a few writes a second, retries will be rare. The claims also re-check
`status` in their outer `WHERE`, which is correct on SQLite too.

- **Per transaction, not per pool.** The isolation level is set on each
  `db.Tx`, never as the pool's default: an autocommit statement has no
  retry wrapper, so it stays at `READ COMMITTED`, where the single-row
  upserts (`AddSyncUsage`, `AddUserActivity`, the `gh_*` upserts) are
  already atomic.
- **`ON CONFLICT DO NOTHING` can fail too.** Under `SERIALIZABLE`, an
  insert that meets a row a concurrent transaction inserted and this one
  cannot see raises `40001` instead of doing nothing. Inside `db.Tx`
  the retry covers it; the autocommit ones (`InsertWebhookEvent`,
  `InsertBillingEvent`, `InsertLandRed`, `ClaimLandRedCommit`) run at
  `READ COMMITTED`, where it does not happen.
- **A retried closure must not leak its first attempt.** A retry runs
  the closure again, and three of today's closures set the caller's
  outputs before the commit: `Insert` sets `inserted = true`
  (`orgmember_store.go:57-66`), `RemoveGuarded` sets `removed = true`
  (`:100-121`), and `SwapCheckoutSession` sets `prev` only on one branch
  (`billing/store.go:451-467`). A retry that takes the other branch
  returns the first attempt's answer. The rule: a closure has no side
  effects outside the transaction, and resets its outputs at entry (or
  returns them, assigned only once `db.Tx` succeeds). Step 1.6 audits all
  16 production `db.Tx` sites against it.

**Handles across users and orgs.** A user handle and an org handle share
one namespace, but no constraint spans `users.handle` and
`org_namespaces.handle`; Go checks it in three places. Only
`UpsertByGitHubID` checks inside `db.Tx` (`users/sqlitestore.go:243`).
`users.Add` and `Update` (`users/sqlitestore.go:139,164`) and
`namespace.EnsureOrg` (`identity/namespace/namespace.go:110-136`) read
and then write outside any transaction, so two of them can race today on
SQLite too, and `SERIALIZABLE` would not help: it only catches conflicts
among serializable transactions, and `EnsureOrg` spans three stores.
Recommended fix, in step 1.6: a `handles` table (`handle` primary key,
`kind` user or org) that every user and org insert, handle change and
delete writes in the same transaction as its row, so the database refuses a
collision. It lands as SQLite migration 00046 (00044 and 00045 landed
meanwhile), filled from both tables, and the baseline carries it. Moving the three call sites into `db.Tx`
was the alternative; it leaves the rule in Go, where the next writer can
miss it.

### Code that assumes queries are free

The users, devices, registry and org stores, sessions and feedback use
`context.Background()` 71 times in 8 files, because their
interfaces take no context (`users.Store.ByULID(ulid string)`,
`registry.Store.Get(ns, name string)`, and so on). On SQLite a query
costs microseconds and cannot hang. On Postgres:

- **They are invisible to the budgets.** `tally.Add` counts only under a
  request's context (`internal/tally`), and `tracing.Start` records only
  under a recording span. Every authenticated request runs
  `devices.ByTokenHash`, `users.ByULID` and the org memberships before
  its handler (`auth_middleware.go:52-72`), and none of them is counted
  in today's `gs.db.count`. The user page's counts in step 5.5 (16 SQLite
  queries on average and 32 at most in production, 10 in the sandbox)
  are floors.
- **They have no deadline.** A hung Postgres would hold the request
  forever.

So the first prep work threads contexts through these interfaces, while
still on SQLite: the 5.5 baseline then counts every query, and the port
inherits deadlines.

### Other state on the volume

From `config/runtime.go:247-394` and every writer under the data dir:

| Today | This step |
|---|---|
| `/data/gitstack.db` (+ `-wal`, `-shm`) | Postgres. The file is kept untouched for two weeks, then deleted |
| `/data/feedback-assets/` (screenshots, at most 2 MiB each, `feedback.go:16`; written at `feedback/sqlitestore.go:177`) | Moves now, into Postgres (`feedback_screenshots`, `bytea`). See the open questions |
| `/data/repos/` | Stays until step 7 |
| `/data/storage-shadow/` (the shadow's queue markers, `storagenode.go:88`) | Stays; it goes with the shadow at step 6 |
| `/data/gitstack-server.lock` (`instancelock`) | Stays until step 7, when leases replace it |
| `/data/github/` (only `GITSTACK_GH_APP_MODE=local`, dev) | Stays; never used in production |
| Hook socket (`/tmp/gitstack.sock`), scratch and rebase dirs | Not on the volume |

Not on the volume, and not this step: `ttlstore` (in memory: OAuth
states, CLI handshakes, rate limits) and the in-process `jobs` runner
are step 7's (#312). The sessions store keeps its in-memory map with
write-through; that is fine on one server and is step 7's too. Boot
sweeps that assume one process (`ResetRunningImportBatchItems`,
`FailInterruptedInviteDeliveries`, the session load) stay correct while
`instancelock` keeps one server; step 7 revisits them.

## Approach

### Options

| Option | Verdict |
|---|---|
| **Port sqlc to its `postgresql` engine, one baseline schema, one copy at a planned outage** | Recommended. A single query set and write path, and one cutover, tested on Postgres before production sees it |
| Dual-write (SQLite and Postgres), then flip reads | Two engines' worth of queries (466), every write path twice, a checker to compare them, and a rollback Joel decided not to need for review data either |
| Move one area at a time (webhooks and `gh_*` first, like review data per repo) | The tables are bound together: `HandOffOrgRepos` updates `repos` inside an org member transaction, `repo_grants` joins `users`, `ListReposWithoutSize` joins `repos`, 20 foreign keys hang off `repos` and `users`, and the review number union reads three areas. Each area would need its own Postgres path while the rest stays on SQLite, and several cutovers |
| Hand-write the queries on `pgx` like `reviewdb` | 233 queries by hand, losing sqlc's checking |
| Turso / libSQL | Rejected in the storage design (one writer, remote transactions less proven) |

### Schema

One goose baseline, `00001_app_baseline.sql`, equal to the SQLite
schema after its last migration (00048 when stack 2 was built;
`appdb.SQLiteVersion` names it, and every SQLite migration that lands
before the port moves it up) plus two new tables (`feedback_screenshots`, `app_import`).
It lands beside the SQLite migrations (stack 2) and replaces them in
`internal/server/db/migrations` at the port. It runs through
`goose.NewProvider` with `WithTableName("app_goose_version")`, Postgres's
session locker and the global registry off, as `reviewdb` and `refstore`
do. Today's `db.migrate` (`connect.go:85-95`) uses goose's package-level
API (`SetBaseFS`, `SetDialect`, the default version table, and the global
registry that the Go migration 00034 registers into); none of that may
carry over, or three migration sets would share global state and a
version table name. Rules for the translation:

- Types keep the Go types sqlc generates today, so the code above the
  query layer does not change: `INTEGER` is `bigint`, `TEXT` is `text
  COLLATE "C"`, `BOOLEAN` is `boolean`, `BLOB` is `bytea`.
- Timestamps stay text (RFC 3339, and fixed-width UTC in
  `import_batch_items`), and `sessions.expires_at`,
  `webhook_events.received_at` and `repo_sizes.measured_at` stay integer
  nanoseconds or seconds. The integer flags (`deleted`, `merged`,
  `draft`, `enabled`, `close_on_land`) stay `bigint`. Converting them to
  `timestamptz` and `boolean` is possible later and is not part of the
  port.
- `webhook_events.id` becomes `bigint GENERATED BY DEFAULT AS IDENTITY`;
  the copy moves the sequence past the highest id and past SQLite's
  `sqlite_sequence`, so an id the retention job deleted is never
  handed out again.
- `repos.id` is `text NOT NULL UNIQUE` with no default.
- The two `repo_sizes` triggers become one plpgsql trigger function on
  `repos` (rename and delete).
- `user_activity_days` drops `WITHOUT ROWID`; its primary key serves the
  chart's range read.
- The unused `webhook_events_parked` index is left out.
- Every `text` column is `COLLATE "C"`. The parity test asserts it, and
  a lint over the app migrations refuses a later `text` column without
  it, so a migration cannot silently change a sort.

A test, from the baseline's landing until the port, compares it with
the SQLite schema after its last migration (tables, columns,
nullability, defaults, keys, indexes) and checks the `COLLATE "C"` rule,
so a SQLite migration that lands meanwhile fails it instead of being
lost.

### Driver, pool and tracing

- **sqlc** on the `postgresql` engine with `sql_package: database/sql`.
  Stores keep `*sql.DB`, `sql.ErrNoRows` (56 uses outside tests and
  generated code), `sql.Null*` and
  `db.Tx`. The driver is `pgx/v5` through `stdlib.OpenDBFromPool`, as
  `reviewdb` and `refstore` already use. sqlc's `database/sql` output
  wraps array parameters in `lib/pq`'s `pq.Array`; the 3 `sqlc.slice`
  queries take a JSON array or a typed override instead, so no new
  dependency comes in.
- **Pools.** Two `pgxpool`s on `GITSTACK_DATABASE_URL`: `app` for writes
  and `app-read` with `default_transaction_read_only=on`, which keeps
  the read pool's guard (`pool_split_test.go`) as `query_only(1)` did.
  `MaxConns` 10 each. With review data, `refstore` and the shadow that
  stays far under Postgres's default 100 connections, without PgBouncer.
- **Deadlines.** Each query outside a transaction gets 2 seconds and each
  transaction 5, like `reviewdb` (`limits.go`), now that every store
  passes a request context.
- **Spans.** The pgx query tracer moves out of `reviewdb/trace.go` into a
  shared package and is set on both app pools. App queries are named
  `pg.<QueryName>` from sqlc's `-- name:` line (hand-written ones keep
  `pg.<verb> <table>`), tagged `db.pool` `app` or `app-read`, and counted
  as `tally.Postgres`. `gs.db.count` drops to 0 at the cutover; the
  `SQLite` tally kind and `traced.go` go in cleanup. The baseline query in
  the performance doc changes `startsWith(name, 'db.')` to `'pg.'`.
- **`server_health`.** The five SQLite fields give way to the app pools'
  acquire counts and waits (`pgxpool.Stat`) and `pg_database_size`. The
  existing `review_pg_rtt_ms` already measures the round trip.
- **Errors.** `IsUniqueViolation` checks `pgconn.PgError` code `23505`.
- **Lint.** The `storage-postgres` depguard rule (`.golangci.yml:61-80`)
  allows `internal/server/db` beside `refstore`, `reviewdb` and `pgtest`.
  App code still reaches the app tables only through `internal/server/db`.

### When Postgres is down

After this step every authenticated request needs Postgres: auth reads
`devices` and `users`, and every repo request reads `repos` and
`repo_grants`. A Postgres outage is an app outage until high
availability.

The server still always starts (the lesson of the 2026-10-19 outage):
on a volume service a crash loop is what turned a leftover setting into
an 11-minute outage. So:

- The `db` node returns its pools at once; `pgxpool` dials lazily.
- A **ready gate** opens when Postgres answers, the migrations have run
  and the app data is there (imported, or a fresh install). Until then
  the server answers like maintenance mode does
  (`cmd/gitstack-server/maintenance.go:64`): `/api/v1/health` answers,
  everything else is a 503 "the database is unavailable, try again", and
  it retries with a backoff to 30 seconds.
- The boot work that reads the database runs after the gate opens:
  `migrateRepoLayout`, `auditReservedNamespaces` and the review data
  cut-over check (`main.go:280-305`), `reconcileAllRepos` (`:325`),
  `BootstrapAdmins` (`nodes/httpapi/httpserver.go:99`), the session load
  (`:154`), `FailInterruptedDeliveries` (`:192`) and the import worker's
  reset (`importbatch/worker.go:103`). A failing reserved-namespace audit
  keeps the gate closed with its error in the health body, rather than
  exiting.
- **A closed gate is visible.** `server_health` cannot report while the
  database is down (its readings go through the app), so the health body
  carries the gate's state, the step it waits on and since when (the
  step's error stays in the log: the probe is public, #143), and a
  closed gate past 5 minutes raises an alert that does not depend on the
  database: an Error-level log each minute, which PostHog already
  captures as an exception (`analytics/slog.go`), with a PostHog alert on
  it.

The gate is built on SQLite first (where it opens at once) so it ships
and is exercised before it matters.

### The copy

`gitstack-server appdb import [--dry-run]`, in the server binary because
the production image has only `gitstack-server` and `gs`
(`Dockerfile:72-73`). It ships in two halves: the dry run first, on the
SQLite build (stack 2 of the order of work), so production can rehearse
it; the real import with the port. Until the port, a dry run applies the
baseline inside its own transaction when the tables do not exist yet,
and that transaction always rolls back.

1. Open `/data/gitstack.db` read-only (modernc, `mode=ro`), inside one
   read transaction so it reads one snapshot. `mode=ro` on a WAL
   database still needs to write the `-shm` file, which the volume
   allows; never `immutable=1`, which ignores the WAL and would miss
   committed rows. Refuse unless its goose version is exactly the one
   the baseline was cut from (`appdb.SQLiteVersion`, 48 when stack 2 was
   built): a file behind or ahead of it has other tables. The command does not take
   `instancelock`: the gated server holds it, and the copy never touches
   repos.
2. Refuse unless the app tables in Postgres are empty, or `--replace`
   is given: then `TRUNCATE` the app tables `RESTART IDENTITY` in the
   same transaction first. That is the path for a second switch after a
   rollback, and it is a flag of its own so an accidental run cannot
   wipe live data.
3. Check, with no Postgres transaction open: every value against its
   column (a NUL, invalid UTF-8, a value of another type, NULL, an
   empty `repos.id`, which the baseline declares `NOT NULL UNIQUE` with
   no default) and every foreign key the baseline declares (a row whose
   parent row is missing), and stop with a list of offending rows. Then,
   in one Postgres transaction (which applies the baseline first, until
   the port, when the tables do not exist): copy each table with `COPY`
   (`pgx.CopyFrom`) in foreign key order (`users`, `org_namespaces`,
   `repos`, then their children); move the `webhook_events` identity past
   the highest id and past `sqlite_sequence`; copy the file each feedback
   row names from `/data/feedback-assets/` into `feedback_screenshots`.
4. **Verify** in the same transaction, the way the review data cutover
   compared both sides before its flag: for every table, the row count
   and a SHA-256 over every row in primary key order. Both sides are
   read with typed scans into one canonical encoding in Go, never
   `md5(row::text)` or any other text rendering, which differs between
   the engines. The same for each screenshot's bytes. Any difference
   rolls back.
5. Write an `app_import` row (source path, size, mtime, goose version,
   per-table counts and hashes, time) and commit. `--dry-run` rolls back
   instead, and prints the counts, hashes and timings.

The dry run is safe on the live production server: SQLite is read-only
and WAL lets it read while the server writes, and nothing commits in
Postgres. It answers how long the copy takes and whether any row cannot
move, before the outage is scheduled. It does hold a SQLite read
transaction (the WAL cannot checkpoint past it) for as long as it runs,
and a Postgres transaction (which holds back vacuum's horizon for the
review and ref tables too) through the copy and the verify, so run it
off-peak. Rolled back or not, the copy writes about the SQLite file's
size into Postgres's WAL once, and so into point-in-time restore's
archive.

The new build never opens `gitstack.db` outside this command. When the
file exists and `app_import` has no row, the ready gate stays closed with
"awaiting `gitstack-server appdb import`". A fresh install (sandbox,
tests, a new self-hosted server) has no file and writes the row at its
first migration.

### The switch

With Joel's go, in one session:

1. Land the port (stack 3) on the commit that will deploy; nothing else
   is deployed between landing and the switch.
2. `mage deploy <sha>`. Railway stops the old container first (the
   volume), so SQLite is quiet from here. The new server starts, finds
   the unimported file, and its ready gate copies it in (the import at
   boot, the same import as `gitstack-server appdb import`; about 8
   seconds at production's size). The health check passes meanwhile. The
   outage is the deploy's gap plus the copy.
3. The gate opens, the boot work runs, and the server serves. The
   outage ends. The log says `app tables: imported the SQLite file at
   boot`.
4. Only if the import at boot refused (logged at Error, the gate still
   waiting on `import`): read why, fix it, then `railway ssh` and
   `gitstack-server appdb import` by hand, inside the three minutes
   `mage deploy` waits for the build to answer ready. Past them the run
   reports a readiness failure naming the `import` step; that is not a
   failed deploy, and the import still opens the gate.
5. Check: sign in, a repo page, `gs stack`, a push, a land, a GitHub
   webhook, `gsadmin --env prod status`.
6. Redeliver the GitHub App deliveries that failed during the outage
   (below).

During the outage GitHub's webhook deliveries fail and GitHub does not
retry them. The reconcile poll (`githubinbound/poll.go`) recovers most
of what they carried: issues, pull requests, their reviews and comments,
check runs and statuses, and branches (`WithBranchSync`, which covers a
dropped push). It does not recover `installation`,
`installation_repositories` or `repository` events (a rename, transfer
or delete on GitHub). So step 6 of the switch, once the gate opens, is to
redeliver the failed deliveries from the outage window: the GitHub App's
settings (Advanced, Recent Deliveries) or `POST
/app/hook/deliveries/{id}/attempts`. Stripe retries its own deliveries
for days.

If step 3 fails, the gate stays closed and nothing has changed in
SQLite: redeploy the previous build (`mage deploy --rollback`) and the
app is back as it was.

**The entity cache's wiring, in the port.** On SQLite the cache of app
entities (`internal/server/entitycache`,
[as built](2026-10-24-storage-performance.md#the-entity-cache-as-built))
hears this process's writes from the driver and other processes' from a
version read once a request. The port (stack 3, step 3.2) wires its
Postgres side, so the build that switches has it from its first request:

1. The db node builds the cache with `entitycache.New`, no `Versions`
   (requests make no version read) and `Suspended: true`, before the
   node returns, so no request can be served from it before the
   listener first listens (the TODO in `nodes/db/dbnode.go`).
2. The app pool's query tracer reports each statement that writes, with
   its table, to `cache.Wrote`, as the statement returns, and again at
   the commit, as it clears the memo; never the review data pool's.
   `TestWatchWritesStatements` and `TestWatchWritesTransactions` move
   with it.
3. `appdb.ListenEntityCache` runs for the process's life on
   `GITSTACK_DATABASE_URL`, one connection a server beside the pools.
   It resumes the cache once it listens, suspends it again whenever the
   connection drops or fails its keepalive ping, so the cache serves
   nothing it could have missed a notice for. The baseline's triggers already send the notices
   (`<table>_cache`, `entity_cache_bump()`).
4. `TestEveryWriteInvalidates` runs on the Postgres template database,
   its other-process case as a write on a second connection, which the
   listener hears.

With several servers (step 7 of the cloud storage plan) each keeps its
own cache and hears the others' writes through the same notices. The
rule that a request never sees data older than a write that finished
before it started then holds per server: a server's own writes clear
its cache before they return, and another server's write is seen once
its notice arrives, just after it commits.

### Rollback and restore

- **Rollback after the switch** is the previous build, which opens the
  untouched `gitstack.db`. App writes made on Postgres since the switch
  (new users, sessions, grants, webhook rows, activity counts) are not
  carried back. A repo created since then exists on the volume and in
  review data but not in the old registry; the runbook lists such repos
  by comparing the volume's `@id` folders with the registry. There is no
  reverse copy tool: the plan is to fix forward, with the file as the
  last resort.
- **Webhooks after a rollback.** Stripe and GitHub delivered their events
  since the switch to the Postgres build and got a success, so neither
  sends them again. Stripe: the hourly reconcile
  (`httpapi/billing_reconcile.go`) repairs subscriptions the old file
  already knows, but a subscription created since the switch is not in
  it; resend the events since the switch from the Stripe dashboard. GitHub:
  the reconcile poll covers what it covers (above); redeliver the
  installation and repository events since the switch.
- **A second switch** after a rollback runs `appdb import --replace`:
  the Postgres app tables hold the first switch's rows, and a plain
  import refuses non-empty tables.
- **The file** stays for two weeks, then is deleted with
  `/data/feedback-assets/` (cleanup, Joel's go).
- **A Postgres restore** now rolls the app tables back together with the
  review data, which is better than today: the review counter raise
  (`raise-counters`) reads the restored app tables from the same point
  in time. It also splits the app from the volume, which a SQLite
  restore from a volume backup never did: repos created after the
  restore point have folders and no registry row, and repos deleted after
  it have rows and no folder. It also rewinds every other app table:
  device tokens minted after the restore point stop working (each `gs`
  signed in since then must `gs login` again), sessions and users created
  since are gone, GitHub installations and links made since are unknown,
  and Stripe events since then need resending from the Stripe dashboard.
  The restore runbook (`backup-and-recovery.md`, "After a Postgres
  restore") gains these steps, the listing of folders against rows and
  its repair, with the shadow's integrity check as the cross-check.

## With the review data and storage tables

- **One database, one schema.** The app tables go in the database
  `GITSTACK_DATABASE_URL` already names, in `public`. None of their names
  collides with `reviewdb`'s 8 tables or `refstore`'s, checked against both
  migration sets.
- **Three migration sets stay three.** `app_goose_version`,
  `reviewdb_goose_version`, `refstore_goose_version`. Folding them into
  one baseline (`reviewdb.go:59` expects it) would put the ref tables'
  schema in the app's hands and blur the depguard boundaries.
- **The storage and review tables get no foreign keys to `repos(id)`.**
  `repos` rows go at delete time; ref rows, packs and tombstones follow
  the 45-day deletion rules. A cascade would bypass deletion safety, and a
  restricting key would block repo deletes. An orphan check joining
  them, in the integrity checks, does the job instead.
- **Cross-table joins become possible** (the review number union, the
  activity count beside `/submit`'s op write) but nothing needs them for
  the port; they stay separate statements.
- **Pools stay separate** from `reviewdb`'s so a review data unit of work
  and an app transaction never share a connection budget. Merging the
  Postgres connection setup into one node is a later cleanup.

## Tests

Counted at stack 2 (step 2.2): 39 test packages open an app database
(`dbtest.Open`, `dbtest.OpenRW`, or `ui/server/testutil`, which calls
them, and `cmd/gsadmin`, which calls `db.Open`); each call gets a fresh
migrated SQLite file in `t.TempDir()`. 14 of those packages already get
a Postgres database through `reviewdbtest` or `pgtest`; 25 do not
(`cmd/gsadmin`, `account/{members,newaccount,plans,reposizes,syncmeter}`,
`autorevert`, `billing`, `db`, `feedback`, `githubapp`,
`identity/{clihandshake,devauth,devices,githuboauth,invites,namespace,sessions,users}`,
`importbatch`, `pins`, `repos/{cla,moderation,registry}`,
`ui/server/testutil`). At `3cbfd5a9` the count was 116 test files calling
`dbtest.Open` 276 times in 35 packages.

- **`dbtest.Open` keeps its signature** and returns a fresh Postgres
  database: `CREATE DATABASE ... TEMPLATE <package template>`, dropped
  at cleanup. Use Postgres's default strategy (`WAL_LOG`); `FILE_COPY`
  forces a checkpoint per database, which may cost more than it saves on
  databases this small. The first review measures both. A per-test
  schema with `search_path` is the fallback if both cost too much.
- **The template.** Each package's `TestMain` builds the migrated
  template once through `pgtest` and closes its pool before the first
  `dbtest.Open`: `CREATE DATABASE ... TEMPLATE` fails while any session
  is connected to the template.
- **Connections.** 276 short-lived databases, each with the stores'
  pools, can pass CI's default `max_connections` of 100 when packages
  run in parallel. Test pools get `MaxConns` 2 or 3; if that is not
  enough, the CI service container raises `max_connections`.
- **39 `TestMain`s** go through a `dbtest.Main` helper that composes
  with `reviewdbtest.Run` (25 new, 14 composed). They landed in stack 2,
  while `dbtest` still returns SQLite and the helper only runs the
  tests, so the engine switch (3.1) changes the helper and not 39
  packages.
- **Raw SQL in 14 test files** moves to `$n` and Postgres types
  (`activity` x4, `registry` x2, `gitcallbacks/activity_test.go`,
  `httpapi` x4, `cmd/gitstack-server/reviews_test.go`,
  `ui/server/contribution_test.go`, `test/integration/helpers_test.go`);
  the 6 in `internal/server/db` are deleted or rewritten.
- **Integration suite:** its 7 server boots each get a fresh database
  (`pgtest.Fresh`); the 3 direct reads of the server's `gitstack.db`
  (`helpers_test.go:344`, `activity_test.go:24`, `reviewdata_test.go:60`)
  read Postgres; the 2 `sqlite3` CLI calls
  (`github_pr_reviewers_test.go:59,159`) become SQL on the suite's
  database.
- **New tests:** the schema parity test; a race test for each of the 7
  single-writer sites; the copy on a fixture SQLite database built from
  the SQLite migrations (kept as test data until cleanup), including a NUL, a
  bad UTF-8 string, a `BLOB` and an identity past 1; the ready gate with
  Postgres down at boot.
- **CI** already runs `postgres:17` as a service. The cost is about 276
  database creations, spread across packages; the first review measures
  it. `mage test changed` stays cheap: a package pays for one template.
  Every server package's tests now need `mage db up`, as 14 already do.

## Local dev and the sandbox

- **Sandbox:** already on Postgres, one database per sandbox on
  `gitstack-pg`, created by `up` and dropped by `reset` and `destroy`
  (`magefiles/storage.go:181-216`). The only change is that the server
  stops writing `dev/sandbox/server/data/gitstack.db`, and
  `gitstack-server dev mint-device-token`, `dev grant` and `dev
  repo-path` read the database URL from `sandbox.env`.
- **`mage sandbox perf`** measures the app queries with no change: they
  go through the delaying proxy with the review data's, and land in
  `gs.pg.count`.
- **Dev environment (`mage dev up`):** has no Postgres today. It gets a
  `gitstack_dev` database on `gitstack-pg` and imports its own
  `gitstack.db` once with `appdb import`: a rehearsal on real data with
  GitHub-linked repos and webhook history.
- **`gsadmin --data-dir`** direct mode gains `--database-url` for the
  tables; it stays read-only.
- **Self-hosting:** Postgres becomes required. `production.md`,
  `backup-and-recovery.md`, `test/docker-smoke.sh` (gets a Postgres
  container) and the README change.

## Performance

The gate in the performance doc applies: step 5 ships only when the local
delay test is inside budget, and is checked against production a week
later.

What to expect. Production's round trip is 0.64 ms. The counts to start
from, all SQLite queries and all floors (the auth reads above are not in
them):

| Where | Production, average and most (2026-10-24) | Sandbox (one run) |
|---|---|---|
| User page `GET /{ns}` | 16, 32 | 10 |
| Repo home | 17, 30 | 9 |
| Push | 1 per request | 6 for the whole push |
| Land | 9, 18 | 3 |

Each authenticated request adds about 3 uncounted reads (device, user,
org memberships). If every one becomes a round trip, one after another,
the user page's average gains about 12 ms and its worst case about 23 ms,
against a budget of 25 ms or 20%; pushes and lands gain a few ms. Step
5.5's retake after the context work (1.3 to 1.5) replaces these with true
counts.

Writes on the request path become network commits. Most are rare by
design: `devices.Touch` is debounced per device
(`devices/sqlitestore.go:113`), `SetClientVersion` writes only when the
version changes (`httpapi/version_middleware.go:86`), and `Renew` writes
a session only in the second half of its 7-day life
(`sessions.go:155`). Pushes add their counters (`sync_usage`,
`user_activity_days`, `repo_sizes`).

Run `mage sandbox perf --delay 300us` (close to production) before and
after the port; the fixes, if any, are the ones the performance doc
lists (one query per page where there is one per row, caching the
per-request auth reads). Over 20 round trips on one request is a bug to
batch. Small per-row loops worth batching if a budget asks, not before:
the org settings and org members pages look up each member's user
(`ui/server/handlers_org_settings.go:192`,
`ui/server/org_members_handler.go:93`), device cleanup reads each device
(`handlers_settings_devices.go:136`), the admin overview counts each
org's members (`admin_handler.go:370`), and the import batch list loads
each batch (`importbatch/store.go:195-206`).

## Order of work

Counted from the code at `3cbfd5a9`. Each step is one review unless
noted. Stacks 1 and 2 land and deploy on the SQLite build in the normal
way, so the production dry run can run before anything is switched.
Stack 3 is reviewed in full and kept short-lived, then landed in the
session that switches production, so nothing else deploys in between.
Stack 4 needs Joel's go; so does stack 5's delete.

| Step | Work | Size |
|---|---|---|
| **Stack 1: prepare on SQLite** | | |
| 1.1 Dead queries | Delete the queries with no production caller | 4 queries (5 at `3cbfd5a9`), 4 files, regenerated code |
| 1.2 Shared tracer | Move the pgx query tracer out of `reviewdb` into a shared package; `reviewdb` uses it | 1 file and its test moved; no behavior change |
| 1.3 Contexts: users, devices | `ctx` on `users.Store` (11 methods) and `devices.Store`; callers pass the request's | About 50 `ByULID` and 51 `ByHandle` production call sites, about 158 in tests; 19 `context.Background()` in 2 files |
| 1.4 Contexts: registry and orgs | `ctx` on `registry.Store` (16 methods), the org member and namespace stores, grants | 43 `context.Background()` in 4 files; callers across `httpapi`, `ui/server`, `gitserver` wiring |
| 1.5 Contexts: sessions, feedback | The same for the session and feedback stores | 9 `context.Background()` in 2 files |
| 1.6 Writes that relied on one writer | Guarded org statements, the sync upsert and the claims inside `db.Tx`; claims re-check `status`; every `db.Tx` closure free of side effects, its outputs reset at entry or set only on success; the `handles` table (SQLite migration 00046, filled from `users` and `org_namespaces`) written by `users.Add`, `Update`, `UpsertByGitHubID` and the org insert; race tests (pass on SQLite, prove the point on Postgres) | 7 sites in 5 files; 16 `db.Tx` closures audited, 3 fixed; 1 table, 4 writers. Could split into two reviews: transactions, then handles |
| 1.7 Ready gate | The `db` node returns at once; boot work behind the gate; 503 until ready; health reports why and since when; the closed-gate log and its PostHog alert | `main.go:271-325`, 3 boot reads in the HTTP node, the import worker's reset; 1 test |
| 1.8 Webhook retention | A daily job deletes `done` `webhook_events` older than 30 days; `failed` rows stay | 1 query, 1 job |
| Step 5.5 retake | With 1.3 to 1.5 deployed, step 5.5's baseline counts every app query | Part of step 5.5 |
| **Stack 2: schema, test harness and the dry run** | | |
| 2.1 Baseline schema | The Postgres baseline (with `handles`, `feedback_screenshots` and `app_import`) beside the SQLite migrations, applied by nothing yet; the parity test with its `COLLATE "C"` check, and the migration lint | As built: 43 tables plus 2, 28 indexes (6 partial), 2 triggers as 1 function, 25 foreign keys, 8 checks |
| 2.2 Test harness | `dbtest.Main`, composed with `reviewdbtest.Run`, in the 21 packages; on this build it only runs the tests | As built: 39 packages' `TestMain`s, 1 helper |
| 2.3 `appdb import --dry-run` | The copy and its checks, run inside a transaction that applies the baseline first when the tables do not exist and always rolls back; the fixture test; depguard lets the import package use `pgx`. This build refuses a real import | 1 command; 43 tables in foreign key order, the screenshot files |
| **Stack 3: the port (landed at the switch)** | | |
| 3.1 Engine switch | Queries in Postgres SQL; `sqlc.yaml` to `postgresql`; regenerated code; `db.Open` on two pgx pools with deadlines; goose through `NewProvider`; `db.Tx` serializable per transaction with retry; `errors.go`; tracer on the pools; `dbtest.Main` and `dbtest.Open` on template databases; raw SQL in tests; the SQLite migrations and their tests deleted; depguard edit | 233 queries (601 placeholders, 14 casts, 5 sums, 3 slices, 1 JSON aggregate, 1 `OR IGNORE`, 2 boolean params); 1 package; 1 test helper; 14 test files; the expected compile breaks below. One review: the generated code cannot compile half switched |
| 3.2 Wiring | `GITSTACK_DATABASE_URL` required (`check-config`); `server_health` and admin console fields; `gitstack-server dev` and `reviews` subcommands; `gsadmin --database-url`; integration harness; magefiles (sandbox, dev env); `docker-smoke.sh`; the entity cache's listener and write reports ([the switch](#the-switch)) | 5 health fields; 5 `db.Open` sites in `cmd/`; 7 integration boots, 3 file reads, 2 `sqlite3` calls |
| 3.3 Real import | `appdb import` without `--dry-run` commits and writes `app_import`; `--replace`; the gate's "awaiting import" | 2 flags, 1 gate condition |
| 3.4 Feedback screenshots | The feedback store reads and writes `feedback_screenshots` | 4 file operations in `feedback/sqlitestore.go` |
| 3.5 Docs | `AGENTS.md` (server state, regenerate command), `README.md:55,154,165,238` and the two `server-flow` diagrams, `production.md`, `backup-and-recovery.md` (restore runbook), `docs/guides/cloud-storage/README.md`, the storage design's progress and "What else moves off the volume", the performance doc's baseline query | Docs only |
| **Stack 4: switch production (Joel's go)** | | |
| 4.1 Production dry run | Any time after stack 2 deploys: `railway ssh`, `gitstack-server appdb import --dry-run` against the live file, off-peak: duration, row counts, any row Postgres refuses | Read-only on SQLite, rolled back in Postgres |
| 4.2 Rehearse | `appdb import` on the dev environment; `mage sandbox perf --delay 300us` inside budget; `mage test integration` and `mage ui e2e` on the exact commit | |
| 4.3 Switch | Land stack 3, deploy, import, verify, redeliver GitHub's failed deliveries ([The switch](#the-switch)) | Minutes of outage |
| 4.4 Watch | A week: budgets against production, errors, `server_health` pool waits | |
| **Stack 5: cleanup** | | |
| 5.1 Delete the file | After two weeks: `gitstack.db` and `/data/feedback-assets/` (Joel's go) | |
| 5.2 Remove SQLite | `appdb import`, the fixture migrations, `modernc.org/sqlite`, `traced.go`, the `SQLite` tally kind, the gate's "awaiting import" | |
| 5.3 Names | Rename `SQLiteStore` and friends (270 `NewSQLiteStore`, 151 `SQLiteStore`, 6 `sqlitestore.go` files) in one mechanical review, or leave them | Optional |

Expected compile breaks in 3.1, where sqlc's `postgresql` engine infers
other Go types than the `sqlite` one: `SELECT EXISTS` returns `bool`, not
`int64` (`OrgMemberRemovalExists`, read at `orgmember_store.go:156-159`),
and `LIMIT` and `OFFSET` parameters become `int32` unless cast
`$n::bigint` (6 queries: `admin_activity.sql:30`, `admin_audit.sql:10`,
`billing.sql:99`, `import_batches.sql:15`, `webhook_events.sql:11,63`).
Cast the limits; take the `bool`, which is the better type. Any other
change to a generated struct or signature is a translation mistake.

Cheap preparatory work found while reading, folded in above rather than
done now: the dead queries (1.1), the unused `webhook_events_parked`
index (left out of the baseline), the claims' missing `status` re-check
(1.6), and the tracer move (1.2).

### Stack 1, as built

Built 2026-11-01 from main `389cd3f3`, one review per step, 1.6 in two:

| Review | Step |
|---|---|
| R2440 | 1.1 Four dead queries deleted |
| R2441 | 1.2 The tracer in `internal/storage/pgtrace` (depguard lets it use `pgx`) |
| R2442 | 1.3 Users and devices stores take a context |
| R2443 | 1.4 Registry, org namespace, org member and grant stores take a context |
| R2444 | 1.5 Session and feedback stores take a context |
| R2445 | 1.6 Writes that relied on one writer, in transactions |
| R2446 | 1.6 The `handles` table (migration 00046) |
| R2455 | 1.7 The ready gate |
| R2466 | 1.7 `mage deploy` waits for the site to serve the build with its gate open |
| R2456 | 1.8 Webhook retention |

Where the code differed from the plan:

- **1.1.** `CountUsers` is live, so four queries went, not five.
- **1.3 to 1.5.** The contexts reach further than the store interfaces.
  Function-typed hooks that read the stores take one too: the webhook
  receiver's repo resolver (`githubinbound.RepoResolver`), the commit
  index's repo lister, the review aggregate's org member lookups, the
  approval policy's user resolver and org approvers, and the dashboard's
  handle lookup. A type assertion to an interface with the old signature
  (`orgProfileFiller`) failed silently and is now checked at compile
  time. Three calls keep their own context on purpose: the CLI
  handshake's expiry cleanup, and session revocations (`Delete`,
  `DeleteByUser`) and the mirror queue's first read, which keep the
  caller's span but not its cancel (`context.WithoutCancel`), since a
  caller that hangs up must not leave them half done. The session store's
  `Get` reads its in-memory map and takes none. The auth middleware now
  answers a canceled request with 499 rather than 401, since its lookups
  fail on the canceled context.
- **1.6, transactions.** `SwapCheckoutSession` and `invites.Create`
  already ran in `db.Tx`; the new transactions are the guarded role
  change, the sync upsert and the two import claims. The claims re-check
  `status` (and `backfill`) in their outer `WHERE`. Production code has
  24 `db.Tx` call sites after 1.6: the 16 there were, and 8 that 1.6
  adds (the guarded role change, the sync upsert, the two claims, the
  user `Add`, `Update` and `Delete`, the org `Add`). All 24 are audited:
  none has an effect outside its transaction, and each sets what it
  hands back only inside the attempt or after `db.Tx` returns. Four
  needed a fix and now reset their outputs at entry: org member `Insert`
  and `RemoveGuarded`, `SwapCheckoutSession`, and `UpsertByGitHubID`
  (correct already, reset for the rule). `db.Tx`'s comment states the
  rule. Race tests start the competing writes together
  (`dbtest.Together`) for the guarded demotions and removals, the sync
  racing a removal, the claims, the checkout swap and the invite check.
  The serializable isolation and retry stay for 3.1, where Postgres
  errors exist to retry on.
- **1.6, handles.** Besides the four writers in the plan, `users.Delete`
  and the org store's `Delete` free the handle, and `Update` moves it on
  a rename. The Go checks stay for their clear refusals; the table is
  what stops two writers that both read a miss. An org `Add` that loses
  the race returns `registry.ErrHandleTaken`, which `EnsureOrg` reports
  as `ErrHandleCollision`. The fill keeps a handle held by both a user
  and an org as the user's rather than fail the migration.
- **1.7.** The review data cut-over check the plan lists is gone from
  `main.go`; the demo seed (`seednode`) is boot work too. Steps run in
  two phases: the database's own (migrations, repo layout move,
  reserved-namespace audit), then the boot work (bootstrap admins, the
  session load, interrupted invite deliveries, the import batch
  recovery, the demo seed, the land journals). The job runner holds
  every job until the gate opens (`jobs.Local.WaitFor`). Serve listens
  once the gate opens, as before, because the demo seed takes seconds;
  a failing step makes it listen at once and answer 503, and a step
  that hangs without failing makes it listen after two minutes. The
  gate's 503s carry `X-GS-Server-Version`, and while the gate is closed
  the health check skips the auth middleware, so a probe's credentials
  are not looked up before the user tables are migrated. Railway calls a
  deployment up once its health check passes, which it does while the
  gate is closed, so `proddeploy` then waits (three minutes at most) for
  the site to answer from the deployed build with `app.ready` true, and
  fails the run with the step the gate waits on otherwise. The
  shadow's own workers (`shadow.Start` starts them on goroutines, not
  the job runner) still start before the gate; moving them behind it is
  left for when the shadow's future is decided at step 6.
- **1.7, the alert.** The closed-gate log is `app database not ready:
  the server answers 503 to every request`, at Error level with `step`,
  `closed_since`, `closed_minutes` and `err`, once a minute after five
  minutes closed. It reaches PostHog as an `$exception` from
  `gitstack-server` whose type is that message
  (`analytics.captureLogException`). The PostHog alert "Ops: app
  database not ready" (created 2026-11-01) checks every hour, current
  hour included, and fires on any such event.
- **1.8.** The job is `webhook-retention`: once at start, then every 24
  hours, it deletes `done` rows received more than 30 days ago, a
  thousand per statement. It deletes data, so it needs Joel's yes
  (open question 7).

### Stack 2, as built

Built 2026-11-01 on branch `appdb-stack2` over main `9f951728` (stack 1
landed), one review per step:

| Review | Step |
|---|---|
| R2478 | 2.1 The baseline in `internal/server/appdb/migrations`, the parity test and the migration lint |
| R2479 | 2.2 `dbtest.Main` and `dbtest.Run` in every package that opens an app database |
| R2480 | 2.3 `gitstack-server appdb import --dry-run` |
| R2481 | This section, the counts above and the storage design's progress |

Where the code differed from the plan:

- **The table count.** The plan counted 37 tables. The SQLite schema
  had 39 when this stack started (the count missed `user_emails`, and
  `handles` came with step 1.6), and main landed the lane tables while
  it was built: `account_daily_usage`, `repo_blocks` and
  `hidden_comments` (00047) and `cla_agreements` (00048). The parity
  test refused the baseline until it carried them, which is its job.
  The baseline is cut from 00048: 43 tables, plus `feedback_screenshots`
  and `app_import`. Nothing takes the table list from this document: the
  parity test compares the baseline with a database migrated through the
  last SQLite migration, and the import's fixture test fails for a table
  without a fixture row.
- **2.1, where the baseline lives.** In `internal/server/appdb`, not
  `internal/server/db/migrations`: the parity test needs `pgx`, and
  depguard allows it by package, so the baseline, its tests and the
  import share one package that depguard lets use `pgx` from 2.1 on.
  The port moves the file. `appdb.SQLiteVersion` (48) is the SQLite
  migration it was cut from: the parity test fails when the SQLite
  migrations end anywhere else, and the import refuses a file at
  another version.
- **2.1, what the parity test compares.** Tables; each table's columns
  in order (sqlc's structs keep their field order) with type,
  nullability and default; primary keys; indexes with their columns,
  uniqueness and predicates (a UNIQUE constraint's index unnamed, since
  the engines name them differently); foreign keys with their actions;
  checks; and triggers. The deliberate differences are listed in the
  test: the type map, `repos.id` without its default, the left-out
  `webhook_events_parked` index, and SQLite's two triggers ported as
  `repo_sizes_follow_repo`, one function behind one trigger `AFTER
  UPDATE OF namespace, name OR DELETE`. A second test runs the trigger.
  `user_emails` was a second `WITHOUT ROWID` table and drops it too. A
  SQLite `TEXT PRIMARY KEY` admits NULL; Postgres keys are NOT NULL, and
  the import refuses a NULL key.
- **2.1, the lint** is a Go test over every app migration
  (`TestMigrationsCollateText`), so CI runs it with the tests and
  `mage lint` needs no new step. It skips comments, string literals,
  casts and function bodies.
- **2.2, packages.** 39 test packages open an app database, not 35:
  `cmd/gitstack-server` and `ui/server/testutil` were missed, and the
  lane work added `account/newaccount`, `repos/cla` and
  `repos/moderation`. 25 got a new TestMain (`dbtest.Main`) and 14 had
  theirs composed (`reviewdbtest.Run` or `pgtest.Run` around
  `dbtest.Run`). `cmd/gsadmin` opens the SQLite file through `db.Open`
  and has its TestMain ready for 3.1. `dbtest.Open` and `OpenRW` now fail
  a test that runs outside `dbtest.Run`, so a package that opens a
  database without the TestMain fails today, on SQLite, and 3.1 finds
  none missing.
- **2.3, the copy** makes three passes inside one SQLite read
  transaction: check and hash every table, `COPY` every table, then read
  Postgres back and hash it. The copy's Postgres transaction begins after
  the check, so it never sits idle while SQLite is read; the plan reads
  the baseline's columns and keys in a short transaction of its own
  before the check. The check also runs every foreign key the baseline
  declares against SQLite and lists each orphan row with its key, rather
  than `PRAGMA foreign_key_check`, which names rows by rowid and so
  cannot name one in `user_activity_days` or `user_emails` (both
  `WITHOUT ROWID`). The hash is SHA-256 over each value as a
  type tag and its bytes, both sides scanned into Go's `int64`, `bool`,
  `string` and `[]byte`; SQLite's 0 and 1 become booleans first. Both
  sides read in primary key order, and the orders agree: SQLite's BINARY
  collation and `COLLATE "C"` both compare bytes. The copy order comes
  from the baseline's foreign keys. The check lists up to 100 values (a
  NUL, invalid UTF-8, a value of another type than its column's, NULL
  in a NOT NULL column, an empty `repos.id`) with table, key and column,
  and copies nothing. An empty BLOB copies as an empty `bytea`, never
  NULL.
- **2.3, screenshots.** `feedback_screenshots` is keyed by
  `feedback_id`, references `feedback (id)` with `ON DELETE CASCADE` and
  holds the bytes. `feedback.screenshot` keeps the file name, whose
  extension gives the MIME type, so 3.4 reads the row by id. The copy
  takes the file each feedback row names. A named file that is gone is
  reported and the copy goes on, as the page shows no screenshot for it
  today; a file no feedback row names is reported and left behind.
- **2.3, `app_import`** holds `imported_at`, `source` (`''` for a fresh
  install), `source_bytes`, `source_mtime`, `goose_version` and `tables`
  (JSON: each table's rows and SHA-256). The dry run writes it inside
  the transaction and rolls it back with the rest.
- **2.3, the command.** `gitstack-server appdb import --dry-run
  [--source <file>] [--feedback-dir <dir>]` defaults to the data dir's
  `gitstack.db` and `feedback-assets` and copies into
  `GITSTACK_DATABASE_URL`. Without `--dry-run` it refuses before it
  reads any config. It prints each table's rows, hash and timings, the
  screenshots and the totals.
- **For 3.1.** The queries are 251 in 27 files now that the lane and
  CLA queries are on main. `EmailHeldByOthers` is a second `SELECT
  EXISTS` that becomes `bool`, and `GetAccountDailyUsage` a sixth
  integer `SUM` to cast.

### Stack 3, as built

Built 2026-11-03 on branch `appdb-stack3` over main `1f7d9b1c` (stacks 1
and 2, the memo, the entity cache and its listener landed), one review a
step:

| Review | Step |
|---|---|
| R2561 | 3.1 The engine switch: Postgres SQL on sqlc's postgresql engine, the baseline in `internal/server/db/migrations`, the pgx pools, serializable `db.Tx`, `dbtest` on template databases |
| R2562 | 3.2 The wiring: `GITSTACK_DATABASE_URL` for the app tables, the cache's listener, `server_health` and the admin console, `gsadmin --database-url`, the integration harness, the dev env, the docker smoke test |
| R2563 | 3.3 The real import, `--replace`, the gate's import step, and the import at boot (`appdb.BootImport`, off with `GITSTACK_APP_IMPORT=manual`, recorded in `app_import.method`) |
| R2564 | 3.4 Feedback screenshots in `feedback_screenshots` |
| R2567 | 3.5 The docs and this section |

Where the code differed from the plan:

- **Counts.** The queries were 262 in 28 files when the port began (the
  lane, CLA, entity cache and pin queries came after the plan's count);
  the port adds three (the database's size for `server_health`, and the
  screenshot's insert and read), so 265 in 29. 50 test packages call
  `dbtest.Main`, not 39: work that landed since stack 2 added packages.
- **The generated API.** Unchanged except where the plan said: the two
  `SELECT EXISTS` queries return `bool`, and the six `LIMIT` and `OFFSET`
  parameters are cast to `bigint`, named with `sqlc.arg` so the fields
  keep their names (`Limit`). The list parameters (`sqlc.slice`, in six
  queries now) take `db.TextList`, a `[]string` type the queries read as a
  JSON array (`json_array_elements_text`); sqlc maps Postgres's `json`
  type to it (`sqlc.yaml`), so no `pq.Array` and no `lib/pq`. A `[]string`
  converts to it, so no caller changed. The guarded org statements'
  `actor_is_owner` stays an integer (`::bigint`): the plan listed it as a
  boolean, and keeping the signature kept the callers as they were.
- **The pools.** `db.Connect` wraps pgx's database/sql connections
  (`internal/server/db/conn.go`) rather than adding to the pgx tracer:
  the wrapper sees each statement and each commit on its connection, so
  it applies the deadlines (2 seconds a statement, the transaction's 5
  from its `BEGIN`), clears the request memo and reports written tables
  to the cache, as the SQLite driver did. The spans and counts are
  `pgtrace`'s, which now names an sqlc query `pg.<Name>`. database/sql
  hands each connection back to pgx's pool after use and caps nothing
  itself (see "After review" below). Prepared statements are
  refused on these pools; nothing used them. `traced.go` went at the
  port rather than at cleanup: nothing calls it, and lint refuses dead
  code. The `SQLite` tally kind stays for cleanup.
- **`db.Tx`** runs a transaction up to four times: the first attempt and
  three retries on SQLSTATE 40001 or 40P01. A race test with three
  writers reading and then raising one counter proves the retry.
- **The SQLite migrations** are not deleted outright: a frozen copy is in
  `internal/server/appdb/sqlitefixture`, which builds the import's test
  files, with 00034 (the Go backfill) as the SQL index it ended with,
  since a fixture starts empty. The parity test stays, holding the
  baseline to them until the import goes.
- **`dbtest`** copies a template with Postgres's default strategy
  (`WAL_LOG`); `FILE_COPY` was not measured. A package's tests ran in
  seconds (the entity cache's 150 databases in 25). `dbtest.Open` takes a
  `testing.TB` so benchmarks use it, and `dbtest.URL` names a pool's
  database for a second connection. Two helpers came with it:
  `pgtest.Create` makes a database outside `pgtest.Run`, and
  `entitycachetest.Start` wires a test's cache with its listener.
- **The cache.** `entitycache.Open` builds the cache suspended over the
  write pool, and `OpenSQLite` and the per-request version read are gone
  (`Options.Versions` stays, unused, for a pooler that cannot hold
  `LISTEN`). The listener hears this server's own writes too, a second
  drop of what the write already dropped. `TestEveryWriteInvalidates`'s
  other-process case waits for the notice, up to 10 seconds, since it
  arrives just after the commit. Every budget with the cache dropped by
  one: the review read 6 to 5 (the process's first 15 to 14), the review
  page 9 to 8 (warm 7 to 6, a site admin's 11 to 10), the repo home 10 to
  9 (warm 8 to 7), a land 19 to 18, a push's pre-receive 10 to 9 cold and
  7 to 6 warm, its post-receive 15 to 14. The memo-only budgets did not
  move: `BEGIN` and `COMMIT` are round trips on Postgres, and none of the
  budgeted requests opens a `db.Tx`.
- **`server_health`** reports `app_db_size_bytes` (`pg_database_size`,
  review data and the storage tables included) and, for each pool
  (`app_pool_*`, `app_read_pool_*`), the connections in use and the
  cumulative acquires and the acquires that queued for a connection
  (count, time, timeouts). The admin console shows the database size and
  the queued count; gsadmin's status names the
  database (host and name) in place of the file.
- **`GITSTACK_DATABASE_URL`** is read for the app tables as `AppDB`
  beside review data's setting; `check-config` fails without it, first,
  since the server would answer 503 to every request.
- **The import.** A real import migrates the database through goose
  before it copies, as a server does, so the version table is right
  whichever ran first. `--replace` truncates every baseline table
  (identities restarted) in the copy's transaction. The gate's import
  step: ready once `app_import` has a row; waiting while the file is
  there unimported; and a fresh install when there is neither, whatever
  the tables hold, since `gitstack-server dev mint-device-token` writes
  users before a new server's first start (the integration suite, the
  sandbox).
- **Local runs.** mage imports a sandbox's or the dev env's old
  `gitstack.db` once at start and moves it aside
  (`gitstack.db.imported`); the dev env gets `gitstack_dev` unless its
  env file names a database. The integration suite's server keeps the
  suite's database, every other server a test boots gets one of its own,
  and the test process reaches each server's review data by the repo's
  root. The docker smoke test runs `postgres:17` beside the image; its
  root-owned volume case plants `/data/repos` rather than an empty
  `gitstack.db`, which would hold the gate. It was not run for this
  stack.
- **Feedback** stores drop the screenshots folder argument; a screenshot
  is written in its item's transaction and goes with it on delete.
- **The performance doc's query by name** already read both `db.` and
  `pg.` spans, so it stays, with a note.

Checked locally: the stack-2 fixture's SQLite file through a dry run and
the real import into a database of its own on `gitstack-pg`, with a
server booted on it first: its gate waited on `import`, opened within
seconds of the commit, and served an imported user.

After review (2026-11-03), in the same reviews:

- **The gate reads the file against the import** (R2563). It opens after
  an import only while the file is as the import recorded it (size and
  modification time, and no `-wal` written since) or gone; a file that
  changed, as a rollback to the SQLite build changes it, or a file beside
  a fresh install's record, holds it until `appdb import --replace`. With
  no record and no file it records a fresh install only when the database
  holds no review data (`review_repos`); otherwise it holds, so a volume
  that comes up empty at the switch cannot serve an empty app. A step
  waiting on the operator polls every second (`readygate.Waiting`) rather
  than backing off to 30 seconds.
- **The import runs at boot** (R2563, 2026-11-07, at Joel's ask): while
  the gate awaits the import (the file there, no `app_import` row), the
  db node's step runs the plain import in process (`appdb.BootImport`),
  so the switch is a deploy with no step by hand. It holds an advisory
  lock for the whole run, as every real import now does, the command
  too; a second server booting at once tries for it
  (`pg_try_advisory_lock`, every 250 ms for up to 60 seconds), then finds
  the first one's row and copies nothing. Past the 60 seconds it gives up
  with "another import holds the lock", logged at Warn, and the gate
  tries again. It relies on the import's own
  refusal of tables with rows, so it never copies over what a server
  wrote, and never runs `--replace`. A refusal (`appdb.ErrRefused`: rows,
  another migration, a file off the baseline, a path that is not a file,
  a screenshot name outside its folder, a value Postgres cannot store, a
  copy that does not verify) is logged at Error and the gate waits, as before, for the
  command; the step does not copy again until the server restarts, since
  the same file and database refuse alike and each try copies the whole
  file. A failure of the moment (Postgres gone mid-copy) retries with the
  gate's backoff. The reason stays in the log and the gate's status, not
  in the public health check, which names only the step (#143).
  `GITSTACK_APP_IMPORT=manual` turns it off (`check-config` validates
  it), and `app_import.method` records `boot`, `command` or `fresh`. The
  stale and missing-file states stay by hand.
- **The stale gate's advice** (R2563): a file whose stamp changed was
  only moved or restored as often as it was written by a rollback, and
  `--replace` after a mere move would empty every row written since the
  switch. The gate's message and the runbook say to move the file aside
  when the SQLite build did not serve since, and `--replace` only when
  it did. `--replace` prints the import the database holds and each
  table's rows in Postgres beside the file's before it empties anything,
  and stops there without `--yes` (a dry run previews it). `imported_at`
  is written to the nanosecond, so the gate's `-wal` comparison is exact.
- **`--replace` refuses beside a server** (R2563): the pools and the
  listener name their connections `gitstack-server` and the import
  `appdb-import`, the one-shot subcommands `gitstack-server-cli` and
  gsadmin's direct mode `gsadmin` (`application_name`), and `--replace`
  refuses while `pg_stat_activity` shows a `gitstack-server` connection,
  so a second switch runs under `GITSTACK_MAINTENANCE=1` by construction
  as well as by the runbook.
- **The pools' waits** (R2561, R2562): database/sql no longer caps the
  connections; pgx's pool does, and a statement takes its connection in
  the connector under the statement deadline, so a saturated pool fails
  at 2 seconds instead of queueing as long as the caller's context. A
  ping is under the deadline too, so the health check cannot hang on a
  Postgres that stopped answering. `server_health` counts the acquires
  that found every connection lent out (`app_pool_queued_total`,
  `_queued_ms_total`, `_queue_timeout_total`, the same for
  `app_read_pool`), counted in the connector: pgx's empty-acquire counts
  also count dials, and database/sql's wait counts are always zero now
  that it caps nothing.
- **The list queries use their indexes** (R2561): the six `TextList`
  queries compare with `= ANY(ARRAY(SELECT json_array_elements_text(...)))`
  (and `<> ALL(...)` for the checks to keep). On a scratch database with
  150,000 checks, `ListGitHubChecksForRepoCommits` with 300 pairs is an
  index scan on `gh_checks_by_commit` (it was a sequential scan as `IN
  (SELECT ...)`), and `GetUsersByULIDs` uses the users' key; a NULL list
  matches nothing. The generated Go did not change.
- **The cache trigger only notifies** (R2562): `entity_cache_bump` sends
  `pg_notify` and writes no row, so two serializable transactions writing
  one cached table (a push and a land both write `repos`) no longer
  conflict over its version row. Nothing on Postgres read the versions;
  `entity_cache_versions` stays, empty, for the parity test, and its
  sqlc query went.
- **The listener's dial** has a 2-second connect timeout, as the pools do.
- **Railway's health check** (`railway.toml`: `/api/v1/health`, a
  300-second timeout, restart on failure) decides when a deployment is
  up; Railway does not probe it after the deployment is live, and
  `ON_FAILURE` restarts only a process that exits. So a 503 with `db:
  down` once the gate is open (Postgres lost after a good start) neither
  restarts nor rolls back the container; during a deploy the gate is
  closed while Postgres does not answer, and the check then passes with
  `db: waiting`. No Railway setting changed. This rests on Railway's
  documented behavior, not on a test here.
- 25P02 (a statement in a transaction already aborted) is not retried:
  it would hide the error that aborted it.

### The production dry run

Run on 2026-11-01 at 18:49Z, on the build with stack 2 (`092cac0b`),
over `railway ssh --service gitstack --environment production --
gitstack-server appdb import --dry-run`. It passed: every value fit,
no row referenced a missing parent, and each table's rows and hash
matched on both sides. Nothing was committed.

- **Source.** `/data/gitstack.db`, 490 MB at migration 48. The file
  keeps the pages webhook retention freed (20,932 rows deleted at the
  first deploy) until a vacuum; the rows left are much smaller.
- **Rows.** 32,690 in 43 tables. `webhook_events` (15,740) and
  `gh_checks` (14,648) are 93% of them; no other table passes 600.
- **Time.** 7.5 s for the check, copy and verify; 9.5 s with the
  `railway ssh` connection. `webhook_events` took 5.2 s of it (3.5 s
  copying its payloads), `gh_checks` 1 s.
- **For the switch.** The copy's share of the outage is seconds, not
  minutes; the outage is the deploys around it. The server stayed up
  and ready through the run.

### The production switch

Run on 2026-11-08. Stack 3 landed at main `9a801a2f` over `f4323351`
with main's CI green, and `mage deploy 9a801a2f` deployed it after
that commit's CI passed.

- **Outage.** The old container stopped at 04:36:57Z; the new server
  was listening at 04:37:10Z, about 13 s down. The plan expected about
  40 s from earlier deploys' gaps.
- **Copy.** The import at boot started at 04:37:01Z and took 9 s:
  31,053 rows in 43 tables (fewer than the dry run's 32,690, since
  webhook retention keeps deleting). Nothing was refused, and the gate
  opened 40 ms after the commit.
- **After.** No errors in the log; GitHub webhooks answered 202, and
  `gsadmin --env prod status` and `gs review list` read from Postgres.
  `/data/gitstack.db` stays for a rollback until stack 5.

### Session ids at rest

**Built 2026-11-15** (Joel's go). `sessions.id` was the `gs_session`
cookie value, in SQLite before the switch and in Postgres after it. Step
3.3's import copied the column as it was; the sign-in plan had assumed it
would hash it. Anyone who could read the table (a leaked backup, a
point-in-time restore copy, a database credential) could sign in as every
account with a live session: the sign-in plan's threat model's "Session
database leak" row.

The fix as built, which is one-way:

- **The store hashes at its boundary.** `identity/sessions/sessions.go`
  stores and looks up `auth.HashToken(cookie)` (`sha256:<hex>`, the form
  device tokens use) in `Get`, `Put`, `Renew`, `Delete` and
  `DeleteByUserExcept`'s kept id, and keys its in-memory map by the hash.
  The seven queries in `queries/sessions.sql` do not change.
- **One app migration hashes the rows in place**
  (`00009_session_id_hash.sql`), so every session stays signed in across
  the deploy:

  ```sql
  UPDATE sessions SET id = 'sha256:' || encode(sha256(convert_to(id, 'UTF8')), 'hex')
  WHERE id NOT LIKE 'sha256:%';
  ```

- **One caller compares a stored id with a cookie:** the admin user page's
  This browser mark (`adminUserSessions` in
  `ui/server/admin_users_handler.go`), which hashes the cookie with
  `sessions.Key` first.
- **The import hashes too:** `appdb import` copies a SQLite file's
  cookie-valued ids into tables already migrated past 00009, so after its
  verify it runs the migration's `UPDATE` in its transaction.
- **Tests:** the store's, the migration over rows an older build wrote
  (`db/session_id_hash_migration_test.go`), the import's, and the admin
  page's This browser case.

A build from before the migration looks sessions up by the raw cookie,
so a rollback past it signs every browser out (gs device tokens are a
table of their own and keep working). No data is lost, but the deploy is
not rollback-safe; Joel gave the go on 2026-11-15.

## Risks

| Risk | Mitigation |
|---|---|
| A write that relied on SQLite's single writer goes wrong under concurrency (an org with no owner, a re-added member, an import run twice, two checkout sessions) | `db.Tx` serializable with retry; the 7 known sites inside it (1.6); race tests that run on Postgres |
| The budgets are measured without the auth and registry queries | Contexts first (1.3 to 1.5), deployed before step 5.5's retake |
| Sort order and comparisons change with Postgres's collation | Every `text` column `COLLATE "C"`; the existing tests that pin orders run on Postgres |
| sqlc's Postgres type inference changes Go types (`int32`, `interface{}`) | `bigint` everywhere and explicit casts; the two expected breaks (`EXISTS`, `LIMIT`) are listed under the order of work; any other change to a generated struct or signature is a translation mistake, and the compile of every store finds it |
| A retried transaction returns its first attempt's outputs | Closures free of side effects, outputs reset at entry or set on success (1.6); all 16 `db.Tx` sites audited |
| Two writes take one handle as a user and an org | The `handles` table's primary key (1.6), since `SERIALIZABLE` does not cover the three Go checks |
| A row Postgres cannot store (NUL, invalid UTF-8, a mistyped value) stops the copy mid-outage | The copy checks first; the production dry run finds them before the outage is scheduled |
| The copy is wrong in a way counts miss | Per-table hashes over canonical rows, both sides, in the copy's transaction |
| The copy takes longer than expected (`webhook_events` payloads, `gh_checks`) | Measured by the dry run; `COPY`, not inserts; the `webhook_events` retention job (1.8) |
| The dry run slows production | It holds a SQLite read transaction and a Postgres transaction for its length; run it off-peak |
| A rollback, then a second switch | Stripe events resent from its dashboard and GitHub deliveries redelivered; `appdb import --replace` for the second copy |
| The port goes stale while other work adds queries or SQLite migrations | Kept short-lived; the parity test (on main from stack 2) and the copy's goose version check fail on any migration it missed |
| Deploys freeze between landing stack 3 and the switch | Land and switch in one session |
| A Postgres outage takes down the whole app | The ready gate (the server starts and answers 503, never crash-loops) and its alert; high availability decided before the switch: not yet, on 2026-11-01 (open question 6) |
| A Postgres restore splits the registry from the repos on the volume | The restore runbook lists and repairs the difference; the shadow's integrity check cross-checks |
| Connection limits | 10 per app pool; four pools far under 100 |
| Every server package's tests need Docker and Postgres | Already true for 14 packages; `pgtest` fails with the fix when Postgres is missing |
| Test time grows with 276 database creations | Template databases; the first review measures it; a per-test schema if needed |
| GitHub webhook deliveries during the outage are lost | The reconcile poll recovers issues, pull requests, reviews, comments, checks and branches; the installation and repository events are redelivered by hand after the gate opens |

## Open questions

Each with a recommended answer; the recommendation stands unless Joel
says otherwise.

1. **A planned outage with a one-time copy, no dual-write?**
   Recommended: yes. Minutes of downtime, scheduled after the production
   dry run gives the number.
2. **Rollback by redeploying the old build on the untouched SQLite file,
   losing app writes since the switch, with no reverse copy?**
   Recommended: yes, and delete the file after two weeks.
3. **Feedback screenshots in Postgres (`bytea`) or the bucket?**
   Recommended: Postgres. At most 2 MiB each and few of them; point-in-time
   restore covers them; the bucket's 45-day deletion rules are built for
   packs, and app code would need `objstore`, which today only the git
   side uses.
4. **Same database and schema as review data and refs, three migration
   sets, no foreign keys to `repos(id)` from the storage and review
   tables?** Recommended: yes, with an orphan check instead.
5. **Keep text timestamps and integer flags for the port?**
   Recommended: yes. Converting types is separate work, done only where
   a query needs it.
6. **High availability: decide before this switch, not at step 6.** Joel's
   call. After this step a Postgres outage is a full app outage (sign-in,
   repo pages, pushes, the API), where today it is a review data outage
   and the rest of the app keeps working. The storage design planned high
   availability for step 6, when Postgres starts deciding git writes;
   this step already makes Postgres the whole app's dependency.
   - Turn it on before the switch: a Postgres failover costs seconds
     instead of however long Railway takes to bring one instance back,
     for the price of Railway's HA conversion (`railway postgres ha`)
     and its extra instances, and it is in place for step 6 anyway.
   - Keep it at step 6: point-in-time restore
     exists, the ready gate keeps the server from crash-looping and
     brings it back by itself when Postgres returns, and there is no cost
     until then.

   The plan works either way. What it should not do is switch without
   the decision being made on purpose.

   **Decided 2026-11-01 (Joel): not yet.** The switch goes ahead on the
   single instance, and high availability waits (step 6 at the latest).
   What the research found: Railway converts an existing Postgres service
   under Config > High Availability, or with `railway postgres ha
   convert`; at today's size it costs about $15 a month more (an
   estimate); point-in-time restore on an HA cluster is not documented,
   and the restore drill relies on it; and the conversion drops
   connections for about 2 minutes, a planned outage of its own.
7. **`webhook_events` copied whole, plus a retention job?** Recommended:
   copy it whole, and add the retention job (step 1.8: delete `done`
   rows older than 30 days, keep every `failed` one) whatever the dry run
   shows. Nothing prunes the table today, and in Postgres every payload
   also sits in the WAL and in point-in-time restore's history. It
   deletes data, so it needs Joel's yes like any one-way change.
8. **The production dry run against the live server?** It reads SQLite
   only and commits nothing in Postgres. Recommended: yes, as step 4.1,
   with Joel's go like the switch.

## Rejected

- **Supporting both engines behind a setting**, as review data did per
  repo. Review data needed it because repos moved one at a time; here
  everything moves at once, and two engines would mean every query
  twice.
- **One pool for app and review data.** Simpler wiring, but a burst of
  webhook upserts could starve a push's review data unit of work.
- **`pgx` native (`sql_package: pgx/v5`).** Faster scans and batches, but
  it changes `*sql.DB`, `sql.ErrNoRows` and `db.Tx` at every store. It can
  follow later if the budgets ask for batching.
- **Locks per site instead of serializable transactions.** Each site
  needs its own analysis, and a missed one fails silently.
- **Folding the three migration sets into one baseline.** See "With the
  review data and storage tables".
