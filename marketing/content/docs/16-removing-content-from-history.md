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

You need to own the repository, and to have
[git filter-repo](https://github.com/newren/git-filter-repo) installed. Any
other tool works too, if it keeps every commit and can write a file with the
old and new id of each.

Land or abandon open stacks that are built on the commits you are about to
change. The report names them, so you can also run the steps once to find out.

## Make the new history

```bash
gs repo rewrite-history prepare acme/payments
cd payments-rewrite.git
```

That folder is a clone made for this one job. It holds every branch, tag and
patchset, and `before-rewrite.bundle`, a copy of the history as it is now.

To replace text, put each text on a line of its own in a file outside the
clone. To remove a whole file, name its path.

```bash
git filter-repo --prune-empty never --replace-text ../removed.txt
git filter-repo --prune-empty never --invert-paths --path docs/partners.md
```

`--replace-text` changes files only. If the text is in commit messages too, add
`--replace-message ../removed.txt`.

Then check that it is gone. The search covers every version of every file, file
names and commit messages, and runs on your machine only:

```bash
gs repo rewrite-history check --text-file ../removed.txt
```

## Read the report and confirm

```bash
gs repo rewrite-history submit
```

This uploads the new history. The server checks that it is the old one with
some content changed and nothing added, dropped or moved, and prints what
applying it would do: the files that change, the branches and tags that move,
the reviews whose diff will read differently, the comments on those files, and
what happens on GitHub. Nothing has changed yet.

Comments stay as they are. If one quotes what you are removing, edit or delete
it.

Open the link at the end, read the same report there, type the repository's
name and confirm. The page asks you to sign in again if you last did so more
than 10 minutes ago. The switch happens in one step: a clone, a page or an API
call gets either the old history or the new one.

## After the switch

The old files are no longer served, and are deleted 7 days later. To have them
deleted as soon as the remaining steps are done, choose that on the page. After
the files are deleted, nobody can undo the rewrite. A self-hosted server deletes
them only with
[`GITSTACK_STORAGE_DELETES=on`](/docs/self-host-configuration).

On a mirrored repository, GitStack then force-pushes the new history to GitHub.
Until GitHub has it, nothing lands and nothing is fetched from GitHub, so that
the old commits cannot come back. If a rule on GitHub refuses the push, the
rewrite's page says which. Allow the GitStack app to bypass it, then retry on
the page or with `gs repo rewrite-history retry`.

GitStack refuses pushes that contain a commit or a file the rewrite removed. In
a clone from before it, run [`gs sync`](/docs/commits-and-syncing#gs-sync) on
each branch: it moves your own commits onto the new history. The clone still
has the old commits on disk. Clone again if it must not keep them.

If a file was removed by mistake and belongs in the repository, an owner can
allow it again from **History rewrites** in the repository's settings.

## What a rewrite cannot reach

- Clones, forks and builder caches that already exist.
- On GitHub: pull requests, forks, and pages opened by an old commit's id.
  GitHub's
  [guide to removing sensitive data](https://docs.github.com/en/authentication/keeping-your-account-and-data-secure/removing-sensitive-data-from-a-repository)
  says what its support team can do. They ask for the first changed commit,
  which the report shows.
- Module proxies that already served a version, and emails already sent.
- A changed copy. A file that differs from the removed one by a single
  character is a different file, and a push of it is accepted.
