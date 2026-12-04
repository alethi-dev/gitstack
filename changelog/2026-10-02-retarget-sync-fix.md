---
title: Retargeted stacks sync cleanly
date: 2026-10-02
summary: After gs review rebase --stack --onto, gs sync, gs cleanup, and the reset after a land no longer mistake main's commits for unpushed work.
surface: cli
gs_version: 0.7.1
fix: true
---

A stack built on `main` and then retargeted to a release branch still holds
`main`'s commits locally. gs 0.7.0 counted those commits as work that only
existed on your machine, so `gs sync` refused to adopt the server's rebase,
and `gs cleanup` and the branch reset after a land refused too.

gs 0.7.1 knows commits that are already on `main` or on the stack's base are
safe on the server, and judges only the stack's own commits.

```bash
brew upgrade alethi-dev/tap/gs
```
