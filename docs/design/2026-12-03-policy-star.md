# Landing policy as code: `.gitstack/policy.star`

Status: built, not landed. Design agreed with Joel 2026-12-03 (grill
session); where the build differs, this doc says what was built. The user
docs are the `.gitstack/policy.star` section of
`docs/operations/landing-policy.md`.

A repo's landing rules today are a fixed set of TOML knobs in
`.gitstack/policy.toml`: one `min_lgtms`, per-path rules, an owner LGTM
flag, required check names, a CLA file. Each knob has its own evaluator
in Go. Anything outside those knobs ("agent-written changes need a human
to approve", "schema queries need a migration in the same review") can't
be said at all, and every new rule shape would be another knob.

This plan replaces those knobs with a small program. A repo writes
`.gitstack/policy.star`, a Starlark file with one function, `review(r)`.
GitStack calls it with what the review changes and who wrote it, and
the function returns what the review needs before it can land. GitStack
then judges those needs against the LGTMs and check results it holds,
and every surface (land gate, review page, dashboard, `gs stack`) shows
the same verdict.

```python
SECURITY = group("alice", "bob")

def review(r):
    reqs = [lgtms(1)]
    if r.touches("internal/server/review/**"):
        reqs.append(lgtms(2, by = OWNERS, reason = "review engine"))
    if r.agent:
        reqs.append(lgtms(1, by = HUMANS))
    if r.touches("**/queries/*.sql") and not r.adds("**/migrations/*.sql"):
        reqs.append(block("Schema queries changed without a migration"))
    if r.touches("internal/auth/**"):
        reqs.append(any_of(lgtms(2), lgtms(1, by = SECURITY)))
    reqs.append(check("build-and-test"))
    if r.is_lane:
        reqs.append(signed("CLA.md"))
    return reqs
```

## Decisions

1. **Code, not more config.** Starlark (`go.starlark.net`), in
   `.gitstack/policy.star`, read from the review's base branch like
   `policy.toml`.
2. **Outcomes only.** The script returns requirements. It never acts:
   no network, no file system, no clock, no randomness, no `load`. It
   runs under a step budget, and running out fails closed.
3. **The script never sees LGTMs or check results.** It says what is
   needed ("2 LGTMs from owners") and GitStack counts. So the script's
   result depends only on the change and its authors, and it is cached;
   a new LGTM or a page view only re-judges. "Either/or" approval rules
   are written with `any_of` / `all_of`, which GitStack evaluates.
4. **Files.** `r.files` is the review's own slice (its latest patchset
   against its base), renames listed at both paths, as path rules do
   today. `r.stack_files` is everything from the base branch to the
   review's tip, for rules a stack could dodge by splitting. Each file
   carries metadata, and `f.diff()` returns its added and removed lines,
   capped at 1 MiB of diff per review. Full file contents are not
   available: rules that need them are CI checks.
5. **Agent identity comes from the pushing token.** A token is marked
   `agent` when it is minted (`gs login --agent`); everything pushed or
   approved with it counts as an agent's. Commit trailers reach the
   script as plain text and are never identity.
6. **Agent LGTMs count.** A policy that wants a human says
   `by = HUMANS`. Authorship is per account, so an agent token of the
   author's own account never approves the author's review.
7. **`policy.star` replaces the rule sections of `policy.toml`.** When it
   exists, `[approvals]` keeps only `owners_bypass`; `min_lgtms`,
   `[[approvals.rules]]`, `require_requested_reviewers`,
   `[checks] required` (and `checks.toml`) and `cla` move into the
   script. Having both is an invalid policy, so nothing is silently
   ignored. Settings that are not rules (`[checks] enabled/dispatch`,
   `[mirror]`, `[prune]`, `[ci]`, `[landing]`, `[issues]`, `[vouch]`)
   stay in TOML. A repo without `policy.star` behaves exactly as today.
