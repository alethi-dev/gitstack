---
title: Approval rules by path
date: 2026-10-14
summary: Set different LGTM requirements for different parts of a repo with [[approvals.rules]] in .gitstack/policy.toml.
surface: both
gs_version: 0.8.3
link: /docs/configuration-and-files#gitstackpolicytoml
link_label: How approval rules work
---

A repo used to have one approval number for every change, so a typo in the
docs needed the same LGTMs as a change to billing. `.gitstack/policy.toml` can
now set approvals by path:

```toml
[approvals]
min_lgtms = 1

[[approvals.rules]]
paths = ["docs/**"]
min_lgtms = 0

[[approvals.rules]]
paths = ["src/billing/**"]
min_lgtms = 2
owner_lgtm = true
```

Each file a review changes takes the last rule that matches it, and files no
rule matches use the top-level `min_lgtms`. A review needs the most that any of
its files needs. `gs stack`, `gs submit`, and the review page name the rule
behind the requirement, for example `needs 1 more LGTM (1 of 2, src/billing/**)`.
