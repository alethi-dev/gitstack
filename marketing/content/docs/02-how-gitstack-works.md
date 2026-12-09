---
title: How GitStack works
description: The ideas the rest of the docs assume, from stacks, reviews and patchsets to the manifest, the landing policy, lanes and the GitHub mirror.
section: guides
slug: how-gitstack-works
tags: [onboarding, concepts]
---

# How GitStack works

GitStack is a git server with code review, and `gs` is the command-line
client you and your agents use to work with it. This page explains the ideas
the rest of the docs build on. It has no setup steps, so read it before
[Getting Started](/docs/getting-started) or right after your first stack.

## The parts

- **The server** holds your repositories, their reviews and the rules for
  landing them. Use the hosted one at gitstack.sh, or
  [run your own](/docs/self-hosting).
- **`gs`** is how changes get in. Its verbs mirror git's (`gs add`,
  `gs commit`, `gs switch`, `gs push`), and it keeps the server's record of
  your stack in step with your commits.
- **The web console** is where people read diffs, comment, approve and land.
  `gs ui` opens it.

## A stack is one branch of small reviews

A coding agent can write a feature's data model, service, API and settings
page in an afternoon. Put all four in one pull request and its reviewer
reads the first file closely and skims the rest.

In GitStack that branch becomes a **stack**: an ordered list of small
reviews, each building on the one below it.

```text
R4  billing: settings UI
R3  billing: POST /api/billing
R2  billing: proration service
R1  billing: plan model
──  main
```

One branch holds one stack, and `gs stack` prints it top to bottom. Each
review is small enough to read closely, and different reviewers, people or
agents, can read different reviews at the same time. The bottom of the stack
can land while the top is still in review.

## A review is a slice of commits

You commit the way you would with git, one step at a time. Then you
**carve** those commits into reviews: `gs stack --commits` numbers them
`c1`, `c2` and so on from the oldest, and `gs review create c1 -t "billing:
plan model"` makes the first one a review. A review covers a contiguous run of
commits and has a title, comment threads and approvals (LGTMs). Its id, such
as `R12`, is numbered per repository.

