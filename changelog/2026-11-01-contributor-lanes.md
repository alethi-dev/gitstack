---
title: Outside contributors can send stacks to public repos
date: 2026-11-01
summary: Anyone signed in can send a stack to a public repository through their own lane for a maintainer to land. Repositories can ask for a CLA first.
surface: both
gs_version: 0.10.0
link: /docs/contributing-through-a-lane
link_label: Contributing through a lane
---

- `gs clone` a public repository you can't write and `gs submit` sends your
  stack to your own lane, shown as `@you/branch`. Lanes never reach GitHub
  or the default clone, and they never run CI until a maintainer lands them.
- Maintainers see new contributions in their Queue, review them like any
  stack, can amend them with `gs checkout @handle/branch`, and land them
  with the contributor kept as the author.
- Add `cla = "CLA.md"` to `.gitstack/policy.toml` and a lane lands only once
  its contributor agrees, on the review page or with `gs cla agree`. The CLA
  shows as a check on the review.
- Owners can hide a contributor's comments or block them from the repository.
  With `[mirror] pull_requests = "close"` in `.gitstack/policy.toml`, a pull
  request opened on the GitHub mirror is closed with a link to the guide.
