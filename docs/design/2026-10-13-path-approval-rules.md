# Per-path approval rules

Reopens one scope call from #296: per-path rules were left out of the
first `.gitstack/policy.toml`. This adds them to `[approvals]`.

## Problem

`[approvals] min_lgtms` is one number for the whole repo. A docs typo
and a change to the land gate need the same approvals. With agents
writing most changes, that number is either too high for the easy parts
(people approve without reading) or too low for the risky ones. A repo
should be able to say "docs and the changelog need no LGTM, the review
engine needs 2 and an owner", so human review goes where it matters.

## Syntax

```toml
[approvals]
min_lgtms = 1

[[approvals.rules]]
paths = ["docs/**", "marketing/content/changelog/**"]
min_lgtms = 0

[[approvals.rules]]
paths = ["internal/server/review/**"]
min_lgtms = 2
owner_lgtm = true
```

Each rule has:

- `paths`: one or more globs, required and non-empty.
- `min_lgtms`: 0 to 10, required. It replaces the top-level `min_lgtms`
  for the files the rule matches; it is not added to it.
- `owner_lgtm`: optional, default false. A matched file needs an LGTM
  from a repo owner other than the author.

Globs are repo-relative, with no leading `/`. `*`, `?` and `[...]` match
within one path segment (Go's `path.Match`); `**` as a whole segment
matches any number of segments, none included, so `docs/**` matches
`docs/a.md` and `docs/x/y.md`. A pattern with an empty segment
(`docs//x`, a trailing `/`), a leading `/`, or `**` inside a segment
(`a**b`) is malformed.

Validation follows the rest of the file: an unknown key, a missing or
empty `paths`, a missing or out-of-range `min_lgtms`, or a malformed glob
makes the policy invalid (`policy_invalid`).

## Matching

The files are the review's own slice: what its latest patchset changes
against its base, not the whole stack. A rename counts both the old and
the new path, so moving a file out of a guarded directory is still
guarded.

1. Each changed file takes the last rule with a glob that matches it
   (last match wins, as in CODEOWNERS). A file no rule matches takes the
   top-level `min_lgtms`.
2. The review needs the largest `min_lgtms` over its files.
3. It needs an owner's LGTM if any file's rule sets `owner_lgtm = true`.
4. A review with no changed files uses the top-level `min_lgtms`.

An owner's LGTM counts toward `min_lgtms` like any writer's, so "2 and an
owner" is met by one owner and one writer.

The verdict names the rule that set the requirement, by its first glob:
`needs 2 more LGTMs (0 of 2, internal/server/review/**)`, `needs an
owner's LGTM (internal/server/review/**)`. When the top-level number
decides, nothing is named.

## Failing closed

When the changed files can't be listed (a failed `git diff`), the review
gets the strictest rule in the file: the largest `min_lgtms` across the
top level and every rule, and an owner's LGTM if any rule asks for one.
The verdict says `changed files unknown`. This is the same stance as
today's owner-file check, where a failed diff counts as touching
`policy.toml`.

The files are only listed when the policy has rules, so a repo without
them does no extra git work.

## What does not change

- The policy is read from the base branch, as before.
- A change to an owner-controlled file (`policy.toml`, `checks.toml`)
  always needs an owner's LGTM, whatever the rules say.
- `owners_bypass` and the site-admin bypass skip the whole approval
  policy, rules included. Automerge never bypasses.
- `require_requested_reviewers` is unchanged and applies on top.
- Sticky LGTMs reset as before.
- Refusal codes stay `no_lgtm` and `owners_approval_required`; their
  details gain `lgtm_rule`, `owner_lgtm_rule` and
  `changed_files_unknown`.
- The repo settings form does not edit rules. It carries them over when
  it rewrites the file, like `[prune]` and `[mirror]`.
