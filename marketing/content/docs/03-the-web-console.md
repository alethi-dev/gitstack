---
title: The web console
description: Find what needs you, read and review a stack, approve and land it, all from the browser.
section: guides
tags: [web, reviews, onboarding]
---

# The web console

You can review and land in GitStack without running `gs`. Authors push
their stacks with the CLI, and the rest happens in the browser: you find
what waits on you, read each review's diff, comment, approve and land.

From a clone, `gs ui` opens the console in your browser.
[How GitStack works](/docs/how-gitstack-works) explains reviews, patchsets
and the ready line.

## Sign in

Open your server's `/login` page (on the hosted service,
[gitstack.sh/login](https://gitstack.sh/login)) and pick one of the sign-in
buttons it shows, such as **Sign in with GitHub** or **Sign in with
passkey**. You land on your own page, `/<your handle>`, which is your
dashboard. The GitStack logo at the left of the top bar takes you back to
it from anywhere.

## The dashboard

The dashboard holds one table with two tabs, **Repositories** and
**Reviews**. The Reviews tab counts the stacks that need you, in blue while
there are any. Above the table are your contribution chart and your
**Pinned** repositories; **Customize** picks which repositories to pin, and
each pin shows the repository's latest land.

### Repositories

**Repositories** lists the repositories in your own namespace and in the
organizations you belong to. The tabs above the table narrow it to **All**,
**Yours** or one organization. Public repositories you contribute to through
a [lane](/docs/contributing-through-a-lane) are listed too, tagged
**Contributor**. Each row shows the repository's open stacks as small chips,
colored by their CI and approval, and when it was last pushed.

A repository you were added to as a collaborator in someone else's namespace
is not listed here, but its reviews still reach your Queue and the Reviews
tab. Use the search in the top bar to open it.

### Reviews

**Reviews** has one row per stack you are involved in. Its filters are:

| Filter | Shows |
| --- | --- |
| **Needs you** | Stacks with something waiting on you. The default. |
| **Mine** | Your open stacks. |
| **Waiting** | Your stacks that are waiting on someone's review. |
| **All open** | Every open stack in your repositories. |
| **Landed** | Stacks that landed in the last 14 days. |

Each row names the repository, the stack's top review and title, a line
that says where it stands (`from dev · R4, R5 need you · 0 of 2 approved`),
its age, and a button for the next step, such as **Review R4** or **Land
stack**. Sorted by **Priority**, the first stack that needs you has the
highlighted button. **Last updated** sorts by recent activity instead, and
the filter box takes a title, a branch or a review id.

### The Queue

The **Queue** button in the top bar carries a count of what waits on you.
Clicking it opens **Your queue**, grouped by reason, with **Open dashboard**
linking to the Reviews tab. The reasons, in priority order:

| Group | Why it's there | Button on the dashboard |
| --- | --- | --- |
| **Approved** | Your stack passes its landing policy and you can land it. | **Land stack**, or **Land R4** for the part that can land |
| **Checks failing** | The checks on your stack's top review failed. | **View checks** |
| **Not in review** | You pushed commits that no review covers yet. | **Create review** |
| **Needs your review** | You are a requested reviewer and haven't given an LGTM. | **Review R4** |
| **Re-review** | A review you gave an LGTM changed since. | **Re-review R4** |
| **Contribution** | A contributor's lane review, in a repository you can write, has no LGTM that counts. | **Review R4** |
| **Unreviewed** | In a repository you own, someone else's review has waited a day for an LGTM the policy still wants. | **Review R4** |

Issues assigned to you follow, under **Assigned issues**.

To keep a repository out of your Queue, such as one that holds long-lived
example stacks, mute it under **Muted repositories** in Settings, Queue. Its
stacks and assigned issues stop counting for you, and its open stacks still
show under **Mine** and **All open**. Muting changes nothing for anyone else.

### How a review reaches your Queue

A review shows up under **Needs your review** when both of these are true:

- Its author asked you to review it. The console has no control for this;
  the author runs `gs review reviewers R4 --add <your handle>`.
- It is ready. New reviews start as drafts, and someone else's drafts never
  reach your Queue or your Reviews tab. They appear once the author marks
  them ready, with `gs stack ready` or the **Ready through here** button
  described [below](#drafts-and-the-ready-line).

Lane contributions reach every writer of the repository under
**Contribution**, whether or not anyone was requested. Your own stacks show
on your dashboard with their drafts.

## A repository's page

A repository's page shows its README beside a column of cards:

- **Open stacks** lists each branch with open reviews, by its top review's
  status chip and title. The heading links to the stacks page. Writers also
  get a **+** button, **New review from a branch**, which carves a review
  from a branch that was pushed without one.
- **Issues** lists recent open issues; **View all issues** opens the issue
  tracker.
- **Recently landed** lists the latest lands; **View history** opens the
  full history.
- **Lanes** appears to writers of a public repository that has contributor
  lanes. It lists each lane with its count of open reviews, and opens the
  lane's top review.

The bar above the README names the branch shown, its latest commit and its
checks. **History** opens the landed reviews and commits, and **Browse
files** opens the code browser: a file tree on the left, the file in the
middle, and an **Outline** and **References** panel on the right. Clicking a
name in a file lists where it is defined and used.

Owners see **Settings** in the header, covered in
[Repository settings](#repository-settings).

## Stacks

### The stacks page

**Open stacks** links to `/<namespace>/<repo>/stacks`, the full list. Tabs
split it into **All**, **Open**, **Landed** and **Abandoned**. On **Open**,
filters narrow it further: **All**, **Mine**, **Needs my review**,
**Approved**, **Blocked** (checks failing, a rebase pending, or an LGTM
missing) and **Stale** (no push in 7 days). Each row shows the stack's
author, its number of reviews, how many have an LGTM, its open threads, a
status and when it last changed.

### A stack's overview

A stack's overview, `/<namespace>/<repo>/branches/<branch>`, opens from the
branch name at the top of any of its reviews, or from **Overview** in the
review page's rail. It shows the stack description, which writers can change
with **Describe** or **Edit**, and every review in the stack with its status
chip. Hover a chip to see what that review still
needs. The button at the bottom opens the first review that needs
attention, as **Review R4**, or **Start with R4** when every review is
approved.

## The review page

A review's page has three parts: the **Navigate** rail on the left, the
review in the middle, and a bar pinned to the bottom.

### The rail

**Navigate** has three sections:

- **Stack** lists the stack from its base branch up, one row per review with
  its status, `draft` if it is above the ready line, `LGTM` once approved,
  and its size. **Overview** at the top opens the stack's overview. Commits
  pushed above the last review show as **Uncovered**.
- **Files** lists the files the review changes, with their comment counts.
- **Comments** counts the open and resolved threads and links to each.
  Threads on the stack's other reviews are listed under **Elsewhere in the
  stack**.

The button beside **Navigate** widens the rail (`m`).

### The header

The header starts with the stack's branch and one segment per review, so you
can step through the stack. Then come the review's status chip (**Needs
LGTM**, **Approved**, **Landed**), its id and title, and **Browse files**,
which opens the code at this review. The line under the title names the
author, who gave it an LGTM, and how many files and lines it changes. The
review's description, taken from its commit messages, follows.

### Read the diff

The toolbar above the diff switches its **Diff layout** between inline,
side-by-side, the new version only and the old version only, and has
**Collapse all** and **Expand all**. **Focus** in the top bar (`f`) hides the
rail and widens the diff to fill the window.

### Comment

To comment on a line, hover it and click the **+** at its start ("Comment
on this line"). To comment on a range, press the **+** and drag up or down
across the lines. Type in the box, switch to **Preview** to see the
Markdown rendered, and click **Submit**.

For a review-wide comment, open **Review comments** above the
diff (it starts folded; **Show** opens it), then click **Start a new comment
on the whole review...**.

Text you type and don't send stays in your browser as a draft. While a
review has drafts, the bar shows **Publish all drafts**, which sends them
all at once.

### Reply and resolve

Each thread has a **Reply...** field; type and click **Send**. **Resolve**
in the thread's header closes it, and **Reopen** opens it again. The
thread's author and the review's author can resolve a thread. You can
**Edit** or **Delete** your own comments.

Replying to a resolved thread reopens it, so reply first and resolve last.

When a new patchset changes the line a thread is on, the thread moves to
**Outdated comments** at the bottom of the diff. The arrows around the
open-thread count in the bar (**2 open**), or `p` and `n`, jump between open
threads.

### Patchsets and comparing them

Every push that changes a review makes a new patchset. The bar's compare
control has two parts:

- **Patch 2 of 2** opens **Patches of R4**, every patchset with its age and
  tip commit. Pick one to view it. Viewing an older one adds a **Latest**
  link.
- **vs main** chooses what the diff is against. The default is the review's
  base: the base branch for the bottom review (**Just this review's
  changes**), or **parent R4** for a review higher up. Under **Earlier
  patches of R4**, pick a patchset to see only what changed since it, so
  after a fix you read the fix and nothing else.

A comparison has its own URL, such as
`/acme/payments/reviews/R4/2?base=patchset:1`.

### What the review still needs

The status button in the bar has three tiles, for approvals, checks and the
stack, and a headline such as **1 more LGTM** or **Approved**. Click it to
open the land gates. They start with the verdict, then list what the review
still needs: an LGTM, with the people who can give one, a failing or missing
check, or a review lower in the stack that has to go first. Gates that pass
fold into one line you can expand. When `.gitstack/policy.star` asks for
checks, each one shows its state there. **Run checks** starts them when none
have run, and **Rerun** appears on a check that errored if you may rerun it.

For the author, each person who gave an LGTM has a **Re-request** button that
asks them to look again.

### Approve

As a reviewer, your action in the bar is **LGTM**. The caret beside it,
**LGTM options**, also approves the rest of the stack in one click: **LGTM
R5**, or **LGTM all 2 reviews**. Once you have approved, the button reads
**You gave LGTM**, and its menu has **Withdraw LGTM**.

Only LGTMs from people who can write the repository, other than the review's
author, count toward the policy. If you can only read it, your LGTM is shown
but marked **not counted**. A new `extended` or `revised` patchset resets
the review's LGTMs; a `rebased` one keeps them.

### Drafts and the ready line

Each stack has a ready line: reviews at or below it are ready, the ones
above it are drafts. Anyone can still open, comment on and LGTM a draft by
its link, but drafts don't reach other people's Queues and don't run their
checks.

Writers move the line from the rail's **Stack** section, from the stack's
overview, or from the land gates: **Ready through here** marks a draft and
every review below it ready, and **Back to draft** makes a ready review and
every review above it drafts again. `gs stack ready` and `gs stack draft` do
the same from the CLI.

## Land

The **Land** button appears for whoever may land the review. An owner can
land any review; a writer can land only their own, and any writer can land a
contributor's lane. Land takes the review you are on and every open review
below it, so on R5 of a two-review stack it reads **Land 2 reviews**.

Clicking it asks you to confirm:

- **Merge strategy**: **Squash and merge** lands each review as one commit,
  **Rebase and merge** lands each commit as it is.
- **Commit message**, for a squash, prefilled from the review.
- **Delete branch**, offered when the land takes every review in the stack.
  It deletes the branch here, and on GitHub if the repository mirrors there.

Confirm with the button repeating the action, such as **Land 2 reviews**.
When the review has landed, its header says when, by whom and as which
commit. The bar then offers **Revert**, which makes a new branch with a
stack of reviews that undo it and takes you to it, for you to land like any
other.

The caret beside Land, **Land options**, lists every part of the stack you
could land under **Land up to**, each with what it still needs and its own
**Land** or **Run CI** button. It also holds **Abandon this review** and
**Abandon stack**.

While the author's stack still waits on approvals, their bar offers
**Auto-merge** instead of Land: turned on (**Auto-merge on**), the stack
lands by itself once it is approved and its checks pass. For a repository
owner, the caret's **Owner bypass** section can **Land anyway** past missing
LGTMs, unless the policy sets `OWNERS_BYPASS = False`.

## Repository settings

Owners open **Settings** from the repository's header. The page has a
section for each part:

- **Profile**: the repository's **Icon** and **Tagline**.
- **Access**: who can read, write or own the repository. **Add a
  collaborator** takes a GitStack handle and a role (`read`, `write` or
  `owner`), and each collaborator has **Update** and **Remove**. Changes take
  effect at once.
- **Landing policy**: shows `.gitstack/policy.star` from the default branch,
  with **Open in code browser**. A repository without one offers starting
  policies (**Solo**, **Team**, **Agents**, **Open source**) and **Open as
  review**, which opens a review adding the file. A repository owner still
  has to approve it.
- **Builders**: the CI services that run the checks policy.star asks for.
  **Add builder** takes a name, the name policy.star uses in
  `by = "name"`, and a kind: GitHub Actions, Buildkite or Webhook. See
  [Builders](/docs/builders).
- **GitHub**: for a repository mirrored to GitHub, whether pushes to GitHub
  work and which of GitHub's branch rules would refuse GitStack's lands.
  Without a mirror, **Mirror to GitHub** creates one.

The page also has **Blocked** users, **Issues** trackers, **Vouch** for
public repositories that take lane contributions, and the **Danger zone**
for renaming, archiving and deleting the repository.

## Keyboard shortcuts

| Key | Where | Does |
| --- | --- | --- |
| `⌘K` / `Ctrl+K` | Anywhere | Open the search for repositories, reviews and files. |
| `/` | Dashboard and History | Focus the filter box. |
| `f` | Review page | Turn focus mode on or off. |
| `Esc` | Anywhere | Close an open menu. On the review page, also leave focus mode. |
| `n` / `p` | Review page | Jump to the next or previous open thread. |
| `m` | Review page | Widen the Navigate rail, or put it back. |

The single-key shortcuts do nothing while you are typing in a text box.
