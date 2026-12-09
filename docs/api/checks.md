# Checks

A review's checks are the GitHub checks reported on its latest tip. The
required ones are the `check()` names `.gitstack/policy.star` on the base
branch returns, and they gate landing. GitStack asks the repo's builders
for them as a stack's reviews and ready line move (see
[required-checks.md](../operations/required-checks.md)). On a repo that
mirrors to GitHub through the GitStack App, `gs review ci` also pushes a
lower review's tip to the mirror's `gitstack/ci/<review id>` branch, where
on-push workflows run on it.

```
POST /api/v1/repos/{ns}/{name}/reviews/{id}/checks/run
POST /api/v1/repos/{ns}/{name}/reviews/{id}/checks/cancel
POST /api/v1/repos/{ns}/{name}/reviews/{id}/checks/rerun
POST /api/v1/repos/{ns}/{name}/reviews/{id}/checks/{check}/rerun
```

## Where clients read checks

- `GET .../reviews/{id}` carries `checks`: the required-check verdict
  `state` (`success`, `pending`, `failure`, `missing`, `disabled`), one row
  per required check in `required`, and the other reported checks in
  `optional`. Its `capabilities` say what the caller may do about them:
  `can_run_checks`, `checks_started` and `can_cancel_checks` (below).
- The branch manifest's review rows, and the review list's open rows with
  `signals=1`, carry the verdict alone as `checks_state`.

## Started, not reported yet

After GitStack starts CI on a tip, GitHub takes a while to report the
first check, and until then the tip's state reads `missing`, the same as
a tip nobody ran CI on. So for an open review whose latest tip GitStack
started CI on in the last 10 minutes, a workflow dispatch for a check
request or a `gs review ci` push, the responses also say when and on which commit:

```jsonc
// GET .../reviews/{id}
"checks": {
  "state": "missing",
  "required": [ { "name": "ci", "state": "missing" } ],
  "optional": [],
  "started_at": "2026-11-01T20:14:03Z",
  "started_tip": "9f2c..."
}

// branch manifest rows, and review list rows with signals=1
{ "review_id": "R12", "checks_state": "missing",
  "checks_started_at": "2026-11-01T20:14:03Z", "checks_started_tip": "9f2c..." }
```

- The tip is always the review's latest tip; a push to a new tip drops the
  fields until CI is started on it.
- They stay while the window lasts, after GitHub reports too: read
  `state` first, and show `missing` with a start as "CI starting".
- After 10 minutes with no report they go away, and the tip can be
  started again.
- The record is kept in the server's memory: a restart forgets it, which
  only makes Run checks available again early.
- A re-request of the same tip through `gs review ci` starts nothing and
  does not move `started_at`.

The responses' ETags change with them.

## Run checks

`POST .../reviews/{id}/checks/run` (`gs checks run`, the review page's Run
checks) evaluates the review's stack at once and asks the repo's builders
for every check `policy.star` wants that no request lists yet: the batch
checks on the ready line's tip, and each ready review's per-review checks.
It needs write access, a ready review, and a repo with a builder.
`capabilities.can_run_checks` is true when the caller can write, the review
is open and asks for checks, and the repo has a builder.

The answer is `202 Accepted`, naming the checks it asked for now;
`already_started` is true when everything was asked for already:

```jsonc
{ "review_id": "R12", "tip_sha": "9f2c...", "branch": "add-billing",
  "checks": ["ci"], "already_started": false }
```

| code                | status | when |
|---------------------|--------|------|
| `ci_unavailable`    | 409    | The repo has no builder. |
| `unknown_review_id` | 404    | No such review. |
| `not_open`          | 409    | The review is not open. |
| `not_ready`         | 409    | The review is a draft; its checks start when it is ready. Details carry `required_action` (`gs stack ready R<n>`). |
| `lane_ci`           | 409    | The review is on a contributor's lane, which runs CI through a land or a CI approval (below). |
| `pr_ci`             | 409    | The review is a pull request's (`gh-pr/<n>`), which runs CI through a CI approval (below). |

