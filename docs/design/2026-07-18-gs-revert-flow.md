# `gs revert`: forward-revert for landed reviews

Issue: #204

## Problem

Once a review (or stack of reviews) lands on the base branch, there is no
gs-native way to undo it. The only path is manual: start a branch,
reconstruct the inverse of the landed diff by hand (`gs show <sha>` to read
it, then reverse-apply), and carve it into a review. Raw `git revert` is not
an option in a gitstack repo (raw git is read-only), so reverting a landed
change is one of the few common operations with no first-class verb, and the
hand reconstruction is error-prone.

## Approach

`gs revert` is a **forward revert**: it generates new commits that undo the
landed change, carves them into `Revert: <title>` reviews on a fresh branch,
and pushes. The revert is then landed with `gs submit` like any other change.
Nothing rewrites trunk history; the revert is itself reviewed and lands
bottom-up.

The command is a **client-side orchestration** of machinery that already
exists. No new server endpoint is required for the core flow:

- A landed review already records the commit it produced:
  `store.Review.LandedCommitSHA` (with `LandedMergeKind`, `LandedAt`),
  surfaced by `GET /reviews/{id}`. For the default **squash** strategy that
  commit's first-parent diff *is* the review's net change, so `git revert
  <sha>` yields the inverse directly. A **merge** land is a two-parent commit,
  reverted with `-m 1`.
- Carving reuses `review.Run(Create)` + the `internal/manifest` machinery,
  exactly like `gs review create`.
- Pushing reuses `internal/gs/push`.

### Command surface

```
gs revert r3                     # revert one landed review
gs revert r1 r2 r3               # revert a set
gs revert --branch add-billing   # revert every landed review on a branch
gs revert --continue | --abort   # conflict recovery
gs revert --as <branch-name>     # override the generated branch name
```

- New command file `cmd/gs/commands_revert.go` with `revertCommand()`,
  replacing the blocked stub at `cmd/gs/main.go:134`.
- New engine package `internal/gs/revertop/` (mirrors `commitop`/`syncop`).

### Flow (happy path)

1. **Preflight.** Refuse a dirty tree (`git status --porcelain`) and any
   in-flight gs op (`gsstate`). Resolve each target via `GET /reviews/{id}` →
   `{status, landed_commit_sha, landed_merge_kind, title, branch_name}`. For
   `--branch`, enumerate the branch's landed reviews with the existing
   review-list API (branch + landed-status filter).
2. **Refusals**, each naming the target: not landed; landed via **rebase**
   (only the top-of-range SHA is stored, so the change is not reconstructable)
   with a "revert manually" message.
3. **Order.** Sort targets by `landed_at` **descending** (most recently
   landed reverted first). This is the globally correct clean-application
   order and holds even when a set spans branches.
4. **Branch.** `trunk.DefaultBranch` + fetch `origin/<trunk>`; create
   `revert-<source>` (or `--as`) at the fresh trunk tip and check it out. The
   manifest is created lazily on the first carve.
5. **Revert loop.** For each target in order, `git revert --no-edit <sha>`
   (squash) or `git revert --no-edit -m 1 <sha>` (merge) — one commit per
   target. Sequential rather than a single multi-arg `git revert`, because
   `-m 1` is global and would break on a mixed squash/merge set.
6. **Carve + push.** One review per revert commit, bottom-up, titled
   `Revert: <original title>`, via `review.Run(Create)`; a single
   `push.Push` at the end. The result is a revert stack that lands bottom-up,
   which is the reverse of the original land order.

### Conflict recovery

When a `git revert` conflicts (later landed work touched the same lines) the
flow mirrors `gs sync --continue`:

- Persist state via `gsstate` with a new `OpRevert` operation kind plus a
  revert payload — created branch, original branch/HEAD (for abort), the
  ordered target list, and the current index — and return an
  `ErrRebaseConflict`-style sentinel whose hint is
  `resolve, gs add, gs revert --continue`.
- **`gs revert --continue`** guards on `OpRevert`, refuses while unmerged
  paths remain (`git diff --diff-filter=U`), runs `git revert --continue`,
  then resumes the loop, then carves + pushes.
- **`gs revert --abort`** runs `git revert --abort`, returns to the original
  branch, deletes the never-pushed revert branch, and clears state.
- `gs status` shows a recovery banner: map `OpRevert → "revert"` in
  `repostate.Detect` and add a `"revert"` case to `continueCommandFor`.

## Files

- **New:** `cmd/gs/commands_revert.go`, `internal/gs/revertop/revertop.go`
  (+ tests), integration test under `test/integration/`.
- **Edit:** `cmd/gs/main.go` (register the real command),
  `internal/gs/gsstate/gsstate.go` (`OpRevert` + revert payload),
  `internal/gs/repostate/repostate.go` (banner + resume hint),
  `internal/gs/skill/gitstack.md` (document the verb; relax the
  "raw git revert forbidden" guidance to point at `gs revert`).
- **Reuse unchanged:** `internal/gs/reviewclient`, `internal/gs/trunk`,
  `internal/gs/review` (`Run`), `internal/gs/push`, `internal/manifest`.
- **Server:** none for the core; only add a listing filter if the
  branch -> landed-reviews query is not already exposed.

## Out of scope (v1)

- **Rebase-landed reviews** — refused with guidance (the landed range is not
  reconstructable from stored state). Superseded 2026-10-23: lands record
  each review's base (`landed_base_sha`), older ones derive it
  (`landing.RebaseBase`), and a rebase land reverts as one commit undoing
  base..top.
- **Issue links** — reverting does not touch `--fixes` autoclose; relink
  manually. Reopening the original issue on revert is future work.
- **Per-target title override** — reviews are auto-titled `Revert: <orig>`;
  use `gs review retitle` afterward.

## Testing

Integration tests are the primary proof:

- Land a two-review squash stack, `gs revert --branch`, assert a two-review
  revert stack, `gs submit`, assert the base content is reverted.
- Merge-land revert (`-m 1`).
- Conflict path: land R, land R2 touching the same lines, `gs revert R` ->
  conflict -> resolve -> `gs revert --continue` -> land.
- Refusals: not-landed and rebase-landed targets.

Unit tests cover target ordering, the `gsstate` round-trip, and abort
cleanup. Implementation follows TDD.
