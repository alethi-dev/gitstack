# GitStack Agent Notes

GitStack is a Git-backed source forge for stacked reviews. It should stay
dogfoodable for both humans and coding agents: small review slices, clear
stack state, and independently mergeable reviews on one branch.

## Project Choices

- Use Go for backend and CLI code.
- Use `urfave/cli/v3` for CLI commands.
- Use `graft` for dependency wiring.
- Use server-rendered HTML with htmx, plus Solid islands for interactive UI.
- Keep Git as the storage and transport substrate wherever practical.

## Working Style

- Prefer existing package boundaries and helper APIs over introducing new
  abstractions.
- Keep changes narrowly scoped and avoid unrelated cleanup in feature/fix
  commits.
- Do not revert user or generated work unless explicitly asked.
- Leave unrelated untracked docs, plans, and experiments alone unless the user
  asks to clean them up.
- Treat integration tests as the primary proof that the product workflow still
  works.
- Prefer existing Go and Node dependencies; do not add new dependencies
  casually.

## Architecture Map

- `cmd/gs` is the user-facing CLI; command implementations live in `internal/gs/*`.
- `internal/gs/skill` embeds the GitStack agent skill and is its source of truth;
  edit `internal/gs/skill/gitstack.md` to change it. `gs skill install` emits the
  embedded copy (stdout by default, or to a path) so agents can pick it up.
  Only a release gs refreshes an installed copy on its own, and never over a
  newer one; a dev build (worktree, sandbox) leaves `~/.claude` alone, and
  `GS_SKILL_REFRESH=off` turns the refresh off for any harness that runs gs.
  An explicit `gs skill install` from a dev build writes a dev copy; restore
  the released skill by running `skill install ~/.claude/skills/` with the
  released gs binary (Homebrew's), not one built from a worktree.
- `cmd/gitstack-server` is the server entry point.
- `internal/server/nodes/*` wires server dependencies (graft) and the hook/socket/http servers.
- `internal/server/httpapi` is the JSON API + git smart-HTTP transport layer.
- `internal/server/review/{store,refs,ops,aggregate,projection,diffmap,landing,policy}` holds the
  core review model: git-blob storage, ref/CAS primitives, operations, and read models.
- `internal/server/repos/*` holds the repo registry, path resolution, and the process-global
  per-repo write lock (`repolock`).
- `internal/manifest` is the branch manifest — the client-side source of truth for stack
  order and review tips.
- `internal/server/githubinbound/*` owns the local projection of a linked repo's GitHub
  issues, comments, and CI checks, plus the write-back path to GitHub (`internal/server/githubapp/*`
  owns GitHub App access for import and mirroring).
- `internal/server/identity/{auth,authz,sessions,users,githuboauth,devices,...}` holds
  authentication, authorization, and session/user state.
- `cmd/gsadmin` (with `internal/gsadmin/*`) is the operator CLI: read-only views into repo,
  server, and identity state plus the PostHog error/event history.
- `ui/server` renders server-side pages and JSON-backed view data.
- `ui/views` and `ui/components` hold templ templates.
- `ui/widgets` holds Solid islands.
- The public site (homepage, docs, blog, changelog, legal pages) is on the
  same stack: pages in `ui/views/site_*.templ`, handlers and routes in
  `ui/server/site*.go`, styles in `ui/styles/site*.css`. `marketing/` is a
  Go package of content and static files only: the docs and blog markdown
  in `marketing/content`, and `marketing/public` (installer, favicon,
  committed share cards; regenerate cards with `cd ui && bun run og`). See
  `marketing/README.md`. Repo and profile pages' share cards are drawn by
  the server on request (`ui/ogcard`, the same design in Go).
- `mage design kit` exports the real templ components as static previews
  for the claude.ai/design kit (`ui/designkit`, `ui/.design-sync`).

## Git Access Boundary

- All mutating git operations (CLI and server) go through subprocess `git`
  (`exec.CommandContext`), never go-git. go-git is used only for
  read-only object access on the git side (`internal/server/gitserver/local`).
  Do not introduce go-git writes.
- The server is split into app code and a git side
  (`docs/design/2026-09-30-scale-out.md`). App code (`internal/server/**`,
  `ui/server`, `cmd/gitstack-server`) reaches repos only through the
  `internal/server/gitserver` operations: plain data and streams keyed by
  `RepoID`, never a repo path, a lock or a git command. A name check is
  `repo.Validate`. The git side (`internal/server/gitserver/local`,
  `internal/server/hooks`) and the libraries it runs
  (`internal/server/review/**`, `internal/server/repos/**`,
  `internal/gitcmd`, `internal/codesearch`, `internal/syntax`,
  `internal/manifest`) touch repos directly, as do tests, fixtures and
  the `gs` CLI. Wiring (graft nodes, `New`
  defaults) constructs the in-process git side over the repo root.
- `mage lint` enforces it: depguard keeps `repolock`, `gitfile`, `gitcmd`
  and go-git out of app imports, and forbidigo bans `repo.Path` and the
  path-taking entry points of the review engine and repo libraries
  (`store`, `refs`, `landing`, `projection`, `policy`, `access`,
  `diskusage`, `mirrorgit`, `scratch`, `hooks/socket`, ...) in app code
  (`.golangci.yml`). When app code needs something new from a repo, add a
  minimal operation to the contract and implement it in
  `gitserver/local`; do not reach around it.
- Review data (records, op logs, stack descriptions, counters, land
  journals) is read through a `review/store` handle
  (`store.Open`) and written through `store.Apply`; it lives in Postgres
  (`review/reviewdb`), never in git refs. Pins, the manifest ref and the
  plumbing stay in git, in `review/refs`
  (`docs/design/2026-10-20-review-data-in-postgres.md`).

## Product Invariants

- Reviews are contiguous commit slices on a single branch.
- The branch manifest is the source of truth for stack order and review tips.
- Manifest review tips must remain ordered and consistent with the branch tip.
- `gs push` must keep branch and manifest updates consistent.
- Mid-stack commit/amend operations must rebase downstream reviews and remap
  manifest tips.
- Reviews land bottom-up unless the server explicitly supports another path.
- A linked GitHub repo is a mirror, not the system of record: GitStack stays
  authoritative. `githubinbound` projects GitHub issues, comments, and checks
  locally and writes local changes back, so people can stay in GitStack.

## Generated Files

- Do not edit generated `*_templ.go` files directly.
- Edit `.templ` files, then run `go tool templ generate`.
- Avoid committing generated UI bundles unless the repository policy or user
  request calls for it.

## UI Guidelines

- Prefer server-rendered HTML and htmx for pages, navigation, and forms.
- Use Solid only for interactive islands under `ui/widgets`.
- Keep Go DTOs and TypeScript contract types in sync.
- Avoid drifting toward a standalone SPA; the intended shape is SSR plus
  islands.
- Styling is Tailwind v4: tokens live in `ui/styles/app.css` `@theme`. The
  built stylesheet at `ui/static/css/app.css` is a generated artifact
  (`bun run build:css`, run by `mage ui build`) and is gitignored, not
  committed, like the vite bundle under `ui/static/dist`. Never edit it
  directly; rerun the build. Repeated utility patterns become templ
  components, not `@apply` blocks.
- Every page loads the same bundled stylesheets, so a root class is global.
  A selector may start at a class of 3 characters or fewer only under a
  scoping ancestor (`.hm-code .cc`); name a component's root after its
  family (`.cc-card`, `.hs-hero`). `mage lint` enforces this
  (`ui/scripts/check-css-scope.mjs`).
- The hand-written page scripts (`ui/static/*.js`) are the readable source;
  `bun run build` also writes minified copies to `ui/static/min/` (gitignored
  build artifact). The server serves a minified copy only while it matches
  the current source, so an unbuilt or stale checkout serves the source.

## Changelog

`changelog/*.md` is the curated, user-facing release notes: the help menu's
What's new panel and the public `/changelog` page. The entry format and its
rules live in `changelog/changelog.go`; `go test ./changelog/` enforces them.

- For every change, decide whether a user would notice it or act on it: a new
  page, control, setting, CLI command or flag, a changed workflow, or a fix to
  something they could hit. Refactors, tests, tooling, internal performance
  work, and small copy tweaks get no entry.
- For a user-facing change people will interact with, propose an entry to the
  user (title, summary, surface, and its weight) and add it only once they
  confirm. Never add one unasked.
- Add a confirmed entry in the same stack as the change, usually its top
  review, so it ships with the deploy that contains the feature.
- Pick the weight. Propose `quiet: true` unless the change is big: it lists
  the entry without lighting the help menu's dot. Leave it off for a big
  change, so the entry counts as new and lights the dot. `highlight: true` is
  for major launches only and also shows the one-time corner card. Never set
  both.
- Copy is plain and specific, with no hype and no em dashes; the summary is at
  most 160 characters. Check every claim against the code.

## Common Checks

- Go unit tests: `mage test` (`go test ./...` capped at half the CPUs; the
  integration suite is build-tagged `integration`, so it is skipped). While
  iterating, run `mage test changed [-run TestX]`: only the packages the
  branch changed, two at a time. CI runs the whole suite on land, so don't
  run it locally for a small change.
- Integration suite: `mage test integration [-run TestX]` (a few minutes; run it
  once before pushing, never alongside another full suite)
- Parallelism: `GITSTACK_TEST_PROCS=N` overrides the half-the-CPUs default.
- Timeouts: each test binary `mage test` runs gets `-timeout 5m`; the
  integration suite gets 20m, or 5m with `-run`. A hung test fails then
  with every goroutine's stack. `GITSTACK_TEST_TIMEOUT=15m` (or a
  `-timeout` flag of your own) changes it, `0` turns it off.
