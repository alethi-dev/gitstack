---
title: Remove a leaked key or file from landed history
date: 2026-12-30
summary: Repo owners can remove a leaked key or file from landed history with gs repo rewrite-history. Reviews, comments and approvals are kept.
surface: both
gs_version: 0.25.0
quiet: true
link: /docs/removing-content-from-history
link_label: Removing content from history
---

Deleting a file in a new commit leaves it in every older one. A repository
owner can now take a file or a piece of text out of all of them, landed
commits included. `gs repo rewrite-history remove` takes a list of texts, the
paths of files, or both. It cleans a copy of the history on your machine,
checks that nothing else changed, and uploads the result.

Nothing changes until you confirm on the web. The page first shows which
files, branches and reviews change, and what happens on GitHub if the
repository is mirrored. Reviews, comments and approvals move to the new
commits, and links to the old commits redirect. The removed files stop being
served at once. For 7 days, unless you choose to delete them sooner, the
server's operator can still undo the rewrite if nothing has been pushed or
landed since.

GitStack refuses a push that brings the old commits or files back. In a
clone from before the rewrite, run `gs sync` to move your own commits onto
the new history. Revoke a leaked key first: a rewrite cannot reach clones
that already exist.
