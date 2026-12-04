# ui

Server-rendered HTML UI for gitstack. `templ` pages under `ui/views`, shared
components under `ui/components`, HTTP handlers under `ui/server`. Regenerate
templ Go after editing any `.templ` file with `mage ui gen`.

## Snapshot tests

Page/fragment HTML is pinned with byte-for-byte golden files via
`testutil.AssertSnapshot`. Goldens live at
`ui/server/testdata/snapshots/<name>.html`. Run `go test ./ui/server/ -update`
to (re)generate them, then review the diff — snapshots are reviewed by humans
on diff and are never auto-regenerated in CI. A mismatch means the rendered
HTML changed; inspect the diff before running `-update`.
