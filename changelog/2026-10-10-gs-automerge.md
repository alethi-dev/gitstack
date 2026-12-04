---
title: Automerge from the gs CLI
date: 2026-10-10
summary: Turn on automerge when you carve a review with --automerge, or toggle it on an existing stack with gs stack automerge on|off.
surface: cli
gs_version: 0.8.0
quiet: true
---

Automerge used to be a button on the review page. gs can now turn it on as
well. Pass `--automerge` to `gs review create` or `gs commit --review`, or run
`gs stack automerge on` on a stack you already have. `gs stack automerge off`
turns it off, and `gs stack` shows `automerge on` while it is on.

With automerge on, GitStack lands the whole stack as soon as every review is
approved and CI is green. It turns on once the whole stack is pushed, so a
stack you are still carving never lands halfway.
