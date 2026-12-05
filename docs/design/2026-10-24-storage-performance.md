# Performance on cloud storage

Companion to [2026-10-17-cloud-storage.md](2026-10-17-cloud-storage.md).
It is step 5.5 there: measure how fast the app is today, set budgets, and
keep the app inside them as the app tables move to Postgres (step 5), the
bucket becomes the truth (step 6) and the volume goes away (step 7).

## Status

Plan written 2026-10-24. The baseline below was measured the same day,
from production traces. Step 1 of [the plan](#the-plan), the
instrumentation, is built (see [As built](#as-built)) and deployed
(2026-10-24, build `fd6f01f`). The first production readings: one
Postgres round trip takes 0.64 ms; the user page made 8 Postgres queries;
a branch manifest read made 9 Postgres queries and started 13 git
processes. Step 4, the local delay test, is built too (`mage sandbox
perf`, see [Local delay test](#local-delay-test)); its first run is
recorded there, with [where a push's queries go](#where-a-pushs-queries-go).

Steps 2 and 3 are done (2026-10-30): the
[baseline retake](#baseline-2026-10-30) over the cutover's first week,
and the [budgets](#budgets) set from it. The
[review data schema](#the-review-data-schema) change was planned in its
section (2026-10-30) and is built (2026-10-31, see
[as built](#the-review-data-schema-as-built)). The round trip fixes
that follow it are built (2026-11-01, see
[as built](#the-round-trip-fixes-as-built)): in the local delay test a
push makes 24 Postgres round trips, down from 37, and a land 21, down
from 31. Two of the three fixes are in; reusing reads within a request
is skipped.

Retaken on 2026-11-01 with every app query counted, from production
only (see [the retake](#the-retake-with-app-queries-counted-2026-11-01)):
counting SQLite and Postgres together, the review read, the review
pages, lands, the feedback writes, the repo home, the user page and the
review queue count all pass 20 at p50 (27 to 67). Most of it is the
repo, the user and their memberships read again by each layer. The
fixes are proposed there. The two that go before the app table switch
are built (2026-11-01, see
[fixes 1 and 2, as built](#fixes-1-and-2-as-built)): a per-request memo
for those lookups and the admin snapshot out of the request. In the
local tests the review read goes from 26 queries to 14, the review page
from 37 to 17 and a land from 41 to 27. Repeated queries are now counted
on every request span, and the core flows have query budgets in the
test suite ([keeping query counts down](#keeping-query-counts-down-2026-11-01)).
A cache of the same lookups shared across requests is built on top
(2026-11-01, R2535 to R2544, not yet landed; see
[the entity cache, as built](#the-entity-cache-as-built)): with it warm,
the review read takes 6 queries, the review page 7, the repo home 8 and
a land 19, over [fixes 3 to 7](#fixes-3-to-7-as-built).

Measured under the storage core on 2026-11-09 (see
[the core against the budgets](#the-core-against-the-budgets-2026-11-09)):
the reads, the pages, comments and approvals, and clones and fetches
from a warm cache are inside their budgets; pushes (+751 ms server time
at the test's delays, against 100 ms) and lands (+63%, against 20%) are
not. Four fixes are built (R2690 to R2693): a request's reads share one
check of the truth, an upload's record is one statement, a fill
downloads eight packs at a time, and a push takes its lease once its
upload has landed. Under the core the catch-up job no longer fills
every repo's cache each minute (R2700). Six more are sized there.

The [plan for the remaining budgets](#plan-for-the-push-land-and-cold-cache-budgets-2026-11-11)
was written 2026-11-11, and its first two measurements were run the
same day ([results](#results-of-measurements-1-and-2-2026-11-11)): on
Linux the small repo's push is +207 ms with no delay, and on a repo
shaped like GitStack's own it is +2.5 s. The likeliest cause of most of
it is git walking the caches' 11,000 loose refs (the harness does not
trace git processes, so the gap is not split per command).

The query budget tests moved onto the storage core on 2026-11-16 and
their budgets were set, once, to the core's counts: one more query on a
read or page, seven more on a land, one more in pre-receive and three
more in post-receive, each the truth's own reads and writes of the
repo's refs. A cold cache's fill no longer reads the repo's state twice
([the query budgets on the core](#the-query-budgets-on-the-core-2026-11-16)).

## Why

Every remaining step moves data further from the code that reads it:

| Change | Where it shows | What it costs |
|---|---|---|
| App tables move from SQLite to Postgres (step 5) | Every page. The user page and repo home run up to 33 queries a request | SQLite answers in microseconds inside the server. Postgres is a network round trip per query, not yet measured in production |
| The bucket and Postgres decide every write (step 6) | Every push and land | A pack upload and a Postgres write before the push returns ([known limit 2](2026-10-17-cloud-storage.md#known-limits-and-the-plan-for-each)) |
| Caches fill from the bucket (steps 6 and 7) | The first request for a repo on a fresh server | A download of the repo's packs ([known limit 3](2026-10-17-cloud-storage.md#known-limits-and-the-plan-for-each)) |
| Two servers (step 7) | Pages that lean on in-memory caches | Misses where one server cannot see the other's cache |

None of these break anything, so nothing fails when one of them makes
the app slow. This step makes slowness something we measure and gate on.

## Baseline (2026-10-30)

The retake, a week after the cutover; the [budgets](#budgets) are set
from it. Server time per request from the same spans, `200` and `202`
responses only, in milliseconds. The window runs from the review data
cutover (2026-10-24 02:30 UTC) to 2026-10-30 22:00 UTC, 6.8 days, and
the latencies cover all of it. The query and process counts come from
the request span's `gs.*` attributes, which start at the instrumentation
deploy (2026-10-24 14:46 UTC), so they cover about 85% of each route's
requests. "Postgres" and "SQLite" are queries per request and "Git" the
git processes it started, each as the median and the most. The first
baseline's "after" column is repeated to compare.

The sample is small. Routes have 5 to 50 times the first baseline's
samples, but a route under about 50 requests is still thin, and agents'
bursts set the mix (on 2026-10-30 agents read reviews through the API
about 1,200 times).

The server restarted at each deploy: `80d75d8` (the cutover, 10-24
02:29), `2ccf4f3` (12:42), `5338ef2` (13:05), `fd6f01f` (the
instrumentation, 14:46), `3afdd70` (10-29 01:47), `8fc77c6` (10-29
12:28), `07a4016` (10-30 20:30, again at 20:36) and `d86dea7` (10-30
21:20). Only the last two change what a measured path does in
production (org members as
approvers, the review list's signals and filters), and they have about
90 minutes of traffic, too little to show. Split by deploy window, a
route's p95 moves by up to 25 times with no relevant code change between
(the user page: 119 ms to 2.9 s), so a difference under about 2 times is
the workload, not the code.

Pages:

| Route | 2026-10-24 after: n, p50, p95 | 2026-10-30: n, p50, p95 | Postgres | SQLite | Git |
|---|---|---|---|---|---|
| User page `GET /{ns}` | 19, 87, 3010 | 155, 56, 2091 | 12, 103 | 3, 34 | 6, 79 |
| Repo home `GET /{ns}/{name}` | 15, 62, 395 | 115, 94, 510 | 4, 7 | 3, 33 | 1, 24 |
| Review page `GET .../reviews/{reviewId}` | 5, 66, 370 | 256, 55, 241 | 6, 10 | 3, 22 | 8, 28 |
| Review patchset page `GET .../reviews/{reviewId}/{patchset}` | 1, 216 | 216, 40, 401 | 7, 9 | 4, 17 | 8, 26 |
| History `GET .../history` | 1, 29 | 11, 59, 227 | 2, 3 | 0, 14 | 2, 2 |
| Review queue count `GET /-/nav/queue/count` | 5, 68, 1838 | 36, 34, 2094 | 21, 53 | 3, 4 | 18, 53 |
| Search `GET /-/nav/search` | 5, 24, 99 | 33, 21, 227 | 7, 55 | 0, 0 | 1, 6 |

API and git:

| Route | 2026-10-24 after: n, p50, p95 | 2026-10-30: n, p50, p95 | Postgres | SQLite | Git |
|---|---|---|---|---|---|
| Push `POST .git/git-receive-pack` | 69, 241, 897 | 421, 305, 1452 | 0 (the hooks', below) | 1, 16 | 1, 1 |
| Ref advertisement `GET .git/info/refs` | 186, 4, 214 | 989, 6, 517 | 0, 1 | 0, 10 | 1, 18 |
| Of those, before a fetch | | 422, 3, 11 | | | |
| Of those, before a push | | 350, 176, 985 | | | |
| Clone and fetch `POST .git/git-upload-pack` | 134, 4, 294 | 666, 4, 193 | 0, 0 | 0, 0 | 1, 1 |
| Branch manifest `GET .../branches/{branch}/manifest` | 111, 18, 85 | 1026, 22, 87 | 6, 17 | 1, 15 | 5, 20 |
| Create review `POST .../reviews` | 46, 29, 113 | 298, 26, 68 | 10, 12 | 0, 4 | 4, 7 |
| Read review `GET .../reviews/{review_id}` | 133, 21, 52 | 1456, 18, 47 | 6, 10 | 2, 9 | 4, 21 |
| List reviews `GET .../reviews` | 42, 4, 11 | 263, 4, 14 | 1, 2 | 0, 1 | 0, 0 |
| Reply `POST .../threads/{root_id}/reply` | | 87, 51, 70 | 17, 17 | 7, 7 | 13, 19 |
| Resolve `POST .../threads/{root_id}/resolve` | | 43, 49, 74 | 18, 18 | 7, 7 | 13, 19 |
| Submit feedback `POST .../reviews/{review_id}/submit` | | 55, 49, 91 | 15, 16 | 7, 7 | 13, 19 |
| Stack description `POST .../branches/{branch}/description` | | 76, 22, 64 | 8, 8 | 0, 0 | 3, 3 |
| Land `POST .../reviews/{review_id}/land` | 9, 1910, 2876 | 37, 2322, 6637 | 39, 54 | 10, 15 | 34, 73 |
| Land a stack `POST .../reviews/land_stack` | 9, 2132, 4765 | 66, 2155, 4652 | 34, 94 | 9, 25 | 32, 106 |

The fetch and push split of the ref advertisements is by whether the
request ran `gitserver.PreparePush`, so it covers only the instrumented
part of the window.

A push's hooks (one each per manifest push, inside receive-pack's
request):

| Span | n, p50, p95 | Postgres | Git, median |
|---|---|---|---|
| `gitserver.PreparePush` (in a push's ref advertisement) | 350, 158, 960 | 1 | |
| `hook.pre_receive` | 341, 23, 129 | 7, 35 | 5 |
| `hook.post_receive` | 341, 53, 1055 | 16, 73 | 9 |

A land's steps, over all 125 lands (`gitserver.Land` p50 1921, p95
4642):

| Step | n, p50, p95 | Share of land time |
|---|---|---|
| `land.mirror_push` (inside `land.commit`) | 83, 1318, 2326 | 45% |
| `land.check_mirror` | 125, 528, 1366 | 30% |
| `land.build` | 85, 27, 2887 | 16% |
| `land.commit` outside the mirror push | 83, 77 on average | 2% |
| `land.facts` | 125, 20, 178 | 2% |
| `land.plan` | 125, 19, 67 | 1% |
| The rest (`after`, `catch_up`, `restack`, `approve`, `approve_start`, `reconcile_pending`, `lock_wait`) | | Under 1% each |

Without its two GitHub steps a land takes 153 ms at p50 and 2477 at
p95.

Postgres:

| Measure | n | p50 | p95 | Other |
|---|---|---|---|---|
| `review_pg_rtt_ms` in `server_health` | 9065 | 0.53 | 3.57 | p99 5.36, most 22.7, never failed |
| One traced query (`pg.select`, `pg.update`, `pg.insert`) | | 0.6 to 1.1 | 2.7 to 5 | |
| `pg.commit` | 1249 | 3.5 | 25.4 | |
| Every review record of the gitstack repo (`pg.select reviews`, whole repo) | 355 | 39 | 83 | |

What it says:

1. **Pages and API reads held.** Within the noise, every page and read
   is where the first baseline put it; with 5 to 50 times the samples,
   this is the better baseline. The review page's p95 went from 370 to
   241 ms, the branch manifest's from 85 to 87, a review read's from 52
   to 47. The repo home's p50 rose from 62 to 94 ms; its time is git
   (`gitserver.RepoFacts`, `gitserver.Refs`), and it has 115 samples
   against 15.
2. **Lands are mostly GitHub.** Checking the mirror and pushing to it
   take 75% of land time, 1.7 s of a median 1.9 s land. Without them a
   land's p50 is 153 ms. The p95 of 6.6 s is a slow rebase
   (`land.build` p95 2.9 s) on top of a slow mirror push. Postgres is
   45 to 70 ms of a land at p50 (`gs.pg.ms`).
3. **A push's tail is post-receive work that no span covers.** A push's
   p95 rose from 897 to 1452 ms. The 38 post-receive hooks over 500 ms
   averaged 1.2 s, of which their child spans account for 43 ms; each
   started 57 git processes, against a median hook's 9. That is the
   review recording of a big stack push. The spans cannot say whether
   it got slower or the first window had no big pushes.
4. **Every push first reads every review of the repo.** A push's ref
   advertisement runs `PreparePush`, a repo-wide repair of dangling
   patchsets: it loads every review record with all its patchsets
   (`ScanReviewRecords`) and lists every pin. On the gitstack repo,
   about 2,250 reviews, that one query takes 39 ms at p50 and 83 at
   p95, and the whole step 176 ms at p50. A ref advertisement before a
   fetch takes 11 ms at p95; the first baseline mixed the two.
5. **Lands, cross-repo pages and the hooks pass 20 round trips.** See
   the table below.
6. **A query costs about 1 ms, twice the round trip.** One round trip on
   an open connection is 0.53 ms at p50. Most traced queries take 0.6 to
   1.1 ms, and a `COMMIT` 3.5 ms at p50 and 25 at p95, since it waits for
   the write to be flushed. A reply spends 17 of its 51 ms in its 17
   Postgres queries.
7. **SQLite counts fell, by the mix.** The first baseline averaged 16
   and 17 SQLite queries on the user page and repo home; the median is
   now 3. On the repo home, many of the first window's queries came from
   the cached admin health snapshot, which an admin's page load
   refreshes when it is stale (user, session and billing counts), and
   fewer refreshes fell in this window. Step 5 moves these queries to
   Postgres.
8. **Browser numbers are still thin.** `ui_timing` has 124 events
   and `$web_vitals` 152. Server time stays the baseline.

Requests over 20 Postgres round trips, in the instrumented window:

| Request | Over 20, of all | Postgres, median and most | Where they go |
|---|---|---|---|
| Land a stack | 57 of 57 | 34, 94 | About 15 reads of the same reviews, the fixed cost of 3 transactions (about 13), the land journal (3), CI requests (2), LGTMs (1) |
| Land | 25 of 25 | 39, 54 | The same |
| User page | 22 of 136 | 12, 103 | One `pg.select review_repos` per repo (the facts' `RecordsVersion`): 34 a request when over 20 |
| Review queue count | 17 of 31 | 21, 53 | The same, 18 a request, plus one signals read per repo with open reviews |
| Search | 7 of 28 | 7, 55 | The same through `ReviewIndex`, 22 a request |
| Pin a repo `POST /{ns}/-/pins` | 3 of 3 | 32, 32 | The user page's reads |
| Split a review | 2 of 8 | 12, 47 | |
| Merge adjacent reviews | 1 of 3 | 19, 22 | |
| `hook.post_receive` | 90 of 341 | 16, 73 | The recording's writes and rereads ([where a push's queries go](#where-a-pushs-queries-go)) |
| `hook.pre_receive` | 33 of 341 | 7, 35 | The same |

## Baseline (2026-10-24)

Server time per request, from the OpenTelemetry spans production sends
to PostHog (`posthog.trace_spans`). It runs from the request entering the
app to the response leaving it, so Cloudflare and the browser are not in
it. Only `200` and `202` responses count. "Before" is 2026-10-20 03:00
UTC (when the database and git child spans started) to the review data
cutover at 2026-10-24 02:30 UTC; "after" is the cutover to 13:00 UTC the
same day. Times are in milliseconds. "Queries" is SQLite queries per
request, average and most.

Pages:

| Route | Before: n, p50, p95 | After: n, p50, p95 | Queries |
|---|---|---|---|
| User page `GET /{ns}` | 44, 126, 2359 | 19, 87, 3010 | 16, 32 |
| Repo home `GET /{ns}/{name}` | 65, 141, 623 | 15, 62, 395 | 17, 30 |
| Review page `GET .../reviews/{reviewId}` | 87, 79, 274 | 5, 66, 370 | 5, 7 |
| Review patchset page `GET .../reviews/{reviewId}/{patchset}` | 189, 121, 257 | 1, 216 | 12, 17 (before) |
| History `GET .../history` | 6, 172, 418 | 1, 29 | 8, 14 (before) |
| Review queue count `GET /-/nav/queue/count` | 39, 1073, 2987 | 5, 68, 1838 | 3, 5 |
| Search `GET /-/nav/search` | 20, 23, 877 | 5, 24, 99 | 0 |

API and git:

| Route | Before: n, p50, p95 | After: n, p50, p95 | Queries |
|---|---|---|---|
| Push `POST .git/git-receive-pack` | 208, 444, 1611 | 69, 241, 897 | 1 |
| Clone and fetch `POST .git/git-upload-pack` | 277, 5, 121 | 134, 4, 294 | 0 |
| Ref advertisement `GET .git/info/refs` | 439, 13, 424 | 186, 4, 214 | 0 |
| Branch manifest `GET .../branches/{branch}/manifest` | 678, 91, 182 | 111, 18, 85 | 2, 11 |
| Create review `POST .../reviews` | 222, 175, 313 | 46, 29, 113 | not traced |
| Read review `GET .../reviews/{review_id}` | 182, 39, 109 | 133, 21, 52 | 3, 7 |
| List reviews `GET .../reviews` | 64, 23, 94 | 42, 4, 11 | 0 |
| Land `POST .../reviews/{review_id}/land` | 28, 2559, 4593 | 9, 1910, 2876 | 9, 18 |
| Land a stack `POST .../reviews/land_stack` | 19, 2372, 5779 | 9, 2132, 4765 | 9, 12 |

What it says:

1. **Moving review data to Postgres made the app faster.** Push p50 went
   from 444 to 241 ms, creating a review from 175 to 29, the branch
   manifest from 91 to 18, listing reviews from 23 to 4. Reading a few
   Postgres rows beats scanning thousands of git refs.
2. **Today's slow spots are git, not the database.** The user page's p95
   of 2 to 3 seconds is almost all `gitserver.RepoFacts`. The review
   queue count's p95 is git too. A land takes about 2 seconds, and the
   spans cannot say where: the land path has no inner spans.
3. **Query counts are modest but will add up.** The busiest pages average
   16 to 17 SQLite queries and reach 33. If each becomes a 1 ms Postgres
   round trip, one after another, that adds 15 to 35 ms. On a repo home
   with a 62 ms p50 that is noticeable, and batching fixes it.
4. **The samples are small.** The "after" window is 10 hours. The baseline is retaken a week after the
   cutover, with the spans below added.
5. **Browser numbers are too thin to use.** `ui_timing` has 6 events and
   web vitals only cover the blog. Server time is the baseline.

### What the baseline cannot see

- **Postgres queries.** The review store (`internal/server/review/reviewdb`)
  and `refstore` record no spans. Creating a review shows 0 queries
  although it writes to Postgres.
- **The Postgres round trip in production.** Nothing measures it.
- **Inside a land or a push.** About 2 seconds of a land and all of
  receive-pack's work are one span each.
- **Inside `RepoFacts`.** The user page's slow call has no inner spans.
- **Bucket calls and cache fills.** They run in the background in shadow
  mode, so no request waits on them yet.

## The plan

1. **Instrument.** Built; see [As built](#as-built).
   - A pgx query tracer for `reviewdb`, naming each span
     `pg.<verb> <table>` the way SQLite queries are `db.<query>`.
   - Totals on each request span: query count and time for SQLite and
     Postgres, and the git processes started. A dashboard can then chart
     them without joining child spans.
   - Spans for the steps of a land and of a push's hooks, and inside
     `RepoFacts`.
   - The Postgres round trip in `server_health`, read each minute.
   - Not yet: `refstore`, `objstore` calls and cache fills. In shadow
     mode they run in the background, where no request span exists for
     them to record under, so they get spans at step 6, when they enter
     the request path.
2. **Retake the baseline** about 2026-10-31, a week after the cutover,
   with the new spans, and record it here. Done 2026-10-30; see
   [Baseline (2026-10-30)](#baseline-2026-10-30).
3. **Set the budgets** below against that baseline. Done 2026-10-30.
4. **Test locally with real delays.** Built: `mage sandbox perf` runs
   the sandbox with a proxy in front of Postgres adding 1 ms each way,
   runs a fixed script (push a review, comment, approve, load the pages,
   land) with and without the delay and prints both; see
   [Local delay test](#local-delay-test). Every later step reruns it.
   The bucket half is built too (2026-11-09): with the storage on, the
   delayed pass also delays every bucket call, through a proxy in front
   of MinIO ([the core against the budgets](#the-core-against-the-budgets-2026-11-09)).
5. **Fix what breaks a budget.** Expected work: one query per page where
   there is one per row today, caching hot reads, uploading the pack while
   receive-pack still checks the push, and sending each repo's requests to
   the same server. First, after the git path is removed (about
   2026-10-31): [the review data schema](#the-review-data-schema) change,
   then the round trip fixes in
   [where a push's queries go](#where-a-pushs-queries-go). Both are
   built ([as built](#the-review-data-schema-as-built),
   [as built](#the-round-trip-fixes-as-built)).
6. **Gate.** Step 5 ships to production only when the local test is
   inside budget, and is checked against production a week later. The
   flip (step 6) and the volume removal (step 7) ship only when the
   local test is inside budget with the new storage in the write path.

Steps 1 to 4 come before step 5, so the app table port lands measured.
Fixes follow each step that needs them.

## Budgets

Against the retaken baseline, at p95:

| What | Budget |
|---|---|
| Pages and API reads | At most 20% or 25 ms slower, whichever is larger |
| API writes (create review, reply, resolve, submit feedback, stack description) | The same as reads |
| Push | At most 100 ms slower after the flip |
| Clone and fetch from a warm cache | At most 20% or 25 ms slower, whichever is larger |
| Land | At most 20% slower |
| First request for a repo on an empty cache | Set from the local test before step 6 |
| Postgres round trips per request | Over 20 on one request is a bug to batch |

Set 2026-10-30 from [the retake](#baseline-2026-10-30). Two rules
changed from the plan: API writes get the reads' rule, since step 5
puts more of them on Postgres; and clone and fetch get the same 25 ms
floor, since 20% of an 11 ms ref advertisement is inside the noise.

| What | Baseline p95 (n) | Budget p95 |
|---|---|---|
| User page `GET /{ns}` | 2091 (155) | 2509 |
| Repo home `GET /{ns}/{name}` | 510 (115) | 612 |
| Review page `GET .../reviews/{reviewId}` | 241 (256) | 289 |
| Review patchset page | 401 (216) | 481 |
| History, thin | 227 (11) | 272 |
| Review queue count, thin | 2094 (36) | 2513 |
| Search, thin | 227 (33) | 272 |
| Branch manifest | 87 (1026) | 112 |
| Read review | 47 (1456) | 72 |
| List reviews | 14 (263) | 39 |
| Create review | 68 (298) | 93 |
| Reply | 70 (87) | 95 |
| Resolve, thin | 74 (43) | 99 |
| Submit feedback | 91 (55) | 116 |
| Stack description | 64 (76) | 89 |
| Push `POST .git/git-receive-pack` | 1452 (421) | 1552 after the flip |
| Ref advertisement before a push | 985 (350) | 1085 after the flip |
| Clone and fetch `POST .git/git-upload-pack` | 193 (666) | 232 |
| Ref advertisement before a fetch | 11 (422) | 36 |
| Land | 6637 (37) | 7964 |
| Land a stack | 4652 (66) | 5582 |
| A land without its GitHub steps (`gitserver.Land` minus `land.check_mirror` and `land.mirror_push`) | 2477 (125) | 2972 |
| Database time (`gs.pg.ms` plus `gs.db.ms`) on the user page | 118 (133) | 143 |
| The same on the repo home | 110 (99) | 135 |
| The same on the review queue count, thin | 100 (31) | 125 |
| First request for a repo on an empty cache | | Set from the local test before step 6 |
| Postgres round trips per request | | 20 |

How to read them:

- **The user page and the review queue count are gated on database
  time too.** Their p95 is a facts recompute for many repos, which runs
  18 to 79 git processes (the user page's p95 swings 25 times between
  deploy windows), so a database change cannot show in it. Their
  database time can, and is gated at the pages' rule. So is the repo
  home's, whose time is mostly git as well.
- **A land is gated on its part without GitHub too.** GitHub takes 75%
  of a land, and no storage step changes it, so the whole land's
  budget is loose. Steps 5 to 7 change the rest.
- **Push budgets apply after the flip, as the plan says.** Until then
  the push path does not touch the bucket. The review data schema
  change and the round trip fixes should make a push faster, not
  slower; the local delay test checks them before they ship.
- **Thin rows are rechecked at the next retake.** Under about 50
  requests, a p95 is one or two slow requests. Their budget stands
  until a retake with more samples moves it.
- **The 20 round trip budget is already broken** by lands, the user
  page, the review queue count, search, pinning, and both hooks
  ([the table above](#baseline-2026-10-30)). The review data schema
  change and the round trip fixes are the batching it asks for; each
  one rechecks the table.
- **The Postgres round trip has no budget of its own.** It is 0.53 ms at
  p50 and 3.57 at p95. If it moves (Postgres high availability, which
  the flip needs, may add a hop), every row above moves with it, and
  the local delay test (`--delay`) says by how much before it ships.

## As built

Built 2026-10-24.

| What | Where it shows |
|---|---|
| `gs.db.count`, `gs.db.ms`, `gs.pg.count`, `gs.pg.ms`, `gs.git.count` | Attributes of every request span: SQLite and Postgres queries with their total time, and git processes started (counted, not timed) |
| `pg.<verb> <table>` | A span per review store query, such as `pg.select reviews` or `pg.begin` |
| `gitserver.Land` and `land.<step>` | A land's steps: `lock_wait`, `catch_up`, `approve_start`, `reconcile_pending`, `plan`, `check_mirror`, `facts`, `approve`, `build`, `restack`, `commit` (with `mirror_push` inside it), `after` |
| `gitserver.ReceivePack`, `hook.pre_receive`, `hook.post_receive`, `hook.lock_wait` | A push. The hooks reach the server on a connection of their own, so the request's traceparent rides to them in receive-pack's environment. Their work is counted on the hook spans' own `gs.*` attributes, not the push request's |
| `gitserver.RepoFacts` (with `repos` and `unchanged` counts), and per repo whose facts are computed `facts.compute` (with `repo`), `facts.uncovered`, `facts.landing` | The user page's slow call. A repo whose refs did not change gets no span of its own, since a dashboard view reads every repo |
| `review_pg_rtt_ms` in `server_health` | One round trip to the review data's Postgres on an open connection, each minute; -1 when it could not be asked |

Every review store query under a sampled request becomes a span, so
span volume grows with the deploy (about 60k a day before it); if the
cost needs it, `GITSTACK_TELEMETRY_SAMPLE_RATE` lowers it, for the totals as well as
the spans.

A first local run (a sandbox on this machine, Postgres in a local
container) already shows a target: landing one review made 29 Postgres
queries and started 21 git processes, over the budget's 20 round trips.

## Local delay test

Built 2026-10-24. With this worktree's sandbox running (`mage sandbox
up`):

```sh
mage sandbox perf [--delay 1ms] [--bucket-delay 10ms] [--runs 5] [--cold-runs 3] [--json <file>] [--spans <file>] [--repo fixture] [--linux]
```

It takes about a minute. It runs a fixed script twice, once as the
sandbox is and once with every round trip to the sandbox's Postgres
delayed, and prints a Markdown table: one row per action, the median of
the runs in each pass and the difference. `--json` also writes the
results to a file, to record a run.

Each run uses a branch of its own. As `dev` unless noted, it:

1. pushes a one-commit review (`gs commit --review`);
2. comments on it and approves it as `dev2`;
3. loads the user page, the repo home, the review page and the history
   page with a signed-in session, and reads the branch manifest through
   the API with `dev`'s token;
4. lands it (`gs submit`).

Each pass starts with a warm-up run the table leaves out: the first
requests after a restart open connections and fill caches.

How it works: `cmd/sandboxperf`, a dev tool only this target builds,
runs a small OTLP/HTTP collector for the sandbox's telemetry and a TCP
proxy in front of `gitstack-pg` that holds each chunk it forwards for
the delay, in each direction. The target writes a block into
`sandbox.env` that turns telemetry on and aims it at the collector, and
for the delayed pass points `GITSTACK_DATABASE_URL` at the proxy (same
database). It restarts the server for each pass. At the end, also after
a failure or Ctrl-C, it removes the block, writes the review data block
back and restarts the server.

What each column is:

- **Client ms**: how long the gs command or the HTTP request took, as a
  person waits for it.
- **Server ms**: the request spans' own time, added up over the action's
  requests. An action's requests are the request spans that start and
  end inside its time window; the script runs one action at a time and
  is the sandbox's only client.
- **Postgres round trips, bucket calls, git processes**: the
  `gs.pg.count`, `gs.bucket.count` and `gs.git.count` totals of those
  requests, plus a push's `hook.pre_receive` and `hook.post_receive`
  spans. (Until 2026-11-09 the table had a SQLite column; the app tables
  are in Postgres since 2026-11-08.) **Of them the storage core's** is
  the round trips to its ref tables, counted from their spans.
- **Added ms per Postgres query**: the server time the delay added,
  divided by the Postgres queries.

What it does not measure:

- **Bucket calls, with the storage off.** In shadow mode they run in the
  background and no request waits on them. Under the core the test
  counts and delays them, and runs cold caches too
  ([the core against the budgets](#the-core-against-the-budgets-2026-11-09)).
- **Production's scale.** The sandbox has one small repo and one user at
  a time. Compare the two passes with each other, not with production.
- **The browser.** A page load is the HTML alone, without the scripts,
  styles and fragments a browser fetches after it.
- **Work after the response**: background jobs and anything a request
  does not wait for.
- **Every round trip.** A query run alongside other work costs less than
  its count suggests. A round trip outside a traced query (opening a
  connection, checking one taken from the pool) costs time but is not
  counted.

The default delay is pessimistic. 1 ms each way is about 2 ms per round
trip, three times production's measured 0.64 ms; `--delay 300us` comes
closer to production. The proxy adds a little of its own: in the first
run each query took 2.3 to 2.6 ms longer, not 2.0.

### First run (2026-10-24)

A sandbox on a laptop, Postgres in the local `gitstack-pg`
container. Medians of 5 runs; each cell is the baseline, the run with
1 ms each way, and the difference.

| Action | Requests | Client ms | Server ms | Postgres queries | SQLite queries | Git processes | Added ms per Postgres query |
|---|---|---|---|---|---|---|---|
| push a review | 8 | 1472 → 1583 (+112) | 606 → 698 (+92.4) | 37 → 37 (+0) | 6 → 6 (+0) | 28 → 28 (+0) | 2.5 |
| comment | 1 | 191 → 213 (+21.9) | 101 → 125 (+24.0) | 12 → 12 (+0) | 1 → 1 (+0) | 9 → 9 (+0) | 2.0 |
| approve | 1 | 184 → 212 (+28.3) | 121 → 146 (+24.9) | 13 → 13 (+0) | 2 → 2 (+0) | 11 → 11 (+0) | 1.9 |
| user page | 1 | 113 → 132 (+18.4) | 113 → 131 (+18.4) | 5 → 5 (+0) | 10 → 10 (+0) | 9 → 9 (+0) | 3.7 |
| repo home | 1 | 41.5 → 55.1 (+13.6) | 41.2 → 54.9 (+13.7) | 4 → 4 (+0) | 9 → 9 (+0) | 1 → 1 (+0) | 3.4 |
| review page | 1 | 143 → 149 (+6.3) | 143 → 149 (+6.3) | 7 → 7 (+0) | 3 → 3 (+0) | 15 → 15 (+0) | 0.9 |
| history page | 1 | 38.2 → 43.1 (+4.9) | 37.9 → 42.8 (+4.9) | 2 → 2 (+0) | 1 → 1 (+0) | 2 → 2 (+0) | 2.4 |
| branch manifest API | 1 | 55.3 → 60.8 (+5.6) | 54.9 → 60.4 (+5.6) | 3 → 3 (+0) | 1 → 1 (+0) | 5 → 5 (+0) | 1.9 |
| land | 5 | 708 → 820 (+112) | 313 → 412 (+98.8) | 31 → 31 (+0) | 3 → 3 (+0) | 27 → 27 (+0) | 3.2 |

What it says:

1. **Pushes and lands make the most round trips.** A push made 37
   Postgres queries with its hooks and a land 31, so the delay added
   about 100 ms to each, the most of any action.
2. **One comment or approval costs 12 or 13 queries.** That is a lot for
   one write; the delay added about 25 ms to each.
3. **Pages read little from Postgres today.** They made 2 to 7 Postgres
   queries, but the user page and repo home also made 10 and 9 SQLite
   queries. Those move to Postgres in step 5, which at this delay adds
   about 20 to 25 ms more to each, unless they are batched.
4. **The user page and repo home lose more than their queries explain.**
   The user page's 5 queries took 11 ms longer between them, but the page
   took 18 ms longer: some round trips happen outside a traced query.
5. **The review page hides its queries.** They run alongside its 15 git
   processes, so 7 queries added only 6 ms.

### Where a push's queries go

A rerun with every query span kept, one `gs commit --review`. It sends 8
requests: the commit's push, the review's create call, and the
manifest's push, each push with 2 ref listings first.

| Step | Postgres queries |
|---|---|
| The commit's push (2 ref listings, then receive-pack) | 2 |
| Create the review | 11 |
| The manifest's push (2 ref listings, then receive-pack) | 1 |
| That push's pre-receive hook | 8 |
| That push's post-receive hook | 15 |
| **Total** | **37** |

Where they come from:

1. **About 15 are each write's fixed cost.** Each of the 3 write
   transactions sends `BEGIN`, inserts the repo's `review_repos` row if
   missing, locks it with a second query, bumps `records_version` with a
   third, then `COMMIT`.
2. **About 9 read the same reviews again.** Each step loads them afresh.
3. **About 13 are the writes themselves:** the review, the push, the
   branch row.

The fixes, and what each gives up:

| Fix | Saves per push | Cost |
|---|---|---|
| One statement for the row's create, lock and bump (`INSERT ... ON CONFLICT DO UPDATE ... RETURNING`) | About 6 | None: it locks the row the same way |
| Send `BEGIN` and `COMMIT` in one batch with the first and last query | About 6 | Only for queries that do not need the one before's answer; errors are harder to place in a batch |
| Reuse reviews read after the lock within one request | About 5 | A read from before the lock cannot be reused: it may be stale |

That takes a push from 37 to about 20, and a land down by a similar
share. The create call and the two hooks are separate requests, and the
hooks run before and after git moves the refs, so each keeps its own
transaction. Fewer of them means changing what `gs commit --review`
sends. The fixes wait until the git path is removed, about 2026-10-31,
and go in after the schema change below, which changes the same
queries. They are built; see
[the round trip fixes, as built](#the-round-trip-fixes-as-built).

## The review data schema

The review data tables
([00001_review_tables.sql](../../internal/server/review/reviewdb/migrations/00001_review_tables.sql))
copy the git store's shape: the review record is the old meta blob, the
op log is the old op refs. That was the point for the cutover: the same
shape let the shadow compare the two stores and keeps the way back to
git open. It is correct (the lock order, the version check on every
write, the append-only op log, filter columns generated from the stored
JSON) but shaped around the git files, not the queries pages run:

1. **Current state is not stored.** Whether a review is approved, by
   whom, and how many threads are open is rebuilt by replaying
   `review_ops` on every read (`ReviewsOps`). Every page shows these
   answers and recomputes them each time.
2. **A review is one JSON document, patchsets included.** Every read
   loads all of it, every write rewrites it, and it grows with each push.
   The author is filtered as `record->>'author_ulid'`, with no index.
3. **Everything is one repo at a time.** Every key starts with
   `repo_id` and the store opens one repo. "My open reviews" or
   "waiting on me" across repos cannot be one query.
4. **Reviews sort as text**, `('R' || num) COLLATE "C"`, to match git's
   ref order (R10 before R2). The primary key cannot serve that sort.
5. **Every write in a repo bumps one row**, `review_repos.records_version`,
   so a repo's writes queue behind it. Fine at today's size.

The change:

- **A summary per review**, updated in the transaction that appends each
  op: LGTM count, approvers, open threads, CI state. Pages read it
  instead of replaying the log. The op log stays the truth, so a rebuild
  from it fixes a summary that drifts; that rebuild and a check that
  compares the two are part of the change.
- **Real columns for what pages show and filter on:** author, title,
  tip, current patchset. Patchsets get their own table.
- **Cross-repo indexes:** `(author_ulid, status)`, and a reviewer table
  for "waiting on me".
- **Sort by `num`.**

It waits for the git path's removal (the
[review data](2026-10-20-review-data-in-postgres.md) design's tail,
about 2026-10-31): until then a repo can go back to git, which needs this
shape to export as the old blobs. The round trip fixes above follow it.

### Plan (drafted 2026-10-30)

From Joel's decision of 2026-10-24. **Implementation starts only after
the git path is removed** (the review data design's step 15 cleanup,
about 2026-10-31, on Joel's yes). Nothing below is built before then.

#### What reads the op log today

Three store reads return raw ops: `ReviewOps` (every op of one review),
`UserOps` (one author's ops on one review) and `ReviewsOps` (many
reviews, filtered by kind). The folds in `review/projection` turn them
into comments, thread state, LGTMs and re-review requests on every
read. Production code calls them from 12 places (the cutover's parity
check adds 3, which go with the git path; `aggregate.ReviewSignals` has
no caller left):

| Call site | Fold | Runs on |
|---|---|---|
| `local.Snapshot` | `ProjectReview`, and `ProjectReviews` for the stack's other reviews | Review page, patchset page, read review API |
| `local.Signals` | `SignalStates` | Review queue and dashboard (once per repo), stacks page, history filters, review list `signals=1` |
| `local.BranchManifest` | `SignalStates` | Branch manifest API, which most gs commands read |
| `local.landFacts` | `LGTMStates` | Every land |
| `local.Approvals` | `Approvals` | Admin activity |
| `local.LGTMs` | `LGTMState` | Withdraw an LGTM, request a re-review |
| `local.Comment` | `LookupCommentByID`, which replays the whole review | Reply, resolve |
| `local.OwnComment` | `WalkUserRef` | Edit or delete a comment |
| `resetReviewLGTMs` (abandon) | `LGTMState` | Abandon |
| `withdrawLGTMs` (post-receive) | `LGTMState` | A push that resets LGTMs |
| `threadOp` (pre-receive) | `LookupCommentByID` | A push carrying resolves |

Each is one query today, so the replay costs Go time more than round
trips; the round trips come from running it once per repo (the queue,
the dashboard) and once more in every write that checks a comment or an
LGTM.

The record has the same shape problem. `LoadReview`,
`ListReviewRecords` and `ScanReviewRecords` decode the whole JSON
record with every patchset, and `ReviewIndex` (search) and
`PreparePush` (every push) read every record of the repo: on the gitstack
repo that one query is 39 ms at p50.

#### The new shape

One goose migration, `00003`, in `review/reviewdb/migrations`:

- **`reviews` gets real columns:** `author_ulid`, `title`, `created`,
  `tip_sha`, `patchset` (the current one's number) and `pushed` (its
  time), beside `status`, `branch`, `base_branch` and
  `landed_commit_sha`, which stop being generated from the JSON.
  `record` keeps the rest of `store.Review`, without `patchsets`.
- **`review_patchsets`**, one row per patchset: `(repo_id, num,
  patchset)` as the key, and `kind`, `tip_sha`, `tip_tree_sha`,
  `base_sha`, `base_tree_sha`, `commit_shas text[]`, `old_tip_sha`,
  `predecessor`, `branch_push_id`, `created`, `pushed_by_ulid`.
- **The summary:** `open_threads` and `ops_seq` (the last op's seq,
  which replaces `OpVersions`) on `reviews`, and `review_lgtms (repo_id,
  num, reviewer_ulid, patchset, given, op_id)`, each reviewer's current
  LGTM as `LGTMState` folds it. A row per reviewer, not a count:
  whether an LGTM counts depends on the repo's policy and the
  reviewer's role, which the reader decides, and whether it is outdated
  depends on the patchsets after it.
- **`review_reviewers (repo_id, num, reviewer_ulid)`**, from
  `ReviewerULIDs`. The record allows a handle there today; the write
  resolves it to a ULID (handles are fixed at signup).
- **Indexes:** `reviews (author_ulid, status)` and `review_reviewers
  (reviewer_ulid)` across repos. The primary key serves `ORDER BY num`.

CI state stays out of the summary. A review's checks are in SQLite
(the GitHub checks table, keyed by commit), not in the review data;
once step 5 moves that table to Postgres, a join on `tip_sha` gives it.

How the summary stays right: every op is written by
`reviewdb.writer.AppendOps` and every record by `writer.SaveReview`
(the 4 op write call sites and 16 record write call sites in
production all reach them through `store.Apply`). Each recomputes the touched review's summary in
its own transaction, from that review's ops, with the projection's
existing folds, so the summary and a replay cannot disagree by
construction. That costs one indexed read of one review's ops and one
or two writes per op write, under the lock the write already holds.
`SaveReview` recomputes too, since a new patchset can make an LGTM
outdated. A check recomputes every summary from the op log and reports
any that differ (a job beside the review audit, and `gsadmin`); the same
function is the rebuild.

#### The queries that change

1. `SignalStates` and `LGTMStates` read `open_threads` and
   `review_lgtms` for the asked reviews, or come joined to the record
   list, so a page gets reviews and their signals in one query.
2. `LGTMState` (withdraw, abandon, post-receive) reads one review's
   `review_lgtms` rows.
3. `LookupCommentByID` reads that comment's ops alone, through
   `review_ops_by_comment`, not the whole review's.
4. `LoadReview`, `ListReviewRecords` and `ScanReviewRecords` read
   columns, and `review_patchsets` only for callers that need patchsets
   (a land, the snapshot, the dangling patchset repair). The lists that
   need only a summary (queue, dashboard, stacks, history filters,
   search, the review list) ask for that.
5. The dangling patchset scan before every push reads `num, patchset,
   tip_sha` from `review_patchsets`, with no JSON to decode.
6. `checkLGTMs` reads `review_patchsets`, not `record->'patchsets'`.
7. The 3 queries ordered by `('R' || num) COLLATE "C"` order by `num`.
   The contract suite's expectations of git's order change with them.
8. Across repos: the facts' and the search index's `RecordsVersion`, one
   query per repo today (34 on a heavy user page), becomes one query for
   all of a page's repos, a read on `DB` like `CatchupFailing`. "My open
   reviews" (`author_ulid, status`) and "waiting on me"
   (`review_reviewers` joined to `reviews`) become one query each, for
   the queue and the dashboard. The review list API's author filter
   moves off `record->>'author_ulid'`, and its reviewer filter out of Go
   into the query.
9. `OpVersions` reads `ops_seq`, not `max(seq)` per review.
10. `Approvals` (every LGTM ever given, for admin activity) stays a read
    of the op log; it is rare and needs the history.

#### Migration and backfill

One deploy, no dual write: production's review data is small enough to
migrate in place at startup.

1. `00003` adds the columns and tables and fills what SQL can: the
   columns from `record`, `review_patchsets` from
   `jsonb_array_elements(record->'patchsets')`, `review_reviewers` from
   the ULID entries of `record->'reviewer_ulids'`. Then it drops
   `patchsets` from `record`. Goose runs it at startup under its session
   lock, before the server serves.
2. A Go migration after it, or the rebuild run at startup before
   serving, fills the summary and `review_lgtms` with the projection's
   folds, and resolves reviewer handles. One op read per repo; seconds.
3. The check runs right after and must find no difference.

It is one way: dropping `patchsets` from `record` cannot be undone by
the migration's Down. The way back is the point-in-time restore from
before the deploy, so it needs Joel's yes before it lands, as every
one-way change does.

#### How it is checked

- **The contract suite** (`review/store/storetest`, on `reviewdb`):
  for each op kind, a thread's auto-unresolve, an LGTM reset by a
  patchset kind, a withdrawn LGTM, a retried bundle's repeated op ids,
  and abandon, the summary equals the fold of the op log. The
  `gitserver` contract suite (`gitserver/contracttest`) runs unchanged.
- **The check over real data:** on the seeded fixtures, and on a copy
  of production's review data before the deploy, with no differences.
- **The integration suite and the browser e2e** on the commit being
  deployed (Postgres is their only mode by then).
- **The local delay test**, `mage sandbox perf`, before and after,
  recorded in this doc. Expected: the page actions' Postgres queries
  hold or fall, a comment or approval gains one or two, the user page
  and dashboard stop growing with the number of repos.
- **Production:** the check finds no drift, and a retake a week later
  is inside the [budgets](#budgets).

What it should buy, from this baseline: the user page, review queue
count and search drop under 20 round trips (34, 18 and 22 of their
queries are the per-repo version read); a push stops reading 39 ms of
JSON on the gitstack repo; pages stop folding op logs in Go. The round
trip fixes in [where a push's queries go](#where-a-pushs-queries-go)
follow it and take back the writes' extra queries.

Joel's answers (2026-10-30), each the recommendation:

1. CI state stays out of the summary until step 5 moves the checks
   table.
2. The migration is one way; the way back is the point-in-time restore.
3. Reviewer entries become ULIDs on write.

He also approved reading `RecordsVersion` for a page's repos in one
query (item 8 above).

### The review data schema, as built

Built 2026-10-31, on the plan above, with these differences and details:

- **Migration 00003** (`review/reviewdb/migrations/00003_review_columns.sql`)
  turns `status`, `branch`, `base_branch` and `landed_commit_sha` into
  plain columns, adds `author_ulid`, `title`, `created`, `tip_sha`,
  `patchset` and `pushed`, and fills them, `review_patchsets` and
  `review_reviewers` from each record. Then it drops `patchsets` and the
  column fields from `record`. A record with no patchsets keeps its empty
  list, and one whose `patchsets` is not a list (one that never loaded)
  keeps it, so it fails to load as before. A check constraint
  (`reviews_record_split`) then refuses any record that holds a status,
  which is how a build from before 00003 writes one. Its Down refuses.
- **Migration 00004** is Go (`goMigrations` in `reviewdb.go`): it runs the
  summary check with fix over every repo, which folds each op log and
  writes its summary. On the sandbox's seeded fixtures it built 57
  summaries in 4 repos in 41 ms. In production that is
  one op read and one write per repo, a few seconds at most.
  The migrations have a deadline of their own, 5 minutes
  (`migrateTimeout`): `Connect`'s first attempt holds up the server's
  start for 3 seconds at most but runs on past that, so a slow migration
  is not cut off. Goose's session lock holds one pool connection for the
  whole run while 00004 works on others, so `Migrate` refuses a pool of
  fewer than 2 connections.
- **The summary has a table of its own**, `review_summaries (repo_id,
  num, ops_seq, open_threads)`, keyed like the op log rather than columns
  on `reviews`: ops can be written before a review's record and outlive
  its delete, and `OpVersions` answers for them.
- **`review_lgtms` keeps what `LGTMState` returns**, so a read gives back
  exactly what the fold did: `withdrawn`, `patchset` (kept through a
  withdrawal), `at` (the latest LGTM op's `created_at` as written, in
  place of `given`), `op_id` and `client_kind`.
- **Only op appends rewrite the summary.** The LGTM rows are the op
  fold alone; whether one is outdated is read against `review_patchsets`
  by the reader, so a record save has nothing to recompute. An append of
  ops the fold does not read (an edit, a re-review request) moves
  `ops_seq` alone. A comment or an approval costs two queries more than
  before: one read of the review's signal ops, one write of its summary.
- **`created` and `pushed` are text**, as the record spelled them, so a
  record reads back byte for byte. A save writes the row, its patchset
  rows and its reviewer rows in one statement, so a push's query count
  holds.
- **Lists still carry their patchsets**, read in the same query as one
  JSON array of the review's rows. Search's review index leaves them out
  (`store.Filter.NoPatchsets`). The queue, the dashboard, the stacks page
  and history read each review's tip and judge LGTMs outdated from its
  patchsets, so they keep them.
- **The dangling patchset scan before every push** reads `num, patchset,
  tip_sha` from `review_patchsets` (`store.Reader.PatchsetTips`).
- **`LookupCommentByID`** reads that comment's ops alone
  (`store.Reader.CommentOps`).
- **Across repos:** `store.RepoAdmin.RecordsVersions` reads many repos'
  versions in one query. The repo facts read it once per batch, and
  search, the dashboard's landed list and the pinned repos read it once
  per page through `gitserver.ReviewReads.ReviewIndexVersions`, then ask
  `ReviewIndex` only for the repos that changed. The indexes for "my open
  reviews" (`reviews_by_author`) and "waiting on me"
  (`review_reviewers_by_reviewer`) are built, but no page asks either
  question across repos yet: the queue and the dashboard evaluate every
  open stack of each repo for its chips. The review list API's author
  filter reads the column and its reviewer filter is SQL
  (`store.Filter.ReviewerULID`).
- **Reviewer handles:** the add-reviewer write resolves a handle to its
  user's ULID. Records that still held a handle were rewritten by a job
  that ran once at every start (`reviewer-entry-fix`), not by the
  migration, since users lived in SQLite; it was removed on 2026-11-23
  once production had none left to rewrite. An entry that names no user
  is kept as written and matches only a filter spelled the same way.
- **Order by `num`**: `ListReviewRecords`, `ListReviewIDs` and
  `ScanReviewRecords`. The unpaged review list API now lists R2 before
  R10 (`docs/api/reviews.md`).
- **The check** is `reviewdb.DB.CheckSummaries`: every repo is compared
  in one read-only snapshot that takes no lock, so a long op log never
  holds up a repo's writes. With fix, a repo that drifted is then locked
  (a plain `FOR UPDATE` of its row; a repo deleted meanwhile is skipped)
  for one short unit that re-reads only the drifted reviews' ops, folds
  them again and writes their summaries. The server runs it
  with fix every hour (`review-summary-check`), logging each drift as an
  error. `gsadmin reviews check-summaries [--fix]` runs it on demand
  (`POST /api/v1/admin/review-summaries/check`) and exits non-zero on
  drift it did not fix. It reported no difference on the seeded sandbox
  fixtures right after the migration, and none after the local delay
  test's pushes, comments, approvals and lands (69 reviews).

The local delay test before (clean main) and after, on the same sandbox:
medians of 5 runs, the baseline pass.

| Action | Postgres queries | Server ms |
|---|---|---|
| push a review | 37 → 37 | 608 → 535 |
| comment | 13 → 15 | 132 → 112 |
| approve | 13 → 15 | 128 → 102 |
| user page | 5 → 5 | 110 → 100 |
| repo home | 4 → 4 | 23.9 → 29.2 |
| review page | 7 → 7 | 119 → 104 |
| history page | 2 → 2 | 28.9 → 29.7 |
| branch manifest API | 3 → 3 | 59.8 → 51.0 |
| land | 31 → 31 | 341 → 278 |

The sandbox has 4 repos, so it does not show the per-repo version reads
going away; `ui/server`'s query-count test pins the dashboard at 8
queries cold whatever the number of reviews.

Before the deploy: a build from before 00003 does not refuse to start
against the migrated database. Goose skips the versions it does not
know, so it starts and serves, but cannot serve review data: its reads
decode records with no status, title, author or patchsets and refuse them
as invalid; its record writes are refused by `reviews_record_split`; its
op appends land without updating the summaries (the next hourly check
rewrites them). So never deploy the old image alone. The deploy is one
way, and the way back is the point-in-time restore from before it
together with the old image, which loses every review write since.

Run the check against a copy of production's review data first, with
this query for what would stop 00003 or not read back (a patchset number
twice in a record, a patchset that is not an object, a number that is
not a whole number, a commit list that is neither a list nor null):

```sql
SELECT r.repo_id, r.num FROM reviews r,
  LATERAL (SELECT CASE WHEN jsonb_typeof(r.record->'patchsets') = 'array'
                       THEN r.record->'patchsets' ELSE '[]' END AS ps) p
WHERE EXISTS (SELECT 1 FROM jsonb_array_elements(p.ps) e
              WHERE jsonb_typeof(e) <> 'object'
                 OR coalesce(jsonb_typeof(e->'num'), 'null') <> 'number'
                 OR (e->>'num') !~ '^[0-9]+$'
                 OR coalesce(jsonb_typeof(e->'commit_shas'), 'null') NOT IN ('array', 'null'))
   OR (SELECT count(DISTINCT e->>'num') <> count(*) FROM jsonb_array_elements(p.ps) e);
```

It is read-only and must return no rows.

Both ran on 2026-10-31. The query returned no rows on production. On a
point-in-time restore of production's Postgres, reached through
`railway connect --ssh`, the migrations took 18.5 s over the tunnel; every
review read back with every field equal to the record before, and the
check found no drift.

## The round trip fixes, as built

Built 2026-11-01, on the fixes in
[where a push's queries go](#where-a-pushs-queries-go), all in
`review/reviewdb` (`unit.go` holds the new part). Two of the three are
in; the third is skipped.

1. **The lock is one statement.** `INSERT INTO review_repos ... ON
   CONFLICT (repo_id) DO UPDATE SET repo_id = excluded.repo_id WHERE
   false` creates the repo's row on its first write and locks it. ON
   CONFLICT DO UPDATE locks the row in the strength its SET needs;
   naming the key column makes it FOR UPDATE's, as the `SELECT ... FOR
   UPDATE` it replaces took it, and `WHERE false` leaves the row as it
   is (`TestWriteHoldsTheRepoRow` checks the strength). The
   `records_version` bump is not in the lock, as the plan had it: a unit
   takes the lock before it knows whether it writes a record, and an op
   append must not bump. It moved into the record save's own statement
   instead (a CTE), so a save is one statement with its version.
   Description writes keep a bump of their own.
2. **BEGIN and COMMIT ride with other statements.** A unit's `BEGIN`
   goes out with its first statement, as one batch. The lock goes out
   with the write after it, ahead of it, so the lock order holds. A
   write whose answer nothing waits for goes out with the unit's next
   statement or with its `COMMIT`: the op insert (with the summary's
   read of the ops), the summary write, the push row, the push's output,
   a land journal's write and delete, and the clear of a branch's
   catch-up failures. So a pre-receive's unit is one round trip, and a
   comment's commit carries its summary. Two writes changed for it:
   `SetPushOutput` returns only its error (only tests read the push id
   it returned), and the push row and the land journal are plain
   inserts that the primary key refuses, in place of `ON CONFLICT DO
   NOTHING`, with the same message. A unit that sends no statement
   sends nothing.
3. **Reusing reads within a request: skipped.** Inside a unit, after
   the lock, a push or a land reads each record once. The repeated
   reads are handle reads before any unit: the carve's base checks and
   position lists, the catch-up's classification, the land's plan and
   facts (15 of the 27 round trips of a land of R1 under R2 and R3).
   They are made without the Postgres lock, and the fix's own rule
   forbids reusing them. Taking the lock at the start of every unit
   would put every read under it, and was tried: it saved one round trip
   a carve, but a unit's reads then hold the repo's row, so a write
   between a unit's read and its save, which `Mutate` retries, waits
   instead (`TestMutateRetriesOnContention` hung on it). That changes
   the locking, so it was dropped. Reusing the handle reads would need a
   handle to know that its operation holds the repo lock, and to drop
   what it read on every write; not done.

Details:

- **A batch is one round trip.** pgx sends a batch as one pipeline: one
  network round trip once its statements are prepared on the connection
  (preparing costs one more the first time, as for a single query). The
  tracer counts a batch once in `gs.pg.count` and gives it one span,
  `pg.batch`, with its statements in `db.statements`. So the Postgres
  counts of the local delay test and of the baseline's queries count
  round trips from here on, which is what the [budget](#budgets)
  counts. `reviewdbtest.CountQueries` logs a batch as one line.
- **Errors.** A write that waited and fails fails the statement it went
  out with, wrapped as itself ("reviewdb: append ops: ..."), and the
  unit rolls back. A failed statement always aborted the transaction, so
  what a unit commits is unchanged; only the call that reports the error
  moves (`TestUnitWaitingWriteFails`). A batch cut short by the unit's
  deadline is wrapped as the unit's ("reviewdb: unit: ..."), not as the
  statement it stopped on. A catch-up reports a failed resolve on its own
  line and goes on, so it first sends what waits (`store.Writer.Flush`,
  one round trip, only for a manifest with resolves): a failed earlier
  write fails the unit instead of reading as a failed resolve.
- **The unit's deadline.** A unit is `store.ErrUnitDeadline` once it has
  a connection and sent its `BEGIN`, which goes with its first
  statement; before that (no connection to be had) it is
  `ErrUnavailable`. So a catch-up whose first write waits behind another
  unit's lock past the deadline still counts a strike against its
  branch, as before.
- **Pinned:** a unit's round trips (`TestUnitRoundTrips`), a carve's
  (`TestCarveRoundTrips`: 7, was 11) and a land of R1 under R2 and R3
  (`TestLandRoundTrips`: 27, was 42). The contract suite runs unchanged
  but for `SetPushOutput`.

The local delay test before (clean main) and after, on the same
sandbox: medians of 5 runs, the baseline pass.

| Action | Postgres round trips | Server ms |
|---|---|---|
| push a review | 37 → 24 | 690 → 637 |
| comment | 15 → 10 | 164 → 129 |
| approve | 15 → 10 | 168 → 125 |
| user page | 5 → 5 | 127 → 126 |
| repo home | 4 → 4 | 27.1 → 56.5 |
| review page | 7 → 7 | 182 → 119 |
| history page | 2 → 2 | 32.4 → 43.4 |
| branch manifest API | 3 → 3 | 63.0 → 56.0 |
| land | 31 → 21 | 369 → 332 |

The round trips are exact. The times are not a result: other work on
the laptop (a load average of about 8) moved pages this change does not
touch by up to 2 times between runs (the repo home), and the delayed
pass's differences moved as much. What the fixes buy is a round trip
each: in production, where a query costs about 1 ms, about 13 ms a push
and 10 ms a land.

Where a push's round trips go now (the total is measured; the steps are
what each request's units send, with the reads before them as they
were):

| Step | Before | After |
|---|---|---|
| The commit's push | 2 | 2 |
| Create the review | 11 | 7 |
| The manifest's push | 1 | 1 |
| Its pre-receive hook | 8 | 4 |
| Its post-receive hook | 15 | 10 |
| **Total** | **37** | **24** |

The rest is reads before any unit (the recorded manifest, the stack's
base, the classification, the push's own row) and, inside the units,
statements that need the answer before them (the push number before
the patchset, the review number before its record, the record before
its save). A push of a stack still grows by 2 round trips a review (its
load and its save, from 3).

Against the [budgets](#budgets): no time budget can be read from this
run; production's retake answers that. The 20 round trip budget, on
production's shape:

- **The push hooks** come in for a push of a few reviews: the
  post-receive hook makes 10 in the local test (production's median was
  16), the pre-receive 4 (7). A big stack's post-receive is still over
  20 (it reached 73), at 2 a review.
- **Lands** stay over 20. Production's median was 39; the fixes take
  about a third off, and most of the rest are the repeated handle reads
  that the third fix would have taken.
- **The user page, the review queue count and search** are untouched
  here: their reads are outside units. The schema change's one read of
  every repo's records version is what brings them in; production's
  retake after its deploy says whether it did.

## The retake with app queries counted (2026-11-01)

Until 2026-11-01 the app stores (users, devices, the repo registry and
its grants, orgs, sessions, feedback) ran their queries without the
request's context, so `gs.db.count` missed them
([app tables to Postgres](2026-10-30-app-tables-to-postgres.md#code-that-assumes-queries-are-free)).
Stack 1 of that move threads the context through, and was deployed on
2026-11-01 at 17:34 UTC. From then on a request span counts every query.
When the app tables move, every SQLite query becomes a Postgres round
trip, so the number that matters per request is the total,
`gs.db.count` plus `gs.pg.count`, against the
[budget](#budgets) of 20.

This retake covers only what production ran; the local delay test was
not run for it. Routes production has not hit are listed under
[not measured](#not-measured-yet).

### Production, 2026-11-01 17:41 to 21:15 UTC

`200` and `202` responses unless noted, from the request span's `gs.*`
attributes (the query in [rerunning the baseline](#rerunning-the-baseline)
with the total columns). The sample is about 3.5 hours of traffic, so
most page rows are thin; the API reads and git rows have
hundreds of samples. Server time is today's, with SQLite answering in
microseconds; it is here to place the routes, not to compare.

| Route | n | Total p50, p95, most | Over 20 | Postgres p50, most | SQLite p50, most | Server ms p50, p95 |
|---|---|---|---|---|---|---|
| User page `GET /{ns}` | 2 | 66, 86, 88 | 2 | 17, 22 | 48, 66 | 81, 100 |
| Land a stack `POST .../reviews/land_stack` | 3 | 67, 81, 83 | 3 | 31, 43 | 36, 40 | 1865, 4239 |
| Repo home `GET /{ns}/{name}` | 9 | 57, 59, 59 | 9 | 5, 7 | 52, 52 | 258, 442 |
| Land `POST .../reviews/{review_id}/land` | 7 | 53, 65, 68 | 7 | 19, 31 | 34, 37 | 2215, 3553 |
| Review patchset page `GET .../reviews/{reviewId}/{patchset}` | 57 | 47, 54, 54 | 57 | 7, 8 | 40, 47 | 29, 188 |
| Submit feedback `POST .../reviews/{review_id}/submit` | 1 | 43 | 1 | 10 | 33 | 38 |
| Withdraw an LGTM `POST .../lgtms/withdraw` | 1 | 41 | 1 | 11 | 30 | 27 |
| Review page `GET .../reviews/{reviewId}` | 18 | 40, 54, 56 | 18 | 7, 10 | 33, 47 | 35, 176 |
| Land or land a stack, refused (`409`) | 12 | 39 to 42 | 12 | | | |
| Review queue count `GET /-/nav/queue/count` | 13 | 35, 68, 69 | 13 | 8, 42 | 25, 27 | 39, 192 |
| Read review `GET .../reviews/{review_id}` | 389 | 27, 43, 46 | 389 | 6, 10 | 21, 39 | 15, 37 |
| The same, unchanged (`304`) | 436 | 22, 27, 43 | 423 | 5, 9 | 17, 36 | 13, 23 |
| Stacks list `GET /{ns}/{name}/stacks` | 5 | 21, 34, 37 | 3 | 6, 7 | 17, 30 | 170, 187 |
| Branch manifest `GET .../branches/{branch}/manifest` | 245 | 18, 37, 89 | 35 | 4, 84 | 14, 54 | 12, 28 |
| The same, unchanged (`304`) | 291 | 19, 27, 27 | 17 | 4, 6 | 15, 21 | 12, 20 |
| List reviews `GET .../reviews` | 88 | 13, 34, 698 | 12 | 2, 4 | 11, 696 | 7, 21 |
| The same, unchanged (`304`) | 146 | 11, 17, 21 | 6 | 2, 4 | 9, 17 | 4, 14 |
| Tree page `GET .../tree/{rev}/*` | 2 | 19, 25, 26 | 1 | 0, 1 | 18, 25 | 18, 28 |
| Blob page `GET .../blob/{rev}/*` | 10 | 12, 20, 26 | 1 | 0, 1 | 12, 25 | 8, 134 |
| Split a review | 1 | 20 | 0 | 9 | 11 | 19 |
| Create review `POST .../reviews` | 27 | 16, 17, 17 | 0 | 7, 7 | 9, 10 | 19, 28 |
| Review commits `GET .../reviews/{review_id}/commits` | 23 | 14, 14, 14 | 0 | 1, 1 | 13, 13 | 8, 14 |
| Push `POST .git/git-receive-pack` | 53 | 6, 6, 39 | 2 | 0, 0 | 6, 39 | 227, 1369 |
| Ref advertisement `GET .git/info/refs` | 233 | 5, 6, 34 | 2 | 0, 1 | 5, 33 | 2, 121 |
| Clone and fetch `POST .git/git-upload-pack` | 171 | 5, 5, 5 | 0 | 0, 0 | 5, 5 | 3, 11 |
| `GET /api/v1/me` | 39 | 4, 5, 10 | 0 | 0, 0 | 4, 10 | 1, 2 |

A push's hooks, from their own spans (each hook's work is counted on its
span, not on the push request):

| Span | n | Total p50, most | Postgres p50, most | SQLite p50, most |
|---|---|---|---|---|
| `hook.pre_receive` | 53 | 10, 31 | 3, 17 | 7, 28 |
| `hook.post_receive` | 53 | 20, 41 | 11, 30 | 11, 13 |

What it says:

1. **Most of the app's queries are the same few lookups, repeated.** On
   the review page, the review read, the land and the feedback writes,
   half to two thirds of the SQLite queries are the repo (with its grants), the
   signed-in user and their org memberships, read again by each layer
   that needs them: 3 to 7 times for the repo, 3 to 5 for the
   memberships, 4 to 6 for the user.
2. **Lands, the review page and the review read double their count.** A
   land made 19 Postgres round trips at p50 and 34 SQLite queries on
   top. The read review, the busiest route, goes from 6 round trips to
   27, and every one of its 389 requests passes 20; so do 423 of its 436
   `304`s, which do all of the work before the ETag says nothing
   changed.
3. **The loops show at the most.** A `gs review list --all` on the
   gitstack repo made 696 SQLite queries (one user read per author,
   reviewer and patchset pusher of every review), a manifest read of an
   80-row stack 84 Postgres round trips (one record read per row), and a
   review queue count after a restart 42 (two reads per repo).
4. **Admin pages pay for the admin dashboard.** For a site admin, every
   page reloads the admin health snapshot when it is over 30 seconds
   old: about 15 queries, inside the request, holding a lock other admin
   pages wait on. It was in half the review page loads.
5. **Git traffic is fine.** Clone, fetch and the ref advertisement make
   5 queries (the device, the user, the memberships, the repo and its
   grants), and the push request 6. The hooks are where a push's queries
   are.

The query and span names behind these, for reading the traces: a review
record read shows as `pg.select review_patchsets`, since the tracer
names a statement after its first `FROM` and the record select's
patchset subquery comes first (`pgtrace.queryName`,
`reviewdb/records.go:24`). `pg.select reviews` is
`ReviewVersions` or `LaneRepos`.

### Where the queries come from

Traced through the code at `ab6776be`, against each route's queries by
name over the same window.

**Shared by every signed-in request.** The auth middleware reads the
device (bearer and git requests), the user and the memberships
(`httpapi/auth_middleware.go:62,67,81`; sessions are in memory). The
repo routes' `repoCtx` reads the repo, which is always two queries,
`GetRepo` then `ListRepoGrants` (`registry/sqlitestore.go:56`). The stores
keep nothing between calls, and none of the code below reads the user
or repo the middleware already has. The UI pages also reload the user
and memberships in `currentUser` (`ui/server/handlers_login.go:24`),
which runs in the page wrapper and again in the handler's read gate.

| Route | Repeated lookups, per request | Where |
|---|---|---|
| Read review (27) | Repo 3 to 5 times (6 to 10 queries), memberships 3 to 4, user 2 plus 2 per org member, record twice, org members twice, two checks reads | `aggregate/get.go:53` and `aggregate_response.go:130` reread the repo; `get.go:403` and `live_view.go:40` reread the memberships; `check_capabilities.go:85` reloads the record the snapshot just read for its tip; `reviewpolicy.OrgApprovers` (`policy.go:94`) reads the org's members and then each member's user, and runs at `get.go:81` and again at `live_view.go:120`. On a miss in the process cache (about a quarter) every comment author, LGTM, reviewer and patchset pusher is one user read, and the repo is read twice more (`capabilities.go:211`, `get.go:213`) |
| Review page (40 to 47) | The read review's, plus repo 5 times, memberships 5, user 5 | The page wrapper and the read gate (`ui/server/analytics.go:26`, `gate.go:29`), `review_handler.go:234` for the repo id; the admin snapshot (`analytics.go:57`, `adminhealth/cache.go:42`) |
| Land (53) | Repo 7 times (14 queries), user 4 plus org members, memberships 3, open reviews on the branch listed 3 times, each landing review's record read 3 times | `land_gate.go:40` at each approval stage, `gitcallbacks` (`gitcallbacks.go:295,472`, `mirror.go:29`, `land.go:49`), which take a repo id and look the repo up again; `local/land.go:142,148` and `landing/landing.go:76` list the same open stack; `landing.go:153,180` load a record only for its version (the list had it, `store.ListReviews` drops it), `landing.go:643` and `store/canonical.go:39` load each again |
| Land a stack (67) | The land's, with 3 record reads per review | As above; `ListReviewIssueLinks` once per review (`reviews_land.go:256`) |
| Feedback and LGTM writes (41 to 43) | Repo 5 times, memberships 4, user 6 | The write, then the read review's work to answer with the new state (`writeAggregateResponse`) |
| Repo home (57) | Billing state 3 times, the admin snapshot, user and memberships 3 times | `billingBanners` (`billing_banner.go:86`) resolves the namespace's plan for the read-only check and again through the settings page's whole `BillingState` (`billing_portal.go:47`), which the banner reads two fields of; the nav's plan badge; `NamespaceStorageBytes` reads every repo in the namespace with its grants, one grants read per repo, to use the names (`account/storage/reported.go:53`) |
| Review queue count (35, most 69) | User 11, org members 4 plus each member's user, two record reads per repo whose facts changed, one summary read and one checks read per repo | The 30 second per-viewer cache misses, then `computeFacts` (`gitserver/local/facts.go:193,229`) per repo; `reviewLGTMs` (`dashboard_queue.go:714`); `dashboard_queue.go:696`; `dashboardHandleOf` (`dashboard_queue.go:726`), a new resolver per repo with no memo. The facts cache recomputed nearly every repo in 4 of 15 counts (after deploys and pushes) |
| User page (66, most 88) | User 16, the owner resolved 3 times, facts loaded twice | The queue count's work; `namespace.Resolve` at `handlers_repos.go:62`, `og_cards.go:91` and `nav.go:69`; `dashboard_repos.go:208` and `dashboard_queue.go:661` |
| Branch manifest (18, most 89) | One record read per manifest row, user 1 + R + P per row, one checks read per row | `store/canonical.go:39`; `toAPIReview` (`review_api.go:109`) resolves lander, author, each reviewer and each patchset's pusher; `branches_manifest_get.go:103` |
| List reviews (13, most 698) | User 1 + R + P per review | `toAPIReview` per row (`reviews_list.go:164`). The gs client never pages: `gs review list` sends no limit, and `--all` lists every review the repo has had |
| `hook.pre_receive` (10, most 31) | Repo 3 times, user twice, every repo of the namespace with its grants | `gitcallbacks/lanes.go:58,62`, `gitcallbacks.go:172,263`; the storage read-only check (`gitcallbacks.go:187`) |
| `hook.post_receive` (20, most 41) | Repo 4 times, then the push's usage and activity rows | `baseBranch`, `MirrorFailures`, `kickCommitIndex` and `branchesMoved` each look it up (`gitcallbacks.go:321,416,472`); `AddSyncUsage`, `AddUserActivity` before the hook answers |

Sorted by kind:

- **The same lookup, repeated in one request:** the repo with its grants,
  the user, the memberships, the namespace's plan, the org's members, the
  record a handler already read. This is most of every route above.
- **Loops:** users per review row and per patchset (manifest, list,
  review read on a miss), records per manifest row and per landing
  review, facts, summaries and checks per repo (queue count, user page),
  grants per repo of a namespace (repo home, pre-receive, land gate),
  each org member's user (`OrgApprovers`).
- **Could be one query:** a repo and its grants; the hidden comments and
  the block list (`moderation.go:122,126`); the two checks reads of the
  review read; the open-issue count and the open issues on the repo home
  (`repo_handler.go:115,119`); the recorded branch read twice in a
  land's catch-up (`hooks/socket/catchup.go:252`,
  `local/catchupfirst.go:159`); the plan resolution's five reads
  (`billing/resolver.go:84`).
- **Could move out of the request:** the admin snapshot; after a land,
  the activity row, the repo size and the issue links
  (`reviews_land.go:237,256`, `local/sizes.go:201`); after a push, the
  usage and activity rows; the pending land journal check on every
  review read (`reviews_get.go:30`), which the catch-up job already
  finishes.

### The fixes

Sizes are counted from the code at `ab6776be`. Expected totals are p50,
and the most where it moves, computed from each route's queries by name;
they are estimates until production reads them back.

1. **A per-request memo for the app lookups.** Before the switch.
   - What: the request's context carries a small memo. Decorators around
     the stores serve repeated reads from it: `users.Store` `ByULID` and
     `ByHandle` (seeded with the user auth resolved), `registry.Store`
     `Get` and `ByGitHubRepoID`, the org member store's `MembershipsFor`
     and `ListByOrg`, and the billing resolver's `Effective`. A write
     through any decorated store clears the whole memo; reads hand out
     copies, since callers change the user they get
     (`auth_middleware.go:24`). Nothing is kept between requests, so
     none of the invalidation that the plan caches needed (#231, #235)
     comes back.
   - Size: 1 new package and its test; 4 decorators over interfaces that
     exist (users 2 of 13 methods memoized, registry 2 of 16, org
     members 2 of 13, the resolver 1), the rest passing through; wired at
     6 production sites (`nodes/httpapi/httpserver.go:105,123,236`,
     `nodes/registrystore/registrystore.go:29`,
     `nodes/hooksocket/hooksocket.go:102,103`) and installed at 3 entry
     points (`httpapi/telemetry_mw.go:36` next to the totals, and the two
     hook handlers, `hooks/socket/hooksocket.go:499,578`). No call site
     changes.
   - Risk: a read after a write that bypasses the decorators (a `db.Tx`
     closure writing org members or grants directly) sees the value from
     before the write, within that one request. The 16 `db.Tx` closures
     audited in step 1.6 are where to look; the race tests from that
     step cover the writes. Long-lived requests (the events stream) skip
     the memo.
   - Helps every signed-in route: read review 27 to about 17, the review
     pages 47 to about 31, land 53 to about 36 (most 68 to 51), land a
     stack 67 to about 50, feedback writes 43 to about 28, queue count 35
     to about 26, user page 66 to about 50, list reviews' most 698 to
     about 12 (one read per distinct user), manifest 18 to about 14,
     pre-receive 10 to about 6, post-receive 20 to about 14.
2. **The admin snapshot out of the request.** Before the switch.
   - What: `adminhealth.Cache.Get` returns the last snapshot and never
     loads inline; a job refreshes it every 30 seconds (the 60 second
     `collectHealth` job in `httpapi/health_emit.go:33` is the pattern;
     ui/server has no job runner, so a ticker beside the cache at
     `ui/server/server.go:590`). `ServerStatus` counts with `COUNT`
     instead of reading the users, repos and sessions tables
     (`adminstate/adminstate.go:404`), and the billing facts read plans
     with the existing `ListAccountPlans` instead of one per
     subscription (`admin_billing_stats.go:41`).
   - Size: 4 files (`adminhealth/cache.go`, `ui/server/server.go`,
     `adminstate/adminstate.go`, `admin_billing_stats.go`), 3 count
     queries.
   - Risk: low; admin-only display, at most one interval stale, as now.
   - Helps every page an admin loads: about 15 fewer on half of them.
     The review pages go to about 24, the repo home to about 34.
3. **Read records in batches.** Can follow the switch.
   - What: `Filter.ReviewIDs` (`num = ANY`, as `ReviewVersions` does) in
     `ListReviewRecords` (`reviewdb/records.go:363`); `CanonicalManifest`
     loads its rows with it (`store/canonical.go:39`); a land's plan
     takes each record's version from its list instead of reloading
     (`landing.go:153,180`, with `store.ListReviews` keeping the version,
     `reviewstore.go:427`), `applyJournal` loads its records in one read
     (`landing.go:643`), and the three identical open-stack lists before
     the plan become one passed down (`local/land.go:142,148`,
     `landing.go:76`); the CI sweep loads its requests' records in one
     read (`local/ci.go:166`); `decorateCheckCapability` takes the tip
     from the aggregate it has (`check_capabilities.go:85`). Each read
     stays where it is, outside the units, so the rule that skipped
     [the third round trip fix](#the-round-trip-fixes-as-built) holds:
     nothing read before the lock is reused after it.
   - Size: 1 filter field and 1 predicate; 8 call sites in 6 files.
   - Risk: low.
   - Helps: manifest most 89 to about 10; land about 5 fewer (36 to
     about 31), land a stack about 13 fewer (50 to about 37) and no
     longer 3 reads a review; read review and review pages 1 fewer.
4. **Batch the dashboard's per-repo and per-org reads.** Can follow.
   - What: `computeFacts` reads the open records and branch descriptions
     of every changed repo in one read each, as `RecordsVersions`
     already does for versions (`gitserver/local/facts.go:193,229`); the
     queue reads summaries for all its repos at once
     (`dashboard_queue.go:714`, a multi-repo `Signals`); checks for all
     its repos in one query (`dashboard_queue.go:696`,
     `repo_handler.go:184`); `OrgApprovers` becomes one query joining
     `org_members` to active users (`policy.go:94`, 9 callers
     unchanged); the user page loads facts once
     (`dashboard_repos.go:208`, `dashboard_queue.go:661`) and resolves
     its owner once.
   - Size: 3 new review store reads, 2 new SQLite queries, 5 call sites
     in 4 files.
   - Risk: low; the facts cache keys stay as they are.
   - Helps: queue count about 15 at p50 and about 20 at most (69
     today), user page about 20.
5. **Resolve a namespace's plan once.** Can follow.
   - What: `billingBanners` resolves the plan once and passes it to both
     checks, dropping its call to the settings page's `BillingState`
     (`billing_banner.go:86-117`); `NamespaceStorageBytes` reads the
     namespace's repo names without their grants (a names-only list
     beside `ListByNamespace`, `account/storage/reported.go:53`); the
     resolver's five reads become one query (`billing/resolver.go:84`).
   - Size: 3 functions in 3 files, 2 new queries.
   - Risk: low; the read-only gate keeps its answer, from fewer reads.
   - Helps: repo home and dashboard for a viewer who can act on
     billing, about 10 fewer (repo home about 24); pre-receive's most 31
     to about 10; a land's plan check 5 reads to 1 (land about 27).
6. **Bookkeeping after the response.** Can follow.
   - What: after a land answers, record the activity, the repo size and
     the issue links, the links in one read by ids
     (`reviews_land.go:237,256`, `local/sizes.go:201`; the issue
     auto-close already runs after); after a push, the usage and
     activity rows; the review read checks for pending land journals
     only when this server knows one is pending (`reviews_get.go:30`).
   - Size: 4 call sites in 3 files, 1 new query.
   - Risk: low to medium; a crash between the answer and the write loses
     an activity day or a size reading. Both are counters that the next
     push or land, or the size job, fix.
   - Helps: land about 3 fewer, land a stack about 6, post-receive 2,
     read review 1.
7. **Small merges.** Can follow, each on its own.
   - A repo and its grants in one query (`registry/sqlitestore.go:56`):
     1 fewer per lookup left after fix 1.
   - Hidden comments and blocks in one query (`moderation.go:118`).
   - The open-issue count from the open issues (`repo_handler.go:115`).
   - The recorded branch read once in a land's catch-up.
   - `EmailHeldByOthers` for all of a user's emails in one query
     (`review_commits.go:171`): review commits 14 to about 8.
   - Name a traced statement after its outer `FROM`, so a record read
     shows as `pg.select reviews` (`pgtrace.go:108`).
   - Size: 6 queries or functions, 1 each.

Expected totals with every fix in, against today:

| Route | Today, p50 and most | After fixes 1 and 2 | After all |
|---|---|---|---|
| Read review | 27, 46 | about 17, 30 | about 13 |
| The same, `304` | 22, 43 | about 12 | about 10 |
| Review pages | 40 to 47, 56 | about 24 | about 20 |
| Feedback and LGTM writes | 41 to 43 | about 28 | about 22 |
| Land | 53, 68 | about 36, 51 | about 22 |
| Land a stack | 67, 83 | about 50, 66 | about 25, and 1 more a review |
| Repo home | 57, 59 | about 34 | about 22 |
| Review queue count | 35, 69 | about 26, 60 | about 15, 20 |
| User page | 66, 88 | about 50 | about 20 |
| Branch manifest | 18, 89 | about 14, 85 | about 12, 15 |
| List reviews | 13, 698 | about 10, 12 | about 10, 12 |
| `hook.pre_receive` | 10, 31 | about 6, 27 | about 6, 10 |
| `hook.post_receive` | 20, 41 | about 14, 35 | about 12, and 2 more a review |

What stays over 20 after all of them: a land's own writes (its units'
batches and commit, the journal and CI reads, the policy checks) leave
it near 20, and a stack's land and a big push still grow by a round trip
or two a review. Those are the units the
[round trip fixes](#the-round-trip-fixes-as-built) already shortened;
going further means reusing reads across units, which was set aside
there. The repo home's remaining reads are single reads of different
things (issues, sizes, mirror state, the nav's plan badge and client
version).

**What must land before the switch.** At about 1 ms a query in
production (0.6 ms a round trip, [the baseline](#baseline-2026-10-30)),
two budgets would break on today's counts:

- **List reviews**, p95 budget 39 ms: today's p95 is 21 ms with 34
  queries at p95, so about 50 ms after the switch, and the
  `gs review list --all` above would take about 700 ms more.
- **Read review**, p95 budget 72 ms: 37 ms today plus about 37 queries
  at p95 is at the budget, on the busiest route.

Fix 1 brings both inside, and fixes most of every other row, so it
lands first. Fix 2 is small and takes 15 queries out of every other admin
page, where the reload also holds a lock other admin pages wait on, so it
goes with it. Fixes 3 to 7 can follow the switch; fix 3 is the next
most useful (big manifests and lands of stacks).

The gate stands as [the plan](#the-plan) has it: before the switch,
`mage sandbox perf --delay 300us` on the rehearsal build (step 4.2 of the
move), and production checked against the budgets a week after.

### Fixes 1 and 2, as built

Built 2026-11-01 from main `cb6fb50e`, with the repeated-query
detector and the query budgets of
[keeping query counts down](#keeping-query-counts-down-2026-11-01) on
top:

| Review | What |
|---|---|
| R2514 | The memo (`internal/server/reqmemo`) and the decorators over the users, repo and org member stores and the plan resolver |
| R2520 | The memo started per request and per hook; the stores wrapped where the serve and hook nodes build them |
| R2515 | The app database's driver clears the memo on every write and commit |
| R2516 | The admin snapshot refreshed by a job; counts instead of listings |
| R2517 | The repeated-query detector (`gs.db.repeats`, `gs.pg.repeats`) |
| R2518 | Query budgets for the core flows |
| R2519 | This section |

**Fix 1, the memo.** A request's context carries a memo from the
telemetry middleware on, telemetry or not; an event stream (a request
that asks for `text/event-stream`) gets none. Each of the two hook
handlers starts its own. Four decorators read through it:

- `users.Memoized`: `ByULID` and `ByHandle`. A user read by one is kept
  under the other too, and a miss is kept like a hit.
- `registry.Memoized`: `Get` and `ByGitHubRepoID` (the repo with its
  grants); a repo found by its GitHub id is kept for `Get`.
- `registry.MemoizedOrgMembers`: `MembershipsFor` and `ListByOrg`.
- `billing.Resolver.Memoized`: `Effective`, keyed by the resolver too, so
  the serve node's resolver (with grace) and the hook node's (without)
  never share an answer.

Every other method passes through: the decorators embed the store, so a
method added to the interface forwards with no change here. A test lists
each interface's methods as memoized, write or read, so a new one fails
until it is sorted. Every write through a decorator clears the whole
memo. A caller gets a deep copy (a user's installations and
memberships, a repo's grant lists), and a test fails when `User` or
`Repo` gains a field the copy would share. A load that a clear overtook
answers its caller and is not kept, nor is a lookup that failed (a plan
the resolver could not read). Concurrent misses on one key load once:
the first caller loads and the others wait, then take a copy, or load
again when it kept nothing. The review queue's per-repo reads, which ask
for the same org's members in parallel, are where that shows.

They are wired at 7 sites: the repo store where its node builds it
(`nodes/registrystore`), the serve node's users store, org member store
and resolver, and the hook node's three. Call sites are unchanged.

**Writes that go round the decorators.** The memo would see a write
only through the decorators, so the SQLite driver clears it as well
(`internal/server/db/memoclear.go`): after every statement that writes,
on any pool, and again when a transaction that wrote commits, since a
read on another connection before the commit sees the rows as they
were. Writes to the five tables no memoized read reads (`devices`,
`sessions`, `user_activity_days`, `sync_usage`, `repo_sizes`) leave it,
so touching the device after reading its user keeps the user. A
statement it cannot read (a schema change, a `WITH` that writes) clears.

The audit, against that rule:

- **The 24 `db.Tx` closures** (the 16 of step 1.6 and the 8 it added)
  all run on the caller's context, so their statements and commits
  clear the memo of the request they run in. None writes through a
  context of its own.
- **Writes outside the decorators**: org namespaces (org create, delete,
  the profile fill), the plan store (admin plan changes, the Stripe
  applier), the billing store (subscriptions, grace, checkout sessions),
  invites (create, claim at signup), the `handles` table, pins, import
  batches, feedback and activity. All are SQLite statements on the
  request's context, so the driver clears on each. A request-level test
  changes a plan through the plan store and reads the new tier.
- **Writes on another context.** Every `context.Background()` in app
  code that writes runs on a worker or a job, never inside a request:
  the mirror push outcome, the webhook worker's sync meter, the invite
  email's delivery result, the autorevert watcher, the CI settle
  goroutines, the branch protection refresh and the CLI handshake's
  expiry cleanup. They carry no memo, and the next request reads
  fresh. The one synchronous case, a repo delete's git side call, writes
  no memoized table; the registry delete after it runs on the request's
  context.
- **Postgres writes** are review data, which nothing memoizes.

So a read in a request never sees a value from before a write made in
that request. What does change: a request no longer sees another
request's write made while it runs, for the lookups it already made. A
grant removed during a land is seen by the next request.

At the switch (step 3.1 of the move), the clear moves to the app pool's
Postgres tracer, and never onto the review data pool, whose writes would
empty the memo on every land. `TestDriverClearsTheMemoOnWrites` moves
with it.

**Fix 2, the admin snapshot.** `adminhealth.Cache.Get` returns the last
snapshot without a lock and never loads; before the first load it is the
roll-up of no facts (the Server check alone). A per-server job refreshes
it every 30 seconds, started through a new `ui/server` option,
`StartJob`, which the serve node points at its job runner; with none
(tests) the pass runs once when the routes are registered. The
overview's Refresh control still loads for its own request, and two
loads at once keep the later one. `ServerStatus` reads the four counts
in one query (`ServerCounts`), and the billing facts read every plan at
once (`plans.Store.All`, over `ListAccountPlans`). Since the snapshot now
loads in a job rather than in a request, the job runner recovers a pass
that panics: it logs the panic at error level with the job's name and
stack, and the job keeps its schedule, so a panic in the snapshot's
providers no longer takes the process down.

2026-11-23: the job is gone, and `StartJob` with it. It loaded the
snapshot every 30 seconds on every server whether or not an admin was
looking, about 2,900 loads a day for a page opened a few times. Now the
server loads the first snapshot as it registers the routes
(`Cache.Prime`, bounded at 10 seconds), and a read that finds the
snapshot 30 seconds old or older starts one refresh in the background,
detached from the request, and renders the last one. A page still never
loads. While an admin browses, the dot stays about half a minute behind;
while none does, nothing loads. The background refresh recovers and logs
a panic itself.

**Where it differs from the proposal.**

- The driver clears the memo on writes, on top of the decorators. The
  proposal relied on the decorators and the audit; with the clear in the
  driver a write the audit missed clears too.
- The resolver is a concrete type that 6 packages hold, so its memo is in
  `Effective` itself, switched on by `Memoized()`, rather than a
  decorator around it. The hook node's resolver is memoized too, so 7
  wiring sites, not 6.
- `ServerStatus` makes one counting query, not three.
- Fix 2 touched 5 files with its test changes, not 4: the plan store
  gained `All`.

**Measured locally.** `TestQueryBudgets` (`httpapi`) and
`TestQueryBudgetsPush` (`hooks/socket`) run the same requests with the
stores memoized and plain. The fixture is an org repo with 3 members
and one review with one LGTM, and a site admin who is no member; the
push carries a stack of two reviews, wired with the org member store as
the hook node is. Totals, SQLite plus Postgres:

| Request | Before | After | SQLite before, after | Postgres | Expected after fixes 1 and 2 |
|---|---|---|---|---|---|
| Review read, first (review caches cold) | 39 | 18 | 32, 11 | 7 | most about 30 |
| Review read | 26 | 14 | 22, 10 | 4 | about 17 |
| Review page | 37 | 17 | 33, 13 | 4 | about 24 |
| Review page, site admin | 49 | 21 | 43, 15 | 6 | about 24 |
| Repo home | 23 | 18 | 17, 12 | 6 | about 34 |
| Land | 41 | 27 | 24, 10 | 17 | about 36 |
| `hook.pre_receive` | 13 | 10 | 7, 4 | 6 | about 6 |
| `hook.post_receive` | 16 | 16 | 3, 3 | 13 | about 14 |

The admin's page carries the admin health snapshot, wired with its
providers as the serve node wires them; it loads outside the request, so
the page pays nothing for it. Both columns run the new snapshot, so its
saving (about 15 queries on an admin page, from the retake) is not in
the before column. The fixture is smaller than production: one review,
and a land with no GitHub link, mirror or issue links, which production
lands carry (the land's activity row, repo size and issue links of
fix 6). So the after column is a floor for production's p50, not a
forecast, and the repo home's, the land's and the hooks' rows have less
of what production repeats. A land fixture with a mirror and issue
links is the gap to close next. The SQLite queries
left are each lookup once (the device, the user, the memberships, the
repo and its grants, the org's members and their users), the moderation
reads and the bookkeeping writes. What is left over 20 is the land's
Postgres round trips, as the proposal expected.

### Fixes 3 to 7, as built

Built 2026-11-01 as one stack, R2521 to R2534, with a test for each
that counts a flow's queries with few rows and with many and wants the
fixed cost to stay put. Counts below are from those tests: Postgres
round trips (`reviewdbtest.CountQueries`) for the git side's tests, and
SQLite queries plus Postgres round trips (`tally`) for the request
tests. Before is the same test on main at `cb6fb50e`.

**Fix 3, records in batches (R2521 to R2523).** `Filter.ReviewIDs`
(`num = ANY`) reads named records in one query. `CanonicalManifest`
reads its rows with it, a land's `applyJournal` reads the journal's
records with it inside its unit, and the CI sweep reads its requests'
records with it (falling back to one read each when a record fails its
checks, so one bad record costs only itself). A land's plan takes each
record's version from the open stack's own read
(`store.OpenStackRecords`, `landing.BuildPlanFrom`) instead of loading
each record again, and the land reads the open stack once for the
branch heal and the first plan. The rule from the round trip fixes
holds: the shared read is a handle read outside every unit, the
journal's read stays inside its unit, and the plan's versions are the
ones the commit compares, so a record that changed in between refuses
the commit as before. Taking content and version from one read also
closes a gap: the version used to come from a second read, which could
be newer than the content the plan was built from. A retry after
GitHub moved plans from a fresh read. `decorateCheckCapability` takes
the tip from the aggregate.

| Flow (git side, Postgres round trips) | Before | After |
|---|---|---|
| Land a 2-review stack, whole | 21 | 15 |
| Land a 6-review stack, whole | 37 | 19 |
| Land the bottom of a 2-review stack | 23 | 17 |
| Land the bottom of a 6-review stack | 39 | 21 |
| Land R1 under R2 and R3 (`TestLandRoundTrips`) | 27 | 18 |
| Manifest read, 2 rows and 6 rows | 5 and 9 | 4 and 4 |
| CI sweep, 2 requests and 6 | 3 and 7 | 2 and 2 |

A land now grows by one round trip a review, the save of its record,
from four. The after column includes the catch-up merge below (one
round trip a land).

**Users in one read (R2524).** `users.Store.ByULIDs` reads many users in
one query. `toAPIReview` resolves the lander, author, reviewers and
pushers of a whole page from one such read (`identitiesFor`): the
reviews list, the branch manifest and the recent landings. The review
read (`aggregate.GetReview`, on a miss in its process cache) reads every
user the aggregate names, the caller and the comment, LGTM and
re-review people included, in one query (`Deps.WithUsers`). The
manifest also reads the checks on all its rows' tips in one query. The
reviews list API already pages (`limit`, `cursor`, `sort`, default 50
when paged), but the gs client sends none of them and does not follow
`next_cursor`, so an unpaged list still lists every review; a default
limit there would cut `gs review list --all` short, so it is unchanged.

| Request (SQLite + Postgres) | Before | After |
|---|---|---|
| List reviews, 2 reviews and 6 (3 people each) | 15 and 31 | 8 and 8 |
| Branch manifest, 2 rows and 6 | 16 and 32 | 9 and 9 |
| The same with `signals=1` | 17 and 33 | 10 and 10 |
| Read review, 1 reviewer and 5 | 27 and 31 | 24 and 24 |

**Fix 4, the dashboard's per-repo reads (R2525 to R2527).**
`OrgApprovers` reads its members' accounts in one `ByULIDs` query (two
queries for any org, from one plus one a member; its callers are
unchanged). Three new `store.RepoAdmin` reads serve many repos at once:
`OpenRecords`, `BranchDescriptionsOf` and `ReviewSummariesOf`. `RepoFacts`
reads the open records and descriptions of every repo whose records
version moved (or that has no cached facts) in one query each before
computing them (`prefetchFacts`); a repo whose facts are recomputed
only because its git refs moved still reads its own. The git side's new
`SignalsOf` reads many repos' LGTMs in one query, and
`githubinbound.ChecksForRepoCommits` many repos' checks in one SQLite
query. Both read a repo and review (or commit) named twice once, and the
checks read cuts its reads by repo and commit pairs, at most 900 bound
variables a read, under SQLite's limit however many repos it is asked
for. `loadDashboardStates` uses them, reads an org's approvers once
for all of its repos, and resolves every author, reviewer, LGTM giver
and lane owner it shows from one `ByULIDs` read (`dashboardUsers`, which
also renders the queue's handles).

| Request (SQLite + Postgres), org of 2 with 2 repos and org of 6 with 6 | Before | After |
|---|---|---|
| Review queue count, facts cold | 27 and 91 | 14 and 14 |
| The same, warm (30 second cache) | 2 and 2 | 2 and 2 |
| Dashboard, facts warm | 32 and 88 | 21 and 21 |

**Fix 5 (R2528, R2534).** `registry.ListByNamespace` reads the
namespace's grants in one query, so `NamespaceStorageBytes`, the push
hook's namespace walk and the land gate pay two queries for a
namespace, from one plus one a repo; that took the place of the
names-only listing. The resolver reads a namespace's plan in one query
(`billing.Store.PlanState`, `Resolver.WithState`): the owner, its stored
tier, its customer and its subscriptions, in place of four reads (a user
namespace) or five (an org's). The serve node counts the grace deadline
it reads; the hook node, which never had a grace source, ignores it, so
neither changes its answer (`TestPlanStateResolvesAsTheSourcesDo`). One
failure reads differently: a failed `PlanState` read answers a tier that
could not be read (`TierUnknown`, free), where a failed grace lookup
used to keep the stored tier. `ListByNamespace` now fails closed on a
grants read error: it returns the error, where it used to log it and
return the repos without their collaborators. The
billing banner reads its two fields through `NamespaceGrace`, the
resolver alone, which the read-only check has already memoized in the
request, instead of the settings page's whole `BillingState` (the owner,
the plan info, the org and its seat count, the customer and the
subscription: about six queries for a viewer who can act on billing).

**Fix 6, bookkeeping after the response (R2529).** A land's chart counts
(`activity.Recorder.Later`), its repo size report (`settleSizeAfter`)
and its issue links (now one read for all the landed reviews,
`ListReviewLinksFor`, followed by the GitHub write-back as before) run
once the land has answered, and a push's chart count once the hook has.
Each goroutine logs a panic at Error level, as a background job does.
Losing one to a crash is what the doc accepted: the chart is a rollup
the backfill rebuilds, and the next push, land or the size job measures
again. Left in the request: the push's sync usage, a metered quota that
nothing recounts, and the review read's pending land journal check,
which only one server could skip (a journal another server left is
invisible to this one's memory) and costs one query.

**Fix 7, small merges (R2528, R2530).** A repo and its grants are one
query (`GetRepoWithGrants`, by name and by GitHub id). The hidden
comments and the block list are one query. The repo home counts the
open issues from the list it reads anyway. A land's catch-up takes the
stack's base from its own read of the recorded manifest
(`socket.CatchUp.Base`). The tracer names a statement after its own
`FROM`, outside any parentheses, so a record read shows as
`pg.select reviews` (it was `pg.select review_patchsets`). Not built:
`EmailHeldByOthers` for all of a user's emails. The account-email half
compares `lower(users.email)` with each email, and sqlc 1.30's SQLite
engine does not type a `sqlc.slice` inside `lower()`; a hand-written
query would not move with the app tables. Review commits keep one
query an email.

Not batched yet, seen while building these: the dashboard's Reviews view
reads each repo's landed stacks on its first load (`loadDashboardLanded`,
cached after), and the user page's second facts load is the warm check
(the records versions, one query).

**Budgets (R2533).** With the memo in, the review read read an org's
members' accounts twice, once for the aggregate and once for the LGTM
marks (`markLGTMs`). The aggregate now hands its org approvers to the
HTTP layer (`Aggregate.OrgApprovers`), and the users it read for the
members are kept for its read of the review's people. The query budgets
went down to the counts measured with the memo and these fixes, and the
known repeats fix 3 removed (the review read's record reload, the land
plan's record loads) were dropped:

| Flow (memoized, SQLite + Postgres) | Budget before | Budget now |
|---|---|---|
| Review read, first | 18 | 14 |
| Review read | 14 | 10 |
| Review page | 17 | 13 |
| Review page, admin | 21 | 17 |
| Repo home | 18 | 16 |
| Land | 27 | 22 |
| `hook.pre_receive` | 10 | 9 |
| `hook.post_receive` | 16 | 15 |

A land's size report now runs after the land answers. A push admitted
in that window reads the repo's report from before the land: never
lower than before the land, but without the land's own growth until the
report lands (a walk of the repo, typically well under a second).

Interface methods added: `users.Store.ByULIDs`; `store.RepoAdmin`
`OpenRecords`, `BranchDescriptionsOf`, `ReviewSummariesOf`;
`gitserver.ReviewReads.SignalsOf`; `githubinbound.Reader.ChecksForRepoCommits`;
`githubinbound.Store.ListReviewLinksFor`; `billing.StateSource`
(`PlanState`, implemented by `billing.Store`). `registry.Store` is
unchanged.

### Not measured yet

Production made no `200` request to these between 17:41 and 21:15 UTC,
so their counts with the app queries are unknown. Fix 1 applies to all
of them; the per-row loops the move's plan lists
([performance](2026-10-30-app-tables-to-postgres.md#performance)) are
the ones to check when they show.

- The signed-in dashboard (`/dashboard`) and the settings pages
  (`/settings`, billing, devices, invites, GitHub).
- Org pages: members (`/{ns}/-/members`) and settings
  (`/{ns}/-/settings`, its member changes).
- The admin console (`/admin` and its pages); only its snapshot was
  seen, through the nav.
- Comments and approvals: opening a thread, reply, resolve, and adding
  an LGTM (withdrawing one was seen, once).
- History pages, search (`/-/nav/search`), pins, repo settings, imports,
  sign-in and sign-up.
- Big stacks: a land of more than about 4 reviews, and a push of a big
  stack (post-receive grows by 2 round trips a review).

## Keeping query counts down (2026-11-01)

The retake found most of every route's queries are the same few lookups,
read again by each layer, and per-row loops. The plan agreed with Joel
to take them out and keep them out, in four parts:

1. **A per-request memo** of the app lookups (the user, the org
   memberships, the repo with its grants, the plan), cleared by any
   write. Built: [fixes 1 and 2, as built](#fixes-1-and-2-as-built).
2. **A cross-request cache** of users, org memberships, orgs, repos,
   grants and plans, so most requests make none of those reads at all.
   On Postgres it is cleared by `NOTIFY`, sent from triggers in the same
   transaction as the write, so a write from `gsadmin` or hand-run SQL
   clears it too. Every server listens, and flushes the whole cache
   whenever its listen connection drops, since it may have missed a
   notice. On SQLite, before the switch, the write paths clear it in
   process, as they clear the memo. Built in its own stack, on top of
   the memo: [the entity cache, as built](#the-entity-cache-as-built).
3. **Batch loads for lists**: users by ULIDs, records by IDs, so a list
   costs a fixed number of queries whatever its length (the loops in
   [where the queries come from](#where-the-queries-come-from); fix 3
   above is the records' part). Built in its own stack, from main.
4. **A guard against regressions.** Built with the memo:
   - Repeated queries: every traced read counts with a hash of its
     statement and its arguments (`tally.Query`), and the request span
     carries `gs.db.repeats` and `gs.pg.repeats`, the reads that ran
     again with the same arguments and no write to that store between
     (a write, `tally.Write`, forgets the reads before it, as it clears
     the memo). Nothing is logged per query, and the arguments, which can
     hold tokens and emails, are only hashed: strings, bytes, integers
     and booleans go straight into the hash with a type tag, anything
     else as `fmt` prints it. Each tracer reads only a statement's
     leading words to tell a read from a write. In a
     test, a strict count keeps a short caller stack per query, and
     `tallytest.NoRepeats` fails on a repeat, naming the query and both
     call sites. The test review database traces through `pgtrace` as
     the server's pools do, so tests count Postgres round trips the way
     production does.
   - Budgets: request-level tests in the normal suite hold the core
     flows to the counts measured with the memo in: the review read (18
     cold, 14 warm), the review page (17, and 21 for a site admin), the
     repo home (18), a land (27), and a push's pre-receive (10) and
     post-receive (16). Fixes 3 to 7 lowered them, and the entity cache
     adds a second set for production's wiring, cold and warm
     ([as built](#the-entity-cache-as-built)). They run strict. A budget
     may only go down;
     raising one needs a note here saying why.

   The repeats the budgets still accept are listed with each request,
   each with its reason, and a listed repeat that no longer happens
   fails the test, so the lists only shrink. Three are left. A review
   read and the review page reload the record their snapshot read
   (fix 3). A land's plan lists its open stack and loads its records
   again under its lock, on purpose, so fix 3 passes those reads down
   rather than reusing them across the lock. The admin's page reads the
   org namespace twice in its top bar, since that store is not memoized;
   the entity cache (part 2) takes it, so that repeat is accepted only
   with the cache off. Forgetting reads after a
   write dropped the land's healing of the branch before and after it
   lands, and the push catch-up's second read inside the unit that
   writes it: both follow a write.

### The entity cache, as built

Built 2026-11-01 from main `29bc1c83`, then synced over fixes 3 to 7
(main `4ef1c6df`), part 2 of the plan above:

| Review | What |
|---|---|
| R2535 | A version per cached table, bumped by triggers: SQLite migration 00050, and the Postgres baseline's table, trigger function and `NOTIFY` |
| R2536 | The app database's pools report each written table to watchers (`db.WatchWrites`); `reqmemo.Once` |
| R2537 | The cache (`internal/server/entitycache`) |
| R2538 | A query holding two statements clears the request memo, a bug the cache's tests found |
| R2539 | The store decorators: `users.Cached` (`ByULID`, `ByULIDs`, `ByHandle`), `registry.Cached` over `GetRepoWithGrants`, `CachedOrgMembers`, `CachedOrgNamespaces`, `Resolver.Cached` |
| R2540 | Wired in the serve and hook nodes; `GITSTACK_ENTITY_CACHE`; `server_health` counters |
| R2541 | The invalidation tests |
| R2542 | The query budgets with the cache, warm steps, and revokes over HTTP |
| R2543 | The Postgres listener, built and tested, not wired |
| R2544 | This section, the switch's step and the config docs |

**What it keeps.** One cache per process, shared by every request and
hook of it, under the request memo: a lookup is a memo hit, else a cache
hit, else a read. It keeps users by ULID and by handle (one read keeps
both, and a batch read by ULIDs keeps each user it finds and each ULID
it does not), a user's org memberships, an org's member list, an org namespace
by handle, a repo with its grants by name and by GitHub repo id, and a
namespace's plan (`Effective`, keyed by the resolver, since the serve
node's reads payment grace and the hook node's does not; both read it
in one query, `GetNamespacePlanState`, over the same five tables). The org
namespace store had no memo; the cache takes the admin page's repeat of
it.

**Invalidation is by table.** Each lookup names the tables its reads
read: a user, `users`; memberships and member lists, `org_members`; an
org, `org_namespaces`; a repo, `repos`, `repo_grants` and `users` (its
grants join users); a plan, `users`, `org_namespaces`, `account_plans`,
`billing_customers` and `billing_subscriptions`. Each table has a
generation, and a write to it bumps that generation, which drops every
value read from it at once. A repo rename or delete carries its grants
through a foreign key, which the driver does not see, so a write to
`repos` bumps `repo_grants` too; a test holds that list to the schema's
foreign keys. Clearing a whole table rather than precise keys is the
safe choice where the driver cannot tell the keys, and costs little:
these tables change rarely next to how often they are read. The most
frequent writer is a mirror push's status on `repos`, which drops the
repos after each mirrored push.

**This process's writes.** The SQLite driver reports every statement
that writes, with its table, as the statement returns, on any context,
and again for each table when its transaction commits
(`db.WatchWrites`, beside the memo's clear in `memoclear.go`). So a write
through a store, round it (a `db.Tx` closure, raw SQL), or from a job on
`context.Background()` clears the cache before it returns. A statement
whose table the driver cannot tell (a schema change, a `WITH` that
writes, more than one statement) clears everything. A load notes its
tables' generations before it reads and keeps its value only if none
moved; a kept value is served only while they have not moved since. The
second report at the commit covers a load that read the rows from
before the commit, on another connection, after the statement's report.

**Other processes' writes.** `gsadmin` writes over HTTP, through the
server, but `gitstack-server dev grant` and `dev mint-device-token`
(the sandbox seed uses both, against a running server) and a hand-run
`sqlite3` write the file from another process, which the driver cannot
see. Every insert, update and delete on a cached table bumps that
table's row in `entity_cache_versions`, from a trigger in the writer's
transaction (three row triggers a table, migration 00050), and the first
cached lookup of each request reads the versions, one query on the read
pool, and bumps the generation of each table whose version changed. A
version that went back counts as a change (the table emptied, migration
00050 run down and up, the file restored under a running server), so a
later write is not hidden until the counter passes its old value. A
request that cannot read them reads the database for everything. Only a
request reads the cache: a context with no request memo (a job, a boot
step, an event stream) reads the database every time, so a request is
the unit the version read covers.

This is chosen over `PRAGMA data_version`, which also changes when
another connection commits. That value is per connection, and only on
the write connection would it leave out this process's own commits;
reading it there would put a statement on the single write connection
in every request, behind a land's transaction. On a read connection it
also moves for this process's own writes, and it says nothing of which
table. The triggers work for any writer, cost one indexed read a
request on the read pool, name the table, and are the same mechanism as
Postgres's. What they cost: the server's own writes bump the versions
too, so the next request's read drops those tables a second time (a
lost hit, never a stale one), and the read is one query in each request
that makes a cached lookup. A request that makes none pays nothing.

**Correctness, as tested.** A request never sees a value older than a
write that finished before it started, on this server: the write
cleared the generation before it returned, or, from another process,
the request's version read sees it. A revoke holds from the next
request. `TestEveryWriteInvalidates` makes each write path's write with
the cache warm (every write method of the user, repo, org member, org
namespace, plan and billing stores, and raw statements round them, the
revokes among them: a grant removed, a membership removed, a user
disabled, a repo made private, a plan downgraded) and then reads every
cached lookup, three ways: in the next request, in the same request,
and, for the raw statements, as another process's write on a pool of
its own. `TestWriteCasesCoverEveryWrite` sorts every method of those
stores, so a new write fails until it has a case.
`TestLookupsDeclareTheTablesTheyRead` runs each lookup on a pool that
records its statements and checks that a write to each table they read
drops it, so a join added to a query fails until the lookup names its
table. `TestEntityCacheRevokes` takes an org membership and then a user
away round the stores, over HTTP, and the next read is refused. The
cache's own tests cover a load a write overtook, concurrent misses,
eviction, the TTL, a failed version read and a suspension, and run
with `-race`.

**Bounds.** At most 10,000 values, least recently used out first, and
at most 1,000 misses on a list of their own, so a client asking for
handles or repos that do not exist pushes out older misses, never a
value found. Each is kept at most 5 minutes; a plan in payment grace is kept no longer
than its grace. The TTL is a backstop, never how the cache stays
current. A value is copied in and copied out, as the memo does.

**Misses.** Over the SQLite stores, a miss and an empty list are kept:
the insert that would change them writes the same table. The stores'
plain lookups report a failed read as a miss, so the cache reads
through new lookups on the SQLite stores that tell the two apart, and
never keeps a failure: a database error cannot hide a user for 5
minutes. A plan whose tier or grace could not be read is not kept.
Over any other store only found values are kept.

**The kill switch.** `GITSTACK_ENTITY_CACHE=off` (or `false`, or `0`)
builds no cache at startup; the decorators then return the stores, and
every lookup is memoized per request only, as before. Any other value
leaves it on, so a typo never stops a server.

**Metrics.** `server_health` carries `entity_cache_hits_delta`,
`entity_cache_misses_delta`, `entity_cache_invalidations_delta`,
`entity_cache_evictions_delta` and `entity_cache_entries`. Nothing is
logged per request.

**Measured locally.** `TestQueryBudgets` and `TestQueryBudgetsPush`
run each request three ways: plain (logged only), memo only (the
budgets of fixes 1 to 7, which now hold the kill switch's path), and
memo over the cache, as production runs. The warm steps repeat a
request with every lookup it makes kept; a second push is the same
pusher's next. Totals, SQLite plus Postgres, with fixes 3 to 7 in:

| Request | Memo only | Cache, first | Cache, warm |
|---|---|---|---|
| Review read, the process's first request | 14 | 15 | |
| Review read | 10 | 6 | 6 |
| Review page | 13 | 9 | 7 |
| Review page, site admin | 17 | 11 | |
| Repo home | 16 (14 warm) | 10 | 8 |
| Land | 22 | 19 | |
| `hook.pre_receive` | 9 | 10 | 7 |
| `hook.post_receive` | 15 | 15 | 15 |

A request on a cold cache costs the memo's count and the version read,
one more than the memo alone: the process's first review read and first
push. Those budgets (15 and 10) are a cold cache's, kept apart from the
warm ones, not raised ones; the memo-only budgets stay as they were. A
batch read of users (`ByULIDs`, from fixes 3 to 7) is served from the
cache for the users it keeps and reads the rest in one query. What a
warm request still makes on SQLite is the version read and what the
cache does not cover: the device on a token request, the moderation
reads, the bookkeeping writes.

**On Postgres, after the switch.** The baseline has the same
`entity_cache_versions` table, and one statement trigger a cached table
(`<table>_cache`, running `entity_cache_bump()`) that sends
`pg_notify('entity_cache', <table>)` in the writer's transaction, so the
notice goes out when the write commits and never for a rollback. Since
the port's review it bumps no version: a shared row per table made two
serializable transactions writing one table conflict, and nothing on
Postgres read it; the table stays empty, for the schema's parity with
SQLite. `appdb.ListenEntityCache` holds a connection of its own
listening on that channel and drops each notified table. The cache is
built suspended (emptied, and every lookup reads the database), is
suspended again whenever that connection drops, and is resumed, emptied
again, once a new connection listens: a notice missed while nobody
listened would be a value kept stale. While it waits for a notice the
listener pings its connection every 30 seconds, and a ping that fails
within 10 counts as a drop, so a connection that stops answering
without an error (a half-open TCP connection) is noticed. With several
servers the rule holds per server: a request sees every write its own
server finished before it started, and another server's write once that
write's notice arrives, just after it commits. Requests then make no version read; the versions stay
for a fallback (a pooler that cannot hold `LISTEN`) and for reading by
hand. The listener is tested against the local Postgres (notices per
statement and per transaction, none for a rollback or an uncached
table, a cut connection, a connection that stops answering behind a
proxy, an unreachable server, a real cache built suspended and resumed). The port wires it (R2562,
[app tables to Postgres, stack 3 as
built](2026-10-30-app-tables-to-postgres.md#stack-3-as-built)): the db node
builds the cache suspended and runs the listener for the process's life,
requests make no version read, and each budget with the cache is one
lower. The parity
test maps SQLite's three row triggers a table to Postgres's one, and the
import leaves the versions table empty (`appdb.NotCopied`): its rows
mean nothing to another database, and the baseline's triggers write it
while the import copies the tables they watch.

What the Postgres side costs: a notice a cached table written, sent at
the commit. It updates no row (it did until the port's review), so two
transactions writing the same table neither wait on each other nor
conflict.

**Where it differs from the plan.**

- Invalidation is by table, not by key, for the store writes too: the
  driver reports every write, so the decorators carry no write code.
- Other processes are heard through the versions on SQLite too, not
  only on Postgres: the plan had the write paths clear in process,
  which misses `dev grant` and `sqlite3`.
- The versions are per table rather than per kind: the tables are what
  a trigger knows, and a lookup names the tables it reads.
- The org namespace lookup is cached but not memoized; the cache serves
  its repeats within a request too.

## The core against the budgets (2026-11-09)

Measured 2026-11-09 with `mage sandbox perf` on one sandbox, under the
storage core (`mage sandbox up --core`) and, for comparison, with the
storage off (`--no-storage` after `--storage` rebuilt the volume), with
the fixes below in (R2687 to R2694). Medians of 5 runs a pass, and of 3
cold-cache runs. The machine was shared with other agents' builds and
tests (a load average of about 9 through the runs, 48 at one point), so
the times are noisy and a page can come out faster under the core than
off; the round trip and bucket call counts are exact, and they are the
reliable measure.

The delays are the test's: 1 ms each way on every Postgres round trip
(about 2.5 ms a round trip through the proxy, four times production's
0.64 ms), and 10 ms each way on every bucket call. The bucket's latency
from Railway has not been measured (the provider research lists it as
open), so 10 ms each way, about 20 ms a call before its first byte, is
an assumption to check against production before the flip.

### What the test measures now

Built in R2687 to R2689:

- The ref tables' pool is traced like the review data's and the app
  tables' (pool `refs`), so the core's round trips count in
  `gs.pg.count` and have `pg.*` spans. The core's bucket counts each
  call on the request span (`gs.bucket.count`, `gs.bucket.ms`) with a
  `bucket.<op>` span. With the core off nothing changes in production
  but one thing: the ref tables are then read by the shadow's jobs,
  which have no request span, and by the admin storage pages, whose
  `gs.pg.*` counts now include those reads. A per-route rise on
  `/admin/storage` and `/admin/storage/{ns}/{name}` from that deploy is
  the counting, not a regression.
- Spans for the core's steps: `storage.write`, from a write's wait for
  the lease to its release, with `storage.lease`, `storage.sync`
  (`current`, or a fill), `storage.commit_step`, `storage.replay` and
  `storage.release` inside. The commit step, which git's hook asks for
  on a connection of its own, counts and traces in the push or land that
  holds the write (`tracing.Origin`).
- With the storage on, the delayed pass also delays every bucket call,
  through a second proxy in front of MinIO (`--bucket-delay`). Under the
  core each pass ends with cold-cache runs (`--cold-runs`): a clone, a
  fetch, the repo home, the review page and a push, each the first
  request for the repo after a restart with the caches wiped, as on a
  deploy. The restarted server is warmed first with `gs whoami`, which
  reads no repo, so the action pays for the empty cache and not for a
  fresh process. (A repo page will not do for the warm-up: it starts work
  for the signed-in user's other repos, which filled the cache before
  the action.)
- The script also clones and fetches after each land, the report gives a
  push's hooks rows of their own, a second table lists the core's steps,
  and `--spans <file>` keeps the spans. Off and shadow runs work as
  before; in shadow mode the bucket is delayed, but no request waits on
  it.

### Against the budgets

The delayed pass, off then core. Server ms is the requests' own time,
client ms what gs or the HTTP client waited.

| Flow | Budget | Postgres round trips | Bucket calls | Server ms | Client ms | Met |
|---|---|---|---|---|---|---|
| Push a review (`gs commit --review`, 8 requests) | At most 100 ms slower | 38 → 97 | 0 → 4 | 1273 → 2024 (+751) | 3289 → 3895 (+606) | No |
| Its pre-receive hook | Inside the push's | 5 → 7 | 0 | 152 → 133 | | Yes |
| Its post-receive hook | Inside the push's | 15 → 18 | 0 | 263 → 429 | | |
| Land (6 requests, no GitHub) | At most 20% slower | 21 → 41 | 0 → 2 | 566 → 923 (+63%) | 1272 → 1634 (+28%) | No |
| Review page | 20% or 25 ms | 12 → 13 | 0 | 238 → 214 | | Yes |
| Repo home | 20% or 25 ms | 7 → 8 | 0 | 163 → 117 | | Yes |
| User page | 20% or 25 ms | 13 → 14 | 0 | 285 → 234 | | Yes |
| History page | 20% or 25 ms | 4 → 5 | 0 | 87.5 → 71.6 | | Yes |
| Branch manifest API | 20% or 25 ms | 6 → 7 | 0 | 122 → 108 | | Yes |
| Comment | As reads | 14 → 15 | 0 | 271 → 241 | | Yes |
| Approve | As reads | 15 → 16 | 0 | 256 → 222 | | Yes |
| Clone, warm cache | 20% or 25 ms | 0 → 6 | 0 | 89.9 → 97.8 (+7.9) | 155 → 163 | Yes |
| Fetch, warm cache | 20% or 25 ms | 0 → 6 | 0 | 75.9 → 94.7 (+18.8) | 146 → 166 | Yes, inside the 25 ms |
| Clone, cold cache | Not set | 12 | 232 | 1092 | 1161 | Proposed below |
| Fetch, cold cache | Not set | 10 | 232 | 1018 | 1082 | |
| Repo home, cold cache | Not set | 18 | 232 | 1327 | 1328 | |
| Review page, cold cache | Not set | 24 | 232 | 1347 | 1347 | |
| Push a review, cold cache | Not set | 103 | 236 | 3104 | 4906 | |
| Postgres round trips per request | Over 20 is a bug to batch | | | | | No: a push's receive-pack makes 23 (most 27), a land 30 |

Every page and API request makes one round trip more than off, the
sync's read of the repo's state, about 2.5 ms at this delay and 0.64 ms
in production. Each of a clone's and a fetch's three requests makes two:
the admission's read of the repo's row, then the sync's. The cold rows read `dev/sandbox` with 116 packs (232 bucket
calls), more than production's repos keep: every perf run adds packs,
and compaction merges only packs older than an hour.

### The core's own costs

From the steps table, the delayed pass:

| Step | Round trips | Bucket calls | ms |
|---|---|---|---|
| Take the lease, uncontended | 1 | 0 | 3.3 to 3.5 |
| Renew it | 1 every 10 s held | 0 | none ran: no write held a lease 10 s |
| Sync, cache current | 1 (the repo's state) | 0 | 3.3 to 3.4 |
| Sync, cache filled (116 packs) | 6 | 232 | about 980 |
| Commit step with a pack | 9 | 2 (the pack, its index) | 150 to 200 |
| Commit step with no new objects | 7 | 0 | |
| Release | 1 | 0 | 3.3 to 3.5 |
| The replay check | 0: the sync's state read says whether a push is pending | 0 | |

A push (`gs commit --review`) takes the repo's lease 5 times: the
advertise and the receive-pack of each of its two pushes, and the
review's create. It holds it 1.9 s in all at these delays (1.4 s in the
baseline pass). A land takes it once and holds it 754 ms.

### Where a push and a land lose their time

In the baseline pass, with no delay at all, the core's push already
takes 520 ms more server time than off's (1471 against 951 ms) and its
land 186 ms more (670 against 484 ms). The delays add about 250 ms more
to the push. So most of the gap is work, and round trips are the
smaller part:

1. **The commit step's hook stub.** Under a lease, each ref transaction
   runs the stub twice (prepared, then committed or aborted), and the
   stub starts the whole server binary and a `git rev-parse` each time:
   60 ms a run on this laptop. A push's three ref transactions make six
   runs, about 0.36 s here. Off has no such hook, and the git processes
   column does not count it (it counts gitcmd's processes only). The
   shadow's hook log makes the same call to the hook socket with one
   `curl` in about 10 ms ([storage.md](../operations/storage.md)).
2. **The commit step's git work.** It packs each transaction's new
   objects again (`rev-list`, `pack-objects`) though receive-pack holds
   them in a pack already: most of its 189 ms a push in the baseline
   pass, where its 25 round trips cost about 8 ms.
3. **Round trips.** 59 of the push's 97 and 20 of the land's 41 are the
   core's: at production's 0.64 ms about 38 and 13 ms, at this test's
   2.5 ms about 150 and 50 ms.
4. **Five lease cycles a push.** Each is at least three round trips
   (take, sync, release). The two advertises take the lease only for the
   pin repair (`ReconcileRepoPushStateIn`), which almost always finds
   nothing to repair.

### What was fixed

Each with a test that pins it; a budget may only go down.

| Review | Fix | Measured |
|---|---|---|
| R2690 | A request's reads of a repo share one check of the truth. Each git read synced first, one state read each; now the reads of a request (a context with a request memo, `reqmemo.Started`) arrive when the request began, so its first check serves the rest. Past 5 seconds into a request, and on a cache marked dirty, a read checks again | Repo home 19 → 8 round trips, review page 20 → 13, history 8 → 5, user page 15 → 14, comment 19 → 15, approve 20 → 16, push 107 → 103. Pinned by `TestARequestsReadsShareOneCheck` and `TestCoreRoundTrips` |
| R2691 | An upload's record is one statement. `BeginUpload` was a transaction of its own (BEGIN, the row lock, the insert, COMMIT) before every pack the commit step uploads; a CTE now locks and inserts in the statement's own transaction | 4 → 1 round trips a pack: a push's commit steps 31 → 25, a push 103 → 97, a land 44 → 41. Pinned by `TestBeginUploadRoundTrips`, and `TestCoreRoundTrips` (receive-pack 20 → 17) |
| R2692 | A fill downloads eight packs at a time, not one after another | The cold clone 4222 → 1161 ms at the client, though the repo had grown from 65 to 116 packs between the two runs (130 → 232 bucket calls). `TestAFillDownloadsPacksInParallel` |
| R2693 | A push takes its lease once its upload has landed (below) | `TestASlowUploadDoesNotHoldTheLease`, `TestLeaseHoldTable` |

Before R2690 and R2691 (one run, the same sandbox and delays), the core
made 107 round trips a push (69 its own), 44 a land (23), 19 on the repo
home (12), 20 on the review page (8) and 8 on the history page (4).

### The lease hold

A push took the repo's lease before receive-pack read its pack, so the
lease was held for as long as the client took to upload: every other
writer of the repo (a push, a land, a comment's pin write) waited, and
past 30 seconds a waiting push gets a 503. `TestLeaseHoldTable`
(`GITSTACK_LEASE_HOLD_TABLE=1`, storage core tests, a bucket on local
disk) pushes a commit of random bytes through a throttled client link
and asks for the repo's lease from a second writer a quarter of the way
into the upload, with the lease taken before the upload as it was and
after it as it is now:

| Pack | Client link | Upload | Lease taken | Push | After the upload | Second writer waited |
|---|---|---|---|---|---|---|
| 1 MiB | 1 MiB/s | 1s | before the upload | 1.399s | 317ms | 1.044s |
| 1 MiB | 1 MiB/s | 1s | after it | 1.458s | 367ms | 18ms |
| 1 MiB | 10 MiB/s | 100ms | before the upload | 463ms | 266ms | 332ms |
| 1 MiB | 10 MiB/s | 100ms | after it | 497ms | 304ms | 2ms |
| 4 MiB | 1 MiB/s | 4s | before the upload | 4.586s | 448ms | 3.426s |
| 4 MiB | 1 MiB/s | 4s | after it | 4.604s | 466ms | 18ms |
| 4 MiB | 10 MiB/s | 400ms | before the upload | 1.004s | 452ms | 743ms |
| 4 MiB | 10 MiB/s | 400ms | after it | 999ms | 444ms | 2ms |
| 16 MiB | 1 MiB/s | 16s | before the upload | 17.334s | 945ms | 12.943s |
| 16 MiB | 1 MiB/s | 16s | after it | 17.593s | 1.06s | 8ms |
| 16 MiB | 10 MiB/s | 1.6s | before the upload | 2.945s | 947ms | 2.141s |
| 16 MiB | 10 MiB/s | 1.6s | after it | 2.922s | 940ms | 7ms |

So a writer behind a push waited about three quarters of the upload and
then the push's own work. Past about 40 MiB at 1 MiB/s the wait would
pass 30 seconds, and a second push to the repo got a 503.

Built (R2693), as the design hinted, since it is small and safe:
`receivePackUnderCore` reads the client's upload into a file before it
takes the lease (`spoolPush`), up to 256 MiB, and receive-pack reads the
file; the rest of a bigger push streams under the lease as before. The
file is in the core's folder on the server's own disk (`<scratch>/core/spool`,
the folder the storage node refuses on the data volume) and is unlinked
as soon as it is made, so a dying server leaves nothing. With less than
256 MiB and a 1 GiB margin free on that disk the push is not spooled and
streams under the lease, as before. A write to the spool that fails
anyway is a server error before the lease is taken, never handed to git
as the client's upload. The spool waits at most 10 minutes for the
upload (`SubprocessTimeout`, which bounded the upload when receive-pack
read it), then fails the push. Safe because nothing changes between the advertise and the
lease: the advertise took a lease of its own and let it go, so the push
never held the repo across the upload for any check, and pre-receive's
compare-and-swap under the push's lease still decides. A body that
fails partway reaches git as before (the bytes that came, then the
error), so a pack over the cap still gets git's own message. What
changes for a client: a push that waits 30 seconds for a busy repo gets
its 503 after uploading, not during it.

The lease still covers what follows the upload ("After the upload": 0.3
to 0.9 s here, with the bucket on local disk): receive-pack's checks,
the commit step's re-pack and its upload to the bucket, and
post-receive. The commit step's upload grows with the pack and the
server's link to the bucket. Known limit 2's plan, uploading the pack
while receive-pack still checks the push, takes it out of the lease
too.

### Not built, with sizes

1. **The hook stub as a `curl` call.** The commit step's stub
   (`stubs.InstallLeaseStubs`, `repocache.RunHook`) starts the server
   binary for each run. Built the way the shadow's hook log is, one
   `curl --unix-socket` with the request's JSON (the token, the state,
   the git dir, the command id, the lines), it costs about 10 ms in
   place of 60 here. Size: the stub template and the request it builds,
   about 40 lines, and the rule 6 tests that the hook fails closed. The
   production image has `curl`. Saves about 0.3 s a push on this
   laptop; Linux starts the binary faster, so measure it there.
2. **The push's advertise without the lease.** It takes the lease only
   to run the pin repair inside a write. A read view could look first
   and take the lease only when there is something to repair. Size:
   about 40 lines in `transport_core.go`, and
   `TestPushAdvertiseTakesTheLeaseOnce` turned round. Saves two of a
   push's five lease cycles: about 6 round trips and two holds.
3. **The commit's transaction in fewer round trips.** It is seven: BEGIN,
   the fencing lock, the compare, the sweep check, the version bump, the
   batch, COMMIT. Sending BEGIN with the lock as one batch, and the sweep
   check inside the compare's query, makes it five; the version bump in
   the batch's statements, four. Size: about 80 lines in
   `refstore/commit.go`. It is the commit point, so it needs the fault
   suite run on it. Saves 3 a commit step: 9 a push, 3 a land.
4. **The size report after a write.** After each push and land it reads
   the repo's state and the bytes of its packs: 2 round trips. The
   commit step knows the bytes it added. Size: about 20 lines.
5. **Admission and the first sync share one state read.** `RepoExists`
   and a request's first sync read the same `repo_state` row, so a
   clone or a fetch makes 6 round trips where 3 would do. Size: about 30
   lines in `locker.go` and `freshness.go`, with care for the
   once-per-process check for lost packs, which must still run on a
   process's first sync.
6. **The commit step without the re-pack.** Known limit 2's plan: upload
   receive-pack's own pack while pre-receive runs. Large: the commit
   step's upload, the pack's naming and the sweep's records.
7. **The catch-up job kept every cache filled.** Fixed (R2700). Its
   pass each minute read every registered repo through its cache
   (`catchupjob.go`, `readBare`), so a fresh server filled every repo's
   cache within a minute of starting, one after another, and a cache the
   eviction dropped as idle was filled again the next minute. Under the
   storage core a pass now reads the repo's version first
   (`repolock.Version`, one round trip, no cache) and skips the repo
   when the version is the one a pass found nothing to do at, and no
   land journal is pending (one more read); it opens the cache only when
   the version moved. A push the job must catch cannot be skipped:
   - every ref a push commits moves the version, so an unrecorded push
     is always at a version no pass has marked;
   - a version is marked only when it was settled before and after the
     look: no pending-push rows (so no push whose post-receive is
     unfinished, or never ran and waits for the replay), and no write of
     this server holding the cache, whose reads may lag the truth;
   - and only when the look found nothing owed, gone, behind or stale,
     and no land pending;
   - a land that died before its commit leaves a journal with no ref
     moved, so a skip still reads the journals;
   - each repo gets a full look at least hourly: drift in review data
     alone (a description for a deleted branch, records a dead server
     rebase left ahead of the manifest, the push log's pruning, whose
     rows are kept 24 hours) is caught by the hourly look.

   Under the volume every pass looks, as before. Pinned by
   `TestCatchUpJobSkipsAnUnchangedRepoUnderVersions`,
   `TestCatchUpJobLooksEveryPassOnTheVolume` and `TestLockerVersion`. The
   cold runs here finish before the job's first pass, so they show
   neither the refill nor its end.

### What is left

- **Met:** the reads, every page measured, comments and approvals (each
  one round trip more than off), and clones and fetches from a warm
  cache (inside the 25 ms floor).
- **Not met:** pushes (+751 ms server time against a 100 ms budget) and
  lands (+63% server time against 20%); and a push's receive-pack (23
  round trips) and a land (30) pass the 20 round trip budget. Most of it
  is work the delays do not explain (520 and 186 ms with no delay):
  items 1, 2 and 6 above. Items 1 to 3 are the cheapest way to bring a
  push near its budget; measure again after them.
- **The first request on an empty cache** has no budget yet. Proposed:
  1.5 s at p95 at this bucket latency for a repo of up to 120 packs; it
  measured 1.1 to 1.3 s with 116 packs, after R2692. For Joel to set.
- **Before the flip,** measure the bucket's latency from Railway (10 ms
  each way is assumed here) and the hook stub's cost on Linux in the
  production image.

## Plan for the push, land and cold-cache budgets (2026-11-11)

The flip waits on three budgets: a push at most 100 ms slower, a land at
most 20% slower, and no request waiting on a cold fill after a deploy
([the goal](#the-first-request-on-an-empty-cache)). This section is
the plan to meet them. It comes from a
code trace of one `gs commit --review`, one land and one cold fill under
the core, and from production's own numbers.

The rules for it:

- Take work out before making work faster. Most of the gap is work the
  core does that it does not need, not round trips.
- No new services, no protocol change for clients. Each fix is small,
  lands on its own, and comes with a test
  that pins its count.
- Measure on Linux and on a repo shaped like production's biggest.
  macOS starts processes several times slower than Linux, and the
  sandbox repo has a few refs and 116 small packs, which production
  never has.

### What production looks like

Read from production's `repo_packs` and `repo_refs` on 2026-11-11 (live
packs only):

| | p50 | p90 | Max |
|---|---|---|---|
| Packs per repo | 1 | 5 | 15 |
| Bytes per repo | 488 kB | 48 MB | 176 MB |

GitStack's own repo (2,754 reviews) has 15 packs, 60 MB and 11,162 refs,
almost all patchset pins under `refs/gitstack/reviews/`. The biggest
repo by bytes is 176 MB in 4 packs, 533 refs.

So a cold fill in production is bytes, not calls: a few packs, but up to
176 MB of them. And the ref count matters wherever the core touches every
ref: the advertise, the commit step's `rev-list`, and the fill.

Production runs in Railway's `sfo` region. The bucket is Tigris through
its global endpoint (`t3.storage.dev`). No bucket call in production has
a span yet, since the shadow's jobs run outside a request, so its real
latency and throughput from `sfo` are unknown.

### Where the time goes

**A push** (`gs commit --review`) is 8 requests: the manifest read, then
two git pushes of three requests each (a 401, the advertise, the
receive-pack), with the review's create between them. The first push
sends the branch, because the create needs it on the server. The second
sends the manifest naming the review id the create allocated.

- **The lease is taken 5 times:** both advertises, both receive-packs,
  and the create. Each is at least 3 round trips (take, sync, release).
  The advertises take it only for the pin repair, which almost always
  finds nothing.
- **There are 3 ref transactions:** one per receive-pack (gs pushes with
  `--atomic`), and the patchset pin, which the create or the second
  push's post-receive writes. Each runs the hook stub twice, so 6 runs. Each run is `sh`,
  then the whole server binary, then `git rev-parse`.
- **The incoming objects are loose.** The two pushes carry about 4
  objects and 1, under git's default `receive.unpackLimit` of 100, so
  receive-pack unpacks them and there is no client pack. The commit
  step's `rev-list` and `pack-objects` pack a handful of loose objects.
  This corrects [the costs above](#where-a-push-and-a-land-lose-their-time),
  which said receive-pack already holds them in a pack.
- **The commit step uploads the pack, then its index,** one after the
  other, twice a push.
- **Its `rev-list` excludes every stored target,** one `^` per distinct
  ref target, read from Postgres (`StoredTargets`). In GitStack's repo
  that is about 11,000 of them on every commit step.

**A land** is 6 requests. Its POST adds 13 round trips under the core:
a read view the handler does not need (review data is in Postgres), the
lease, the sync, one commit step (9) and the release. The other 7 are the
fetch after it (2 per git request, admission and sync reading the same
row) and the manifest read. There is one ref transaction, so 2 stub
runs. The lease covers nearly the whole land, including the GitHub
steps, which are 75% of a land in production (`land.mirror_push` 1318 ms
and `land.check_mirror` 528 ms at p50) and are the same on and off.

**A cold request** waits for the whole fill:

- Every live pack is downloaded, 8 at a time, each as its `.pack` then
  its `.idx` one after the other.
- The S3 client keeps Go's default of 2 idle connections per host. A
  fill's 8 downloads reuse their own connections, but the next fill
  opens up to 6 new TLS connections.
- Each pack is read a second time to check its hash.
- The refs go in through one `update-ref --stdin`, which writes one
  loose ref file per ref: about 11,000 files for GitStack's repo.
- Nothing writes a commit-graph or bitmaps for a cache, so a clone of a
  big repo counts its objects by walking history. On the volume, `git
  gc` left both.
- Compaction runs an hour after a process starts. A process that lives
  less than an hour, which frequent deploys make likely, never
  compacts.
- The catch-up job's first pass, a minute after ready, already fills
  every repo's cache, one after another. That is a warm-up nobody
  ordered.

### Measure first

Three measurements decide the measure-gated items below. None of them
changes production behavior.

1. **Linux numbers.** Run `mage sandbox perf` inside a Linux container
   (Colima), not on macOS. The stub's server start and the commit
   step's git processes are the biggest costs, and both are process
   starts.
2. **A production-shaped repo.** Add a fixture to the perf harness shaped
   like GitStack's own repo: about 60 MB in a few packs, 11,000 refs,
   most of them patchset pins. Time the advertise, the commit step, a
   cold fill and a warm clone on it.
3. **The bucket from Railway.** Give the shadow's copy job a root span,
   so the `bucket.<op>` spans already built export from production: real
   put latency by size, since the shadow uploads every new pack today.
   For reads, a one-off admin command run on production times a few GETs
   of existing packs, one stream and ranged. It reads only; running it
   needs Joel's go (given 2026-11-13).

   Built: each shadow copy runs under a root span of its own
   (`job.storage-shadow-copy`, `tracing.Root`), the shadow's bucket is
   wrapped in `objstore.Counted`, and `bucket.put` spans carry the put's
   `size`. For reads, `gitstack-server storage time-reads` (in the
   container, over `railway ssh`) lists the packs and downloads the
   largest, the median and the smallest whole, 3 rounds each (time to
   the first byte, to the last, and MB/s), then the largest as 4 ranges
   at once.

#### Results of measurements 1 and 2 (2026-11-11)

Built in R2802 to R2804:

- `mage sandbox perf --linux` runs the server, the collector and the
  delay proxies in containers of the Dockerfile's `runtime-base` image
  (production's Debian bookworm and git 2.39.5) on Colima's VM: aarch64,
  4 CPUs, 6 GiB. Production is amd64 on Railway. The containers share
  the VM's network, so no Postgres or bucket round trip leaves the VM.
  The data dir is a docker volume, and the core's scratch is the
  container's own disk, as on a deploy. gs and the script stay on the
  Mac; the script moves its action windows onto the VM's clock (an
  offset of about 0.6 to 1.5 ms, measured each run to within half a
  round trip).
- `mage sandbox fixture` adds `dev/fixture`, shaped like GitStack's
  repo in production: 2,754 reviews with 9,852 patchset pins, 828
  manifests, 477 branches (11,157 refs, 10,681 distinct targets against
  production's 8,447), about 4,000 commits on main, 81,596 objects and
  64.9 MB in 15 packs in the storage. The shadow copies it a pack at a
  time, so the storage holds it as production's pushes left it. For the
  runs with the storage off, `--gc` packs the volume's copy as the gc
  job does: one 66 MB pack with bitmaps and a commit-graph.
- `--repo fixture` runs the script on it, and the report gives a push's
  two ref advertisements a row. `sandboxperf starts` times the hook
  stub's process starts alone.

Each run is 5 runs a pass, and 3 cold runs a pass under the core. "No
delay" is the baseline pass, "delayed" the pass with 1 ms each way on
every Postgres round trip and 10 ms each way on every bucket call. The
machine was shared (load average 3 to 9). A Postgres round trip with no
delay took 0.35 to 0.41 ms on Linux and 0.86 to 0.96 ms on macOS, where
every one crosses into the VM; production's is 0.64 ms.

**Process starts**, median ms of 30:

| | macOS | Linux |
|---|---|---|
| The hook stub today: `sh`, the server binary, its `git rev-parse` | 57 to 60 | 27 to 28 |
| The one-`curl` stub of P1 | 13 to 15 | 3.8 |
| `git rev-parse --git-dir` | 15.5 to 17 | 0.5 to 0.7 |
| `sh -c :` | 5 | 0.3 to 0.4 |

**Server ms, storage off → core**, the sandbox's small repo:

| Action | macOS, no delay | Linux, no delay | macOS, delayed | Linux, delayed |
|---|---|---|---|---|
| Push a review (8 requests) | 1098 → 1561 (+463) | 245 → 452 (+207) | 1202 → 2072 (+870) | 359 → 910 (+551) |
| Its two advertises | 262 → 204 | 31 → 30 | 266 → 271 | 47 → 70 (+23) |
| Land (6 requests) | 605 → 733 (+128) | 70 → 150 (+80) | 664 → 972 (+308) | 135 → 357 (+222) |
| Clone, warm cache | 99 → 76 | 33 → 23 | 113 → 107 | 37 → 42 (+5) |

**The same on the fixture:**

| Action | macOS, no delay | Linux, no delay | macOS, delayed | Linux, delayed |
|---|---|---|---|---|
| Push a review | 1106 → 7290 (+6184) | 384 → 2938 (+2554) | 1250 → 8307 (+7057) | 514 → 3045 (+2531) |
| Its two advertises | 361 → 2901 (+2540) | 174 → 1270 (+1096) | 423 → 3144 (+2721) | 195 → 1082 (+887) |
| Land | 516 → 970 (+454) | 41 → 205 (+164) | 601 → 1085 (+484) | 115 → 481 (+366) |
| Clone, warm cache (65 MB) | 718 → 1509 (+791) | 886 → 1742 (+856) | 735 → 1384 (+649) | 897 → 1537 (+640) |
| Repo home | 1118 → 3508 | 1069 → 2431 | 1162 → 3819 | 1094 → 2580 |
| History page | 357 → 1763 | 305 → 1330 | 370 → 1800 | 319 → 1362 |

The core's commit step, Linux, no delay: 18 ms a step on the small repo,
96 ms on the fixture (3 a push).

**Cold caches**, the fixture under the core, delayed pass: the fill
(`sync, cache filled`) took 2.4 to 2.7 s on Linux and 3.8 to 4.3 s on
macOS, and a cold clone 4.6 s of server time on Linux (5.2 s at the
client). By then the perf pushes had grown the fixture from 15 packs to
about 118 (Linux) and 67 (macOS), though the bytes stayed about 65 MB.
In the pass with no delay a cold request's fill sometimes ran in another
trace while the request waited on it, so those rows have the wait in
their server time but not the fill's bucket calls.

What they say:

1. **Linux starts processes much faster, but the hook stub is still
   27 ms a run.** `sh` and git start 15 to 30 times faster than on the
   Mac; the server binary itself still takes about 26 ms, so the stub
   is only twice as fast. Six stub runs cost about 160 ms a push on
   Linux, not the 360 ms of the Mac, and P1's `curl` stub would make
   them 23 ms (85 ms on the Mac, not the 60 estimated). P1 saves about
   140 ms a push on Linux. The pre-receive and post-receive stubs start
   the server 4 more times, about 105 ms a push on and off alike: 40%
   of the Linux push's 245 ms with the storage off. The gated item that
   takes them out passes its gate.
2. **macOS overstated the small repo's gap, 1.6 to 2.2 times.** The push
   is +207 ms with no delay and +551 ms at the test's delays on Linux,
   against +463 and +870 on the Mac (+751 on 2026-11-09). P1 takes about
   140 ms of it. Most of the rest of the delayed gap is the core's 59
   round trips at the test's 2.5 ms (about 150 ms; about 40 ms at
   production's 0.64) and four bucket calls at 20 ms, which P2 to P7
   work on. On the small repo the push budget looks reachable after P1
   to P7 at production's latency, given Tigris's put latency
   (measurement 3).
3. **On the production-shaped repo the gap is 2.5 s, and the plan does
   not cover it.** A cache's refs are loose files, one per ref, and
   nothing packs them: the fixture's cache had 11,361 loose refs and no
   `packed-refs`. One `git for-each-ref` there takes 140 to 300 ms on
   Linux (0.6 s on the Mac), against 10 ms (30 ms) on the same refs
   packed. Every git command that walks the refs pays that, which is the
   likeliest cause of most of the gap (the harness does not trace git
   processes, so it is not split per command): receive-pack's and
   upload-pack's advertisements and the advertise's pin repair (the two
   advertises alone are +1.1 s on Linux), and the pages that read refs
   (repo home +1.4 s, history +1 s). Packing the cache's refs comes
   first, before P1: [C3](#the-first-request-on-an-empty-cache), now
   for every cache, not only a cold fill. Then measure again; the
   advertises, the pages and part of the warm clone should come back
   near off.
4. **The commit step's `rev-list` grows with the refs.** 96 ms a step
   on the fixture against 18 on the small repo, about 230 ms a push:
   P5 matters on production's shape.
5. **Lands.** On Linux the land's own part is 41 to 135 ms with the
   storage off, so a percentage of it says little; against the plan's
   97 ms (20% of production's 484 ms), the small repo is +80 ms with no
   delay and +222 ms delayed, the fixture +164 and +366. P1 takes two
   stub runs (about 55 ms) out of a land.
6. **A warm clone of the fixture takes twice as long under the core**
   (+856 ms on Linux), over its 20% or 25 ms budget. The volume has
   bitmaps and a commit-graph and the cache has neither, so the gated
   commit-graph item passes its gate, but some of the gap is
   upload-pack's advertisement of the loose refs: decide it after the
   refs are packed.
7. **A cold fill of production's biggest-by-refs repo is seconds.** 2.4
   to 2.7 s for the fixture at a 10 ms bucket delay. C1, C2 and C4 stand as
   planned; C4 is what keeps people from meeting it.
8. **Not the storage:** the fixture's repo home takes about 1.1 s with
   the storage off too (0.1 s on the small repo), and its history page
   0.3 s. Something there reads every ref, outside this plan.

To rerun (each step outside the agent sandbox): `mage sandbox destroy`,
`mage sandbox up --storage`, `mage sandbox fixture` (about 6 minutes),
`mage sandbox up --core`, then `mage sandbox perf [--linux] [--repo
fixture]`. For the storage off: `mage sandbox up --storage` (it rebuilds
the volume), `mage sandbox up --no-storage`, `mage sandbox fixture --gc`.

#### Results of measurement 3, reads (2026-11-13)

`gitstack-server storage time-reads` in production's container over
`railway ssh` (sfo, against Tigris), right after the deploy of
4e948d4, 3 rounds each:

| Read | Round 1 | Round 2 | Round 3 |
|---|---|---|---|
| 96 B, whole | 636 ms | 15 ms | 52 ms |
| 61.6 KiB, whole | 74 ms | 66 ms | 27 ms |
| 174.6 MiB, whole: first byte | 298 ms | 33 ms | 36 ms |
| 174.6 MiB, whole | 2.0 s (90 MB/s) | 1.3 s (136 MB/s) | 3.3 s (56 MB/s) |
| 174.6 MiB, 4 ranges at once | 1.4 s (130 MB/s) | 1.8 s (100 MB/s) | 2.5 s (74 MB/s) |

Listing the bucket's packs took 1.5 s for 1,868 `.pack` files, against
54 live in Postgres on 2026-11-11: the bucket holds far more than is
live, since deletes are off in production.

1. **A call on a kept connection is 15 to 75 ms to its first byte.** The
   first call on a new connection is 300 to 640 ms. So a cold fill of a
   few packs is about one call's latency per round of 8 at once plus the
   bytes, and the kept connections (C2) matter.
2. **One stream gives 55 to 136 MB/s, and 4 ranges at once are no
   faster** (74 to 130). Ranged parallel GETs stay unbuilt. Production's
   329 MB of live packs is about 3 to 6 s of bytes, which the warm-up at
   ready (C4) covers.
3. **The push budget depends on the put latency**, not measured yet:
   each copy's `bucket.put` exports with its size since R2840, and the
   first copies after the deploy had nothing to upload. If a put is like
   a get (15 to 75 ms), a push's two uploads under the core take most of
   the 100 ms budget, which is the case for P8. The puts are below.

#### Results of measurement 3, puts, and the remeasure (2026-11-13)

The first two shadow copies after the deploy that uploaded anything
(GitStack's own repo, from R2843's push and land) exported their
`bucket.put` spans:

| Copy | `.pack` put | `.idx` put | Whole copy |
|---|---|---|---|
| 17:22 UTC, 5 minutes after boot | 68.0 KiB, 381 ms | 1.2 KiB, 49 ms | 707 ms |
| 17:36 UTC | 66.8 KiB, 65 ms | 1.2 KiB, 53 ms | 311 ms |

A put is like a get: 49 to 65 ms on a kept connection, 381 ms on a new
one. The shadow uploads the two files one after the other; the core
uploads them at once (P4, checked in the spans below), so each
uploading commit step costs one put.

Then step 5 of the order of work: `mage sandbox perf --linux --repo
fixture --delay 320us --bucket-delay 28ms`, under the core and with the
storage off, meant as production's latencies (0.64 ms a Postgres round
trip, about 56 ms a bucket call). Both passes' servers were built with
the machine's Go 1.27.2, not production's 1.26.11. The proxy holds each chunk it
forwards, so both delays came out larger than set: about 2.6 ms a
Postgres round trip (the storage-off pass's comment, 14 round trips,
+38 ms) and 118 ms a put (p50 of 108). So the estimate below takes the
pass with no delay and adds production's latencies to its counts: 0.64
ms a round trip and 60 ms an uploading commit step. Server ms:

| Action | Off, no delay | Core, no delay | Round trips, off / core | Uploading steps | Off at production | Core at production | Gap | Budget |
|---|---|---|---|---|---|---|---|---|
| Push a review | 302 | 468 | 38 / 73 | 2 | 326 | 635 | +308 | 100 |
| Land | 35 | 92 | 27 / 38 | 1 | 53 | 176 | +123 | 97 |
| Warm clone | 822 | 1692 | 3 / 6 | 0 | 824 | 1696 | 2.1 times off | |

1. **Neither budget is met at production's latencies.** Of the push's
   +308 ms, 166 is the work with no delay, 22 the core's 35 round trips
   and 120 the two uploads. With no delay the push was +96 in the
   R2833 run and +166 here; the storage-off pass moved by 50 ms between
   the two, so take the work as 100 to 170 ms.
2. **P8 is worth building.** The server's part cannot come under 100
   ms while two uploads cost 120, and the "not doing" list keeps small
   packs out of Postgres on the condition that P8 covers the person's
   wait. P8 takes 2 of the person's round trips to the server out of
   each `gs commit --review`. It is a gs change and ships in a release.
3. **Bitmaps are worth building.** The warm clone is 2.1 times off (1.6
   in the R2833 run), and the storage-off pass's repo was packed by
   `--gc`, which writes a bitmap the caches lack.
4. **A put on a new connection costs about 380 ms**, and Go's client
   drops a connection idle for 90 s. The second copy came 14 minutes
   after the first and still found one kept, so how often a push pays
   it is open. After the flip, a push's `bucket.put` over 300 ms is
   that case; keeping idle connections longer is the fix if it shows.

The delayed pass under the core lost the spans of its five page reads
(user page, repo home, review page, history page, branch manifest),
which read 0 there. The push, land, clone and fetch rows are whole.

### Pushes

Built in this order, measured after each:

| # | Fix | Saves (estimate) | Size |
|---|---|---|---|
| P1 | The commit step's hook stub as one `curl --unix-socket` (below) | 6 server starts a push, about 0.3 s on the laptop; measure on Linux | About 40 lines plus the rule 6 tests |
| P2 | The advertise looks for dangling pins and stale gate records in a read view, and takes the lease only when it finds one, then looks again under the lease | 2 of 5 lease cycles: 4 round trips and two holds | About 40 lines in `transport_core.go` |
| P3 | The commit transaction in 4 round trips, not 7, and the write's sync reads the state the lease's `UPDATE ... RETURNING` already returned | 12 round trips a push, 4 a land | About 80 lines in `refstore/commit.go` and `lease.go`; the fault suite runs on it |
| P4 | The pack and its index upload in parallel | One bucket latency per commit step that uploads: 2 a push, 1 a land | A few lines |
| P5 | The commit step's `rev-list` excludes the cache's stored refs, not the targets read from Postgres | The `StoredTargets` read (11,000 rows in GitStack's repo, about 0.5 MB, every uploading commit step): 2 round trips a push, 1 a land, and the cost of 11,000 `^` lines | About 20 lines |
| P6 | The push's size report reads its bytes in the same query as the repo's state | 2 round trips a push | About 15 lines |
| P7 | The advertise's admission and its first sync share one state read, and receive-pack drops its admission read | 4 round trips a push, 3 a fetch | About 30 lines |

How P1 has to work, since the commit step's stub is the fail-closed one
(rule 6), unlike the shadow's hook log:

- It sends all three states, since `committed` and `aborted` settle the
  cache's dirty mark.
- It fails closed: no `curl`, no socket, a timeout or any answer but 2xx
  fails the transaction (`curl -f`). The timeout stays at 5 minutes, as
  `RunHook`'s, because a prepared call can upload a pack.
- It builds no JSON in `sh`, since ref names can hold quotes. The token,
  state, git dir, command id and push environment go as headers, the
  ref lines as the raw body, and the server builds the request.
- The git dir comes from `$GIT_DIR`, made absolute against `$PWD`
  (receive-pack sets it to `.`), and the server resolves it to the
  common dir by reading its `commondir` file, which is what `git
  rev-parse --git-common-dir` does. Without that, a lease's linked
  worktree (the revert's) would send `<cache>/worktrees/<name>` and every
  one of its transactions would be refused as the wrong repo.
- The rule 6 tests cover a missing `curl`, no socket, a timeout and a
  409.

P5 is safe only with the cache's stored refs (`Stored()`), or some of
them, never `--not --all`: `--all` also holds worktree HEADs and other
refs the commit step never uploads, so objects reached only from them
would be left out of the bucket. Every stored ref in the cache was in
the truth under this lease, and the bucket never loses objects, so a
stale or dirty cache only excludes less, which uploads more. Since
R2832 the exclusions are the cache's branches and tags and the moved
refs' old values, not every stored ref
([below](#the-commit-steps-walks-and-the-commit-graph-2026-11-13)).

P7 can drop receive-pack's admission read because the app's repo lookup
already answers 404 for a missing repo, and the lease's acquire refuses
a deleted one.

After P1 to P7, the core's own round trips in a push go from 59 to about
35, about 22 ms at production's 0.64 ms. The stub goes from about 360 ms
to about 60. What is left is about two bucket put latencies (one per
uploading commit step, now that the index goes up beside the pack) and
the commit step's few git processes. Whether that fits in 100 ms depends
on Tigris's put latency from `sfo`, which measurement 3 gives.

If it does not fit:

- **P8: skip the 401.** git sends each push's first request without
  credentials, gets a 401, then asks gs's credential helper. gs can send
  the token on the first request, as `http.<server>.extraHeader` through
  `GIT_CONFIG_COUNT` (environment, never argv, git 2.31 or later),
  scoped to the server's URL so a redirect never carries it. That saves
  2 client round trips a `gs commit --review`, today as well as after
  the flip, so the time a person waits can come out at or under today's
  even where server time is up. The token then also sits in the
  environment of the person's own git hooks, which can already read
  `~/.config/gs`. It is a gs change, so it ships in a release.

  As built (2026-11-13, R2846 and R2847): `applyGitAuthHeader` in
  `cmd/gs/main.go`. The header is `Authorization: Basic` of `gs:<token>`,
  what the credential helper answers after the 401, with the token of
  the profile gs resolved (or `GS_TOKEN`), set as
  `http.<server>/.extraHeader`. URL scoping alone does not keep a
  redirect from carrying it: git adds an extraHeader to every request of
  the remote, and with `http.followRedirects` at its default
  (`initial`) a redirect on the first request moves the later requests
  to the new host. curl drops the header from the redirected request
  itself, but git's next request (the POST) carries it there. So the
  same scope sets `followRedirects` to `false`, and git refuses any
  redirect from the server. GitStack's server sends git none (the
  browser's `/{ns}/{name}.git` page redirect is not a git request), and
  production answered a fetch with `followRedirects` off. git older
  than 2.31 ignores `GIT_CONFIG_COUNT` and keeps the 401 and the
  helper, as it already did for `ca_file`. A revoked token fails as
  before, with `Authentication failed`: git gets the 401, asks the
  helper and retries once, and the retry carries the header again, which
  overrides what the helper answered. A gs run under another gs (from a
  hook, or a command gs runs) drops the parent's entries for these two
  keys before adding its own, since extraHeader adds up and the server
  reads the first `Authorization`. The token is in no argument (a `ps`
  taken from a pre-push hook during a push shows none) and in no config
  file. It is in the environment of everything gs or its git starts,
  which is wider than the push: `gs commit`'s own hooks, `$EDITOR`,
  filters, signing and an fsmonitor daemon git starts, which keeps it
  for its life. All are the person's own processes, which can read
  `~/.config/gs` already; `git config --list` in any of them prints it.

  Measured with `GIT_TRACE_CURL`, git's requests in one `gs commit
  --review` on the sandbox (two pushes): 6 before, 2 of them 401s; 4
  after, none. A `gs fetch` of GitStack's own repo from production: 3
  requests before, one a 401; 2 after. On this laptop the 401 and the
  helper took 165 ms of that fetch.

Gated on the Linux numbers and the production-shaped fixture:

- **The pre-receive and post-receive stubs** also start the server
  binary on every push, 4 more starts a push, on and off alike. The same
  `curl` stub takes them out, which would make pushes faster than today,
  if the Linux numbers say process starts still matter.

  As built (2026-11-13, R2852 and R2853): `stubs/embed/receive.sh`, one
  template for both hooks. When the server running receive-pack sets
  `GITSTACK_HOOK_CURL` (`hookConfigEnv`) and curl is on `PATH`, the
  stub is one `curl --unix-socket` call to `/hooks/raw/<kind>` on the
  hook socket. The ref lines go as the raw body; the git dir (`$GIT_DIR`
  made absolute against `$PWD`, as the binary does) and each variable
  the binary forwards (`hookcli.ForwardedEnv`) go as `X-Gitstack-*`
  headers, so no JSON is built in sh. `socket.RequestOf` builds the
  request the binary's JSON carries, with the binary's own line parser,
  and the same handlers answer it. The answer is the hook's output as
  the body, stdout then stderr, which the stub copies to stderr:
  receive-pack sends a hook's two streams down one to the client, so the
  client prints the same `remote:` lines. The status is the exit code's:
  200 for 0, 403 for a refusal.

  It fails closed as the binary did. No socket, no answer, or any
  answer but 2xx exits non-zero; a redirect counts as a failure too (`-L
  --max-redirs 0`, now in the commit step's stub as well, where
  `--fail-with-body` alone let a 3xx through). The timeout is 10
  minutes, `local.SubprocessTimeout`: the binary set none, so the
  receive-pack running it was its bound. When the server does not
  answer, post-receive prints that and exits non-zero, which git
  ignores, as before.

  The variable is how a stub knows the server serves the raw route. Old
  stubs run the binary, whose JSON route the new server still serves,
  and new stubs under an older server (a rollback) see no variable and
  run the binary too. Boot rewrites the stubs anyway: the backfill on the
  volume, the core's and the shadow's hooks folders at install. Without
  curl (the runtime image has it) the stub runs the binary and the
  server warns at start.

  `stubs/receive_test.go` sends the same hook run both ways, with
  quotes, `$`, backticks and non-ASCII in ref names and variables, and
  checks the two requests decode to the same `socket.Request` and that
  the hook prints the same bytes and exit code; it pushes through real
  git both ways and compares what the client prints. It covers the
  fallbacks and the failures (no socket, a timeout, a refusal, a
  redirect, 400, 404, 500, 503). The contract suite and the storage
  core's fault suite now push through the curl stub.

  Measured on the fixture on Linux, storage off, `mage sandbox perf
  --linux --repo fixture`, two rounds of 10 runs each way, interleaved,
  while another build ran in the same VM. Server ms, no delay:

  | | Before | After |
  |---|---|---|
  | One receive-pack request (2 hooks) | 143 / 135 | 107 / 91 |
  | Push a review, without its two advertises | 313 / 293 | 265 / 198 |
  | Push a review | 546 / 511 | 580 / 442 |
  | `push: pre-receive hook` | 12.0 / 10.5 | 16.3 / 11.0 |
  | `push: post-receive hook` | 19.7 / 16.4 | 28.4 / 17.9 |
  | Land | 50 / 45 | 80 / 50 |

  Each receive-pack is 36 to 44 ms faster, two stub starts at about 20
  ms each: about 80 ms a `gs commit --review`. The harness's own
  timing of a stub start in the same runs gave 27 to 41 ms for the
  binary and 4 ms for curl. The hook rows are the
  handlers' own spans, which the change does not touch, and a land runs
  no stub. The whole push row moves less than its noise: its two
  advertises varied by up to 130 ms between runs of the same code. The
  core was not measured; it runs the same stubs from its hooks folder.
- **A smaller advertise.** receive-pack advertises every ref, 11,000 in
  GitStack's repo, though no client pushes a patchset pin: the server
  writes them with `update-ref`. Hiding `refs/gitstack/reviews/` from
  receive-pack's advertise only (`receive.hideRefs`, not
  `transfer.hideRefs`, since upload-pack's rules count on nothing being
  hidden) shrinks it, on the volume too. The cost: those tips are no
  longer `.have`s, so a push of a tip only a pin reached sends its
  objects again, and a `git push --mirror` restore of pins would be
  refused.

#### As built (2026-11-12)

P1 to P7 are landed (2026-11-12, main `c4c65575`): one review each,
R2814 to R2820.
`TestCoreRoundTrips` pins a push's advertise at 2 round trips (it was 4)
and its receive-pack at 10 (it was 17), and each request of a clone at
one state read with the app's admission in front of it.

- **P1 (R2814).** The stub is one `curl --unix-socket` with
  `--fail-with-body` and `--max-time 300`. The state, git dir, lease
  token, command id and receive-pack mark go as `X-Gitstack-*` headers,
  and each `PushEnv` variable as `X-Gitstack-Env-<name>`; the ref lines
  are the raw body. The server builds the request
  (`repocache.HookRequestOf`) and follows a worktree's `commondir`. The
  Go client (`repocache.RunHook`) stays for the test binaries and for
  `gitstack-server hook reference-transaction`, which `sandboxperf
  starts` times; it sends the same request and no longer runs `git
  rev-parse`. `--fail-with-body` in place of `-f`, so a 409's reason
  still reaches the pushing client; curl adds a `curl: (22)` line of
  its own. A 3xx answer passed at first, as with `-f`; since R2853
  `-L --max-redirs 0` makes it a failure. The rule 6 tests are in `stubs/hooks_test.go` (no curl, no
  socket, a timeout, a 409, a 500) and `storagecore/hookstub_test.go` (a
  ref name with quotes, a ref written from a linked worktree).
- **P2 (R2815).** `socket.PushStateToRepair` looks in the read view.
  With nothing to repair the advertise runs in the view; when it finds
  something, or cannot tell, it takes the write, repairs there (which
  looks again) and advertises from it. So an advertise behind a held
  write no longer waits for it (`TestPushWaitsABoundedTimeForTheLease`
  changed). `TestPushAdvertiseTakesTheLeaseOnlyToRepair` replaces
  `TestPushAdvertiseTakesTheLeaseOnce`.
- **P3 (R2816).** BEGIN goes out with the fencing lock; the compare and
  the sweep check are one query; the version bump rides in the writes'
  batch, with the new version computed under the row lock and the
  `UPDATE` checked against the old one; then COMMIT. A commit with
  nothing left to write is 3 round trips. `refstore.AcquireLeaseState`
  returns the repo's state from the acquire's `RETURNING`, and the
  write's first sync uses it. The fault suite passes.
- **P4 (R2817).** Both puts run to the end, so a failed one leaves the
  other's file for the orphan sweep. The bucket fault tests' orphan
  counts changed with it, and `objstore.Faulty` has a `BeforePut` hook
  for them.
- **P5 (R2818).** The exclusions are a `for-each-ref` of the cache,
  filtered by `Stored` (narrowed to branches, tags and the moved refs
  by R2832). `StoredTargets` is read only to explain a failed
  `rev-list`. One change: a cache behind the truth under a live lease is
  now caught only when the new objects reach into what it lacks; a
  write that does not is correct anyway, by the argument above.
- **P6 (R2819).** `refstore.LiveBytes`.
- **P7 (R2820).** `Locker.Exists` keeps the state it read on the repo's
  cache, when this server has one, with the time the read began. The
  next read's sync takes it if that time is after the read arrived (in
  a request, its start), and counts as checked from then. It never
  makes a cache, and the check for lost packs still runs. Outside a
  request nothing is shared. Under the core the app skips receive-pack's
  admission.

Remeasured on the fixture on Linux (2026-11-12, `mage sandbox perf
--linux --repo fixture`, the core and then the storage off on a fresh
fixture), against C3's run. Server ms, no delay / delayed:

| Action | Off | Core with C3 | Core with P1 to P7, L1, L2 |
|---|---|---|---|
| Push a review | 403 / 579 | 719 / 1263 | 719 / 1048 |
| Its two advertises | 186 / 197 | 159 / 199 | 177 / 202 |
| The commit step, 3 a push | | 190 / 473 | 216 / 351 |
| Land | 44 / 121 | 161 / 407 | 136 / 316 |
| Warm clone | 1106 / 1150 | 1584 / 1311 | 1609 / 1611 |
| Fetch | 13 / 28 | | 12 / 39 |

The core's own round trips are 35 a push and 11 a land, as the plan
said (59 and 20 before). The delayed push gap drops from +749 to +469
ms, but the push is still +316 ms with no delay, so the time is in the
work, not the round trips: the lease is held 530 ms a push, the commit
step most of it. The land is +92 / +195 ms, over the 97 ms budget.
Neither budget is met yet. Where that time went, and the two fixes for
it, are [below](#the-commit-steps-walks-and-the-commit-graph-2026-11-13).

#### The commit step's walks and the commit-graph (2026-11-13)

Each git process the cache runs now has a span, `storage.git.<command>`
(R2831), so the report's steps split by process. On the fixture, with
no delay, each of a push's three commit steps spent 51 ms in `rev-list`
and 13 ms in `for-each-ref`; Postgres and the bucket were a few ms.
`rev-list` read each of the 8,400 excluded commits and its tree before
it walked anything.

- **R2832: fewer exclusions.** The commit step excludes the cache's
  branches and tags and the moved refs' old values, read in the one
  `for-each-ref` that already read the old values. The review pins are
  left out: a push builds on its branch's old tip or on a branch, so it
  uploads nothing more, and a commit only a pin reaches is sent again,
  which costs bytes, never correctness (`TestUploadDoesNotExcludeReviewPins`).
  `rev-list` went from 51 to 6 ms a step and `for-each-ref` from 13 to
  2.
- **R2833: a commit-graph in each cache.** The volume has one from `git
  gc`; the caches had none, so every walk parsed each commit it met. A
  push's connectivity check (`rev-list --not --all` in receive-pack)
  parses every ref's commit, and a clone counts its objects the same
  way. EvictJob's pass now runs `git commit-graph write --reachable
  --split` in each kept cache with objects newer than its graph (`measure`
  sees it in the walk it already makes), and a fill wakes the pass, so
  a fresh cache has its graph within seconds. It needs no idle cache:
  git renames the new graph into place, and a commit the graph lacks is
  read from its object as before. This is the gated "commit-graph after
  each fill" item, whose gate the warm clone passed (2.3 times off).

Remeasured on the fixture on Linux, against a fresh run with the
storage off. Server ms, no delay / delayed:

| Action | Off | Core with R2832 | Core with R2833 |
|---|---|---|---|
| Push a review | 352 / 473 | 641 / 968 | 448 / 768 |
| Lease held, a push | | 419 / 667 | 290 / 537 |
| The commit step, 3 a push | | 53 / 188 | 38 / 174 |
| Land | 49 / 119 | 114 / 302 | 70 / 234 |
| Warm clone | 794 / 796 | 1792 / 1715 | 1247 / 1261 |
| Fetch | 10 / 23 | 18 / 41 | 10 / 36 |

With no delay the push is +96 ms over off, inside its 100 ms budget, and
the land +21. Delayed, the push is +295 ms and the land +115, over
budget: what is left is mostly the delay itself on the lease, the
commit and the bucket puts, which measurement 3 prices at production's
real latencies. The warm clone is still 1.6 times off; bitmaps are the
next gated item for it.

#### Bitmaps for the caches (2026-11-13)

Built, measured, and not landed: on git 2.39 a bitmap makes the
fixture's warm clone slower, not faster.

What was built: a cache holds the packs its syncs downloaded under the
bucket's names, so it gets a multi-pack-index over them with a bitmap
(`git multi-pack-index write --bitmap`, git 2.34 and later), not a
repack into one pack. EvictJob's pass writes it after the commit-graph,
in caches of 4 MiB or more with no index or with an eighth of their
bytes outside it. It first packs the cache's loose objects into a pack
of the cache's own, since git 2.39 refuses a bitmap for a commit that
reaches an object outside the index's packs. An index that lists a lost
pack hides that pack's objects even where another pack holds them, and
git will not write over one, so the write removes it first and a full
sync removes one naming a pack it did not bring back. Writing it takes
260 to 410 ms on the fixture.

Measured on the fixture on Linux, the pass with no delay, server ms. The
fixture as `mage sandbox fixture` builds it holds 15 packs of 1.6 to 11
MB; "compacted" is after `gsadmin storage maintain` folded them into one
64.9 MB pack beside 108 small ones from the earlier runs, which is the
shape compaction leaves in production. The first column ran on a
busier machine (its push and land are twice the others').

| Action | Core | Core, bitmaps | Compacted | Compacted, bitmaps | Off |
|---|---|---|---|---|---|
| Push a review | 1040 | 544 | 524 | 494 | 421 |
| Land | 213 | 99 | 117 | 95 | 48 |
| Warm clone | 2075 | 1816 | 1200 | 1621 | 1048 |
| Fetch | 12.8 | 19.5 | 22.9 | 24.1 | 10.5 |
| Clone, cold cache | 2011 | 2166 | 1288 | 1389 | |
| Fetch, cold cache | 7.4 | 10.8 | 19.4 | 21.2 | |
| Repo home, cold cache | 2125 | 2357 | 2394 | 2240 | |
| Review page, cold cache | 261 | 291 | 375 | 355 | |
| Push a review, cold cache | 616 | 577 | 618 | 573 | |

One run each is noisy, so the clone was timed again on its own, in
production's git image (2.39.5) on a copy of the fixture's cache: `git
clone --no-local` through upload-pack, the two kinds of cache taking
turns, three rounds.

| Cache | No bitmap | Bitmap |
|---|---|---|
| Compacted | 1309 to 1418 | 1686 to 1750 |
| As the fixture builds it | 1315 to 1417 | 1701 to 1747 |

1. **A bitmap adds about 350 ms to a clone, in either shape.** Counting
   the objects was not the cost: with the commit-graph, upload-pack's
   pack-objects enumerates them in about 50 ms without a bitmap and 30
   with one. The time is in preparing and writing the pack (0.98 s
   without, 1.34 s with, in git's trace). Writing the bitmap with its
   name-hash cache did no better, and neither did turning off pack
   reuse.
2. **A fetch pays a few ms for loading the bitmap.** A one-commit fetch's
   pack-objects took 3 to 4 ms without it and 9 to 14 with it; one with
   500 haves took the same both ways. In the runs above fetches are
   within the noise.
3. **Pushes and lands do not use bitmaps.** Their rows move with the
   machine, not with the bitmap.
4. **Compaction is what closes the gap.** The warm clone went from 2075
   to 1200 ms once the 15 packs were one, against 1048 with the storage
   off (a fresh sandbox, the fixture packed by `--gc`): with many packs,
   pack-objects spends 0.8 s searching for deltas between objects stored
   in different packs, and with one base pack it reuses what is stored.
   Production compacts (C1); the fixture is built a pack at a time and
   is never older than the hour compaction waits for, so the perf runs
   see the uncompacted shape unless `gsadmin storage maintain` runs
   after the fixture is an hour old.

So the gated item stays unbuilt. Git 2.44's multi-pack reuse and 2.42's
boundary traversal change how bitmaps behave and could change this
answer, so it is worth measuring again after a git upgrade.

### Lands

P1 takes 2 server starts out of a land (about 120 ms on the laptop), P3
takes 4 round trips, P4 one bucket latency and P5 one round trip. Two
more, small:

- **L1: no read view in the land handler.** Its only use is a handle
  key. 1 round trip.
- **L2: the fetch after a land** gets P7: 3 round trips.

That takes the core's own round trips in a land from 20 to about 11,
and most of the +186 ms measured with no delay. With the land's own
part at 484 ms off, the 20% budget is 97 ms, which should hold. Measure
on Linux to confirm.

Not in this plan:

- **Building the land outside the lease.** The plan, the facts, the
  squash and the restack could run from a read view, with the lease only
  for the base's compare-and-swap and the commit. It shortens the lease
  hold, which matters for contention, not for a land's own time.
- **The GitHub steps outside the lease.** They are three quarters of a
  land in production, on and off alike. Moving them out would make
  lands faster than today, but it changes how a land and its journal
  meet the mirror, so it is a project of its own.

#### As built (2026-11-12)

- **L1 (R2825).** `Review` under the core opens no read view: it names
  the cache folder (`repolock.Dir`, a new `Keeper` method that makes and
  syncs nothing) and opens the review data handle there. This is every
  `Review` under the core, not only the land handler's, and a deleted
  repo's review now reads; the app's repo lookup refuses such a repo
  first.
- **L2 (R2826).** Nothing to build beyond P7. A test pins a fetch right
  after a write on the same server at one state read a request. A push
  stands in for the land there: the tests' app takes the write on every
  `BranchesMoved`, and a land publishes its moves while it holds the
  write.

### The first request on an empty cache

| # | Fix | Why | Size |
|---|---|---|---|
| C1 | Compaction's first run comes 5 minutes after ready, then hourly | Frequent deploys keep processes under an hour, so compaction never runs and packs pile up. It holds the lease only for its swap, so it cannot hold up pushes | A few lines |
| C2 | The fill downloads a pack and its index together, keeps as many idle connections as fills can use at once, and hashes a pack while it downloads | One latency per pack instead of two, no new TLS handshakes from one fill to the next, no second read of each file | About 40 lines |
| C3 | A cache's refs stay packed: a cold fill writes them as one `packed-refs` file, and a warm cache that has gathered loose refs runs `git pack-refs --all` | About 11,000 loose files for GitStack's repo, which every git command that walks the refs reads: 140 to 300 ms a walk on Linux against 10 packed ([results](#results-of-measurements-1-and-2-2026-11-11)) | About 60 lines for the fill, about 30 for the packing |
| C4 | Warm after boot: the catch-up job's first pass starts at ready, most recently active repos first, 4 at a time | The pass already fills every cache; this makes it the warm-up, in an order that serves people first | About 40 lines in `catchupjob.go` |

C3 has two parts. A cold fill (a cache just made, with no refs yet)
writes `packed-refs` itself: in a cold cache nothing runs git before
the first sync ends (the sync lock), so writing the file under
`packed-refs.lock` and renaming it is enough. The header claims
`sorted` (bytewise order) and no `peeled`. The state file is still
written last, so a fill that dies partway still reads as cold. Writing
the file by hand is for a cold cache only: a cache that already has
refs (a dirty one, one past the tombstone horizon, or any warm one) has
loose refs, and a loose ref hides the packed one, so a hand-written
`packed-refs` there would serve stale values.

A warm cache gets its loose refs packed by git instead: `git pack-refs
--all` run through gitcmd, a housekeeping command that never runs the
reference-transaction hook (`housekeepingCommands` in
`internal/gitcmd/run.go`; `TestHousekeepingChangesNoRow` in
`repocache/commitstep_test.go` shows it changes no ref row). An
`update-ref` of a packed ref and `pack-refs` both take
`packed-refs.lock`, and git fails on a held lock rather than waits, and
a reader can miss a ref while its loose file is pruned, so it runs only
on an idle cache: under its syncMu, with no request using it and no
write holding it. Every push writes its pins and manifest as loose
refs, so a warm cache gathers them again after its fill.

**As built (2026-11-12).** A cold fill with no refs writes
`packed-refs` itself (`writePackedRefs`); one that finds refs a dead
fill left applies the difference and runs `pack-refs`. EvictJob's pass,
every 5 minutes and at start, already walks every cache to measure it;
it now also counts the files under `refs/`, and after the pass packs
each idle cache with 100 or more (`packIdle`, `repocache/packrefs.go`).
A busy cache is skipped (`TryLock` on its syncMu, then the in-use
count), so no read or write waits on the packing, and the next pass
tries again. Not from compaction or a sync: a sync can run while other
reads run git in the cache. On Linux with production's git, writing
11,000 refs loose took 6.0 s and a walk of them 650 ms; packed, a walk
took 99 ms, and packing a few new loose refs into the packed file 6 ms.

Remeasured on the fixture on Linux under the core with C3 in
(2026-11-12, `mage sandbox perf --linux --repo fixture`), against the
results above (server ms, no delay and delayed; storage off from the
earlier run, since C3 changes nothing there):

| Action | Off | Core before C3 | Core with C3 |
|---|---|---|---|
| Push a review | 384 / 514 | 2938 / 3045 | 719 / 1263 |
| Its two advertises | 174 | 1270 | 159 / 199 |
| Land | 41 / 115 | 205 / 481 | 161 / 407 |
| Warm clone | 886 | 1742 | 1584 / 1311 |
| Repo home | 1069 | 2431 | 883 / 949 |
| History page | 305 | 1330 | 272 / 288 |
| Cold fill (in a cold read) | | 2.4 to 2.7 s | 0.50 to 0.52 s |

The push's gap on the fixture drops from about +2.5 s to +335 ms with
no delay and +749 ms delayed, close to the small repo's (+207 and
+551). The advertises, the repo home and the history page are now at
or under off. What is left of the push's gap is the commit step (190
to 473 ms for 3 steps) and the lease held across the push, which P1 to
P7 address. The warm clone is still about 1.5 to 1.8 times off, so the
commit-graph gate stands.

C4 orders and parallelizes the pass. It does not skip idle repos: the
clean marks live in the process, so a skipped repo would be filled by
the next pass a minute later anyway, and the hourly full look refills
every evicted cache. If refilling idle repos every hour turns out to
cost too much, keep the clean mark (repo, version, time) in Postgres,
so a new process skips a repo unchanged since a look within the hour.
Either way the catch-up job's rules from R2700 keep holding: passes
never overlap, and a repo is marked only when it was settled before and
after the look.

C4 also counts cold fills in `server_health` (`storage_cache_cold_fills`,
beside the eviction counters), so the signals in [when the repos outgrow
one disk](#when-the-repos-outgrow-one-disk) can be read.

With C4 most requests never meet an empty cache: only the first minute
after a deploy, and a repo the eviction dropped. Once there is no volume
(step 7), Railway can run the new deployment beside the old one, and the
ready gate waits for every repo to fill while the old one still serves.
Production's live packs are 329 MB in all (54 packs, measured
2026-11-11), so that is seconds. Then a deploy has no cold requests at
all. When the repos no longer fit one cache, the gate waits for the
recently active ones instead.

**As built (2026-11-13, R2835 to R2837).**

- **C1.** `jobs.Job` takes a `First` wait in place of the first
  interval, and compaction's job sets it to 5 minutes
  (`repocache.CompactFirst`). The shadow's compaction, which today's
  production runs, moves to the same timing.
- **C2.** `fetchPack` downloads the .pack and the .idx at once and
  hashes the pack as it streams to disk (`packHash`), so a pack waits
  one round trip to the bucket and its bytes are read once. A .pack that
  fails stops its .idx; a .idx that fails lets the .pack finish, so
  when a cut ends both, the answer is still the .pack's short download,
  not a damaged index. The S3 client keeps 64 idle connections, as many
  as 4 fills of 8 packs open, where Go's default keeps 2. The shadow's
  copies and checks download through the same code.
- **C4.** The catch-up job's first pass runs at ready, and each pass
  looks at 4 repos at once, the most recently written first: the core's
  backend lists live repos by their newest pack, whose name ends in the
  upload's ULID (`refstore.Store.RecentlyWritten`, through
  `repolock.RecentlyWritten`). A compaction's pack counts as a write.
  On the volume the pass keeps the registry's order and fills nothing.
  `server_health` counts cold fills since (Joel's go, 2026-11-13):
  `storage_cache_cold_fills_*` for every cache filled from nothing, the
  warm-up's included, and `storage_cache_request_cold_fills_*` for the
  ones a request ran rather than a background job (a job's pass carries
  its name in its context, `jobs.InJob`). The second should stay 0 after
  a deploy. A request that waits behind a job's fill of the same cache is
  not counted. Both report under the core only, like the other
  `storage_cache_*` properties.

Measured on the fixture on Linux under the core (2026-11-13, `mage
sandbox perf --linux --repo fixture`), server ms with no delay and
delayed, against the same harness run at R2835 (C1 alone) the same
day. The "cold cache" actions restart the server, with its caches
emptied, before each request:

| Action | R2835 | C1, C2 and C4 |
|---|---|---|
| Clone, cold cache | 1699 / 2843 (336 bucket calls) | 1665 / 1859 (none) |
| Repo home, cold cache | 1816 / 3113 | 1623 / 2073 |
| Push a review | 440 / 790 | 413 / 763 |
| Land | 99 / 273 | 91 / 249 |
| Warm clone | 1502 / 1526 | 1470 / 1531 |

With the stack, a request after a restart finds its cache already
filled by the warm-up pass, and makes no bucket call. The warm clone is
1.5 s at both points, so the stack does not change it; the earlier run
today measured 1.25 s on a fixture built before this one, and the
difference is not explained yet.

Gated on the fixture and measurement 3:

- **A commit-graph after each fill**, written in the cache in the
  background, if a warm clone of a big repo is slower than off. It is
  local and cheap. Built (R2833,
  [as built](#the-commit-steps-walks-and-the-commit-graph-2026-11-13)).
- **Bitmaps** for compaction's base pack, uploaded beside it, if a
  commit-graph is not enough. Measured as a multi-pack-index bitmap in
  each cache and not built: on git 2.39 it makes the fixture's warm
  clone about 350 ms slower, and compaction closes most of the gap
  ([results](#bitmaps-for-the-caches-2026-11-13)).
- **Ranged parallel GETs** for packs over about 32 MB, if one stream
  from Tigris is slow.

**The goal** (Joel, 2026-11-11): no request waits on a cold fill after a
deploy. A fixed time for a cold request ("1.5 s for up to 120 packs",
then 1 s for up to 50 MB) was turned down: a person should not meet a
cold fill at all while the repos fit the cache. The cold request that
remains is the first touch of an idle repo the eviction dropped; its
budget is set when the scale steps below are built, from the bucket
throughput measurement 3 finds.

### When the repos outgrow one disk

Every server holding every repo stops working at scale. The cache is
disposable, so each answer below changes where copies sit, never the
truth (packs in the bucket, refs in Postgres). Each waits for its
signal; none is needed at today's size.

1. **A bigger cache disk.** The cheapest step, and it lasts: at
   production's median repo (488 kB), 100 GB holds about 200,000 repos.
   Signal: `storage_cache_used_pct` near 100 with
   `storage_cache_evictions_delta` and `storage_cache_cold_fills` rising.
2. **Each repo's requests to one server, by repo id.** The servers'
   caches then add up instead of each holding every repo, and space
   grows with the number of servers (known limits 3 and 4 in the
   [cloud storage design](2026-10-17-cloud-storage.md#known-limits-and-the-plan-for-each)).
   Railway spreads requests across replicas at random, so this needs a
   small router in front, or a server forwarding a git request to the
   repo's owner over the private network. Signal: one server's disk
   cannot hold the active repos, or more than one server runs.
3. **Reads without the whole repo on disk** (the cloud storage design's
   [large repos](2026-10-17-cloud-storage.md#large-repos)). Page and
   agent reads fetch single objects from the bucket by byte range, with
   each pack's index in memory; clones start from a snapshot in the
   bucket (git's bundle-uri). Then only repos being pushed to or landed
   need a local copy, and an idle repo's first read does not wait on a
   fill. Signal: big repos, or cold fills of idle repos over their
   budget after 1 and 2.

### Not doing

- **Uploading receive-pack's own pack** (known limit 2). A typical push
  is under git's unpack limit, so there is no client pack to upload, and
  packing a few loose objects is cheap. It is a large change for a
  saving the measurements do not show.
- **Small packs in Postgres instead of the bucket.** It would take a
  typical push's puts away, but it touches the fill, compaction, the
  sweep, tombstones, the integrity checks, purge and the shadow, and
  splits where objects live. After P4 a push makes two puts, and P8
  covers the person's wait if those are slow.
- **One push instead of two for a new review.** The carve could run
  inside the push's write, the way `CommitFiles` with a new review does,
  saving one push's 3 requests and 2 lease cycles. It changes the push
  protocol between gs and the server. Revisit only if pushes are still
  over budget after P1 to P8.
- **Redis or a cache tier.** git's programs read packs from files on
  local disk, so Redis would only replace the bucket as the place a
  server downloads from; every server still copies the repo to its disk,
  and self-hosters get one more service to run. Revisit only if
  measurement 3 finds the bucket slow from Railway.
- **A persistent cache disk, for now.** A disk used only as a cache, so
  a restart keeps its caches, is one of the cloud storage design's
  options for known limit 3. Warming at boot covers today's 329 MB, so
  it stays an option, not a step.

### Order of work

1. The three measurements. Measurement 3's read command on production
   needs Joel's go. 1 and 2 are done
   ([results](#results-of-measurements-1-and-2-2026-11-11)).
2. C3, the caches' refs kept packed: a stack of its own, first, since
   on production's shape it is most of the push's gap. Remeasured on
   the fixture on Linux after it.
3. P1 to P7 and L1, L2: one stack, remeasured on Linux after it.
4. C1, C2 and C4: one stack. Built 2026-11-13 (R2835 to R2837).
5. Remeasure on Linux, on the fixture, at production's bucket latency.
   Decide P8 and the gated items from what is left. Done 2026-11-13
   ([results](#results-of-measurement-3-puts-and-the-remeasure-2026-11-13)):
   P8 and bitmaps next. P8 is built (R2846 and R2847) and reaches people
   with the next gs release. Bitmaps were measured and not built
   ([results](#bitmaps-for-the-caches-2026-11-13)).
6. 2026-11-14: Joel accepted the push and land budgets as they stand
   for the flip; they are iterated on after it.
7. The scale steps, each on its signal.

## The query budgets on the core (2026-11-16)

`TestQueryBudgets` (`httpapi`) and `TestQueryBudgetsPush`
(`hooks/socket`) ran on the volume until now: their budgets were
measured there, and on the storage core every request also counts the
truth's own queries, the repo's refs and packs in Postgres. Production
runs only the core, so both tests moved onto it (the httpapi test on its
own per-test core, `repocachetest.Root`; the push through a real write
of a test core, with receive-pack's ref transaction going through the
commit step). Joel decided (2026-11-16) to remove the one repeated query
the move exposed first, then set every budget to the core's measured
count, once. From here the budgets may only go down again.

**The repeated query.** A cache that syncs in full whatever the truth's
version (a cold cache, one marked dirty or stale) read the repo's
`repo_state` row twice: once for the check of whether the cache is
current, then again as the first read of the snapshot it syncs from.
Only the snapshot's read can be used (the version, packs and refs must
come from one moment), and such a cache cannot be current, so it now
opens the snapshot at once and takes the snapshot's read as the check
(`repocache` `syncLocked`). A cold fill costs 5 queries, not 6; a cache
that is only behind still makes both reads, since only the check can
say it is behind. `TestAFullSyncReadsTheStateOnce` pins it.

**The new budgets.** Postgres queries, memo only and with the entity
cache under the memo, as the tests count them:

| Step | Before (volume) | Now (core) | What the core adds |
|---|---|---|---|
| Review read, first | 14, 14 | 19, 19 | +5: the repo's cache filled from one snapshot (begin, `repo_state`, `repo_packs`, `repo_refs`, rollback) |
| Review read | 10, 5 | 11, 6 | +1: the request's check that the cache is current (`repo_state`) |
| Review page | 13, 8 | 14, 9 | +1, the same |
| Review page, site admin | 17, 10 | 18, 11 | +1, the same |
| Repo home | 16, 9 | 17, 10 | +1, the same |
| Review read, warm | 10, 5 | 11, 6 | +1, the same |
| Review page, warm | 13, 6 | 14, 7 | +1, the same |
| Repo home, warm | 14, 7 | 15, 8 | +1, the same |
| Land | 22, 18 | 29, 25 | +7: the write lease taken and given back (2), the pack's upload record (1), the ref commit (4: begin and fence, the refs' current values, the writes, commit) |
| `hook.pre_receive` | 9 (cold 9, warm 6) | 10 (cold 10, warm 7) | +1: the pushed refs' old values compared with the truth's rows (`repo_refs`) |
| `hook.post_receive` | 15 (cold 14, warm 14) | 18 (cold 17, warm 17) | +4: the push's pending-push row deleted under the lease (begin, the lease's `repo_state` row, the delete, commit); -1: the push's meter write runs once the push's write ends, outside the hook |

How the counts were taken:

- The first review read was 20 on the core before the fix, 19 after.
- The httpapi fixture copies its repo into the test's truth before the
  first counted request (`repolock.Exists`): that copy stands in for
  the pushes that made the repo, which the volume never counted either.
  The first read still finds the cache cold, so it counts the fill.
- The hooks count only their own queries, as production's hook spans
  do: the lease, the pack upload and the ref commit of a push are
  receive-pack's, outside them.

Two of the rises could come down later, each a change of its own:

- **Post-receive's delete of the pending-push row** is a transaction of
  four round trips (`refstore.DeletePendingPushes`). One statement that
  checks the lease and deletes the row would make it one, as
  `SetDefaultBranch` already does for its update.
- **The ref commit's read of the refs' current values**
  (`pendingUpdates`) is a round trip of its own between the fence and
  the writes. It does not depend on the fence's answer, so it could go
  in the first batch with the fence, one fewer for every push and land.

**The repo home's rise (2026-12-05).** The fixture's one-LGTM rule was
`min_lgtms = 1` in `policy.toml` until the gate keys of that file
retired. It is a `policy.star` now, and a script's input names the
review's author and pushers (`r.author`, `r.authors`), which the old
rule never read. The review read and page answer them from the users
the request already read (`aggregate.Deps.resolveUser`), so they keep
their budgets; the repo home reads them in one query
(`loadDashboardUsers`, which now names the pushers too), +1 memo only:
17 to 18, and 15 to 16 warm. The entity cache serves that read, so the
counts with it are unchanged.

### Pages over many repos

The dashboard and the top bar's queue count read every repo the viewer
works in (`gitserver.RepoFacts`, one batch), and on the core each repo's
first read of a request checked its cache with a `repo_state` read of
its own: one query a repo. The request memo already made a request's
later reads of a repo share that check, so the cost was one query for
each repo, not one for each read. `TestDashboardQueriesPerRepo`
(`ui/server`), which pins the same count for 2 repos and for 6, stayed
on the volume for that reason.

Now `RepoFacts` primes the reads first (`repolock.Prime`, the core's
`Manager.Prime`): one read of every repo's state (`refstore.States`,
`WHERE repo_id = ANY($1)`), each state kept on its repo's cache as an
admission's is (`noteAdmitted`), and each repo's first read of the
request takes it in place of its own read. The freshness rule holds as
it did for an admission:

- A read takes a primed state only when the state's read began no
  earlier than the read arrived. A request's reads arrive when the
  request began, so a state primed during the request serves them, and
  a write committed before the request began is seen. Outside a request
  (no request memo, or more than 5 seconds into one) Prime reads
  nothing, since no read could take what it read.
- A primed state only decides whether a cache is current: a cache that
  is behind, dirty or stale still syncs from a snapshot of its own, as
  before.
  A repo the truth has no row for gets no state and its read refuses it
  as before; a deleted repo's state says so and its read refuses it.
- Writes are unchanged: a write's sync takes its lease's state, and a
  read on the server holding the repo's write is served by the write's
  cache, primed or not.
- Prime skips the repos this server has no cache of (their fill's
  snapshot reads the state anyway) and those a sync already checked
  during the request, and reads nothing when at most one repo is left,
  so a page over one repo costs what it did. `TestQueryBudgets`'s
  counts did not move.

Measured with `TestDashboardQueriesPerRepo` on the core, the queries on
the app's tables and the core's (review data's are 4 and 3 throughout),
cold facts:

| Request | Before, 2 repos | Before, 6 repos | Now, 2 and 6 repos |
|---|---|---|---|
| `/-/nav/queue/count` | 13 | 17 | 12 |
| Dashboard | 22 | 26 | 21 |

The test's requests now carry a request memo, as every page's does in
production (`httpapi`'s `telemetryMW` starts it); without one, each of
the dashboard's two `RepoFacts` batches checked every repo again (24
against 32). `TestARequestsPrimeChecksManyReposInOneRead` (`repocache`)
pins one round trip for a request's reads of three current caches.

## The ready line's queries (2026-12-05)

The ready line (docs/design/2026-12-05-policy-star-checks.md, The ready
line) is a row per stack in `stack_ready_lines`, and three core flows
read or write it. Each rise is the line's own query; none is a repeat.

| Step | Was | Now | Why |
|---|---|---|---|
| Review read (first, steady, warm), review pages | n, m | n+1, m+1 | the review's stack's line, which says whether it is ready (`ReadyLine`) |
| Repo home (cold) | 17, 10 | 18, 11 | the repo's lines, one read for every stack listed (`ReadyLines`) |
| Land | 29, 25 | 31, 27 | the land request raises the line to what it lands: the line's read and its write |

The warm repo home still measures 15, 8, its old budget. The dashboard and the queue count read every repo's
lines in the batch they already make (`ReadyLinesOf`), so pages over
many repos pay one query, not one a repo. The entity cache does not hold
the line: it moves with every `gs stack ready`, and a stale line would
show a draft on someone else's dashboard.

## Rerunning the baseline

Run with `posthog-cli api call execute-sql` (outside the agent
sandbox). The first query is the routes table; change the timestamp to
move the window. The request span's `gs.*` attributes give the counts,
so no join over child spans is needed; they are empty before
2026-10-24 14:46 UTC. The 2026-10-24 baseline joined the `db.` child
spans instead, since the attributes did not exist yet. `gs.db.count`
counts the app stores' queries only from 2026-11-01 17:34 UTC (stack 1
of the app table move), so a window for the total columns starts after
it. From the deploy that moves the app tables to Postgres (stack 3 of
[that plan](2026-10-30-app-tables-to-postgres.md#stack-3-as-built)), the
app queries are `pg.<Name>` spans counted in `gs.pg.count` beside review
data's, and `gs.db.count` is empty: the total columns stay right across
the switch, and the query by name below reads both prefixes.

```sql
SELECT r.name AS route, count() AS n,
  round(quantile(0.5)(r.duration_nano)/1e6,1) AS p50,
  round(quantile(0.95)(r.duration_nano)/1e6,1) AS p95,
  round(quantile(0.5)(toFloatOrNull(toString(r.attributes['gs.pg.count']))),0) AS pg_p50,
  max(toFloatOrNull(toString(r.attributes['gs.pg.count']))) AS pg_max,
  countIf(toFloatOrNull(toString(r.attributes['gs.pg.count'])) > 20) AS pg_over_20,
  round(quantile(0.5)(toFloatOrNull(toString(r.attributes['gs.db.count']))),0) AS db_p50,
  max(toFloatOrNull(toString(r.attributes['gs.db.count']))) AS db_max,
  round(quantile(0.5)(coalesce(toFloatOrNull(toString(r.attributes['gs.pg.count'])),0)
    + coalesce(toFloatOrNull(toString(r.attributes['gs.db.count'])),0)),0) AS total_p50,
  round(quantile(0.95)(coalesce(toFloatOrNull(toString(r.attributes['gs.pg.count'])),0)
    + coalesce(toFloatOrNull(toString(r.attributes['gs.db.count'])),0)),0) AS total_p95,
  max(coalesce(toFloatOrNull(toString(r.attributes['gs.pg.count'])),0)
    + coalesce(toFloatOrNull(toString(r.attributes['gs.db.count'])),0)) AS total_max,
  countIf(coalesce(toFloatOrNull(toString(r.attributes['gs.pg.count'])),0)
    + coalesce(toFloatOrNull(toString(r.attributes['gs.db.count'])),0) > 20) AS total_over_20,
  round(quantile(0.5)(toFloatOrNull(toString(r.attributes['gs.git.count']))),0) AS git_p50,
  max(toFloatOrNull(toString(r.attributes['gs.git.count']))) AS git_max,
  round(quantile(0.95)(toFloatOrNull(toString(r.attributes['gs.pg.ms']))
    + toFloatOrNull(toString(r.attributes['gs.db.ms']))),1) AS dbtime_p95
FROM posthog.trace_spans AS r
WHERE r.is_root_span AND r.kind = 1
  AND r.timestamp > toDateTime('2026-10-24 02:30:00')
  AND toString(r.attributes['http.response.status_code']) IN ('200', '202')
GROUP BY route ORDER BY n DESC
```

The land steps, the hooks and the push preparation are child spans; the
same shape over them, without the root span filter:

```sql
SELECT name, count() AS n,
  round(quantile(0.5)(duration_nano)/1e6,1) AS p50,
  round(quantile(0.95)(duration_nano)/1e6,1) AS p95,
  round(sum(duration_nano)/1e9,1) AS total_s,
  round(quantile(0.5)(toFloatOrNull(toString(attributes['gs.pg.count']))),0) AS pg_p50,
  max(toFloatOrNull(toString(attributes['gs.pg.count']))) AS pg_max
FROM posthog.trace_spans
WHERE timestamp > toDateTime('2026-10-24 14:46:00')
  AND (startsWith(name, 'land.') OR startsWith(name, 'hook.')
    OR name IN ('gitserver.Land', 'gitserver.PreparePush', 'gitserver.RepoFacts'))
GROUP BY name ORDER BY name
```

The Postgres round trip is `review_pg_rtt_ms` on the `server_health`
events, one a minute (`quantile(0.5)(toFloat(properties.review_pg_rtt_ms))`
over `events WHERE event = 'server_health'`; -1 is a failed reading).
Restarts show as `uptime_seconds` of 60 on that event, and `gh run list
--workflow deploy` names the commit each deploy shipped. A ref
advertisement is before a push when its trace has a
`gitserver.PreparePush` span (`r.trace_id IN (SELECT trace_id ...)`).

Which queries one route makes, by name (the 2026-11-01 retake's
[causes](#where-the-queries-come-from) came from this; divide the calls
by the route's requests). Set the route name exactly as the routes
table prints it:

```sql
SELECT c.name AS name, count() AS calls, count(DISTINCT c.trace_id) AS traces
FROM posthog.trace_spans AS c
WHERE c.timestamp > toDateTime('2026-11-01 17:41:00')
  AND (startsWith(c.name, 'db.') OR startsWith(c.name, 'pg.'))
  AND c.trace_id IN (SELECT r.trace_id FROM posthog.trace_spans AS r
    WHERE r.is_root_span AND r.kind = 1
      AND r.timestamp > toDateTime('2026-11-01 17:41:00')
      AND r.name = 'GET /-/nav/queue/count'
      AND toString(r.attributes['http.response.status_code']) IN ('200', '202'))
GROUP BY name ORDER BY calls DESC
```

A hook's queries are the `db.` and `pg.` spans whose `parent_span_id` is
the hook span's `span_id`.
