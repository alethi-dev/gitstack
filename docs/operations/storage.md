# Running the storage core

The storage core is the server's only storage
([the cloud storage design](../design/2026-10-17-cloud-storage.md), step 6,
and [no volume](../design/2026-11-15-no-volume.md)): every repo's refs and
the records of its packs are in Postgres, the packs are in a bucket (or a
folder, for a self-host), and each server keeps a cache of each repo on its
own disk. Every write takes the repo's lease in Postgres and runs in that
server's cache, and its commit step moves the refs in Postgres before git
answers. A cache can be deleted at any time: the next read fills it again
from Postgres and the bucket.

Production runs it on Railway Postgres and a Tigris bucket, with no volume
since 2026-11-16. Self-hosts
run it on a folder store, `file:///data/objects` on compose's
`gitstack-data` volume.

## Settings

| Variable | Value |
|---|---|
| `GITSTACK_DATABASE_URL` | the Postgres of the ref tables, the same database as the app tables and review data |
| `GITSTACK_OBJSTORE` | `file:///abs/path`, or `s3://bucket/prefix/` |
| `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`, `AWS_REGION`, `AWS_ENDPOINT_URL_S3` | the bucket's credentials and endpoint, for `s3://` |
| `GITSTACK_STORAGE_SCRATCH` | optional: the folder on the server's own disk for everything it keeps there (default `<temp dir>/gitstack-storage`; see [The scratch folder](#the-scratch-folder)). Its disk is the one the low-disk guard and `server_health`'s disk readings watch |
| `GITSTACK_STORAGE_CACHE_BUDGET` | how much of the scratch disk the repo caches may take before the core evicts idle ones, as a size (`20GiB`, `512M`; binary units) or a share of the scratch disk from `1%` to `90%`. Unset is `50%`. **Production must set a size**: on Railway the scratch path is the container's overlay, whose reported size can be the host's disk, so a share of it may never trigger eviction; `check-config` and the core's start warn about a share on Railway. Production uses `3GiB` (2026-11-14) |
| `GITSTACK_STORAGE_DELETES` | `on` lets the maintenance jobs delete; unset or `off` (the default) runs them dry, logging what they would delete. A database copy must never run with the real bucket and deletes on. Production has it on since 2026-11-14 |
| `GITSTACK_STORAGE_DELETE_AGE` | optional: how old junk must be before a job deletes it, for an unfinished upload, a replaced pack and a deleted repo alike (default 45 days: Railway's roughly 4-week PITR window plus two weeks). Shorter needs `GITSTACK_DEV_AUTH` (tests and the sandbox's labs); the server logs the age in effect at start |
| `GITSTACK_STORAGE_STALL_AFTER_UPLOAD`, `GITSTACK_STORAGE_STALL_AFTER_COMMIT` | the crash drill, dev auth only ([The crash drill](#the-crash-drill)) |

`GITSTACK_STORAGE` and `GITSTACK_STORAGE_HOOKLOG` are no longer read.

### A setting the core cannot use stops the server

A missing or malformed `GITSTACK_DATABASE_URL` or `GITSTACK_OBJSTORE`, an
on/off switch, a duration or a cache budget the server cannot read, a
delete age under the minimum: each stops the server, and `gitstack-server
check-config` (which `mage deploy` runs with production's variables before
every deploy) fails on it. So does a core that cannot reach Postgres or the
bucket at start, and a bucket whose binding marker names another database
([Binding a store](#binding-a-store)). The crash drill's stalls without dev
auth are ignored with a warning. Messages name the variable, never its
value ([production.md](production.md#checking-settings-before-a-deploy)).
Never set a storage variable on Railway without a `check-config` that
passed it.

While Postgres is down every repo read and write fails, since Postgres is
the truth; review data lives in the same database and is refused too
([backup-and-recovery.md](backup-and-recovery.md#review-data-in-postgres)).

### Production's storage variables

Production's variables, the storage ones among them, are managed as code
in `railway.ts` in the private `gitstack-internal` repo: change one there.
Before every deploy, `mage deploy` runs `check-config`, built at the
commit it deploys, with production's variables, and refuses a build that
fails it ([production.md](production.md#checking-settings-before-a-deploy)).

## The scratch folder

Everything the server keeps on its own disk is under the scratch folder:

| Path | Holds |
|---|---|
| `core/cache/<repo id>.git` | each repo's cache, kept within the cache budget ([The jobs](#the-jobs)) |
| `core/hooks/` | the hooks every leased git command runs: the commit step's `reference-transaction`, and receive-pack's `pre-receive` and `post-receive` |
| `core/spool/`, `core/checks/` | uploads on their way to the bucket, and the integrity checks' rebuilds and kept packs (`core/checks/kept/`) |
| `core/repos/` | the repo root's name space: a repo's path names it by id, and nothing is written there |
| `core/holder` | the server's lease holder id: the host name and a random suffix, made at first start |
| `core/gitstack-server.lock` | the instance lock |
| `github/` | the dev-only fake GitHub's repos (`GITSTACK_GH_APP_MODE=local`) |

**The holder id.** A server writes as `<id>` plus what tells this process
from its others: on Railway the deployment id (and the replica id when
set), else the machine's boot id. At start the core frees every lease its
own holder name holds, so a process restarted after a crash frees what its
dead predecessor left at once instead of waiting out the 30-second TTL. A
new deployment has a new name, so it never frees the old deployment's
leases while that one drains. The id lives as long as the caches beside
it: a restart keeps the container's disk and so the id, and a new
container (a deploy, a self-host's recreate) makes a new one, whose
predecessor's leases expire on their own. Never copy `holder` to another
server's scratch folder: two servers under one name would free each
other's leases.

**The instance lock.** `serve` holds an exclusive flock on
`core/gitstack-server.lock` for its lifetime, so a second server on the
same machine with the same scratch folder refuses to start instead of
sharing the caches and the holder id. `gitstack-server reviews` takes it
too, so it runs with the server stopped or in maintenance mode. The lock is
the flock, not the file: never delete it.

Older builds kept the holder id in `<data dir>/storage-shadow/holder` and
the lock in `<data dir>/gitstack-server.lock` (`GITSTACK_DATA_DIR`,
`/data` in the image). The first start of a build with the scratch layout
makes a new id, and a lease the old process left behind (one killed mid
write) expires within 30 seconds.

## Binding a store

The server never writes a bucket's binding marker. Until the store and
the database are linked, the jobs and the checks run but every delete is
refused, the console's `/admin/storage` shows a Not linked banner, and the
status says so:

```
NOT LINKED: every delete is refused until `gsadmin storage bind` links the bucket to the database (...)
```

A folder store is the exception: the server links a new, empty folder to
its database at its first start (a self-host's compose file, `mage dev`,
`mage sandbox firstboot`). A bucket is linked by hand, once per
environment:

1. Check that `GITSTACK_DATABASE_URL` and `GITSTACK_OBJSTORE` name this
   environment's own database and bucket (never another environment's).
2. `gsadmin --env prod storage bind` (on a self-host, `gitstack-server
   storage bind` in the server's container). It writes whichever of the
   bucket's `gitstack-binding` marker and the `storage_binding` row is
   missing so both hold one id and this database's identity (its
   cluster's system identifier and its name, which the database user
   reads with `pg_control_system()`), and prints which it wrote. A second
   run prints `already linked`. It refuses when both exist and name
   different ids: the two belong to different setups. It also refuses
   (`marker_exists`) when the bucket has a marker and this database has
   no binding, which is what a database pointed at the wrong bucket looks
   like, or when the marker and the row name another database (a copy of
   this one) or none (a link from before identities). Fix the URLs. Only
   when this database is meant to own that bucket (a restore into a new
   cluster, a move to a new database), adopt the marker: `--adopt` prints
   the marker's id and asks you to type it back, or pass `--yes-adopt
   <id>`. An adopt is audited as `storage.bind.adopt`. A bucket with no
   marker whose first `repos/` file this database did not write is
   refused too (`bucket_not_empty`): bind with `--force` only once you are
   sure it is this environment's bucket.
3. `gsadmin --env prod storage status` no longer shows `NOT LINKED`, and
   `gsadmin --env prod storage doctor` passes `bucket linked`.
4. Turn deletes on (`GITSTACK_STORAGE_DELETES=on`). Production's app key
   allows `s3:GetObject`, `s3:PutObject`, `s3:ListBucket` and
   `s3:DeleteObject` and denies `s3:DeleteObjectVersion` and
   `s3:DeleteBucket`, so a delete lands in Tigris's 30-day soft delete and
   the key cannot purge it.

`mage sandbox up` and `mage storage e2e` bind their fresh buckets
themselves, so they never adopt. The bind is an admin-only, audited route
(`POST /api/v1/admin/storage/bind`). It works while the storage core
refuses to start.

## The jobs

The core runs these on every server (per server) or on the one server
holding the job's lease in Postgres (cluster; `jobs.Leased`):

| Job | Every | Scope | Does |
|---|---|---|---|
| `storage-replay-pushes` | 1 minute, and at start | cluster | finishes the post-receive work (review records, events, the mirror push, the CI sweep) of a push whose refs are in the truth but whose post-receive never ran, because its server died or lost its lease between the two |
| `storage-cache-evict` | 5 minutes, and at start | server | measures the caches and deletes idle ones, least recently used first, until they fit the budget |
| `storage-cache-scratch-sweep` | 1 hour, and at start | server | removes what a killed git left in an idle cache: receive-pack's quarantine and git's `tmp_*` files, an hour old |
| `storage-check-written` | 15 minutes | cluster | the connectivity check (`git fsck --connectivity-only` over a rebuild from the truth alone) of each repo written since its last check. It keeps the packs it downloaded, per repo, in `core/checks/kept/`, and downloads only the packs written since; a kept pack is used only while the bucket's listing shows its files at their recorded sizes. A failed check empties the repo's kept packs, and a repo's are deleted after a day unused |
| `storage-check-all` | looks hourly, runs daily | cluster | the full check (`git fsck --full`) of every repo, once a day by its last run in `storage_schedule`, so deploys do not reset its day |
| `storage-compact` and the deletes | compaction hourly; orphan sweep, tombstone cleanup and purge look hourly and run daily | cluster | merges packs (tiered), deletes uploads that never committed, drops old ref tombstones and replaced packs, and removes repos deleted the delete age ago. Each deletes only files its rows name, never from a listing of the bucket, and only once they are the delete age old |
| `storage-audit` | looks hourly, runs daily | cluster | lists the whole bucket and logs the files no row names; deletes nothing |

`gsadmin storage maintain` runs compaction and the deletes now (it moves
no schedule); `gsadmin storage check [--full] [ns/name]` runs a check now,
recorded as the jobs' are.

**Cache eviction.** The budget is a target, not a cap: a fill goes ahead
even when every other cache is in use, and the server logs `a fill takes
the caches past their budget`. Between passes, a read or write whose sync
would download packs past the budget evicts idle caches first. A cache is
idle when no read or write uses it on this server, so a long clone or a
push never loses its folder. An evicted repo refills on its next read. The
other half of the disk is room for the checks' rebuilds and compaction,
which wait while the disk has less than twice a repo's live packs free,
plus 256 MiB. The 15-minute check's kept packs live in that half too:
about one copy of the live packs of each repo written in the last day.

**Sizing the budget on Railway.** A share of the disk reads the overlay's
size, which can be the host's rather than the container's allowance. To
measure the container's disk, run `df -B1 "$GITSTACK_STORAGE_SCRATCH"` (or
`df -B1 /tmp` when it is unset) in a Railway shell, or read
`cache_budget_bytes` in the `storage core on` log line; set about half of
what the container really has.

## The status, the doctor and the other views

The admin storage views read the truth through the core's operator view
(`gitserver/local/storageview`), from the admin API, so they work against
production with `gsadmin --env prod ...`, and the console shows the same at
`/admin/storage`. All of them only read, except `check`, `maintain`,
`pause-deletes`, `resume-deletes` and `bind`.

- `gsadmin storage status [ns/name]` names this server's lease holder, the
  leases held and expired, the pushes waiting for their replay, this
  server's caches against their budget, and each scheduled job's last run.
  Each repo is `matching` when the truth holds it and no check failure
  stands; `behind` while pushes wait for their replay; `mismatched` while a
  check failure stands, when the app lists a repo the truth has no row for
  or marks deleted (it reads as not found), or when the truth holds a live
  repo the app does not list (shown by its id); and `deleted` once marked
  deleted and gone from the app. It exits non-zero while any repo is not
  matching.
- `gsadmin storage doctor` checks every invariant and names each problem
  with its fix and its playbook entry
  ([the guide's debugging playbook](../guides/cloud-storage/README.md#14-debugging-playbook)):
  reachability, the link, the pause, the leases (only expired ones count
  as stuck), the uploads, the audit, the full check, the replays, the
  caches, the lease holder, every repo and the anomalies. It exits
  non-zero unless healthy.
- `gsadmin storage explain [-v] <repo>` explains one repo: its rows, packs,
  bucket files, uploads, pending pushes and each problem's fix.
- `gsadmin storage history <repo> [--since 24h] [--ref main]` is a repo's
  timeline from its rows.
- `gsadmin storage rebuild <repo id> <dir>` builds a bare repo from
  Postgres and the bucket alone, reading the truth directly with the
  storage variables set.

From 2026-11-09 (R2687) the storage's own queries are counted on the
request span like every other Postgres query, so the admin storage pages
show a higher `gs.pg.count` and `gs.pg.ms` than before that deploy.

## Pausing deletes

The orphan sweep, the tombstone cleanup and the purge delete from the
bucket. A pause stops all three; while it stands they delete nothing and
log what they would have deleted. Compaction keeps running; the files it
replaces wait for the tombstone cleanup. Only an operator sets the pause;
nothing detects a Postgres restore on its own.

```sh
gsadmin storage pause-deletes --reason "restoring Postgres"
gsadmin storage status            # DELETES PAUSED since ... by ...: reason, above the repos
gsadmin storage resume-deletes    # lists what the jobs would delete, then asks
gsadmin storage resume-deletes --yes
```

## After a Postgres restore

Every repo's refs, the review data and the app tables are in Postgres, so
a restore (point in time, or from a dump) takes them back to one moment
together. The bucket keeps the files written since; the restored rows name
none of them, so they are harmless, and caches newer than the truth are
read past and refilled. Before serving the restored database:

1. If it is a new database (another cluster, or another name), link the
   store to it with `bind --adopt` ([Binding a store](#binding-a-store)).
   The core refuses to start until then.
2. Start the server. Once any repo's review data is in Postgres, it starts
   in maintenance mode first, which runs no storage job, to raise the
   review counters
   ([backup-and-recovery.md](backup-and-recovery.md#after-a-postgres-restore)).
3. As soon as it serves, pause deletes. The pause goes through the
   server's API, so it cannot come earlier; the jobs delete only files the
   delete age old, so for a younger restore point the minutes in between
   are safe.
4. Run `gsadmin storage check --full` and resolve every failure.
5. Run `gsadmin storage doctor`. A repo whose history was rewritten after
   the restore point is offline, so that the restore does not bring back
   what its owner removed. The doctor names each one with the
   `gsadmin rewrite recover` command that applies the rewrite again from
   the copy kept in the bucket.
6. Read the list `resume-deletes` prints. A file the restored database
   would delete that a repo still needs is the danger: an upload that
   committed after the restore point reads as an orphan, and a repo
   restored after the restore point reads as due for purge. When in doubt,
   keep the pause and ask.
7. Resume.

The delete age means nothing the restored rows got wrong comes due soon
after the restore point, and the bucket's 30-day soft delete keeps
anything deleted by mistake; the pause makes it a decision. Design:
[Deletion safety](../design/2026-10-17-cloud-storage.md#deletion-safety)
and [Recovering after a Postgres restore](../design/2026-10-17-cloud-storage.md#recovering-after-a-postgres-restore).

## Alerts

Every `server_health` event (one a minute from each server) carries the
core's storage reading as `storage_*` properties, with `storage_mode` set
to `core`. A review data setting in error adds `config_error` and
`review_data_config_error`; otherwise every event carries
`review_catchup_failing`, which raises the alarm of its name, and
`review_pg_rtt_ms`, one round trip to that Postgres on an open connection
(-1 when it could not be asked), which raises none. Every event also
carries `environment` (`RAILWAY_ENVIRONMENT_NAME`, `production` in prod,
empty locally) and `host` (`RAILWAY_REPLICA_ID`, else the hostname). A
reading costs a Postgres ping, one query over small tables (one row per
repo or pack), the delete pause, the binding row, the database's identity
(`pg_control_system()`) and one read of the bucket's binding marker. It
never walks the repos (`gsadmin storage doctor` does that). It gives up
after 10 seconds and counts the storage down.

`storage_alarm` names the alarms that hold now, comma-separated, and
`storage_alarms` counts them. Alert on any of them except
`deletes_paused` and `not_linked`, which are expected to stand for days
(below).

| Alarm | Holds when | Look at |
|---|---|---|
| `down` | at least 5 of the readings in the last 15 minutes (one a minute) could not use Postgres or the bucket, in a row or not, so storage that flaps still counts | `storage_postgres_down`, `storage_bucket_down`, `gsadmin storage status` |
| `not_linked` | the bucket is not linked to the database, or the link disagrees | [Binding a store](#binding-a-store) |
| `mismatch` | a live repo has a failed integrity check with no pass since, or any repo (deleted ones too) has an open anomaly. A check that could not read Postgres or the bucket, or whose download was cut short while the bucket holds the whole file, is not a failure: it records nothing and the next pass checks the repo again (a pass stops after three such repos in a row), so an outage shows as `down`, never as `mismatch` (and as `checks_stale` if it outlasts 48 hours). A pack the bucket stores at another size than its row records is a failure | `gsadmin storage doctor`, then `gsadmin storage explain <repo>` |
| `deletes_paused` | a delete pause has stood for a day. A pause kept on purpose keeps this alert firing until it is resumed; the other alerts are not affected | [Pausing deletes](#pausing-deletes) |
| `checks_stale` | a live repo has gone 48 hours without a passing integrity check (a repo never checked counts from its first pack): the daily full check missed twice, for example while the scratch disk is too full for its rebuilds | `gsadmin storage doctor` (its `daily full check` line says when it last ran), the server log for `the full check ran` |
| `replays_stuck` | a live repo's pending push has waited 15 minutes for its replay, and neither a later write of the repo nor the replay job has finished it | `storage_replays_waiting`, `gsadmin storage doctor` (its `pending pushes replayed` line), the server log for `replay a pending push` |
| `config_error` | a review data setting the server cannot use (`GITSTACK_DATABASE_URL` missing or malformed) refuses review data on every repo, with `review_data_config_error` naming the variable | `review_data_config_error`, the admin console |
| `review_catchup_failing` | a branch has failed to catch its review records up to its manifest 3 times in a row ([the review data design](../design/2026-10-20-review-data-in-postgres.md), A push). Review storage being unavailable counts no failure. Its manifest pushes are refused, naming the operator's command, until a catch-up succeeds; the minute job keeps trying. `review_catchup_failing` counts the branches (-1 when Postgres could not be asked) | the server log for `catch-up failed`, then `gsadmin reviews skip-push <repo> <branch>`, which shows the branch's last error and what it would record before it writes anything |

Below their thresholds, `down` and `deletes_paused` are routine: a short
Postgres restart, a pause an operator is working under.

The other properties, for a dashboard or a closer look. -1 means unknown:
the value needs Postgres or the bucket, which this reading could not use
(`storage_down` is 1 then). The values read from Postgres are the same on
every server; the caches' are each server's own.

| Property | Meaning |
|---|---|
| `storage_mode` | `core` |
| `storage_down`, `storage_down_seconds`, `storage_down_readings` | 1 while this reading could not use the storage; how long without a break; down readings in the last 15 minutes |
| `storage_postgres_down`, `storage_bucket_down` | which one: 1 down, 0 up, -1 unknown |
| `storage_not_linked` | 1 not linked, 0 linked |
| `storage_deletes_paused`, `storage_deletes_paused_seconds` | the pause, and how long it has stood |
| `storage_mismatched_repos` | the repos `mismatch` counts |
| `storage_check_oldest_seconds` | how long ago the live repo checked longest ago last passed a check |
| `storage_replays_waiting`, `storage_replay_repos` | the pending pushes of live repos past the replay's one-minute delay, and their repos |
| `storage_replay_oldest_seconds` | how long the oldest has waited; `replays_stuck` at 900 |
| `storage_leases_held` | the live write leases, any server's |
| `storage_cache_bytes`, `storage_cache_budget_bytes`, `storage_cache_used_pct`, `storage_cache_repos` | this server's caches, as the last eviction pass measured them (moved by fills and evictions since), against the budget |
| `storage_cache_evictions_*`, `storage_cache_evicted_bytes_*` | evictions; `_total` since the server started, `_delta` since the last event |
| `storage_cache_cold_fills_*`, `storage_cache_request_cold_fills_*` | caches filled from nothing, the warm-up after a deploy included; and the cold fills a request waited on, not a background job. After a deploy `storage_cache_request_cold_fills_delta` should stay 0 |
| `storage_bucket_class_a_*`, `storage_bucket_class_b_*` | this server's HTTP requests to the bucket in the provider's two billing classes: A is PUT, POST, COPY and LIST (each listing page), B is GET, HEAD, DELETE and the rest. Every request the bucket answered counts, a put's resend and the HEAD after its 412 included, so a day's sum of the `_delta`s matches the provider's dashboard |
| `storage_bucket_bytes_in_*`, `storage_bucket_bytes_out_*` | body bytes downloaded from and uploaded to the bucket. Spans carry the same per request or job pass: `gs.bucket.requests` and `gs.bucket.bytes_in` on the root span |

The `disk_*` and `volume_*` properties, the health probe's disk fields and
the low-disk guard read the disk of the core's folder, the scratch disk
(no-volume decision 5). The `volume_*` names are from when they read the
volume's disk.

### The PostHog alerts

Two alerts cover the storage, the first also the background jobs. Both
are PostHog Trends insights on `server_health` with one `math: hogql`
series and a threshold alert, kept to `environment = 'production'`:

| Alert | Series | Interval | Fires |
|---|---|---|---|
| Ops: storage alarm or stuck job | `maxIf(arrayExists(x -> x NOT IN ('', 'deletes_paused', 'not_linked'), splitByChar(',', coalesce(toString(properties.storage_alarm), ''))) OR coalesce(toInt(properties.jobs_stuck_count), 0) > 0, properties.environment = 'production')` | hour | above 0 |
| Storage: not reporting | `countIf(properties.storage_alarms IS NOT NULL AND properties.environment = 'production')` | hour | below 30 |

- **Ops: storage alarm or stuck job** covers every alarm in the table above except
  `deletes_paused` and `not_linked`, which stand for days on purpose and
  show in `gsadmin storage status` and on the console's storage page. An
  alarm added to the server is covered without a change here. While one
  alarm stands unfixed, a second kind sends no new email, so fix or
  explain an alarm the day it fires. It also fires on a stuck background
  job (`jobs_stuck_count` above 0): a pass that has run past twice its
  job's interval, at least 15 minutes (`jobs.StuckAfter`). Passes of a
  job never overlap, so a stuck job does nothing more until its pass
  returns; a restart clears it. The plan allows five alerts, which is
  why the two share one.
- **Storage: not reporting** counts every event that carries
  `storage_alarms`, which every core event does, so it catches a server
  that stopped sending events. One server sends 60 an hour and a deploy
  costs a minute or two, so 30 leaves room. With several servers all the
  time the count is their sum and stops seeing one go quiet: break the
  insight down by `host` then.

Without a volume, the `disk_*` properties on Railway read the host's
shared disk, not the container's, so alert on `storage_cache_used_pct`
(the caches against their budget) instead.

When an alert fires, run `gsadmin --env prod storage doctor`, which names
every problem with its fix. The email does not say which alarm fired;
this query does, and the one after it names stuck jobs:

```sql
SELECT alarm, count() AS minutes, max(timestamp) AS last_seen
FROM events
ARRAY JOIN splitByChar(',', coalesce(toString(properties.storage_alarm), '')) AS alarm
WHERE event = 'server_health' AND properties.environment = 'production'
  AND timestamp > now() - INTERVAL 1 DAY AND alarm != ''
GROUP BY alarm
ORDER BY minutes DESC
```

```sql
SELECT job, count() AS minutes, max(timestamp) AS last_seen, max(properties.build) AS build
FROM events
ARRAY JOIN splitByChar(',', coalesce(toString(properties.jobs_stuck), '')) AS job
WHERE event = 'server_health' AND properties.environment = 'production'
  AND timestamp > now() - INTERVAL 1 DAY AND job != ''
GROUP BY job
ORDER BY minutes DESC
```

## Repairs

`gitstack-server reviews raise-counters` installs the core in its own
process (`storagenode.InstallForTool`): each repo is read in its cache
synced to the truth, under its lease, with the commit step on the tool's
own hook socket. It takes the instance lock on the core's folder, so run
it with the server stopped or in maintenance mode. It reuses the server's
caches, writes as the folder's holder with `-tool` added, and runs none of
the core's jobs. That holder never frees a server's leases. A tool that
crashed holding a lease has it freed by the next run only within the same
Railway deployment (or, off Railway, the same boot); after a redeploy the
lease waits out its TTL. A crashed tool also leaves its hooks folder and
socket in a `gstool*` folder of the system's temp dir (`$TMPDIR`, `/tmp` on
Railway), which is safe to delete once no tool runs.

## The crash drill

With dev auth, `GITSTACK_STORAGE_STALL_AFTER_UPLOAD` holds every commit
step between its upload and its Postgres transaction, and
`GITSTACK_STORAGE_STALL_AFTER_COMMIT` between that transaction and its
answer to git, both under the repo's lease: the windows the end-to-end run
kills the server in. Without dev auth the core ignores them and logs a
warning.

## The sandbox

Every sandbox runs the storage core, as every server does:

```sh
mage sandbox up                        # starts gitstack-pg and gitstack-minio when they are not running
(cd dev/sandbox/checkout/sandbox && ../../gs-as dev push)   # every write goes to Postgres and the bucket
./dev/sandbox/gsadmin storage status   # every repo, read from the truth
./dev/sandbox/gsadmin storage check            # the 15-minute check, now
./dev/sandbox/gsadmin storage check --full     # the daily full check, now
./dev/sandbox/gsadmin storage maintain         # compaction, orphan sweep, tombstones, purge, now (moves no schedule)
./dev/sandbox/gsadmin storage rebuild dev/sandbox /tmp/rebuilt.git   # a repo from Postgres and the bucket alone
mage sandbox destroy                   # also drops the sandbox's database and bucket prefix
```

`up` gives the sandbox a database of its own on `gitstack-pg`
(`gitstack_sandbox_<port>`, which its review data and app tables use too)
and a prefix of its own in the `gitstack-sandbox` bucket on
`gitstack-minio` (`sandbox-<port>/`), and writes the storage variables into
`dev/sandbox/server/sandbox.env`, with deletes on. Its scratch folder is
`dev/sandbox/server/storage-scratch/`. Every `up`, `reload` and `reset`
runs `./dev/sandbox/gsadmin storage bind` once the server is up, so the
sandbox's bucket prefix is linked to its database with no setup.
`./dev/sandbox/gsadmin` is gsadmin as the sandbox's site admin (user
`ops`), with the storage variables set for `rebuild`.

- A sandbox from before the core was the only storage that never ran the
  core keeps its repos in its old data dir, which the core never reads, so
  `up` and `reload` refuse it: run `mage sandbox reset`.
- `mage sandbox fixture` refuses: it writes its repo with plain git, which
  the core never reads.
- `mage dev` and `mage sandbox firstboot` run the core on a folder store
  (`storage-objects` and `storage-scratch` in their server folder), as a
  self-host's compose file does, and the server links it to its database at
  its first start. A dev env's `.env.local.github` can point
  `GITSTACK_OBJSTORE` at a bucket instead.

### The end-to-end run

`mage storage e2e` is the core's scripted end-to-end run. It needs `mage db
up` and docker. It boots its own server, set up like the sandbox's, over a
fresh database and a MinIO container of its own, which it stops for the
outage; it never touches `gitstack-minio` or your sandbox, and removes
everything it made.

It starts with repos, a reviewed and partly landed stack and an import. It
takes a push, a new branch, a force push, a branch delete, a review stack
with an amend, a land and a stacked land, a repo create, an import with a
pull and a repo delete, and after each checks that the ref rows equal what
the server serves and that a repo rebuilt from Postgres and the bucket
alone matches. It then wipes every cache, checks that no repo has a folder
under the repo root, checks that `gsadmin storage status`, `check`,
`explain` and `doctor` answer for every repo from the truth, takes a pack
out of the bucket (the check fails, and the next server_health event, sent
to a fake PostHog, carries the `mismatch` alarm; with the pack put back the
alarm clears), runs `gitstack-server reviews raise-counters --all` with the
server stopped (every repo is raised from the truth), restarts with
`GITSTACK_STORAGE_CACHE_BUDGET=1KiB` (idle caches are evicted, every repo
reads as before, and a clone and a push of an evicted repo refill it from
the truth), kills the server mid-push (before and after receive-pack's
commit) and mid-land (before and after main moved), stops its MinIO, races
two pushes to one branch, and starts a second server over the same truth:
a push to it waits for the first server's lease, gets a 503 once the wait
passes 30 seconds, and a stale push to it is refused by the
compare-and-swap. A failure prints the tail of the server's output; with
`STORAGE_E2E_LOG_DIR=<folder>` set, the run also writes every server's
whole output there.

## Looking at the storage by hand

Two shortcuts open the storage's database and bucket with no setup:

```sh
mage storage psql                                    # psql on the sandbox's storage database
mage storage psql "SELECT * FROM storage_guard"      # one query
mage storage bucket                                  # mc ls of the sandbox's bucket prefix
mage storage bucket ls --recursive repos/<repo id>/  # paths are relative to the prefix
mage storage bucket cat gitstack-binding
```

They read this worktree's `dev/sandbox/server/sandbox.env` (the lines
`mage sandbox up` wrote) for the database name, the bucket and the prefix,
and run psql inside `gitstack-pg` and mc inside `gitstack-minio`, so
nothing needs installing. mc's first argument is its subcommand; every
later argument that is not a flag is a path under the prefix.

### Production

`--env prod` points both shortcuts at production. Until
`~/.config/gitstack/storage-prod.env` (below) names its database and
bucket, each shortcut prints exactly what is missing and how to set it up.
Production is **read only by construction**:

- **psql** goes through the Railway CLI with the operator's own login:
  `mage storage psql --env prod` runs `railway connect <service>
  --environment production` (a psql shell over the service's public proxy,
  or SSH when it has none), and `mage storage psql --env prod "<query>"`
  reads the service's `DATABASE_PUBLIC_URL` with `railway variable list
  --service <service> --json` and runs the local psql with the connection
  in `PGHOST`, `PGUSER`, `PGPASSWORD` and the like, never on psql's command
  line. Every session runs with `PGOPTIONS='-c
  default_transaction_read_only=on'`, so a write fails with `cannot execute
  ... in a read-only transaction`. That guards against accidents only: the
  session still logs in as the database owner, and `SET
  default_transaction_read_only = off` undoes it. A role with SELECT only,
  its URL in the settings file, would keep a plain session from writing at
  all. `--write` drops the read-only setting: it prints a red warning and
  starts psql only once you type `prod` back. A fix that writes (resolving
  an anomaly) is printed as a manual step with `--write`, never as a plain
  command. Nothing stores the database password locally. The CLI refreshes
  its login by writing `~/.railway/config.json`, which an agent sandbox
  blocks: run it outside the sandbox.
- **The bucket** goes through `mc` (`brew install minio/stable/mc`) with a
  **read-only key made for people**, never the app's `AWS_ACCESS_KEY_ID`:
  the app's key can write and delete, and no tool a person runs by hand
  should be able to. The shortcut runs only `ls`, `cat`, `stat`,
  `find`, `du` and `tree` and refuses any other mc subcommand, and `find
  --exec` (which runs any command), before it reads a setting. mc gets the
  key through `MC_HOST_prod` and a throwaway config folder, so it is never
  written to `~/.mc`.

Both read `~/.config/gitstack/storage-prod.env` (`$XDG_CONFIG_HOME` moves
it), one `KEY=VALUE` per line, kept local and `chmod 600`; a file anyone
else can read is refused, with the `chmod` to run:

```sh
PG_SERVICE=<the Railway Postgres service holding the storage tables>
RAILWAY_ENV=production
# RAILWAY_PROJECT=<project id>    only when the checkout is not railway-linked
BUCKET_URL=s3://<bucket>/<prefix>/   # as the server's GITSTACK_OBJSTORE
S3_ENDPOINT=https://<the provider's S3 endpoint>
READ_KEY_ID=<a read-only key id>
READ_KEY_SECRET=<its secret>
```

Check the file with `mage storage bucket --env prod ls` and `mage storage
psql --env prod "SELECT * FROM storage_guard"`.

## Going back

Going back means deploying an older build: every build since 2026-11-08
runs the core, and every build since batch A of the no-volume plan runs
nothing else. A build from before batch A needs `GITSTACK_STORAGE=core`,
which production no longer sets (removed 2026-11-17): without it that
build starts with the shadow off and serves an empty data dir as the
truth, so do not roll back past batch A. Rebuilding a volume from the
bucket is not a supported path.
