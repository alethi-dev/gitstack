# Capabilities truth table

Reference for `computeCapabilities` in
`internal/server/review/aggregate/capabilities.go`, the single
implementation behind every `capabilities` payload (the JSON API's review
aggregate and the server-rendered review page both build it through
`aggregate.GetReview`). Its tests live beside it in
`internal/server/review/aggregate/capabilities_test.go`. The HTTP layer only
decorates the result with live CI state (`internal/server/httpapi/check_capabilities.go`).
Each row mirrors a rule already enforced in a handler — never new business logic.

## can_land + land_blocked_by

Source: `reviews_land.go` and `landstack.go`.

Landing a review at stack position N lands the contiguous bottom-up prefix
`1..N`. `can_land` is true only when every open review in that prefix has a
patchset, does not need rebase, meets the repository's approval policy for
the caller, and can be landed by the caller. Owners can land anyone's review;
writers can land only their own review.

The approval policy is `[approvals]` in `.gitstack/policy.toml` on the base
branch (see `docs/operations/landing-policy.md`), judged by
`reviewpolicy.EvaluateApprovals`, the same evaluator as the land gate. By
default a review needs no LGTM, and an owner caller bypasses the policy. The
policy can require LGTMs from writers or owners other than the author
(`min_lgtms`), require every requested reviewer who can approve
(`require_requested_reviewers`), or take the bypass away from owners
(`owners_bypass = false`; site admins keep it). Path rules
(`[[approvals.rules]]`) change `min_lgtms` for the files they match and can
ask for an owner's LGTM; a review whose files can't be listed is held to the
strictest rule. If any review in the prefix
changes an owner-controlled file (`checks.toml` or `policy.toml`), a
caller without the bypass also needs an active non-author
LGTM from an owner on it. On a review synced from a GitHub pull request
(and on one ejected from it, which keeps the PR's author) the author is the
server's bot, so the users linked to the GitHub account that wrote the PR
(matched by GitHub user id, or by login without case where no id was
recorded; the same rule as `can_review_pr`; never a handle) count
as authors too (`reviewpolicy.PRAuthors`): their LGTM does not count, they
are not waited on, and they are not offered `can_lgtm`. They do not become
the author for anything else: landing, abandon, and automerge still go by
the recorded author. An invalid `policy.toml` blocks every caller but an
owner or site admin with `policy_invalid`. Display fails toward blocked: if
the policy files can't be read at all (a git failure, not a bad file) every
caller sees `policy_unavailable`, and a policy-file diff that fails counts as
touching one, so the review needs an owner's LGTM. The PR author lookup is the
exception: if the accounts can't be read, a display finds no PR author, while
the land gate refuses with `pr_author_lookup`. Requested reviewers are stored as
added, usually by handle, sometimes by ULID; both resolve to the user, for the
policy and for the aggregate's `reviewers` list.

For an approval code, `land_approval` names the blocking review and what it
still needs: `{review_id, lgtms, lgtms_needed, waiting_on, owner_lgtm_needed,
summary}`; it is null for every other blocker. `land_targets` entries carry
the same field.
`land_review_count` is N when `can_land=true`, otherwise 0.

| status      | position_in_stack | prefix patchsets | prefix LGTMs meet policy | requested reviewers | caller can land prefix | owners-file owner LGTM | can_land | land_blocked_by             |
|-------------|-------------------|------------------|--------------------------|---------------------|------------------------|------------------------|----------|-----------------------------|
| open        | N                 | all ≥1           | all yes                  | approved / not required | yes                | yes / not needed       | true     | null                        |
| open        | N                 | all ≥1           | any no                   | —                   | —                      | —                      | false    | "no_lgtm"                   |
| open        | N                 | all ≥1           | all yes                  | any waiting         | —                      | —                      | false    | "reviewers_pending"         |
| open        | N                 | all ≥1           | all yes                  | approved / not required | no                 | —                      | false    | "forbidden"                 |
| open        | N                 | all ≥1           | all yes                  | approved / not required | yes                | no                     | false    | "owners_approval_required"  |
| open        | N                 | all ≥1           | invalid policy.toml, caller not an owner | — | —                  | —                      | false    | "policy_invalid"            |
| open        | N                 | all ≥1           | policy files unreadable (git failure), any caller | — | —         | —                      | false    | "policy_unavailable"        |
| open        | N                 | any 0            | —                        | —                   | —                      | —                      | false    | "behind_base_branch"        |
| open        | N                 | —                | —                        | —                   | —                      | —                      | false    | "dependency_not_landed"     |
| open        | not in manifest   | —                | —                        | —                   | —                      | —                      | false    | "not_in_stack"              |
| !open       | —                 | —                | —                        | —                   | —                      | —                      | false    | "not_open"                  |

An open review the branch manifest does not list (a stray) holds no stack
position; landing it is refused with not_in_stack, and land_targets is [].

Note: the spec lists `behind_base_branch` as a possible blocker. The
handler emits that code when the patchsets list is empty (no commits
pushed yet). True ancestry-vs-base checks happen on push, not on land,
so we can't compute "behind by N commits" here without re-running git
operations the snapshot doesn't already load. Surfacing the handler's
existing meaning is faithful.

## land_targets

Source: `aggregate/land_targets.go`, over the same `landCapabilityForStack`
rule as `can_land`.

One entry per stack prefix the caller could land from this review: the
review itself first, then each open review below it down to the bottom.
Each entry evaluates `can_land` / `land_blocked_by` as if that review were
the land target, so `review_count` is its bottom-up position. `tip_sha`
is the tip of the entry's latest patchset. Landing an entry POSTs the
existing land endpoint for that review, which lands every review from the
bottom through it; the review bar sends each merged entry's `tip_sha` as
the land's `expected_tips` (see [land.md](land.md)). The HTTP layer then applies the required
checks for each entry's tip (`checks_state`, `failing_checks`, and a
`checks_*` blocker), exactly as it does for `can_land`.