- Test slots: `mage test`, `mage ui test` and `mage ui e2e` each take one
  of two machine-wide slots (a lock file in the user cache folder, shared
  by every worktree), so a third heavy run waits instead of overloading
  the machine. A waiting run prints `waiting for a test slot` with the
  holders' worktrees and pids; don't kill them, they are peers' runs.
  `GITSTACK_TEST_SLOTS=N` changes the count, `0` turns the slots off.
- Prefer `mage test` over bare `go test`: it also skips git's fsync, hides your
  `~/.gitconfig` (no commit signing in fixtures, same config as CI), and on
  macOS runs the real git instead of the slower `/usr/bin/git` launcher.
- Storage core tests (`internal/storage/...`) and every test package that
  touches review data need Postgres: `mage db up` starts a `postgres:17`
  container (`gitstack-pg`) under the owner's Colima docker (run it outside
  the agent sandbox). Each test package makes a database of its own on it;
  `GITSTACK_TEST_DATABASE_URL` points tests elsewhere. Every worktree
  shares the container, so `mage db down` and `mage db reset` refuse while
  clients other than this worktree's own sandbox are connected; never pass
  `--force` to fix your own database. CI runs the same
  image as a service container (`.github/workflows/ci.yml`). Colima's clock stops while the Mac sleeps
  and jumps ahead on wake, so a storage test refused with a lease
  that "expired <minutes> ago by the database's clock" in a run spanning a sleep
  is the clock catching up, not a lease bug. Review data packages call
  `reviewdbtest.Main` from their `TestMain`, which wires their review data
  as the server's is wired; a new package whose tests read or write review
  data does the same.
