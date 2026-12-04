---
title: Comment on a range of lines
date: 2026-10-05
summary: Drag across the gutter in a review diff to comment on several lines at once. Clicking a thread highlights the lines it covers.
surface: web
---

Press a line's + in a review diff and drag up or down to pick the lines you
want to comment on. Releasing opens the comment box on that span, a plain
click still comments on one line, shift-click extends the selection, and
Escape cancels. The posted thread sits under the last line it covers and
marks the whole span, and the Comments rail labels it with the range, like
`main.go:3-6`.

Clicking into any thread now highlights the lines it is about, and clicking
anywhere on a thread's header folds or unfolds it. The comment box and thread
cards were also restyled to match the rest of the app.

Range comments work on native reviews. Reviews synced from a GitHub pull
request keep single-line comments, since GitHub takes one line per inline
comment. From the CLI, `gs review comment --line N:M` already makes the same
range comments.
