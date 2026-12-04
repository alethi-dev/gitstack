---
title: Comment on removed lines
date: 2026-10-30
summary: Hover a removed line in a review's diff and click + to comment on it, or run gs review comment --side old. The thread follows that line through rebases.
surface: both
gs_version: 0.9.0
quiet: true
---

- In a review's diff, a removed line now offers the same + button as an
  added one, in the unified and split views.
- `gs review comment R<n> --file F --line N --side old` comments on line N
  of the file before the change.
- When the review is rebased, the thread moves with its line, and shows as
  outdated if the line itself changed.
- Comments on removed lines in a GitHub pull request now show on the
  removed side.
- `gs review comments` shows where each thread sits, such as `main.go:6 (old)`.
