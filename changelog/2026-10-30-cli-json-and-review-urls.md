---
title: gs speaks JSON to scripts and links new reviews
date: 2026-10-30
summary: Created reviews print their URL; --json works on push, commit and review create; whoami fails when signed out; review create takes --description.
surface: cli
gs_version: 0.9.0
quiet: true
link: /docs/cli-conventions#json-output-and-errors
link_label: JSON output and errors
---

- Every review gs creates prints its web address on a line of its own, right
  after `created R<n>`.
- `--json` now works on `gs push`, `gs commit`, `gs amend` and
  `gs review create`, each printing one JSON document. Under `--json`, a
  failing command prints an error object with a stable `code` and a `hint`
  on stderr.
- `gs push` says `already up to date` whenever it had nothing to push.
- `gs whoami` exits non-zero when you are signed out or the server rejects
  your token, and `gs whoami --json` prints your handle, server and profile.
- `gs review create` and `gs commit --review` take `--description` or
  `--description-file` to describe a new stack in the same step.
