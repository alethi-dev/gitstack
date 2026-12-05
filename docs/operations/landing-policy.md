# Landing policy

A repository's landing rules live in `.gitstack/policy.toml` on its default
branch. The file has two landing tables: `[checks]` (required CI checks, see
[required-checks.md](required-checks.md)) and `[approvals]` (who has to approve
a review before it lands). A third, `[prune]`, names branches `gs repo prune`
never deletes, a fourth, `[mirror]`, names branches GitHub owns, a fifth,
`[landing]`, says what happens when a land turns the base branch red, and a
sixth, `[vouch]`, says who may push lane stacks and file issues (see below).

```toml
# .gitstack/policy.toml
[checks]
enabled = true
required = ["build-and-test", "lint"]

[approvals]
min_lgtms = 2                       # LGTMs from writers or owners other than the author
require_requested_reviewers = true  # every requested reviewer must approve
owners_bypass = false               # owners need the same approvals as everyone

[[approvals.rules]]                 # docs need no LGTM
paths = ["docs/**", "CHANGELOG.md"]
min_lgtms = 0

[[approvals.rules]]                 # the land gate needs 3 and an owner
paths = ["internal/server/review/**"]
min_lgtms = 3
owner_lgtm = true

[prune]
keep = ["staging", "release/*"]     # gs repo prune never deletes these

[mirror]
github_managed = ["production"]     # GitHub owns these; GitStack follows them

[landing]
on_red = "revert"                   # revert a land that breaks the base branch
```

With no `policy.toml` (and no `checks.toml`), a review needs no LGTM, owners
bypass, and no checks are required. A review that changes an owner-controlled
file still needs an owner's LGTM (see below). Both tables are optional; a
missing table or key takes its default. Before the default dropped to 0,
every repo needed one LGTM; set `min_lgtms = 1` to keep that rule.

A repo can instead write its approval and check rules as code, in
`.gitstack/policy.star` (next section).

## .gitstack/policy.star

`.gitstack/policy.star` is a Starlark file with one function, `review(r)`.
GitStack calls it with what a review changes and who wrote it, and it returns
what the review needs before it lands. GitStack then judges those
requirements against the LGTMs and check results it holds. The script never
sees LGTMs or checks, so its result depends only on the change and its
authors and is cached: a new LGTM or a page view only re-judges. The design
is `docs/design/2026-12-03-policy-star.md`; the public guide and reference
are `marketing/content/docs/10-writing-a-landing-policy.md` and
`17-policy-star.md` (keep them in step: `TestDocsExamplesRun` runs their
examples); the engine is
`internal/policyscript`, the judge `internal/server/review/policy/script_*.go`.

```python
# .gitstack/policy.star
SECURITY = group("alice", "bob", name = "security")

def review(r):
    reqs = [lgtms(1)]
    if r.agent:
        reqs.append(lgtms(1, by = HUMANS, reason = "agent change"))
    if r.touches("internal/server/review/**"):
        reqs.append(lgtms(2, by = OWNERS, reason = "review engine"))
    if r.touches("internal/auth/**"):
        reqs.append(any_of(lgtms(2), lgtms(1, by = SECURITY), reason = "auth"))
    if r.touches("**/queries/*.sql") and not r.adds("**/migrations/*.sql"):
        reqs.append(block("Schema queries changed without a migration"))
    for f in r.files:
        if any(["TODO" in l for l in f.diff().added_lines]):
            reqs.append(warn("TODO added", path = f.path))
    reqs.append(check("build-and-test"))
    if r.is_lane:
        reqs.append(signed("CLA.md"))
    return reqs
```

