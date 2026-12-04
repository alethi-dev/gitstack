---
title: Stacks can land into any branch
date: 2026-10-01
summary: Start a stack on a release branch with gs review create --base, or move one later with gs review rebase --stack --onto.
surface: both
gs_version: 0.7.0
highlight: true
link: /docs/reviews#gs-review-rebase
link_label: Retargeting in the docs
---

A stack used to land into the repo's default branch, always. Now each stack
has its own base, so you can carry a fix on `release/1.x` the same way you
work on `main`.

Name the base on the stack's first review. Later reviews inherit it,
`gs submit` lands into it, `gs sync` restacks onto it, and `gs stack` prints
`lands into release/1.x`.

```bash
gs worktree add hotfix --base origin/release/1.x
gs review create --base release/1.x -t "fix: release crash"
```

To move a stack you already have, retarget it on the server, then adopt the
result locally:

```bash
gs review rebase --stack --onto release/1.x
gs sync
```

On the web, the new-review popover on a repo's home page has an "into"
picker that records the base the same way.

Every machine that touches a stack with a base needs gs 0.7.0 or newer. An
older gs stops with `unknown field "base"`; upgrade with
`brew upgrade alethi-dev/tap/gs`.
