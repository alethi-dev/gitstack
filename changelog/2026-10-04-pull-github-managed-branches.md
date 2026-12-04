---
title: Pull from GitHub, and let GitHub own a branch
date: 2026-10-04
summary: gs repo pull-github brings GitHub's branches into GitStack, and github_managed in policy.toml marks branches like production that GitHub owns.
surface: both
gs_version: 0.7.3
quiet: true
link: /docs/configuration-and-files#gitstackpolicytoml
link_label: The policy.toml reference
---

`gs repo pull-github` brings GitHub's branches into GitStack. It
fast-forwards by default; `--force <branch>` takes GitHub's version of a
branch the two sides disagree on, and `--dry-run` shows the plan. It never
overwrites the default branch or a branch with open reviews. Repo owners
and admins can run it.

For a branch GitHub owns, such as a deploy branch a script pushes to GitHub,
add it to `.gitstack/policy.toml`:

```toml
[mirror]
github_managed = ["production"]
```

GitStack then follows GitHub's version of that branch, rollbacks included,
never pushes it, refuses pushes and lands into it, and never prunes it. The
default branch can't be GitHub-managed.
