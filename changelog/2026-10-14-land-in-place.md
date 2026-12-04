---
title: Land from the review page and stay there
date: 2026-10-14
summary: Landing from a review keeps you on it, shows the land in progress, and can delete the branch in the same step.
surface: web
quiet: true
link: /docs/landing-and-cleanup#gs-cleanup
link_label: How cleanup works
---

The Land button on a review page used to dim the panel for a few seconds with
no sign of progress, then move you to another page. Now you stay on the review
while it lands. The confirm button shows a spinner, and once the land is done
the review reads "Landed in main".

When the land takes the whole stack, the panel also offers **Delete branch**,
checked by default. It deletes the branch on GitStack, and on GitHub too when
the repo mirrors there. A branch with commits no review covers is kept, and the
review bar says why. Your local branch stays until you run `gs cleanup`.
