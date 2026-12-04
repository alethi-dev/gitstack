---
title: Issues
description: File, find, triage and work on a repo's issues from the web and the gs CLI, with templates, references, start branches and email.
section: reference
date: 2026-11-26
tags: [issues, cli, templates]
slug: issues
---

# Issues

A repo's Issues tab lists the issues of every tracker it uses: GitStack's own
(`I12`), GitHub's when the repo is linked (`#12`), and any other its owner
connected through an adapter (`ENG-12`, see [Writing a tracker](/docs/writing-a-tracker)). Each issue page shows the conversation with its history between the
comments: labels added and removed, assignees, title changes, the stacks that
named it, and how it closed. `gs issue` does the same work from a terminal and
needs no clone.

## Filing an issue

**New issue** on the Issues tab opens the form. As you type a title, it lists
similar issues already filed, so you can add to one of those instead.

From the CLI:

```sh
gs issue create -t "Refunds round the wrong way on JPY" -m "Refunding a third of 1000 JPY leaves 666."
```

`--label` and `--assign` (repeatable) need write on the repo. Under `--json`
the command prints `{"ref","url"}`, ready for `--fixes`.

## Issue templates

Put Markdown files in `.gitstack/issue_templates/` on the default branch, one
per kind of issue, and land them like any change (`gs add
.gitstack/issue_templates`, then commit and review). The new-issue form shows a
tab for each, and **Blank**.

```markdown
---
name: Bug report
about: Something is broken
title: "Bug: "
labels: bug, triage
---
**Steps**
1.

**Expected**

**Actual**
```

| Key | Does |
|---|---|
| `name` | The tab's name. Without it, the file's name. |
| `about` | A line shown when you point at the tab. |
| `title` | A prefix the issue's title starts with. |
| `labels` | Labels the issue gets, as `a, b`, `[a, b]` or a list. They apply whoever files it, since they come from the repo's own files. |

The text under the front matter is the issue's starting text. The form opens on
the first template by file name; `?template=<file name>` picks another, and
`?template=blank` none. From the CLI, `--template` takes the file's name or the
template's name:

```sh
gs issue create --template bug_report -t "Refunds round the wrong way"
```

It adds the title prefix, uses the template's text when `-m` is empty, and puts
on its labels.

## References

In an issue's text and comments, a reference links to what it names:

| You write | Links to |
|---|---|
| `I12`, `#12`, `ENG-12` | The issue, by any prefix or alias its tracker answers to |
| `R24` | The review |
| `@robin` | The person's profile |

Text in code spans and code blocks stays as written. Links follow the prefixes
as they are now, so renaming a prefix in the repo's settings relinks old text.

While you write, `#`, `@`, or a prefix and a digit (`I1`, `R2`) opens
suggestions under the cursor: issues, reviews and people. The arrow keys move,
Enter or Tab inserts the reference, Escape closes the list.

The search bar (⌘K) finds issues too: their title words or a reference, in the
repo you are on, and **New issue** files one titled with what you typed.

## Working on an issue

In a clone, start a branch for an issue:

```sh
gs issue start I3
```

It makes a branch named from the issue (I3 "Refund webhook sends the wrong
amount" starts `i3-refund-webhook-sends-the-wrong-amount`) at the
tip of the default branch and switches to it. Commit your fix, then carve the
first review as usual; it carries `--fixes I3`, so the stack names the issue and
landing it closes the issue. `--branch` names the branch yourself. An open issue
with no stack shows the command on its page, ready to copy, to people with
write.

## Triage

People with write can check rows on the Issues tab (shift-click checks a run)
and act on them all at once from the bar over the list: **Label**, **Assign**
and **Close** as completed or not planned. A choice every checked issue already
has takes it off instead. GitHub issues are labeled and assigned on GitHub, so
while one is checked, **Label** and **Assign** are off.

## Notifications

Filing, commenting on or being assigned an issue subscribes you to it, and
**Subscribe** in the issue's sidebar does the same by hand. Subscribers get an
email for new comments, closes and reopens, and assignments, once the issue has
been quiet for two minutes, so a burst of changes is one email. You never get
one for your own changes, and nothing goes to someone who can no longer read the
issue. **Unsubscribe** stops them for one issue; **Issue email** in
Settings, Account turns them all off.

The Queue in the top bar lists the open issues assigned to you after the
reviews waiting on you, and its count includes them.

## Command reference

| Command | Does |
|---|---|
| `gs issue` | The open issues assigned to you in this repo |
| `gs issue list [--state open\|closed\|all] [--tracker <kind>] [--mine] [--label <name>] [--assignee <handle>\|none] [--author <handle>]` | Every tracker's issues, newest update first |
| `gs issue show <ref>` | An issue with its comments and the stacks that name it |
| `gs issue open <ref>` | Open the issue's page in your browser; it prints the URL too |
| `gs issue create -t <title> [-m <body>] [--template <name>] [--label <name>] [--assign <handle>] [--tracker <kind>]` | File an issue |
| `gs issue start <ref> [--branch <name>]` | Start a branch whose first review fixes the issue |
| `gs issue comment <ref> -m <text>` | Comment; `--edit <id>` and `--delete <id>` change your comments |
| `gs issue edit <ref> [-t <title>] [-m <body>] [--label +name\|-name] [--assign +handle\|-handle]` | Change the title, body, labels or assignees |
| `gs issue close <ref> [--reason completed\|not-planned\|duplicate] [--duplicate-of <ref>] [-m <text>]` | Close an issue |
| `gs issue reopen <ref>` | Reopen it |

Every verb but `start` takes `--repo <ns>/<name>` and works outside a clone.
Quote `#12` in a shell (`'#12'`), where `#` starts a comment.