## Cancel checks

`POST .../reviews/{id}/checks/cancel` (empty body) cancels the CI GitStack
started on the review's latest tip. On GitHub Actions, through the
mirror's GitHub App:

- any run on the review's CI branch, `gitstack/ci/<review id>` (`gs review
  ci`).

On each builder (Buildkite, a webhook builder), the builds GitStack asked
it for on the tip, the stack's batch requests on that tip and the
review's own per-review ones included: a request still waiting to be sent is dropped,
Buildkite's build is cancelled (only a build GitStack started, by its
meta-data), and a webhook builder gets a signed delivery with event
`cancel` naming the delivery to stop.

Only runs still going on that exact commit are cancelled. Runs GitHub
started by itself, such as a push trigger on the review's branch, runs
of other workflows, and builds someone started in Buildkite are left
alone. It needs write access.

Then it forgets that it started the tip: the 10-minute window that keeps
Run checks from starting the same tip twice is cleared, along with the
`started_at` fields, so Run checks (or a land) starts the tip again. A
cancel queues no evaluation of the stack: its next push or move of the
ready line asks again. When it stopped a run on the CI
branch it also retires that CI request: the branch is deleted on GitHub,
and the next `gs review ci` pushes the tip afresh, which runs the
workflows again.

```jsonc
{
  "review_id": "R12",
  "tip_sha": "9f2c...",
  "cancelled": [
    { "run_id": 7001, "name": "CI", "workflow": ".github/workflows/ci.yml",
      "event": "push", "branch": "gitstack/ci/R12",
      "status": "in_progress", "url": "https://github.com/acme/web/actions/runs/7001" },
    { "name": "api", "event": "review", "branch": "add-billing", "status": "running",
      "integration": "01JCI...", "kind": "buildkite", "external_id": "412",
      "url": "https://buildkite.com/acme/api/builds/412" }
  ]
}
```

`status` is the run's state when it was cancelled: GitHub's run status, or
for an integration's build `running` (cancelled) or `queued` (dropped
before it was sent). An integration's entry names the integration, its
kind, and the build: Buildkite's build number, or the webhook delivery id. Nothing running answers
`200` with an empty `cancelled`, and still clears the window. GitHub lists
a run a few seconds after it is started, so a cancel right after a start
can find nothing.

`capabilities.can_cancel_checks` offers it: the caller can write, the
review is open, and GitStack started CI on the tip that may
still be going. On GitHub Actions (a mirror whose App can list and cancel
runs): a start in the window, a standing `gs review ci` request at the
tip. On a builder: a request for the tip still queued, or sent with the
builder's check on the tip still running, or a check request on the tip
with a check that has not finished. Since it is offered on what GitStack knows, a cancel
can still answer an empty list.

| code                   | status | when |
|------------------------|--------|------|
| `ci_unavailable`       | 409    | The repo has no GitHub mirror whose App can cancel runs, and no CI integration. |
| `unknown_review_id`    | 404    | No such review. |
| `not_open`             | 409    | The review is not open. |
| `actions_forbidden`    | 409    | The App lacks the Actions read and write permission; details carry `required_action`. |
| `checks_cancel_failed` | 502    | GitHub or the CI service failed to list or cancel the runs; `cancelled` in the details lists the runs stopped before the failure. The start is kept, so retry. |

On a contributor's lane or a pull request's review, a cancel also
withdraws the CI approval of the tip (below): the response carries
`"ci_approval_withdrawn": true`, the review's `gitstack/ci/<review id>`
branch is deleted even when no run had
started yet, and the tip runs again only on a new approval. There
`can_cancel_checks` holds only while the tip's checks may still run (one
is running, or a required one has not reported).

## Rerun a check

Under a `policy.star`, a check counts only through a result that answers a
request GitStack sent, from the builder its `check()` names (`by =`, or
the repo's only builder), on the commit it gates and under its name. A
batch check gates on the land's top tip, a per-review check on its
review's tip. A run started any other way (a workflow's own trigger, a
manual run, the mirror, a fork) shows among `optional` and gates nothing.

`POST .../reviews/{id}/checks/{check}/rerun` sends one check's request to
its builder again, on the same target with the same labels: a check of
the review that errored, failed, or stopped without a verdict. With no
check, `POST .../reviews/{id}/checks/rerun` sends every check that
errored, advisory ones aside, and with `?failing=1` (`gs checks rerun`)
every check that failed too. `?builder=<name>` reruns only that builder's
row of the named check, such as an advisory check that shares its name
with the base's. Anyone who may push to the stack may rerun, and on a
contributor's lane or a fork's pull request only while a writer's CI
approval stands on the review or one above it.

```jsonc
{ "review_id": "R12", "reruns": [ { "check": "triage", "builder": "triage-bot", "request": "01JREQ..." } ] }
```

| code             | status | when |
|------------------|--------|------|
| `not_rerunnable` | 409    | Nothing matches: the check has no finished run on the review's tip, or none errored (none failed or errored, with `?failing=1`). |
| `check_request`  | 409    | The builder refused the request (it is broken or gone). |
| `not_open`       | 409    | The review is not open. |
| `lane_ci`        | 409    | A contributor's lane with no standing CI approval on its tip: a writer approves it with `gs review ci`. |
| `pr_ci`          | 409    | A fork's pull request with no standing CI approval on its tip. |

On `GET .../reviews/{id}`, `checks` also carries, under a `policy.star`:

- each `required` row's `builder`, `review` (a per-review check's
  review), `always`, and `reason` when no builder can run it ("no
  builder named triage-bot");
- `errored`, the count of required checks that errored or timed out, and
  rows with `state` `errored`;
- `policy_broken` when a check names a builder the repo lacks, and
  `can_add_builder` when the caller owns the repo;
- `advisory`, the checks a review's own new `policy.star` asks for and the
  base's does not, requested once it is ready and never gating. Their
  results never reach `r.checks`, which reads each check only from the
  builder the base's script names.

The aggregate also carries `verdict` (the status bar's words: "Approved",
"Waiting on triage", "Needs an LGTM", "Policy broken", "2 checks
errored"), `provisional` and `approval.pending` (the checks the script
read before they finished), and `findings`: the review's per-review
checks' findings on its tip, at most five, blocking ones first, with
`total`. The branch manifest's rows carry `verdict` and `provisional` with
`signals=1`, which `gs push` prints.

## Approving CI for a contributor's lane

A contributor's lane (`@alice/fix`) never runs CI on its own: its code
reaches the GitHub mirror, whose workflows run with the repo's secrets,
and the repo's CI services only when a writer lets it. A writer's land
does (it starts CI and lands once it passes), and so does an approval:

```
POST /api/v1/repos/{ns}/{name}/reviews/{id}/ci
{ "tip_sha": "9f2c...",        // the latest tip, the one the writer saw
  "confirm_ci_files": true }   // only when the lane changes CI setup files
