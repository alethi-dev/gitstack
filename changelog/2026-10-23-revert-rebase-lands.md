---
title: Revert reviews that landed by rebase
date: 2026-10-23
summary: gs revert, the review page's Revert and the automatic revert on red now undo a review that landed by rebase, in one revert commit.
surface: both
gs_version: 0.8.12
quiet: true
---

A review landed with `gs submit --rebase` can now be undone like any other:
`gs revert`, the review page's Revert and the automatic revert on a red
branch each undo all of its commits in one revert commit. Before, a broken
rebase land had to be reverted by hand.
