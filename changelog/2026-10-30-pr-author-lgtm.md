---
title: A pull request's author can't approve it in GitStack
date: 2026-10-30
summary: On a review synced or ejected from a GitHub pull request, the LGTM of the person who wrote the PR no longer counts toward the landing policy.
surface: web
fix: true
quiet: true
---

A review synced from a GitHub pull request is recorded as written by
GitStack, so the person who opened the PR could give it an LGTM that
counted, and an owner or automerge could then land it on that approval.
GitStack now treats the account linked to the PR author's GitHub account as
the review's author when it counts approvals, before and after an eject:

- Their LGTM doesn't count toward `min_lgtms`, a requested-reviewer rule,
  or an owner's LGTM, on the land gate, automerge, the review page, the
  dashboard, and `gs stack`.
- They aren't offered the LGTM, and the dashboard doesn't ask them to
  review their own PR.
- `?involves=<handle>` in the reviews API lists the PRs they wrote.
