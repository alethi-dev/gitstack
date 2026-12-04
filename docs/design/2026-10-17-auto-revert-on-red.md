# Auto-revert on red

Part 2 of the [Landing model](2026-10-17-cloud-storage.md#landing-model):
land first, test after, revert on red. Part 1 (linear history) has landed.
This note says how the server finds a land that turned a base branch red,
how it rules out a flake, and how it reverts the land without a person.

## Status

Written 2026-10-17, before the code. The calls that are really the owner's
are listed under [Owner decisions](#owner-decisions).

## What we build

1. A required check fails on a base-branch commit that a land created.
2. The check runs once more, to rule out a flake.
3. If it fails again and the commit before the land passed, the server
   reverts that land with the existing `Revert` operation and lands the
   revert at once, skipping approvals and checks for its own revert. The
   original reviews are marked reverted and their authors are told which
   check failed.
4. If the commit before the land has no result, the server runs CI on
   earlier land commits until it finds the first red one, then reverts that
   land, and the lands after it when the revert needs them. Until it knows,
   it only notifies.

Configured in `.gitstack/policy.toml`:

```toml
[landing]
on_red = "revert"   # default; "notify" reports and never reverts
```

`"test_first"` (a merge queue) is not built. The policy parser refuses it
like any unknown value, with a message that names the two values that
work, so a repo that sets it learns at once instead of getting a mode it
did not ask for. The file is then invalid, which already blocks every land
but an owner's, so the owner can land the fix.

## How it works today

### Where check results arrive

GitHub sends `check_run` and `status` webhooks. The receiver
(`internal/server/githubinbound/receiver.go`, `applyCheck`) writes each one
to the `gh_checks` table, keyed by repo, commit and check name, so a newer
run of a check replaces the older row. It then calls the check-activity
hook (`httpapi/wiring.go`), which re-evaluates automerge and tells open
pages.

The 15-minute reconcile (`githubinbound.Poller`, `reconcileRepoChecks` in
`httpapi/repos_pull.go`) re-pulls check state from GitHub for every branch
head and every `gs review ci` tip, and calls the poller's check-change hook
for rows that moved. Nothing re-pulls a base-branch commit once the branch
head has moved past it.

Two facts about this repo's main CI matter, and other repos can have them
too:

- A land burst pushes main once per land, seconds apart, and the workflow's
  `cancel-in-progress` cancels the runs below the newest tip. Those checks
  report `cancelled`, or never report at all. `RollUp` counts `cancelled`
  as a failure; the watcher must not.
- `.github/ci-scope.sh` skips the expensive steps of a docs-only push but
  still reports success. A skipped run is a pass for the land gate, so it
  is a pass here too.

### How a land commit is identified

Every landed review record (`store.Review`) carries `LandID` (the land
journal's ULID, shared by every review that one land operation landed),
`LandedCommitSHA`, `LandedMergeKind` and `BaseBranch`.
`gitserver.ReviewReads.ReviewForCommit` maps any commit back to the review
that landed it. The `Reviewed-on:` trailer says the same thing in the
commit message, but the records are the source of truth and need no
parsing.

A land is the unit we judge and revert. Mid-land commits never get their
own CI run (only the batch boundary is tested before a land, and only the
newest push survives cancellation after it). The land's top commit is the
landed commit of its highest review. Its base, "the commit before it", is
the top walked back by the number of commits the land made: one per squash
review, the patchset's commit count per rebase review. History is linear,
so that walk is exact.

### Which checks count

The repo's required checks, the `[checks]` table of `policy.toml` (or
`checks.toml`) on the default branch, as the land gate reads them
(`reviewpolicy.File.Checks`). A repo whose checks are disabled, or that
names no required check, gets no watcher at all.

A required check's latest result is classed as:

- **pass**: completed `success`, or a `success` status.
- **fail**: completed `failure`, `timed_out`, `action_required`,
  `startup_failure`, or a `failure`/`error` status.
- **pending**: queued or running.
- **cancelled**: no result, but one a re-run can replace.
- **no result**: missing, `skipped`, `neutral` or `stale`.

This is stricter than the land gate, which reads `skipped` and `neutral` as
passes. Here they say nothing: this repo's nightly scheduled run reports
its jobs skipped on main's tip, over the rows of the run that really tested
it, and that must neither pass a red nor heal the branch. When the newest
row of a required check only says skipped or neutral, the watcher asks
GitHub for the commit's whole check history (`filter=all`) and uses the
latest completed success or failure under that name; with none, the row
stands. The shared `gh_checks` rows are never rewritten: the land gate, the
CI badge and the reconcile keep reading them as they are.

A commit is red when any required check fails, green when all pass,
pending while any runs, and has no result otherwise.

### Re-running a check

Decided by the owner 2026-10-17: re-run through GitHub Actions, with the
App's **Actions: read and write** repository permission. Until the
installation has it, nothing is reverted automatically; the watcher only
notifies. That is the safe direction.

For a GitHub Actions check run, the check run id is the job id. The
watcher:

1. reads the check run (`GET /repos/{owner}/{repo}/check-runs/{id}`, which
   Checks read allows) and stops when its app is not `github-actions`:
   third-party CI can't be re-run this way;
2. reads the job (`GET .../actions/jobs/{id}`) for its workflow run and
   `run_attempt`;
3. calls `POST .../actions/runs/{run_id}/rerun-failed-jobs` once per run.

A re-run is a new attempt of the run with new jobs, so its check runs have
new ids. The watcher records the GitHub id of each failing check before it
asks; a completed result with a different id is the re-run's, and a late
webhook for the old attempt still carries the old id, so it keeps waiting.
`run_attempt` is not needed for the rule; the job lookup returns it for the
log.

The watcher never re-runs, and so never reverts, when:

- the installation lacks Actions write: GitHub's 403 says "Resource not
  accessible by integration", or the installation token's listed
  permissions lack it (the token response lists them, and the provider
  keeps them with the cached token). A "no" from a token older than five
  minutes is checked once more on a fresh token, so a permission the owner
  just granted counts at once instead of up to an hour later;
- the failing check is not an Actions job (another app's check run, or a
  commit status);
- GitHub refuses the re-run for another reason that asking again won't
  change, such as a run too old to re-run (a 4xx other than 429); the
  comment quotes GitHub's message.

A 5xx, a 429 or a network error is no answer: the watcher tries again on
the next pass, bounded by the two-hour give-up. When a red's failing checks
sit in several workflow runs and some are still going, each run re-run so
far is recorded on the row and never re-run again for the same question.

It then notifies at once, and the comment says why it could not re-run. A
run GitHub calls still in progress (or already re-running) is asked about
again later, at most once every five minutes, until the two-hour timeout.
If a re-run is itself cancelled (a newer land in the same concurrency
group), the watcher asks again, at most twice within the two hours. If
GitHub accepted the re-run but no result arrives within two hours, it only
notifies. It never reverts on a single unconfirmed failure.

The watcher's commits are added to the 15-minute reconcile, so a lost
webhook for a re-run or a probe heals like any other. The reconcile's
check-run listing returns the latest attempt.

A workflow whose concurrency group cancels in progress, as this repo's
`ci.yml` does on `ci-refs/heads/main`, cancels a re-run when a newer land
pushes, and a re-run of an older commit cancels the run on the branch tip.
The watcher reads a cancelled re-run as no result, which ends in a
notification: the safe outcome. A change to `ci.yml` that keeps re-runs out
of the tip's group is proposed in its own review at the top of this stack,
so it can be taken or left on its own.

### GitHub permissions

The watcher reads check runs with the Checks read permission the App
already has, and re-runs jobs with **Actions: read and write**, which is
new. The owner's to-do: add Actions read and write to the GitHub App, then
accept the new permission on each installation (GitHub asks every
installation's owner; nothing changes until they accept). No other
permission changes. The README lists the App's permissions.

A re-run never deploys backward. A deploy that waits for CI could deploy
an old commit whose re-run turns green, and that would roll production back only if a newer commit had already passed and
deployed. So the watcher never re-runs a commit once any newer commit on
its branch is green: it checks just before every ask and on every pass,
ends the red as `healed` when one is, and cancels a re-run still in flight
(`POST .../actions/runs/{id}/cancel`, with the same Actions write; a failed
cancel is logged). A re-run only ever happens while no newer commit is
green, so a passing re-run can only deploy forward. One race remains: a
newer commit and the re-run going green at nearly the same time, between
the watcher's last check and GitHub finishing the re-run.

Since then, Railway no longer deploys on its own: a person deploys
through `.github/workflows/deploy.yml`,
which takes only a main commit that passed CI and is newer than
production's. A green re-run of an older commit deploys nothing, so that
race is gone on the deploy side.

### Running CI on an older land commit

A commit with no result usually has cancelled check runs: a newer land's
run cancelled its run. The watcher re-runs that whole workflow run
(`POST .../actions/runs/{run_id}/rerun`) through the same job lookup. A
commit with no check runs at all, or one whose runs can't be re-run (the
cases above), ends the search with a notification.

### The server's own revert

The existing `gitserver.Stacks.Revert` builds the revert stack: one
`Revert: <title>` review per landed review, on a new branch cut from the
base tip, `autorevert-<review ids>`. It is authored by a new synthetic
actor, `refs.AutorevertULID`, shaped like `AutomergeULID` and shown as
"auto-revert".

The server then lands that branch with `gitserver.Stacks.Land`, with a new
`AutoRevert` field on the request, carried into the land plan. The land
gate lets such a land skip approvals and checks only when all of these
hold:

- the request came from the watcher: `AutoRevert` has no JSON field and no
  handler sets it;
- the watcher's durable row for this repo names this branch as its revert
  in progress, and the branch tip is the revert tip the row recorded, so a
  push to the branch in between stops the land;
- every review being landed is authored by `AutorevertULID`, which no
  session can act as.

Each such land is written to the admin audit log as `autorevert.land`.
Read-only volumes still refuse it, like automerge.

### Marked reverted

A new table, `reverted_reviews`, records each original review the server
reverted: its revert review, the failing checks and when. The review page
shows a "Reverted" strip under the landed strip with the failing checks and
a link to the revert review. A person's own `gs revert` does not write it;
the strip is for the server's reverts, which nobody pressed a button for.

### Notifying the author

The channels that exist: SSE events (live pages only), the activity feed
(the contribution chart), email through Resend (invites only, and users
have no notification address of their own), and review comments. A
review-wide comment is the most visible: it shows on the review page,
counts as an open thread, appears in `gs review comments`, and stays. So the
watcher posts one comment, authored by the auto-revert actor, on each
affected review, naming the base commit, each failing check with its link,
and the revert review. It also publishes a review event so open pages
refresh. No new channel.

## The watcher

A new package, `internal/server/autorevert`, with the decisions as pure
functions and a thin runner around them.

### Durable state

One row per red land, in a new SQLite table `land_reds`, keyed by repo and
the land's top commit. It holds the land id, the base branch, the base
commit before the land, the required check names when the red opened, the
state, the failing checks and their GitHub ids, the commit being judged and
what was asked about it, the culprit, the revert branch, tip and reviews,
and timestamps. Green lands get no row.

A second table, `land_red_commits`, records every commit a red judged: its
own top, and each commit its search looked at. A claimed commit never opens
a red of its own, open or finished, so a check event on a commit a search
already walked past can't revert the same land twice.

Every commit of a red is judged against the required names stored on its
row. A policy change can't turn the commits under an open red green; if the
policy stops naming required checks, or becomes invalid, open reds end with
a notification.

States:

- `retrying`: the top failed; the watcher waits for its runs to finish,
  then asks for the re-run, then waits for its result.
- `searching`: the failure is confirmed; the watcher is finding the first
  red land, starting at the base before this one.
- `reverting`: the culprit is known; the revert is being built and landed.
- Done: `passed` (the re-run passed and the top is green: a flake),
  `reverted`, `notified` (only told people; the row says why), `inherited`
  (the base was already red and another row owns that), `healed` (a newer
  commit on the branch went green before the revert landed).

Every move between states is a compare-and-set on the row's version, so a
second trigger for the same red does nothing, and each action (a comment, a
re-run, a revert) is taken only by the call that won the move. A crash
between the move and the action loses at most one comment; it never doubles
one.

### Triggers

- The check-activity hook (webhooks) and the poller's check-change hook
  queue the commit that changed for its repo. One worker per repo drains
  the queue, so a burst of check events costs one pass. Each pass runs
  under a ten-minute timeout.
- A sweep every minute (`jobs.Cluster`) steps every unfinished row: it
  notices timeouts, and it resumes rows after a restart.

### One step

For a commit `C` in a repo:

1. Read the landing policy from the default branch. No required checks, or
   an invalid policy: open nothing, and end open reds with a notification.
2. `C` claimed by a red already: stop. Not a land top, or no longer on its
   base branch: stop.
3. With no row: if `C` is red, create the row (`retrying`).
4. `retrying`: wait until no required check of `C` still runs, since GitHub
   re-runs a workflow run's failed jobs only once the run is complete (the
   job lookup also says whether the run finished). Then ask for the re-run;
   if it can't be done, `notified` at once. After it, a failure with a new
   id confirms the red and moves to `searching`. It is `passed` only when
   every re-run passed and the whole top is green: a check that failed only
   in the original run, after the re-run was asked, is re-run too and keeps
   the red open. Past the timeout: `notified`.
5. `searching`, looking at commit `B` (first the base before this land):
   - `B` green: the land just above `B` is the culprit.
   - `B` owned by an open red: wait. Owned by a finished red: `inherited`,
     except a `passed` one, which counts only while `B` is still green.
   - `B` red: re-run its failed jobs once. Only a failure with a new id
     confirms it, and then the search looks one land further back. One
     failure never blames a land.
   - `B` pending: wait.
   - `B` with no result: re-run its cancelled Actions runs and wait. A
     commit with no runs at all, or whose runs can't be re-run, ends with a
     notification.
   - Past the timeout on `B`, or ten lands back with no green: `notified`.
   - The first time a search asks CI about `B`, the red land's authors get
     a comment that it is searching and nothing is reverted yet.
6. With a culprit: under `on_red = "notify"`, or when the culprit is a
   revert, or a commit no land made,
   `notified`. If a commit newer than the red on its branch is green, the
   branch was fixed forward: `healed`, with a comment, and nothing is
   reverted. Otherwise `reverting`. (Rebase lands were skipped here at
   first; since 2026-10-23 `Revert` reverts them, and only an old rebase
   land whose range it cannot tell, `rebase_base_unknown`, is `notified`.)
7. `reverting`: revert the culprit land alone. If that revert conflicts with
   later lands, revert the culprit and every land after it up to `C`
   together. If that conflicts too, `notified`. If the revert would be empty
   (git, pinned to the C locale, says "nothing to commit" from a run
   nobody stopped: its changes are already gone), `notified` with that
   reason. Just before
   the land, check for a fixed-forward branch again (`healed`, and the
   revert stack is abandoned). Land the revert. Then mark the reviews
   reverted, comment, `reverted`. Past the timeout, the open revert stack
   is abandoned and the red ends `notified`.

### Loop safety

- **Never revert a revert.** A land whose reviews are all authored by the
  auto-revert actor, or all titled `Revert: `, is never reverted
  automatically. When one goes red, its row goes straight to `notified`.
- **Never act twice on one red.** The row's key, the claimed commits and
  the compare-and-set versions, above.
- **A revert that goes red** is a revert land: notify only, and people take
  over.
- **No required checks, no watcher.**
- **Bounded work:** one re-run of a red's failures (and of each failure that
  shows up late), one or two re-runs per commit a search judges, ten lands
  of search, two hours per CI question.