A review doesn't have to build or pass tests by itself. R1 can add a
function that nothing calls until R3. Only the top review of a batch you land
needs green checks (see [Landing](#landing)), so carve for whoever reads it.

[Reference syntax](/docs/reference-syntax) covers every way to name a
review, commit or range.

## Patchsets, and approvals that stick

Each `gs push` makes a new **patchset**, a new version, for every review
whose slice changed, and labels it:

| Kind | What happened | Its LGTMs |
| --- | --- | --- |
| `extended` | New commits were added to the review. | Reset |
| `revised` | The review's own commits were rewritten. | Reset |
| `rebased` | Only the commits below it moved. Its own change is the same. | Kept |

A reviewer asks for a change in R1. You move to R1 with `gs checkout r1`,
make the fix, and run `gs amend`. gs rewrites R1's commit and rebases R2,
R3 and R4 onto it for you. When you `gs push`, R1 is `revised` and needs a
new LGTM, while the three reviews above it are `rebased` and keep theirs,
because no one needs to read them again.

## The manifest, and why gs is the only write path

The server can tell a moved review from a changed one because it knows where
each review ends. That record is the **manifest**: the tip commit of every
review on the branch. Your clone keeps a copy in
`.gitstack/branch-reviews.json`, the server keeps one under
`refs/gitstack/branches/<branch>/manifest`, and `gs push` moves the branch and
the manifest together in one atomic update.

This is why every write in a GitStack repository goes through `gs`. A raw
`git commit`, `git rebase` or `git push` moves commits the manifest still
points at, and the stack goes out of sync. Read-only git (`git log`,
`git diff`, `git show`) is always fine.

When something is off, such as a paused rebase, a rejected push or another
clone that pushed first, `gs` refuses to make it worse and ends with a
`next:` line naming the command that fixes it.
[Commits & syncing](/docs/commits-and-syncing) covers the everyday loop and
`gs sync`.

## Drafts and the ready line

A new review starts as a **draft**. Each stack has a ready line: the reviews
below it are ready, the ones above it are drafts. Only ready reviews notify
their requested reviewers, run their checks and appear on other people's
dashboards, so you can push early without asking anyone to look.
`gs stack ready` moves the line up when the stack is worth a reviewer's time.
See [The ready line](/docs/stacks-and-navigation#the-ready-line).

## Landing

Reviews land bottom-up. `gs submit R2` lands R1 and R2 onto `main`, one
commit each by default, and history on `main` stays linear with no merge
commits. R3 and R4 stay open on the same branch, and the server rebases them
onto the new `main`.

- **Checks run on the batch's top.** Landing R1 and R2 together needs green
  checks on R2's tip only, which is why a review in the middle doesn't have
  to build alone. If the checks never ran there, the server starts them and
  the land waits.
- **All or nothing.** `gs submit --stack` lands every review, or none of them
  if one is blocked, and names the blocker.
- **Automerge.** `gs stack automerge on` lands the whole stack as soon as
  every review is approved and its checks pass.
- **A moved base is fine.** If `main` moved since you pushed, the land
  replays each review onto it. Only a real conflict refuses, and `gs sync`
  fixes that.
- **Undo is a new stack.** `gs revert R2` makes a stack that reverts a landed
  review, which you land like any other. `main` is never rewritten.

[Landing & cleanup](/docs/landing-and-cleanup) has the details, including
what happens when a land turns `main` red.

## The landing policy decides what lands

What a review needs before it lands is code: `.gitstack/policy.star`, a
short Starlark script on the default branch. Its `review(r)` function
returns the requirements for one review.

```starlark
def review(r):
    reqs = [lgtms(1), check("test")]
    if r.touches("migrations/**"):
        reqs.append(lgtms(1, by = OWNERS, reason = "schema change"))
    return reqs
```

The server runs the script whenever a review changes, shows the result on
the review and in `gs stack` (`needs 1 more LGTM (1 of 2)`), and checks it
again at land time. With no `policy.star`, a review needs no LGTM and repo
owners may land anything. A change to the policy itself always needs an
owner's LGTM, so a review can't loosen the rules it is judged by.

A `check("test")` both requires a check and asks a **builder**, the CI
service named in the repo's settings, to run it. A builder can be a GitHub
Actions workflow, a Buildkite pipeline, or any service that takes a webhook,
such as an agent that reviews code. See [Writing a landing policy](/docs/writing-a-landing-policy)
and [Builders](/docs/builders).

## Lanes: contributing without write access

On a public repository you can't write to, your stacks go to your own
**lane** instead of the repo's branches. You work the same way, and
`gs submit` sends the stack for review. A maintainer approves CI on it and
lands it, and the repo can ask contributors to sign a CLA or be vouched for
first. See [Contributing through a lane](/docs/contributing-through-a-lane)
and, for maintainers, [Taking contributions](/docs/taking-contributions).

## Working alongside GitHub

A repository can be linked to a GitHub repository so people and tools still
on GitHub keep working there. GitStack stays the system of record and keeps
the mirror current: every branch, every land, and the comments, merges and
closes you make. Issues, pull requests, CI results and commits made on GitHub
come back by webhook, and a pull request opened on GitHub shows up as a
review. GitStack never opens pull requests of its own. See
[`gs repo import github`](/docs/repo-lifecycle#gs-repo-import-github) and
[`gs repo mirror-github`](/docs/repo-lifecycle#gs-repo-mirror-github).

## Agents use the same workflow

Agents don't get a separate path into the repository. They carve, push and
land with `gs`, under the same landing policy as everyone else.

- `gs skill install` writes out the GitStack agent skill, which teaches an
  agent this workflow and keeps it off raw git writes.
- Most commands end with a `next:` line, and `--json` makes their output and
  errors parseable.
- An agent signed in with `gs login --agent` works as your account, but its
  pushes and LGTMs count as an agent's. A policy can say
  `lgtms(1, by = HUMANS)` to require a person's LGTM, which has to come from
  someone other than the review's author. Repo owners can land past the
  policy, their agents included, unless it sets `OWNERS_BYPASS = False`.

## Where data lives

Code and the shape of each stack are git refs on the server: branches,
manifests, and a pinned ref for every patchset. Review records, comments,
LGTMs and stack descriptions are in the server's database. A clone carries
the branches and manifests but none of the discussion, so ask `gs`
(`gs review comments`, `gs stack`) or the web console for those.

## Words you'll see

| Term | Meaning |
| --- | --- |
| **Stack** | The ordered reviews on one branch, bottom to top. |
| **Review** | A contiguous slice of commits with a title, threads and LGTMs, such as `R12`. |
| **Carve** | Turn commits into a review with `gs review create`. |
| **Patchset** | One version of a review: `extended`, `revised` or `rebased`. |
| **Sticky approval** | An LGTM that survives a `rebased` patchset. |
| **Manifest** | Each review's tip commit, the record that keeps a stack in order. |
| **Ready line** | The boundary between ready reviews and drafts in a stack. |
| **Land** | Put reviews onto the base branch with `gs submit`. |
| **Landing policy** | `.gitstack/policy.star`, the rules a review must meet to land. |
| **Builder** | A CI service the server asks to run a policy's checks. |
| **Lane** | Where a contributor without write access pushes their stacks. |
| **Mirror** | A linked GitHub repository that GitStack keeps current. |

## Where to go next

- [Getting Started](/docs/getting-started): install `gs` and land a first
  stack.
- [Stacks & navigation](/docs/stacks-and-navigation) and
  [Reviews](/docs/reviews): read, move around and restructure a stack.
- [Feedback & approvals](/docs/feedback-and-approvals): threads, LGTMs and
  reviewers.
- [Writing a landing policy](/docs/writing-a-landing-policy): your first
  `policy.star`.
