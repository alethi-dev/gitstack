---
title: Writing a landing policy
description: Write what a review needs and what runs on it as code in .gitstack/policy.star, from LGTMs to CI checks and agent reviews, try it with gs policy check, and copy recipes.
section: guides
date: 2026-12-05
tags: [policy, approvals, checks, agents]
slug: writing-a-landing-policy
---

# Writing a landing policy

A landing policy says what a review needs before it can land: how many
LGTMs and from whom, which checks must pass, and what is never allowed. It
also says what runs: every check it names is one GitStack asks a builder
to run. In GitStack the policy is code, in `.gitstack/policy.star`, so a
rule can depend on what a review changes or who wrote it ("an agent's
change needs a person's LGTM", "a migration that already ran must not
change").

This guide builds a policy step by step and ends with recipes to copy.
Every builtin, field and limit is in the
[policy.star reference](/docs/policy-star).

## How a policy works

`.gitstack/policy.star` is a [Starlark](https://github.com/bazelbuild/starlark)
file, a small Python-like language. Its main function is `review(r)`.
GitStack calls it for each open review with what the review changes and
who wrote it, and the function returns a list of requirements:

```starlark
def review(r):
    return [lgtms(1), check("build-and-test")]
```

GitStack then judges those requirements against the review's LGTMs and
check results. It runs the script when a ref moves: after each push, for
every review the push changed, and once more when a check result the
script reads arrives. An LGTM doesn't run it again.

Checks are the one kind of thing that runs. A CI job and an agent's review
are both a named check that the script asks for, a
[builder](/docs/builders) runs, and that reports an outcome, sometimes
with labels and findings. A check the script returns is required and
requested at once: nothing else starts CI.

The verdict is the same everywhere: the review page's status button,
`gs stack`, `gs push`, the dashboard and `gs submit`, which refuses a land
that falls short and says what is missing.

The policy that applies is always the one on the review's base branch. A
review that edits `policy.star` is judged by the rules already landed, and
its new rules apply once it lands.

## Your first policy

Start with the rules you already have. A repo that wants one LGTM and a
green build writes:

```starlark
# .gitstack/policy.star
def review(r):
    return [lgtms(1), check("build-and-test")]
```

`check("build-and-test")` needs a builder to run it. Add one in the
repository's **Settings**, **Builders** first (see
[Builders](/docs/builders)): a GitHub Actions workflow whose job is named
`build-and-test`, a Buildkite step with that key, or a webhook builder that
reports it. With one builder, `check()` needs no `by`.

Commit it in a review like any other file:

```bash
gs add .gitstack/policy.star
gs commit -m "policy: landing rules as code" --review -t "policy: landing rules as code"
```

Three things to know before you push:

- Without `policy.star`, a review needs no LGTM and no checks, and owners
  may land. A policy with no `lgtms()` needs no LGTMs.
- `policy.star` is owner-controlled. A review that changes it needs an
  LGTM from a repo owner other than its author. If you are the repo's only
  owner, you can land your own change without one.
- `policy.toml` no longer holds rules. If yours has `[approvals]`,
  `[checks]`, `[ci]`, `[landing]` or `cla`, move them in the same review
  (see [Moving from policy.toml](#moving-from-policytoml)).

## Try it before you push

`gs policy check` runs the working tree's `policy.star` against each
review of your current stack, so you see what each one would need before
anyone else does. It needs no server.

With the first policy above plus the
[migration](#keep-migrations-append-only) and
[TODO](#warn-about-todos) recipes, a two-review stack prints each
requirement in the order the script returned it:

```text
$ gs policy check
R41  schema: add the repos.tagline column
  needs  lgtms(1)
  needs  check("build-and-test")
  blocks Migration changed: db/migrations/00012_repos.sql (Migrations are append-only: add a new one instead.)
R42  repos: show the tagline
  needs  lgtms(1)
  needs  check("build-and-test")
  warns  TODO added: ui/repo_header.go
```

- `--agent` runs it as if an agent token pushed the reviews, to try rules
  that use `r.agent`.
- `--push main` runs `push(p)` for a branch or tag instead (see
  [Checks on pushes](#checks-on-pushes)).
- `--json` prints the same as JSON.
- `print()` in the script shows up under the review, to inspect what the
  script sees:

```starlark
def review(r):
    for f in r.files:
        print(f.status, f.path, f.added, f.removed)
    return [lgtms(1)]
```

It exits 1 when the script doesn't compile or fails on a review, so it
also works as a CI step for the policy itself.

## Checks

### Asking for a check

```starlark
check(name,
      by = "",          # a builder from settings; optional with exactly one
      per = "batch",    # or "review"
      labels = [],      # the labels the check may report (per = "review")
      on_fail = "",     # push(p) only: "revert" on the default branch
      reason = "")      # shown while the check isn't met
```

`name` is the check as the builder reports it. `by` names the builder;
only its results count, so a run from anywhere else can't meet the check.
In a repository with more than one builder, every check needs a `by`:

```starlark
def review(r):
    return [
        lgtms(1),
        check("lint", by = "gha"),
        check("build-and-test", by = "buildkite"),
    ]
```

A `by` naming no builder makes the check impossible to meet. The review
reads "Policy broken" and names the missing builder, and repo owners get
an **Add builder** link.

### Batch and per-review checks

A check runs either once for a batch of reviews or once for each review:

- **Batch** (`per = "batch"`, the default) runs once, on the tip of the
  stack's ready line, and counts for every ready review below it. A test
  suite belongs here: a stack of five ready reviews runs it once, on the
  commit that would land. A rebase runs it again once, never once a
  review.
- **Per review** (`per = "review"`) runs once for each ready review, on
  the review's own range (its base to its tip). An agent's review belongs
  here. It runs again on each push that changes the review's diff; a
  rebase that leaves the diff alone keeps the result.

Only per-review checks are readable in `r.checks`: a batch check's result
belongs to the commit at the ready line, which moves.

### The ready line

Each stack has a ready line. Reviews below it are ready; reviews above it
are drafts. Only ready reviews have their checks started, notify their
requested reviewers and show on other people's dashboards. Nothing is
ready by default, for people and agents alike:

```bash
gs stack ready R13   # R13 and everything below it are ready
gs stack draft R13   # R13 and everything above it are drafts again
```

`gs submit` moves the line up to what it lands. GitStack still runs the
script on drafts, so `gs push` prints their verdicts, but asks for none
of their checks. See [The ready line](/docs/stacks-and-navigation#the-ready-line).

### Reading results

`r.checks[name]` is the result of a per-review check the script asked for,
from the builder the base branch's `policy.star` names for it. A check a
review's own `policy.star` asks of another builder under the same name
never replaces it. It reads as `state = "none"` until the check is
requested, then
`requested`, `running`, and finally `done`, `error` (the builder broke or
timed out) or `cancelled`. Once done it has an `outcome` (`pass`, `fail`
or `skipped`), the `labels` it reported and its `findings`.

Labels are words the builder reports about the review. The script
declares the ones it reads where it asks for the check, they go out in the
request, and the builder can report only those:

```starlark
def review(r):
    reqs = [check("triage", per = "review", labels = ["docs-only"])]
    if "docs-only" not in r.checks["triage"].labels:
        reqs.append(lgtms(1))
    return reqs
```

Findings are problems the check found, each with a `severity` (`high`,
`medium` or `low`), a `path` and `line`, a `message` and a `detail`. They
show on their lines in the review's diff. The script decides which ones
block:

```starlark
def review(r):
    reqs = [lgtms(1), check("security-scan", per = "review")]
    for f in r.checks["security-scan"].findings:
        if f.severity == "high" and not f.dismissed:
            reqs.append(block(f.message, path = f.path, detail = f.detail))
    return reqs
```

Any writer can dismiss a finding on the diff, choosing a reason (false
positive, accepted risk or fixed elsewhere) and adding text if they like.
The script sees who dismissed it (`f.dismissed_by.handle`, and
`f.dismissed_by.agent` for an agent token) and the reason as
`f.dismissed_as`, and decides whether that counts. This one takes
dismissals from people only, and accepts a risk only from the security
leads:

```starlark
LEADS = ["alice", "bob"]

def counts(f):
    if not f.dismissed or f.dismissed_by.agent:
        return False
    if f.dismissed_as == "accepted_risk":
        return f.dismissed_by.handle in LEADS
    return True

def review(r):
    reqs = [lgtms(1), check("security-scan", per = "review")]
    for f in r.checks["security-scan"].findings:
        if f.severity == "high" and not counts(f):
            reqs.append(block(f.message, path = f.path, detail = f.detail))
    return reqs
```

A dismissal holds for the finding's key while the review is open, so the
same finding on a later push comes back dismissed, unless the flagged
line's code changed.

### Provisional verdicts

When the script reads a check that hasn't finished, the verdict depends on
a result that isn't in yet. GitStack marks it provisional: the review
reads "Waiting on triage", with what it needs right now listed under
"Needs now", and `gs push` prints `waiting on triage`. When the result
arrives, GitStack runs the script again and the verdict follows.
`gs push --wait` waits for that.

A land that meets the current needs still goes through. A script that
relaxes a rule on a check's result, as above, asks for more until the
check says otherwise, so a provisional verdict is the stricter one.

## A floor no check can reach

`always(r)` is a second function that takes the same review, without
`r.checks`. What it returns is added to what `review(r)` returns, tagged
"always" on the review page, and no check result can take it away:

```starlark
def always(r):
    reqs = [check("build-and-test")]
    if r.touches("internal/auth/**", "**/migrations/**"):
        reqs.append(lgtms(1, by = HUMANS, reason = "auth or schema"))
    return reqs

def review(r):
    return [lgtms(1)]
```

Put a rule in `always(r)` when an agent's labels must never relax it. A
script can define `always(r)` alone, without `review(r)`.

## Checks on pushes

`push(p)` names the checks for every ref update that isn't a review: the
default branch after a land, a new tag, or any other branch. It returns
only checks:

```starlark
def review(r):
    return [lgtms(1), check("build-and-test")]

def push(p):
    if p.kind == "base":
        return [check("build-and-test", on_fail = "revert"), check("e2e")]
    if p.kind == "tag" and p.ref.startswith("refs/tags/v"):
        return [check("release")]
    return []
```

`p.kind` is `base` (the default branch), `branch` or `tag`, and `p.ref`
is the full ref. `on_fail = "revert"` makes GitStack revert a land that
turns the check red on the default branch: it runs the failed jobs again
once, to rule out a flaky test, and if they fail again and the commit
before the land passed, it reverts the land and lands the revert. A check
without `on_fail` shows red and reverts nothing.

`gs checks <rev>` shows a commit's checks, with `--wait` to wait for them,
since a push has no review page:

```text
$ gs checks main
checks on 4f2a91c
  passing build-and-test by gha on_fail=revert  https://github.com/acme/api/actions/runs/812
  running e2e by gha
```

A `push(p)` that fails runs nothing. The branch shows "policy broken"
instead of red or green, and nothing reverts until a fix lands.

## Recipes

Each recipe is a whole `policy.star`. Combine them by appending to one
`reqs` list.

### Agent changes need a person

An agent token (`gs login --agent`) marks what it pushes and the LGTMs it
gives. `r.agent` is true when an agent pushed the review's content, and
`HUMANS` counts only LGTMs given with a person's token:

```starlark
def review(r):
    reqs = [lgtms(1)]
    if r.agent:
        reqs.append(lgtms(1, by = HUMANS, reason = "agent change"))
    return reqs
```

An agent's LGTM still counts toward `lgtms(1)`, so a person and an agent
together meet both. While neither is met, the review lists only "needs an
LGTM (agent change)": a person's LGTM meets both. To require two people,
write `lgtms(2, by = HUMANS)`.

### Approve your own agent's work

Your agent's reviews are authored by your account, so your LGTM doesn't
count on them. Working alone, `self = True` lets it, while what you write
by hand still needs someone else:

```starlark
def review(r):
    return [lgtms(1, by = HUMANS, self = True)]
```

Your LGTM counts when every content patchset came from one of your agent
tokens and you gave it with a person's token. Push a change to the review
yourself and it needs another person from then on. See
[Self-approval](/docs/policy-star#self-approval).

### An agent review that relaxes the rules

An agent can review each change and report what it found as a check. Here
a triage agent on the `triage-bot` builder labels docs-only changes, which
then need no LGTM, and blocks on its unresolved high-severity findings.
The `always(r)` floor keeps CI, and a person's LGTM on auth and schema
changes, whatever the agent says:

```starlark
def always(r):
    reqs = [check("build-and-test", by = "gha")]
    if r.touches("internal/auth/**", "**/migrations/**"):
        reqs.append(lgtms(1, by = HUMANS, reason = "auth or schema"))
    return reqs

def review(r):
    reqs = [check("triage", by = "triage-bot", per = "review", labels = ["docs-only"])]
    t = r.checks["triage"]
    if t.state == "done" and "docs-only" in t.labels:
        return reqs
    reqs.append(lgtms(1))
    for f in t.findings:
        if f.severity == "high" and not f.dismissed:
            reqs.append(block(f.message, path = f.path, detail = f.detail))
    return reqs
```

Until the agent reports, the review needs an LGTM and reads "Waiting on
triage". [Writing an agent check](/docs/writing-an-agent-check) covers the
agent's side.

### Owners for sensitive paths

`r.touches` matches the review's files against globs, at their new or old
path. `OWNERS` is the repo's owners, which in an organization include its
owners and admins:

```starlark
def review(r):
    reqs = [lgtms(1)]
    if r.touches("billing/**", "internal/auth/**"):
        reqs.append(lgtms(1, by = OWNERS, reason = "billing or auth"))
    return reqs
```

`by` takes a list when a reviewer must be in every group:
`lgtms(1, by = [OWNERS, HUMANS])` is an owner approving with a person's
token.

### A team, or two LGTMs

`group()` names people by handle. `any_of()` is met when any one of its
choices is:

```starlark
SECURITY = group("alice", "bob", name = "security")

def review(r):
    reqs = [lgtms(1)]
    if r.touches("internal/auth/**"):
        reqs.append(any_of(lgtms(1, by = SECURITY), lgtms(2), reason = "auth"))
    return reqs
```

With one LGTM from outside security, the review shows `auth: needs an
LGTM (security) or needs 1 more LGTM (1 of 2)`. A group member's LGTM
counts only if they can approve the review (a writer, an owner or an org
member), the same as anyone's.

### Checks only where they matter

A check runs only when a review asks for it, so a slow suite can run where
it counts:

```starlark
def review(r):
    reqs = [lgtms(1), check("build-and-test")]
    if r.touches("ui/**"):
        reqs.append(check("e2e"))
    return reqs
```

A land needs every check that any review in it asks for, judged on the
commit being landed.

### Requested reviewers must approve

`reviewers()` is met when everyone requested on the review (with
`gs review reviewers R12 --add dana`, or on the review page) who can
approve has LGTMed, and each requested group (`owners`, or a `group()`
with a `name`) has an LGTM from one of its members:

```starlark
def review(r):
    return [lgtms(1), reviewers()]
```

### Keep migrations append-only

`block()` stops a review from landing. Give it a short name, the file it's
about, and a detail that says what to do:

```starlark
def is_migration(path):
    return "/migrations/" in path and path.endswith(".sql")

# Migrations on the base branch that the stack, up to this review,
# changes, renames or deletes.
def landed_migrations_changed(r):
    paths = set()
    for f in r.stack_files:
        if f.status in ("modified", "deleted") and is_migration(f.path):
            paths.add(f.path)
        elif f.status == "renamed" and is_migration(f.old_path):
            paths.add(f.old_path)
    return paths

def review(r):
    reqs = [lgtms(1)]
    landed = landed_migrations_changed(r)
    for f in r.files:
        path = f.old_path or f.path
        if f.status != "added" and path in landed:
            reqs.append(block(
                "Migration changed",
                path = path,
                detail = "Migrations are append-only: add a new one instead.",
            ))
    return reqs
```

`f.status` is `"added"`, `"modified"`, `"deleted"` or `"renamed"`, so this
catches edits, deletes and renames of a migration that already exists.
`r.files` is only the review's own slice. `r.stack_files` runs from the
base branch to the review's tip, and it shows a migration that a lower
review added as added. That migration hasn't run anywhere yet, so a review
higher in the stack may still fix it.

A repo owner who lands past a `block()` never sees it (see
[Owners follow the rules too](#owners-follow-the-rules-too)). If owners, or
agents working with an owner's token, should still hear about the rule,
return `warn()` for them and keep `block()` for contributors' lanes:

```starlark
def guard(r, message, path, detail):
    if r.is_lane:
        return block(message, path = path, detail = detail)
    return warn(message, path = path, detail = detail)
```

Then append `guard(r, "Migration changed", path, "...")` in place of the
`block()`.

### Rules a stack can't split around

`r.files` is the review's own slice. A rule like "query changes need a
migration" could be dodged by putting the two in different reviews, so
look at `r.stack_files`, everything from the base branch to the review's
tip:

```starlark
def review(r):
    reqs = [lgtms(1)]
    if r.touches("db/queries/*.sql"):
        migrations = [f for f in r.stack_files if f.status == "added" and f.path.startswith("db/migrations/")]
        if not migrations:
            reqs.append(warn(
                "Queries changed, no new migration",
                detail = "No migration in this stack: check the schema already has what the queries need.",
            ))
    return reqs
```

`warn()` never stops a land. It shows on the review page, as a count on
the status button, and in `gs stack`.

### Warn about TODOs

`f.diff()` returns a file's added and removed lines:

```starlark
def review(r):
    reqs = [lgtms(1)]
    for f in r.files:
        if any(["TODO" in line for line in f.diff().added_lines]):
            reqs.append(warn("TODO added", path = f.path))
    return reqs
```

`diff()` works on `r.files` only, and a review's diffs together may be up
to 1 MiB. Rules that need whole files, or more than that, belong in a
check.

### Flag large changes

```starlark
def review(r):
    reqs = [lgtms(1)]
    added = 0
    for f in r.files:
        added += f.added
    if added > 800:
        reqs.append(warn(
            "Large change",
            detail = "%d lines added. Smaller reviews get better reviews: consider splitting it." % added,
        ))
    return reqs
```

### Require a ticket trailer

Each commit's trailers are a dict from key to a list of values:

```starlark
def review(r):
    reqs = [lgtms(1)]
    missing = [c.subject for c in r.commits if not c.trailers.get("Ticket")]
    if missing:
        reqs.append(block(
            "Commit without a ticket",
            detail = "Add a Ticket: trailer to: " + ", ".join(missing),
        ))
    return reqs
```

Trailers are plain text anyone can write, so use them for bookkeeping,
never to decide who approved.

### Keep big binaries out

```starlark
MAX_BINARY = 5 * 1024 * 1024

def review(r):
    reqs = [lgtms(1)]
    for f in r.files:
        if f.binary and f.size > MAX_BINARY:
            reqs.append(block(
                "Large binary",
                path = f.path,
                detail = "%d MiB. Binaries over 5 MiB go in the release bucket, not the repo." % (f.size // (1024 * 1024)),
            ))
    return reqs
```

### Contributors sign the CLA

`r.is_lane` is true for a review in a contributor's
[lane](/docs/taking-contributions). `signed()` is met once the lane's
owner agreed to the file:

```starlark
def review(r):
    reqs = [lgtms(1)]
    if r.is_lane:
        reqs.append(signed("CLA.md"))
    return reqs
```

### Owners follow the rules too

By default a repo owner may land past the script's LGTMs, requested
reviewers and blocks. A block an owner lands past doesn't show to them;
warnings do. `OWNERS_BYPASS = False` holds owners to them:

```starlark
OWNERS_BYPASS = False

def review(r):
    return [lgtms(1)]
```

Checks and the CLA gate owners either way. A site admin can always land,
even under `OWNERS_BYPASS = False`, and doesn't see the blocks either.

A change to `policy.star`, `policy.toml` or the `signed()` file needs an
owner's LGTM other than its author's. If the repo has only one owner, no
one can give it, so that owner may land their own change without it. The
script's other rules still apply, so under the example above someone else
still has to LGTM the change. In an organization, its owners and admins are
repo owners too, so if the org has an owner or admin besides you, the change
needs their LGTM.

### Agents follow the rules too

An owner's agent token lands past the rules and skips checks as the owner
does. `AGENTS_BYPASS = False` takes both away from agent tokens, and the
only owner's land of their own policy change with them, and leaves them to
the person:

```starlark
AGENTS_BYPASS = False

def review(r):
    return [lgtms(1, by = HUMANS, self = True)]
```

The agent lands once you approve its review, and `gs submit
--skip-checks` from its token is refused `agent_cannot_skip_checks`.

## Changing the policy in a review

A review that changes `policy.star` is judged by the landed script, but
once it is ready, the checks its own script asks for that the landed one
doesn't also run. They show on the review as "from this review's
policy.star" and never gate, so you can see a new check work before it is
required. Only writers' reviews get them: a contributor's lane or a pull
request's review runs none.

## Writing messages people can act on

A `block()` or `warn()` shows as one line on the review page: its message
in plain text, then its path in a smaller font. Opening the line shows the
detail. Write them for that layout:

- **Message**: what's wrong, in a few words, the same for every file it
  applies to: "Migration changed", not "You changed 00012_repos.sql".
- **Path**: the file it's about, so a reader can scan which ones.
- **Detail**: what to do about it, or why the rule exists. Leave it out
  when the message says it all.

`gs policy check` prints all three on one line:
`Migration changed: db/migrations/00012_repos.sql (Migrations are
append-only: add a new one instead.)`. `gs stack` and a refused
`gs submit` print the message and path.

`lgtms()` and the other requirements word themselves: `needs an LGTM`,
`needs an owner's LGTM`, `needs 1 more LGTM (1 of 2, billing)`. A
`reason` takes the place of the group names in brackets, and leads an
`any_of()` or `all_of()`: `auth: needs ... or needs ...`.

## When the script breaks

A script that doesn't compile, or fails on a review, refuses every land of
the reviews it fails on, a repo owner's too, and starts none of their
checks. A broken policy never lets everything through. The review page
shows "Landing policy broken" with the file and line beside it, and
opening the line shows the error and the line of the script that failed,
with a link to it. `gs policy check` prints the same. This script fails on
any commit without a `Ticket` trailer:

```starlark {4}
def review(r):
    reqs = [lgtms(1)]
    for c in r.commits:
        if not c.trailers["Ticket"]:
            reqs.append(block("Commit without a ticket", detail = c.subject))
    return reqs
```

```text
$ gs policy check
R43  billing: retry failed charges
  error  .gitstack/policy.star:4:26: key "Ticket" not in dict
         if not c.trailers["Ticket"]:
```

To fix it, a repo owner lands a review that changes `policy.star`; that
land goes through under the default rules. A review that changes
`policy.star` is also checked against its own new version, and is blocked
when that fails, so a writer can't land a broken script by accident. A
repo owner's land bypasses that check, as it bypasses the script's LGTMs
and blocks, so run `gs policy check` before landing one.

Common causes:

- Reading a key a dict doesn't have: `c.trailers["Ticket"]`. Use
  `c.trailers.get("Ticket")`. Trailer keys match as written, so
  `ticket:` in a commit is not `"Ticket"`.
- Top-level `if` or `for`: Starlark allows them only inside a function.
  Put them in `review(r)` or a helper.
- Calling `diff()` on a file from `r.stack_files`. Only `r.files` has
  diffs.
- Reading `r.checks` in `always(r)`, or `labels` on a check without
  `per = "review"`.
- A loop over every line of a large diff. Each run has a budget of ten
  million steps; check cheap things (`f.path`, `f.status`) first.

The [reference](/docs/policy-star#error-messages) lists the error
messages.

## Moving from policy.toml

`policy.toml` used to hold the approval and check rules. Those keys are
retired: each one makes the policy invalid until it moves, with a message
naming its `policy.star` spelling. The
[configuration reference](/docs/configuration-and-files#retired-keys)
lists every key. The common ones:

| `policy.toml` | `policy.star` |
| --- | --- |
| `[approvals] min_lgtms = 2` | `lgtms(2)` |
| `[[approvals.rules]]` with `paths = ["billing/**"]`, `owner_lgtm = true` | `if r.touches("billing/**"): reqs.append(lgtms(1, by = OWNERS, reason = "billing"))` |
| `[approvals] require_requested_reviewers = true` | `reviewers()` |
| `[approvals] owners_bypass = false` | `OWNERS_BYPASS = False` |
| `cla = "CLA.md"` | `if r.is_lane: reqs.append(signed("CLA.md"))` |
| `[checks] required = ["build", "lint"]` | `check("build")`, `check("lint")` |
| `[checks] dispatch = "ci.yml"` | A GitHub Actions builder for `ci.yml`, and `check(name, by = "...")` |
| `[ci] tags = ["v*"]` | `push(p)` returning checks when `p.kind == "tag"` |
| `[landing] on_red = "revert"` | `check(name, on_fail = "revert")` in `push(p)` for `p.kind == "base"` |

Make the move in one review that adds `policy.star` and removes the
retired keys, and run `gs policy check` first. `policy.toml` keeps
`[prune]`, `[mirror]`, `[issues]` and `[vouch]`.

## A complete example

GitStack's own repo lands with a policy like this one: three required
checks, the CLA for lanes, two rules about the database that a CI run
would catch too late, and a revert when a land breaks the build. Its
maintainers are owners, so the database rules warn them and block
contributors' lanes.

```starlark
def is_migration(path):
    return "/migrations/" in path and path.endswith(".sql")

def is_query(path):
    return path.startswith("internal/server/db/queries/") and path.endswith(".sql")

def ascii_only(line):
    return len(line) == len(list(line.codepoints()))

def guard(r, message, path, detail):
    if r.is_lane:
        return block(message, path = path, detail = detail)
    return warn(message, path = path, detail = detail)

def landed_migrations_changed(r):
    paths = set()
    for f in r.stack_files:
        if f.status in ("modified", "deleted") and is_migration(f.path):
            paths.add(f.path)
        elif f.status == "renamed" and is_migration(f.old_path):
            paths.add(f.old_path)
    return paths

def review(r):
    reqs = [check("build-and-test"), check("integration"), check("lint")]

    if r.is_lane:
        reqs.append(signed("CLA.md"))

    landed = landed_migrations_changed(r)
    for f in r.files:
        path = f.old_path or f.path
        if f.status != "added" and path in landed:
            reqs.append(guard(r, "Migration changed", path, "Migrations are append-only: add a new one instead."))
        if is_query(f.path) and not all([ascii_only(l) for l in f.diff().added_lines]):
            reqs.append(guard(r, "Query file not ASCII", f.path, "sqlc counts comment offsets in bytes, so multibyte text breaks its generated code."))

    return reqs

def push(p):
    if p.kind == "base":
        return [check("build-and-test", on_fail = "revert"), check("integration", on_fail = "revert"), check("lint", on_fail = "revert")]
    return []
```

Next: the [policy.star reference](/docs/policy-star) lists everything the
script can read and return.
