# Contribution chart

A GitHub-style chart of a user's daily activity on their profile page: one
square per day, coloured by how much they did. The server keeps one row per
user, day and repo; the chart island (`ui/widgets/contribution-chart`) draws
it and works out gold days, streaks and patterns from the raw counts.

## What counts

One day's count is pushes + reviews landed + approvals given. Each kind is
stored apart so the island can weigh them and show them separately.

| Kind | Credited to | Unit |
| --- | --- | --- |
| push | the pusher | +1 per accepted push to any branch of a repo |
| land | the review author, not the lander | per land operation, grouped by author |
| approval | the approver | +1 per `lgtm_given` op |

- **Push.** Every accepted push through the post-receive hook counts once,
  however many reviews it carried, as the sync meter counts it. Writes the
  server makes itself (land and rebase patchsets, `PushedByULID "server"`,
  `BranchPushID server-land-*` / `server-rebase-*`) never pass through the
  hook, so they never count. A push with no authenticated pusher does not
  count.
- **Land.** Automerge lands as the stack's author already, and a lander who
  lands someone else's stack should not take their credit. Per land
  operation, each author gets `lands += <their reviews in it>`,
  `stacks += 1`, and `deep_stacks += 1` when that count is 6 or more.
- **Approval.** A withdrawal does not take one back: the approval happened.

No time of day is stored. A late-night pattern was ruled out.

## Days and time zones

A day is the owner's local calendar date, fixed when the row is written:
the event's instant is converted with the owner's zone at that moment and
stored as `YYYY-MM-DD`. Rows are never re-bucketed, so a user who moves
keeps the days they saw.

The zone is inferred, never asked. `users.time_zone` holds an IANA name, ""
meaning UTC. The chart island sends the browser's zone when the owner views
their own chart and it differs from the stored one
(`POST /api/v1/me/time-zone`, `{"timeZone":"America/New_York"}`, validated
with `time.LoadLocation`, 204 on success). There is no settings UI.

## Data model

```sql
CREATE TABLE user_activity_days (
    user_ulid   TEXT NOT NULL REFERENCES users (ulid) ON DELETE CASCADE,
    day         TEXT NOT NULL,  -- 'YYYY-MM-DD', the owner's local date
    repo_id     TEXT NOT NULL,  -- repos.id, stable across renames
    pushes      INTEGER NOT NULL DEFAULT 0,
    lands       INTEGER NOT NULL DEFAULT 0,
    approvals   INTEGER NOT NULL DEFAULT 0,
    stacks      INTEGER NOT NULL DEFAULT 0,
    deep_stacks INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (user_ulid, day, repo_id)
) WITHOUT ROWID;
```

- Keyed by the repo's stable id (migration 00033), so a rename keeps its
  rows. A deleted repo's rows stay and are dropped at read time.
- Deleting a user deletes their rows through the foreign key.
- WITHOUT ROWID: the table is all key plus five small integers, read by a
  primary-key prefix range, so clustering on the key makes the read one
  contiguous scan.

## Privacy

A user's activity spans repos in other namespaces, some private. The chart
sums only the repos the viewer can read (`authz.CanRead`). The owner sees
everything they can still read; an anonymous visitor sees public repos only.

## Performance

- **Write.** One SQLite upsert per event (`INSERT ... ON CONFLICT DO UPDATE
  SET pushes = pushes + excluded.pushes, ...`), after the push, land or
  approval succeeded, on the app side: pushes from the hook's
  `BranchesMoved` event in `gitcallbacks`, lands in `httpapi.afterLand`
  (the git side's land result names each landed review's author), approvals
  in the submit handler. No git reads. Errors are logged and swallowed: the
  chart never fails a push, land or approval. User zones are cached in
  memory (`activity.Recorder`, shared by the hook and HTTP nodes) and
  dropped when the endpoint changes one; the cache also expires entries
  after ten minutes so another instance's change is picked up.
- **Read.** The profile render runs one query (`user_ulid = ? AND day >=
  today - 5 years`, a primary-key range), checks each distinct repo id once against
  `CanRead` using the repo list the page already loaded, and fills one array.
  No git reads, no per-day queries. `BenchmarkBuildChart` covers five years
  of four repos.

## Page contract

Mounted on the owner's dashboard (above the Repositories | Reviews grid) and
on another user's home (above the repo list). Org homes and the demo
namespace have no chart. The mount is
`@components.WidgetMount("contribution-chart", "contribution-chart", src, props)`
with a skeleton card of the chart's height as its child, rendered only when
the vite manifest has the island.

```json
{
  "handle": "alice",
  "self": true,
  "start": "2025-10-12",
  "today": "2026-10-12",
  "joined": "2026-05-22",
  "days": [[1, 0, 2, 0, 0, 3], ...],
  "mode": "activity",
  "timeZone": "America/New_York",
  "timeZoneURL": "/api/v1/me/time-zone"
}
```

