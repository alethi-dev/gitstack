---
title: Stacks & navigation
description: Read the stack, move between reviews, commits, and branches, and manage linked worktrees with gs-aware branch safety.
section: reference
date: 2026-07-17
tags: [stacks, navigation, worktrees, cli]
---

# Stacks & navigation

A branch holds a stack of reviews. The commands here show that stack and move
you around inside it: jump to a review or a commit, switch branches, and open
linked worktrees that stay inside the GitStack model. They all read the local
manifest, so run them from a checkout of a GitStack repo. The global flags
`--json`, `--plain`, and `--verbose` work on every command below (see
[CLI conventions](/docs/cli-conventions)).

## gs stack

Show every review on the current branch, top of the stack first.

```bash
gs stack [--commits]
```

Running `gs` with no arguments prints this same view.

| Flag | Description |
| --- | --- |
| `--commits` | show each commit and which review covers it |

Each row is one review. A `>` marks the review that HEAD sits on. The columns
are the review id, its state, the title, the latest patchset (`psN`), and the
review's most pressing metric. States read as:

| State | Meaning |
| --- | --- |
| `draft` | above the stack's [ready line](#the-ready-line), or has local unpushed commits or unresolved threads |
| `review` | ready, and waiting on what the landing policy asks for |
| `approved` | meets the landing policy and can land |
| `merged` | landed on the base branch |
| `abandoned` | closed without landing |
| `unknown` | a signal could not be fetched, so the state is undetermined |

A dashed line parts the drafts above the ready line from the ready reviews
below it. The metric column shows the open thread count when threads are
waiting for a reply, then what the policy still needs, otherwise the LGTM
count. Threads win, because they need your attention first. A line under a
review lists each need or `policy.star` warning the metric can't fit. The
final line is a `next:` hint: `gs push` when the branch has unpushed work,
or `gs submit rN` when an approved review can land.

The counts come from the server with the stack itself. If the server does not
report one (an older server, or a review it could not read), the review's state
reads `unknown` and a warning line names the review and the missing signal. The
metric column shows `?` in place of the missing count, unless a checks state is
already occupying that column, since checks take priority there. A `?` never
means zero: it means gs was not told, so it will not claim a state it cannot
verify, and it withholds the `gs submit` hint for any batch that would include
the affected review. Re-running `gs stack` retries the fetch; if the server
predates stack-signal support the counts stay unknown until it is upgraded.
With `--json`, an unknown count is `null` rather than a number and the same
warnings are listed in a top-level `warnings` array.

```bash
$ gs stack
> R4  draft     billing: settings UI                 ps1
  ╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌
  R3  approved  billing: POST /api/billing endpoint  ps2  LGTM 1
  R2  review    billing: subscription store          ps1
  R1  merged    billing: subscription model          ps1
next: gs submit R3
```

Review ids print in uppercase (`R3`), but you can type them in either case
wherever a command takes one (`r3` and `R3` are the same review). Ids are
global and never renumber, so copy them from this view rather than guessing.
See [Reference syntax](/docs/reference-syntax) for the full ref grammar.

## gs stack --commits

The commit-centric view. It lists commits instead of reviews and draws which
review covers each one.

```bash
gs stack --commits
```

Commits are numbered `c1` through `cN` oldest-first, so `c1` is the oldest
commit above the base and the numbers stay stable as you read down. Bracket art
groups the commits that belong to each review, an `@` marks the commit HEAD
points at, and the base branch sits on the `═══` row at the bottom. Commits that
no review covers are labelled `uncovered`.

```bash
$ gs stack --commits
  @ c3  a1b2c3d  billing: POST /api/billing  ──  R3  [approved]  billing: POST endpoint
    c2  d4e5f6a  billing: subscription store ──  R2  [review]    billing: store
    c1  9f8e7d6  billing: subscription model ──  R1  [merged]    billing: model

  ═══ main  0011223  origin/main
```

Use this view to carve commits into reviews bottom-up. The `cN` labels are the
endpoints you pass to `gs review create` and `gs checkout`.

## The ready line

