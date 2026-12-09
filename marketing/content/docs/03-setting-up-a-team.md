---
title: Setting up a team
description: Set GitStack up for a team on day one, from where the repo lives and who can do what to a first landing policy, CI, and how reviews move between people.
section: guides
date: 2026-12-08
tags: [teams, access, policy, onboarding]
---

# Setting up a team

[Getting Started](/docs/getting-started) takes one person from installing
`gs` to landing a stack. A repository that a team shares needs a few more
decisions before its first review, since someone has to choose where it
lives, who can do what in it, and what a review needs before it lands.
[How GitStack works](/docs/how-gitstack-works) explains the ideas behind
stacks for anyone new to them.

## Choose where the repo lives

Every repo belongs to a namespace, either your own (`dana/payments`) or an
organization's (`acme/payments`).

- In your **personal namespace**, you own every repo and give each teammate
  access to each repo, one by one, and you need no GitHub organization.
- In an **organization**, every member can write to every repo of the org.
  You add a person once, and they reach the repos made later too.

### Create an organization

A GitStack organization is tied to a GitHub organization. To create one,
you must be an admin of the GitHub organization, with the GitStack GitHub
App installed on it:

1. While signed in to GitStack, open
   [gitstack.sh/github/install/start](https://gitstack.sh/github/install/start)
   and install the app on the GitHub organization.
2. On your home page, in the **Organizations** card, choose
   **New organization**. Pick the org under **GitHub organization** and
   choose **Create organization**.

You become the organization's owner. Importing a repository that a GitHub
organization you admin owns creates the GitStack organization too.

### Add members

Open the organization's settings (`/acme/-/settings`), then **Members**.
Type a handle under **Add a member**, pick a role, and choose
**Add member**. A role changes as soon as you pick a new one on the
member's row. Admins of the GitHub organization join by themselves once
they connect GitHub to their GitStack account; everyone else you add by
handle.

| Org role | In the organization | On the organization's repos |
| --- | --- | --- |
| member | No settings | Write |
| admin | Manages members and admins | Owner |
| owner | Manages everything, including other owners | Owner |

An organization's owners and admins are owners of every repo in it. Their
LGTM counts as an owner's, they can land anyone's review, and by default
they can land past the policy's LGTMs, as any owner can. A repo's other
owners are the member who created it and anyone given the owner role on it
(see [Give people access](#give-people-access)).

Members count toward the organization's plan, which allows 3 members on a
Free organization's private repos and 10 on Pro (see
[Billing and plans](/docs/billing-and-plans)).

## Create the repo

Create it empty, from a directory you already have, or from GitHub:

```bash
gs repo create acme/payments --clone
gs init --repo acme/payments
gs repo import github acme/payments
```

A repo is private unless you pass `--visibility public`. Any member of an
organization can create a repo in it, and whoever creates a repo is its
owner. An import keeps the GitHub repository linked as a mirror and needs
the GitStack GitHub App installed on it.
[Repos & auth](/docs/repo-lifecycle) covers each command.

## Give people access

### Each teammate signs up

Each person needs a GitStack account. They sign up at gitstack.sh, pick a
handle, install `gs` and run `gs login`, as in
[Getting Started](/docs/getting-started), then send you their handle. On a
self-hosted server that only admits invited accounts, send them an invite
link from **Settings**, **Invites** (see
[Invites](/docs/self-host-sign-in#invites)).

In an organization, adding them as a member is enough for every repo of
the org. Give someone a role on one repo when they are outside the
organization, or when they should own that repo. A member given the read
role on a repo can still write to it through the organization.

### Add them to the repo

Open the repo's **Settings**, then **Access**. Type the handle under
**Add a collaborator**, pick a role, and choose **Add collaborator**. The
page confirms with `@dana now has write access.`, and the change takes
effect at once. Change a role with the select on the person's row, and
take access away with **Remove**. Access isn't a file in the repo, so no
review is needed to change it.

| Role | What it adds |
| --- | --- |
| read | View and clone the repo, and comment on reviews. |
| write | Push branches, create reviews, approve other people's reviews, and land your own reviews. |
| owner | Manage access, builders and the repo's settings; land anyone's review; approve changes to the landing policy; delete the repo. |

Each role includes the ones above it in the table, and between them they
decide who can land, whose LGTM counts, who can push, and who can change
the policy:

- **Landing.** A writer lands only their own reviews. Submitting someone
  else's is refused with
  `gs: R1: writers may only land their own reviews (forbidden)`. An owner
  can land any review.
- **LGTMs.** An LGTM counts when it comes from a writer or an owner other
  than the review's author. A reader can still approve, but that LGTM
  doesn't count toward the policy.
- **Pushing.** A reader can't push to a private repo. On a public repo,
  a reader's stacks go to their own lane, as for any outside contributor
  (see [Taking contributions](/docs/taking-contributions)).
- **The policy files.** `.gitstack/policy.star` and `.gitstack/policy.toml`
  are owner-controlled. Anyone with write can propose a change to them in a
  review, but it lands only with the LGTM of a repo owner other than its
  author. On a repo with a single owner, nobody else can give that LGTM, so
  that owner lands their own changes to the policy files without it.

Give the owner role to a second person early, so that changes to the policy
files get a second owner's review.

## Write a first landing policy

With no `.gitstack/policy.star` on the default branch, a review needs no
LGTM and no checks, so a writer or an owner can push a review and land it a
minute later. That suits one person working alone, but a team usually wants
someone other than the author to read each change first.

A small first policy asks for one LGTM on every review, and an owner's LGTM
on the paths that need extra care:

```starlark
# .gitstack/policy.star
def review(r):
    reqs = [lgtms(1)]
    if r.touches("migrations/**", "internal/auth/**"):
        reqs.append(lgtms(1, by = OWNERS, reason = "schema or auth"))
    return reqs
```

`lgtms(1)` counts LGTMs from writers and owners other than the author, and
organization members count as writers. `OWNERS` narrows it to the repo's
owners. Replace the two globs with the paths in your repo that need an
owner's eye.

### Try it first

`gs policy check` runs the policy in your working tree against each review
of your current stack, so you can see what each would need before you push
it:

```text
$ gs policy check
R12  schema: add the refunds table
  needs  lgtms(1)
  needs  lgtms(1, by = OWNERS, reason = "schema or auth")
```

It exits 1 when the script doesn't compile or fails on a review.

### Land it

The policy is a file in the repo, so it goes in through a review like any
other change:

```bash
gs switch -c landing-policy
gs add .gitstack/policy.star
gs commit -m "policy: one LGTM, an owner's on schema and auth" --review -t "policy: one LGTM, an owner's on schema and auth"
gs submit
```

Because it changes an owner-controlled file, it needs the LGTM of an owner
other than you. Until it has one, `gs stack` shows `needs an owner's LGTM`
and `gs submit` refuses:

```text
gs: R4: changes to owner-controlled .gitstack policy require an owner LGTM (owners_approval_required)
next: ask a repo owner to run gs review approve R4
```

If you are an owner, you can land it without that LGTM, since owners may
land past the rules by default. The policy applies from the moment it is
on the default branch. From then on, a review without an LGTM is refused
with `needs an LGTM (no_lgtm)`.

### Hold owners to it too

By default an owner can land past the policy's LGTMs, and `gs stack` offers
it with `next: gs submit R7  (as owner, lands without the approval)`. To
hold owners to the same rules, add this line at the top of `policy.star`:

```starlark
OWNERS_BYPASS = False
```

With the bypass off, a change to `policy.star` needs the LGTM of an owner
other than its author. If you are the repo's only owner, nobody can give it,
so you can still land your own policy changes once they meet the rest of
the policy, such as a writer's LGTM under `lgtms(1)`. `gs stack` then
offers `next: gs submit R8  (as the only owner, lands without another owner's LGTM)`.
Give the owner role to a second person if you want another owner to review
each policy change.

### Or start from the settings page

The repo's **Settings**, **Landing policy** section offers four starting
policies while the default branch has no `policy.star`: **Solo**,
**Team**, **Agents** and **Open source**. Pick one and choose
**Open as review**. GitStack opens it as a review titled
`Start the landing policy: Team` (for the Team policy), which lands once a
repo owner approves it. Until the repo has a builder, each starter's check
is commented out. Once a `policy.star` is on the default branch, the
section shows it.

[Writing a landing policy](/docs/writing-a-landing-policy) has more
recipes: two LGTMs on some paths, requested reviewers who must approve,
append-only migrations, and more.

## Require CI

A check in the policy needs a builder to run it: a GitHub Actions workflow,
a Buildkite pipeline, or a service that takes a webhook. An owner adds one
in the repo's **Settings**, **Builders**, with **Add builder**. Then name
the check in the policy:

```starlark
def review(r):
    reqs = [lgtms(1), check("build-and-test")]
    if r.touches("migrations/**", "internal/auth/**"):
        reqs.append(lgtms(1, by = OWNERS, reason = "schema or auth"))
    return reqs
```

`check("build-and-test")` both requires the check and asks the builder to
run it. With one builder, it needs no `by`. A land then waits for the check
to pass on the commit it lands. [Builders](/docs/builders) covers each kind
of builder, and the [Buildkite quickstart](/docs/buildkite-quickstart)
goes from no CI to a gated land step by step.

## Optional extras

### A GitHub mirror

If some people or tools still work on GitHub, link the repo to a GitHub
repository. `gs repo import github` and `gs repo create --github` link one
when the repo is made, and `gs repo mirror-github` adds one to a repo that
has none. GitStack stays the system of record and pushes every branch and
land to GitHub. See
[gs repo mirror-github](/docs/repo-lifecycle#gs-repo-mirror-github).

### Issues

Each repo has an Issues tab, and `gs issue` files and works on issues from
the terminal. A stack carved with `--fixes I12` closes issue I12 when it
lands. See [Issues](/docs/issues).

### Coding agents

Anyone who works with a coding agent installs the gs skill once, so the
agent commits, carves and lands through `gs`:

```bash
gs skill install ~/.claude/skills/
```

Sign the agent in with `gs login --agent`, and its pushes and LGTMs count
as an agent's. The policy can then ask a person to approve what an agent
wrote (see
[Agent changes need a person](/docs/writing-a-landing-policy#agent-changes-need-a-person)).

## How the team works day to day

### Asking for a review

A new review starts as a draft. Its author can push it, push again and
restack it without anyone being notified. To ask for a review, name the
reviewers and mark the stack ready:

```bash
gs review reviewers R12 --add dana
gs stack ready
```

```text
R12 ready; 1 reviewer notified
```

`gs stack ready` marks the top review and every review below it ready. Only
ready reviews notify their requested reviewers, show on other people's
dashboards, and have their checks started. `gs stack ready R11` marks only
up to R11, so the bottom of a stack can be in review while you keep working
on the top. See [The ready line](/docs/stacks-and-navigation#the-ready-line).

### The Queue

**Queue** in the top bar lists what waits on you, grouped by reason. A
review you were asked to look at shows under **Needs your review**, and one
that changed since your LGTM under **Re-review**. Repo owners also see
**Unreviewed**: another person's review that has waited a day without the
LGTM the policy asks for. The dashboard's **Reviews** tab shows the same
queue under **Needs you**.

A reviewer reads the diff on the review page, comments, and approves there
or with `gs review approve R12`.

### Landing

The author lands their own stack once the policy is met:

```bash
gs submit --stack
```

While something is missing, `gs stack` says what on each review's row
(`needs an LGTM`, `needs an owner's LGTM (schema or auth)`), and a refused
`gs submit` names who can fix it. A fix to a review resets its LGTMs, while
the reviews above it keep theirs. [Landing & cleanup](/docs/landing-and-cleanup)
covers the rest, including landing part of a stack and automerge.
