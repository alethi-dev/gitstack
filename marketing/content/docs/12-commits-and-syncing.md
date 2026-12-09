---
title: Commits & syncing
description: The everyday write loop in GitStack, from staging a change to pushing it and syncing onto a moved base.
section: reference
date: 2026-07-17
tags: [commits, syncing, workflow]
---

# Commits & syncing

This is the loop you run all day. Stage a change, commit it into a review, push
the branch, and sync when the base branch moves under you. GitStack keeps the
whole stack on one branch, so a commit lands inside a review and a push updates
the branch and its manifest together. When gs rewrites history it tells you
which reviews changed and how.

Every command here also takes the global flags (`--plain`, `--json`,
`--verbose`); see [CLI conventions](/docs/cli-conventions). Review ids and
thread ids follow the forms in [reference syntax](/docs/reference-syntax).

## gs add

Stage files. This is a passthrough to `git add`.

`gs commit` does not stage for you. Run `gs add` first, or pass `-a` to commit
to stage tracked modifications.

```bash
gs add <pathspec>...
```

`gs add` takes the same pathspecs as `git add` and has no flags of its own.

```bash
gs add internal/billing/model.go internal/api/billing.go
```

`gs add` refuses a path that names gs's own files in `.gitstack/`, such as
`.gitstack/branch-reviews.json`. The config files there
(`policy.star`, `policy.toml`) are ordinary committed files, and `gs add`
stages them even in a clone that ignores `.gitstack/`.

## gs rm and gs mv

Stage deletes and renames. These are passthroughs to `git rm` and `git mv`.

```bash
gs rm <pathspec>...
gs mv <source>... <destination>
```

Both take the same arguments as their git counterparts and carry the same
guard as `gs add`: a path that names gs's own files in `.gitstack/` is refused.
`gs mv` checks the source and the destination, and refuses moving the
`.gitstack/` folder itself, because git would carry the manifest along with it.
Renaming a config file inside `.gitstack/` works as usual.

```bash
gs rm -r old/feature/
gs mv internal/billing/plan.go internal/billing/plans.go
```

## gs commit

Create a commit. It extends the topmost review, or inserts into a lower review
when HEAD sits there.

```bash
gs commit -m "message"
gs commit -m "message" --review -t "title"
```

| Flag | Description |
| --- | --- |
| `--message`, `-m` | commit message |
| `--all`, `-a` | stage tracked modifications before committing |
| `--review` | after committing, carve a new single-commit review |
| `--title`, `-t` | title for the new review (with `--review`) |
| `--fixes <ref>` | issue this stack fixes, as a reference (`I12`, `#12`), repeatable, requires `--review` |
| `--automerge` | land the whole stack once every review is approved and CI is green, requires `--review` |
| `--resolves <id>` | thread id or prefix to mark resolved on the next push, repeatable |
| `--amend` | alias for `gs amend` |
| `--no-edit` | reuse the prior message (with `--amend`) |
| `--no-verify`, `-n` | skip the repo's `pre-commit` and `commit-msg` hooks |
| `--continue` | resume after a rebase conflict |
| `--abort` | discard the in-flight commit |
| `--allow-dirty` | with `--review`, push even when the tree has other uncommitted or untracked changes |
| `--description <text>` | with `--review`, stack description (Markdown), set only when the stack has none yet |
| `--description-file <path>` | with `--review`, read the stack description from a file (`-` for stdin) |
| `--squash` | land this review as one commit (the default) |
| `--rebase` | land this review's commits as they are, on top of the base |

At the top of the stack, the commit extends the topmost review and prints a
short hint naming the review it joined. Mid-stack (HEAD checked out at a lower
review), the commit inserts into that review. That review classifies as
extended, and every review above it rebases automatically. Extending a review
resets its LGTMs, because the reviewer has new code to look at. Reviews that
only rebase keep their approvals. See [reviews](/docs/reviews) for how
approvals work.