Each stack has a ready line. The reviews below it are ready, and only
ready reviews have their checks started, notify their requested reviewers,
and show on other people's dashboards. The reviews above it are drafts:
anyone can still read, comment on and LGTM them, and GitStack still runs
the landing policy on them, so `gs push` prints their verdicts. A new
review starts above the line, whoever pushed it, a person or an agent; a
review imported from a GitHub pull request is always ready. Pushing a
ready review keeps it ready, and asks for its checks again.

`gs stack` draws the line as a dashed row, and tags each draft `draft`. On
the web, the stack view and the review page's stack rail show drafts as
dashed rows tagged **Draft**. There, **Ready through here** on a draft
moves the line up to it, and **Back to draft** on a ready review moves it
below. Moving the line down happens at once, with an undo toast; the
checks it no longer needs are cancelled once the toast is gone, and an
undo notifies no one again.

`gs submit` moves the line up to the reviews it lands. Anyone who can push
to the stack can move it, agent tokens included.

## gs stack ready

Mark a review and every review below it ready.

```bash
gs stack ready [rN]
```

| Flag | Description |
| --- | --- |
| `--repo` | repo name (default: infer from origin) |

With no review, it marks the top of the current stack ready. It prints one
line; `--verbose` adds one line per review:

```bash
$ gs stack ready R3 --verbose
R2 to R3 ready; 1 reviewer notified
  R2  notified dana
  R3  no requested reviewers
```

A review that was ready a moment ago and is ready again within the undo
window notifies no one again: `--verbose` shows it as
`ready again, no one notified again`.

## gs stack draft

Make a review and every review above it drafts again, leaving the reviews
below it ready.

```bash
gs stack draft rN
```

| Flag | Description |
| --- | --- |
| `--repo` | repo name (default: infer from origin) |

```bash
$ gs stack draft R3
R3 to R4 back to draft
```

GitStack cancels the checks only the drafts needed, and asks for the batch
checks on the new top of the ready line.

## gs stack describe

Set a description for the whole stack on the current branch.

```bash
gs stack describe [-m "text"] [--clear]
```

| Flag | Description |
| --- | --- |
| `-m`, `--message` | description text; opens `$EDITOR` when omitted |
| `--clear` | remove the stack description |
| `--repo` | repo name (default: infer from origin) |

With no `-m`, the command opens your editor prefilled with the current
description so you revise it rather than overwrite it. The text is Markdown. The
description is stack-level state keyed by branch, not part of any single review,
so carving, split, fold, and reorder never lose it. It shows at the top of
`gs stack`.

```bash
gs stack describe -m "Adds the billing subscription flow end to end."
```

> [!note] Non-interactive use
>
> Outside a terminal (a script, CI), `gs stack describe` requires `-m` because
> there is no editor to open. `--clear` cannot be combined with `-m`.

## gs stack automerge

Turn automerge on or off for the stack on the current branch, or show whether
it is on.

```bash
gs stack automerge [on|off]
```

| Flag | Description |
| --- | --- |
| `--repo` | repo name (default: infer from origin) |

With automerge on, the server lands the whole stack, all at once, as soon as
every review is approved and CI is green. It follows the repo's landing policy
without the owner bypass, so the LGTMs the policy asks for are always required.
The setting belongs to the stack, not to a single review.

Automerge turns on once the server has the whole stack. If you have carved or
amended reviews you have not pushed yet, `on` waits and takes effect at your next
`gs push`, so the server never lands the reviews it has before the rest arrive.
`off` takes effect at once.

You can also turn it on when you carve a review, with `--automerge` on
`gs review create` or `gs commit --review`:

```bash
gs review create -t "billing: settings UI" --automerge
# created R4 (position 4)
# R1 patchset 1 (initial) ...
# automerge on: the stack lands once every review is approved and CI is green
```

While automerge is on, `gs stack` prints `automerge on` under the reviews.

## gs stack fixes

List the issues the stack on the current branch fixes, or add and remove them
after the stack is carved.