```

On a lane review this is a writer's approval of CI on its latest tip
(`gs review ci R12`). The server records who approved which tip, then
runs CI there as a land would, and lands nothing: the tip goes to the
mirror's `gitstack/ci/<review id>` branch, and each connected CI
service is asked to build it. The answer is the usual `gs review ci`
response plus the approval:

```jsonc
{ "review_id": "R12", "tip_sha": "9f2c...", "ci_branch": "gitstack/ci/R12",
  "already_requested": false, "github_mirror": { "state": "ok", ... },
  "checks_started": true,
  "ci_approval": { "by": "bob", "tip": "9f2c...", "patchset": 2, "fresh": true } }
```

- **One version.** The approval covers that tip. A new patchset needs a
  new approval; the earlier one stays on record for the patchset it was.
- **Asking again** on an approved tip records nothing new (`fresh:
  false`) and needs no confirmation: it is the same code. A failed run is
  run again: GitHub Actions' newest failed run of each workflow on the CI
  branch (listed in `rerun`), and a CI service's failed build.
- **CI setup files.** When the lane's change (from where it left its base
  branch to the tip) touches a file CI setup reads (anything under
  `.github/` or `.buildkite/`; `buildkite.yml`, `buildkite.yaml` and
  `buildkite.json` at the repo root, and `buildkite/pipeline.yml`,
  `.yaml` and `.json`, the other files Buildkite's `pipeline upload`
  looks for; and `go.mod`, `go.work`, `.nvmrc`, `.node-version`,
  `.tool-versions`, `package.json`, `bun.lock`, `bun.lockb`,
  `Dockerfile` in any folder), the approval runs the contributor's
  version of them. A file renamed away from one of these paths counts
  too. Without `confirm_ci_files` the answer is
  `ci_files_changed`, listing them, and nothing runs, so every client has
  to make that choice.
- **Land** is unchanged. Before an approval a writer's land starts CI and
  lands once it passes; while an approved run has not reported it waits
  on it (`checks_started`); once the tip's checks pass it lands at once.
  An LGTM does not approve CI, and automerge never approves it.

The review's `capabilities` say where it stands:

```jsonc
"can_approve_ci": true,      // a writer, on the open top of the lane (or a pull
                             // request's review), whose checks have not run on
                             // an unapproved tip