| caller write | status | PR-synced | land_targets                              |
|--------------|--------|-----------|-------------------------------------------|
| yes          | open   | no        | this review + each open review below it   |
| no           | any    | any       | `[]`                                      |
| any          | !open  | any       | `[]`                                      |
| any          | any    | yes       | `[]`                                      |

## can_abandon

Source: `reviews_abandon.go` (`handleReviewsAbandon`; the git side's
author check is skipped for a repo owner).

| status | caller write | caller is author or repo owner | can_abandon |
|--------|--------------|--------------------------------|-------------|
| open   | yes          | yes                            | true        |
| open   | yes          | no                             | false       |
| open   | no           | —                              | false       |
| !open  | —            | —                              | false       |

A repo owner is the namespace owner, an owner collaborator, or a site
admin (`reviewpolicy.IsRepoOwner`). False on PR-synced reviews (Close PR
replaces it).

## can_abandon_stack

Source: `reviews_abandon.go` (`handleReviewsAbandonStack`, POST
`.../reviews/{id}/abandon_stack`, which abandons every open review of the
stack, top first).

| can_abandon | review in the manifest | caller is repo owner | caller wrote every open review | can_abandon_stack |
|-------------|------------------------|----------------------|--------------------------------|-------------------|
| true        | yes                    | yes                  | —                              | true              |
| true        | yes                    | no                   | yes                            | true              |
| true        | yes                    | no                   | no                             | false             |
| true        | no                     | —                    | —                              | false             |
| false       | —                      | —                    | —                              | false             |

## can_set_automerge

Source: `reviews_automerge.go` (`handleReviewsAutomerge` checks the same
rule).

| status | caller write | caller is author or repo owner | PR-synced | can_set_automerge |
|--------|--------------|--------------------------------|-----------|-------------------|
| open   | yes          | yes                            | no        | true              |
| open   | yes          | no                             | no        | false             |
| any    | no           | —                              | —         | false             |
| !open  | —            | —                              | —         | false             |
| —      | —            | —                                | yes       | false             |

## can_set_ready

Source: `reviews_ready.go` (`handleReviewsReady`, POST
`.../reviews/{id}/ready`, behind `requireWriteOrOwnLane`). A review synced
from a pull request is always ready, so it has no line to move.

| status | in the stack's manifest | caller write | caller's own lane | PR-synced | can_set_ready |
|--------|-------------------------|--------------|-------------------|-----------|---------------|
| open   | yes                     | yes          | —                 | no        | true          |
| open   | yes                     | no           | yes               | no        | true          |
| open   | yes                     | no           | no                | no        | false         |
| open   | no                      | —            | —                 | —         | false         |
| !open  | —                       | —            | —                 | —         | false         |
| —      | —                       | —            | —                 | yes       | false         |

## can_revert

Source: `reviews_revert.go` (`handleReviewsRevert`, POST
`.../reviews/{id}/revert`, which reverts the review and every review below
it in its landed stack onto a new branch, as a revert stack).

A rebase land's range on the base is known when the land recorded its
base (`landed_base_sha`), or when `landing.RebaseBase` derives it for an
older land: the commits below the landed commit match the landed
patchset's.

