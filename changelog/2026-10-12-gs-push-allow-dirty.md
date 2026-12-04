---
title: Push with local changes left out
date: 2026-10-12
summary: gs push --allow-dirty pushes your commits even when the working tree has uncommitted or untracked files. Those files stay local.
surface: cli
gs_version: 0.8.2
quiet: true
link: /docs/commits-and-syncing#gs-push
link_label: How gs push works
---

`gs push` refuses when the working tree has uncommitted or untracked changes,
because a forgotten `gs commit` is the usual cause. When the leftovers are
meant to stay local, such as scratch files, a build artifact, or an edit you
are not ready to commit, pass `--allow-dirty`. The commits push and everything
else stays in your working tree. The refusal now names the flag.

`gs review create`, `gs review split`, `gs review fold`, and
`gs commit --review` take the same flag for the push they make.