- Every test package that opens an app database (`dbtest.Open`,
  `dbtest.OpenRW`, or a helper that calls them, such as
  `ui/server/testutil`) calls `dbtest.Main` from its `TestMain`; `Open`
  fails a test outside it. The app tables are in Postgres
  (`docs/design/2026-10-30-app-tables-to-postgres.md`), so these packages
  need `mage db up` too: `dbtest.Main` migrates a template database once
  a package and each `Open` copies it. A package that also touches review
  data composes the two: `os.Exit(reviewdbtest.Run(func() int { return
  dbtest.Run(m.Run) }))`. Raw SQL in tests is Postgres SQL (`$1`
  placeholders, `true` for booleans).
- The storage core is the server's only storage: repos in Postgres and a
  bucket (`GITSTACK_DATABASE_URL`, `GITSTACK_OBJSTORE`), each served
  from a cache under `GITSTACK_STORAGE_SCRATCH`, the one folder the server
  keeps on disk (its caches, lease holder id and instance lock; there is
  no data dir). Every sandbox runs it on a database of its own on
  `gitstack-pg` and a bucket prefix of its own on `gitstack-minio`; a
  sandbox from before that never ran the core is refused (`mage sandbox
  reset`). `mage storage e2e` is its end-to-end run (needs `mage db up`
  and docker, outside the agent sandbox). Git-side tests run on a core of
  their own (`repocachetest`; in `gitserver/local`, `onCore`): a fixture
  builds its repo in a plain folder, `Store`s it into the truth, sends
  later changes with `Pull`, and reads results from the cache (`Dir`).
  The tests of hook and review logic over plain repos (`hooks/socket`,
  `githubinbound`) take a lock per folder instead
  (`repolocktest.Folders`); with no backend installed every repolock
  call fails. Tests that build whole servers in parallel (`httpapi`,
  `ui/server`, `ui/e2e`, `review/aggregate`) take their repo root from
  `repocachetest.Root(t)` under
  `repocachetest.Route` in `TestMain`: each test gets a core and a
  database of its own, and its fixtures keep writing the repo's folder, which the router copies in.
  Runbook: `docs/operations/storage.md`.
