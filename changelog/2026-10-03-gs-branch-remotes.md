---
title: gs branch can list remote branches
date: 2026-10-03
summary: gs branch -r lists remote branches and -a lists local and remote together, with review counts where gs knows them.
surface: cli
gs_version: 0.7.2
quiet: true
---

`gs branch` still lists your local branches by default. Two new flags match
git's:

- `gs branch -r` lists remote-tracking branches, such as `origin/main`.
- `gs branch -a` lists local branches first, then remote ones.

A remote row shows its review count when this clone has that branch's stack,
and `remote` otherwise. Run `gs fetch` first to see the latest remote
branches.