**What it replaces.** It is read from the review's base branch, like
`policy.toml`. While it exists, `[approvals]` keeps only `owners_bypass`, and
`min_lgtms`, `[[approvals.rules]]`, `require_requested_reviewers`, `cla`,
`[checks] required` and `checks.toml` move into the script. Setting one of
them beside the script makes the policy invalid ("... set beside
.gitstack/policy.star, which replaces it; move it into policy.star"), so no
rule is silently ignored. Everything else stays in `policy.toml`:
`owners_bypass`, `[checks] enabled` and `dispatch`, `[prune]`, `[mirror]`,
`[landing]`, `[ci]`, `[issues]` and `[vouch]`. A repo without `policy.star`
behaves as before.

**The language.** Starlark as `go.starlark.net` runs it, plus `set()`: no
`while`, no recursion, no `if` or `for` at the top level, no global
reassignment, and no `load`. Top-level code runs once when the file loads and
may only define values (groups, helpers, constants). The script has no file
system, network, clock or randomness. Each run (the top level, and each call
of `review(r)`) has a budget of 10,000,000 steps; the glob helpers and
`diff()` charge for their own work. `print()` output is kept (64 KiB) and
shown by `gs policy check`. `review(r)` returns a list (or tuple) of
requirements, or `None` for none.

### Input

| Field | Type | Meaning |
| --- | --- | --- |
| `r.id` | string | `"R12"` |
| `r.title` | string | the review's title |
| `r.description` | string | always `""` for now (the review record does not carry the stack description) |
| `r.base`, `r.branch` | string | the branch it lands into, and its own branch (`@alice/fix` for a lane) |
| `r.is_lane` | bool | the review is in a contributor's lane |
| `r.agent` | bool | a patchset that wrote content was pushed with an agent token (a server rebase or an abandon's absorb does not count) |
| `r.author` | author | the review's author |
| `r.authors` | list of author | everyone the policy counts as its author: the author, a pull request's author accounts, and the authors of absorbed reviews |
| `r.commits` | list of commit | the latest patchset's commits, oldest first |
| `r.files` | list of file | the review's own slice: its latest patchset against its base |
| `r.stack_files` | list of file | everything from the base branch to the review's tip, for rules a stack could dodge by splitting |
| `r.touches(glob, ...)` | bool | a file in `r.files` matches at its new or old path |
| `r.adds(glob, ...)` | bool | an added file, or a rename's new path, matches |
| `r.deletes(glob, ...)` | bool | a deleted file, or a rename's old path, matches |
| `r.stack_touches(glob, ...)` | bool | as `touches`, over `r.stack_files` |

An **author** has `handle` (`""` for an unknown account) and `agent` (they
pushed one of the review's content patchsets with an agent token). A
**commit** has `sha`, `subject`, `message`, `author_email` and `trailers` (a
dict from trailer key to a list of values, keys sorted). Trailers are plain
text, never identity. A **file** has `path`, `old_path` (`""` unless
renamed), `status` (`"added"`, `"modified"`, `"deleted"`, `"renamed"`),
`added` and `removed` (line counts, 0 for binary), `size` (bytes at the tip,
0 when deleted), `binary`, and `diff()`, which returns `added_lines` and
`removed_lines` (lists of strings, without the `+`/`-`). `diff()` works only
on `r.files`. The diffs of one review's slice together may not exceed 1 MiB;
over that, every `diff()` call is an error. Full file contents are not
available: rules that need them are CI checks.

Globs are the path-rule globs above (`*`, `?`, `[...]` within a segment,
`**` as a whole segment); a malformed glob is an error.

### Requirements

| Builtin | Code when unmet | Met when |
| --- | --- | --- |
| `lgtms(n, by = WRITERS, reason = "")` | `no_lgtm`, or `owners_approval_required` when `by` includes `OWNERS` | `n` (0 to 10) active LGTMs from approvers in `by`, authors excluded. `by` is a group or a list of groups, all of which a reviewer must be in: `[OWNERS, HUMANS]` is a human owner. |
| `reviewers(reason = "")` | `reviewers_pending` | every requested reviewer who can approve has LGTMed (`require_requested_reviewers`) |
| `any_of(req, ..., reason = "")`, `all_of(req, ..., reason = "")` | `no_lgtm` | any / all of the nested requirements. They nest only `lgtms`, `reviewers`, `any_of` and `all_of`. |
| `check(name, reason = "")` | the checks gate's codes | the check is green on the land batch's top tip |
| `signed(path, reason = "")` | the CLA gate's codes | in a lane, the lane's owner agreed to the file at `path` (repo-relative) on the base branch, and its commits are authored by them, as `cla` below. On an owner branch, always. |
| `block(message, path = "", detail = "")` | `policy_blocked` | never: the review can't land. `message` names the problem in a few words ("Migration edited"), `path` is the file it is about, `detail` says the rest; the review page lists the message and path on one line and shows the detail when the line is opened |
| `warn(message, path = "", detail = "")` | none | always; shown as `block` shows it, on the review page and in `gs stack` |

Every top-level requirement must be met; two of the same kind are both
checked, so `lgtms(1)` and `lgtms(2)` together need two. `check`, `signed`,
`block` and `warn` are top level only. A `signed()` result naming two
different files is invalid: a lane agrees to one file.

**Groups.** `WRITERS` is everyone whose LGTM the approval policy counts (the
owner, owner and write collaborators, org members). `OWNERS` is the repo
owner and owner collaborators. `HUMANS` is an LGTM given with a token that is
not an agent's; `AGENTS` one given with an agent token. `group("alice", "bob",
name = "security")` is those handles; a handle with no account matches no
one, and `name` labels the group in messages (without it, its handles do). A
group is not a list: combine groups with `by = [...]`.

**Agent tokens.** `gs login --agent` mints an agent token (the token page
marks it Agent). Every op written with it is stamped `client_kind = "agent"`
by the server, and each patchset records whether an agent pushed it. An
agent's LGTM counts as its account's, so it meets `WRITERS` and `AGENTS` but
not `HUMANS`, and an agent token of the author's own account never approves
the author's review. `mage sandbox agent <handle>` mints one in the sandbox.

**Verdicts.** Unmet requirements are ordered by code, `policy_blocked`,
`owners_approval_required`, `no_lgtm`, `reviewers_pending`, and the first is
the verdict's code; the refusal message lists them all, joined by `; `. Each
is phrased from its label, the `reason`, else the names of its groups other
than `WRITERS` (and `OWNERS`, for an owner's LGTM):

- `lgtms(1)`: `needs an LGTM`; `lgtms(1, by = HUMANS)`: `needs an LGTM
  (humans)`; `lgtms(2)` with one: `needs 1 more LGTM (1 of 2)`.
- `lgtms(1, by = OWNERS)`: `needs an owner's LGTM`; `lgtms(2, by = OWNERS,
  reason = "review engine")` with one: `needs 1 more owner LGTM (1 of 2,
  review engine)`.
- `reviewers()`: `waiting on dev2`.
- `any_of(...)`: the unmet choices joined by ` or `, `all_of(...)` by
  ` and `, after `reason: ` when it has one: `auth: needs 2 more LGTMs (1 of
  3) or needs an LGTM (security)`.
- `block(message, path = p)`: the message, then `: ` and the path when it has one.

The land gate, automerge, the review page, the dashboard, the stacks page,
the repo home and `gs stack` all show the same verdict. `check(...)` names
replace `[checks] required`: a land needs the union of the names its batch's
reviews ask for on the batch's top tip, and a review's page lists the union
over it and the open reviews below it. A check the script names is enforced
whether or not the repo has CI. `[checks] enabled`, when set, still turns the
gate on or off; unset, the gate is on when some review asks for a check.
`dispatch` keeps starting CI.

**Stays outside the script.** An owner's LGTM to change `policy.star`,
`policy.toml`, `checks.toml` or the `signed()` file (and, from a lane,
`.github/**` and the trust list); the owner and site-admin bypass, which
skips the script's judgement but still shows its warnings; automerge never
bypassing; vouch; and lane CI approval.

**Fails closed.** A script that does not compile (a syntax error, or
top-level code that fails) or that fails on a review (a runtime error, an
exhausted step budget, a diff over the cap, a bad return value, running out
of memory or time) refuses any land that includes that review with
`policy_invalid`, naming `.gitstack/policy.star:<line>:<col>` and the error,
for everyone: the owner bypass does not skip it, since the land's required
checks and CLA come from the script's result. The one way past it is the
fix: a repo owner's or site admin's land whose reviews change
`.gitstack/policy.star` proceeds under the default rules, held to the
`check()` requirements of the reviews whose script ran. A fix never lands
through a contributor's lane or a pull request's review, whose `signed()`
the failing script would have named, and automerge never lands past a
failing script. A review whose change can't be read is `policy_unavailable`,
as is every review when the server can't start a script's process.

**Limits.** The server never runs a script in its own memory: each
evaluation runs in a child process (`gitstack-server policy-eval`) with an
empty environment, capped at 1 GiB of memory beyond what it starts with and
killed after 3 seconds of compiling or of one review's run. A script that
runs out of memory reads ".gitstack/policy.star: the script ran out of
memory", one that runs long "the script ran past its time limit"; both fail
closed as above. The memory cap is the kernel's address-space limit on
Linux; on macOS, which does not enforce it, the child watches its own memory
and exits past the cap, and a single huge allocation that the runtime zeroes
in one step (`[None] * 1000000000`) is stopped by the time limit instead. At
most 4 evaluations run at once per server process; results are memoized by
script and input, so a page view of a judged review starts nothing, and a
page that judges many reviews of one repo runs them in one process.

What a script can make the server hold is bounded before any of it is
read or decoded:

- **The file.** Config reads (`gitfile.ReadAt`) stream `git cat-file` and
  stop at a body over 1 MiB, keeping its first MiB and a byte so the
  caller sees it is over; a few MiB of pack can carry a file of GiBs, and
  anyone who can push a review chooses its tip. A `policy.star`,
  `policy.toml` or `checks.toml` over 256 KiB makes the policy invalid
  (`MaxConfigBytes`), and a script over it is a compile error that never
  reaches a child (`policyscript.MaxScriptBytes`).
- **The result.** The child checks a result before encoding it: 1,000
  requirements, 1,000 handles per `group()`, 10,000 handles and 256 KiB
  of words per result, and a 1 MiB frame. Many small strings cost far
  more decoded than encoded, so the bound is the child's, with `tidy`
  checking again in the server. A memo entry may take a sixteenth of its
  memo at most, and its size counts every word, nested ones included.
- **The slot.** One `Evaluate` call has a 10-second budget
  (`DefaultBudget`) across every child it starts, so one repo's script
  holds one of the 4 slots that long at most; inputs it doesn't reach fail
  with `ErrUnavailable` (never memoized, judged `policy_unavailable`) and
  run on the next request. A compile waits 30 seconds at most for a slot
  (`compileWait`), then reads as unavailable.
- **The child's lifetime.** On Linux the child gets `Pdeathsig: SIGKILL`,
  so a crashed server leaves no evaluation running.

`gs policy check` runs the script the same way, in a child of the gs
binary (`gs __policy-eval`, before any of gs's own start-up): a
`policy.star` in a clone may be someone else's.

**The self-check.** A review that changes `policy.star` also runs its own
version of the file against itself, even when the base has none yet. If that
fails, the review is blocked: `policy_blocked`, "this review's policy.star
fails: <error>", with `required_action` "fix the review's
.gitstack/policy.star". A broken script needs the owner bypass even to land.

**Trying it locally.** `gs policy check` runs the working tree's
`policy.star` (not the base branch's, so an edit can be tried before it is
pushed) against each review of the current stack, bottom-up, and the
uncovered commits above it, building the change facts from the local clone.
It prints what each review needs, blocks and warns on, and what the script
printed; `--agent` evaluates as if an agent token pushed the reviews; `--json`
gives the same as JSON. It judges nothing (LGTMs and checks live on the
server), needs no server, and exits 1 when the script fails to compile or
fails on any review.

## Where it is read from

The server reads the file from the base branch with one `git cat-file`, so
only the landed version counts. The policy that applies to a land is always
the one already on the base branch, never the one in the review being landed:
a review that raises `min_lgtms` is itself judged by the old rule.

`policy.toml` is owner-controlled, like `checks.toml`. A
review that changes it needs an LGTM from a repo owner other than its author,
and only owners can give that LGTM. With `owners_bypass = true` an owner can
still land such a review without one, as they always could. When no other
owner could approve it, `gs stack` suggests that land to them
(`next: gs submit R3  (as owner, lands without the approval)`), and the review
page offers it as Land as owner.

On a repo mirrored to GitHub, the default branch never takes a commit made on
GitHub that changes `policy.toml` or `checks.toml`: the webhook
sync, the 15-minute reconcile, and `gs repo pull-github` hold the branch and
report it `held-owner-files`. After checking the change on GitHub, a repo
owner takes it with `gs repo pull-github --accept-owner-files`, which is
audited.

## [approvals]

| Key | Type | Default | Meaning |
| --- | --- | --- | --- |
| `min_lgtms` | integer 0 to 10 | `0` | Active LGTMs a review needs from writers or owners other than its author. `0` lets a writer land their own review with no LGTM. |
| `require_requested_reviewers` | bool | `false` | Every requested reviewer (`gs review reviewers --add`) who can approve must hold an active LGTM. |
| `owners_bypass` | bool | `true` | A repo owner may land without meeting the rest of the policy. |

### Path rules

`[[approvals.rules]]` entries set the approvals for the files they match,
so human review goes to the risky parts of a repo and the easy parts can
land with less.

| Key | Type | Default | Meaning |
| --- | --- | --- | --- |
| `paths` | array of globs | required | The files the rule covers. At least one. |
| `min_lgtms` | integer 0 to 10 | required | LGTMs a review changing a matched file needs. It replaces the top-level `min_lgtms` for those files; it is not added to it. |
| `owner_lgtm` | bool | `false` | A review changing a matched file also needs an LGTM from a repo owner other than its author. |

How a review's requirement is worked out:

- The files are the review's own slice: what its latest patchset changes
  against its base, not the whole stack. A rename counts both the old and the
  new path, so moving a file out of a guarded directory is still guarded.
- Each file takes the last rule with a glob that matches it, as in
  CODEOWNERS. A file no rule matches takes the top-level `min_lgtms`.
- The review needs the largest `min_lgtms` of its files, and an owner's LGTM
  if any file's rule sets `owner_lgtm`. A review that changes no files takes
  the top level.
- An owner's LGTM counts toward `min_lgtms` like any writer's, so
  `min_lgtms = 2` with `owner_lgtm = true` is met by one owner and one writer.
- If the server can't list the review's files (a git failure), the review is
  held to the strictest rule: the largest `min_lgtms` anywhere in the table,
  and an owner's LGTM if any rule asks for one. The verdict says `changed
  files unknown`.

Globs are repo-relative, with no leading `/`. `*`, `?` and `[...]` match
within one path segment, as in Go's `path.Match`; `**` as a whole segment
matches any number of segments, none included. `docs/**` matches `docs/a.md`
and `docs/guide/b.md`; `*.md` matches only `README.md` at the root, while
`**/*.md` matches Markdown at any depth. A trailing `/`, an empty segment, or
`**` inside a segment (`a**b`) is malformed.

When a rule decides, the verdict names it by its first glob: `needs 1 more
LGTM (1 of 2, internal/server/review/**)`, `needs an owner's LGTM
(internal/server/review/**)`. The bypasses, requested reviewers, and the
owner LGTM for owner-controlled files apply as before, on top of the rules.

Rules the table does not change:

- Only an LGTM from a current writer or owner counts. A reader's LGTM, the
  author's own, and a withdrawn one never do. On a review synced from a
  GitHub pull request, or ejected from one, the author is whoever linked
  the GitHub account that wrote the PR (matched by GitHub user id, or by
  login without case where no id was recorded; never by handle), so their
  LGTM does not count either and they are skipped as a requested reviewer.
- The owners are the repo's recorded owner (whoever created or imported it)
  and its owner collaborators; the writers are its write collaborators and,
  on a repo in an organization, every member of the organization, whatever
  their org role, since membership alone grants write. A disabled account's
  LGTM never counts. Organization owners and admins manage the repo's
  settings but are not repo owners here: their LGTM is a writer's, it does
  not meet an owner LGTM, and they get no owner bypass.
- A requested reviewer counts toward `require_requested_reviewers` only while
  they resolve to a writer or owner of the repo. Readers, unknown handles, and
  the author are skipped, so they can never block a land forever. Reviewers
  are named by handle (`gs review reviewers R3 --add dana`) or ULID; both
  resolve, and `--remove` takes either spelling.
- LGTMs from requested reviewers are ordinary LGTMs: the sticky-LGTM reset on
  a revising push clears them like any other.
- A writer can land only their own reviews; an owner can land anyone's.
- Site admins always bypass the approval policy, even with
  `owners_bypass = false`, so a repository can't lock itself out.
- Automerge never gets the owner bypass. It lands only when every review meets
  `min_lgtms` (path rules included), the requested reviewers, and the owner
  LGTMs for policy files and `owner_lgtm` rules.
- With `owners_bypass = false`, an owner's change to an owner-controlled file
  still needs an LGTM from another owner.

## [checks]

The `[checks]` table has the keys and meaning of `.gitstack/checks.toml`
(`enabled`, `required`), plus `dispatch`. When `policy.toml` has no
`[checks]` table, `checks.toml` still applies. When both define checks,
`policy.toml` wins and the repo settings page says `checks.toml` is ignored.

| Key | Type | Default | Meaning |
| --- | --- | --- | --- |
| `dispatch` | workflow file name | `""` (off) | The GitHub Actions workflow GitStack starts on a review branch when the required checks have not run on its tip, like `"ci.yml"`. A bare `.yml` or `.yaml` file name in `.github/workflows`, with a `workflow_dispatch` trigger. |

With `dispatch` set, a review branch gets CI when GitStack asks for it rather
than on every push. A land whose batch boundary is the top of its stack and
has no required check reported at all starts the workflow on the branch and
is refused with `checks_started`; `gs submit` then waits for the checks and
lands once they pass. Automerge starts it the same way, and `gs checks run`
or the review page's Run checks button starts it on request. The same tip is
started at most once every 10 minutes. It needs a GitHub-linked repo whose
GitHub App has the Actions read and write permission, and GitHub's copy of
the branch must already be at the tip. A boundary below the top of its stack
still needs `gs review ci`. Pending and failing checks are refused as before.

An empty `[checks]` table (the header with no keys) counts as absent, so
`checks.toml` still applies. That keeps a half-finished migration from turning
a mirrored repository's required checks off.

## [prune]

| Key | Type | Default | Meaning |
| --- | --- | --- | --- |
| `keep` | array of globs | `[]` | Branches `gs repo prune` never deletes, on GitStack or GitHub. Globs use Go's `path.Match`, so `*` does not cross a `/`: `release/*` keeps `release/1.2` but not `release/1/hot`. |

The server applies the list to every prune, whoever runs it, on top of any
`--keep` globs the caller passes. Kept branches show in the plan as
`kept-policy`. The settings page's Landing policy form does not edit this
table, and carries it over unchanged when it rewrites the file.

An invalid `policy.toml` (a malformed glob counts) refuses the prune with
`policy_invalid`: the branches it means to keep are unknown, and a deleted
branch can't be restored.

## [mirror]

| Key | Type | Default | Meaning |
| --- | --- | --- | --- |
| `github_managed` | array of globs | `[]` | Branches GitHub owns, such as a deploy branch moved by a script that pushes to GitHub directly. Same glob rules as `[prune] keep`. Must not match the default branch. |

For a GitHub-managed branch:

- GitStack never pushes it to GitHub: not on a push, a land, a retry, or a
  resync. `gs repo resync-github` lists it as managed, and refuses
  `--force` for it until it is removed from the list.
- GitStack always takes GitHub's version, wherever GitHub moved it (back or
  sideways too, as a rollback does), on the 15-minute reconcile and on
  GitHub's push webhook for that branch.
- Pushes to it on GitStack (`gs push`, deletion included) are refused at the
  push hook ("push it there"). It can't be a stack's base either:
  `gs review create --base`, `gs review rebase --stack --onto` and a land
  into it are refused (`base_github_managed`); open a PR into it on GitHub.
- Even a forced pull never takes GitHub's version over a branch with open
  reviews, and never forces the default branch.
- `gs repo prune` keeps it (`kept-policy`), and a deletion on GitHub leaves
  GitStack's copy in place: deleting a managed branch is left to a person.
- `gs repo mirror-status` shows it as `managed`, with GitHub's commit.

Changing the list is a reviewed `policy.toml` edit like any other policy
change. If `policy.toml` is invalid for another reason, its `github_managed`
list still applies; only unparseable TOML (or a file that can't be read)
drops it, and then nothing is treated as managed. The default branch is
never managed. The settings page's Landing policy form carries the table over
unchanged.

## [landing]

| Key | Type | Default | Meaning |
| --- | --- | --- | --- |
| `on_red` | `"revert"` or `"notify"` | `"revert"` | What the server does when a land turns a required check red on the base branch. |

A land does not wait for CI on the commit it creates. CI runs on the base
branch after the land, and a land that turns a required check red is handled
like this:

1. The server re-runs the failed GitHub Actions jobs once
   (`rerun-failed-jobs` on their workflow run), to rule out a flake. A
   re-run that passes ends it.
2. If the retry fails too and the commit before the land passed, that land
   broke the branch. With `on_red = "revert"` the server reverts it (one
   `Revert: <title>` review per landed review, on a branch named
   `autorevert-<review ids>`) and lands the revert at once, without
   approvals or checks. Each reverted review shows a Reverted strip, and its
   author gets a comment naming the failing checks and the revert.
3. If the commit before the land has no result (CI was cancelled by a newer
   land), the server re-runs the cancelled workflow runs of earlier land
   commits until it finds the last green one. The land just after it is the one
   that broke the branch. Until then it only comments.
4. When reverting the breaking land alone conflicts with later lands, the
   server reverts those later lands with it. When that conflicts too, it only
   comments.

With `on_red = "notify"` the server does steps 1 and 3 and comments, but
never reverts. It also only comments when the breaking land is itself a
revert, or was not made by a land; when it is a rebase land from before
lands recorded where their commits start, and its commits on the branch no
longer match the review's; when the failed checks can't be
re-run; when a re-run or a probe reports nothing within two hours; and when
ten lands back are all red.

Only required checks count (see [required-checks.md](required-checks.md)): a
repo with no required checks has nothing to react to.

A check that failed while setting up, before it built or tested anything,
is no result rather than a failure. The server reads the failed GitHub
Actions job's steps. The failure is in setup only when every step that
failed is one of these:

- one of the runner's own steps (`Set up job`, `Initialize containers`,
  ...);
- an unnamed `uses:` step of `actions/checkout`, `actions/cache`, or a
  `setup-*` action from `actions` or `oven-sh` (`actions/setup-go`,
  `oven-sh/setup-bun`, ...), or its post step;
- a step whose name starts with `Setup: `.

Anything else that failed makes the check red as before: a `run:` step that
builds, lints or tests, an action that does the work itself like
`golangci/golangci-lint-action`, a `setup-*` action from another owner, and
any `uses:` step the workflow gave its own name (`name: Set up Go` counts as
real). Name a step `Setup: ...` only when it does nothing but install. A job
GitHub lists with no steps at all never got a runner, and counts as setup.

A land whose checks failed only in setup is re-run like a red one; if setup
fails again it is re-run twice more, and then the server comments and
reverts nothing. A check's failures after setup are counted across those
runs, and two confirm the red, even with setup failures between them. The
server waits for every re-run it asked for to report before it gives up.

Setup can also break because of the land itself: a toolchain bump, a new
version pin, a workflow edit. So when the land changes a file CI setup
reads, its setup failures count as real failures and the usual rules apply
(two confirm, then revert). The list is a fixed default, by path, for every
repo:

- anything under `.github/` or `.buildkite/`;
- the other pipeline files Buildkite's `pipeline upload` looks for:
  `buildkite.yml`, `buildkite.yaml` and `buildkite.json` at the repo root,
  and `buildkite/pipeline.yml`, `.yaml` and `.json`;
- in any folder, `go.mod`, `go.work`, `.nvmrc`, `.node-version`,
  `.tool-versions`, `package.json`, `bun.lock`, `bun.lockb` and
  `Dockerfile`.

`go.sum` is not on it: setup reads only `go.mod`, and a dependency bump
landed during an outage should not be reverted for it. A land that breaks
setup through some other file gets the comment, which asks to check the
land's tooling change, and is not reverted.

A revert land whose checks failed only in setup gets no "revert went red"
comment.

When GitHub can't list the steps right now, or has not yet recorded how
each one ended, the server waits and asks again (two hours at most, then it
comments). When it never can (another CI's check, no Actions permission),
the failure counts as real.

Re-running needs the GitHub App's **Actions: read and write** repository
permission, and works only for checks that are GitHub Actions jobs. When the
installation lacks the permission (GitHub answers 403, or the installation's
permissions say so), when a failing check comes from another CI (another
app's check run, or a commit status), or when GitHub refuses the re-run, the
server comments right away, saying why, and reverts nothing: a failure that
was not confirmed by a re-run is never reverted. So until an owner adds
Actions read and write to the App and accepts it on the installation, the
server only comments.

`on_red = "test_first"`, landing only after CI passes on the exact result
(a merge queue), is not built yet; the file is invalid with a message saying
so. An invalid `policy.toml` means notify only. The settings page's Landing
policy form carries the table over unchanged.

## [vouch]

A repository can take lane stacks (and, once GitStack has its own issues,
issues) only from accounts its trust list vouches for, and refuse denounced
accounts outright (`docs/design/2026-11-24-vouch.md`; the public guide is
`marketing/content/docs/06-vouching-for-contributors.md`).

```toml
[vouch]
require = ["lanes", "issues"]   # what an account without write needs a vouch for; unset is ["lanes"]; [] only refuses denounced ones
file = ".github/VOUCHED.td"     # the trust list; unset reads VOUCHED.td, then .github/VOUCHED.td
request = "#1"                  # where unvouched people ask: "#<n>" or an https URL, shown in every refusal
denounce_from = ["acme/shared-trust"]  # public repos on this server whose denounces apply here (at most 10)
```

- The list is Vouch's `VOUCHED.td` (Trustdown), parsed and written by
  `internal/vouch`, a port of Vouch's own code; GitStack's edits are the
  bytes `vouch add --write` writes. Entries name accounts by
  `github:<login>` (a bare `<login>` is GitHub's, as in Vouch) through the
  account's linked GitHub identity, and by `<platform>:<handle>`, where the
  platform is `gitstack` on gitstack.sh and the public URL's host elsewhere.
- No table, no gate. `require` left out means lanes only, so unvouched
  people can still file issues. Writers
  (`authz.CanWrite`) and the server's own actors are never asked.
- The table is read on its own (`vouchFromBody`), so a mistake elsewhere in
  the file never opens the gate, and an invalid `[vouch]` table, or a file
  too broken to parse that has a `[vouch]` header, gates both surfaces. An
  invalid table still makes the whole file invalid, like any bad key.
- Gated: a lane push in pre-receive (`refAccess`), a lane stack change
  through the API (`AuthorizeStack`), and, for denounced accounts only,
  comments, replies and LGTMs (`discussionAllowed`) and GitHub issue
  comments. Codes: `vouch_required`, `vouch_denounced`,
  `vouch_unavailable` (the policy or list could not be read, or the list is
  over 1 MiB: the gate fails closed).
- In a lane, the trust list is owner-controlled, as `.github/` already is,
  so a contributor cannot vouch for themselves: a root `VOUCHED.td`
  (`LaneOwnerControlledPaths`) and the path `file` names on the base branch
  (`LaneOwnerControlledFiles`, checked in `ReviewTouchesOwnersFile` and the
  land's `touchesOwnerControlled`). On owner branches the list is an
  ordinary file: add a path rule with `owner_lgtm = true` to want an owner
  on every vouch.
- `denounce_from` reads each listed repo's own `[vouch] file` (else the
  default places) from its default branch and applies only its `-`
  entries. A missing, private or unreadable repo is skipped and the
  settings page says why.
- The settings page's Landing policy form carries the table over
  unchanged (an invalid one is written back as the closed gate,
  `require = ["issues", "lanes"]`). Its Vouch section proposes the table
  together with vouches for the accounts already at work. That review, and
  each writer's later vouch edits, are the writer's own vouch review on
  `settings/vouch-<handle>`, authored by them, automerge on; the
  `policy.toml` change in it still needs another owner's LGTM, or an owner
  lands it past the rules.

## cla

A public repository can ask contributors to agree to a contributor
license agreement before their lanes land. The top-level `cla` key names
the agreement's file in the repository:

```toml
cla = "CLA.md"
```

- The file is owner-controlled, like `policy.toml`: a review that changes
  it needs an owner's LGTM.
- A lane's review page shows its contributor the file and an Agree
  button, and shows everyone else that the land waits on them. `gs submit`
  in a contributor's clone prints the page's link. Agents agree with
  `POST /api/v1/repos/{ns}/{name}/cla/agree` (optional body
  `{"base": "main", "blob": "<sha>"}`, the blob from
  `GET /api/v1/repos/{ns}/{name}/cla`).
- An agreement is to the file's blob on the base branch. A land of a lane
  checks the blob the base has at land time, so editing the file asks
  every contributor to agree again (`cla_required`).
- A lane lands only once its owner agreed, whoever authored its
  commits: author emails are self-declared and a maintainer's is public,
  so a commit authored as a maintainer never stands in for the
  agreement.
- Separately, each commit of the lane must be authored with an email of
  the lane's owner (their account email, the verified emails GitHub
  reported, their GitHub noreply address, or GitStack's
  `<handle>@users.noreply.<host>`) or of someone with write on the
  repository. A noreply address counts only as the owner's: a writer's
  can be typed by anyone. Any other author, or a commit with no author
  email, refuses the land (`cla_author_mismatch`, with the owner's
  accepted emails, their noreply address among them, in its details). The contributor recommits with one of them
  (`gs amend --reset-author`).
- Owner branches are never gated, and a repository without the key is
  not either.
- With a `.gitstack/policy.star`, the script's `signed(path)` names the file
  in place of the key (which is then invalid). The land gate reads it from
  the landing reviews' results at the land's base, so the script decides per
  review whether a lane needs it. The agree page and
  `GET /api/v1/repos/{ns}/{name}/cla?review=<id>` (and `"review"` in the
  agree body) read it from that review's result; without `review`, a repo
  with a script reports no CLA. `gs cla` and `gs cla agree` pass the
  current stack's top review, or `--review <id>`.

## Invalid files

The file is decoded strictly. A TOML syntax error, an unknown key or table (a
misspelled `min_lgtm`, say), a wrong type, `min_lgtms` outside 0 to 10, a
path rule without `paths` or `min_lgtms`, a malformed path rule, `[prune]` or
`[mirror]` glob, a `github_managed` glob matching the default branch, or an
`on_red` other than `"revert"` or `"notify"` makes the policy invalid. So
does a rule `policy.star` replaces set beside it in `policy.toml` (or a
`checks.toml` beside it). An invalid policy fails closed: every land is
refused with `policy_invalid`, which names the file and the error, except a
repository owner's or site admin's, which proceed under the default rules so
an owner can land the fix. Required checks then fall back to `checks.toml`.
A `policy.star` that does not compile, or that fails on a review, refuses
every land of the reviews it fails on, an owner's too, unless the land
changes `policy.star` (see [.gitstack/policy.star](#gitstackpolicystar)).

## Where the verdict shows

One evaluator (`reviewpolicy.EvaluateApprovals` in
`internal/server/review/policy`) answers "does this review meet the approval
policy, for this caller", and every surface asks it:

- the land gate (`gs submit`, the review page's Land button, the API) and
  automerge;
- the review page's land capability and Land menu, which say what is missing
  ("needs 1 more LGTM (1 of 2)", "waiting on dev2");
- the dashboard queue and stack chips, the repo home's stack rows and cards,
  and the stacks page, where a review counts as approved only when the policy
  is met;
- `gs stack`, whose rows say what a review still needs, and `gs submit`, whose
  refusal says what is missing and who can fix it.

Under a `policy.star` the same surfaces show the script's verdict. A
`policy_blocked` review reads Blocked by policy on the review page, the
dashboard and the stacks page. The review page's status popover leads with
that verdict, then gives each unmet need one line, blocks first, with its
`name` and a short `key` such as the file; a line opens to its `detail`, the
script line it points at with a link to that line, or the people whose LGTM
it waits on. `warn()` messages never block: the popover lists them as lines
of their own under the needs (`policy_warnings` on the review aggregate), and
`gs stack` prints a `warning:` line under the review's row.

Display surfaces fail toward "blocked". When the policy files can't be read at
all (a git failure), the review page shows the land blocked with
`policy_unavailable` ("can't read the landing policy, try again") and the
dashboard, stacks page, and repo home show the reviews as not approved; a
policy-file diff that fails counts as touching one, so the review needs an
owner's LGTM, and a review whose files can't be listed is held to the
strictest path rule. The land gate re-reads everything and fails the land
closed. The server lists a review's files only when the policy has path
rules, so a repo without them does no extra git work.

The repo settings page's Landing policy section shows the rules in force and
where the required checks come from. Anyone who can manage access (repo
owners, and on an org repo the organization's owners and admins) can edit
it there, but saving never writes the base branch: like a
collaborator change, it materializes a review on the reserved
`settings/policy` branch, authored by GitStack, that a repo owner LGTMs and
lands. Further saves update that same review (a new patchset, retitled to
describe the whole pending change) until it lands, and the form shows the
pending values beside the ones in force. The review always carries the whole
`[approvals]` table. It writes a `[checks]` table only when `policy.toml`
already has one or the checks change, and then deletes `checks.toml` in the
same commit, so nothing is left ignored. The form does not edit path rules:
it carries them over, and the section says how many there are. Saving from
an invalid `policy.toml` replaces it, which is how the page fixes a broken
file.

With a `policy.star` on the default branch, the section says approvals and
required checks come from it and links to it, and the form edits only
`owners_bypass` and `[issues] require_fixes`. Its review writes `[approvals]`
with `owners_bypass` alone and carries `[checks] enabled` and `dispatch` over
as they were. The server refuses a save that sets LGTMs, requested reviewers
or required checks beside the script, whatever the form sent, and any save
while the script does not compile (policy.toml can't be read then).

Refusal codes: `no_lgtm` (not enough LGTMs), `reviewers_pending` (a requested
reviewer has not approved), `owners_approval_required` (a policy-file change,
or a file under an `owner_lgtm` rule, without an owner LGTM),
`policy_blocked` (a `policy.star` `block()`, or the review's own `policy.star`
failing on it), and `policy_invalid`. Their details carry `lgtms`, `lgtms_needed`, `waiting_on`,
and `owner_lgtm_needed`, plus `lgtm_rule`, `owner_lgtm_rule`, and
`changed_files_unknown` when a path rule decided; see
[../api/error-codes.md](../api/error-codes.md).

## Migrating from checks.toml

Nothing forces a migration: `checks.toml` keeps working. To move, land a review
that adds a `[checks]` table with the same keys to `policy.toml` (an owner must
approve it). Once it lands, `checks.toml` is ignored and can be deleted in a
later review. Adding only an `[approvals]` table leaves `checks.toml` in force,
so a partial migration is safe.
