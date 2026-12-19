---
title: Coming from GitHub
description: How pull requests, branch protection, Actions and forks map onto GitStack, how to bring a GitHub repository over, and how to work alongside GitHub while your team switches.
section: guides
date: 2026-12-08
tags: [github, migration, onboarding]
---

# Coming from GitHub

If your team reviews code in pull requests on GitHub, most of what you do
has a counterpart in GitStack. This page maps one onto the other, then
covers bringing a repository over while part of the team still works on
GitHub. [How GitStack works](/docs/how-gitstack-works) explains the ideas
behind stacks in more depth.

## What maps to what

| On GitHub | On GitStack |
| --- | --- |
| A pull request | A **review**. A branch holds a stack of them, each a slice of the branch's commits, and they land bottom-up. |
| The pull request's branch | The stack's branch. One branch holds every review of the stack. |
| A draft pull request | A review above the stack's ready line. New reviews start as drafts, and `gs stack ready` marks them ready. |
| A force-push after a fix | `gs checkout r2`, then `gs add`, `gs amend` and `gs push`. gs rebases the reviews above R2 for you. |
| Dismiss stale approvals | Built in. A review whose own change was rewritten or extended needs new LGTMs. A review that only moved because something below it changed keeps them. |
| Required reviews | `lgtms(1)` in `.gitstack/policy.star`. |
| CODEOWNERS | `r.touches("billing/**")` with `lgtms(1, by = OWNERS)`, or `group()` for a team, in `policy.star`. GitStack doesn't read `.github/CODEOWNERS`. |
| Required status checks | `check("build-and-test")` in `policy.star`, run by a [builder](/docs/builders) you add in the repository's **Settings**, **Builders**. |
| GitHub Actions | A GitHub Actions builder runs your workflows. A Buildkite builder runs pipelines without GitHub. |
| The merge button | `gs submit`, or **Land** on the review page. |
| Auto-merge | `gs stack automerge on`. |
| Squash merge | The default. Every land is a squash or a rebase, and history on the base branch stays linear. |
| A merge queue | Each land replays the stack onto the base branch as it is at that moment. A `push(p)` check with `on_fail = "revert"` reverts a land that turns the default branch red. |
| A fork | A **lane**, inside the repository itself. |

### One branch per stack

To stack pull requests on GitHub, you make one branch per pull request, each
based on the one below. In GitStack the reviews are slices of one branch:

```bash
gs switch -c add-billing
gs add internal/billing/model.go
gs commit -m "billing: plan model" --review -t "billing: plan model"
gs add internal/api/billing.go
gs commit -m "billing: POST /api/billing" --review -t "billing: POST /api/billing"
```

`gs stack` prints the stack. When a reviewer asks for a change in the lower
review, fix it in place:

```bash
gs checkout r1
gs add internal/billing/model.go
gs amend --no-edit
gs push
gs top
```

`gs push` makes a new patchset for each review it changed, and labels R1's
`revised` and R2's `rebased`. R1's LGTMs reset, since its code changed.
R2 keeps its LGTMs, since only the commit under it moved. [Reviews](/docs/reviews) covers patchsets in
full.

### Branch protection becomes policy.star

GitHub's branch protection settings and CODEOWNERS become one file,
`.gitstack/policy.star`, on the base branch. Its `review(r)` function
returns what each review needs:

```starlark
# .gitstack/policy.star
def review(r):
    reqs = [lgtms(1), check("build-and-test")]
    if r.touches("billing/**", "internal/auth/**"):
        reqs.append(lgtms(1, by = OWNERS, reason = "billing or auth"))
    return reqs
```

`OWNERS` is the repository's owners. LGTMs count from people with write
access other than the review's author. Without a `policy.star`, a review
needs no LGTM and no checks. [Writing a landing policy](/docs/writing-a-landing-policy)
builds one step by step.

### Actions become a builder

