---
title: gs review works on pull requests opened on GitHub
date: 2026-12-19
summary: On a review that mirrors a GitHub pull request, gs review comments lists its discussion, and comment, reply, approve and request-changes post to it.
surface: cli
gs_version: 0.23.0
quiet: true
fix: true
link: /docs/coming-from-github#pull-requests-opened-on-github
link_label: Pull requests opened on GitHub
---

A pull request opened on GitHub is imported as a review, and its discussion
stays on GitHub. `gs review comments` now lists that discussion, with GitHub
ids such as `gh-rc-2041`, and `gs review show` names the pull request.

`gs review comment` posts to the pull request, as a conversation comment or,
with `--file` and `--line`, inline on its diff. `gs review reply` answers in
its threads, `gs review approve` approves it on GitHub and gives your LGTM,
and the new `gs review request-changes` asks for changes on it. Before this,
a comment from gs was kept on the review, where neither the review page nor
GitHub showed it.