- Lint: `mage lint` runs what CI's lint step checks: golangci-lint, `go vet`
  on magefiles/, then in ui/ `bun install --frozen-lockfile`, the format
  check, the CSS scope check and `bun run typecheck`. Every step runs and the
  error names each one that failed. Run it before landing. The step's tests
  are not in it: vitest is in `mage ui test`, and after changing magefiles/
  run `cd magefiles && go test -tags mage ./...`.
- UI tests: `mage ui test`
- Browser e2e: `mage ui e2e` (first time: `cd ui && bunx playwright install
  chromium`). CI runs e2e only on main, where a failure keeps that commit
  from deploying, so run it once before landing any stack. Doing it once at
  the landing tip covers the whole batch. While working on a few specs, run
  only those: `GITSTACK_E2E_SPECS="signup.spec.ts reauth.spec.ts" mage ui
  e2e` (space-separated file names; a harness test with none of them is
  skipped).
- UI build: `mage ui build`
- Regenerate DB queries after editing `internal/server/db/queries/*.sql` or migrations:
  `go run github.com/sqlc-dev/sqlc/cmd/sqlc@v1.30.0 generate -f internal/server/db/sqlc.yaml`.
  sqlc runs on its `postgresql` engine over `internal/server/db/migrations`;
  keep query comments ASCII, and pass a list as `db.TextList` (a JSON array
  the query reads with `json_array_elements_text`).
- Migrations must leave the build production runs working, since a
  rollback deploys it over the newer schema. Drop, rename or tighten a
  column or table in two deploys: a review that stops using it, then,
  once that is live, the migration, with `-- contract: R<that review>`
  in its header. The lint in `internal/storage/schemaver` fails a
  destructive migration without one, and `mage db compat` (CI's
  `migration-compat`) runs production's build over the new schema.
  `docs/operations/production.md`, "Schema changes: expand, then
  contract", has the details.
- Server state lives in Postgres, the database `GITSTACK_DATABASE_URL`
  names: the app tables (`internal/server/db`, goose migrations in
  `app_goose_version`, run behind the ready gate at startup), review data
  and the storage tables. The repos are there and in the bucket, with
  their caches under `GITSTACK_STORAGE_SCRATCH`.
- Container smoke test (requires Docker; builds the production image, runs
  the shipped `compose.yaml` on the storage core and asserts it boots healthy
  as a non-root user, takes a push and a land, and keeps the data across a
  recreated container and a backup restore): `./test/docker-smoke.sh`
- Releasing gs: land a review setting `Release` in
  `internal/buildinfo/release.go`, then `gh workflow run release -f
  version=X.Y.Z`. Full runbook (version choice, publish targets, failure
  recovery, and why releases must never commit to main) in
  `docs/operations/releasing.md`.
