---
title: Tokens for scripts and headless machines
date: 2026-10-30
summary: gs auth token prints your token for integrations, GS_TOKEN and GS_SERVER sign gs in without a browser, and gs auth prune clears stale git credential helpers.
surface: cli
gs_version: 0.9.0
quiet: true
link: /docs/configuration-and-files#tokens-for-scripts-and-headless-machines
link_label: Tokens for scripts
---

- `gs auth token` prints the token for the profile gs would use in the
  current directory, so tools can call the API as you without reading gs's
  files. `--json` adds the server and profile.
- Set `GS_TOKEN` and `GS_SERVER` on a machine where `gs login` can't open a
  browser. gs uses them for API calls and for git pushes and fetches, and
  nothing is written to disk.
- `gs logout` now removes the git credential helper its login added, and
  `gs auth prune` removes old helpers left behind for servers you no longer
  use. `--dry-run` shows what it would remove.