"ci_files": [ { "path": ".github/workflows/ci.yml", "added": 3, "removed": 0 } ],
                             // with can_approve_ci: what confirm_ci_files confirms
"ci_approval": { "by": "bob", "tip": "3f9c...", "patchset": 2, "cancelled_by": "carol" }
                             // the newest approval, on whichever tip; anyone who
                             // reads the review sees it
```

A client compares `ci_approval.tip` with the latest patchset's tip to tell
"CI approved" from "CI approved on patch 2, not on patch 3", and
`cancelled_by` says a cancel withdrew it.

### A pull request's review

A pull request imported from GitHub (`gh-pr/<n>`, often from a fork) is
an outsider's code too, and GitHub moves its head under GitHub's rules.
`POST .../reviews/{id}/ci` on it is the same approval: `tip_sha` names
the latest tip, `confirm_ci_files` confirms a change to CI setup files,
and the refusals below apply. It runs the approved tip as a lane's: on a
mirrored repo it pushes the tip to `gitstack/ci/<review id>`, where the
repo's own push workflows run with its secrets, so their checks count
toward the required checks at that commit (a fork's own runs never do),
and the repo's CI services build it. The pull request's own `gh-pr/<n>`
branch never reaches the mirror. A new patchset, a merge or a close
deletes the CI branch. With no mirror and no CI service the answer is
`ci_unavailable`. Run checks (`pr_ci`), automerge
(`pr_automerge`) and a native land (`pr_land`) are refused: the pull
request merges through Merge PR.

| code                | status | when |
|---------------------|--------|------|
| `lane_ci_approval`  | 403    | The caller cannot write the repo: "a maintainer approves CI for a contributor's lane". |
| `tip_required`      | 400    | The body has no `tip_sha`, the tip the writer approves. Nothing was recorded or run. |
| `tip_moved`         | 409    | The review's latest tip is not the one approved: the contributor pushed a new patchset after the writer looked (`tip_sha` in the body), or after the approval was recorded. Nothing ran. For a stale `tip_sha` nothing was recorded either, and details carry `review_id` and the latest tip's `tip_sha` and `patchset`. Approve the new tip. |
| `ci_files_changed`  | 409    | The lane or pull request changes CI setup files and the body has no `confirm_ci_files`; details carry `files` (`path`, `added`, `removed`), `tip_sha` and `required_action`. Nothing was recorded or run. |
| `actions_forbidden` | 409    | Re-running a failed run: the App lacks the Actions read and write permission. |
| `ci_rerun_failed`   | 502    | Re-running a failed run: GitHub refused or failed; `rerun` lists the runs re-run before it. |
