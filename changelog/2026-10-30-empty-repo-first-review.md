---
title: Empty repos can take their first review
date: 2026-10-30
summary: gs init seeds main with an empty first commit, and gs repo seed does the same for a repo made with gs repo create.
surface: cli
gs_version: 0.9.0
quiet: true
fix: true
link: /docs/repo-lifecycle#gs-repo-seed
link_label: gs repo seed
---

A brand-new repo has no commits on `main`, so the first review had nothing to
stack on or land into and stopped with a raw git error. `gs init` now pushes an
empty first commit to `main`, so your first review lands like any other.

For a repo made with `gs repo create`, run `gs repo seed` (or create it with
`--seed`). Inside a clone, commits you already made on a branch move on top of
the new commit. Until `main` has a commit, `gs review create` and
`gs stack --commits` say `main has no commits yet` and point at `gs repo seed`.
