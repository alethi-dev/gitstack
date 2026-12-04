---
title: Preview Markdown files in reviews
date: 2026-10-04
summary: Markdown files in a review diff have a Diff / Preview switch that shows the file rendered, the same way the file browser does.
surface: web
quiet: true
---

Each Markdown file in a review diff now has a Diff / Preview switch in its
header. Preview renders the file as it stands at the review's tip, with
relative links and images pointing at that commit. A deleted file previews
the version it had before.

Also fixed: a Markdown file or comment with a task list (`- [x]`) skipped
code highlighting, and files skipped resolving their relative links. Both now
work with task lists present.
