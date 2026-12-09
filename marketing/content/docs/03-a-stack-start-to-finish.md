---
title: A stack, start to finish
description: Follow one feature from its first commit to a revert, through review, a mid-stack fix, a split, partial lands, a conflict with main and cleanup.
section: guides
tags: [stacks, review, landing, cli]
---

# A stack, start to finish

[Getting Started](/docs/getting-started) lands a small stack in one go, but
most stacks see more before they land. A reviewer asks for a fix near the
bottom, a review turns out too big, the bottom lands while the top is still in
review, someone else lands on `main`, and once in a while a land has to be
undone. This guide follows one feature through each of those, so you can see
how the commands fit together. [How GitStack works](/docs/how-gitstack-works)
explains the ideas behind them.

The commands ran against a local GitStack server, so the URLs point at
`127.0.0.1`. The output is what gs printed, trimmed where a line says `...`.

## Before you start

Suppose you are `dev`, an owner of `dev/sandbox`, a small Go web server, and
you are adding a per-client rate limit. Your reviewer is `dev2`, who can write
to the repository.

The repository's landing policy asks for one LGTM on every review and holds
owners to it:

```starlark
# .gitstack/policy.star
OWNERS_BYPASS = False

def review(r):
    return [lgtms(1)]
```

Without a policy, a review needs no LGTM and an owner can land anything, so
the approvals below would be optional.
[Writing a landing policy](/docs/writing-a-landing-policy) covers the rules
you can write.

## Commit in steps

Start a branch and commit each step as you finish it:

```bash
gs switch -c rate-limit
gs add ratelimit/config.go
gs commit -m "ratelimit: read the limits from the environment"
gs add ratelimit/bucket.go
gs commit -m "ratelimit: token bucket"
gs add ratelimit/limiter.go
gs commit -m "ratelimit: one bucket per client"
gs add main.go
gs commit -m "server: limit requests per client"
gs stack --commits
```

```text
  @ c4   feba708  server: limit requests per client                ┐
    c3   f2d8955  ratelimit: one bucket per client                 ├─  uncovered
    c2   e349906  ratelimit: token bucket                          │
    c1   483a9bc  ratelimit: read the limits from the environment  ┘

  ═══ main  6352322                                                    origin/main
```

`gs stack --commits` numbers the commits from the oldest, `c1` to `c4`. They
are `uncovered`, since no review holds them yet.

## Carve the reviews

Carve the four commits into three reviews, from the bottom up: the
configuration, the limiter, and the change that turns it on.

```bash
gs review create c1 -t "ratelimit: config from the environment"
gs review create c1..c3 -t "ratelimit: per-client token buckets"
gs review create -t "server: limit requests per client"
```

```text
pushed branch rate-limit
created R4 (position 1)
https://127.0.0.1:26565/dev/sandbox/reviews/R4
push deferred: commits above 483a9bcea0cc are still uncovered
next: gs review create   (the create that reaches the branch tip pushes the stack)
created R5 (position 2)
https://127.0.0.1:26565/dev/sandbox/reviews/R5
push deferred: commits above f2d8955f9b55 are still uncovered
next: gs review create   (the create that reaches the branch tip pushes the stack)
created R6 (position 3)
https://127.0.0.1:26565/dev/sandbox/reviews/R6
R4 patchset 1 (initial) P3
R5 patchset 1 (initial) P3
R6 patchset 1 (initial) P3
```

