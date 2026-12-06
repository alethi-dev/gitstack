---
title: Writing a landing policy
description: Write a repo's landing rules as code in .gitstack/policy.star, try them with gs policy check, and copy recipes for agents, owners, migrations, checks and more.
section: guides
date: 2026-12-04
tags: [policy, approvals, checks, agents]
slug: writing-a-landing-policy
---

# Writing a landing policy

A landing policy says what a review needs before it can land: how many
LGTMs and from whom, which checks must pass, and what is never allowed.
`.gitstack/policy.toml` covers the common cases with a few keys. When your
rules depend on what a review changes or who wrote it ("an agent's change
needs a person's LGTM", "a migration that already ran must not change"),
write them as code in `.gitstack/policy.star`.

This guide builds a policy step by step and ends with recipes to copy.
Every builtin, field and limit is in the
[policy.star reference](/docs/policy-star).

## How a policy works

`.gitstack/policy.star` is a [Starlark](https://github.com/bazelbuild/starlark)
file, a small Python-like language, with one function, `review(r)`.
GitStack calls it for each open review with what the review changes and
who wrote it, and the function returns a list of requirements:

```starlark
def review(r):
    return [lgtms(1), check("build-and-test")]
```

GitStack then judges those requirements against the review's LGTMs and
check results. The script never sees LGTMs or checks itself, only the
change, so it runs again when the code changes, not when someone approves.

The verdict is the same everywhere: the review page's status button,
`gs stack`, the dashboard and `gs submit`, which refuses a land that falls
short and says what is missing.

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

`check("build-and-test")` names a check as your CI reports it: a GitHub
check run, or a connected service's check (a Buildkite pipeline reports one
named after the pipeline, and `<pipeline>/<key>` for each keyed step).

Commit it in a review like any other file:

```bash
gs add .gitstack/policy.star
gs commit -m "policy: landing rules as code" --review -t "policy: move the landing rules to policy.star"
```

Two things to know before you push:

- `policy.star` replaces some keys of `policy.toml`: `min_lgtms`, path
  rules, `require_requested_reviewers`, `cla` and `[checks] required`,
  and `checks.toml` with them. Remove them in the same review. A policy
  that sets one in both places is invalid, so no rule is silently
  ignored: until it's fixed, only a repo owner can land. See
  [Moving from policy.toml](#moving-from-policytoml).
- The script replaces `min_lgtms` outright. A policy with no `lgtms()`
  needs no LGTMs.
- `policy.star` is owner-controlled, like `policy.toml`. A review that
  changes it needs an LGTM from a repo owner other than its author.

## Try it before you push

`gs policy check` runs the working tree's `policy.star` against each
review of your current stack, so you see what each one would need before
anyone else does. It needs no server:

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

### Owners for sensitive paths

`r.touches` matches the review's files against globs, at their new or old
path. `OWNERS` is the repo's owners:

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

With one LGTM from outside security, the review reads `auth: needs an
LGTM (security) or needs 1 more LGTM (1 of 2)`. A group member's LGTM
counts only if they can approve the review (a writer, an owner or an org
member), the same as anyone's.

### Checks only where they matter

A check is required only when a review asks for it, so a slow suite can
run where it counts:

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
approve has LGTMed:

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

def review(r):
    reqs = [lgtms(1)]
    for f in r.files:
        if f.status != "added" and (is_migration(f.path) or is_migration(f.old_path)):
            reqs.append(block(
                "Migration changed",
                path = f.old_path or f.path,
                detail = "Migrations are append-only: add a new one instead.",
            ))
    return reqs
```

`f.status` is `"added"`, `"modified"`, `"deleted"` or `"renamed"`, so this
catches edits, deletes and renames of a migration that already exists.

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
to 1 MiB. Rules that need whole files, or more than that, belong in a CI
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
the reviews it fails on, a repo owner's too. A broken policy never lets
everything through. The review page shows "Landing policy broken" with the
file and line beside it, and opening the line shows the error and the line
of the script that failed, with a link to it. `gs policy check` prints the
same. This script fails on any commit without a `Ticket` trailer:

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
- A loop over every line of a large diff. Each run has a budget of ten
  million steps; check cheap things (`f.path`, `f.status`) first.

## Moving from policy.toml

Each `policy.toml` key that `policy.star` replaces has a one-line
equivalent:

| `policy.toml` | `policy.star` |
| --- | --- |
| `min_lgtms = 2` | `lgtms(2)` |
| `[[approvals.rules]]` with `paths = ["billing/**"]`, `owner_lgtm = true` | `if r.touches("billing/**"): reqs.append(lgtms(1, by = OWNERS, reason = "billing"))` |
| `require_requested_reviewers = true` | `reviewers()` |
| `cla = "CLA.md"` | `if r.is_lane: reqs.append(signed("CLA.md"))` |
| `[checks] required = ["build", "lint"]` | `check("build")`, `check("lint")` |

The rest of `policy.toml` stays where it is: `owners_bypass`,
`[checks] enabled` and `dispatch`, `[landing]`, `[mirror]`, `[prune]`,
`[vouch]`, `[ci]` and `[issues]`. Make the move in one review that adds
`policy.star` and removes the replaced keys, and run `gs policy check`
first: it should show the same needs the old keys gave.

## A complete example

GitStack's own repo lands with this policy: three required checks, the
CLA for lanes, and two rules about the database that a CI run would catch
too late.

```starlark
def is_migration(path):
    return "/migrations/" in path and path.endswith(".sql")

def is_query(path):
    return path.startswith("internal/server/db/queries/") and path.endswith(".sql")

def ascii_only(line):
    return len(line) == len(list(line.codepoints()))

def review(r):
    reqs = [check("build-and-test"), check("integration"), check("lint")]

    if r.is_lane:
        reqs.append(signed("CLA.md"))

    for f in r.files:
        if f.status != "added" and (is_migration(f.path) or is_migration(f.old_path)):
            reqs.append(block("Migration changed", path = f.old_path or f.path, detail = "Migrations are append-only: add a new one instead."))
        if is_query(f.path) and not all([ascii_only(l) for l in f.diff().added_lines]):
            reqs.append(block("Query file not ASCII", path = f.path, detail = "sqlc counts comment offsets in bytes, so multibyte text breaks its generated code."))

    if r.touches("internal/server/db/queries/*.sql"):
        new_migration = [f for f in r.stack_files if f.status == "added" and is_migration(f.path)]
        if not new_migration:
            reqs.append(warn("Queries changed, no new migration", detail = "No migration in this stack: check the schema already has what the queries need."))

    return reqs
```

Next: the [policy.star reference](/docs/policy-star) lists everything the
script can read and return.
