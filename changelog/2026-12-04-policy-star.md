---
title: Landing policy as code
date: 2026-12-04
summary: Write a repo's approval and check rules in .gitstack/policy.star; review pages show its blocks and warnings, and gs policy check tries it locally.
surface: both
gs_version: 0.22.0
link: /docs/configuration-and-files#gitstackpolicystar
link_label: policy.star
---

A repository can write its landing rules as a small Starlark function in
`.gitstack/policy.star`. The function reads the review (its files, diffs,
commits and author) and returns what it needs: LGTMs, optionally from a group
such as `OWNERS` or `HUMANS`, required checks, a signed file, a `block()` that
stops the land with a message, or a `warn()` that only shows one. GitStack
counts the LGTMs and reads the check results itself.

Sign in an agent with `gs login --agent` and its pushes and LGTMs are marked as
an agent's, so a rule like "an agent's change needs a person's LGTM" is one
line. The review page's status lists what a review still needs, its blocks and
its warnings, and `gs stack` prints them beside each review.

`gs policy check` runs the script against your local stack before you push;
`--agent` shows what it would ask of an agent's change. If the script fails,
lands are refused until an owner lands a fix to it.
