---
title: Pick reviewers by group from the review page
date: 2026-12-09
summary: Request people or groups from a review's header, see which groups the policy still needs, and apply a change to one review or the whole stack.
surface: web
quiet: true
---

The Reviewers list in a review's header opens a picker. It offers the repo's
owners and the groups your policy.star names next to people, shows first the
groups the review still needs an LGTM from, and searches everyone who can
approve. A change applies to the whole stack, so reviews you add to it later
get the same reviewers, or to this review only, which the picker marks and
Reset undoes.

An LGTM that a new patchset withdrew is now called outdated, in `gs`, the API
and on the web, and the author can ask that reviewer to look again.