A `check()` in `policy.star` both requires a check and asks a builder to
run it. To keep your workflows on GitHub Actions, add a GitHub Actions
builder. GitStack then starts the workflow with `workflow_dispatch` on the
commit it wants tested, and reads the results back. The workflow takes the
inputs and `run-name` listed in [Builders](/docs/builders#github-actions).
To move off GitHub Actions,
[Moving from GitHub Actions](/docs/moving-from-github-actions) replaces it
with Buildkite without a gap in the checks.

### Forks become lanes

On GitHub, someone without write access forks the repository and opens a
pull request from the fork. On GitStack they push to a **lane**: a
namespace inside the repository itself, at `refs/lanes/<their id>/<branch>`,
shown as `@eve/fix-typo`. There is no separate copy of the repository.

- Only public repositories have lanes.
- Anyone can read a lane, as they can the rest of a public repository.
- The lane's owner and the repository's writers can push to it. A writer
  pushes to fix something up, and the patchset is recorded as theirs.
- Only a maintainer, someone with write access, lands a lane.
- A lane's CI runs only after a maintainer approves it, for that exact
  version of the change.

The contributor's side is in
[Contributing through a lane](/docs/contributing-through-a-lane), and the
maintainer's in [Taking contributions](/docs/taking-contributions).

## Bring a repository over

GitStack becomes the system of record. Reviews land in GitStack, and
GitStack pushes the result to the GitHub repository, which stays as a
mirror.

### Import from GitHub

Install the GitStack GitHub App on the repository first. While signed in,
open [gitstack.sh/github/install/start](https://gitstack.sh/github/install/start),
pick the account or org that owns it, and grant the App access. Then:

```bash
gs repo import github acme/payments
```

You need admin access to the repository on GitHub. A repository owned by a
GitHub org imports into that org's namespace. The import copies every
branch and tag, links the GitHub repository as the mirror, and prints the
new repository's clone URL. Its open pull requests come in as reviews. To
import several at once, use **Import from GitHub** on the dashboard.

### Or start on GitStack and mirror out

A repository that starts on GitStack gets a GitHub mirror with:

```bash
gs repo mirror-github acme/payments
```

It creates a new GitHub repository and pushes every branch to it. It never
links or pushes over a repository GitHub already has, so to bring an
existing GitHub repository in, import it. `gs repo create --github` and
`gs init --github` make a new repository on both sides at once.

### What flows each way

GitStack pushes to GitHub:

- the default branch, after each land;
- each stack's branch, at the tip of its top review;
- tags made with `gs tag`;
- comments, replies and merges written on GitStack for GitHub's pull
  requests and issues.

GitHub sends to GitStack:

- pull requests, as reviews;
- issues, which show on the Issues tab as `#12` next to GitStack's own `I12`;
- check results reported on GitHub;
- commits and tags pushed to GitHub directly
  (see [Commits made on GitHub](#commits-made-on-github)).

GitStack never opens a pull request on GitHub. A lane is pushed to GitHub
only to run CI that a maintainer approved.

## Pull requests opened on GitHub

People who find the project on GitHub keep opening pull requests there,
and so do teammates who haven't switched yet. GitStack imports each one as
a review, with a **Synced from PR #12 on GitHub** banner and a
**View on GitHub** link. Comments on the review and on the pull request
show on both sides.

From the command line, the review's comments are the pull request's:
`gs review comments R123` lists its conversation, inline threads and
reviews, with GitHub ids such as `gh-rc-2041`. `gs review comment`, `gs
review reply` and `gs review approve` post to the pull request, and
`gs review request-changes R123 -m "..."` asks for changes on it.

You merge it from GitStack. **Merge PR** on the review page merges the pull
request on GitHub, by squash or rebase, once the review meets the landing
policy, the same `policy.star` as any other review. `gs submit` refuses a
pull request's review (`pr_land`), and automerge can't be turned on for
one, since it would land whatever the pull request's author pushes next.

A pull request from a branch of the repository runs CI like any review. One
from a fork runs CI only after a maintainer approves it, as a lane does:

```bash
gs review ci R123
```

To carry a pull request on as your own review, **Eject to native** in the
banner's menu detaches it from the pull request. It can't be undone, and a
pull request from a fork can't be ejected.

## Working side by side

### Commits made on GitHub

A commit pushed to the default branch on GitHub, by a web edit or a pull
request merged there, comes into GitStack when GitHub reports the push. A
land also checks GitHub first and builds on top of any commit GitStack
doesn't have yet. Other branches that GitHub moved ahead come in on a
background sync, every 15 minutes while the repository is active and at
least hourly while it is quiet.

The default branch is held when GitHub's commits change
`.gitstack/policy.star` or `.gitstack/policy.toml`, since those change only
with a repository owner's approval. After checking the change on GitHub, an
owner takes it:

```bash
gs repo pull-github --accept-owner-files
```

### When a branch changed on both sides

GitStack only moves a branch forward on its own. A branch someone changed
on GitHub directly, so the two sides no longer agree, is left alone, and
`gs repo mirror-status` shows it as `moved`. Pick a side:

```bash
gs repo pull-github --force production    # keep GitHub's version
gs repo resync-github --force production  # keep GitStack's version
```

`pull-github --force` never overwrites the default branch or a branch with
open reviews. When the default branch differs on both sides, `gs submit`
refuses with `mirror_diverged` and names both tips. A branch that GitHub
should own, such as one your deploy tooling pushes to, goes under
`[mirror] github_managed` in `.gitstack/policy.toml`, and GitStack follows
GitHub on it. [Repos & auth](/docs/repo-lifecycle#gs-repo-mirror-status)
has every state and flag.

### GitHub branch protection

A GitHub rule that requires pull requests or status checks on the default
branch refuses every land's push, since GitHub never sees a pull request
or passing checks for the commits GitStack lands. GitStack reads the rules
and warns you before the first land. The repository's home page shows
**GitHub will refuse GitStack's pushes to main**, and the GitHub section of
its settings lists each rule. The fix has two steps:

1. Let the GitStack App bypass the rules: add it to each ruleset's bypass
   list, set to Always. For classic branch protection, add it to the pull
   request bypass allowances, and to the push allowances if pushes are
   restricted.
2. Require the same checks in GitStack, with `check(...)` in
   `.gitstack/policy.star`. When the branch has no `policy.star` yet, the
   settings page shows one that requires the checks GitHub does, with a
   **Copy** button. Commit it and land it as a review; a repository owner
   must approve it.

## Retire pull requests

Once the team works on GitStack, you can stop taking pull requests on
GitHub. On a public repository, add this to `.gitstack/policy.toml`:

```toml
[mirror]
pull_requests = "close"
```

The GitStack App then comments on each new pull request with the steps to
contribute through a lane, and closes it. The key has no effect on a
private repository.

Add a `CONTRIBUTING.md` that points at lanes, so GitHub shows contributors
the way in, and let only GitStack push the default branch with a GitHub
ruleset. [Keep the GitHub mirror honest](/docs/taking-contributions#keep-the-github-mirror-honest)
has both to copy.

## Daily commands

| With git and gh | With gs |
| --- | --- |
| `gh repo clone acme/payments` | `gs clone acme/payments` |
| `git switch -c fix` | `gs switch -c fix` |
| `git add`, `git commit` | `gs add`, `gs commit` |
| `gh pr create` | `gs review create -t "title"` (carves your commits into a review and pushes) |
| `gh pr create --draft` | New reviews start as drafts |
| `gh pr ready` | `gs stack ready` |
| `git commit --amend` and `git push --force-with-lease` | `gs amend`, then `gs push` |
| `gh pr list` | `gs review list` |
| `gh pr view 12` | `gs review show R12` |
| `gh pr diff 12` | `gs review diff R12` |
| `gh pr checkout 12`, for a contributor's change | `gs checkout @eve/fix-typo` |
| `gh pr checks` | `gs checks` |
| `gh pr review --approve` | `gs review approve R12` |
| `gh pr comment` | `gs review comment R12 -m "..."` |
| `gh pr merge --squash` | `gs submit R12` |
| `gh pr merge --auto` | `gs stack automerge on` |
| `gh pr close` | `gs review abandon R12` |
| `git revert` of a merged pull request | `gs revert R12` |

Raw `git` writes (`commit`, `rebase`, `push`) skip gs's record of which
commits belong to which review, so in a GitStack repository commit and push
through gs. Read-only git (`log`, `diff`, `show`) works as usual.
[Getting Started](/docs/getting-started) walks through a first stack end
to end.
