---
title: Partial and sparse clones
date: 2026-10-17
summary: gs clone --partial skips old file versions until a command needs them, and --sparse <folder> checks out only the folders you name.
surface: cli
gs_version: 0.8.5
quiet: true
link: /docs/repo-lifecycle#gs-clone
link_label: How gs clone works
---

`gs clone --partial` downloads every commit but only the file contents the
checkout needs. An older version of a file downloads from the server the first
time a command needs it, such as `git blame` or checking out an old commit.
Builds, tests and editors work as in any clone.

`gs clone --sparse <folder>` checks out only that folder, and the clone is
partial, so other folders are not downloaded. Repeat the flag for more
folders.

A plain `gs clone` still makes a full clone. Plain `git clone
--filter=blob:none` works against GitStack too.
