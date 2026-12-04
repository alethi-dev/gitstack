---
title: Comments stay put when lines are added below them
date: 2026-10-30
summary: A comment on the line just above new lines in a later patchset now stays on its line instead of moving down past the new ones.
surface: web
fix: true
quiet: true
---

- When a later patchset added lines right below a commented line, the
  comment moved down by the number of added lines and showed on the wrong
  code. It now stays on the line it was written on, and the lines below
  move down as before.
- A comment that covers several lines now stretches over lines added
  inside it, instead of ending early.
