---
title: Broken lands are reverted for you
date: 2026-10-17
summary: When a land turns a required check red, GitStack re-runs it once, then reverts that land and lands the revert. Set on_red = "notify" to only comment.
surface: web
link: /docs/landing-and-cleanup#when-a-land-breaks-the-branch
link_label: When a land breaks the branch
---

A land no longer waits on CI for the commit it makes. When a land turns one
of the repo's required checks red on the branch it landed into, GitStack
re-runs the failed GitHub Actions jobs once to rule out a flaky test. If they
fail again and the commit before the land passed, it reverts that land and
lands the revert right away. The reverted review shows a Reverted strip and
gets a comment naming the failing checks.

If the commit before the land has no result, GitStack re-runs CI on earlier
lands until it finds the one that broke the branch. A revert is never
reverted automatically, and a branch fixed forward in the meantime is left
alone.

Re-running needs the GitHub App's Actions read and write permission. Until a
repo's installation has it, GitStack only comments. To only ever comment, set
`on_red = "notify"` in the `[landing]` table of `.gitstack/policy.toml`.
