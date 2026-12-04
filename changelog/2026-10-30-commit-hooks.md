---
title: gs commit runs your git hooks
date: 2026-10-30
summary: gs commit and gs amend now run pre-commit, prepare-commit-msg, commit-msg and post-commit like git commit. --no-verify skips the checks.
surface: cli
gs_version: 0.9.0
quiet: true
link: /docs/commits-and-syncing#git-hooks
link_label: Git hooks
---

- `gs commit` and `gs amend` run the repo's `pre-commit`, `prepare-commit-msg`,
  `commit-msg` and `post-commit` hooks, the same way `git commit` does,
  including hooks set up through `core.hooksPath`.
- `--no-verify` (or `-n`) skips `pre-commit` and `commit-msg`.
- Commits gs makes on its own, such as restacking the reviews above an edit,
  `gs sync`, `gs revert` and `gs autostack`, never run hooks.
- A commit in the middle of a stack now refuses when tracked files have
  unstaged changes, since restacking the reviews above would discard them.
