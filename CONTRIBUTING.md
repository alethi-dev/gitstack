# Contributing to GitStack

We develop GitStack on GitStack, at https://gitstack.sh/alethi-dev/gitstack.
The GitHub repository is a mirror of it, and issues and pull requests there
are welcome too. This guide is for anyone sending a change, people and coding
agents alike.

## Send a change

1. Install gs: `curl -fsSL https://gitstack.sh/install.sh | sh`
2. Sign in: `gs login`
3. Clone: `gs clone alethi-dev/gitstack`
4. Commit on a branch, then run `gs submit`.

`gs submit` pushes your stack to your own lane in the repository, shown as
`@you/branch`, and prints its review page. A maintainer reviews it there and
lands it. If you are planning a larger change, open an issue first so we can
agree on the approach before you write it.
[Contributing through a lane](https://gitstack.sh/docs/contributing-through-a-lane)
covers lanes in detail.

## Pull requests on GitHub

You can also open a pull request on the GitHub mirror. GitStack imports it as
a stack, and a maintainer reviews and lands it on GitStack. The GitStack App
comments on the pull request with a link for agreeing to the CLA.

## The CLA

Before a maintainer can land your first change, you agree to the Contributor
License Agreement in [CLA.md](CLA.md). You keep the copyright in your work,
and the agreement gives Alethi LLC a license to use it and to license it to
others. `gs submit` prints the review page where you agree, or you can read
it and agree from the terminal:

```sh
gs cla
gs cla agree
```

The land matches each commit's author email to your account, so commit with
an email on your GitStack account or with your noreply address
(`<handle>@users.noreply.gitstack.sh`, or your GitHub noreply address when
your account is connected to GitHub).

## Licenses

The server is licensed under AGPL-3.0. `gs` is licensed under Apache-2.0,
along with every package it imports (`internal/gs`, `internal/protocol`,
`internal/manifest` and the rest of its import graph, listed in
[LICENSING.md](LICENSING.md)). Code in those packages can't import server
code, because that would bring AGPL code into `gs`, and a test fails if it
does.

## Set up

You need:

- **Go**, at the version in the `toolchain` line of `go.mod`. The `go`
  command downloads it for you.
- **Bun**, at the version pinned in `ui/package.json`. It builds the UI
  bundle and the stylesheets.
- **mage**, the task runner: `go install github.com/magefile/mage@latest`.
- **Docker**, for the local Postgres and object store the sandbox and the
  tests use.
- **git**.

Then build and start a local server:

```sh
(cd ui && bun install)
mage ui build      # generate templates, bundle the UI, build the binaries
mage sandbox up    # a local server with seeded users and no sign-in
```

`AGENTS.md` has the project's conventions and the full set of sandbox
commands.

## Test

```sh
mage test                 # Go unit tests
mage test integration     # integration tests, for anything touching server or CLI behavior
mage ui test              # UI unit tests
mage ui e2e               # browser tests with Playwright
mage lint                 # the same lint CI runs
```

Before landing your stack, a maintainer starts CI on it, which runs the
build, the tests and the lint, and lands it once they pass.

## Generated files

Some files are generated from others. Edit the source and regenerate; CI
fails when a generated file doesn't match its source.

| Source | Generated | Regenerate with |
|---|---|---|
| `ui/views/*.templ`, `ui/components/*.templ` | `*_templ.go` | `go tool templ generate` |
| `internal/server/db/queries/*.sql`, migrations | `internal/server/db/*.sql.go` | `go run github.com/sqlc-dev/sqlc/cmd/sqlc@v1.30.0 generate -f internal/server/db/sqlc.yaml` |
| `ui/styles/app.css` | `ui/static/css/app.css` | `cd ui && bun run build:css` |

The generated Go files are committed. The built stylesheet is not, since the
build embeds it. Keep comments in `internal/server/db/queries/*.sql` to
ASCII, because sqlc miscounts offsets past a multibyte character and cuts
the generated SQL short.

## Shape a change as a stack

In GitStack, a branch holds a stack of small reviews that land bottom-up. Keep each review to one idea, with a title that says what it does
(`billing: proration service`, not `part 2`). A review doesn't need to build
on its own, but the top review of each batch that lands must pass CI.

Answer review comments with `gs commit --resolves` or `gs amend --resolves`.
Make every change to history with gs, since a raw `git commit` or
`git rebase` moves commits the stack's record still points at. If you work
with a coding agent, `gs skill install` gives it the full workflow guide.

## Dependencies

Use the dependencies already in the tree where you can, and ask in an issue
before adding one. A new dependency needs a license that fits where it goes:
Apache-2.0 compatible for anything `gs` imports (MIT, BSD and Apache-2.0 are,
copyleft licenses aren't), and AGPL-3.0 compatible for the server. When the
dependencies of `./cmd/gs` change, regenerate `THIRD_PARTY_NOTICES.md` with
`go run github.com/google/go-licenses@v1.6.0 save ./cmd/gs`.
