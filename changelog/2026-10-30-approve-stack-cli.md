---
title: Approve a whole stack from the CLI
date: 2026-10-30
summary: gs review approve --stack approves every review in the stack you can approve, each at its latest patchset.
surface: cli
gs_version: 0.9.2
quiet: true
link: /docs/feedback-and-approvals#gs-review-approve
link_label: gs review approve
---

- `gs review approve R2 --stack` approves the open reviews of R2's stack,
  above and below it, that you didn't write and haven't approved yet. It
  prints the reviews it approved.
- If it can't approve one, it names that review and exits non-zero after
  approving the rest. It can't be combined with `--patchset`.
