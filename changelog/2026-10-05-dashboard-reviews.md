---
title: Reviews on your dashboard
date: 2026-10-05
summary: Your queue is now a Reviews view next to Repositories on your dashboard, with filters for what needs you, your stacks, and what landed.
surface: web
highlight: true
---

The three queue cards at the top of your dashboard are gone. The table under
your name now switches between Repositories and Reviews, and Reviews shows
one row per stack across every repo you work in.

Filter it to what you need right now:

- **Needs you**: stacks waiting on your review, ready for you to land, or
  failing CI.
- **Mine**: your own stacks.
- **Waiting**: your stacks blocked on someone else's review.
- **All open**: every open stack in your repos.
- **Landed**: stacks that landed in the last 14 days.

Each row names the repo, shows the stack's top review with the same status
chip as the repo page (CI is the color, approval is the fill) over what it
waits on, and has the button for the next step: land it, review it, or check
the failing run.
Hover a stack's title to see the whole stack, the same card the repo page
shows, right next to your pointer. The
dashboard opens on Repositories, and the "need you" count under your name
opens Reviews. The top bar's queue badge now counts stacks, so it matches
that count.

GitHub pull requests stay in your queue until you approve them, even after
GitHub stops listing you as a requested reviewer. To change that, open
Settings and pick how long they stay under Queue: until you approve, until
the author responds, or only while GitHub requests you.
