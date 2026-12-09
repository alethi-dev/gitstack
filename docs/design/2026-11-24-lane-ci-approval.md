# Approving CI for a contributor's lane

Status: built, not landed. Mock: the "CI approval for lanes" canvas,
Direction A (Joel picked it 2026-11-24).

On a public repo, an outside contributor's change sits in their lane and
its CI never runs until a maintainer lands it. Today the only way to see
CI on that change is to press Land: GitStack starts CI and lands the
change by itself if the checks pass. A maintainer who wants to look at the
results first has no way to do it.

This plan adds an explicit approval. A maintainer presses **Approve CI**
(or runs `gs review ci R123`), and CI runs on that exact version of the
change without landing it. While it runs, the button reads **Cancel CI**,
which stops the run and takes the approval back. When the contributor
pushes again, the new version needs a new approval. If the change edits
files CI itself runs (`.github/`, `.buildkite/`, tool version files),
the button turns amber with a warning icon and its hover card lists those
files, because approving runs the contributor's version of them.

## Where things stand

- **Lanes refuse CI before a land.** `POST .../reviews/{id}/ci` and
  `.../checks/run` answer `lane_ci`
  (`internal/server/httpapi/reviews_checks_run.go:72`). The one path is
  `startLaneCI` (`internal/server/httpapi/reviews_ci.go:172`), which a
  writer's land calls when the lane's required checks have not run; it
  records a CI request (`gitserver.GitHub.RequestLandCI`), pushes the tip
  to `gitstack/ci/<id>` on the mirror, and answers `checks_started`.
- **The UI says "Not run".** `LaneStartsCI`
  (`internal/server/review/aggregate/capabilities.go:126`) marks the open
  top of a lane whose checks have not run; `ui/widgets/action-panel/status.ts`
  shows "Not run".
- **Cancel already exists for native reviews.** `POST .../checks/cancel`
  (`reviews_checks_cancel.go`) stops GitHub runs and integration builds,
  behind `CanCancelChecks`. It skips lanes.
- **CI requests are per tip.** A request maps review id to tip;
  `StaleCIRequests` drops one once the review gets a newer patchset. So
  "approval covers one version" falls out of the existing request record.
- **GitStack already knows which files CI setup reads.**
  `autorevert.setupFile` (`internal/server/autorevert/setup.go:68`) is the
  list auto-revert uses to tell a setup failure from a broken land.
- **`gs review ci` has no cancel.** `cmd/gs/commands_review.go:164`.

## Behavior

1. **Who approves.** A writer, on the open top of a contributor's lane
   whose required checks have not run on its tip. Contributors and
   readers can't. Automerge never approves.
2. **What approval does.** It records the approval (who, which tip, when)
   and starts CI on that tip the way `startLaneCI` does, minus the land.
   The response is `checks_started`; nothing lands.
3. **One version.** A new patchset clears the approval. The status line
   reads "CI approved on patch 2 (3f9c2a1), not on patch 3".
4. **Cancel.** While checks run, the button reads Cancel CI. Cancel stops
   the runs (the existing cancel path, extended to lanes), deletes the
   mirror's `gitstack/ci/<id>` branch, and withdraws the approval. The
   cancelled checks read "cancelled".
5. **Reruns.** A failed run on an approved tip can be run again without a
   new approval: same code, already approved. `gs review ci` already
   retries a failed or cancelled build.
6. **Land.** Before approval, Land keeps today's path (start CI, land
   when green), held to the same CI files check as Approve CI (item 8):
   when the change touches CI files, the land needs `confirm_ci_files`
   or it answers `ci_files_changed`. After approval with passing checks,
   Land lands at once.
7. **LGTM stays separate.** Approving the code does not approve running
   it.
8. **CI files.** The server lists the lane's changed files that
   `setupFile` matches. The UI shows the amber button and a hover card
   with "This review changes the CI you are about to run." and the files.
   `gs review ci` prints the same warning and the files, then refuses
   unless the command carries `--allow-ci-changes`, in a terminal or not
   (no `[y/N]` prompt):

   ```
   $ gs review ci R123
   warning: this review changes the CI you are about to run
     .github/workflows/ci.yml  +3
     .buildkite/pipeline.yml   +2 -1
   gs: CI not approved
   next: gs review diff R123, then gs review ci R123 --allow-ci-changes
   ```

   Neither a person nor an agent runs changed CI code without naming the
   flag.

