---
title: Landed commits are authored by the review's author
date: 2026-11-03
summary: A squash land is authored by the person who wrote the review, whoever lands it. GitStack is only the committer.
surface: web
quiet: true
---

- The author's email is their GitHub noreply address when their account is
  connected to GitHub, else `<handle>@users.noreply.gitstack.sh`. This no
  longer depends on Post to GitHub as me.
- Automerge lands are authored by each review's author too, and a revert
  made on the review page by whoever made it.
- Commits made through the API, such as `gs repo commit`, use the same
  address, on a contributor's lane too.
- Under a CLA, contributors can commit with their noreply address. A
  maintainer's noreply address no longer counts as the maintainer's.
