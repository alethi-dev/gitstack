---
title: mirror-status checks GitHub directly
date: 2026-10-04
summary: gs repo mirror-status now reads GitHub's branches, so a branch updated on GitHub shows ok instead of missing, and resync is suggested only when it is safe.
surface: cli
gs_version: 0.7.3
fix: true
quiet: true
link: /docs/repo-lifecycle#gs-repo-mirror-status
link_label: mirror-status states
---

`gs repo mirror-status` used to judge each branch only by what gs had pushed
to GitHub, so a branch pushed to GitHub some other way read as `missing`.
It now compares against GitHub's real branches:

- `ok`: GitHub and GitStack match, including branches updated on GitHub.
- `missing` or `stale`: GitHub is missing the branch or still has an older
  commit gs pushed. `gs repo resync-github` fixes these.
- `moved`: someone changed the branch on GitHub directly. gs leaves it
  alone and shows how to keep either side.
- `managed`: the branch is GitHub-managed (see `policy.toml`).