`--review -t` carves in one step. It commits, carves the new commit into a
fresh single-commit review at the top of the stack, prints the review's web
address alone on the line after `created`, and pushes so the server
allocates patchset 1. It only works at the top. If the tree still carries other
uncommitted changes, the carve keeps the review but skips that final push
(partial staging is supported) and leaves a `next: gs push` hint. Pass
`--allow-dirty` to push anyway and leave those changes local.

`--resolves` takes a thread id or a unique prefix and is repeatable. The threads
are marked resolved when the commit reaches the server on the next push.

The `--squash` and `--rebase` flags declare how the carved review lands later.
See [landing and cleanup](/docs/landing-and-cleanup).

```bash
gs add internal/billing/webhook.go
gs commit -m "billing: handle Stripe webhook" --review -t "billing: webhook handler"
```

A mid-stack insert can hit a conflict while the reviews above rebase. The commit
pauses. Resolve the files, `gs add` them, then `gs commit --continue`. Use
`gs commit --abort` to discard the in-flight commit and restore the stack.

> [!warning] --review is top-only
>
> `gs commit --review` carves the top commit into a new review, so it only works
> at the top of the stack. For mid-stack reshaping use `gs review create` or
> `gs review split`. See [reviews](/docs/reviews).

## gs amend

Amend HEAD's commit. It stays put at the top of the stack and rebases downstream
when mid-stack.

```bash
gs amend
gs amend --no-edit
```

| Flag | Description |
| --- | --- |
| `--message`, `-m` | new commit message |
| `--no-edit` | reuse the prior commit message |
| `--resolves <id>` | thread id or prefix to mark resolved on the next push, repeatable |
| `--no-verify`, `-n` | skip the repo's `pre-commit` and `commit-msg` hooks |
| `--continue` | resume after a rebase conflict |
| `--abort` | discard the in-flight amend |

`gs amend` rewrites the commit at HEAD. The review it belongs to classifies as
revised, so its LGTMs reset. At the top of the stack nothing above needs to
move. Mid-stack, `gs amend` rebases every review above the one you changed, and
those rebased reviews keep their approvals.

`--no-edit` keeps the existing message. `--resolves` marks threads resolved on
the next push, the same as on `gs commit`.

```bash
gs checkout r1
gs add internal/billing/model.go
gs amend --no-edit --resolves 01H8
gs push
```

A conflict during the downstream rebase pauses the amend. Resolve, `gs add` the
files, then `gs amend --continue` (or `gs amend --abort` to discard it).

> [!note] Amending resets that review's LGTMs
>
> A revised review needs a fresh sign-off. The reviews above keep their
> approvals, because they were replayed onto your new commit, not rewritten.

## Git hooks

`gs commit` and `gs amend` run your repo's commit hooks the way `git commit`
does. gs finds them where git does: `core.hooksPath` when it is set, otherwise
the `hooks` folder of the repo's git directory. A hook that is not executable
is skipped.

| Hook | When it runs |
| --- | --- |
| `pre-commit` | before the commit is written. Files it stages go into the commit. A non-zero exit stops the commit |
| `prepare-commit-msg` | on the message file, with `message` as its second argument (`commit HEAD` for `gs amend --no-edit`) |
| `commit-msg` | on the message file. The commit takes the message the hook leaves there. A non-zero exit stops the commit |
| `post-commit` | after the commit is in place and the reviews above it are restacked. When that restack stops on a conflict, it does not run, including after `--continue`. Its exit status is ignored |

When a hook stops the commit, gs prints the hook's output and commits nothing.
The branch and the stack are unchanged. Whatever was staged stays staged,
including files the hook staged and, with `gs commit -a`, the tracked changes
`-a` staged before the hook ran.

In the middle of a stack, gs also refuses when tracked files have unstaged
changes, since the restack would discard them. `gs add` them and run the
command again.

`--no-verify` (`-n`) skips `pre-commit` and `commit-msg`, as it does for
`git commit`. `prepare-commit-msg` and `post-commit` still run.

