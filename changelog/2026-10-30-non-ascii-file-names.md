---
title: Files with non-ASCII names show their diffs
date: 2026-10-30
summary: Files named with accents or other non-ASCII characters now list by their real name with their diff on reviews, compare, and the patch API.
surface: both
gs_version: 0.9.1
fix: true
quiet: true
---

- A file such as `café.txt` used to show up as `"caf\303\251.txt"` with
  an empty diff on the review page, in `GET .../compare/{spec}` and in
  `GET .../reviews/{id}/patch`. It now shows its real name and its
  changes, and you can comment on its lines.
- The same goes for a file renamed to such a name, for names with a tab,
  a quote or a backslash, and for the conflict list a server-side rebase
  records.
- `gs autostack` handles these files, and a `--continue` of `gs commit`,
  `gs amend` or `gs sync` names unresolved conflicts by their real path.
