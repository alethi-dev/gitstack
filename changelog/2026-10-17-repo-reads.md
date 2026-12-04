---
title: Read a repo without cloning it
date: 2026-10-17
summary: New gs repo cat, ls, search, symbols, refs, log and diff commands read files, search code, history and diffs over the API, with no clone.
surface: cli
gs_version: 0.8.5
link: /docs/repo-lifecycle#read-a-repo-without-a-clone
link_label: The read commands
---

The `gs repo` read commands look at a repository from any directory, with no
clone and nothing on disk:

- `gs repo cat` prints a file and `gs repo ls` lists a folder.
- `gs repo search` searches the code, with regular expressions and path
  globs.
- `gs repo symbols` finds functions and types by name, and `gs repo refs`
  shows where a name is defined and used.
- `gs repo log` shows history, optionally for one path.
- `gs repo diff` shows what one branch or commit changes relative to another.

Each takes the repo as its first argument and accepts `--json`, so scripts
and agents can use them directly.
