---
title: Select lines in the code browser, with links that follow the code
date: 2026-11-01
summary: Click, shift-click or drag the line numbers to select lines. A link to them follows the code when the branch moves, and says when those lines were edited.
surface: web
quiet: true
---

- Click a line number to select it, shift-click another to select the lines
  between, or drag down the numbers. The address bar updates as you go, and
  the link button in the header copies a link to the selection pinned to its
  commit.
- Click a lone selected line again, or press Escape, to clear the selection.
- A link to lines on a branch remembers the commit it was made on. When the
  branch moves and those lines shift, the link selects them where they are
  now.
- When the linked lines were edited since, the link selects where that code
  is now, marks the lines that changed, and offers View original to see the
  lines as they were.

![A link to lines 122 to 126 opened after one of them was edited: the five lines are selected, line 125 is marked as changed, and a notice reads 1 of 5 lines changed since this link was made, with View original.](/assets/changelog/code-browser-line-links.eccc0c44.png)