- **Never stuck:** an error that keeps coming back on any step (a deleted
  base branch, a history read that keeps failing) ends the red with a
  notification once the step has waited two hours.
- **Restart safe:** the row records the revert branch before `Revert` runs.
  The branch name ends in eight random hex digits, so nobody can create it
  first. After a crash, a `branch_exists` refusal reads what is on the
  branch and lands it only if it is exactly what `Revert` writes: the
  expected number of reviews, each authored by the auto-revert actor with
  one initial patchset it pushed, and the branch tip at the top review's
  tip. Only the server's own reviews but fewer of them (Revert stopped
  part way, after it created the branch) are abandoned and built again
  under a new name, once. Anything else, such as a patchset someone pushed,
  ends the red with a notification and is never landed; a revert stack the
  row recorded is abandoned whenever the red gives up. A revert that
  landed but was not recorded is noticed before anything else, so the
  server's own green revert never reads as a fix-forward. The land gate checks the same
  patchset rule on every auto-revert land. Pushes to the branch are not
  refused at the hook: the gate and the recovery check make them harmless,
  and the random name keeps anyone from claiming it.

### Many repos, many servers

Rows are per repo; the sweep walks them all. Steps on one repo are
serialized in the process by a per-repo slot, which also queues that
repo's triggers; other repos are never held up by one repo's revert. The
slots are process-local work coordination, not state another server needs:
across servers, the compare-and-set on each row and the repo lock that
`Revert` and `Land` take keep them correct. The sweep is a cluster job, so
with more than one server it runs on the lease holder; the state is in the
database, not memory.

## What it costs

At most one re-run of the failed jobs per red land, plus one full re-run per
probed land. A green
main costs a policy read and a row lookup per check event on a land top.

## Owner decisions

These were made here so the work could go on; each is easy to change.

1. **Re-run through the Actions API** (owner, 2026-10-17). The App needs
   Actions read and write; the owner adds it to the App and accepts it on
   each installation. Until then the watcher only notifies.
2. **On by default for every repo with required checks,** this one
   included, the moment it deploys. The design doc decided the default;
   this is a reminder that it changes production behavior on deploy.
3. **"Depends on it" means "the revert conflicts without it".** A later
   land that only calls code the culprit added reverts cleanly and then
   breaks the build; that revert goes red and people are told.
4. **An invalid `policy.toml` means notify only,** since the owner's
   choice cannot be read.
5. **A probe or retry result arriving after two hours** counts as never
   arriving; ten lands is the search limit.
6. **The notification is a review comment.** Email would need a per-user
   address and a new template.