| status | caller write | landed merge kind               | PR-synced | can_revert |
|--------|--------------|---------------------------------|-----------|------------|
| landed | yes          | squash or merge                 | no        | true       |
| landed | yes          | rebase, range known             | no        | true       |
| landed | yes          | rebase, range unknown           | no        | false      |
| landed | no           | —                               | —         | false      |
| !landed| —            | —                               | —         | false      |
| —      | —            | —                               | yes       | false      |

## can_lgtm

Source: implicit in `reviews_submit.go` (verdict=lgtm) +
`reviewop.ApplyLGTMGivenOverrides` + `lgtmState` mutation:

| status | caller can write | caller is author | owners file changed | caller is owner | caller's current LGTM | can_lgtm |
|--------|------------------|------------------|---------------------|-----------------|-----------------------|----------|
| open   | yes              | yes              | —                   | —               | —                     | false    |
| open   | yes              | no               | no                  | —               | active                | false    |
| open   | yes              | no               | no                  | —               | withdrawn             | true     |
| open   | yes              | no               | no                  | —               | absent                | true     |
| open   | yes              | no               | yes                 | no              | absent                | false    |
| open   | yes              | no               | yes                 | yes             | absent                | true     |
| open   | no               | no               | —                   | —               | absent                | false    |
| !open  | —                | —                | —                   | —               | —                     | false    |

"Owners file changed" means any owner-controlled file: `.gitstack/checks.toml`
or `.gitstack/policy.toml`.
"Caller is author" includes the PR author of a PR-synced or ejected review:
a caller linked to the GitHub account that wrote the PR (matched by GitHub
user id, or by login without case where no id was recorded).

Re-LGTM after withdrawal is allowed — matches existing review-centric
semantics; lgtm_given simply records a fresh "active" event.

## can_withdraw_lgtm

Source: `lgtms_withdraw.go:53-64`.

| caller's current LGTM | can_withdraw_lgtm |
|-----------------------|-------------------|
| active                | true              |
| withdrawn             | false             |
| absent                | false             |

Status of the review is not gated by the handler — withdrawal is
allowed on closed reviews too. Surfacing that matches the handler.

## stack_lgtm_ids

Source: `reviews_lgtm_stack.go` (`handleReviewsLGTMStack`, POST
`.../reviews/{id}/lgtm_stack`), which LGTMs exactly the reviews this lists,
each at its latest patchset, by the submit verdict's path.

The open reviews of the stack, bottom first and this one included, for
which `can_lgtm`'s rule holds for the caller: write access, someone else's
review, no active LGTM from the caller, and a repo owner when it changes an
owner-controlled file. A review with no patchset yet is left out.

| caller can write | review in the manifest | caller is author of this review | PR-synced | stack_lgtm_ids |
|------------------|------------------------|---------------------------------|-----------|----------------|
| yes              | yes                    | no                              | no        | every open review of the stack `can_lgtm`'s rule allows |
| yes              | yes                    | yes                             | —         | `[]`           |
| yes              | no                     | —                               | —         | `[]`           |
| no               | —                      | —                               | —         | `[]`           |
| —                | —                      | —                               | yes       | `[]`           |

The review bar offers "LGTM all N reviews" only when the list holds a
review other than the one shown.

## can_request_re_review + re_review_eligible_addressees

Source: `lgtms_request_re_review.go:63-89`.

| caller is author | non-author with active LGTM exists | can_request_re_review |
|------------------|------------------------------------|-----------------------|
| no               | —                                  | false                 |
| yes              | no                                 | false                 |
| yes              | yes                                | true                  |

When true, `re_review_eligible_addressees` lists every non-author
reviewer with an active LGTM, resolved through `resolveIdentity`.

## resolvable_thread_ids + addressable_thread_ids

Source: `threads_resolve.go:72-76` (resolvable = caller is thread root
author or change author).

A thread is *resolvable* iff the root comment is open (not resolved)
and the caller is either the root's author or the review author.

A thread is *reopenable* (`reopenable_thread_ids`) iff the root comment is
resolved and the same eligibility holds: the unresolve endpoint allows the
same people as resolve. The review page offers "Reopen" on those threads.

A thread is *addressable* iff the same eligibility holds and the
thread isn't already addressed. (Addressed is sticky — no
unaddress op exists.)

Both lists key off `c.ID` for top-level comments (`ParentID == ""`).

## splittable_at_shas

Source: `reviews_lifecycle.go:86-95` (handleReviewsSplit). The split
endpoint requires:
  - review has ≥1 patchset
  - at_commit_sha is in the latest patchset's `CommitSHAs`
  - at_commit_sha is not the patchset's tip

So `splittable_at_shas` = `latestPatchset.CommitSHAs` minus the tip
SHA. Empty when the review has 0 patchsets or only the tip.

Status not gated by handler — splits work on landed/abandoned reviews
too (though pointless). Surface what the handler permits.

