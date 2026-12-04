---
title: Rename and archive repositories
date: 2026-12-02
summary: Rename a repository within its namespace, or archive it to make it read-only, in its settings or with gs repo rename and gs repo archive.
surface: both
gs_version: 0.20.0
quiet: true
link: /docs/repo-lifecycle#gs-repo-rename
link_label: Renaming a repo
---

Rename a repository from the Danger zone in its settings or with
`gs repo rename`. Old links and clones keep working under the old name until
someone creates a repository with it, and gs prints the `gs remote set-url`
command that points a clone at the new name. Open stacks keep their reviews
and still land.

Archive a repository to make it read-only for everyone. Clone, fetch and
browsing still work; pushes, new reviews, comments and issues are
refused until an owner runs `gs repo unarchive` or unarchives it in settings.
