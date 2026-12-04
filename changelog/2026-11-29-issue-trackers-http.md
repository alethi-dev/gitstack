---
title: "Issues from any tracker, through an adapter"
date: 2026-11-29
summary: Connect any issue tracker with a small HTTPS adapter. Its issues join the Issues list, --fixes links them, and a landed stack closes them.
surface: web
quiet: true
link: /docs/writing-a-tracker
link_label: Writing a tracker
---

Settings, Issues has a form that connects an issue tracker GitStack has no
built-in support for. You run a small adapter that answers four signed calls
(list, lookup, link and close) and give it a name, a prefix such as `ENG-`, and
the pattern its keys match. Its issues then show in the Issues list beside the
repo's own, each row labeled with the tracker's name, and an issue's page links
out to the tracker. `gs review create --fixes ENG-12` links one to a stack, the
adapter hears about the link, and the issue closes when the stack lands.

A tracker that fails or takes longer than 2 seconds shows as one
"unavailable" line, and the rest of the list renders. On a public repo its
issues show only to people with write unless you make them public. The docs
have the contract and a reference adapter.

![The Issues list mixing GitStack issue I1 with issues ENG-101 to ENG-98 from an HTTP tracker named Linear, one of them in landed stack R3.](/assets/changelog/issue-trackers-http.53daa8d5.png)
