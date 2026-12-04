---
title: Find the review behind a commit
date: 2026-10-14
summary: gs review for <commit> names the review that landed a commit, and commits GitStack creates on land now carry a Reviewed-on line.
surface: both
gs_version: 0.8.3
quiet: true
link: /docs/reviews#gs-review-for
link_label: How gs review for works
---

`gs review for <commit>` prints the review that landed a commit: its id, title,
status, and link. It takes a full or short SHA, or anything git resolves, such
as `HEAD~2` or a tag, and `--json` prints the same as JSON. It works for every
commit a land brought in, including the middle commits of a rebase land.

Commits that GitStack creates when it lands a review, such as squash and merge
commits, now end with a `Reviewed-on:` line that links to the review. The
commit page and the code browser's last-change bar name the review for any
landed commit as well.
