# diffviewer test fixture

`Build(dir)` constructs a throwaway bare repo for the per-file diff
endpoint + parser tests.

It creates:

- A bare repo at `dir/repo.git` with one branch `feat/fx`.
- A base commit + a "patchset 2" commit exercising every diff status:
  added (`added.txt`), modified (`modified.go`), deleted (`deleted.md`),
  renamed (`renamed_from.go` → `renamed_to.go`), binary (`logo.png`),
  and a multi-hunk modification (`multi_hunk.go`).

The returned `Fixture` exposes `BareRepoPath`, `BaseSHA`, `BaseTreeSHA`,
`Patchset1TipSHA` (== base), `Patchset2TipSHA`, and `FilesPatchset2`
(path → status).

Backend consumers: `ui/server` diff tests and the
`internal/server/httpapi` route test. The frontend (Vitest)
uses inline TS fixtures, not this on-disk repo (it is built into a
`t.TempDir()` at runtime and is never committed).