## Data

One app table, `lane_ci_approvals`: repo id, review id, tip sha,
approved by (user ULID), approved at, cancelled by, cancelled at. Keyed
on (repo, review, tip). The row is the record of who approved what; the
CI request record stays the trigger. Retention follows the review.

## Stacks

Each lands alone; 1 before 2 and 3.

1. **Server.**
   - Move `setupFile` into a shared package
     (`internal/server/review/cifiles`) that auto-revert and lanes both
     read.
   - Migration for `lane_ci_approvals`.
   - `POST .../reviews/{id}/ci` on a lane: a writer approves and starts;
     anyone else gets `lane_ci_approval` ("a maintainer approves CI for a
     contributor's lane"). Body takes `confirm_ci_files` when CI files
     changed; without it the server answers `ci_files_changed` with the
     list, so every client has to make the choice. The body also names
     `tip_sha`, the tip the writer saw, and a mismatch is refused with
     `tip_moved`.
   - Capabilities: `CanApproveCI`, `CIApproval {by, tip, patchset,
     cancelled_by}`, `CIFiles [{path, added, removed}]`, and
     `CanCancelChecks` for an approved lane.
   - Cancel on a lane withdraws the approval and deletes the CI branch.
   - Tests: approve, refuse non-writers, new patchset clears, cancel,
     rerun after fail, CI files refusal without confirm, Land after
     approval.
2. **gs.**
   - `gs review ci R123` on a lane: approve, print the builds; when CI
     files changed, the warning, the files, and a refusal without
     `--allow-ci-changes`; contributor refusal text.
   - `gs review ci R123 --cancel`, for lanes and native reviews (closes
     the missing cancel).
   - `gs stack` and review status lines show "needs CI approval".
   - Skill and help text.
3. **UI.**
   - Approve CI in the `rv-run-ci` slot next to Land; Cancel CI in the
     same slot while checks run, quiet style; gone when checks finish.
   - Amber warning style and hover card when `CIFiles` is non-empty.
   - Status popover lines: who approved on which patch, who cancelled.
   - Contributor view: "Waiting on maintainer".
   - Unit tests and an e2e pass with a lane.
4. **Docs.** `taking-contributions` and `contributing-through-a-lane`
   pages; a quiet changelog entry, wording for Joel.

## Changes during the build

- The shared list is `internal/server/cisetup`, not
  `internal/server/review/cifiles`.
- Every lane approval names `tip_sha`: without it the server answers
  `tip_required`, and a review that moved past it answers `tip_moved`.
- Approving a tip already approved re-runs its failed GitHub Actions runs
  (pushing the same tip starts nothing) and retries a CI service's failed
  build.
- Run checks refuses a lane on a repo with a CI service too (`lane_ci`),
  since the service would build the lane's tip with no approval.
- The CI setup list gained Buildkite's other pipeline files:
  `buildkite.yml`, `.yaml` and `.json` at the root, and
  `buildkite/pipeline.yml`, `.yaml` and `.json`.
- A writer's land of a lane starts CI only on the tip its check saw; a
  push in between answers `tip_moved`.
- gs records the tip it warned about in `~/.config/gs/ci-shown.json`, and
  `--allow-ci-changes` confirms that tip; `--tip <sha>` names it when gs
  could not save it.
- gs never asks `[y/N]`; `--allow-ci-changes` is the only confirmation.
- `/events` accepts lane keys: live updates on a lane's review page were
  broken, since its stream refused the lane's branch topic.
- The review page offers Open patch N on Approve CI's `tip_moved` and on
  Land's `stale_tip`.
- LGTM works as before. Land, at first unchanged, later got the CI files
  check too (`startLaneCI`): it answers `ci_files_changed` unless the land
  sends `confirm_ci_files` or an approval of the tip stands. The review
  page's Land warns like Approve CI and its press confirms; `gs submit`
  prints the files and points at `gs review ci --allow-ci-changes`.
- In a lane, `.buildkite/` and Buildkite's other pipeline files are
  owner-controlled like `.github/`, so a writer's land of a lane that
  changes them needs an owner's LGTM.

## Not in this plan

- Trusting a contributor so their pushes always run CI.
- GitHub pull requests on the mirror. GitHub's own "Require approval for
  all external contributors" setting gates those.
