---
title: Tags made on GitHub come into GitStack
date: 2026-11-22
summary: A tag created on GitHub now appears in GitStack. gs repo pull-github --tags imports older ones, and tags the two sides disagree on show in mirror-status.
surface: both
gs_version: 0.13.0
quiet: true
---

- When someone creates a tag on a mirrored repo's GitHub side, GitStack
  fetches it, with its commits.
- `gs repo pull-github --tags` imports every tag GitStack is missing, such as
  ones made before this change.
- A tag both sides have at different commits keeps GitStack's version. It
  shows as a conflict in `gs repo mirror-status` and on the repo's home page.
- Deleting a tag on GitHub leaves it in GitStack.