8. **Stays hard-coded, outside the script:** an owner's LGTM to change
   `policy.star`, `policy.toml`, `checks.toml` (and, in lanes,
   `.github/**` and the vouch list), the owner and site-admin bypass,
   automerge never bypassing, vouch, and lane CI approval. The rule that
   protects the rules can't live in the rules.
9. **A broken script fails closed.** A syntax error, a runtime error, an
   exhausted step budget, a diff over the cap or a bad return value
   refuses every land with `policy_invalid`, naming the file, line and
   error. Built: the owner bypass does not skip it (the land's checks
   and CLA come from the script); only a repo owner's or site admin's
   land that changes `policy.star`, outside a lane or a pull request's
   review, gets past it, under the default rules. A script that does
   not compile takes the same rule as one that fails on a review, and
   so does one that runs out of memory or time.
10. **Breakage is caught before it lands.** A review that changes
    `policy.star` also runs its own new version against itself; if that
    fails, the review is blocked with the error. `gs policy check` runs
    the working tree's `policy.star` against the local stack.
11. **Checks keep the batch-boundary model.** The `check(...)`
    requirements of every review in a land batch must be green on the
    batch's top tip, as `[checks] required` is today.
12. **Groups.** Built in: `OWNERS`, `WRITERS`, `HUMANS`, `AGENTS`.
    Custom groups are defined in `policy.star` with `group(handles...)`,
    so who may approve is reviewed like code.

## The script

`.gitstack/policy.star` defines `review(r)`. Top-level code runs once
when the file loads and may only define values (groups, helper
functions, constants). `review(r)` returns a list of requirements, or
`None` for none.

### Input: `r`

| Field | Type | Meaning |
|---|---|---|
| `r.id` | string | `"R12"` |
| `r.title`, `r.description` | string | the review's title, and `""` (the review record does not carry the stack description yet) |
| `r.base` | string | the branch it lands into |
| `r.branch` | string | its branch (`@alice/fix` for a lane) |
| `r.is_lane` | bool | a contributor's lane |
| `r.author` | author | the review's author |
| `r.authors` | list of author | the author, PR authors and the authors of absorbed reviews, as `ReviewAuthors` lists them |
| `r.agent` | bool | a patchset of the review that wrote content was pushed with an agent token; like `ReviewAuthors`, a rebase or an abandon's absorb patchset does not count |
| `r.commits` | list of commit | the latest patchset's commits, oldest first |
| `r.files` | list of file | the review's own slice |
| `r.stack_files` | list of file | base branch to the review's tip |
| `r.touches(glob, ...)` | bool | a file in `r.files` (old or new path) matches a glob |
| `r.adds(glob, ...)` / `r.deletes(glob, ...)` | bool | an added / deleted file matches |
| `r.stack_touches(glob, ...)` | bool | as `touches`, over `r.stack_files` |

An **author** has `handle` (string, `""` for an unknown account) and
`agent` (bool: they pushed one of the review's content patchsets with an
agent token, as for `r.agent`). A **commit** has `sha`, `subject`, `message`, `author_email` and
`trailers` (a dict from trailer key to a list of values). A **file** has
`path`, `old_path` (`""` unless renamed), `status` (`"added"`,
`"modified"`, `"deleted"`, `"renamed"`), `added` and `removed` (line
counts, 0 for binary), `size` (bytes at the tip, 0 when deleted),
`binary`, and `diff()`, which returns a struct with `added_lines` and
`removed_lines` (lists of strings, without the `+`/`-`). The diffs of
one review together may not exceed 1 MiB; the call that crosses it is
an error.

Globs are the path-rule globs (`pathglob`): `*`, `?`, `[...]` within a
segment, `**` as a whole segment for any depth.

### Requirements