- `start` is a Sunday: the Sunday on or before the earliest of `joined`,
  `today - 364 days` and the owner's first commit day in a readable repo,
  but never before `today - 5 years`.
- `today` and `joined` are in the owner's zone.
- `days[i]` is `[pushes, lands, approvals, stacks, deepStacks, commits]`
  for `start + i`, through `today`, summed over the repos the viewer can
  read (commits: see Commits mode).
- `mode` is what the chart opens on, `activity` or `commits`: the owner's
  setting, the same for every viewer (see Commits mode).
- `timeZoneURL` is set only when the viewer is the owner.

## Gold days

A day is gold when it reaches max(p95, p75 + 1) of the active days in the
365 days up to it, in its mode's count, and at least a floor: 10
contributions in Activity mode, 6 commits in Commits mode.

A new history warms up first, since early on each ramping day would beat
a thin, low baseline. The warm-up ends on the first day E with 60 active
days in the 365 days up to it and 90 calendar days since the first active
day. Nothing is gold before E (and nothing at all if E never comes). At E
the whole warm-up, from the first active day through E, is judged at
once: each of its days against all of its active days, so the best early
days turn gold and a ramp-up does not gild every day that beat the days
before it. After E each day is judged against its trailing year. A gold
day stays gold; a warm-up day's is decided once, at E.

The constants live in `model.ts` (`GOLD_MIN_ACTIVE`, `GOLD_MIN_SPAN`,
`GOLD_FLOOR`).

## Backfill

`gsadmin activity backfill [--user <handle>] --before <YYYY-MM-DD>`
rebuilds rows from git history for days strictly before the cutoff: lands
from review records (author, `LandedAt`, `LandID`; records from before
`LandID` are grouped as the history page groups them), review pushes from
patchsets (pusher, time, deduped by `BranchPushID`, server writes skipped),
and approvals from `lgtm_given` ops. It uses each user's current zone. For
those days it replaces the rows wholesale, so a rerun produces the same
rows, and it never touches days on or after the cutoff, which the live
writers own. Pushes of branches with no review left no record and cannot be
recovered.

## Commits mode

The chart has a second mode, Commits, that counts commits the way
GitHub's chart does, so the history of an imported repo shows up. The
viewer toggles Activity | Commits. The two are never added together: a
push already carries its commits, so a sum would count the same work
twice.

### What counts

A commit counts once, for its author, on its author date, when:

- it is reachable from the tip of the repo's default branch (the
  registry's base branch);
- it has one parent or none (merges are skipped, as `git log
  --no-merges` skips them);
- a land record or its author email ties it to a user (below).

Commits on other branches count only once they reach the default
branch. The day is the author date's local date in the credited user's
stored zone (`users.time_zone`, "" meaning UTC), like activity. For a
land commit the author date is the land time.

### Whose commit it is

Land records come first. The server writes land commits, and their git
author is the lander when they post as themself (`post_as_self`, with
GitHub linked), else the server's land identity. Git history keeps that
authorship; the index instead credits a commit a land record names to
the landed review's author, the way GitHub credits a squash merge to the
pull request's author:

- **Squash land.** The review's `landed_commit_sha` counts once for its
  author.
- **Rebase land.** The land wrote one commit per commit of the review's
  landed patchset, and records only the top one. That commit and the
  ones below it on its first-parent line, as many as the patchset had,
  count for the author. A rebase that needed no rewrite lands the
  review's own commits, which count the same way.
- **Merge land.** The land wrote only the merge commit, which is never
  counted. The review's own commits reach the branch unchanged and go by
  their author email.
- Reviews synced from a GitHub pull request were merged on GitHub; their
  commits go by email too.

A walk reads the repo's landed review records once, through the git
side's `ListReviews`, and only when it finds a new commit. Every other
commit (imported history, a direct push, a merge on GitHub) is credited
by its author email. A user's commit emails are:

- `users.email`, when set;
- the user's other verified emails (`user_emails`): every email GitHub
  reported as verified at their last sign-in, so a work email that is not
  the account email still counts;
- for a GitHub-linked user (`github_id` != 0), the two GitHub noreply
  forms, `<github_id>+<login>@users.noreply.github.com` and
  `<login>@users.noreply.github.com`, where login is the stored GitHub
  login, or the handle when none is stored (the handle is the GitHub
  login at signup).

Matching ignores case. An `<id>+<anything>@users.noreply.github.com`
email matches on the id alone, so a user who renamed on GitHub keeps
their old commits. An email no user claims, or one two users claim,
counts for nobody. `activity.Directory` is the one place this lives.

### Index

Commits are counted when the default branch moves, never at read time.