```bash
gs stack fixes
gs stack fixes add <ref>...
gs stack fixes remove <ref>...
```

| Flag | Description |
| --- | --- |
| `--repo` | repo name (default: infer from origin) |

A reference is a tracker's prefix and the issue's key: `I12` for a GitStack
issue, `#12` for a GitHub issue. `add` and `remove` change the stack's fixes and
push. The server refuses a reference whose prefix no tracker of the repo uses,
and the stack's fixes stay as they were. `remove` drops the issue's link, so the
land does not close it.

```bash
gs stack fixes add I12
# fixes I12 (closes when the whole stack lands)
```

`--fixes` on `gs review create` and `gs commit --review` names issues as you
carve. Either way, the issues close once every review of the stack is landed or
abandoned and at least one landed.

## gs checkout

Move to a review, a commit, or a branch.

```bash
gs checkout [--branch] <ref>
```

| Flag | Description |
| --- | --- |
| `--branch` | force a branch checkout when the name also looks like a review or commit |

The ref can be a review id (`R3`, or `R3~1` for one commit before its tip), a
commit number (`c2`), a commit sha or any git ref, or a branch name. A review or
commit ref detaches HEAD at that point so you can read or build on it; a branch
name switches to the branch. When you detach, gs records the branch you left in
`.gitstack/last-branch`, so `gs top` can re-attach you afterward. `gs checkout
top` does that re-attach directly.

```bash
gs checkout r2        # detach at review r2's tip to inspect it
gs checkout main      # switch back to the main branch
```

> [!warn] Stack-shaped names never create a branch
>
> A name like `R5` or `c9` that does not resolve to a real review or commit is
> refused rather than silently creating a branch called `R5`, which is almost
> always a mistyped ref. If you genuinely want a branch with that name, pass
> `--branch`.

## gs switch

Switch to another branch.

```bash
gs switch <branch>
gs switch -c <branch> [<start-point>]
```

| Flag | Description |
| --- | --- |
| `-c` | create the branch and switch to it, at `<start-point>` (any commit, branch or tag; default `HEAD`) |

```bash
gs switch -c add-billing               # start a new branch at HEAD
gs switch -c hotfix origin/main        # start it at the remote's main instead
gs switch main                         # go back to an existing branch
```

## gs top

Return to the top of the stack.

```bash
gs top [--discard]
```

| Flag | Description |
| --- | --- |
| `--discard` | discard tracked changes first |

After a `gs checkout rN` or `gs checkout cN` leaves you on a detached HEAD,
`gs top` re-attaches you to the branch recorded in `.gitstack/last-branch` and
puts HEAD back at the tip. It refuses when the worktree has uncommitted changes
to tracked files, unless you pass `--discard` to reset them first. New untracked
files (including gs bookkeeping under `.gitstack/`) do not count as dirty.

```bash
gs checkout r2   # detach to look at an earlier review
gs top           # jump back to the tip of the branch
```

## gs bisect

Find the commit that introduced a bug. This is a passthrough to `git bisect`.

```bash
gs bisect start <bad> <good>
gs bisect good | bad | skip
gs bisect run <command>
gs bisect reset
```

Every argument goes to git unchanged, so the git bisect workflow works as
written. Start from a clean tree: with uncommitted changes to tracked files, or
while a gs operation such as a rebase, pick or revert is paused, `gs bisect`
refuses to start.

```bash
gs bisect start HEAD main     # HEAD is bad, main is good
gs bisect run go test ./internal/billing/
gs bisect reset
```

While a bisect runs, HEAD sits on the commits it chose to test. Every gs write
verb refuses with `bisect in progress`, and so do the verbs that move HEAD
(`gs checkout`, `gs switch`, `gs top`, `gs sync`, and `gs cleanup` of the
current branch). `gs status` shows the same banner, with the branch the bisect
started on. `gs bisect reset` ends the bisect and returns to that branch.

## gs branch

List branches with their GitStack review state. Local branches by default.

```bash
gs branch [-r | -a] [--remote origin]
```

