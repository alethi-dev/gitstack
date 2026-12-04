---
title: History stays linear
date: 2026-10-17
summary: Reviews land as one squash commit or as their own commits rebased on top. Rebase lands no longer need gs sync when main moved. --merge is refused.
surface: both
gs_version: 0.8.5
link: /docs/landing-and-cleanup#gs-submit
link_label: How landing works
---

Every land now puts commits on top of the base branch and never adds a merge
commit. A review lands as one squash commit (the default) or, with
`--rebase`, as its own commits replayed on top.

Why linear history:

- Each commit a land puts on the base is part of a reviewed change, so
  `git log` reads as the list of landed reviews. Squash commits and replayed
  rebase commits name their review in a `Reviewed-on:` trailer, and
  `gs review for <commit>` finds the review behind any landed commit.
- `git log` and `git bisect` step through those commits one at a time, with
  no merge commits to skip and no second parents to follow.
- Undoing a squash-landed review with `gs revert` is one revert commit, with
  no parent to pick.

What changed:

- A rebase land no longer needs `gs sync` after the base moved: the server
  replays the review's commits on top of the new base when it lands. Only a
  real conflict stops a land, and gs now names the conflicting files.
- `gs submit --merge` is refused, and the web Land menu offers squash or
  rebase. A review an older gs created with `--merge` lands as squash, and
  reviews that landed with a merge commit before still revert.
- `gs submit -m` sets the squash commit message of the review you submit.
- Merging a pull request from GitStack uses squash or rebase.
