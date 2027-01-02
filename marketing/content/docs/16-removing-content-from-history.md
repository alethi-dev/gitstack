---
title: Removing content from history
description: Take a leaked key, a customer's data or any other file or text out of a repository, its landed commits included, and keep its reviews.
section: guides
date: 2026-12-29
tags: [security, history, owners]
---

# Removing content from history

Landing a change that deletes a file leaves the file in every older commit.
To remove it for good, a repository owner rewrites the history: each commit
that had the content is replaced by one without it, and so is every commit
after it, because a commit's id depends on the ones before.

GitStack moves the repository's reviews, comments, approvals and links to the
new commits, and stops serving the old ones everywhere at once.

## Before you start

**Revoke the key first.** A rewrite cannot reach the clones, caches and
screenshots that already exist. Treat anything that leaked as known.

You need to own the repository. Nothing has to be installed besides `gs`.

Land or abandon open stacks that are built on the commits you are about to
change. The command names them if there are any, and you can run it again.

## Remove it

To remove text, put each text on a line of its own in a file outside the
repository. To remove a whole file or folder, name its path. One command takes
both, in an ordinary folder:

```bash
gs repo rewrite-history remove acme/payments --text-file removed.txt --path docs/partners.md
```

It copies the repository's history into a new folder, `payments-rewrite.git`,
and changes that copy:

- Each text becomes `***REMOVED***` in every version of every file, in commit
  and tag messages, and in author names. Write `old text==>new text` to put
  something else there, or start a line with `regex:` for a pattern.
- Each path is gone from every commit, the latest included.
- Commits from before the content first appeared stay as they are, with their
  ids and signatures. Later ones get a new id and lose their signature.

Your list of texts never leaves your machine. The command calls a text by its
line, and shows where it was:

```text
line 1: in 38 commits, the first is 4c1d09a
  files    config/dev.env, docs/setup.md
  reviews  R31, R57, R58
docs/partners.md: in 12 commits, the first is 77de0c4
```

Add `--dry-run` to see that much and stop there.

It stops, with nothing changed anywhere, when:

- **A text or path is nowhere in the history.** An older version may be worded
  differently. Fix the line, or pass `--allow-missing`.
- **A text is inside a file that is not text, or in a file's name.** It says
  which file, so you can remove the whole file with `--path`. That includes
  UTF-16 files, which some Windows programs write. It does not look inside
  archives and other compressed files.
- **Anything else in the copy changed.** It compares every changed folder with
  the original before it uploads.

## Read the report and confirm

The command then uploads the copy. The server checks that it is the old history
with some content changed and nothing added, dropped or moved, and prints what
applying it would do: the files that change, the branches and tags that move,
the reviews whose diff will read differently, the comments on those files, and
what happens on GitHub. Nothing has changed yet.

Comments stay as they are. If one quotes what you are removing, edit or delete
it.

Open the link at the end. The page shows each file before and after, and the
commits that change. Click a branch to see its commits, and a commit to see
what changes in it. A review that landed as a squash has a new commit on `main`.
If its branch still exists, the original commits are listed there too.

Choose **Rewrite history**, type the repository's name and confirm. The page
asks you to sign in again if you last did so more than 10 minutes ago. The
switch happens in one step: a clone, a page or an API call gets either the old
history or the new one. The page then follows the rest and says when it is
done.

## After the switch

The old files are no longer served, and are deleted 7 days later. To have them
deleted as soon as the remaining steps are done, choose that when you confirm. After
the files are deleted, nobody can undo the rewrite. A self-hosted server deletes
them only with
[`GITSTACK_STORAGE_DELETES=on`](/docs/self-host-configuration).

On a mirrored repository, GitStack then force-pushes the new history to GitHub.
Until GitHub has it, nothing lands and nothing is fetched from GitHub, so that
the old commits cannot come back. If a rule on GitHub refuses the push, the
rewrite's page says which. Allow the GitStack app to bypass it, then retry on
the page or with `gs repo rewrite-history retry`. If a branch on GitHub has
commits that GitStack does not, the page links to them and has the command that
overwrites them. Copy over what you need first.

GitStack refuses pushes that contain a commit or a file the rewrite removed. In
a clone from before it, run [`gs sync`](/docs/commits-and-syncing#gs-sync) on
each branch: it moves your own commits onto the new history and names the
branches still to do. If your commits change the same lines, resolve the
conflict without putting back what was removed. An older `gs` is told to update
first. The clone still has the old commits on disk. Clone again if it must not
keep them.

The folder the command made has `before-rewrite.bundle`, the history as it was.
Keep it until you are sure nothing is missing, then delete the folder and your
list of texts, since both still have the content.

If a file was removed by mistake and belongs in the repository, an owner can
allow it again: the refused push prints a link for that. The rewrite's page
lists the files that were allowed, when, and by whom.

## If something goes wrong

| What happened | What to do |
| --- | --- |
| The command failed or you stopped it | Run it again. It removed its folder, and nothing changed on the server. If you stopped it during the upload, it keeps the folder and says how to see whether the server got it all. |
| You uploaded the wrong thing | Choose **Discard** on the page, or run `gs repo rewrite-history cancel`. An upload nobody confirms expires after 7 days. |
| Someone pushed before you confirmed | The page refuses, so that work is not lost. Discard the upload and run the command again. |
| The rewrite was wrong, and nobody has pushed or landed since | The server's operator can [undo it](/docs/self-host-commands) while the old files are kept. |
| The rewrite was wrong, and work has landed since | Put a file back with a normal review, from `before-rewrite.bundle`. An owner allows the file first, at the link the refused push prints. |
| GitHub refuses the new history | Landing waits. Change the rule it names and retry, or remove the GitHub mirror. |

## What a rewrite cannot reach

- Clones, forks and builder caches that already exist.
- On GitHub: pull requests, forks, and pages opened by an old commit's id. The
  report lists the pull requests that keep the old commits. GitHub's
  [guide to removing sensitive data](https://docs.github.com/en/authentication/keeping-your-account-and-data-secure/removing-sensitive-data-from-a-repository)
  says what its support team can do. They ask for the first changed commit,
  which the report shows.
- Module proxies that already served a version, and emails already sent.
- A changed copy. A file that differs from the removed one by a single
  character is a different file, and a push of it is accepted.
