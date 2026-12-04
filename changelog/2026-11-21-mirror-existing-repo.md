---
title: Mirror an existing repo to GitHub
date: 2026-11-21
summary: Run gs repo mirror-github, or use Mirror to GitHub in a repo's settings, to create a GitHub copy of a repo you already have and push every branch.
surface: both
gs_version: 0.12.4
quiet: true
---

- `gs repo mirror-github` creates a private GitHub repository for a repo
  that already lives on GitStack, links it as the repo's mirror and pushes
  every branch. `--owner`, `--name` and `--visibility` change the defaults.
- A repo's settings page has the same action under GitHub.
- It never uses a GitHub repository that already exists. If the GitStack app
  can't reach the new one yet, install the app and run it again to finish.
