---
title: GitStack never overwrites a branch changed on GitHub
date: 2026-10-04
summary: Pushes, automatic retries, and resync-github now leave a branch alone if someone moved it on GitHub, like a rollback. resync-github --force <branch> overrides.
surface: both
gs_version: 0.7.3
fix: true
quiet: true
link: /docs/repo-lifecycle#gs-repo-resync-github
link_label: How resync decides
---

GitStack only updates a branch on GitHub when GitHub is missing it or still
has the commit GitStack last pushed there. If someone moved the branch on
GitHub directly, for example rolling a deploy branch back, every push to
GitHub refuses instead of overwriting it.

`gs repo resync-github` lists the branches it skipped. To pick a side:

- Keep GitHub's version: `gs repo pull-github --force <branch>`
- Keep GitStack's version: `gs repo resync-github --force <branch>`