```sql
ALTER TABLE user_activity_days ADD COLUMN commits INTEGER NOT NULL DEFAULT 0;

CREATE TABLE repo_commit_index (
    repo_id    TEXT PRIMARY KEY,  -- repos.id
    branch     TEXT NOT NULL,     -- the default branch the walk followed
    tip        TEXT NOT NULL,     -- the last tip whose commits are counted
    indexed_at TEXT NOT NULL
);
```

- **Triggers.** Every `BranchesMoved` event that moves the default
  branch (a push, land, restack, repair, or a land's catch-up pull),
  every GitHub pull that moves it (the push webhook, the reconcile poll,
  `gs repo pull-github`), and every import kick the repo's indexer. An
  hourly sweep over all repos is the backstop for anything else that
  moves a branch (the demo seed, a default-branch change, a kick lost to
  a restart). A kick only queues the repo: one background job drains the
  queue, so a push or land never waits for it, and one repo is indexed
  at a time, which is what SQLite's single writer wants anyway.
- **Walk.** The git side's `History.AuthorLog` streams `<id> <first
  parent> <author time> <author email>` lines for `git log --no-merges
  --topo-order <tip> ^<since>` (a commit before its parents, so a rebase
  land's commits follow its tip), where
  since is the stored tip. It checks first that since is an ancestor of
  the tip; when it is not (history was rewritten, or since is gone), it
  streams the whole history and says so. No stored tip, or a stored
  branch that is not the default branch any more, also walks the whole
  history.
- **Write.** The app matches each line, buckets it, and adds it up in
  memory per (user, day): memory grows with the user-days in the range,
  never with the commit count. A whole-history walk first clears the
  repo's commit counts (`commits = 0`, then drops rows left all zero), so
  a rebuild replaces rather than adds. Upserts go in transactions of 500
  rows, and the stored tip moves in the last one. A run that needs more
  than one transaction first drops the stored tip, so a run cut short
  rebuilds next time instead of counting twice. A run's last write
  checks the stored tip is still the one it started from.
- **Activity backfill.** The activity backfill now zeroes only the
  activity columns of the days it rebuilds and keeps their commit
  counts.
- **Failure.** Best-effort and logged, like the activity writes. A
  failed run leaves the stored tip where it was, so the next kick or
  sweep retries the same range.

A whole-history index of 100,000 commits takes about 0.6 s on an M1
Pro and grows the Go heap by about 3.5 MB
(`BenchmarkCommitIndexWholeHistory`).

### Read

`days[i]` gains a sixth entry, `[pushes, lands, approvals, stacks,
deepStacks, commits]`, appended so an island that reads five still
works. The read is still one primary-key range: it now starts at the
five-year floor rather than at `start`, and `start` reaches back to the
week of the owner's first commit in a readable repo when that is earlier
than the year or the join date (never past five years). Days before
`joined` can therefore hold commits, and only commits.

### The switch

The headline's noun is the control: "827 contributions" reads "478
commits" after a click, with a dashed underline and a swap icon to mark
it. A click on it never folds the chart, and on phones it keeps a 44px
tap area. The island builds each mode's model the first time it shows,
and everything is computed per mode on that mode's series: levels, gold,
streaks, full weeks, weekends, comebacks, the collapsed bar's stats and
the timeline strip, which covers the mode's own history (Activity from
the join week or the year before today, Commits from `start`). Activity
starts at `joined`; Commits does not, so imported history shows. Deep
stacks fold away in Commits mode. The streak glow and the header's
current streak always follow Activity.

Switching re-tints the cells in place: the old mode's paths are laid over
the new ones and wiped away left to right by one moving mask, so nothing
is drawn per cell. Collapsed, the mini grid's columns fade in turn. The
first time the owner sees the switch, a note under the noun says what it
does, once per browser.

### Default mode

The owner picks what their chart opens on in Settings, Profile ("Your
profile's chart opens on: Activity | Commits", Activity by default),
stored in `users.chart_mode` (migration 00039) and cached with the time
zone. The page renders it into the props, so the first render is right.
A viewer's switch lasts for that page view only.

### Backfill

`gsadmin activity commits [--repo <ns>/<name>] [--rebuild]` indexes
existing repos through `POST /api/v1/admin/activity/commits`. Without
`--rebuild` it catches each repo up from its stored tip (a repo never
indexed walks its whole history), so running it twice changes nothing.
`--rebuild` walks every repo's whole history again and replaces its
counts, crediting past lands by their land records like new ones. It is audited as `activity.commits`.

Run `--rebuild` after a change that alters whose commits are whose or
which day they fall on: a user's email or verified emails, their GitHub
link, or their time zone. Indexing reads them at write time, so rows written before the
change keep the old answer until a rebuild.