| Builtin | Met when |
|---|---|
| `lgtms(n, by = WRITERS, reason = "")` | `n` active LGTMs from approvers in `by`, authors excluded. `by` is a group or a list of groups, all of which a reviewer must be in (`[OWNERS, HUMANS]`: a human owner). `n` is 0 to 10. |
| `reviewers(reason = "")` | every requested reviewer who can approve has LGTMed (`require_requested_reviewers`) |
| `any_of(req, ...)`, `all_of(req, ...)` | any / all of the nested requirements. They nest only `lgtms`, `reviewers`, `any_of` and `all_of`. |
| `check(name, reason = "")` | the check is green on the land batch's top tip |
| `signed(path, reason = "")` | in a lane: the lane's owner agreed to the file at `path` on the base branch, and its commits are authored by them (today's `cla`). On an owner branch: always met. |
| `block(message, path = "", detail = "")` | never: the review can't land; the message names the problem, the path and detail say where and the rest |
| `warn(message, path = "", detail = "")` | always; shown on the review as a block is |

Every top-level requirement must be met. Two requirements of the same
kind are simply both checked, so `lgtms(1)` and `lgtms(2)` together need
two. `check`, `signed`, `block` and `warn` are top level only; inside
`any_of`/`all_of` they are an error. `signed()` results naming two
different files (in one review, or across a land batch) are refused as
`policy_invalid`: a lane agrees to one file.

**Groups.** `WRITERS` is everyone whose LGTM the approval policy counts
today (`Approvers`: owner, owner and write collaborators, org members).
`OWNERS` is the repo owner and owner collaborators. `HUMANS` is an LGTM
given with a token that is not an agent's; `AGENTS` one given with an
agent token. `group("alice", "bob")` is those handles; a handle with no
account matches no one. A group is not a list: combine with `by = [...]`.

## Agent tokens

- `devices` gains an `agent` flag, set when the device is created and
  never changed. `gs login --agent` asks the CLI handshake for an agent
  token; the token page lists it as an agent token.
- Ops written with an agent token are stamped `client_kind = "agent"` by
  the server, whatever the client sent (`ops.ApplyServerOverrides`). A
  human token's ops keep what the client sends, default `"human"`, so a
  person can only mark themselves as an agent, never the reverse.
  `HUMANS` reads `client_kind` of the LGTM: not `"agent"` (and never
  `"system"`, which the policy already ignores).
- A patchset records `pushed_by_agent` from the device that pushed it.
  `r.agent` and `author.agent` come from it.

## Evaluation

The work splits along the app / git-side boundary (AGENTS.md):

- **`internal/policyscript`** is pure Go, imported by app code, the git
  side and the CLI. It compiles a script (`Compile(src) (*Program,
  error)`), runs it on an `Input` with a step budget (`Run`), and
  returns a requirement tree. Errors carry `policy.star:<line>:<col>`.
  It knows nothing of repos, users or LGTMs.
- **The change facts** (`policyscript.Change`: files with stats and
  diffs, stack files, commits) are read by the git side, memoized per
  patchset and base branch tip, and reach app code through a
  `gitserver` operation, as `ChangedFiles` does. Each change carries a
  `Key` naming it (from its commits). The dashboard facts and the review
  snapshot carry changes without their diffs; the app reads a whole
  change only when a script's result on it is not memoized. The land path carries
  them in `gitserver.LandingReview`, read only when the base has a
  `policy.star`. The builder lives in a package the CLI can also use on a
  local clone.
- **App code** assembles the `Input` (review record, author handles,
  agent flags, lane) and runs the script. Results are memoized by a hash
  of the script source and the `Input`, with the change's `Key` in place
  of its content, so a page view or a new LGTM doesn't re-run Starlark
  or hash a diff. Starlark has a step budget but no memory cap, and a
  step can allocate gigabytes (`[None] * 1000000000`), so a server runs
  no script in its own memory: every compile and run that is not
  memoized goes to a child process (`gitstack-server policy-eval`,
  `policyscript.Subprocess`) that caps its memory at 1 GiB (RLIMIT_AS on
  Linux, a watchdog on macOS) and is killed after 3 seconds per stage.
  Running out of memory or time is an `*Error`, judged as any script
  failure. A process runs at most 4 evaluations at once
  (`policyscript.MaxConcurrent`), and surfaces that judge many reviews
  of a repo batch the misses into one child (`PrimeScripts`). The `gs`
  CLI runs scripts in process: `gs policy check` runs your own file.
