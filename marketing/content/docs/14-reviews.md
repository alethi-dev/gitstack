---
title: Reviews
description: Carve, split, fold, reorder, and rebase the reviews that make up a stack, and decompose a branch automatically with autostack.
section: reference
date: 2026-07-17
tags: [reviews, stacks, cli]
slug: reviews
---

# Reviews

A branch holds a stack of reviews, and each review is a contiguous slice of
commits. The `gs review` subtree is how you shape that stack after the commits
exist: carve a range into a review, split one in two, fold two into one, reorder
them, or rebase them onto a new base. This page covers the shape-changing verbs
plus the read-only inspectors (`show`, `diff`, `for`, `list`) and
`gs autostack`, which builds the whole stack for you.

Every command below accepts `--repo <name>` (default: inferred from the origin
remote) and the shared output flags (`--plain`, `--json`, `--no-color`,
`--verbose`) documented in [CLI conventions](/docs/cli-conventions). Review ids
like `r1` and commit refs like `c3` follow the forms in
[reference syntax](/docs/reference-syntax). To carve a single commit into a
review in one step, use `gs commit --review -t`, documented in
[commits and syncing](/docs/commits-and-syncing).

## gs review create

Carve a new review out of a range of commits. Pushes automatically unless you
pass `--no-push`.

```bash
gs review create [options] [range]
```

