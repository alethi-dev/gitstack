---
title: Landing & cleanup
description: Land reviews onto the base branch and delete branches once their work is merged.
section: reference
date: 2026-07-17
tags: [landing, cleanup, cli]
---

# Landing & cleanup

Landing moves a review's content onto the base branch. Reviews land bottom-up,
so submitting one review lands everything below it too. Once every review on a
branch has landed, cleanup returns you to the base and removes the branch. This
page covers `gs submit`, undoing a land with `gs revert`, `gs cleanup`,
tagging a landed commit with `gs tag`, and the repo-wide `gs repo prune`.

## gs submit

Land a review, or the whole stack, onto the base branch.

```bash
gs submit [<review-id>]
gs submit --stack
```

| Flag | Description |
| --- | --- |
| `--stack` | Land the whole stack as one operation. |
| `-m`, `--message` | Commit message for the squash commit of the review you submit. Not with `--rebase` or `--stack`. |
| `--squash` | Land each review as one commit (the default). |
| `--rebase` | Land each review's commits as they are, on top of the base branch. |
| `--repo` | Repo name. Defaults to the repo inferred from origin. |

`--squash` and `--rebase` are mutually exclusive. With neither, each review
lands with its own strategy, which is squash by default.

History on every base branch is linear: a land puts commits on top of the
base and never makes a merge commit. `gs submit --merge` is refused with that
reason. A review created with `--merge` by an older gs lands as squash.

Reviews land bottom-up. Submitting review `rN` lands the contiguous prefix
`r1..rN`, so every review below `rN` has to be landable too. A review is
landable when all of the following hold:

- It has a pushed patchset.
- It meets the repo's landing policy. By default no LGTM is needed.
  [`.gitstack/policy.star`](/docs/writing-a-landing-policy) can require
  LGTMs from non-authors with write access, require every requested
  reviewer, hold owners to the same rules, and make the rules depend on
  what the review changes.
