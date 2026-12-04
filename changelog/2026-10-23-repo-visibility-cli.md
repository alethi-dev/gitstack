---
title: Change repo visibility from the CLI
date: 2026-10-23
summary: gs repo visibility public or private changes a repo you own, after asking you to confirm.
surface: cli
gs_version: 0.8.11
quiet: true
link: /docs/repo-lifecycle#gs-repo-visibility
link_label: gs repo visibility
---

`gs repo visibility public` or `gs repo visibility private` changes the
visibility of a repo you own, the repo in the current directory unless you
name another. It asks you to confirm first, and `--force` skips the question
for scripts. A repo that already has that visibility is left as it is.
