---
title: gs add stages .gitstack config files
date: 2026-10-03
summary: A new .gitstack/policy.toml, checks.toml, or owners.toml can be staged with gs add. gs no longer hides config files from git.
surface: cli
gs_version: 0.7.2
fix: true
quiet: true
---

gs keeps its own bookkeeping in `.gitstack/` and tells git to ignore it. It
used to ignore the whole directory, which also hid a new `policy.toml`,
`checks.toml`, or `owners.toml`, so `gs add` refused to stage it.

Now only the bookkeeping is ignored. Config files show up in `git status`,
and `gs add .gitstack/policy.toml` stages them like any other file, even in
a repo whose own `.gitignore` lists `/.gitstack/`. Existing clones switch to
the new rule the next time gs writes its bookkeeping.