| Flag | Description |
| --- | --- |
| `-r`, `--remotes` | list remote-tracking branches instead of local ones |
| `-a`, `--all` | list local branches, then remote-tracking branches |
| `--remote` | remote a local branch without an upstream is compared against (default: `origin`) |

A `*` marks the current branch. The state column shows the review count when a
branch has reviews (`3 reviews`), otherwise the branch's sync state against its
upstream: `synced`, `ahead N`, `behind N`, `diverged +N/-M`, or `no upstream`.

```bash
$ gs branch
* add-billing   3 reviews  a1b2c3d  billing: POST /api/billing
  main          synced     0011223  chore: bump deps
  fix-login     ahead 2    7788990  login: retry on 401
```

Remote-tracking branches come from your last fetch, so run `gs fetch` first to
see what is on the server now. Their state column shows the review count when gs
has the branch's stack, otherwise `remote`.

```bash
$ gs branch -r
  origin/add-billing  3 reviews  a1b2c3d  billing: POST /api/billing
  origin/main         remote     0011223  chore: bump deps
```

## gs worktree

Manage linked worktrees with gs-aware branch handling. Plain `git worktree add`
creates branches outside GitStack and `git worktree remove` judges safety with
ancestry checks that squash-landing defeats. These subcommands keep both inside
the gs model.

```bash
gs worktree add <branch> [--path <dir>] [--base <ref>]
gs worktree remove <branch|path> [--force]
gs worktree list
```

## gs worktree add

Create a branch and a linked worktree for it in one step.

```bash
gs worktree add [--path <dir>] [--base <ref>] <branch>
```

| Flag | Description |
| --- | --- |
| `--path` | worktree location (default: `<repo>/.worktrees/<branch>`) |
| `--base` | start the new branch at this ref instead of the remote's default branch |

gs fetches first and starts a new branch at the remote's default branch as it
is now, so the worktree begins current even when your local `main` is behind.
`--base` starts it somewhere else. A base other than the default branch, such
as `origin/release/1.x`, also becomes the branch the stack lands into (see
[`--base` on review create](/docs/reviews#gs-review-create)). By default the
worktree lands at `<repo>/.worktrees/<branch>`, which gs adds to the repo's
machine-local `info/exclude` so it never shows up as an untracked path. Pass
`--path` to put it somewhere else. If the branch already exists, gs checks it out
into the new worktree instead of creating it.

```bash
gs worktree add reference-docs
# created worktree /repo/.worktrees/reference-docs on new branch reference-docs from refs/remotes/origin/main
# next: cd /repo/.worktrees/reference-docs
```

## gs worktree remove

Remove a worktree and, when its work is fully landed, delete the branch too.

```bash
gs worktree remove [--force] [--keep-remote] <branch|path>
```

| Flag | Description |
| --- | --- |
| `--force` | remove despite uncommitted changes or unlanded commits (the branch is kept) |
| `--keep-remote` | keep the remote branch even when it is safe to delete |
| `--repo` | repo name (default: infer from origin) |

Target the worktree by its branch name or its path. When every review on the
branch has landed or been abandoned, gs also deletes the local branch and, via
`gs cleanup`, the remote branch. Safety is judged by content using a merge-tree
check, not by branch ancestry, so a squash-landed branch (whose commits have
different shas than the base) still qualifies for deletion.

The command refuses when the worktree has uncommitted changes or the branch has
commits whose content is not yet on the base. Pass `--force` to remove the
worktree anyway; the branch is kept in that case. It also refuses to remove the
primary checkout or the worktree you are currently sitting in.

```bash
gs worktree remove reference-docs
```

> [!note] Related cleanup
>
> `gs worktree remove` composes with `gs cleanup` under the same
> server-confirmed rules. For landing reviews and reclaiming branches on their
> own, see [Landing & cleanup](/docs/landing-and-cleanup).

## gs worktree list

List the repo's worktrees. This is a passthrough to `git worktree list`.

```bash
gs worktree list
```

```bash
$ gs worktree list
/repo                        0011223 [main]
/repo/.worktrees/add-billing a1b2c3d [add-billing]
```
