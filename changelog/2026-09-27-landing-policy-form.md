---
title: Landing policy in repo settings
date: 2026-09-27
summary: Set required LGTMs and checks from repo settings. Saving opens a review on .gitstack/policy.toml, and nothing changes until a repo owner lands it.
surface: web
link: /docs/configuration-and-files#gitstackpolicytoml
link_label: policy.toml reference
quiet: true
---

Repo settings now has a Landing policy section. It shows what every land
needs and lets you edit it:

- how many LGTMs a review needs,
- whether requested reviewers must approve,
- whether repo owners can land without approval,
- which checks must pass.

Policy lives in `.gitstack/policy.toml`, so the form doesn't change it
directly. Saving proposes the change as a review on the `settings/policy`
branch, and it takes effect when a repo owner approves and lands that
review. Policy changes get reviewed like code.