- If it changes an owner-controlled file (`.gitstack/policy.star` or
  `.gitstack/policy.toml`), it also has an LGTM from an
  [owner](/docs/configuration-and-files#repository-access) other than its
  author, unless an owner lands it under the owner bypass.
- The checks its policy asks for pass, on the commit being landed.
- You are allowed to land it. An owner can land anyone's review; a writer can
  land only their own.

See [Reviews](/docs/reviews) and
[Feedback & approvals](/docs/feedback-and-approvals) for how patchsets and LGTMs
work, and [Stacks & navigation](/docs/stacks-and-navigation) for how a stack is
ordered.

When a review falls short of the approval policy, `gs submit` refuses and says
what is missing and who can fix it:

```
gs: R3: needs 1 more LGTM (1 of 2) (no_lgtm)
next: ask a writer or owner to run gs review approve R3
```

`gs stack` shows the same thing on the review's row, for example
`needs 1 more LGTM (1 of 2)` or `waiting on dev2`.

A land moves the stack's [ready line](/docs/stacks-and-navigation#the-ready-line)
up to the reviews it lands, so a draft can land without a separate
`gs stack ready`. When the land's batch checks haven't run on its top commit,
GitStack asks the builders for them there, and `gs submit` waits for them
to report.

With no argument, `gs submit` lands the bottom review of the current branch.
With `--stack` it lands the whole stack as one operation: every review lands,
or, if any review is not landable, nothing does and the refusal names that
review. To land the part below a blocked review, submit the review just under
it, for example `gs submit r2`.

The review id is the global `r<n>` form from `gs stack`, described in
[Reference syntax](/docs/reference-syntax).

```bash
# Land the bottom review, then the rest of the stack
gs submit r1
gs submit --stack

# Land r1 and r2, with a chosen message for r2's squash commit
gs submit r2 -m "billing: subscriptions"

# Land r1 with its commits as they are
gs submit r1 --rebase
```

> [!tip] When the base branch has moved
>
> A stack still lands directly after the base moves, with squash or rebase:
> the server replays each review onto the new base tip for you. Only a
> genuine textual conflict stops the land (`behind_base`, naming the files).
> When that happens, run [`gs sync`](/docs/commits-and-syncing), resolve the
> conflict, push, then submit again.

Each commit a land creates names its review in a `Reviewed-on:` trailer, for
example `Reviewed-on: https://gitstack.sh/acme/api/reviews/R12`. Squash
commits carry it, and so does each commit a rebase land replays onto a new
base. A rebase land that fast-forwards keeps the review's own commits as
they are, without the trailer. To get from any landed commit to its review, run
[`gs review for <commit>`](/docs/reviews#gs-review-for).

A squash commit is authored by the review's author, whoever lands it. Its
email is the author's GitHub noreply address when their account is connected
to GitHub, else `<handle>@users.noreply.gitstack.sh` (a self-hosted server
uses its own host). GitStack is the committer. A rebase land keeps each
commit's own author, and so does the squash of a contributor's lane.

### When a land breaks the branch

A land does not wait for CI on the commit it creates. The default branch's
new commit runs the checks `push(p)` in
[`.gitstack/policy.star`](/docs/writing-a-landing-policy#checks-on-pushes)
asks for. When a land turns one of its checks with `on_fail = "revert"` red,
GitStack:

1. Waits for the commit's CI to finish, then re-runs the failed jobs once,
   to rule out a flaky test: GitHub Actions jobs (this needs the GitHub
   App's Actions read and write permission), Buildkite jobs, or a new
   request to a Webhook builder.
2. If they fail again and the commit before the land passed, reverts that
   land: it opens a `Revert: <title>` review for each landed review, on an
   `autorevert-<review ids>-<random>` branch, and lands it straight away, with no LGTM
   or checks. Each reverted review shows a Reverted strip with the failing
   checks and a link to the revert, and gets a comment from `auto-revert`.
3. If the commit before the land has no result, because a newer land
   cancelled its CI run, re-runs CI on earlier land commits until it finds
   the last green one, then reverts the land right after it. An earlier
   commit's failure counts only once a re-run confirms it.

A check that failed while setting up never tested the land, so GitStack
doesn't count it as a failure: it runs it again. A failed step counts as
setup only when it is one of the runner's own steps, an unnamed
`actions/checkout`, `actions/cache` or `actions/setup-*` step (or
`oven-sh/setup-bun`), or a step whose name starts with `Setup: `. A step
you named yourself, such as `name: Set up Go` with `uses: actions/setup-go`,
counts as a real failure, and so does every other step. On Buildkite, a
job counts as setup when it exits with status `75`, which your pipeline's
scripts use for setup failures alone (see
[CI with Buildkite](/docs/ci-with-buildkite#when-the-default-branch-goes-red)).
If setup keeps failing, GitStack comments and reverts nothing. The
exception is a land that changes a file CI setup reads: anything under
`.github/` or `.buildkite/`, a Buildkite pipeline file at the root
(`buildkite.yml`, `.yaml` or `.json`) or in `buildkite/` (`pipeline.yml`,
`.yaml` or `.json`), or a `go.mod`, `go.work`, `.nvmrc`, `.node-version`,
`.tool-versions`, `package.json`, `bun.lock`, `bun.lockb` or `Dockerfile`.
Such a land may have broken setup itself, so its
setup failures count as real failures, and it is reverted like any other.

GitStack only comments, and reverts nothing, when the failed checks can't be re-run (the App lacks
the Actions permission, or the check comes from another CI); when the land
that broke the branch is itself a revert; when its
revert conflicts with later lands; or when CI gives no answer within two
hours. If a newer commit on the branch passes before the revert lands,
the branch was fixed forward, and nothing is reverted. A check without
`on_fail = "revert"` shows red and reverts nothing, and so does every check
of a land whose `push(p)` failed ("policy broken"). To bring a reverted
change back, fix it and land it again.

After the final review lands, `gs submit` reconciles your local checkout: the
branch resets to the new base tip and the manifest refreshes, so you do not have
to run `gs sync` by hand. If a landed review rebased the reviews above it, the
reconcile surfaces any that now need a rebase. The reconcile needs a clean
working tree. With uncommitted changes the land still goes through: gs exits 0,
prints `landed; your local checkout was not updated (uncommitted changes)`,
and leaves the checkout as it was. Commit or stash the changes, then run
`gs sync`.

## gs revert

Undo landed reviews with a new stack that reverts them.

```bash
gs revert <review-id>...
gs revert --branch <name>
gs revert --continue
gs revert --abort
```

| Flag | Description |
| --- | --- |
| `--branch` | Revert every landed review on this branch. Not with review ids. |
| `--as` | Name for the new revert branch. Defaults to `revert-<ids>`. |
| `--continue` | Resume a revert paused on a conflict. |
| `--abort` | Drop a paused revert and return to the branch you started on. |
| `--repo` | Repo name. Defaults to the repo inferred from origin. |

`gs revert` leaves the base branch's history as it is. It makes a new branch
at the tip of the default branch, adds one commit per review that undoes the
review's landed change, carves each commit into a `Revert: <title>` review,
and pushes.

```bash
# One landed review
gs revert r12

# A set of reviews
gs revert r12 r13 r15

# Every review that landed from a branch
gs revert --branch add-billing
```

The new branch is named `revert-` followed by the review ids, lowercased and
in number order, so `gs revert R15 R12` makes `revert-r12-r15`. With `--branch` it
is `revert-<branch>`, here `revert-add-billing`. Pass `--as <name>` to pick
the name yourself. gs switches you to the new branch.

The review that landed last is reverted first, at the bottom of the new
stack. When the push is done, gs lists the reviews and what to run next:

```
reverted 2 landed review(s) onto revert-r12-r13:
  Revert: billing: proration service  (was R13)
  Revert: billing: subscription model  (was R12)
next: gs submit --stack   (after LGTM) to land the revert
```

The landing policy's LGTMs and checks apply to the revert stack as they do
to any stack, and `gs submit --stack` lands it once they pass.

gs refuses to start when the working tree has uncommitted changes, when
another gs operation is paused, or when the current branch has carved
reviews you haven't pushed, since switching away would strand them. Every
review you name must have landed on the default branch. A review that is
still open or was abandoned is refused, and so is one that landed into
another base branch.

How a review is reverted depends on how it landed:

- **Squash.** gs reverts the review's squash commit.
- **Rebase.** gs reverts all of the review's landed commits as one commit,
  with the message `Revert "<title>"` and a
  `This reverts commits <base>..<tip>.` line. A rebase land from before GitStack recorded where
  a land starts is refused when the commits below its landed commit don't
  match the review's own (a commit may have been dropped as it landed); the
  refusal says to revert it by hand.
- **Merge commit**, from before history went linear. gs reverts it against
  its first parent.

A revert that conflicts with later work pauses, as a conflicted rebase
does:

```
gs: reverting R12 hit a conflict (later work changed the same lines)
  next: resolve, gs add <files>, then gs revert --continue   (or 'gs revert --abort' to discard)
```

Resolve the files, `gs add` them, and run `gs revert --continue`. gs
finishes that revert, reverts the rest, then carves and pushes. To give up
instead, `gs revert --abort` deletes the revert branch, which was never
pushed, and returns you to the branch you started on. `gs status` shows the
paused revert until you do one or the other. gs makes the revert commits
without running the repo's commit hooks.

Reverting a review never reopens the issues its stack closed with
[`--fixes`](/docs/reviews#gs-review-create). Reopen one yourself with
[`gs issue reopen`](/docs/issues) when its fix is gone.

The automatic revert in
[When a land breaks the branch](#when-a-land-breaks-the-branch) makes the
same `Revert: <title>` reviews, on an `autorevert-<review ids>-<random>`
branch, and lands them at once without LGTMs or checks. A stack from
`gs revert` waits for its LGTMs and checks instead. Either way, to bring the
change back, fix it and land it again as a new review.

## gs cleanup

Return to the base branch and delete a branch whose reviews have all landed.

```bash
gs cleanup [<branch>]
```

| Flag | Description |
| --- | --- |
| `--dry-run` | Report whether the branch is fully landed (exit 0 when it is) and what cleanup would delete. Deletes nothing. Squash-aware, unlike `git branch --merged`. |
| `--keep-remote` | Delete the local branch but keep the remote branch. |
| `--discard-unlanded` | Force-delete a named local junk branch whose content has not landed. Prints what it discards. Never touches the remote. |
| `--force` | Delete the remote branch even when the server reports zero reviews for it. |
| `--force-base` | Reset a diverged base branch to origin even when gs cannot confirm its unique commits landed. |
| `--base` | Base branch to return to. Defaults to the remote HEAD or `main`. |
| `--remote` | Remote name. Defaults to `origin`. |
| `--repo` | Repo name. Defaults to the repo inferred from origin. |

The bare form cleans the current branch. It returns you to the base branch, then
deletes the local and remote branch once the server confirms every review on it
landed or was abandoned. Pass a branch name to clean a different branch from
anywhere. That form never moves HEAD or touches your working tree, so it also
works when only the remote branch is left after the local one is gone.

Landing the whole stack from a review page offers a **Delete branch** box,
checked by default. It deletes the branch on GitStack, and on the GitHub mirror
when the repo has one, as part of the land. Your local branch stays until you
run `gs cleanup`.

When cleanup refuses and deletes nothing, it exits non-zero and names the
reason. That covers a branch that still has open reviews, and a remote-only
branch the server has no reviews for, since gs cannot confirm its work landed.
Pass `--force` to delete that remote branch anyway. A branch that is already
gone, or a run with `--keep-remote`, still exits 0.

```bash
# Confirm the branch is landed, then clean it up
gs cleanup --dry-run
gs cleanup
```

`--dry-run` is the authoritative "is this branch fully landed" check. It exits 0
only when every review has landed or been abandoned and the branch's content is
on the base, and it prints what a real run would delete (including a remote it
would keep for lack of server review state). Use it in scripts instead of
`git branch --merged`, which reports false negatives after a squash-land.

Cleanup fast-forwards your local base branch to origin as it returns you there.
When a squash-land rewrote a commit you had made directly on the base, the local
base can diverge from origin. Cleanup reconciles it when it can confirm the local
commits are already upstream. When it cannot, it refuses and prints a recovery
hint. Pass `--force-base` to reset the base to origin anyway.

> [!warn] Junk branches and worktrees
>
> Use `--discard-unlanded` only for a branch you mean to throw away, such as a
> stray experiment never carved into reviews. It bypasses the content check but
> still refuses an open review or a branch checked out in a worktree. Cleanup
> refuses any branch that is checked out in a worktree and names the path; switch
> away or remove that worktree first.

## gs tag

Tag a landed commit, such as a release, and push the tag.

```bash
gs tag <name> [<rev>] [-m <message>] [-a] [-s]
gs tag -d <name>
gs tag [-l <pattern>...]
```

| Flag | Description |
| --- | --- |
| `-m`, `--message` | Make an annotated tag with this message. |
| `-a`, `--annotate` | Make an annotated tag. Without `-m`, git opens your editor for the message. |
| `-s`, `--sign` | Make a signed tag with your own git signing setup. |
| `-d`, `--delete` | Delete the tag on the server, then in this clone. Needs owner access on the repo. |
| `-l`, `--list` | List tags, optionally matching the patterns given. |

`<rev>` defaults to `HEAD`. gs makes the tag with your local git, so annotations
and signatures use your own key and config, then pushes that one tag. A tag you
already made with `git tag` is pushed as it is, as long as it points at the
commit you name. `gs tag` with no arguments lists tags, as `git tag` does.

```bash
# After the release stack lands, tag main's new tip
gs tag v1.2.0 origin/main -m "1.2.0"
```

A tag is a release marker, so the server holds every tag to a few rules:

- **Landed commits only.** The tag must name a commit on the default branch, or
  on a branch that carries no stack (a release branch such as `release/1.x`). A
  commit that is only in an open review gets a new id on the next restack, so
  the server refuses it (`tag_unlanded`). Land the review first, then tag the
  landed commit: `gs tag <name> origin/<default>` tags the default branch's tip.
- **Tags never move.** Pushing a tag that already exists is refused
  (`tag_exists`), even with a forced `git push`. To fix a wrong tag, a repo
  owner deletes it with `gs tag -d` and you tag again.
- **Owners delete.** Writers create tags. Deleting one needs owner access on
  the repo (`tag_delete_owner`).
- **No lane tags.** A contributor pushing through a lane cannot push tags.
- **Tags travel alone.** A push that carries tags carries nothing else, and at
  most 100 of them.

When the server refuses, gs deletes the tag it just made in your clone, so the
clone and the server agree, and prints the refusal with the command to run next.

With `--json`, `gs tag <name>` prints `{"name", "object", "commit",
"annotated"}`: `object` is the tag object for an annotated tag and the commit
for a lightweight one.

On a repo with a GitHub mirror, each new tag is pushed to GitHub too, so
workflows that run on `push: tags` fire. gs only creates a tag GitHub lacks and
never forces one there. See [gs repo resync-github](/docs/repo-lifecycle#gs-repo-resync-github)
for a tag that differs on GitHub.

## gs repo prune

Delete every branch already merged into the default branch, across GitStack and
its GitHub mirror.

```bash
gs repo prune [<ns>/<name>]
```

| Flag | Description |
| --- | --- |
| `--dry-run` | Show the plan and delete nothing. |
| `--keep` | Glob of branches to never delete, on top of the repo's `[prune]` keep list. Repeatable. |
| `-f`, `--force` | Skip the confirmation prompt. |
| `--json` | Print the plan as JSON and exit. Deletes nothing. |

`gs cleanup` handles one branch against the GitStack origin. `gs repo prune` is
the repo-wide sweep. In one server-side pass it deletes branches merged into the
default branch from both the GitStack bare repo and the linked GitHub mirror. It
computes the plan first, shows it, asks for confirmation, then deletes. The
default branch and any branch backing an open review are never deleted.

A branch like `staging` that is often level with the default branch counts as
merged, so a prune would delete it. To keep it for everyone, list it in the
`[prune]` table of
[`.gitstack/policy.toml`](/docs/configuration-and-files#gitstackpolicytoml):

```toml
[prune]
keep = ["staging", "release/*"]
```

The plan names the branches the policy kept.

A branch counts as merged when its tip is already on the default branch, or
when its changes landed there as other commits, as a squash merge on GitStack
or GitHub leaves them. Prune finds the commit on the default branch that holds
every change the branch makes and names it in the plan (`squash-merged in
<sha>`), even if later commits reworked the same lines. A branch with any
change the default branch never had is kept.

On a GitHub-linked repo, prune also removes a GitStack copy that fell behind a
merged pull request: the copy is an earlier state of the PR's branch, and the
PR's final head landed. The plan shows these as `stale copy of PR #<n>`.

Prune only deletes a branch at the commit it checked. When GitHub has a merged
branch at a different commit than GitStack, prune keeps it on both sides and
lists it in the plan. Without
an argument it targets the repo inferred from origin. See
[Repo lifecycle](/docs/repo-lifecycle) for the surrounding repo commands.

```bash
# Preview, also protecting hotfix branches this once, then prune for real
gs repo prune --dry-run --keep 'hotfix/*'
gs repo prune --keep 'hotfix/*'
```

> [!info] Access and confirmation
>
> Pruning needs write access on the repo. In a non-interactive session without
> `--force`, the command refuses rather than block on the prompt. The report
> notes where each branch lived, either GitStack and GitHub or GitStack only.
