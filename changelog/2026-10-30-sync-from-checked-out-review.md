---
title: gs sync works from a checked-out review
date: 2026-10-30
summary: After gs checkout R2, gs sync now rebases the stack onto a moved base and puts you back on R2, instead of saying it was already in sync.
surface: cli
gs_version: 0.9.3
quiet: true
fix: true
link: /docs/commits-and-syncing#gs-sync
link_label: How gs sync works
---

- `gs sync` from a review you checked out with `gs checkout` used to skip
  the rebase and print "already in sync", even when main had moved. It now
  syncs the branch and returns you to the same review on the rebased stack,
  still detached. `gs top` takes you back to the branch as before.
- From a detached commit that is not part of the stack, or a detached HEAD on
  the default branch, `gs sync` refuses with `detached_head` and points at
  `gs top`.
