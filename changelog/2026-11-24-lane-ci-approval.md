---
title: Approve CI on a contributor's lane
date: 2026-11-24
summary: Maintainers can run CI on a contributor's lane without landing it, with Approve CI on the review page or gs review ci.
surface: both
gs_version: 0.14.0
quiet: true
---

Approve CI runs CI on one version of a lane review and lands nothing; a new
push needs a new approval, and Cancel CI (`gs review ci --cancel`) takes it
back. When the change edits files CI runs, the button turns amber and lists
them, and gs refuses without `--allow-ci-changes`.

![The review bar on a contributor's review that edits its GitHub workflow. The Approve CI button is amber, and hovering it opens a card that reads This review changes the CI you are about to run, listing .github/workflows/ci.yml with 2 lines added and 1 removed.](/assets/changelog/lane-ci-approve-warn.cec00c66.png)

![The review bar after a maintainer approved CI: the button now reads Cancel CI. The open status popover shows approvals 0 of 1, the required checks buildkite:ci/lint and buildkite:ci/test running, and the line CI approved by dana on patch 1 (e720292).](/assets/changelog/lane-ci-cancel.6d81f04b.png)
