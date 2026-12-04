---
title: A landed branch's leftover stack data no longer blocks commits
date: 2026-10-03
summary: Commands on a new branch clear stack data left by a fully landed branch, instead of asking you to delete a file by hand.
surface: cli
gs_version: 0.7.2
fix: true
quiet: true
---

After a stack landed, gs could keep that branch's stack data in
`.gitstack/branch-reviews.json`. On the next branch, `gs commit` refused and
told you to delete the file yourself.

Now `gs commit`, `gs amend`, `gs push`, `gs review create`, and `gs switch`
check with the server first. If every review in the leftover data has landed
or been abandoned, gs clears it and carries on. Stack data that
was never pushed is still kept, and gs tells you to run
`gs switch <branch> && gs push` to publish it.
