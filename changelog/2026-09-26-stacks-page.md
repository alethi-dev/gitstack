---
title: Every stack in a repo on one page
date: 2026-09-26
summary: The new Stacks page lists a repo's open, landed, and abandoned stacks. Filter to yours, ones that need your review, ready, blocked, or stale.
surface: web
quiet: true
---

The Open stacks list on a repo's home page stops at 10. Every stack now
has a home on the Stacks page at `/<namespace>/<repo>/stacks`.

It has tabs for open, landed, and abandoned stacks, and filters for open
ones: Mine, Needs my review, Ready to land, Blocked, and Stale (no push in
7 days). You can search, sort by last update, creation, or size, and page
through the results. Each row shows the stack's status, reviews, approvals,
and open threads, and the list refreshes as people push.
