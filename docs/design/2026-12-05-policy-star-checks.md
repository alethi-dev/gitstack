# What runs, as code: checks, builders and the ready line in `policy.star`

Status: agreed with Joel 2026-12-05 (grill session), not built. It
extends [Landing policy as code](2026-12-03-policy-star.md) and changes
four of its decisions (see [Changes to the 2026-12-03
design](#changes-to-the-2026-12-03-design)). Both land together, as one
stack.

Today `policy.star` says which checks a review **needs**, but three other
files decide what **runs**: `[checks] dispatch` and `[ci]` in
`policy.toml` say when to start CI, and `ci.yml` says which jobs exist
and has triggers of its own. Check names are matched across files by
hand. Agents can push, and LGTM, but they can't take part in deciding
what a review needs.

This design makes `policy.star` the one place that decides what runs and
what gates, for reviews and for every other ref update. The script names
each check and who runs it. GitStack asks that builder for exactly those
checks, on the commit the script chose, when the review is ready. A check
can carry data back (labels and findings), so an agent's review becomes
one more check the script can read. A floor the script declares
separately, `always(r)`, can't be touched by anything an agent reports.

```python
OWNERS_BYPASS = False

# Applies whatever any check reports: r has no checks here.
def always(r):
    reqs = [check("lint")]
    if r.touches("internal/auth/**", "**/migrations/**"):
        reqs.append(lgtms(1, by = HUMANS, reason = "auth or schema"))
    return reqs

def review(r):
    reqs = [check("triage", by = "triage-bot", per = "review", labels = ["docs-only"])]
    t = r.checks["triage"]
    if t.state == "done" and "docs-only" in t.labels:
        return reqs                    # lint and the floor still apply
    reqs.append(lgtms(1))
    reqs.append(check("build-and-test"))
    for f in t.findings:
        if f.severity == "high" and not f.dismissed:
            reqs.append(block(f.message, path = f.path, detail = f.detail))
    return reqs

# Main after a land, tags, release branches.
def push(p):
    if p.kind == "base":
        return [check("build-and-test", on_fail = "revert"), check("e2e")]
    if p.kind == "tag":
        return [check("release")]
    return []
```

## Decisions

1. **Everything that runs is a check.** CI jobs and agent reviews are the
   same thing: a named check the script asks for, a builder runs, and
   that reports an outcome, optionally with labels and findings. One
   request path, one results table, one kind of row in the UI.
2. **The script owns reviews and pushes.** `review(r)` covers reviews.
   `push(p)` covers every other ref update: the base branch after a land,
   tags, other branches. `[ci]`, `[checks] dispatch` and the triggers in
   `ci.yml` go away. `ci.yml` (or a Buildkite pipeline) keeps only *how*
   each check runs.
3. **The script runs when a ref moves.** A background job evaluates every
   affected review after each push, through the existing cache, and
   `gs push` prints each review's verdict. A read still computes the
   verdict on a cache miss (after a restart). LGTMs never re-run the
   script; a check result or a dismissal it can read does, once.
4. **The ready line.** Each stack has a line: reviews below it are ready.
   Only ready reviews have checks started, notify reviewers and show on
   other people's dashboards. The script still runs above the line, so
   the pusher gets the verdict. **Nothing is ready by default**, for
   people and agents alike: `gs stack ready R13` moves the line, and
   `gs submit` moves it up to what it lands.
5. **The script declares a check's scope.** `check("build-and-test")`
   runs once, on the tip at the ready line (the would-be batch boundary),
   and counts for every review below it. `check("triage", per = "review")`
   runs once per ready review, on its own range (base..tip). A rebase
   reruns boundary checks once, not once per review.
6. **Builders are named in repo settings.** An owner adds a builder with
   a short name (`gha`, `buildkite`, `triage-bot`), which holds its URL,
   secret and token. The script refers to it: `check("triage", by =
   "triage-bot")`. A repo with exactly one builder can leave out `by`. A
   result counts only from the builder the script named.
7. **One request per builder per target.** GitStack sends each builder
   one request per commit (boundary checks) or per review range
   (per-review checks), listing every check wanted from it. GitHub
   Actions gets one `workflow_dispatch` with the list as an input.
8. **Only requested results gate.** A result counts only if it answers a
   request GitStack sent: same builder, commit and check name, from the
   run that request started. Runs started any other way (a workflow's own
   trigger, a manual run, the mirror) show as information and never meet
   a requirement.
9. **Results carry labels and findings, and the script reads them.** A
   result has an outcome, labels, findings, a summary and a URL. The
   script declares a check's labels where it asks for it, the list goes
   out in the request, and any other label is dropped. `review(r)` reads
   per-review checks as `r.checks[name]`. Findings show on the diff.
10. **`always(r)` is a floor no check can reach.** A second function whose
    `r` has no `checks`. The requirements are `always(r)` plus
    `review(r)`; `review` can add but never remove. They are tagged
    "always" and are never provisional.
11. **A check no longer asked for is cancelled.** When a re-run of the
    script drops a running check, and no other review still needs it,
    GitStack cancels the run and the check leaves the review.
12. **Provisional verdicts are tracked by the engine.** If `review(r)`
    read a check that hasn't finished and that it asks for per review, the
    verdict is provisional: the bar
    reads "Waiting on triage", and the popover leads with that and lists
    the current needs under "Needs now". A land that meets the current needs still goes
    through.
13. **Findings have their own dismiss action.** Any writer can dismiss a
    finding, with a reason. The script sees who dismissed it (handle, and
    person or agent) and decides whether that counts. A dismissal applies
    to the finding's key for as long as the review is open, so the same
    finding reported on a later push comes back dismissed.
14. **`push(p)` returns only checks.** It never refuses a push: who may
    push which refs stays with permissions and `gs tag`.
15. **Anything that gates or runs is in `policy.star`.** The gate keys of
    `policy.toml` are retired, with no migration: nobody uses them yet.
    `OWNERS_BYPASS` becomes a top-level constant, and `[landing] on_red`
    becomes `check(..., on_fail = "revert")` in `push(p)`. `policy.toml`
    keeps tables that neither gate nor run (`[prune]`, `[mirror]`,
    `[issues]`, `[vouch]`). A repo without `policy.star` gets the
    defaults: no LGTM, no checks, owners may land.
16. **A failing script fails closed and never reverts.** A review whose
    `review(r)` fails starts no checks and can't land, as today. When
    `push(p)` fails on the base branch, nothing runs, the branch shows
    "policy broken" instead of red or green, and auto-revert does not
    fire.
17. **A review that changes `policy.star` runs its new script's extra
    checks, as advisory, for writers only.** Once ready, the checks its
    own script asks for that the base script doesn't are requested and
    shown as "from this review's policy.star". They never gate. A
    contributor's lane gets none: builders cost money, and no owner has
    looked at the script yet.
18. **GitStack ships the contract, plus a reference agent.** Agent checks
    run on the generic webhook builder. An open-source reference agent
    implements it with a prompt from the repo. GitStack never holds model
    keys or pays for model calls.
19. **Settings: templates, then the file.** With no `policy.star`, the
    settings page offers starting policies, each landed as a review. With
    one, it shows the script read-only with a link to the file in the
    code browser, beside the builders. There is no web editor.

## Checks

### Asking for one

```python
check(name,
      by = "",            # a builder from settings; optional with exactly one
      per = "batch",      # or "review"
      labels = [],        # the labels this check may report (per = "review")
      on_fail = "",       # push(p) only: "revert" on the base branch
      reason = "")        # shown on an unmet check, as on lgtms()
```

A check returned by `review(r)` or `always(r)` both requires and requests
it. A `by` naming no builder makes the requirement unmeetable, shown as
"no builder named triage-bot". `labels` on a batch check is an error,
since only per-review checks are readable.

### What the script reads

`r.checks[name]` exists for every per-review check the review's last
evaluation asked for, and reads as `state = "none"` until requested:

| Field | Meaning |
| --- | --- |
| `state` | `none`, `requested`, `running`, `done`, `error` (the builder broke or timed out), `cancelled` |
| `outcome` | `pass`, `fail` or `skipped` once `done`; empty before |
| `labels` | Declared labels the builder reported |
| `findings` | Each with `key`, `severity` (`high`, `medium`, `low`), `path`, `line`, `message`, `detail`, `dismissed`, `dismissed_by` (`.handle`, `.agent`), `dismissed_as` (`false_positive`, `accepted_risk`, `fixed_elsewhere`), `dismissed_reason` |
| `summary`, `url` | One line, and a link to the full run |

Batch checks are not readable. Their result belongs to the ready line's
tip, not to the review, so a review's requirements depending on one would
change as the line moves.

The result of each readable check, and its dismissals, are part of the
script's input. A new result re-runs the script once, through the cache,
and the review's verdict follows.

### Which commit, and when

- **Per-review checks** are requested when the review becomes ready, and
  again on each push that changes the review's diff. A push that leaves
  the diff unchanged (a rebase) keeps the result, by the rule LGTMs
  follow today.
- **Batch checks** are the union of every ready review's batch checks,
  requested on the ready line's tip. Moving the line up requests them on
  the new tip; the old tip's results still count for a land up to there.
  A land below the line requests them on its own top tip. A result counts
  only for the commit it ran on, as today.
- **`push(p)` checks** run on the pushed sha. Auto-revert reads the base
  branch's `push(p)` checks with `on_fail = "revert"`.
- After each evaluation, GitStack compares what is wanted with what is
  requested: it sends what is missing and cancels what no target wants.

### Request and result

A builder gets one request per target:

```json
{
  "delivery": "01J...",
  "request": "01J...",
  "event": "checks",
  "repo": "acme/api",
  "target": {"kind": "review", "review": "R12", "base": "a1b2...", "sha": "c3d4...", "stack": "dana/tagline"},
  "checks": [{"name": "triage", "labels": ["docs-only"]}],
  "clone_url": "https://...",
  "deadline": "2026-12-05T13:00:00Z"
}
```

`target.kind` is `batch`, `review` or `push` (with `ref` and `before`). A
cancel is the same envelope with `"event": "cancel"`. Delivery reuses the
`ci_requests` rows, signatures, SSRF rules and retries of the webhook
connector (docs/design/2026-10-03-connectors.md).

Results go to the existing checks API with the builder's token, one per
check, and may be updated (running, then done) through `external_id`. A
GitHub builder's workflow posts with its run's GitHub Actions OIDC token
instead, accepted only for the request that run answers (see Decided
after the build began):

```json
{
  "request": "01J...",
  "name": "triage",
  "outcome": "pass",
  "labels": ["docs-only"],
  "findings": [{"key": "sqli:db/query.go:9f2c", "severity": "high", "path": "db/query.go",
                "line": 42, "message": "Query built from user input", "detail": "..."}],
  "summary": "Docs only; one finding",
  "url": "https://...",
  "external_id": "run-881"
}
```

**GitHub Actions.** The builder names a workflow. GitStack dispatches it
with inputs `request`, `checks` (a JSON list), `target` and `review`. The
workflow echoes `request` in its `run-name`, which is how GitStack ties a
run to its request, and each job runs only if listed:

```yaml
on:
  workflow_dispatch:
    inputs: {request: {}, checks: {}, target: {}, review: {}}
run-name: gitstack ${{ inputs.request }}
jobs:
  lint:
    if: contains(fromJSON(inputs.checks), 'lint')
```

**Buildkite** gets the same fields as build environment variables
(`GITSTACK_REQUEST`, `GITSTACK_CHECKS`, ...).

### Timeouts and limits

- Each builder has a timeout in settings (default 60 minutes, at most 24
  hours). A listed check that hasn't reported by then is `error`.
- A result may be updated at most 20 times. A check has at most 20
  declared labels of up to 40 bytes. A result carries at most 100
  findings, with a 300-byte message and a 4 KiB detail; findings and
  summaries are cleaned like a script's text.
- A request lists at most 100 checks.

## The ready line

- The line is a prefix of the stack, stored with the stack on the server.
  `gs stack ready R13` marks R13 and everything below ready;
  `gs stack draft R12` moves the line below R12. `gs submit R13` moves it
  to R13 if it is lower. Anyone who can push to the stack can move it,
  agent tokens included.
- New reviews start above the line. Changing a ready review keeps it
  ready and requests its checks for the new push.
- Ready turns on: check requests, reviewer notifications (requested
  reviewers are notified when their review becomes ready), and other
  people's dashboards. LGTMs and comments are allowed on any review.
- `gs stack` and the web stack view draw the line.

## `always(r)`

- Same input as `review(r)`, without `r.checks`; reading it is a script
  error ("r.checks is not available in always(r)").
- Its requirements are added to `review(r)`'s and marked `always`. The
  popover lists them with the other needs, each tagged "always".
- The owner bypass applies by kind, wherever a requirement came from: it
  skips `lgtms()`, `reviewers()` and `block()`, and `check()` and
  `signed()` still gate.
- `push(p)` has no floor: it reads no checks.

## `push(p)`

| Field | Meaning |
| --- | --- |
| `p.ref`, `p.kind` | The ref, and `base`, `branch` or `tag` |
| `p.before`, `p.sha` | Old and new commit |
| `p.commits`, `p.files` | As on `r`, for the update; `f.diff()` capped as on reviews |
| `p.pusher` | Handle and `agent` of the account that moved the ref (the landing account for a land) |
| `p.reviews` | The land's reviews, lowest first, each with `id` and `author` (`.handle`, `.agent`); empty for a direct push |

It returns only `check()`s. A `push(p)` that fails shows "policy broken"
on the ref and runs nothing; auto-revert never fires on it.

## Findings

- Each finding shows on its line in the diff, from its builder, with
  severity and detail. Findings don't open threads.
- Dismiss takes a reason and records who, when and on which push. It
  applies to `(review, builder, check, key)` while the review is open. A
  good key changes when the flagged code does (rule, path and a
  fingerprint of the code); the reference agent's keys do.
- A dismissal re-runs the script, which reads `f.dismissed` and
  `f.dismissed_by` and decides whether it counts.

## Changes to the 2026-12-03 design

- **Decision 3** ("the script never sees LGTMs or check results"): it
  still never sees LGTMs or batch check results. It reads the per-review
  checks it asked for, and their dismissals, which are part of its input.
- **Decision 7**: the TOML rule sections are retired now, not kept beside
  the script, and so are `[checks]`, `[ci]` and `[landing]`. A repo
  without `policy.star` gets the defaults.
- **Decision 8**: `owners_bypass` moves into the script as
  `OWNERS_BYPASS`. The owner's LGTM on `policy.star` and `policy.toml`
  changes, the site-admin bypass, vouch and lane CI approval stay
  hard-coded.
- **Decision 11**: batch checks still gate on the batch's top tip; they
  are now also requested there, at the ready line.

## Surfaces

- **`gs push`** prints each pushed review's verdict, provisional ones
  marked.
- **`gs stack`** draws the ready line; `gs stack ready` and
  `gs stack draft` move it.
- **Review page**: "Waiting on triage" while provisional; needs from
  `always(r)` tagged "always" in the popover; findings on the diff with Dismiss;
  advisory checks from a review's own `policy.star` labeled as such.
- **Settings**: builders (name, kind, URL or workflow, secret, token,
  timeout); starting policies when there is no script; the script,
  read-only, when there is one.
- **`gs checks <rev>`** shows a commit's checks and results, with
  `--wait`, for `push(p)` checks where there is no review.
- **`gs policy check`** runs `always(r)`, `review(r)` (checks read as
  `state = "none"`) and, with `--push <ref>`, `push(p)`.

## UI

Mocks: https://claude.ai/artifact/GzZtCL7uYFXxPbiHD5t2hn (2026-12-05).
Joel's choices:

- **Draft rows, not a divider.** Reviews above the line show as dashed
  rows tagged "Draft", in the web stack view and the review page's stack
  rail; there is no separate rule. The web lists the base first, so its
  controls say "Ready through here", never "below".
- **"Ready" keeps one meaning.** The land-ready status that `gs stack`
  shows as `ready` is renamed `approved`, and the status bar's "Ready"
  headline becomes "Approved", so "ready" only ever means the ready line.
  Draft reviews are tagged `draft` in `gs stack`.
- **Findings sit under their line**, like a review comment: severity,
  message, and a detail that opens.
- **"Policy broken" is words in neutral ink** with its own icon, in the
  ref bar, the dashboard and the commit's checks list, never red or green.

Every other choice in the mocks, decided 2026-12-05:

**Ready line.** Moved from a button that shows on hover on each row, and
from the status popover. A ready review's button reads "Back to draft".
"Draft" replaces gs's `wip` tag everywhere. Moving the line down happens
at once with an undo toast, and cancels go out only once the toast is
gone; undoing within that window notifies no one again. A draft review's
node in the stack rail is dashed.

**Status popover.**
- A failing advisory check (from the review's own `policy.star`) is amber,
  so red always means it blocks.
- Errored or timed-out checks read "2 checks errored" in the headline and
  the bar chip. Each has Rerun, and the group has "Rerun all".
- A `by` naming no builder reads "Policy broken", with an "Add builder"
  link for owners.
- Provisional reads "Waiting on triage", with the current needs under
  "Needs now".
- Needs from `always(r)` sit with the other needs, tagged "always".
- At most 5 findings, blocking ones first, then a link to the rest in the
  diff.
- A draft review collapses its unstarted checks to a count ("3 checks
  start when ready").

**Findings.**
- Severities are high, medium and low (red, amber, grey); builders map
  their own levels onto them.
- A dismissal carries over by key, and reopens when the flagged line's
  code changed since (a fingerprint of the line is stored with it).
- Dismiss is visible on a collapsed finding. Findings that block start
  expanded; the rest are one line.
- A finding outside the diff goes in a list at the head of its file, or
  under a "not in diff" heading for a file the review doesn't change.
- The row names the check; its builder is in the detail.
- A dismissed finding is dimmed, its severity struck through, with who
  dismissed it and why. Restore is a button in its expanded row.

**Dismiss.** Inline in the finding's row, with no dialog. A preset reason
is required (false positive, accepted risk, fixed elsewhere), with
optional text; the script reads the preset as `f.dismissed_as`. Any
writer can dismiss, with any token; the script decides whose dismissals
count.

**Builders settings.**
- Its own nav item, replacing "CI checks". The kind is a segmented
  control (GitHub Actions, Buildkite, webhook).
- Default timeouts per kind: 60 minutes for GitHub Actions, 90 for
  Buildkite, 20 for webhook; at most 24 hours.
- A webhook builder has a signing secret and a token, both shown once,
  and "Send test" once saved.
- Statuses: ok, no deliveries, last delivery failed (with the error), and
  token expired.
- The list shows which checks use each builder. Removing one that main's
  `policy.star` uses asks first, naming those checks.
- The empty state warns that checks have nothing to run only when
  `policy.star` calls `check()`.

**Policy settings.**
- Starting policies: Solo (checks only), Team (one LGTM plus checks),
  Agents (a person's LGTM on agent changes) and Open source (two LGTMs,
  and the CLA in lanes). Each opens as a review.
- They use a check name from the repo's first builder, or a commented
  placeholder when there is none, and write `OWNERS_BYPASS = True` with a
  one-line comment.
- The script is shown as code only, with no generated summary.

**Policy broken.** Repo owners also get a banner on the repo home until
it is fixed. The open list gives the error, the failing line, that
nothing ran and nothing reverts, a link to the file, and the review that
landed the broken script. Its icon is a file with an x; in a terminal it
is bold neutral text.

**CLI.**
- `gs stack` keeps a dashed divider between draft and ready reviews, and
  tags each draft row.
- `gs stack ready` and `gs stack draft` print one summary line; `-v`
  lists each review, check and person.
- `gs push` prints every review's verdict, in the web's words in
  lowercase, and returns at once; `--wait` waits for provisional verdicts
  to settle.
- `gs checks <rev>` is new: a commit's checks and results, with `--wait`.

Gaps the mocks found, and what they get:

- A builder's name can't be edited, since `policy.star` refers to it;
  renaming is deleting and adding.
- A starting policy that asks for checks warns when the repo has no
  builder, since it could never be met.
- A check that errored or timed out has Rerun, which sends that check's
  request again.
- A dismissed finding can be restored by any writer.
- Dismiss is refused when the finding is no longer in the latest report.
- Moving the line down (`gs stack draft`) lets the planner cancel what no
  target wants and request batch checks on the new tip.

## Build order

On top of the current stack, landing as one batch:

1. This design doc.
2. Retire the TOML gate keys, `checks.toml` and the TOML judge; defaults
   without a script; `OWNERS_BYPASS`.
3. Builders: store, settings UI, and the GitHub Actions, Buildkite and
   webhook kinds behind one interface (today's dispatch code moves here).
4. Requests: request ids and check lists on `ci_requests`, the new
   webhook envelope, GitHub `workflow_dispatch` inputs, cancel, and only
   requested results gating.
5. `check()` gains `by`, `per`, `labels` and `on_fail`; the judge pins
   results to their builder.
6. Evaluation on push, and `gs push` printing verdicts.
7. The ready line: storage, `gs stack ready/draft`, `gs submit`,
   notifications and dashboards.
8. The planner: wanted versus requested per target, requests and
   cancels, batch checks at the ready line.
9. Readable results: `r.checks`, labels and findings ingest with their
   limits, carry-over on unchanged diffs, provisional verdicts and their
   UI.
10. Findings on the diff, Dismiss, and carry-over by key.
11. `always(r)`.
12. `push(p)`, `on_fail = "revert"`, auto-revert on `push(p)` checks,
    "policy broken".
13. Advisory checks from a review's own `policy.star`.
14. Settings: starting policies and the read-only script view.
15. The reference agent.
16. Docs: the guide, the `policy.star` reference and the configuration
    page.

## Decided after the build began

- The reference agent lives in this repo, at `contrib/check-agent/`, so an
  integration test runs it against the real contract and it can't drift
  (2026-12-05). A GitHub Action that wraps it can come later.
- A repo with no builder has every `check()` read "policy broken: no
  builder"; reported runs never meet a requirement in any repo.
- The reference agent reads a check's prompt from the default branch, at
  the merge base of its tip and the commit the change starts from, for
  every target (2026-12-05). A stacked review's base and a branch's
  earlier push are the author's own commits, so reading the prompt there
  let a lower review rewrite the prompt that judges the one above it; a
  change can never pick the prompt that judges it. `.gitstack/checks/` is
  not owner-controlled: core GitStack doesn't know the agent's paths. The
  agent is Apache-2.0, so people can copy it.
- `r.checks[name]` reads only requests from the builder the base
  script's `check()` names for that check, learned by running the base
  script once with no `r.checks` (2026-12-05). An advisory check of the
  same name from another builder is newer, and reading it let a review
  replace the result its base judges it by. Advisory findings show on
  the findings list marked `advisory` and never block, and Rerun takes
  `?builder=` so an advisory row reruns only its own builder.
- The base script reads only the checks it asks for itself, so a read of
  a name its run never asks for per review (2026-12-05) is never pending:
  no result can answer it, and the verdict would wait forever. It still
  reads as state `none`. When a run asks a builder for a check that the
  no-`r.checks` run didn't (a `check()` made only once another check
  reported), `r.checks` is read again with that builder too and the
  script runs once more.
- A GitHub builder's workflow posts labels and findings with its run's
  GitHub Actions OIDC token, audience the server's URL, never a builder
  token (2026-12-05). A token stored as an Actions secret reached every
  workflow in the mirror, a review's, an approved lane's or a fork's, and
  could pass any open request of the builder, main's push(p) included.
  The server checks the token against GitHub's JWKS (iss, aud, exp), and
  takes a post only for the one request whose repository, commit,
  workflow file and branch (`gitstack/ci/<request id>`) the token names;
  a push(p) dispatched on main counts only from the run named for its
  request. GitHub builders' tokens no longer get the `checks` scope, and
  one given it is refused.
- Rerun on a contributor's lane or a fork's pull request needs the
  standing CI approval the planner needs (2026-12-05).
- `p.pusher` stays the account that moved the ref, the landing account
  for a land, and a land's reviews are `p.reviews`, each with `id` and
  `author`; a direct push has none (2026-12-05).
- A squash or rebase land's commit on main was never checked itself, so
  its required checks carry the land's results from the reviewed commits
  they ran on (2026-12-06): batch checks from the land's top tip,
  per-review checks from the review's own tip. Nothing is copied or
  stored; the read finds them through the landed review. The commit
  checks API names the tip on each row as `carried_from`, `gs checks`
  lists them under "land checks on reviewed tip", and the ref bar and
  dashboard show the reviewed tip's checks until something runs on the
  commit itself. push(p)'s checks on the commit stay its own requested
  rows, and auto-revert reads only those. A fast-forward land's commit is
  the reviewed tip and carries nothing.
- A landed review's page judges its checks on its own reviewed tip, so a
  lower review of a batch read its batch checks as missing: they ran on
  the land's top tip alone. Its page now carries them from there the
  same way (2026-12-06): each row names `carried_from` and
  `carried_review`, and the checks popover lists such rows under their
  check as "ran on R12 tip 1a2b3c4" even when all pass. Only a landed
  review's display reads it; the land gate and auto-revert do not. An
  open lower review's batch checks still read missing on its own tip,
  since that is what a land through it alone needs.

## Later

- A per-repo cap on evaluation slots (one repo can hold all four).
  Deferred 2026-12-05 until it shows up in production; evaluating on
  every push makes it likelier.
- Org-wide `always` floors that apply to every repo of an org.
- `r.read(path)`, if a rule needs a small file's contents.
