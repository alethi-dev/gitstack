# Required checks

GitStack gates landing on checks reported for the exact commit at the top of
the batch being landed. Failing, running, and not-yet-reported checks all block
landing. Results for older patchsets do not count.

## Checks run only when policy.star asks

`.gitstack/policy.star` on the default branch is the one place that says
which checks run and which gate (see [landing-policy.md](landing-policy.md),
which also covers approvals). A `check(name)` that `review(r)` or
`always(r)` returns both requires the check and asks a builder to run it;
a land needs the union of the checks its batch's reviews ask for.
`push(p)` asks for checks on every other ref update: the base branch after
a land, tags, other branches. Nothing else starts a check: no workflow
trigger, no mirror push and no setting. Without a `policy.star`, no checks
run and none are required. The `[checks]`, `[ci]` and `[landing]` tables
of `.gitstack/policy.toml`, and `.gitstack/checks.toml`, are retired and
make the policy invalid; the error names the `policy.star` spelling of
each key.

```python
# .gitstack/policy.star
def review(r):
    return [check("build", by = "gha"), check("test", by = "gha")]

def push(p):
    if p.kind == "base":
        return [check("build", by = "gha", on_fail = "revert")]
    return []
```

A check the script names is enforced whether or not the repo has CI or a
mirror. `policy.star` is owner-controlled: a review that changes it needs an
owner's LGTM.

Check names are exact. When a workflow adds, removes, or renames a required
check, update the policy in coordination with the workflow change. Otherwise the
old or new name remains missing and landing stays blocked.

Results arrive asynchronously, so a tip reads `checks_pending` while its
checks are asked for and running, and then succeeds or fails.

## Asking builders for checks

GitStack asks the repo's builders (the repo's Builders settings) for the
checks `policy.star` wants, and runs the script again in the background
whenever a stack's reviews or ready line move:

- A batch check (the default) is asked for once, on the tip of the stack's
  ready line: the union of every ready review's checks, one request per
  builder. Moving the line up asks on the new tip; the old tip's results
  still count for a land up to there. A rebase moves the tip, so the
  stack's batch checks run again once.
- A per-review check (`check(name, per = "review")`) is asked for on each
  ready review's own range, base to tip. A push that keeps the review's
  diff (a rebase) keeps its result.
- A draft review, above the ready line, asks for nothing.
- A land below the line asks for its reviews' batch checks on its own top
  tip, and is refused `checks_started` until they report.
- A `push(p)` check is asked for on the pushed sha. Auto-revert reads the
  base branch's `push(p)` checks with `on_fail = "revert"`.
- A request no ready review wants any more is cancelled. After a move down
  of the line, GitStack waits out the undo window (5 minutes) first, so an
  undo cancels nothing.

`check(name, by = "builder")` names the builder to ask. With no `by`, a repo
with one builder asks it, and a repo with several asks none. A `by` naming
no builder, or a repo with no builder, reads "policy broken" and the check
can't be met.

`gs checks run [R<n>]` or the review page's Run checks evaluates the stack
at once and asks for whatever is not asked for yet. `gs checks rerun [R<n>]`
sends the review's required checks that failed or errored on its tip to
their builders again. `gs submit` waits for the checks it asked for (or
that are still running) and lands once they pass; `--no-wait` returns at once. `gs checks <rev>` shows a commit's
checks, for `push(p)` checks where there is no review.

## Only requested results gate

A result counts only if it answers a request GitStack sent: from the
builder the script named, for the request's commit and one of the checks
it lists, from the run that request started. Runs started any other way
(a workflow's own `push` or `pull_request` trigger, a run by hand, a
fork's workflows, a CI app GitStack never asked) show on the review as
other checks and never meet or fail a requirement. Commit statuses don't
answer requests either.

## GitHub Actions

A GitHub Actions builder names one workflow, which GitStack starts with
`workflow_dispatch`. For each request it pushes a branch named
`gitstack/ci/<request id>` to the GitHub mirror, holding exactly the
commit the request is for, and dispatches the workflow on that branch
with the inputs `request`, `checks` (a JSON list), `target` and `review`.
The workflow sets `run-name: gitstack ${{ inputs.request }}`, which is how
GitStack ties a run to its request, and each job runs only when `checks`
lists it. GitStack deletes the branch once the request is done, cancelled
or expired. A deletion that never reached GitHub (the mirror was down, or
the server restarted) is caught by an hourly sweep, which lists each
linked repo's `gitstack/ci/` branches and deletes those whose request is
over, and those naming no request once they are a day old.

A workflow needs no `push` trigger, and any it keeps must leave out
`gitstack/ci/**`: a run a trigger started answers no request. The user
guide's builders page has the full workflow.

This repository's `.github/workflows/ci.yml` has no `push` trigger. Its
builder, `gha`, dispatches it with the request's `checks` list. A run by
hand with no `checks` input runs the default set (every Go job, plus `e2e`
and `vulncheck` on `main`). How the repo moved to this, and what to do when
the order goes wrong, is in [policy-star-rollout.md](policy-star-rollout.md).
A stack that adds or changes a migration also gets `migration-compat`, which
runs the build production runs over the stack's schema (production.md,
"Schema changes: expand, then contract"); it is never in the default set.

