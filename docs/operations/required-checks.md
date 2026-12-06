# Required checks

GitStack gates landing on checks reported for the exact commit at the top of
the batch being landed. Failing, running, and not-yet-reported checks all block
landing. Results for older patchsets do not count.

The required checks are the `check(name)` requirements `.gitstack/policy.star`
on the default branch returns for each review (see
[landing-policy.md](landing-policy.md), which also covers approvals): a land
needs the union of the names its batch's reviews ask for. Without a
`policy.star` no checks are required. The `[checks]` and `[ci]` tables of
`.gitstack/policy.toml`, and `.gitstack/checks.toml`, are retired and make the
policy invalid; the error names the `policy.star` spelling of each key.

```python
# .gitstack/policy.star
def review(r):
    return [check("Build"), check("Test")]
```

A check the script names is enforced whether or not the repo has CI or a
mirror. The gate is on when some review asks for a check. `policy.star` is
owner-controlled: a review that changes it needs an owner's LGTM.

Check names are exact. When a workflow adds, removes, or renames a required
check, update the policy in coordination with the workflow change. Otherwise the
old or new name remains missing and landing stays blocked.

Only a result that answers a request GitStack sent counts (next section), so
a workflow needs no `push` trigger: the builder dispatches it. Results arrive
asynchronously, so a tip reads `checks_pending` while its checks are asked
for and running, and then succeeds or fails.

## Asking builders for checks

GitStack asks the repo's builders (the repo's Builders
settings) for the checks `policy.star` wants, and runs the script again in
the background whenever a stack's reviews or ready line move:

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
- A request no ready review wants any more is cancelled. After a move down
  of the line, GitStack waits out the undo window (5 minutes) first, so an
  undo cancels nothing.

`check(name, by = "builder")` names the builder to ask. With no `by`, a repo
with one builder asks it; a repo with none or several asks no one, and the
check stays missing until something reports it.

`gs checks run [R<n>]` or the review page's Run checks evaluates the stack
at once and asks for whatever is not asked for yet. `gs submit` waits for
the checks it asked for (or that are still running) and lands once they
pass; `--no-wait` returns at once.

This repository's `.github/workflows/ci.yml` has no `push` trigger. Its
builder, `gha`, dispatches it with the request's `checks` list, and each job
runs only when the list names it. A run by hand with no `checks` input runs
the default set (every Go job, plus `e2e` and `vulncheck` on `main`). How
the repo moved to this is in [policy-star-rollout.md](policy-star-rollout.md).

GitHub may not have the tip yet. GitStack accepts a push, then mirrors it
to GitHub from a queue, so right after a push, a rebase or a land restack
the branch can be ahead of GitHub for a few seconds. CI cannot report on a
commit GitHub does not have, so the land gate tells two cases apart:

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

## Checks from forks

A required check counts only when the repository's own CI reported it: a
GitHub check run whose check suite ran on a branch of the repository (a push
to a mirrored branch, a `gitstack/ci/R<n>` branch, the base branch after a
land, a pull request from a branch of the repository), or a CI service
GitStack asked to build. A pull request from a fork runs the fork's own
workflow files, so its author decides what its jobs report. For GitHub
Actions, GitStack looks up the workflow run behind the check suite and counts
its runs only when the run's head repository is this repository. A fork's
`pull_request` and `pull_request_target` runs never count, and a run it can't
look up counts as a fork's. Runs from other CI apps count unless their check
suite names no branch or a pull request from another repository; GitStack
trusts what those apps report, as it trusts commit statuses. Not covered: a
private repository that gives fork pull request workflows write tokens, and a
CI app that builds a fork with the fork's own config. A fork's runs still show
on the review as other checks, but never pass or fail a required one, and they
never replace the repository's own run of the same check on the same commit.

Commit statuses (the older statuses API) carry no such information and count
as before.

A pull request from a fork meets its required checks the way a contributor's
lane does: a writer reads the change, then approves CI on the pull request's
review (`gs review ci R<n>`, or Approve CI on its page). GitStack pushes that
exact tip to the mirror as `gitstack/ci/R<n>`, where the repository's own
workflows run on it, and those runs count. A change to CI setup files has to
be confirmed first, and a new patchset needs a new approval. Approving runs
the contributor's code in the repository's workflows with its secrets, as on a
lane. Connected CI services build the approved tip too.

## Stacked reviews

GitHub normally runs CI only for the mirrored branch head. In a stack, that is
the top review tip, not each lower review tip. Bare `gs submit` keeps its
incremental behavior and targets only the bottom review. If that lower tip was
not tested, it refuses instead of silently landing more reviews.

Submit the boundary CI actually tested with `gs submit R<n>`, which lands the
bottom-up prefix through that review, or use `gs submit --stack` to land the
whole stack at its tested top boundary. When GitStack can see a green upper
boundary, the refusal prints the exact command to use.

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