- CI is GitHub Actions on the GitHub mirror, on Blacksmith runners
  (`.github/workflows/ci.yml`), run only through the repo's GitHub Actions
  builder `gha`, which dispatches it with the checks a request lists; each
  job is a check of the same name and runs only when listed. `review(r)` in
  `.gitstack/policy.star` asks for `build-and-test`, `integration` and
  `lint` on a stack's tip at its ready line, plus `migration-compat` when
  the stack touches a migration; a review that changes only docs asks for
  less (`lint` for `docs/` and root markdown, `build-and-test` too for
  the site's pages and the changelog). `push(p)` asks for all three again
  on main after each land (red reverts the land), plus `git-probes` and
  `e2e`, which gate the deploy. `vulncheck` runs on the daily schedule
  (`docs/operations/required-checks.md`).
  `.github/ci-scope.sh` skips the code steps when nothing builds or tests
  what changed; a doc that a Go test reads goes on its `tested_docs` and
  the policy's `TESTED_DOCS`. gs
  releases run on `release.yml`. The Buildkite and webhook CI connectors
  are product features; this repo's own CI does not use them.
- Production deploys are manual: `mage deploy [sha] [--rollback]` runs
  `.github/workflows/deploy.yml`, which deploys a main commit whose ci.yml
  run passed, every job included, through Railway's API. Landing does not
  deploy; Railway's automatic deploy is off. The rules are in
  `cmd/proddeploy`.

### Commands under an agent's OS sandbox

Coding agents often run shell commands under an OS sandbox (Claude Code's
Bash sandbox, for one) that allows writes only inside the working folder
and a temp dir. This is what each kind of command needs here:

| Command | Under the sandbox | Why |
|---|---|---|
| Read-only `gs` and `git` (`gs status`, `gs stack`, `gs diff`, `gs log`, `git rev-parse`) | works | reads only |
| `gs` against your own local sandbox (`./dev/sandbox/gs-as`, `GS_PROFILE=sandbox-...`) | works | the profile's `ca_file` avoids the keychain, and the sandbox's state is in the worktree |
| `curl` to your local sandbox | works with `--cacert "$(mkcert -CAROOT)/rootCA.pem"` | the keychain trust store is blocked |
| `go build`, `go test` on a few packages | works with `GOCACHE=$TMPDIR/gocache` | the default build cache is outside the working folder; a private cache starts cold |
| `mage` (any target), `golangci-lint` | needs it off | they write the shared Go build cache, and many targets also run Docker |
| `gs worktree add`, `gs worktree remove` | needs it off | they write `.git/worktrees/` in the main checkout |
| `gs` writes in a `gs worktree add` worktree (`gs add`, `commit`, `amend`, `fetch`, `sync`, `push`, `submit`) | needs it off | the worktree's git metadata (index, `FETCH_HEAD`) lives in the main checkout's `.git/worktrees/<name>/` |
| `mage sandbox ...`, `mage db ...`, `mage minio ...`, Docker | needs it off | Docker's socket, and the shared Postgres and MinIO containers |
| Integration and e2e tests | needs it off | local binds, Unix sockets, subprocess git and temporary servers |

A failure with `operation not permitted`, `index.lock` or `FETCH_HEAD` on
one of the rows above is the sandbox, not a bug: rerun that command
outside it.

Run mage for a worktree from any folder as one command, without `cd`:
`mage -d <worktree>/magefiles -w <worktree> <target>`. mage then runs the
targets in that worktree, so its sandbox, port and state are the ones it
uses, and a harness rule matching `mage *` covers the call.

Integration tests exercise the real product workflow and are the main
confidence signal. They use local networking, subprocess Git, and temporary
servers, so run them with appropriate permissions when the sandbox blocks
binds or Git metadata writes.

## Local Sandbox & Dev Environment

Local dev is driven by `mage` (see `magefiles/`). Install once with
`go install github.com/magefile/mage@latest`.

**Sandbox** — ephemeral, no-auth, multi-user; for AI testing:

- `mage sandbox up` — build, start the server, seed a public repo with a
  two-review stack and users `dev`/`dev2`/`dev3`. Idempotent. Prints the
  login URL and per-user token paths. It needs Colima's docker: every
  sandbox keeps its review data in Postgres (`GITSTACK_DATABASE_URL`, a
  database of its own on `gitstack-pg`), and `up` runs `mage db up` for
  it, outside the agent sandbox.
- Each worktree gets its own state tree (`dev/sandbox/`) and its own port,
  derived from a hash of the worktree path (20000-29999) and baked into its
  `sandbox.env`, so multiple worktrees can run sandboxes concurrently with no
  shared registry. `mage sandbox status` prints the actual URL. If the port is
  held by another process, `up`/`reload` refuse rather than talk to someone
  else's server; move with `GITSTACK_SANDBOX_PORT=<port> mage sandbox reset`.
  A sandbox from before hashed ports (18481+) needs one `mage sandbox reset`.
- HTTPS: when mkcert is installed (`brew install mkcert && mkcert -install`,
  optional), the sandbox serves `https://127.0.0.1:<port>` with a per-worktree
  mkcert certificate in `dev/sandbox/server/tls/`, so browsers get HTTP/2 and
  are not held to HTTP/1.1's six connections per origin (each open review tab
  holds an SSE stream; past six, the next request hangs). Without mkcert or a
  trusted mkcert CA (e.g. Linux CI) it serves plain http and prints one note.
  Every `up`/`reload` re-checks: when the answer changes (mkcert installed or
  removed, `GITSTACK_SANDBOX_TLS` toggled) the sandbox switches in place,
  keeping repos, users, and reviews, and prints
  `sandbox: now serving https (was http)`. `sandbox.env`, the gs auth
  profiles, and the seeded checkout move with it, but URLs of the old scheme
  stop working, including the origin of any clone you made yourself
  (`git remote set-url origin <new url>/...`); `mage sandbox status` prints
  the current URL. Opt out with `GITSTACK_SANDBOX_TLS=off mage sandbox reload`,
  or require TLS with `=on` (fails without mkcert). The certificate renews
  itself on start within 30 days of expiry or when its names or CA change.
  `mage tls status` shows mkcert, CA trust, and the certificate's names and
  expiry; `mage tls renew` regenerates it (then `mage sandbox reload`). Go,
  Apple git, curl, and Chrome use the macOS keychain, so they trust it with
  no flags. Node does not: a Node script calling the sandbox (Playwright's
  `request` API, `fetch`) needs
  `NODE_EXTRA_CA_CERTS="$(mkcert -CAROOT)/rootCA.pem"`; pages driven inside
  the Playwright browser are fine.
