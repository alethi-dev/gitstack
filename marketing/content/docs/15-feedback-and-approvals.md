---
title: Feedback & approvals
description: Read, answer, and resolve review comment threads, and manage approvals and reviewers on a review.
section: reference
date: 2026-07-17
tags: [reviews, comments, approvals, reviewers]
---

# Feedback & approvals

Review feedback in GitStack lives on threads attached to a single review. You read the
threads with `gs review comments`, start one with `gs review comment`, and answer with
`gs review reply` or `gs review resolve` as you push fixes. Approvals ride the same
surface: `gs review approve` marks a review good to land, and a later patchset can clear
that approval. Every command here takes a review ref like `r1` (see
[reference syntax](/docs/reference-syntax)) and infers the repo from your git origin unless
you pass `--repo`.

## gs review comments

List the comment threads on a review.

```bash
gs review comments [r<n>] [--unresolved] [--patchset N] [--filter human|agent|all]
```

| Flag | Description |
| --- | --- |
| `--unresolved` | Show only threads that are still open. |
| `--patchset N` | View threads against patchset N. `0`, the default, means the latest. |
| `--filter <who>` | Limit to `human`, `agent`, or `all` threads. Default is `all`. |
| `--repo <name>` | Repo name. Default is inferred from origin. |

The review ref is optional; with no ref the command reads the review at HEAD. Each thread
prints as one tab-separated row: the thread id, its state (`open` or `resolved`), the
author, where it sits, and the comment body. The location reads like `api.go:42` or
`api.go:42-57`, with `(old)` for a removed line and `(outdated)` when the code under it
has since changed; it is empty for a review-wide thread.
Replies print under their thread with an `/reply` suffix on the id.

```bash
gs review comments r1 --unresolved
```

Thread ids are ULIDs. They print as the shortest prefix (at least four characters) that is
unique among that review's threads, so you copy the short prefix straight into `reply`,
`resolve`, or `--resolves`.

> [!tip] Off-branch reviews
>
> `r1` reads like a stack position, but review ids are global. You can read and comment on
> any review of the repo from any branch. If `r1` is not on your current branch,
> `gs review comments` prints a warning naming the branch and stack it found, then still
> shows the threads. `comment`, `reply` and `resolve` print the same warning when the
> number is also a position in your stack, in case you meant that review, then go ahead.

## gs review comment

Open a new comment thread on a review, optionally anchored to a file and line.

```bash
gs review comment [r<n>] -m "..." [--file F --line N[:M] [--side old]]
```

| Flag | Description |
| --- | --- |
| `--message`, `-m` | Comment body. Opens `$EDITOR` when omitted. |
| `--file <path>` | Anchor the thread to a file, relative to the repo root. |
| `--line <N or N:M>` | Anchor to a single line or a range. Requires `--file`. |
| `--side <new or old>` | Which side of the diff `--line` counts on. Default is `new`. Use `old` to comment on a removed line. |
| `--patchset N` | Patchset the line numbers count in. Default is the latest. |
| `--commit <sha>` | Commit the line numbers count in, instead of the patchset. Needs a clone that has the commit. |
| `--repo <name>` | Repo name. Default is inferred from origin. |

Leave off `--file` for a review-level thread. Add `--file` and `--line` to pin the thread
to a specific spot in the diff. The line numbers are the file's lines in the review's latest
patchset (or the one `--patchset` names), the `+` side of `gs review diff`, whatever your
own checkout holds. So the thread lands on the line the review page shows, and you can
comment from any folder: outside a clone, add `--repo <ns>/<name>`.

```bash
gs review comment r2 --file internal/billing/proration.go --line 42 \
  -m "guard against a zero denominator here"
```

> [!note] --line needs --file
>
> A line anchor only makes sense against a file, so `--line` without `--file` is an error.
> Ranges use `N:M`, for example `--line 42:57`. gs refuses a line past the end of the file,
> or a file the patchset does not have, before it posts anything.

To comment on a line the review removes, give its line number in the file as it was
before the review, the `-` side of `gs review diff`:

```bash
gs review comment r2 --file internal/billing/proration.go --line 18 --side old \
  -m "this guard caught refunds; where did it go?"
```

The thread shows on that removed line in the review page. In the web diff, hover a
removed line and click `+` to do the same.

## gs review reply

Reply to an existing thread.

```bash
gs review reply <r<n>> <thread> -m "..."
```

| Flag | Description |
| --- | --- |
| `--message`, `-m` | Reply body. Opens `$EDITOR` when omitted. |
| `--repo <name>` | Repo name. Default is inferred from origin. |

Both the review ref and the thread prefix are required. The thread prefix is the short id
from `gs review comments`.

```bash
gs review reply r2 01H8 -m "fixed in patchset 2"
```

## gs review resolve

Mark a thread resolved.

```bash
gs review resolve <r<n>> <thread>
```

| Flag | Description |
| --- | --- |
| `--repo <name>` | Repo name. Default is inferred from origin. |

```bash
gs review resolve r2 01H8
```

> [!warning] Reply first, resolve last
>
> A reply posted on an already-resolved thread reopens it. If you resolve a thread and then
> add a closing reply, the thread comes back as open. Reply first and resolve last, or let
> `--resolves` (below) resolve the thread at push time so you never touch it again by hand.

## gs commit --resolves / gs amend --resolves

`--resolves` records which threads a fix closes so the resolution rides along with your next
push. It lives on both [gs commit and gs amend](/docs/commits-and-syncing), takes a
thread-id prefix, and repeats.

```bash
gs amend --no-edit --resolves 01H8
gs commit -m "billing: add the missing guard" --resolves 01J3 --resolves 01H8
```

| Flag | Description |
| --- | --- |
| `--resolves <prefix>` | Thread id or prefix to resolve on the next push. Repeatable. |

Each prefix expands against the threads on the review at HEAD, so run it from the review the
thread belongs to. The ids accumulate across every commit and amend (including across a
rebase conflict you resume with `--continue`) and drain on the next `gs push`. The push
prints one outcome line per id, `resolved thread <id>` on success and
`warning: thread <id> was not resolved: <reason>` when the server rejects it, so trust those
lines rather than re-checking the thread list. Pushes made on your behalf by `gs sync` or
autostack print the same lines.

> [!tip] `--resolves` avoids the reopen trap
>
> Because the server resolves the thread as part of the push, there is no separate
> `gs review resolve` call to sequence against a reply. This is the safe way to close
> threads you also replied to.

## gs review approve

Approve a review, signalling it is good to land.

```bash
gs review approve [r<n>]
```

| Flag | Description |
| --- | --- |
| `--patchset N` | Patchset to approve. Default is the latest. |
| `--stack` | Approve every review of the stack you can approve, each at its latest patchset. |
| `--repo <name>` | Repo name. Default is inferred from origin. |

The review ref is optional; with no ref the command approves the review at HEAD.

```bash
gs review approve r1
```

`--stack` approves the open reviews of the review's whole stack, above and below it, that
you didn't write and haven't approved yet. A change to an owner-controlled `.gitstack` file
is left out unless you are a repo owner. It prints the reviews it approved; if one fails, it
names that review and exits non-zero after approving the rest. Run it on a review you didn't
write, and don't combine it with `--patchset`.

```bash
gs review approve r2 --stack
```

Approvals clear automatically when a new patchset changes the review's content. A
`fast_forward` that appends commits (extending the review) and a `force_push` that rewrites
them (revising it) both drop the approval, so the author cannot slip new code past a stale
LGTM. A `rebase`, where the diff is unchanged and only the commits underneath were rewritten,
keeps the approval. `gs review comments` and `gs review show` label each patchset with its
kind, so you can see which change reset an approval. See [reviews](/docs/reviews) for the
patchset model.

