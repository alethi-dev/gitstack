---
title: gs pick, gs bisect, gs rm and gs mv
date: 2026-11-22
summary: gs pick brings commits onto your stack, gs bisect hunts down a regression, and gs rm and gs mv stage deletes and renames.
surface: cli
gs_version: 0.13.0
quiet: true
---

- `gs pick <rev>...` applies commits from another branch onto your stack,
  keeping their author and message. At the top it extends the top review;
  at a lower review it adds the commit there and rebases the reviews above.
  After a conflict, resolve, `gs add`, then `gs pick --continue` or
  `--abort`.
- `gs bisect` runs `git bisect`. While a bisect is in progress, gs commands
  that write or move your branch refuse until `gs bisect reset`.
- `gs rm` and `gs mv` stage deletes and renames, and refuse gs's own files
  in `.gitstack/`.