- HTTPS from inside an agent sandbox: Claude Code's sandbox blocks the macOS
  trust service, and asking it there pops a "keychain cannot be found"
  dialog on the owner's screen. So on an https sandbox each user's gs auth
  profile records `ca_file` (mkcert's `rootCA.pem`): gs verifies the
  sandbox against that file alone, in pure Go, and passes git
  `http.<sandbox URL>/.sslCAInfo` for the git it runs, so `gs` (and the
  `gs-as` wrappers), including push and fetch, work from inside the
  sandbox with no keychain lookup. `up` and `reload` rewrite `ca_file`
  every time (it follows a moved CAROOT); if gs reports the CA file
  missing or empty, run `mage sandbox reload`. Raw `curl` or `git` run
  outside gs gets none of this; pass the CA yourself
  (`curl --cacert "$(mkcert -CAROOT)/rootCA.pem"`,
  `git -c http.sslCAInfo="$(mkcert -CAROOT)/rootCA.pem"`).
- `mage sandbox up --localhost` serves the sandbox at `localhost` instead of
  `127.0.0.1`, for passkey work: a WebAuthn relying party must be a domain,
  and `localhost` is one. The port and the listen address stay; the URLs,
  gs auth profiles, seeded clones and `state.json` switch in place as they
  do for the scheme, and old-host URLs stop working. The choice is kept
  across `up`, `reload` and `reset` until `--no-localhost`. A browser
  session at one host does not carry to the other.
- GitHub sign-in: the sandbox signs in with a stand-in for GitHub's OAuth
  app, served by the server itself (`GITSTACK_GH_OAUTH_MODE=local`, set in
  `startServer`; code in `internal/server/identity/githuboauth/fakegithub`).
  "Sign in with GitHub", "Continue with GitHub" on `/signup` and an invite,
  re-authentication and Settings, Sign-in methods, Add GitHub sign-in all
  go to its page at `/_dev/github/login/oauth/authorize`, which offers the
  accounts seen so far (`@octo-dev` and `@octo-reviewer` to start) and a
  form for another: a login, an optional numeric user ID (blank reuses the
  login's, else a new one), verified emails (the first is the primary) and
  unverified ones. Cancel answers as a person who declined. The accounts
  live in the server's memory: after a restart the page offers the first
  two again, and an earlier one signs in by its login and user ID. The
  server refuses the mode without `GITSTACK_DEV_AUTH`, and `check-config`
  does too. The browser
  e2e (`ui/e2e/e2e_test.go`) wires the same stand-in through
  `UseLocalGitHubOAuth`.
- Site dev mode: the sandbox serves the public site's docs and blog from the
  worktree's `marketing/content` (`GITSTACK_SITE_DEV_ROOT`, set in
  `startServer`), so a saved `.md` edit shows on the next request with no
  reload, `draft: true` pages render, and the article HTML carries
  `data-src-file`, `data-src-lines` and `data-src-asset` for the redline
  editing overlay. A server without dev auth ignores the variable.
- Teardown: `mage sandbox destroy` stops the server and removes `dev/sandbox/`
  plus its gs auth profiles; run it before `gs worktree remove`.
  `mage sandbox gc [--dry-run]` removes what sandboxes that are gone left
  behind (databases, bucket prefixes, auth profiles, git credential
  helpers): a port no worktree's env file names, with nothing listening
  on it and no client on its database. Each sandbox database records its
  env file, so a sandbox of another clone survives a gc run here once it
  has been up since that record existed.
- `mage sandbox firstboot` starts a self-host on its first boot, apart from
  the sandbox: empty database, no users, GitHub's local stand-in, so every
  page goes to the setup wizard. It prints the URL (localhost, for passkeys)
  and the setup token; `mage sandbox firstboot destroy` removes
  `dev/firstboot/`. It runs the core on a folder store, which it links to
  its database itself, as a self-host's does.
- Agent rules for concurrent work:
  - Run `mage sandbox` only from your own worktree, and drive only that
    worktree's sandbox (its `./dev/sandbox/gs-as`, its URL from `status`).
    Never reload, reset, or destroy a sandbox in another worktree or in a
    checkout another agent is using.
  - If `up`/`reload` refuses with "sandbox port N is held by another
    process", do not kill the holder: it may be a peer agent's live server.
    Find it with `lsof -nP -iTCP:N -sTCP:LISTEN` and
    `lsof -a -p <pid> -d cwd`. Stop it only when that cwd is a worktree that
    no longer exists (an orphan); otherwise move your own sandbox with
    `GITSTACK_SANDBOX_PORT=<free port> mage sandbox reset`.
  - Run `mage sandbox destroy` when you finish with a worktree, so no orphan
    server or auth profile outlives it.
- `mage sandbox adduser <handle> [role]` — mint a new user (default role
  `writer`); `mage sandbox rmuser <handle>`; `mage sandbox users`.
- `mage sandbox agent <handle>` mints an agent token for an existing user
  (as `gs login --agent` does) into the profile `sandbox-<port>-<handle>-agent`
  and `dev/sandbox/users/<handle>/agent-token`; act as it with
  `./dev/sandbox/gs-as <handle>-agent <gs args...>`.
- Act as a user: `./dev/sandbox/gs-as <handle> <gs args...>` (or
  `./dev/sandbox/gs` for the default `dev` user). Agents hitting the HTTP
  API read `dev/sandbox/users/<handle>/token`.
- Sandbox identity is a real gs auth profile: `up`/`adduser` mint
  `sandbox-<port>-<handle>` in `~/.config/gs/profiles/` (the port keeps
  concurrent worktree sandboxes from colliding), and the wrappers are thin
  `GS_PROFILE=<profile> gs` shims — `GS_PROFILE=sandbox-<port>-dev2 gs stack`
  works without them. On an https sandbox the profile also carries
  `ca_file` (see HTTPS above). `rmuser` and `reset` delete the profiles
  they minted.
  A sandbox created before profiles existed still has HOME-based wrappers;
  run `mage sandbox reset` once to migrate it.
- `mage sandbox reload` (rebuild + restart, keep state),
  `mage sandbox status`, `mage sandbox logs`,
  `mage sandbox down` (stop, keep state),
  `mage sandbox reset` (wipe `dev/sandbox/` + fresh seed),
  `mage sandbox destroy` (wipe, no re-seed).

**Dev environment** — persistent, real dev GitHub App from
`.env.local.github` + `.secrets/`; for manual testing:

- `mage dev up` / `dev down` / `dev reload` / `dev status` / `dev logs`.
- Runs on its own port (from `GITSTACK_LISTEN`), so it coexists with a live
  sandbox. Log in via real GitHub OAuth in the browser. State persists across
  restarts. It runs the storage core on a folder store in
  `dev/devenv/server` unless `.env.local.github` sets `GITSTACK_OBJSTORE`;
  repos a dev env kept on its data dir before the core was the only
  storage do not show.
- If a second worktree's dev server finds the configured port already in use,
  it scans for a free one and runs browse-only — GitHub OAuth/webhooks target
  the canonical `GITSTACK_PUBLIC_URL` and only work on that one instance.