| Flag | Description |
| --- | --- |
| `--title`, `-t` | Review title. For a single-commit range it defaults to the commit subject; for a multi-commit range a title is required. |
| `--last N` | Use the last N uncovered commits as the range instead of a positional argument. |
| `--fixes <ref>` | Issue this stack fixes, as a reference (`I12`, `#12`; repeatable). The issue closes when every review on the branch is landed or abandoned. Add or remove one later with [gs stack fixes](/docs/stacks-and-navigation#gs-stack-fixes). |
| `--base <branch>` | Branch the stack lands into, when it is not the repo's default branch. Only on a branch's first review. See [Stacks that land into another branch](#stacks-that-land-into-another-branch). |
| `--automerge` | Land the whole stack automatically once every review is approved and CI is green. Turns on when the stack is pushed; `--automerge=false` turns it off. See [gs stack automerge](/docs/stacks-and-navigation#gs-stack-automerge). |
| `--no-push` | Carve the review locally without pushing. Push when ready. |
| `--allow-dirty` | Push even when the tree has uncommitted or untracked changes. They stay local. |
| `--description <text>` | Stack description (Markdown). Set only when the stack has none yet. |
| `--description-file <path>` | Read the stack description from a file, or from stdin with `-`. |
| `--squash` | Land the review as one commit (the default). |
| `--rebase` | Land the review's commits as they are, on top of the base branch. |

The `[range]` argument selects the commits to carve. Omit it and `create` uses
the uncovered commits above the last review. See
[reference syntax](/docs/reference-syntax) for the full range grammar. The
landing-strategy flags (`--squash`, `--rebase`) are mutually exclusive and are
covered in [landing and cleanup](/docs/landing-and-cleanup).

Pushing happens in two moves. The first `create` on a fresh branch pushes the
branch when the server is missing the commits. The `create` whose range reaches
the branch tip pushes the manifest and allocates patchset 1 for every review
carved on the branch. A mid-stack carve (one that leaves uncovered commits above
it) cannot push its manifest yet, so it prints `push deferred` and waits for the
carve that reaches the tip.

```bash
# Carve the bottom two commits, then the rest of the branch.
gs review create c1..c2 -t "billing: subscription model"
gs review create -t "billing: POST /api/billing endpoint" --fixes I214
```

Each new review prints its web address on the line after `created`, alone on
its line, so a terminal or a tool reading the output can open it:

```
created R12 (position 2)
https://gitstack.sh/acme/web/reviews/R12
```

`--description` writes the stack description, the text
[`gs stack describe`](/docs/stacks-and-navigation) sets, in the same step. A
description belongs to the whole stack, so it is written only when the stack
has none yet; otherwise the create keeps the existing one and says so. The
review is created either way. Under `--json`, `create` prints
`{"review_id", "url", "position", "push"}`; see
[CLI conventions](/docs/cli-conventions#json-output-and-errors).

> [!warn] --no-push carves can be lost on a branch switch
>
> An unpushed carve lives only in the local manifest. If you `gs checkout r1`
> or switch branches before pushing, the deferred carves can be dropped. Push
> the manifest (`gs push`, or the final `create`) before any `gs checkout rN`.

### Stacks that land into another branch

A stack lands into the repo's default branch unless its first review names
another with `--base`, such as a release branch:

```bash
gs worktree add fix-1.x --base origin/release/1.x
gs review create -t "auth: reject empty passwords" --base release/1.x
```

Start the branch on the base, as `gs worktree add --base` does. A branch built
on the default branch is refused, since its reviews would carry the default
branch's commits into the base. Later reviews inherit the base, `gs submit`
lands into it, `gs sync` restacks onto it, and `gs stack` prints
`lands into release/1.x`.

The base must exist on the server and cannot be the stack's own branch, a
branch with an open stack of its own, or a branch GitHub manages
(`[mirror] github_managed` in `.gitstack/policy.toml`). `--base` on a branch that already has
reviews is refused; move an existing stack with
[`gs review rebase --stack --onto`](#gs-review-rebase). Every machine that
touches the stack needs gs 0.7.0 or newer, since an older gs fails on the
manifest with `unknown field "base"`.

## gs review split

Split one review into two at a commit. The `--at` commit becomes the tip of the
named review; the commits above it form a new review on top. Pushes the updated
manifest automatically unless you pass `--no-push`.

```bash
gs review split [options] <review-id>
```

| Flag | Description |
| --- | --- |
| `--at` | Endpoint to split at (`c<n>`, a sha, or `HEAD~k`). |
| `--title`, `-t` | Title for the new upper review. Defaults to the subject of its top commit. |
| `--no-push` | Split in the local manifest only. Push when ready. |
| `--allow-dirty` | Push even when the tree has uncommitted or untracked changes. They stay local. |

The lower review keeps its id and its title. The new upper review is created
with the subject of its top commit as the title, so it is never carved empty.
Pass `-t` to set a better one at split time, or fix it afterward with
`gs review retitle`.

```bash
gs review split r2 --at c4 -t "api: pagination"
```

> [!warn] Split is measured against the pushed tip
>
> The server validates `--at` against the review's pushed tip. If the review
> has local commits above its pushed tip that you have not pushed yet, a valid
> split point can be rejected as if it were the tip. Run `gs push` first, then
> split.

## gs review show

Show a review's details: title, author, reviewers, state, and patchsets.

```bash
gs review show [<review-id>]
```

This command takes no flags beyond the shared `--repo`. Omit the review id to
show the review at HEAD.

```bash
gs review show r1
```

## gs review diff

Show a review's patch. Omit the id to diff the review at HEAD.

```bash
gs review diff [<review-id>]
```

| Flag | Description |
| --- | --- |
| `--patchset N` | Show a specific patchset (default: the latest). |

```bash
gs review diff r2 --patchset 1
```

## gs review for

Find the review that landed a commit. Prints its id, title, status, and URL.

```bash
gs review for <commit>
```

`<commit>` is a SHA, full or abbreviated, from `git log`, `git blame`, or the
GitHub mirror, or any revision your clone resolves (`HEAD~2`, a tag). It works
for every land kind: a squash commit, any commit a rebase land carried in,
including one in the middle of the review, and a merge commit from before
history went linear. A commit that did not
land through a review (pushed straight to the branch, or from before the repo
moved to GitStack) exits non-zero with that message. `--json` prints the
answer as JSON.

```bash
gs review for 4b3316fa
```

```
R12 billing: proration service
status: landed (squash) 2026-10-13T15:04:05Z
url: https://gitstack.sh/acme/api/reviews/R12
commit: 4b3316fa1c2e is the review's landed commit
```

Commits a land creates also carry a `Reviewed-on:` trailer with the review's
URL; see [gs submit](/docs/landing-and-cleanup#gs-submit).

## gs checks

Show the checks on a commit: the ones GitStack asked a builder for, their
state and their links.

```bash
gs checks [<rev>] [--wait] [--timeout 30m]
```

| Flag | Description |
| --- | --- |
| `--wait` | wait until every requested check finishes; exit non-zero if one failed |
| `--timeout` | with `--wait`, how long to wait at most (default 30m) |
| `--repo` | repo name (default: infer from origin) |

`<rev>` is any revision your clone resolves, or a full SHA without a clone,
and defaults to `HEAD`. A branch name means the branch's tip on the server,
so `gs checks main` shows the latest land even when your local `main` is
behind; gs prints both commits when they differ. It needs no review, so it shows what `push(p)` in
`.gitstack/policy.star` asked for on the default branch after a land, on a
tag, or on any other branch:

```
$ gs checks main
checks on 4f2a91c
  passing build-and-test by gha on_fail=revert  https://github.com/acme/api/actions/runs/812
  running e2e by gha
  failing deploy-preview (not requested)
```

Each check reads `requested`, `running`, `passing`, `failing`, `skipped`,
`error` or `cancelled`. A run no request asked for, such as a workflow's own
`on: push` trigger, shows `(not requested)`: it never gates a land or starts
a revert, and `--wait` ignores it. When `push(p)` failed on the commit,
`gs checks` prints `policy broken on main` with the error and the line of
the script, and nothing ran. With `--wait`, a policy broken commit exits
non-zero at once.

To run a review's failed or errored checks again on the same commit, after
a flaky failure, use `gs checks rerun [R<n>]` (default: the top review of the
current branch). It sends each one back to the builder that ran it, and
`gs submit` then waits for the new runs:

```
$ gs checks rerun R12
rerunning on R12: test (gha)
next: gs submit R12   (waits for the checks, then lands)
```

The review page shows the same checks for a review, under its status
button. The button reads **Approved** once the review meets the landing
policy, and otherwise names what it waits on: **Needs approval**,
**Checks running**, **1 check failing**, **Waiting on triage** for a verdict
that depends on a check the policy reads, or **Policy broken**.

## gs review ci

Run a review's checks without landing it, or approve CI on a contributor's
lane.

```bash
gs review ci [<review-id>]
gs review ci [<review-id>] --cancel
gs review ci <review-id> --allow-ci-changes [--tip <sha>]
```

| Flag | Description |
| --- | --- |
| `--cancel` | Cancel the checks running on the review. On a lane, also withdraw the approval. |
| `--allow-ci-changes` | Approve a lane whose change edits the CI it runs. |
| `--tip` | With `--allow-ci-changes`, the tip gs warned you about, when gs could not save it. |
| `--repo` | Repo name. Defaults to the repo inferred from origin. |

Omit the review id to use the review at HEAD. `--json` prints the server's
answer.

On a review on one of the repo's own branches, `gs review ci` does what
**Run checks** on the review page does. GitStack runs `.gitstack/policy.star`
on the stack now and asks the repo's builders for every check it wants that
no one has asked for yet. Batch checks go to the tip of the stack's
[ready line](/docs/stacks-and-navigation#the-ready-line), and per-review
checks to each ready review (see
[Builders](/docs/builders#when-gitstack-asks)). gs prints the review, its tip
and each check it asked for:

```
$ gs review ci R12
CI requested for R12 at 3f9c2a1
  build requested
next: gs submit R12 once checks pass
```

Asking again for the same tip asks for nothing new and prints
`CI already requested for R12 at 3f9c2a1`. A draft is refused (`not_ready`)
until you mark it ready with `gs stack ready`, and a repo with no builder is
refused (`ci_unavailable`).

You don't need it before a land, because when the batch checks haven't run
on the top commit of the reviews you submit,
[`gs submit`](/docs/landing-and-cleanup#gs-submit) asks for them there,
waits for them to pass, and lands. Use `gs review ci` when you want the
results before you submit.

For a GitHub Actions builder, GitStack pushes the commit under test to the
GitHub mirror on a branch of its own, `gitstack/ci/<request id>`, and runs
the workflow there. It deletes that branch once the checks finish, the
request is cancelled, or the builder's timeout passes. Buildkite and webhook builders get the request
directly, with no branch made for them. GitStack keeps the `gitstack/ci/`
names for these runs, so it refuses a push of a branch named
`gitstack/ci/...`.

`--cancel` stops the review's own per-review checks and the stack's batch
checks at or above it, on every builder. A check that was asked for but not
sent yet is dropped. gs prints each one it stopped,
or `no CI running on R12 at 3f9c2a1`.

On a review from a contributor's lane, or a pull request from a fork,
checks run only when someone with write access lets them. There,
`gs review ci R123` is that approval. It runs the checks on the review's
latest tip and lands nothing, and gs prints `approved CI for R123 at <tip>`
and the checks it asked for. On a lane, anyone without write access is
refused with `a maintainer approves CI for a contributor's lane`.

An approval covers one tip, so each new patchset needs a new approval. If
the contributor pushes while you approve, gs refuses with
`R123 moved to a new patchset` and points you to `gs review diff R123`. On a
lane, `--cancel` also withdraws the approval.

When the review changes files CI runs (anything under `.github/` or
`.buildkite/`, a Buildkite pipeline file, or a tool version file such as
`go.mod`), gs lists them and approves nothing:

```
$ gs review ci R123
warning: this review changes the CI you are about to run
  .github/workflows/ci.yml  +3
gs: CI not approved
next: gs review diff R123, then gs review ci R123 --allow-ci-changes
```

Read the change, then run `gs review ci R123 --allow-ci-changes`. It approves
the tip gs warned you about and never a newer one, so if the contributor
pushed since, gs refuses, and a plain `gs review ci R123` lists the new tip's
files. When gs could not save which tip it warned you about, it says so and
its `next:` line adds `--tip <sha>`. Pass that with `--allow-ci-changes`. See
[Taking contributions](/docs/taking-contributions#approve-ci-for-a-contributors-change)
for the same flow on the review page.

On a review on the repo's own branches, `gs checks run [<review-id>]` asks
for the same checks as `gs review ci`, with these differences:

| | `gs review ci` | `gs checks run` |
| --- | --- | --- |
| No review id | The review at HEAD | The top review of the current branch |
| A lane or a fork's pull request | Approves its CI | Refused (`lane_ci`, `pr_ci`) |
| Cancel | `--cancel` | None |

Use `gs checks run` to start checks on your own stack from anywhere on it,
and `gs review ci` to approve a contributor's CI or to cancel checks.

## gs review retitle

Change a review's title. Aliased as `gs review edit`.

```bash
gs review retitle [options] <review-id>
```

| Flag | Description |
| --- | --- |
| `--title`, `-t` | New review title. |

Omit `-t` and `gs` opens your editor to write the title.

```bash
gs review retitle r3 -t "auth: rotate refresh tokens"
```

## gs review fold

Fold two adjacent reviews into one. Pass the lower review first, then the upper.
Pushes the updated manifest automatically unless you pass `--no-push`.

```bash
gs review fold [options] <lower-review-id> <upper-review-id>
```

| Flag | Description |
| --- | --- |
| `--no-push` | Fold in the local manifest only. Push when ready. |
| `--allow-dirty` | Push even when the tree has uncommitted or untracked changes. They stay local. |

The two reviews must sit next to each other in the stack; you cannot fold across
a review in between.

```bash
gs review fold r1 r2
```

## gs review reorder

Reorder the reviews in the stack. List every review in the stack in the new
bottom-up order. Pushes the updated manifest automatically.

```bash
gs review reorder <review-id> <review-id> ...
```

This command takes no flags beyond the shared `--repo`. Give the full order, not
a partial move: the ids you pass become the stack, bottom first.

```bash
# Move r3 to the bottom of a three-review stack.
gs review reorder r3 r1 r2
```

## gs review rebase

Rebase a review, or the whole stack, onto another branch. The rebase runs on the
server.

```bash
gs review rebase [options] [<review-id>]
```

| Flag | Description |
| --- | --- |
| `--stack` | Rebase every review in the stack. |
| `--onto` | Target branch to rebase onto. |

Pass a review id to rebase one review, or `--stack` to move the whole stack.
`--onto` names the branch to land on.

```bash
gs review rebase --stack --onto main
```

## gs review abandon

Abandon a review. The commits stay in your local history; the review is closed
on the server.

```bash
gs review abandon [options] <review-id>
```

| Flag | Description |
| --- | --- |
| `--reason` | Reason for abandoning, recorded on the review. |

```bash
gs review abandon r4 --reason "folded into r2"
```

## gs review list

List reviews. By default it shows open reviews where you are the author or a
reviewer.

```bash
gs review list [options]
```

| Flag | Description |
| --- | --- |
| `--all` | Include merged and abandoned reviews (default: open only). |
| `--mine` | Reviews you authored. |
| `--reviewing` | Reviews you are a reviewer on. |
| `--status` | Filter by state: `open`, `merged`, or `abandoned`. |
| `--branch` | Filter to one branch. |
| `--author` | Filter by author ULID. |

```bash
gs review list --mine --status open
gs review list --branch add-billing --all
```

## gs autostack

Decompose the current branch into a clean stack of reviews in one command.
Autostack proposes a split, validates it against the repo's build, test, and
format commands, applies fixes across a few rounds, then carves and pushes the
reviews.

```bash
gs autostack [options]
```

| Flag | Description |
| --- | --- |
| `--reset` | Abandon the branch's existing reviews and re-autostack a pushed branch. |

Autostack needs a clean working tree. It rewrites the branch in place to lay
out the new stack, then pushes the branch, creates the reviews, and pushes the
manifest. If the split flagged any open questions, they are posted as comments
on the reviews. When it finishes it prints the branch, the review ids, and the
count of flagged questions.

If the branch already has reviews, autostack refuses so it does not clobber
existing work. Re-run with `--reset` to abandon those reviews and rebuild the
stack from scratch.

```bash
gs autostack
gs autostack --reset
```

> [!warn] Autostack rewrites the branch
>
> Because it lays out a new commit sequence, autostack rewrites the branch in
> place (a force-push on `--reset`). It saves the previous tip at
> `refs/autostack/backup/<branch>` so you can recover if something goes wrong
> mid-run.

## Where to go next

| Page | What it covers |
| --- | --- |
| [Commits and syncing](/docs/commits-and-syncing) | commit, amend, push, and the one-step `--review` carve |
| [Stacks and navigation](/docs/stacks-and-navigation) | reading the stack and moving between reviews |
| [Feedback and approvals](/docs/feedback-and-approvals) | comments, replies, resolve, and approve |
| [Landing and cleanup](/docs/landing-and-cleanup) | submitting reviews and the landing strategy flags |
