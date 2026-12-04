---
title: gs keeps each repo on its own server
date: 2026-11-11
summary: gs clone and gs login remember which server a repo belongs to, and gs repo create can make a public repo.
surface: cli
gs_version: 0.12.0
quiet: true
---

- `gs clone` and `gs login` remember which server a repo belongs to, so a
  machine signed in to several GitStack servers talks to the right one in
  each repo.
- `gs repo create --visibility public` makes a public repo, and a refused
  create says why in plain words.
