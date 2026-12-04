---
title: Issues: colored labels, search and a side rail
date: 2026-11-24
summary: The Issues list shows GitHub's label colors, counts on each tab, search and paging. An issue reads as one thread with its state and labels in a side rail.
surface: web
---

The Issues list for a repo mirrored from GitHub now shows each issue's
labels in the colors set on GitHub, toned to fit the light and dark themes.
The Open, Closed and All tabs show their counts, and the list pages 25
issues at a time.

![The Issues list on the Open tab: seven issues, each with colored labels, the author and date it was opened, a comment count and when it was last updated.](/assets/changelog/issues-list.03e8dc2d.png)

The search box matches words in the title. `label:bug` keeps one label
(quote a label with spaces: `label:"needs design"`), and `#12` finds one
issue.

A closed issue shows a blue check when it was completed and a grey slash
when it was closed as not planned.

![The Closed tab in the light theme: one issue closed as not planned with a grey slash, the rest completed with blue checks.](/assets/changelog/issues-closed-light.ab3af7d0.png)

An issue's page reads as one thread: the description first, then each
comment in order, then the comment box with Close issue and Close as not
planned. The side rail shows the state and when it last changed, the
labels, and a link to the issue on GitHub. Times read as "2d ago"; hover
one for the exact time.

![An open issue: the description with a code block, four comments, the comment box, and a side rail with Open, three labels and the GitHub link.](/assets/changelog/issues-thread.d4741b22.png)

Code blocks in issues, READMEs and stack descriptions are readable in the
light theme again; their plain text had been near white.

Issues GitHub sent before today show grey labels until GitHub sends that
issue again, such as on its next edit or comment.