`c1` alone is that one commit. `c1..c3` is every commit after `c1` up to and
including `c3`. With no range, the last create takes whatever is left. It
reaches the top of the branch, so it pushes all three reviews, and each gets
its first patchset. [Commit ranges](/docs/reference-syntax#commit-ranges-for-review-create)
has every form.

R5 adds a limiter that nothing calls until R6. A review doesn't have to build
or pass tests by itself, because only the top of each batch you land needs
green checks.

## Ask for review

Say what the stack is for, add your reviewer, and mark the stack ready:

```bash
gs stack describe -m "The server answers every request, however fast a client sends them. This stack adds a per-client rate limit: R4 reads the limits from the environment, R5 adds the token buckets, R6 wires them into the handler. Lands bottom-up."
gs review reviewers R4 --add dev2
gs review reviewers R5 --add dev2
gs review reviewers R6 --add dev2
gs stack ready
gs stack
```

```text
set stack description for rate-limit
added reviewer dev2 on R4
added reviewer dev2 on R5
added reviewer dev2 on R6
R4 to R6 ready; 1 reviewer notified
The server answers every request, however fast a client sends them. This stack adds a per-client rate limit: R4 reads the limits from the environment, R5 adds the token buckets, R6 wires them into the handler. Lands bottom-up.

> R6  review  server: limit requests per client       ps1
  R5  review  ratelimit: per-client token buckets     ps1
  R4  review  ratelimit: config from the environment  ps1
```

A new review starts as a draft, and drafts notify no one. `gs stack ready`
moves the stack's [ready line](/docs/stacks-and-navigation#the-ready-line) to
the top, which notifies `dev2`. The description is
what a reviewer reads before any single review
([gs stack describe](/docs/stacks-and-navigation#gs-stack-describe)).

## The first round of review

`dev2` reads the stack, asks about R4 and approves R6 as it is. They can run
these from any directory, since `--repo` names the repository:

```bash
gs review comment R4 -m "A burst of 0 lets no request through. Can FromEnv reject anything below 1?" --repo dev/sandbox
gs review approve R6 --repo dev/sandbox
```

```text
comment 01M9BVN8ATAD7ZQGMK35FFQQC1 on R4
approved R6
```

Each review gets its own LGTM, so `dev2` can approve the top before the
bottom. Back in your clone, read the open threads:

```bash
gs review comments R4 --unresolved
```

```text
01M9	open	dev2		A burst of 0 lets no request through. Can FromEnv reject anything below 1?
```

## Fix a review in the middle

The fix belongs in R4, under two other reviews. Move to R4, change its
commit, and push:

```bash
gs checkout r4
# in ratelimit/config.go, refuse a burst below 1
gs add ratelimit/config.go
gs amend --no-edit --resolves 01M9
gs push
gs top
```

```text
amended 84b947c
R4 patchset 2 (revised) P4
R5 patchset 2 (rebased) P4
R6 patchset 2 (rebased) P4
resolved thread 01M9BVN8ATAD7ZQGMK35FFQQC1
R4  needs an LGTM
R5  needs an LGTM
R6  approved
```

`gs amend` rewrote R4's commit and replayed R5 and R6 on top of it, so you
never rebase by hand. The push names what happened to each review:

- R4 is `revised`. Its own change is new, so it needs a fresh LGTM.
- R5 and R6 are `rebased`. Only the commit below them moved, so their code
  reads the same, and R6 keeps the LGTM `dev2` gave it.

`--resolves 01M9` resolved the thread with the push. `gs top` takes you back
to the top of the stack. See [gs amend](/docs/commits-and-syncing#gs-amend)
and [gs push](/docs/commits-and-syncing#gs-push) for the patchset kinds.

## Split a review that grew

`dev2` asks for R5 in two parts:

```bash
gs review comment R5 -m "Can the bucket be its own review? I'd like to check the refill math apart from the per-client map." --repo dev/sandbox
```

R5 holds two commits, so it can split between them. Find the split point:

```bash
gs stack --commits
```

```text
  @ c4   5868acd  server: limit requests per client                ──  R6  [review]  server: limit requests per cl…

    c3   98684f2  ratelimit: one bucket per client                 ┐  R5  [review]  ratelimit: per-client token b…
    c2   b8ca0c1  ratelimit: token bucket                          ┘

    c1   84b947c  ratelimit: read the limits from the environment  ──  R4  [review]  ratelimit: config from the en…

  ═══ main  6352322                                                    origin/main
```

Split R5 at `c2`, give R5 a title that fits what is left, and answer the
thread:

```bash
gs review split R5 --at c2 -t "ratelimit: one bucket per client"
gs review retitle R5 -t "ratelimit: token bucket"
gs review reply R5 01M9BVPF -m "Split: R5 is the bucket, R7 the per-client map."
gs review resolve R5 01M9BVPF
```

```text
split R5 → R7 (position 3)
https://127.0.0.1:26565/dev/sandbox/reviews/R7
R5 patchset 3 (revised) P5
R7 patchset 1 (initial) P5
retitled R5 → "ratelimit: token bucket"
replied on 01M9BVPFETPQ8RXFVG4V211W84
resolved 01M9BVPFETPQ8RXFVG4V211W84
```

`c2` becomes R5's tip, and the commit above it becomes a new review, R7,
between R5 and R6. Review ids count up across the repository, so the new
review gets the next free one, whatever its place in the stack. R6 didn't
change and keeps its LGTM. Reply before you resolve, because a reply on a
resolved thread opens it again. See [gs review split](/docs/reviews#gs-review-split).

```bash
gs stack
```

```text
The server answers every request, however fast a client sends them. This stack adds a per-client rate limit: R4 reads the limits from the environment, R5 adds the token buckets, R6 wires them into the handler. Lands bottom-up.

> R6  approved  server: limit requests per client       ps2  LGTM 1
  R7  review    ratelimit: one bucket per client        ps1
  R5  review    ratelimit: token bucket                 ps3
  R4  review    ratelimit: config from the environment  ps2
...
```

The description still names three reviews. Write it again so it names R7:

```bash
gs stack describe -m "The server answers every request, however fast a client sends them. This stack adds a per-client rate limit: R4 reads the limits from the environment, R5 adds a token bucket, R7 keeps one bucket per client, and R6 wires them into the handler. Lands bottom-up."
```

## Land the bottom first

`dev2` approves R4 and R5 but wants more time on R7, and the two below it can
land without waiting:

```bash
gs submit R5
```

```text
submitted R4 → main 7528b1467d7089d0bd4baf990c4ba6c94d2eb434
submitted R5 → main 2305963f5971e26983a6cd1526a72e8ccc495565
restacked R7 → patchset 2
restacked R6 → patchset 3
synced 2 review(s); reset rate-limit to 3ab3a6a1c009
```

Reviews land bottom-up, so `gs submit R5` lands R4 and R5 together, one
commit each. The server then moves R7 and R6 onto the new `main`. Those are
rebases, so R6 still has its LGTM. Your branch is reset to match, with no
`gs sync` needed.

If your policy asks for checks, a batch like this one needs them green on its
top commit only, R5's tip. When they haven't run there, `gs submit` asks for
them and waits. See [gs submit](/docs/landing-and-cleanup#gs-submit) and
[Batch and per-review checks](/docs/writing-a-landing-policy#batch-and-per-review-checks).

## Land after main moves

Meanwhile `dev2` lands a change of their own from their clone. They update
their `main`, make a one-review stack, and land it once you approve it:

```bash
gs sync
gs switch -c readme-run
# add a "Run it" section to README.md
gs add README.md
gs commit -m "readme: how to run the server" --review -t "readme: how to run the server"
gs stack ready
gs submit
gs cleanup
```

`main` has moved past your stack. `dev2` approves R7, and you land it as it
is:

```bash
gs submit R7
```

```text
submitted R7 → main 24d2da7b08e4ffcc88b2d8fe8af7bf8f4fd6a6bc
restacked R6 → patchset 4
synced 1 review(s); reset rate-limit to 8df3d7e1049a
```

```bash
gs fetch -q
git log --oneline -5 origin/main
```

```text
24d2da7 ratelimit: one bucket per client
5a97580 readme: how to run the server
2305963 ratelimit: token bucket
7528b14 ratelimit: config from the environment
6352322 policy: one LGTM for every review
```

A land replays each review onto the current `main`, so a stack lands from
behind with no preparation. History stays linear, with R7 on top of the
README change and no merge commit.

## Fix a conflict with main

`dev2` lands one more change, R9, which edits the greeting in `main.go`. R6
rewrites the same lines, and this time the land stops:

```bash
gs submit R6
```

```text
gs: R6: review R6 conflicts with the moved base branch; rebase and push (behind_base)
conflicting files: main.go
next: gs sync   (rebases the stack onto the moved base; resolve, gs add <files>, gs sync --continue), then submit again
```

A land refuses only when a review conflicts with the new `main`, and the
refusal names the files. `gs sync` rebases the stack onto the new `main` and
pauses on the conflict:

```bash
gs sync
```

```text
gs: rebasing the stack onto main hit a conflict
  next: resolve, gs add <files>, then gs sync --continue   (or 'gs sync --abort' to discard)
```

`main.go` has the usual conflict markers:

```text
func main() {
<<<<<<< HEAD
	fmt.Println("hello from the sandbox")
=======
	cfg, err := ratelimit.FromEnv()
...
		w.Write([]byte("hello, world\n"))
	})
	log.Fatal(http.ListenAndServe(":8080", nil))
>>>>>>> 8df3d7e (server: limit requests per client)
}
```

Keep R6's handler and use the new greeting in it, then continue:

```bash
gs add main.go
gs sync --continue
gs stack
```

```text
synced; stack rebased onto the base
The server answers every request, however fast a client sends them. This stack adds a per-client rate limit: R4 reads the limits from the environment, R5 adds a token bucket, R7 keeps one bucket per client, and R6 wires them into the handler. Lands bottom-up.

> R6  review  server: limit requests per client  ps5
```

`gs sync --continue` finished the rebase and pushed. Resolving the conflict
changed R6's own code, so patchset 5 is a revision and R6's LGTM is gone.
`dev2` reads the resolution and approves it again. See
[gs sync](/docs/commits-and-syncing#gs-sync).

## Land the rest

```bash
gs submit --stack
gs cleanup
```

```text
submitted R6 → main 0e84646df6c1a8a3929de57760dc8d0675d69a86
cleared local manifest (server has no reviews on this branch)
reconciled rate-limit to origin/main (0e84646df6c1) - stack landed
already in sync
deleted remote branch origin/rate-limit
deleted local branch rate-limit; now on main
```

`gs submit --stack` lands every review left, or none if one is blocked.
Once the last review lands, `gs cleanup` deletes the branch here and on the
server and puts you on `main`. Each review is one commit on `main`, named for
its title:

```bash
git log --oneline -8
```

```text
0e84646 server: limit requests per client
7a7cdfd server: a friendlier greeting
24d2da7 ratelimit: one bucket per client
5a97580 readme: how to run the server
2305963 ratelimit: token bucket
7528b14 ratelimit: config from the environment
6352322 policy: one LGTM for every review
95b3c15 seed sandbox main
```

See [gs cleanup](/docs/landing-and-cleanup#gs-cleanup).

## Undo a land

Say the rate limit turns out to block clients it shouldn't.
Take it out by reverting R6, the review that turned it on:

```bash
gs revert R6
gs stack
```

```text
created R10 (position 1)
https://127.0.0.1:26565/dev/sandbox/reviews/R10

reverted 1 landed review(s) onto revert-r6:
  Revert: server: limit requests per client  (was R6)
next: gs submit --stack   (after LGTM) to land the revert
> R10  draft  Revert: server: limit requests per client  ps1
```

`gs revert` starts a new branch, `revert-r6`, from the tip of `main`, with a
`Revert:` review for each review you name. `main` is never rewritten, and the
revert lands on top under the same landing policy as any other change. Ask for review, then land it once `dev2` approves:

```bash
gs review reviewers R10 --add dev2
gs stack ready
gs submit --stack
gs cleanup
```

```text
added reviewer dev2 on R10
R10 ready; 1 reviewer notified
submitted R10 → main dce98b87163c8ef63ac3c753628f5a6f0312f231
cleared local manifest (server has no reviews on this branch)
reconciled revert-r6 to origin/main (dce98b87163c) - stack landed
already in sync
deleted remote branch origin/revert-r6
deleted local branch revert-r6; now on main
```

The limiter from R4, R5 and R7 stays on `main`. To turn it back on, fix it and
land the change in a new stack.

## Where to go next

- [Stacks & navigation](/docs/stacks-and-navigation): reading a stack and
  moving around it.
- [Reviews](/docs/reviews): split, fold, reorder and the rest of the ways to
  reshape a stack.
- [Feedback & approvals](/docs/feedback-and-approvals): threads, LGTMs and
  reviewers.
- [Landing & cleanup](/docs/landing-and-cleanup): what a land needs, and
  what happens when one turns `main` red.