How many approvals a review needs is up to the repo. By default a review needs no LGTM: a
writer can land their own review, and a repo owner can land anyone's. In
[`.gitstack/policy.star`](/docs/writing-a-landing-policy) a repo can require LGTMs, require
every requested reviewer, hold owners to the same rules, or write rules that depend on the
change, such as an owner's LGTM for billing code or a person's for an agent's change.
Only LGTMs from people who can currently write to the repo count. On a repo in an
organization, that includes every member of the organization.

On a review that mirrors a GitHub pull request, `gs review approve` approves the pull
request on GitHub, as you, at its latest commits, and gives your LGTM on the review: GitHub's
approvals don't count toward landing. If GitStack can't act on GitHub as you, it prints where
to connect your GitHub account. See [pull requests opened on
GitHub](/docs/coming-from-github#pull-requests-opened-on-github).

## gs review unapprove

Withdraw an approval you previously gave.

```bash
gs review unapprove [r<n>]
```

| Flag | Description |
| --- | --- |
| `--patchset N` | Patchset to unapprove. Default is the latest. |
| `--repo <name>` | Repo name. Default is inferred from origin. |

```bash
gs review unapprove r1
```

## gs review request-changes

Request changes on the GitHub pull request a review mirrors.

```bash
gs review request-changes [r<n>] -m "<what needs to change>"
```

| Flag | Description |
| --- | --- |
| `-m, --message <text>` | What needs to change. GitHub requires it. Without it, gs opens your editor. |
| `--repo <name>` | Repo name. Default is inferred from origin. |

It submits a "changes requested" review of the pull request's latest commits on GitHub, as
you, and withdraws your LGTM on the review. A review that doesn't mirror a pull request has
no change requests: say what to change with `gs review comment`.

```bash
gs review request-changes r65 -m "Handle an empty name before the lookup."
```

## gs review reviewers

List the reviewers on a review, or add and remove them for its whole stack or for that review
alone.

```bash
gs review reviewers <r<n>> [--add <who>] [--remove <who>] [--only] [--reset]
```

| Flag | Description |
| --- | --- |
| `--add <who>` | Reviewer to add: a handle, or a group. Repeatable. |
| `--remove <who>` | Reviewer to remove, by handle or group. Repeatable. |
| `--only` | Change only this review, not the rest of its stack. |
| `--reset` | Drop this review's own additions and removals, so it asks its stack's reviewers again. |
| `--repo <name>` | Repo name. Default is inferred from origin. |

The bare form lists the review's requested reviewers and where each stands: approved,
outdated (a new patchset changed the code after their LGTM), commented, waiting, or cannot approve.

A stack has one list of reviewers. `--add` and `--remove` change that list, and with it every
open review of the stack, including reviews you carve later. `--only` makes the change on the
named review alone; the review keeps it when the stack's list changes, until `--reset`. A
review whose own change kept a reviewer is listed as skipped, with the reason.

A reviewer can be a person or a group. `owners` is the repo's owners, and any `group()` with a
`name` in the repo's `.gitstack/policy.star` can be named the same way:

```starlark
SECURITY = group("dana", "sam", name = "security")
```

A group request puts the review in every member's queue and is met by an LGTM from any one
member who can approve. When a new patchset clears that LGTM, the request waits again.

Requested reviewers gate landing only when the repo's landing policy returns `reviewers()`:
then every requested reviewer who can approve (anyone other than the author who can write to
the repo, organization members included) must LGTM before the review lands, and each
requested group needs one member's LGTM. `gs submit` names who it is waiting on. A requested
reviewer who can only read the repo is skipped, so they never block a land.

The review's author may remove its reviewers, unless its policy returns `reviewers()`; then
only a repo admin can. Nobody removes a reviewer GitHub requested on a mirrored pull request
from GitStack; change it on GitHub.

```bash
gs review reviewers r1
gs review reviewers r1 --add dana --add security
gs review reviewers r3 --remove sam --only
gs review reviewers r3 --reset
```

For the wider review lifecycle (create, split, land) see [reviews](/docs/reviews) and
[landing and cleanup](/docs/landing-and-cleanup). New to the flow, start with the
[getting started](/docs/getting-started) guide.
