---
title: gs review ci runs your Buildkite and webhook builds
date: 2026-11-22
summary: gs review ci asks every CI integration on the repo to build a review's tip and prints a link to each build.
surface: cli
gs_version: 0.13.0
quiet: true
---

- `gs review ci <review>` now asks the repo's CI integrations (Buildkite or
  a webhook builder) to build the review's tip, along with GitHub Actions
  on a mirrored repo. It prints one line per build with its link.
- If the tip's last build failed or was cancelled, it runs that build again
  and says `retried`. Asking again for a tip that already has a build
  shows it as `already started` instead of starting another.
