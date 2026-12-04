---
title: "Issues: a timeline, linked references, triage, templates and email"
date: 2026-11-27
summary: Issue pages show their history and link I12, R24 and @handles; triage many issues at once; file from templates; start work with gs issue start.
surface: both
gs_version: 0.17.0
---

An issue page now shows its history between the comments, one line per
change: labels, assignees, title edits, the stack that named it, and how it
closed, including "R19 landed and closed this". References in issue text link
to what they name (`I12`, `#12`, `R24`, `@robin`), and typing `#`, `@` or a
reference in any issue composer suggests issues, reviews and people. The
search bar finds issues too, and can start a new one titled with your query.

People with write can check rows on the Issues list, shift-click for a run,
and label, assign or close them all at once. Templates in
`.gitstack/issue_templates/` appear as tabs on the new-issue form and work
with `gs issue create --template`.

`gs issue start I12` makes a branch for an issue, and its first review fixes
the issue. Bare `gs issue` lists what is assigned to you, `gs issue list`
takes `--mine`, `--label`, `--assignee` and `--author`, and `gs issue open`
opens an issue in the browser. Issues assigned to you appear in the Queue.
Filing, commenting on or being assigned an issue subscribes you to email
about it, and the issue's sidebar and Settings turn that off.

![Issue I1 with its comments and history lines between them: labels added, dev2 self-assigned, and dev linked the issue to a stack with review R5.](/assets/changelog/issues-wave2-timeline.fbbc8940.png)

![The Issues list with two rows checked and the triage bar's Label menu open over them.](/assets/changelog/issues-wave2-triage.4779f0eb.png)

![A comment being typed on issue I3 after a hash sign, with suggested issues and reviews listed under the cursor.](/assets/changelog/issues-wave2-refs.a5331113.png)
