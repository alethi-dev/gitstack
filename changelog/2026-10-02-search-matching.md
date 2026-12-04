---
title: Global search finds more of what you type
date: 2026-10-02
summary: Words match in any order, files match fuzzily, path:line opens that line, and an empty search box shows your recent repos and reviews.
surface: web
---

The search in the top bar got a round of matching fixes:

- Repos, reviews, and files match your words in any order, and dashes,
  slashes, and underscores no longer get in the way.
- Files also match when the letters of your query appear in order, ranked
  after closer matches.
- A query naming a repo puts that repo first.
- `path/to/file.go:42` opens the file at line 42.
- `app R12` (or `alice/app R12`, or `app#R12`) jumps to review R12 in that
  repo.
- Opening an empty search box lists the repos and reviews you opened
  recently in this browser.