Hooks run once, for the commit you make or amend. The commits gs replays or
builds itself never run hooks: the reviews above a mid-stack commit or amend,
`gs sync`, `--continue` after a conflict, `gs revert`, `gs autostack`, splits,
folds, reorders and lands. `gs repo commit` runs no hooks either, since it
works without a local repo. When `gs commit` opens your editor for the message
(no `-m`), the editor opens before the hooks run.

## gs pick

Apply commits from somewhere else, another branch or a landed review, as new
commits at HEAD.

```bash
gs pick [-x] <rev>...
gs pick --continue
gs pick --abort
```

| Flag | Description |
| --- | --- |
| `-x` | append `(cherry picked from commit <sha>)` to each message |
| `--no-verify`, `-n` | skip the repo's `pre-commit` and `commit-msg` hooks |
| `--continue` | resume a pick paused on a conflict or a refusing hook |
| `--abort` | discard a paused pick and put the branch back as it was |

Each commit is applied and then recorded the way `gs commit` records yours. It
keeps the original author, author date and message, runs the repo's
[commit hooks](#git-hooks), and updates the manifest. Where it lands follows
`gs commit` too. At the top of the stack the picks extend the topmost review;
`gs review split` carves them into a review of their own. With HEAD checked out
at a lower review, the picks are inserted into that review and every review
above it rebases.

```bash
gs pick 3f2a9c1                # one commit onto the top review
gs checkout r2
gs pick -x 3f2a9c1 8b04d7e     # two commits into r2, in order
gs push
gs top
```

Each revision is one commit, and an `A..B` range picks every commit in it,
oldest first. A merge commit is refused, so pick the commits it merged instead.
A commit whose change is already on the stack is skipped with a note. `gs pick`
starts only from a clean tree; untracked files do not count.

A conflict pauses the pick with the files marked, and so does a hook that
refuses the commit or a conflict in the reviews rebasing above a mid-stack
pick. `gs status` shows the pick in progress, and other write verbs refuse until
it is settled. Resolve, `gs add` the files, then `gs pick --continue`, which
records the commit and picks the rest. `gs pick --abort` drops every commit the
pick made and puts the branch, HEAD and manifest back as they were before the
first one.

## gs push

Push the branch and its manifest in one atomic update.

```bash
gs push
```

| Flag | Description |
| --- | --- |
| `--force` | force-with-lease the branch (rarely needed) |
| `--allow-dirty` | push even when the tree has uncommitted or untracked changes |
| `--wait` | wait for the checks provisional verdicts depend on (at most 10 minutes) |

A single push updates the branch ref and the manifest ref together, and the
server classifies each patchset in the same transaction. The push is atomic:
if the server refuses the branch update (another clone pushed first), it
refuses the manifest too, so the server never holds a manifest for a branch
tip it does not have. Run `gs sync` and push again. After a rewrite that
gs performed (a mid-stack commit, an amend, or a sync rebase) gs arms the lease
and pushes with `--force-with-lease` for you. Do not pass a manual `--force`.
The flag exists for rare recovery and is usually redundant.

`gs push` refuses when the working tree has uncommitted or untracked changes,
because a push only sends commits and a forgotten `gs commit` is the usual
cause. When those changes are meant to stay local (scratch files, a build
artifact, an edit you are not ready to commit), pass `--allow-dirty`.
The commits push and the rest stays in your working tree. `gs review create`,
`gs review split`, `gs review fold`, and `gs commit --review` take the same
flag for the push they make.

`gs push` prints one line per changed review, then each open review's
verdict:

```
r1 patchset 3 (revised) gp_a1b2
r2 patchset 2 (rebased) gp_c3d4
resolved thread 01H8
R1  approved
R2  waiting on triage
R3  draft
```

The kinds map to what happened to the review. `extended` means new commits
fast-forwarded onto it, `revised` means its commit was rewritten, and `rebased`
means it was replayed onto a moved base with no content change. Any threads you
marked with `--resolves` print their own outcome line, and a warning prints when
the server could not resolve one. A push with nothing new prints
`branch <name> already up to date`.

The verdicts are the review page's status in lowercase: `approved`,
`needs an LGTM`, `1 check failing`, `checks running`, `policy broken`, and
`draft` for a review above the stack's
[ready line](/docs/stacks-and-navigation#the-ready-line). A verdict that
waits on a check the landing policy reads, such as `waiting on triage`, is
provisional. `gs push` returns at once; with `--wait` it keeps reading and
prints each provisional verdict again once its check reports, for at most
10 minutes.

Under `--json`, `gs push` prints
`{"branch", "up_to_date", "patchsets": [{"review_id", "num", "kind"}]}`, and
`gs commit` prints `{"sha", "review_id"}`. See
[CLI conventions](/docs/cli-conventions#json-output-and-errors).

> [!note] "local manifest diverged from server"
>
> If push refuses with this message, another clone pushed since you last synced.
> Run `gs sync` to reconcile, then push again.

## gs sync

Reconcile the local manifest with the server, then rebase onto a moved base.

```bash
gs sync
gs sync --manifest-only
```

| Flag | Description |
| --- | --- |
| `--manifest-only` | reconcile the manifest only, never rebase the stack |
| `--discard-local-edits` | adopt the server's stack even when that drops a split, fold, or reorder you have not pushed |
| `--take-remote` | adopt the server's stack over local commits you never pushed, keeping them under `refs/gitstack/backup/<branch>/` |
| `--continue` | resume a sync paused on a rebase conflict |
| `--abort` | discard a paused sync and restore the stack |

`gs sync` pulls the server's authoritative manifest and replaces the local copy
when they differ. When the base branch has moved past your stack, sync rebases
the whole stack onto the new base and pushes it, printing a line like:

```
rebased r1 r2 onto main
```

A split, fold, or reorder you have not pushed yet (one made with `--no-push`, or
whose push failed) is kept: sync rebases the stack with it and pushes it. If the
server's stack also changed since your last push, sync cannot carry the edit
over safely, so it refuses and names it. Run
`gs sync --discard-local-edits` to take the server's stack instead, then redo
the edit.

When the server's stack changed and this clone has commits it never pushed,
sync refuses rather than drop them and names them. `gs sync --take-remote`
takes the server's stack and keeps your commits under
`refs/gitstack/backup/<branch>/`; run the `gs pick` it prints to bring them
back on top, then `gs push`.

Sync is idempotent, so running it again on a current stack does nothing. With
`--manifest-only` it reconciles the manifest and never rebases or touches the
working tree, which is the safe form to run when you only want the latest review
state.

You can sync from a review you checked out with `gs checkout r2`. Sync
rebases the branch, then puts you back on the same review in the rebased stack,
still detached, and says so:

```
rebased r1 r2 onto main
back at r2, now 56a017f3bede (detached; gs top returns to add-billing)
```

From a detached commit that is not part of the stack, sync refuses with
`detached_head`; run `gs top` first. A detached HEAD on the default branch is
refused the same way, since sync updates that branch only when it is checked
out; `gs top` is the next step there too.

A conflict during the rebase pauses sync. Resolve the files, `gs add` them, then
`gs sync --continue`. Use `gs sync --abort` to drop the paused sync and restore
the stack to where it started.

> [!warning] Sync rebases the whole stack
>
> A dirty working tree blocks the rebase. Commit or stash your changes first,
> then run `gs sync` again.

## gs status

Show working-tree state and where HEAD sits in the stack. It is local only and
makes no server calls.

```bash
gs status
gs status --remote
```

| Flag | Description |
| --- | --- |
| `--remote` | also show remote branch diagnostics |

`gs status` prints a single line: the branch, the review HEAD sits in out of the
total, and whether the tree is clean or how many files changed.

```
on add-billing · r2 of 3 · 2 changed
```

When the repo is in a recovery state, a paused rebase or pick, a bisect in
progress, or HEAD parked off the stack, a banner prints above that line with the
command to get unstuck. Pass
`-v` to expand the changed-file detail. `--remote` adds remote diagnostics:
where this worktree fetches and pushes, and whether the branch exists on the
server yet.

For moving HEAD around the stack that `gs status` reports on, see
[stacks and navigation](/docs/stacks-and-navigation).
