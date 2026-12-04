---
title: "Issues: quick filters, close as duplicate, similar issues, edit in place"
date: 2026-11-26
summary: Filter to your issues in one click, see each linked stack's status, close an issue as a duplicate, and edit titles and comments in place.
surface: both
gs_version: 0.16.0
---

The Issues list gains Mine, Unassigned, Label, Assignee and Source filters,
kept in the URL so a view can be shared. Each row shows its assignees and,
when a stack fixes it, that stack's top review in its CI color with its status
in words, as /stacks does. The issue page's rail adds the stack's review
blocks and how many are approved.

Close issue is now one menu: completed, not planned, or a duplicate of another
issue, found by search. `gs issue close --reason not-planned` and
`--duplicate-of I12` do the same from the terminal. While you type a new
issue's title, similar open issues appear under it.

Authors and writers edit an issue's title and description in place, and copy
its reference from the header. Comments can be edited by their author and
deleted by their author or a writer, on the web or with `gs issue comment
--edit` and `--delete`. Label and assignee changes save once when the picker
closes. The list has a first-issue state, a no-match state with Clear filters,
and a phone layout with the rail folded to a summary.

![The Issues list of dev/sandbox with the Open, In a stack, Closed and All tabs, then Mine, Unassigned, Label, Assignee and Source. Issue I1 shows its stack feature-sandbox-stack with review R3 and Needs your review, and rows show assignee avatars.](/assets/changelog/issues-qol-list.41eb147f.png)

![The new-issue form with the title Refunds on JPY charges are off by one yen, and four similar issues listed under it: I9, I3, I10 and GitHub issue #4.](/assets/changelog/issues-qol-similar.ab29f84b.png)

![Issue I9 with the Close issue menu open: Completed, Not planned and Duplicate of, with a search for JPY finding GitHub issue #4.](/assets/changelog/issues-qol-duplicate.0ab8a847.png)
