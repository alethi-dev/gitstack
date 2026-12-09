---
title: policy.star reference
description: Everything a .gitstack/policy.star script can read and return: review(r), always(r) and push(p), checks and their results, requirements, groups, limits and error messages.
section: reference
order: 17
date: 2026-12-05
tags: [policy, approvals, checks, reference]
slug: policy-star
---

# policy.star reference

`.gitstack/policy.star` decides what runs and what gates in a repository:
what each review needs before it can land, which checks run on it, and
which checks run on every other ref update. This page lists everything the
script can read and return. To learn by example, start with
[Writing a landing policy](/docs/writing-a-landing-policy).

## The file

The script is a [Starlark](https://github.com/bazelbuild/starlark) file at
`.gitstack/policy.star` that defines up to three functions:

| Function | Called for | Returns |
| --- | --- | --- |
| `review(r)` | Each open review | What the review needs: LGTMs, checks, blocks, warnings. |
| `always(r)` | Each open review | Requirements no check result can reach. |
| `push(p)` | Every other ref update: the default branch after a land, tags, other branches | The checks to run on it. |

It must define `review(r)` or `always(r)`. `push(p)` is optional. A review
needs what `always(r)` returns plus what `review(r)` returns.

- **Read from the base branch.** The landed version is the one that
  counts. A review that changes the script is judged by the old one, and
  its own script's extra checks run as [advisory](#advisory-checks).
- **Owner-controlled.** A review that changes it needs an LGTM from a repo
  owner other than its author. A repo's only owner may land their own
  change without one (see [Owner bypass](#owner-bypass)).
- **The only gate.** Approvals, checks and the CLA live here.
  `policy.toml` keeps only `[prune]`, `[mirror]`, `[issues]` and
  `[vouch]`, and its old gate keys make the policy invalid (see
  [Configuration](/docs/configuration-and-files#retired-keys)).
- **Run when a ref moves.** GitStack runs the script for every affected
  review after each push, and again once when a check result or a
  dismissal it can read arrives. LGTMs never run it again: they only
  re-judge.

A repository without the file gets the defaults: no LGTM, no checks, and
owners may land.

## The language

Starlark as [go.starlark.net](https://github.com/google/starlark-go) runs
it, with `set()` added:

- No `while`, no recursion, and no `load()`.
- No `if` or `for` at the top level. Top-level code runs once, when the
  file loads, and may only define values: constants, groups and helper
  functions.
- No global reassignment.
- No file system, network, clock or randomness.

Each function returns a list or tuple, or `None` for nothing.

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
| `r.checks` | checks | The review's per-review check results, by name (see [r.checks](#rchecks)). Not in `always(r)`. |

### Authors

| Field | Type | Meaning |
| --- | --- | --- |
| `handle` | string | Their GitStack handle; `""` for an unknown account. |
| `agent` | bool | They acted with an agent token: pushed one of the review's content patchsets, pushed the ref (`p.pusher`), or dismissed the finding (`f.dismissed_by`). |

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

`diff()` works only on files in `r.files` and `p.files`. A review's diffs
together may be up to 1 MiB; past that, every `diff()` call fails. The
script can't read whole files: rules that need them belong in a check.

### Globs

The glob helpers use the same globs as path rules: `*` and `?` match within
one path segment, `[...]` matches one character from a set, and `**` as a
whole segment matches any number of directories. `src/**/*.go` matches
`src/a.go` and `src/x/y/b.go`. A malformed glob fails the script.

### r.checks

`r.checks` holds the results of the per-review checks
(`check(..., per = "review")`) the review's last run of `review(r)` asked
for. `r.checks["triage"]` reads a result; a name with no result reads as
`state = "none"`, so a script can ask for a check and read it in the same
run. `name in r.checks` and `r.checks.get(name, default)` also work, and
`for name in r.checks` lists the names that have a result.

| Field | Type | Meaning |
| --- | --- | --- |
| `state` | string | Where the check is, from the states table. |
| `outcome` | string | `"pass"`, `"fail"` or `"skipped"` once `state` is `"done"`; `""` before. |
| `labels` | list of string | The labels the builder reported, among those the check declared. |
| `findings` | list of finding | What the check found, from the findings table. |
| `summary` | string | One line about the result. |
| `url` | string | A link to the run. |

| `state` | Means |
| --- | --- |
| `none` | Not requested yet: the review is a draft, or the check is new. |
| `requested` | GitStack sent the request; the builder hasn't reported. |
| `running` | The builder reported it running. |
| `done` | The builder reported an outcome. |
| `error` | The builder reported an error, or reported nothing within its timeout. |
| `cancelled` | The run stopped without an outcome. |

A finding has:

| Field | Type | Meaning |
| --- | --- | --- |
| `key` | string | The builder's stable id for the finding. |
| `severity` | string | `"high"`, `"medium"` or `"low"`. |
| `path` | string | The file, `""` for none. |
| `line` | int | The line, 0 for none. |
| `message` | string | The problem in a few words. |
| `detail` | string | The rest. |
| `dismissed` | bool | Someone dismissed it on this review. |
| `dismissed_by` | author or `None` | Who dismissed it: `.handle`, and `.agent` when they used an agent token. `None` when not dismissed. |
| `dismissed_as` | string | The dismissal's reason: `"false_positive"`, `"accepted_risk"` or `"fixed_elsewhere"`; `""` when not dismissed. |
| `dismissed_reason` | string | The text the person added, if any. |

A dismissal applies to the finding's key for as long as the review is
open, so the same finding on a later push comes back dismissed, unless the
flagged line's code changed. Any writer can dismiss; the script decides
whose dismissals count.

Batch checks aren't readable. Their result belongs to the commit at the
ready line, not to the review.

## always(r)

`always(r)` gets the same `r` as `review(r)`, without `r.checks`: reading
it fails with `r.checks is not available in always(r)`. Its requirements
are added to `review(r)`'s and tagged "always", so nothing a check reports
can remove them. They are never provisional.

## push(p)

`push(p)` runs on every ref update that isn't a review: the default branch
after a land or a direct push, a new tag, and any other branch. It runs
the default branch's script. It returns only `check()`s, and never refuses
a push: who may push which refs is for permissions and `gs tag`.

| Field | Type | Meaning |
| --- | --- | --- |
| `p.ref` | string | The full ref: `refs/heads/main`, `refs/tags/v1.4.0`. |
| `p.kind` | string | `"base"` (the default branch), `"branch"` or `"tag"`. |
| `p.before` | string | The old commit; `""` for a new ref. |
| `p.sha` | string | The new commit. |
| `p.pusher` | author | The account that moved the ref: who pushed, or who landed. |
| `p.reviews` | list | For a land, the reviews it landed, lowest first, each with `id` and `author` (an author, as `r.author`). Empty for a direct push. |
| `p.commits` | list of commit | The update's commits, oldest first. |
| `p.files` | list of file | The files the update changes. `diff()` works as on reviews. |

```python
def review(r):
    return [check("build")]

def push(p):
    if p.kind != "base":
        return []
    reqs = [check("build", on_fail = "revert")]
    # Run the slow suite after a land that brings an agent's review.
    if any([rv.author.agent for rv in p.reviews]):
        reqs.append(check("e2e"))
    return reqs
```

A new branch's commits and files are counted from where it leaves the
default branch. A deleted ref, a stack's own branch, a lane and the
server's own moves (restacks, reverts) run nothing.

`check(name, on_fail = "revert")` on the default branch reverts the land
that turned it red: GitStack runs the failed jobs again once, and when
they fail again and the commit before the land passed, it reverts the
land and lands the revert. A land whose `push(p)` asked for no such check
is never reverted.

A `push(p)` that fails runs nothing, and the ref shows "policy broken"
instead of red or green, on the repository's home page, the dashboard and
`gs checks`. Auto-revert never fires on it.

## Requirements

Every requirement in the list must be met. Two of the same kind are both
checked, so `lgtms(1)` and `lgtms(2)` together need two.

| Builtin | Met when |
| --- | --- |
| `lgtms(n, by = WRITERS, reason = "", self = False)` | `n` LGTMs (0 to 10) from reviewers in every group of `by`, the review's authors excluded unless `self = True` lets them in (see [Self-approval](#self-approval)). |
| `reviewers(reason = "")` | Everyone requested on the review who can approve has LGTMed. |
| `any_of(req, ..., reason = "")` | Any one of the nested requirements is met. |
| `all_of(req, ..., reason = "")` | All of the nested requirements are met. |
| `check(name, by = "", per = "batch", labels = [], on_fail = "", reason = "")` | The check passes, as below. |
| `signed(path, reason = "")` | In a lane, its owner agreed to the file at `path` on the base branch, and every commit is authored with the lane owner's or a writer's email. Always met outside a lane. |
| `block(message, path = "", detail = "")` | Never: the review can't land. |
| `warn(message, path = "", detail = "")` | Always. It shows on the review page and in `gs stack`. |

- `by` on `lgtms()` is a group or a list of groups; a reviewer must be in
  all of them. `by = [OWNERS, HUMANS]` is an owner approving with a
  person's token.
- `self = True` needs `HUMANS` in `by`.
- `any_of()` and `all_of()` nest only `lgtms`, `reviewers`, `any_of` and
  `all_of`. `check`, `signed`, `block` and `warn` go at the top level.
- `signed()` can name only one file across a review's result.
- For `block()` and `warn()`, `message` names the problem in a few words
  ("Migration changed"), `path` is the file it's about, and `detail` says
  the rest. The review page shows the message and path on one line and the
  detail when the line is opened.

### check()

A `check()` that `review(r)`, `always(r)` or `push(p)` returns both
requires the check and asks a [builder](/docs/builders) to run it.

| Argument | Meaning |
| --- | --- |
| `name` | The check, as the builder reports it: a GitHub Actions job, a Buildkite step's key (the pipeline's slug for the whole build), or a webhook builder's check. |
| `by` | The builder's name in the repository's settings. Optional when the repository has exactly one builder. Only results from this builder count. |
| `per` | `"batch"` (the default): run once on the tip of the stack's ready line, and count for every ready review below it. `"review"`: run once per ready review, on its own range, readable in `r.checks`. |
| `labels` | The labels a per-review check may report, sent in the request. Any other label is dropped. Needs `per = "review"`. At most 20, of 1 to 40 bytes each. |
| `on_fail` | `"revert"`, in `push(p)` only: revert the land when the check fails on the default branch. |
| `reason` | Shown beside the check while it isn't met. |

A result counts only if it answers a request GitStack sent: from the
named builder, on the requested commit, for a check the request listed.
A skipped check counts as passing. A land needs every check any review in
it asks for, judged on the land's top commit. A `by` that names no
builder, or a check with no `by` in a repository with several builders,
can't be met, and the review's status is "Policy broken".

## Groups

| Group | Who |
| --- | --- |
| `WRITERS` | Everyone whose LGTM counts: the owner, owner and write collaborators, and org members. The default `by`. |
| `OWNERS` | The repo's owner, owner collaborators, and the owners and admins of the organization that owns it. |
| `HUMANS` | An LGTM given with a person's token. |
| `AGENTS` | An LGTM given with an agent token (`gs login --agent`). |
| `group("alice", "bob", name = "security")` | Those handles, among the people who can approve the review: a member who is a reader counts for no one. A handle with no account matches no one. |

`name` labels a group in messages; without it, its handles do. A group is
not a list: combine groups with `by = [...]`.

An agent's LGTM counts as its account's, so it meets `WRITERS` and
`AGENTS` but not `HUMANS`. An agent token can't approve a review its own
account wrote (`agent_own_review`), `self = True` or not, and can't approve
over or withdraw an LGTM its account gave with a person's token
(`person_lgtm`).

## Self-approval

A review an agent pushes with your agent token is yours: you are its
author, so your own LGTM doesn't count on it, and working alone you need
a second reviewer or the owner bypass to land it. `self = True` counts it
when the review is your agent's work:

- every patchset that changed the review's content was pushed with an
  agent token of yours, and
- you gave the LGTM with a person's token: the web, or `gs` logged in
  without `--agent`.

A content push of your own, with a person's token, ends it for that
review for good: from then on it needs someone else's LGTM. A server
rebase isn't a push of yours. Like every LGTM, yours must be on the
review's latest patchset, and a change to the review's content resets it.

```starlark
def review(r):
    # Your agent's work needs your LGTM or anyone else's; your own work
    # needs someone else's.
    return [lgtms(1, by = HUMANS, self = True)]
```

The review page lists such an LGTM as "dana (self, agent-written)", and
`gs stack` says `approved by dana (self, agent-written)` under the row,
so a later reader can see that no second person approved it.

## Owner bypass

`OWNERS_BYPASS` is a top-level constant. With `OWNERS_BYPASS = True`, or
when the script doesn't set it, a repo owner may land without meeting the script's
`lgtms()`, `reviewers()` and `block()` requirements, wherever they came
from, `always(r)` included, or the self-check of a review that changes
`policy.star`. `OWNERS_BYPASS = False` holds owners to the same rules as
everyone. A site admin may always land past them.

- `check()` and `signed()` still gate the land. An owner skips required
  checks only by asking to, with `gs submit --skip-checks`.
- The script's warnings still show. Its blocks don't: a `block()` an owner
  lands past is left off the review page and `gs stack` for them. For a
  rule owners should still see, return `warn()` outside lanes (see
  [Keep migrations append-only](/docs/writing-a-landing-policy#keep-migrations-append-only)).
- The bypass never gets past a script that fails, except an owner's land
  of its fix (see [Failures](#failures)).
- Automerge never uses it.

`OWNERS_BYPASS = False` still lets a repo's only owner land their own
change to `policy.star`, `policy.toml` or the `signed()` file without
another owner's LGTM, since no one else could give it. The rest of the
script still applies, and `gs stack` tells them
(`gs submit R3  (as the only owner, lands without another owner's LGTM)`).
The only owner's land never covers a contributor's lane or a pull request,
and automerge never lands this way.

```starlark
OWNERS_BYPASS = False  # owners need the same LGTMs as everyone

def review(r):
    return [lgtms(1)]
```

## Agent bypass

`AGENTS_BYPASS` is a top-level constant too. With `AGENTS_BYPASS = True`,
or when the script doesn't set it, an agent token lands past the rules and
skips required checks wherever its account may: an owner's agent under the
owner bypass, a site admin's always. `AGENTS_BYPASS = False` holds every
agent token to the script:

- an owner's or site admin's agent needs the same LGTMs as anyone's;
- the only owner's agent can't land their change to `policy.star`,
  `policy.toml` or the `signed()` file without another owner's LGTM;
- `gs submit --skip-checks` with an agent token is refused
  `agent_cannot_skip_checks`.

The person keeps all of these with their own token. Pair it with `self = True`
so an agent's work still lands once its person approves it:

```starlark
AGENTS_BYPASS = False  # agents land only what the policy approves

def review(r):
    return [lgtms(1, by = HUMANS, self = True)]
```

## Provisional verdicts

When `review(r)` reads a check that it asks for per review and that hasn't
finished (`state` is `none`, `requested` or `running`), the verdict is
provisional: the review's status
is "Waiting on triage", and the status popover lists the current needs under
"Needs now". `gs push` prints `waiting on triage`, and `gs push --wait`
waits for the result. When the result arrives, GitStack runs the script
once more and the verdict follows. A land that meets the current needs
still goes through.

`r.checks` holds only the checks the base branch's script asks for itself.
Reading any other name gives `state` `none` and never makes the verdict
provisional, since nothing can answer it.

## Advisory checks

A ready review that changes `policy.star` also runs the checks its own new
script asks for that the base branch's doesn't. They show as "from this
review's policy.star", in amber when they fail, and never gate. Only
writers' reviews get them: a contributor's lane or a pull request's review
gets none, since builders cost money and no owner has read the script yet.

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
| `owners_approval_required` | An `lgtms()` with `OWNERS` in `by`, or a review that changes `policy.star`, `policy.toml` or the `signed()` file, which needs an owner's LGTM unless the repo's only owner lands their own change. |
| `no_lgtm` | Any other `lgtms()`, `any_of()` or `all_of()`. |
| `reviewers_pending` | `reviewers()`. |

`check()` and `signed()` report through the checks and CLA gates, with
their own codes: `checks_missing`, `checks_pending` and `checks_failed`.

## Text from the script

Anyone who can push a review writes that review's own `policy.star`, and
any builder writes its findings, so GitStack cleans that text before
showing it anywhere:

- Control characters and text-direction controls become `�`; line breaks
  and tabs become spaces.
- Each message, path, detail, reason and error from the script is cut at
  300 characters.
- A review lists at most 20 needs and 20 warnings: past that, 19 of them
  and a line counting the rest.
- A result of more than 1,000 requirements, nested ones included, fails
  the script.

## Limits

| Limit | Value |
| --- | --- |
| Size of `policy.star` (and of `policy.toml`) | 256 KiB |
| Steps per run (loading the file, and each call of `review(r)`, `always(r)` or `push(p)`) | 10,000,000 |
| Memory | 1 GiB |
| Time | 3 seconds to load, and 3 seconds per review |
| Diffs per review or push | 1 MiB |
| `print()` output kept per run | 64 KiB |
| `n` in `lgtms(n)` | 0 to 10 |
| Requirements per result, nested ones included | 1,000 |
| Unfinished checks read per run | 1,000 |
| Reviews in `p.reviews` (a land of more lists its lowest 1,000) | 1,000 |
| Handles in one `group()` | 1,000 |
| Group handles per result, every requirement's groups counted | 10,000 |
| Text per result: messages, paths, details, reasons and handles | 256 KiB |
| Labels a `check()` declares | 20, of 1 to 40 bytes each |
| Checks in one request to a builder | 100 |

`always(r)` and `review(r)` share one step budget. The glob helpers,
`diff()` and reading `r.checks` count their own work against it. Going
over a limit fails the script, as below. A file over its size limit makes
the policy invalid.

A builder's results have limits of their own, refused by the checks API:

| Limit | Value |
| --- | --- |
| Updates of one result | 20 |
| Labels per result | 20, of up to 40 bytes |
| Findings per result | 100 |
| A finding's message | 300 bytes |
| A finding's detail | 4 KiB |
| A finding's key | 200 bytes |
| A result's summary | 300 characters |

The server runs each script in a separate process, and so does
`gs policy check`, so a script that runs out of memory or time fails on
its own. When the server has many reviews of a repo to judge at once, it
gives their evaluation 10 seconds; a review it doesn't reach in that time
shows as unavailable and is judged on the next request.

## Error messages

A failure names `.gitstack/policy.star:<line>:<col>` and one of these
messages, on the review page, in `gs stack`, in a refused `gs submit` and
in `gs policy check`:

| Message | Cause |
| --- | --- |
| `review(r) is not defined` | The file defines neither `review(r)` nor `always(r)`. |
| `review must take one parameter, review(r)` | A function with the wrong parameters; the same for `always(r)` and `push(p)`. |
| `review must be a function, got int` | The name is taken by something else. |
| `OWNERS_BYPASS must be True or False, got string` | `OWNERS_BYPASS = "false"`; the same for `AGENTS_BYPASS`. |
| `lgtms: self = True needs HUMANS in by` | `self = True` with a `by` that leaves out `HUMANS`. |
| `load is not supported in policy.star` | A `load()` statement. |
| `the file is over the limit of 256 KiB` | The file is too large. |
| `review(r) must return a list of requirements or None, got string` | A bad return value. |
| `review(r) returned string at index 1, want a requirement` | A list item that isn't a requirement. |
| `r.checks is not available in always(r)` | `always(r)` read `r.checks`. |
| `checks are named by strings, got int` | `r.checks[0]`. |
| `check: labels need per = "review"` | `labels` on a batch check. |
| `check: per is "commit", want "batch" or "review"` | A bad `per`. |
| `check: on_fail is "notify", want "revert" or none` | A bad `on_fail`. |
| `check: labels has 21 entries, over the limit of 20` | Too many labels. |
| `check: labels[0] is 41 bytes, over the limit of 40` | A label too long. |
| `review(r) returned check("e2e", on_fail = "revert") at index 0; on_fail is only for checks push(p) returns` | `on_fail` outside `push(p)`. |
| `push(p) returned lgtms at index 0; push(p) returns only checks` | A requirement other than `check()` from `push(p)`. |
| `push(p) returned check("lint", per = "review") at index 0; a push has no review, so its checks can't be per = "review"` | A per-review check from `push(p)`. |
| `diff() is only available on r.files` | `diff()` on a file of `r.stack_files`. |
| `the review's diff is over the 1 MiB policy.star cap` | `diff()` on a review whose diffs are too large. |
| `step budget exhausted (10000000 steps)` | A loop that does too much. |
| `the script ran past its time limit (3s)` | A run took too long. |
| `the script ran out of memory (limit 1024 MiB)` | A run used too much memory. |
| `review(r) returned 1001 requirements, over the limit of 1000` | Too many requirements; the same for handles and text. |

Starlark's own errors read as Starlark writes them, such as
`key "Ticket" not in dict`.

A land of a review whose checks no builder can run is refused with
`checks_missing` and one of these:

| Message | Cause |
| --- | --- |
| `policy broken: no builder named triage-bot` | `by = "triage-bot"` names no builder of the repository. |
| `policy broken: lint names no builder, and the repo has several` | `check("lint")` with no `by`, in a repository with more than one builder. |
| `policy broken: no builder` | The repository has no builder at all. |

## Failures

A script that doesn't compile, or that fails on a review, refuses every
land that includes that review with `policy_invalid`, naming
`.gitstack/policy.star:<line>:<col>` and the error. It starts no checks
for that review. That covers a syntax error, failing top-level code, a
runtime error, a bad return value, an exhausted step budget, diffs over
the cap, and running out of memory or time. It applies to everyone: the
owner bypass doesn't skip it, and automerge never lands past it.

The one way past a broken script is its fix: a repo owner's land whose
reviews change `.gitstack/policy.star` goes through under the default
rules, still held to the `check()` requirements of the reviews the script
did run on. A fix never lands through a lane or a pull request.

A review that changes `policy.star` is also run against its own new
version, even when the base branch has none yet. If that fails, the review
is blocked with `policy_blocked` and "this review's policy.star fails"
until its script is fixed.

A failing `push(p)` makes the ref "policy broken" and runs nothing (see
[push(p)](#pushp)). A review whose change can't be read is
`policy_unavailable`.

## gs policy check

```bash
gs policy check               # run the working tree's policy.star on this stack
gs policy check --agent       # as if an agent token pushed the reviews
gs policy check --push main   # run push(p) for a local branch or tag
gs policy check --json        # the same, as JSON
```

Runs the working tree's `policy.star`, not the base branch's, against each
review of the current stack, bottom-up, and any commits above the top
review. It prints what each review needs, blocks and warns on, tagging
`always(r)`'s requirements `(always)`, and what the script printed. Checks
read as `state = "none"`, so a script that reads one prints
`provisional: waits on triage`. With `--push`, it runs `push(p)` for that
branch or tag against its remote counterpart, as a direct push (so
`p.reviews` is empty), and prints the checks it would run.

It judges nothing (LGTMs and check results live on the server), needs no
server, and exits 1 when the script fails to compile or fails on any
review. It runs the script under the server's limits, in a child process
of its own, so a `policy.star` from someone else's branch can't take over
your machine either.
