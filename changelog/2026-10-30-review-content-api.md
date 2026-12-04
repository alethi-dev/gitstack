---
title: A review's commits and patch over the API
date: 2026-10-30
summary: The API now serves a review's commits with their messages, its whole patch a page at a time, and its added, removed and changed file counts.
surface: web
quiet: true
---

- `GET /api/v1/repos/{ns}/{name}/reviews/{id}/commits` lists a patchset's
  commits, oldest first, with each one's subject, body, author, time and
  line counts.
- `GET /api/v1/repos/{ns}/{name}/reviews/{id}/patch` serves the same diff
  the review page shows, a page of files at a time, so large reviews come
  through whole.
- The review detail carries `additions`, `deletions` and `changed_files`.
- A review that landed by fast-forward no longer shows an empty diff.