- **The judge** lives in `internal/server/review/policy`: given the
  requirements, the LGTMs (with `client_kind`), the repo grants and the
  requested reviewers, it produces the same `ApprovalStatus` the TOML
  path produces today. `EvaluateApprovals` takes the script path when
  the `File` has a program, so its callers (land gate, automerge, review
  page, dashboard, `gs stack`, PR merge gate) change only in supplying
  the requirements. The hard-coded owner rule applies on top, and the
  bypasses work as today.
- **Checks**: the land gate takes the union of `check(...)` names over
  the batch's reviews as the required list for `checksAllowLand`.
  Display surfaces show, for a review, the union over it and the open
  reviews below it, which is what landing through it would need.
  `[checks] dispatch` keeps starting CI.
- **CLA**: `signed(path)` feeds the existing CLA gate in place of the
  `cla` key; the agree page and `GET .../cla` read the path from the
  requirement of the lane's top review.

### Verdicts

Unmet requirements map to the codes clients already handle:

| Requirement | Code | Message |
|---|---|---|
| script error | `policy_invalid` | `.gitstack/policy.star:14:3: undefined: f.sizee` |
| `block` | `policy_blocked` (new) | the block's message |
| `lgtms(..., by = OWNERS)` | `owners_approval_required` | `needs an owner's LGTM (review engine)` |
| other `lgtms`, `any_of`, `all_of` | `no_lgtm` | `needs an LGTM (humans)`; `needs 1 more LGTM (1 of 2, humans)` |
| `reviewers` | `reviewers_pending` | `waiting on dev2` |
| `check` | the checks gate's codes | as today |
| `signed` | the CLA gate's codes | as today |

The label in parentheses is the requirement's `reason`, else its group
names. `warn` messages ride along in `ApprovalStatus.Warnings` and show
on the review page and in `gs stack`; they never block. Details gain
`requirement` (the unmet requirement, rendered) next to today's keys.

A review that changes `policy.star` also runs the review's own version
of the file against itself. If it fails to compile or run, the review is
blocked (`policy_blocked`, "this review's policy.star fails:
<error>"), so a broken script needs the owner bypass even to land.

## `gs policy check`

Runs `.gitstack/policy.star` from the working tree against each review
of the current stack, building the change facts from the local clone,
and prints each review's requirements, warnings, or the script error
with its line. `--agent` evaluates as if the reviews were pushed with an
agent token. It needs no server and changes nothing; it exits non-zero
when the script fails on any review.

## Surfaces

- Review page, dashboard, stacks page, repo home, `gs stack`,
  `gs submit`: unchanged in shape; they show the judge's messages, plus
  warnings.
- Repo settings, Landing policy: when `policy.star` exists, the section
  says approvals and required checks come from it and the approvals form
  is not shown (saving it would write the TOML keys that now conflict).
- Docs: `docs/operations/landing-policy.md` gains a `policy.star`
  section; `docs/api/error-codes.md` gains `policy_blocked`; the gs skill
  learns `policy_blocked`, `gs policy check` and `gs login --agent`.

## Later

- Retire the TOML rule sections (`[approvals]` knobs, `[checks]
  required`, `checks.toml`, `cla`) and the settings form's approval
  fields, once `policy.star` has proven out; Joel is the only user, so
  there is nothing to migrate but this repo's own policy.
- `r.read(path)` with a byte cap, if a rule needs a small file's
  contents.
- Org-wide groups (`group("team:security")`).
