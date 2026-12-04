---
title: Review activity and an involves filter in the API
date: 2026-10-30
summary: Reviews carry activity_at, the last time anything happened on them, the list can sort by it, and involves lists the reviews a user takes part in.
surface: web
quiet: true
---

- Every review in `GET /api/v1/repos/{ns}/{name}/reviews` and the review
  detail carries `activity_at`: the latest of its pushes, land or abandon,
  comments, replies, resolves, LGTMs, and title or reviewer edits.
- `?sort=activity` pages the list by `activity_at`, newest first.
- `?involves=<handle>` lists the reviews a user wrote, was asked to review,
  commented or replied on, or approved. It combines with the other filters
  and with paging.