On a repo mirrored to GitHub, a land refused `checks_missing` also reads
the mirror. GitStack accepts a push, then mirrors it to GitHub from a
queue, so right after a push, a rebase or a land restack the branch can be
ahead of GitHub for a few seconds. The land gate tells two cases apart:

- `mirror_pending` (409): a push of exactly this tip to GitHub is queued or
  running. The details carry `review_id`, `forge_sha` and `mirror_sha`.
  `gs submit` waits for the push (`waiting for GitHub to receive R12
  (abc1234)`), then lands again: it waits for the checks as usual, giving
  CI up to a minute to report on the new tip before it calls them missing.
  The review page shows "Waiting for GitHub" meanwhile.
- `checks_missing` with `mirror_stale`: GitHub is behind and nothing is on
  its way. The details add `mirror_push` (`failed`, with the push's error
  in `mirror_error`, or `none`). `gs submit` reports it at once with
  `gs repo resync-github` as the next step. Never land it with
  `--skip-checks`: GitHub never built those commits.

A pending push counts for at most 15 minutes, longer than the slowest push
with its retries; a push lost to a restart reads as stale after that.
An older `gs` prints a `mirror_pending` refusal and stops. Against an
older server,
`gs submit` falls back to guessing from the mirror status: it waits up to a
minute for a fresh tip and reports at once when the last push failed, the
branch moved on GitHub, or the tip is older than a few minutes.

## Lanes and pull requests from forks

A contributor's lane, and a pull request from a fork, ask the builders for
nothing on their own: a builder runs the contributor's code only after a
writer reads the change and approves CI on its review (`gs review ci R<n>`,
or Approve CI on its page). The builders then run the checks `policy.star`
asks for on that exact tip, and those results count. A change to CI setup
files has to be confirmed first, and a new patchset needs a new approval.
Approving runs the contributor's code on the repo's builders with their
secrets. A fork's own workflow runs answer no request, so they never count.

A review that changes `policy.star` gets the extra checks its own script
asks for as advisory checks, which never gate. A contributor's lane gets
none.

## Stacked reviews

Batch checks run on the ready line's tip and count for every review below
it, so a ready stack lands at its tip with one set of results. A land of a
lower prefix (`gs submit R<n>` below the tip, or bare `gs submit`, which
targets only the bottom review) needs results on its own top tip:
GitStack asks the builders for them there and answers `checks_started`,
and `gs submit` waits and lands once they pass. When an upper review's tip
already passed, the refusal names it, so `gs submit R<n>` through that
review, or `gs submit --stack`, lands at the tested boundary.

Repository owners and site admins can use `gs submit --skip-checks` for an
emergency. The override bypasses only the check gate. Approval, stack order,
authorization, rebase, and plan-limit gates still apply. Site-admin overrides
are written to the admin audit log; every override is also logged by the
server.

## Pull requests merged from GitStack

Merging a GitHub pull request from its review in GitStack (Merge PR, `POST
.../reviews/{id}/pr/merge`) passes the same gate as a land of that review: the
approval policy, the CLA, and the required checks on the review's latest tip,
with the same refusal codes. GitHub then merges the pull request only while its
head is still that tip, so a push after GitStack checked it is refused
(`stale_tip`). An owner may skip the checks with `skip_checks`, as on a land.

`[issues] require_fixes` does not apply: a pull request names the issues it
fixes on GitHub.

## GitHub branch protection

GitStack enforces the checks in its landing policy, not GitHub's branch
protection. It lands in its own repository and then pushes the result to the
GitHub mirror, so a GitHub rule that refuses direct pushes to the base branch
refuses every land's mirror push. That covers requiring a pull request,
required status checks, signed commits, a merge queue, or restricting who can
push. The refusal can't clear on retry: the commits a land creates are new, so
GitHub never has a pull request or passing checks for them.

There are two ways out:

- Let the GitStack app bypass the rules: add it to the bypass list of each
  ruleset. Classic branch protection has no bypass list for apps, so replace it
  with a ruleset that lists the app.
- Turn the rules off on GitHub and keep the CI gate in GitStack by listing the
  same check names with `check()` in `.gitstack/policy.star`.

GitStack reads the base branch's rulesets (the Metadata permission every
GitHub App has) and classic branch protection (Administration read) and warns
before the first land: in the `gs repo import github` and
`gs repo create --github` output, on the repo home for writers, and in the
GitHub section of the repo settings page, which lists each rule, whether the
app bypasses it, and a ready-made `policy.star` with GitHub's required check
names to commit. A push GitHub has already refused shows the same explanation in the
repo home banner and `gs repo mirror-status`, which does not suggest
`gs repo resync-github` for it: a resync is refused the same way.

The warning is cached for 15 minutes. A `repository_ruleset`,
`branch_protection_rule`, or `branch_protection_configuration` webhook drops the cached reading, and the repo home's
"Sync GitHub" button re-reads it, so a rule changed on GitHub shows right away.
