---
title: Org members can approve reviews
date: 2026-10-30
summary: On a repo in an organization, every member's LGTM counts toward the landing policy, the same as a write collaborator's.
surface: web
quiet: true
link: /docs/feedback-and-approvals
link_label: Feedback and approvals
---

Every member of an organization can write to its repos, but until now only the
repo's creator and its collaborators could approve a review there, so a repo
with `min_lgtms = 1` and no collaborators had no one to approve it. An org
member's LGTM now counts like a write collaborator's: toward `min_lgtms`,
path rules, and `require_requested_reviewers`, and the reviewer picker offers
the org's members.

Org owners and admins still are not repo owners for the policy: changes to
`.gitstack` files and `owner_lgtm` paths need an LGTM from the repo's owner or
an owner collaborator. Org members who are not collaborators can now also land
their own reviews; the land check missed their membership before.
