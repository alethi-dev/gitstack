---
title: policy.star reference
description: Everything a .gitstack/policy.star script can read and return: the review, its files and commits, requirements, groups, limits, and what happens when it fails.
section: reference
order: 17
date: 2026-12-04
tags: [policy, approvals, checks, reference]
slug: policy-star
---

# policy.star reference

`.gitstack/policy.star` writes a repo's landing rules as code. This page
lists everything the script can read and return. To learn by example, start
with [Writing a landing policy](/docs/writing-a-landing-policy).

## The file

The script is a [Starlark](https://github.com/bazelbuild/starlark) file at
`.gitstack/policy.star` that defines one function, `review(r)`. GitStack
calls it for each open review and judges the requirements it returns
against the review's LGTMs and checks.

- **Read from the base branch.** The landed version is the one that
  counts. A review that changes the script is judged by the old one.
- **Owner-controlled.** A review that changes it needs an LGTM from a repo
  owner other than its author.
- **Replaces some of `policy.toml`.** While the script exists, it decides
  what `min_lgtms`, `[[approvals.rules]]`, `require_requested_reviewers`,
  `cla`, `[checks] required` and `checks.toml` decided. Setting any of them
  beside it makes the policy invalid. The rest of `policy.toml` still
  applies: `owners_bypass`, `[checks] enabled` and `dispatch`,
  `[landing]`, `[mirror]`, `[prune]`, `[vouch]`, `[ci]` and `[issues]`.
- **Cached by change.** The script sees the change and its authors, never
  LGTMs or checks, so its result is reused until the review's code
  changes. A new LGTM only re-judges.

A repo without the file behaves as before.

## The language

Starlark as [go.starlark.net](https://github.com/google/starlark-go) runs
it, with `set()` added:

- No `while`, no recursion, and no `load()`.
- No `if` or `for` at the top level. Top-level code runs once, when the
  file loads, and may only define values: constants, groups and helper
  functions.
- No global reassignment.
- No file system, network, clock or randomness.

`review(r)` returns a list or tuple of requirements, or `None` for none.

## review(r)

### The review

| Field | Type | Meaning |
| --- | --- | --- |
| `r.id` | string | The review's id, such as `"R12"`. |
| `r.title` | string | The review's title. |
| `r.description` | string | Always `""` for now. |
| `r.base` | string | The branch it lands into. |
| `r.branch` | string | Its own branch (`@alice/fix` for a lane). |
| `r.is_lane` | bool | The review is in a contributor's [lane](/docs/taking-contributions). |
| `r.agent` | bool | A patchset that changed content was pushed with an agent token. A server rebase doesn't count. |
| `r.author` | author | The review's author. |
| `r.authors` | list of author | Everyone the policy counts as an author: the author, a pull request's author accounts, and the authors of absorbed reviews. |
| `r.commits` | list of commit | The latest patchset's commits, oldest first. |
| `r.files` | list of file | The review's own slice: the files its own commits change, at its latest patchset. |
| `r.stack_files` | list of file | Everything from the base branch to the review's tip, for rules a stack could dodge by splitting. |
| `r.touches(glob, ...)` | bool | A file in `r.files` matches one of the globs, at its new or old path. |
| `r.adds(glob, ...)` | bool | An added file, or a rename's new path, matches. |
| `r.deletes(glob, ...)` | bool | A deleted file, or a rename's old path, matches. |
| `r.stack_touches(glob, ...)` | bool | As `touches`, over `r.stack_files`. |

### Authors

| Field | Type | Meaning |
| --- | --- | --- |
| `handle` | string | Their GitStack handle; `""` for an unknown account. |
| `agent` | bool | They pushed one of the review's content patchsets with an agent token. |

### Commits

| Field | Type | Meaning |
| --- | --- | --- |
| `sha` | string | The commit's id. |
| `subject` | string | The first line of its message. |
| `message` | string | The whole message. |
| `author_email` | string | The commit's author email, as written in the commit. |
| `trailers` | dict | Trailer key to a list of values: `c.trailers.get("Ticket")`. |

Trailer keys match as written: a commit's `ticket:` is not `"Ticket"`.
Commit authors, emails and trailers are text anyone can write. Use them for
bookkeeping, never to decide who approved.

### Files

| Field | Type | Meaning |
| --- | --- | --- |
| `path` | string | The path at the tip. |
| `old_path` | string | The path before a rename; `""` otherwise. |
| `status` | string | `"added"`, `"modified"`, `"deleted"` or `"renamed"`. |
| `added`, `removed` | int | Lines added and removed; 0 for a binary file. |
| `size` | int | Bytes at the tip; 0 when deleted. |
| `binary` | bool | Git treats the file as binary. |
| `diff()` | diff | The file's `added_lines` and `removed_lines`, lists of strings without the `+` or `-`. |

`diff()` works only on files in `r.files`. A review's diffs together may be
up to 1 MiB; past that, every `diff()` call fails. The script can't read
whole files: rules that need them belong in a CI check.

### Globs

The glob helpers use the same globs as path rules: `*` and `?` match within
one path segment, `[...]` matches one character from a set, and `**` as a
whole segment matches any number of directories. `src/**/*.go` matches
`src/a.go` and `src/x/y/b.go`. A malformed glob fails the script.

## Requirements

Every requirement in the list must be met. Two of the same kind are both
checked, so `lgtms(1)` and `lgtms(2)` together need two.

| Builtin | Met when |
| --- | --- |
| `lgtms(n, by = WRITERS, reason = "")` | `n` LGTMs (0 to 10) from reviewers in every group of `by`, the review's authors excluded. |
| `reviewers(reason = "")` | Everyone requested on the review who can approve has LGTMed. |
| `any_of(req, ..., reason = "")` | Any one of the nested requirements is met. |
| `all_of(req, ..., reason = "")` | All of the nested requirements are met. |
| `check(name, reason = "")` | The check passes on the commit being landed. |
| `signed(path, reason = "")` | In a lane, its owner agreed to the file at `path` on the base branch, and every commit is authored with the lane owner's or a writer's email. Always met outside a lane. |
| `block(message, path = "", detail = "")` | Never: the review can't land. |
| `warn(message, path = "", detail = "")` | Always. It shows on the review page and in `gs stack`. |

- `by` is a group or a list of groups; a reviewer must be in all of them.
  `by = [OWNERS, HUMANS]` is an owner approving with a person's token.
- `any_of()` and `all_of()` nest only `lgtms`, `reviewers`, `any_of` and
  `all_of`. `check`, `signed`, `block` and `warn` go at the top level.
- `check()` names a check as your CI reports it: a GitHub check run, or a
  connected service's check (a Buildkite pipeline reports one named after
  the pipeline, and `<pipeline>/<key>` for each keyed step). `kind:name`,
  such as `"buildkite:deploy"`, pins it to one kind of service. A land
  needs every check any review in it asks for, judged on the land's top
  commit, whether or not the repo runs CI on GitStack. `[checks] enabled`
  in `policy.toml`, when set, still turns the checks gate on or off. A
  skipped run counts as passing, and a run from a fork never meets a
  check.
- `signed()` can name only one file across a review's result.
- For `block()` and `warn()`, `message` names the problem in a few words
  ("Migration changed"), `path` is the file it's about, and `detail` says
  the rest. The review page shows the message and path on one line and the
  detail when the line is opened.

## Groups

| Group | Who |
| --- | --- |
| `WRITERS` | Everyone whose LGTM counts: the owner, owner and write collaborators, and org members. The default `by`. |
| `OWNERS` | The repo's owner and owner collaborators. |
| `HUMANS` | An LGTM given with a person's token. |
| `AGENTS` | An LGTM given with an agent token (`gs login --agent`). |
| `group("alice", "bob", name = "security")` | Those handles, among the people who can approve the review: a member who is a reader counts for no one. A handle with no account matches no one. |

`name` labels a group in messages; without it, its handles do. A group is
not a list: combine groups with `by = [...]`.

An agent's LGTM counts as its account's, so it meets `WRITERS` and
`AGENTS` but not `HUMANS`. An agent token of the author's own account never
approves the author's review.

## How unmet requirements read

Each unmet requirement is worded from its kind and the names of its
groups other than `WRITERS`, in brackets. A `reason` takes the place of
the group names, and on `any_of()` and `all_of()` it leads the line
instead:

| Requirement | Reads |
| --- | --- |
| `lgtms(1)` | `needs an LGTM` |
| `lgtms(1, by = HUMANS)` | `needs an LGTM (humans)` |
| `lgtms(2)`, with one LGTM | `needs 1 more LGTM (1 of 2)` |
| `lgtms(1, by = OWNERS)` | `needs an owner's LGTM` |
| `lgtms(2, by = OWNERS, reason = "billing")`, with one | `needs 1 more owner LGTM (1 of 2, billing)` |
| `reviewers()` | `waiting on dana` |
| `any_of(lgtms(1, by = SECURITY), lgtms(2), reason = "auth")` | `auth: needs an LGTM (security) or needs 2 more LGTMs (0 of 2)` |
| `block("Migration changed", path = "db/m/0001.sql")` | `Migration changed: db/m/0001.sql` |

`all_of()` joins its unmet parts with ` and `. A refusal lists every unmet
requirement, joined by `; `, except a plain `lgtms(n)` (no `by`, no
`reason`) that another unmet LGTM need covers: one for at least `n` LGTMs
from a narrower group, or an owner's LGTM when `n` is 1. Any LGTM that
meets that need meets the plain one, so only the narrower one is listed.

The verdict's code is the first unmet requirement's, in this order:

| Code | From |
| --- | --- |
| `policy_blocked` | A `block()`, or a review whose own `policy.star` fails (see [Failures](#failures)). |
| `owners_approval_required` | An `lgtms()` with `OWNERS` in `by`, or a review that changes `policy.star`, `policy.toml`, `checks.toml` or the `signed()` file, which always needs an owner's LGTM. |
| `no_lgtm` | Any other `lgtms()`, `any_of()` or `all_of()`. |
| `reviewers_pending` | `reviewers()`. |

`check()` and `signed()` report through the checks and CLA gates, with
their own codes.

## Text from the script

Anyone who can push a review writes that review's own `policy.star`, so
GitStack cleans what a script returns before showing it anywhere:

- Control characters and text-direction controls become `�`; line breaks
  and tabs become spaces.
- Each message, path, detail, reason and error is cut at 300 characters.
- A review lists at most 20 needs and 20 warnings: past that, 19 of them
  and a line counting the rest.
- A result of more than 1,000 requirements, nested ones included, fails
  the script.

## Limits

| Limit | Value |
| --- | --- |
| Size of `policy.star` (and of `policy.toml` and `checks.toml`) | 256 KiB |
| Steps per run (loading the file, and each call of `review(r)`) | 10,000,000 |
| Memory | 1 GiB |
| Time | 3 seconds to load, and 3 seconds per review |
| Diffs per review | 1 MiB |
| `print()` output kept per run | 64 KiB |
| `n` in `lgtms(n)` | 0 to 10 |
| Requirements per result, nested ones included | 1,000 |
| Handles in one `group()` | 1,000 |
| Group handles per result, every requirement's groups counted | 10,000 |
| Text per result: messages, paths, details, reasons and handles | 256 KiB |

The glob helpers and `diff()` count their own work against the step
budget. Going over a limit fails the script, as below. A file over its
size limit makes the policy invalid.

The server runs each script in a separate process, and so does
`gs policy check`, so a script that runs out of memory or time fails on
its own. When the server has many reviews of a repo to judge at once, it
gives their evaluation 10 seconds; a review it doesn't reach in that time
shows as unavailable and is judged on the next request.

## Failures

A script that doesn't compile, or that fails on a review, refuses every
land that includes that review with `policy_invalid`, naming
`.gitstack/policy.star:<line>:<col>` and the error. That covers a syntax
error, failing top-level code, a runtime error, a bad return value, an
exhausted step budget, diffs over the cap, and running out of memory or
time. It applies to everyone: the owner bypass doesn't skip it, and
automerge never lands past it.

The one way past a broken script is its fix: a repo owner's land whose
reviews change `.gitstack/policy.star` goes through under the default
rules, still held to the `check()` requirements of the reviews the script
did run on. A fix never lands through a lane or a pull request.

A review that changes `policy.star` is also run against its own new
version, even when the base branch has none yet. If that fails, the review
is blocked with `policy_blocked` and "this review's policy.star fails"
until its script is fixed.

A review whose change can't be read is `policy_unavailable`.

## Owner bypass

With `owners_bypass = true` in `policy.toml` (the default), a repo owner
may land without meeting the script's `lgtms()`, `reviewers()` and
`block()` requirements, or the self-check of a review that changes
`policy.star`. A site admin may too, even with `owners_bypass = false`.

- `check()` and `signed()` still gate the land. An owner skips required
  checks only by asking to, with `gs submit --skip-checks`.
- The script's warnings still show.
- The bypass never gets past a script that fails, except an owner's land
  of its fix (see [Failures](#failures)).
- Automerge never uses it.

## gs policy check

```bash
gs policy check           # run the working tree's policy.star on this stack
gs policy check --agent   # as if an agent token pushed the reviews
gs policy check --json    # the same, as JSON
```

Runs the working tree's `policy.star`, not the base branch's, against each
review of the current stack, bottom-up, and any commits above the top
review. It prints what each review needs, blocks and warns on, and what the
script printed. It judges nothing (LGTMs and checks live on the server),
needs no server, and exits 1 when the script fails to compile or fails on
any review. It runs the script under the server's limits, in a child
process of its own, so a `policy.star` from someone else's branch can't
take over your machine either.
