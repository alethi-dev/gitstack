---
title: Edit a repo without cloning it
date: 2026-10-17
summary: New gs repo get and gs repo commit download a few files, let you edit them, and commit them back as a review, with no clone.
surface: cli
gs_version: 0.8.5
link: /docs/repo-lifecycle#edit-a-repo-without-a-clone
link_label: The edit commands
---

Changing a few files no longer means downloading the whole repository and
setting up a checkout, which helps agents and quick fixes alike:

- `gs repo get` downloads the files or folders you name into a folder and
  records the commit they came from.
- `gs repo commit` sends back only the files that changed (plus new files
  named with `--add`), and the server commits them on that recorded commit.
  `--review -t` opens a review with the commit; a second commit from the
  same folder adds a patchset to it.
- If the branch moved since you fetched the files, the commit is refused,
  so you never overwrite work you did not see.

Tests still run in CI with `gs review ci`. To build and test locally, use
`gs clone --partial`.
