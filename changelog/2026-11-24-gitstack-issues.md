---
title: GitStack issues
date: 2026-11-24
summary: Every repo has its own issue tracker. File issues on the web or with gs issue, close them with --fixes I12, and see them beside GitHub's in one list.
surface: both
gs_version: 0.15.0
---

Issues filed on GitStack are numbered per repo (I1, I2) and live with the
code. A repo linked to GitHub shows both trackers in one Issues list, newest
update first, with a chip and a filter for each source. Anyone who can read a
public repo may file and comment; people with write label, assign and close.
`gs review create --fixes I12` closes the issue when the whole stack lands,
and `gs issue` lists, files and edits issues without a clone. Owners rename
prefixes and pick the default tracker in the repo's settings, and
`[issues] require_fixes` in `.gitstack/policy.toml` holds a land until the
stack names an issue.

![The Issues list of dev/sandbox with every source: GitStack issues I1 to I4 and GitHub issues #2 to #4, each with a GitStack or GitHub chip under its title. I1 and #2 are closed by the landed review R3, and I2 sits in the open review R4.](/assets/changelog/gitstack-issues-list.30fa2dd4.png)

![The GitStack issue I3, Retry the GitHub mirror push after a 502: the description and two comments as a chain of cards, and a rail with its state, assignee dev2 and the labels bug and mirror, each with a button to edit them.](/assets/changelog/gitstack-issues-detail.51e2c46c.png)

![The new-issue form: a title and description, a Source picker with GitStack chosen over GitHub, and the label picker open with bug checked.](/assets/changelog/gitstack-issues-new.ebbdc11f.png)
