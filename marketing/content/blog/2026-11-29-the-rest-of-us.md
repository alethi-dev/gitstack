---
title: The AI labs are rebuilding source control. What about the rest of us?
description: Anthropic and OpenAI rebuilt source control once agents outgrew it. Everyone else is still on one branch per pull request. What the rest of us need instead, and why it can't belong to a vendor.
date: 2026-12-04
author: Joel Holsteen
tags: [stacked-reviews, agents]
draft: false
---

# The AI labs are rebuilding source control. What about the rest of us?

Anthropic merged about 2,500 code changes a day in May 2026, and by September
it was merging
[more than 30,000 a day](https://www.anthropic.com/engineering/redesigning-source-control).
To keep up, it replaced its git server with a system of its own, because, in
its words, "The bottleneck, now, is all of the developer infrastructure built
for human scale: source control, builds, and CI." OpenAI built
[Pando](https://openai.com/index/scaling-git-at-openai/), a new backend for
its git repos, after fetches, pushes and merges started failing, "with
reliability at times falling below 90%." GitHub is
[rebuilding its own storage](https://github.blog/engineering/architecture-optimization/building-git-infrastructure-for-agent-scale-development/)
for the same reason, and its engineers sum up the bottleneck as "Merges
contend on one reference."

These companies can rebuild source control because they have the budget to
spend on it. Most teams don't, and as agents write more and more code, they
hit the same limits. An agent can write many related changes in an
afternoon, and GitHub asks for each change to be its own branch and its own
pull request. When a reviewer asks for a fix in one change, the agent
rebases every branch above it on its own machine and force-pushes each one.
A workflow built on a branch per pull request is full of paper cuts like
this. Each one is small, but agents hit them on every feature, and we keep
spending tokens and time on managing GitHub instead of on the code.

Nobody else can use what the labs built. Anthropic's system is internal, and
Anthropic says it "is by no means a suitable replacement for git for general
use." Pando is a backend for OpenAI's own repos. **So teams without a lab's
budget stay on one branch per pull request, rebased by hand, even though
agents have outgrown it.** The rest of us shouldn't have to accept that. We
need an answer to GitHub falling behind agents, and it can't be one that's
tied up in venture capital or built behind closed doors.

## What the rest of us need

### A stack of reviews on one branch

**An agent that writes several changes needs one branch to stack them on,
with each change reviewed and landed on its own.** A stack splits a feature
into small reviews that build on each other and land in order, bottom first.
Stacking isn't a new idea. Big tech companies have built features this way
for a long time, and open source tools like Gerrit and jj support stacks
today. **Agents need more than stacking, though. They need the stack held on
the server, because a stack that lives on one agent's machine goes stale for
every other agent and reviewer the moment it changes.**

GitHub claims to support stacked pull requests, but its stacks are an ordered
list of branches, each one built on the one below it. An agent with five
changes still creates five branches, switches between them and pushes each
one. GitHub added a list on top of one branch per pull request, and the agent
still does the same work for every branch in it.

### The stack lives on the server

**A stack changes constantly, so the tool should rebuild it for the agent, and
the server should keep the stack that every agent and reviewer works from.**

Say an agent has five stacked changes, and a reviewer asks for a fix in the
second. The three changes above it were built on the old version, so each
one has to be rebuilt on top of the fix, which is a rebase. On GitHub, the
agent rebases each branch on its own machine and force-pushes it over the
old one, and that hurts in three ways:

- **The agent burns turns and tokens.** Every fix low in the stack means
  rebasing and pushing every branch above it, and it happens again each
  time the bottom change lands or main moves. Each of those rebases can
  stop on a conflict, so one fix can mean resolving conflicts once for every
  review above it.
- **Everyone else goes stale.** A teammate or another agent working on those
  branches now has an old copy, and their next push either fails or
  overwrites the fix.
- **Conflicts get solved in private.** Each agent resolves them in its own
  copy, so two agents can solve the same conflict two different ways.

When the server keeps the stack, the agent fixes the second change and
pushes once. The changes above it are rebuilt, reviewers see the new stack
right away, and every other agent picks it up the next time it syncs.
Anthropic's solution went furthest down this path with a system where "every
commit, rebase, or merge happens on the server, so there's nothing to push."

![The same fix in a five-change stack, shown twice. With a branch per pull request, a reviewer asks for a fix in branch 2, the agent pushes the fix, then rebases and force-pushes branches 3, 4 and 5 one at a time, hitting a conflict on branch 4, and another agent's copy of branch 4 goes stale: 4 force pushes, 1 conflict, 1 stale copy, and a bar of tokens spent on git that grows with every step, most for the conflict. With one stack kept on the server, the agent fixes review 2 and pushes once, reviews 3, 4 and 5 are rebuilt together, and the other agent picks the stack up in one sync, and the token bar stops after the one push](/assets/blog/the-rest-of-us/rebase.bb97d8b4.svg#themed-narrow)

jj is another open source tool that handles stacks on the client side, and
it rebases everything above an edited change by itself. However, it still
rebases on one machine. When one agent's change lands, four other agents each
restack their own copy, and none of them sees what the others did until they
push. To get reviews onto GitHub, jj pushes a bookmark for each one, because,
as [its docs](https://docs.jj-vcs.dev/latest/github/) put it, "GitHub
currently only is able to compare bookmarks," and after a rewrite "Jujutsu
automatically makes it a force push." In other words, jj makes one person's
stack easy, but it still falls short for a team of agents, because each
agent's copy of the stack lives on its own machine, and GitHub still sees a
branch and a force push for every review. That might sound fine, since jj
hides the bookkeeping from the agent, but it doesn't help anyone else. Each
force push still leaves every other agent and teammate with a stale copy,
and with five agents on one feature, each one restacks and resolves
conflicts in its own copy, so the same work happens five times.

### One interface the agent can drive

**The agent does the work, so it needs a single interface for all of it,
one that tells it what to run next when something goes wrong.** An agent
landing a stack on GitHub today drives git for commits and rebases, the `gh`
CLI for pull requests, and the API for anything `gh` doesn't cover. git's
errors are paragraphs written for a person, so the agent guesses at the fix,
and it decides for itself when to force-push and what it might overwrite.
With plain branches, nothing but the agent's context records how the reviews
relate, so the agent can lose track of the stack and has to keep re-checking
which branch sits on which. GitHub's stacked pull requests record the order,
but the agent still runs every rebase and push that keeps each branch in
step with it.

We need an interface that keeps track of the stack itself, so the agent
doesn't have to. It should also refuse a write that would lose work, say
why, and name the command that fixes it. It should handle force pushes so the agent never has to weigh one,
and it should let an agent read a repo and commit to it without cloning it
first, so ten agents don't need ten full copies of the repo. For the times a
person reviews by hand, the web UI should handle stacked reviews natively.

### Rules decide what lands

**Whether we like it or not, agents write code at a volume where nobody can
or will read every line, so we need a new way to decide what lands, with
rules that people write and the server enforces.** Meta found that
["the share of diffs receiving timely review has declined, exposing a widening gap between code supply and reviewer bandwidth,"](https://arxiv.org/abs/2605.30208)
and it now lands low-risk diffs automatically. Anthropic says
["We tier our codebase by risk,"](https://claude.com/resources/articles/how-anthropic-secures-its-ai-native-software-development-lifecycle)
and "Entire codebases have strict human approval processes." It logs every
approval and has people review a risk-weighted sample.

A small team needs the same kind of rules, and each team will want its own.
Source control needs a rules engine the team can customize, which decides
what level of validation a change needs before it can land, and the server
enforces that decision on every land. A team might want an owner to verify
every migration by hand and let a comment-only change land once its checks
pass. A change that is edited after it was approved should lose that
approval, so an approval covers the code it was given for.

### It belongs to nobody

**Our code shouldn't be locked inside a company whose only business is
getting more money out of its customers.** GitHub belongs to Microsoft.
Cursor, which runs the Origin forge and owns Graphite,
[merged with SpaceX](https://www.sec.gov/Archives/edgar/data/0001181412/000162828026066880/spcx-20260930.htm)
in August 2026. OpenAI
[agreed to buy Pierre](https://the-decoder.com/openai-acquires-pierre-computer-company-to-make-git-keep-up-with-ai-coding-agents/),
a git storage company, in November 2026. Entire, the forge from GitHub's
former CEO, is closed source and
[raised a $60M seed](https://www.geekwire.com/2026/former-github-ceo-launches-new-developer-platform-with-huge-60m-seed-round/).
Each of them answers to a parent company or investors first, and the more
your work depends on their platform, the more they can charge for it.

The software every team depends on, like Linux, Postgres and git itself, is
open source, and that is a large part of why it has lasted and kept getting
better. Small teams need source control that is open, that any agent can
drive, and that a team can run on its own servers, so the lock-in of one
branch per pull request doesn't come back under a new owner.

## Building it in the open

I'm building [GitStack](https://gitstack.sh) to be that source control,
and it's open source, with the server under the AGPL and the `gs` CLI under
Apache 2.0. The code is at
[gitstack.sh/alethi-dev/gitstack](https://gitstack.sh/alethi-dev/gitstack),
where GitStack's own stacks are reviewed and landed. You can run it
yourself, and for teams that would rather not run a server, it's also
hosted at gitstack.sh. A stack is one
branch with many reviews carved from the agent's commits, and the reviews
land bottom-up, each with its own approvals. When the bottom review lands,
the server restacks the reviews above it. When an agent fixes a review low
in the stack, `gs` rebases everything above it, and one push updates every
review:

```bash
gs checkout r2
gs add .
gs amend --no-edit
gs push        # R2 revised, R3 and R4 rebased
```

`gs` uses git's verbs (`add`, `commit`, `amend`, `push`, `checkout`) and adds
a few for stacks, so anyone who knows git, agent or person, already knows
most of it. It covers everything an agent does, from carving reviews to
landing them, and it reads and commits without a clone. When a command fails in a way the
agent can recover from, the error carries a stable code and the next
command to run. `.gitstack/policy.toml` sets approvals by path, including
an owner's approval, and the checks a stack needs before it lands.
Changing a review's code resets its approvals. Any agent that
runs shell commands can drive it, and the web UI shows each stack review by
review for the times a person reads it.

The labs rebuilt source control for themselves, and the rest of us shouldn't
have to wait for one of them to sell us a copy.