## mergeable_with_lower + mergeable_with_upper

Source: `reviews_lifecycle.go:131-194` (handleReviewsMergeAdjacent).
Adjacency requires both reviews open and on the same branch.

| condition                                           | mergeable_with_lower |
|-----------------------------------------------------|----------------------|
| review has open sibling at position_in_stack-1      | "<sibling_review_id>"|
| no such sibling                                     | null                 |

Same shape for `mergeable_with_upper` (position_in_stack+1).

## reorderable

Source: `reviews_lifecycle.go:197-272` (handleReviewsReorder).
The handler enforces: branch has ≥2 reviews, each has at least one
patchset, and the requested order is contiguous.

For capabilities: reorderable iff `branchManifest != nil` and
`len(branchManifest.Reviews) >= 2`. Per-patchset gating is left to the
mutate endpoint (capabilities is "can the user even open the reorder
UI"; clicking through with no patchsets still 400s, which is fine).

## editable_comment_ids + deletable_comment_ids

Source: `comments_edit.go` / `comments_delete.go` — both require the
caller be the comment's author. Tombstoned (deleted) comments don't
appear in projection so they're trivially excluded.

`editable_comment_ids` = `deletable_comment_ids` = every comment in
the projection whose `c.Author == caller.ULID`.

## Caller=nil

When the request has no authenticated user (shouldn't happen — auth
middleware enforces — but the function is pure and should handle it),
every `can_*` returns false; every list field returns an empty list.

## can_bypass_approvals and can_skip_checks

Source: `land_gate.go` (`userLandPolicy` applies `owners_bypass`;
`canSkipChecks` allows `skip_checks`). The review bar offers either only
as an explicit owner bypass ("Land anyway"), never as the plain Land.

| status | caller write | caller is repo owner | owners_bypass | PR-synced | can_bypass_approvals | can_skip_checks |
|--------|--------------|----------------------|---------------|-----------|----------------------|-----------------|
| open   | yes          | yes                  | true          | no        | true                 | true            |
| open   | yes          | yes                  | false         | no        | false (site admin: true) | true        |
| open   | yes          | no                   | —             | no        | false                | false           |
| !open  | —            | —                    | —             | —         | false                | false           |
| —      | —            | —                    | —             | yes       | false                | false           |

`can_land` already counts the approval bypass, so the bar compares it with
the approval verdict (`approval`, `stack_approved`, judged with no bypass)
to tell a plain land from a bypassed one.

## can_review_pr

Source: `pr_review_handler.go` (`POST .../pr/review`). Approve or request
changes on the pull request a PR-synced review mirrors, as the caller's own
GitHub review. GitHub lets no one review their own pull request, so the
caller linked to the GitHub account that wrote the PR (matched by GitHub
user id, or by login without case where no id was recorded) is
left out. A caller with no linked GitHub account gets it; a missing token is
answered at click time (`github_user_auth_required`), not here. An approval
is also the caller's LGTM when `can_lgtm` is true (a writer who is none of
the review's authors), and Request changes withdraws it, so a writer's
Approve counts toward `min_lgtms` and `can_merge_pr`.

| status | caller write | PR-synced | caller's GitHub account wrote the PR   | can_review_pr |
|--------|--------------|-----------|----------------------------------------|---------------|
| open   | yes          | yes       | no (or none linked)                    | true          |
| open   | yes          | yes       | yes                                    | false         |
| open   | no           | —         | —                                      | false         |
| !open  | —            | —         | —                                      | false         |
| —      | —            | no        | —                                      | false         |

## can_merge_pr

Source: `pr_merge_gate.go` (`POST .../pr/merge`). Merge the pull request a
PR-synced review mirrors, on GitHub. The merge is held to the landing policy
a land of the review meets, so the flag asks the same approval evaluator as
`can_land`, with the owner bypass (`owners_bypass`) counted. The HTTP layer
then clears it while the review's required checks block a land or its CLA
waits. Any writer may merge, as any writer may land a contributor's lane.
`issue_required` never clears it: `[issues] require_fixes` does not apply to a
pull request, which names its issues on GitHub.

| status | caller write | PR-synced | approval policy met (or bypassed) | required checks and CLA pass | can_merge_pr |
|--------|--------------|-----------|-----------------------------------|------------------------------|--------------|
| open   | yes          | yes       | yes                               | yes                          | true         |
| open   | yes          | yes       | no                                | —                            | false        |
| open   | yes          | yes       | —                                 | no                           | false        |
| open   | no           | —         | —                                 | —                            | false        |
| !open  | —            | —         | —                                 | —                            | false        |
| —      | —            | no        | —                                 | —                            | false        |
