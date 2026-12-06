# The dev loop for parallel coding agents

Status: the items marked done below are built; the rest is future work.

Most changes to GitStack are made by coding agents, often several at once,
each in a worktree of its own (`gs worktree add`), on one machine with one
shared Postgres and MinIO under Colima. This doc looks at that loop as an
agent sees it: what holds up, what wastes time or breaks, and what to fix,
ranked by how much agent independence each fix buys for its cost.

It comes from one run of the loop in a fresh worktree while two other
agents were testing, a read of `magefiles/`, `test/`, `.github/` and
`.gitstack/policy.star`, and failure signatures that recur in agent
sessions.

## The loop, measured

The machine had 10 CPUs and 16 GiB of RAM, with Colima's VM at 4 CPUs and
4 GiB. Load average stayed between 20 and 57 during the run, because the
other two agents were running `mage test changed` and `mage test
integration`. Times are wall clock and rough.

| Step | Command | Time |
|---|---|---|
| Create a worktree | `gs worktree add <branch>` | 2 s |
| First build in it (warm Go cache) | `go build ./cmd/gs ./cmd/gitstack-server` | 50 s, mostly relinking the server under load |
| No-op rebuild | same | 2 s |
| One unit package | `mage test unit ./internal/manifest/` | 7 s |
| One integration test | `mage test integration -run '<one test>$'` | 34 s, about 25 s of it `TestMain` building gs and the server |
| One e2e spec | `GITSTACK_E2E_SPECS=<spec> mage ui e2e` | 25 s |
| Sandbox up, fresh | `mage sandbox up` | 70 s |
| Sandbox reload, nothing changed | `mage sandbox reload` | 26 s |
| Clone, carve, approve and land in the sandbox | `./dev/sandbox/gs-as ...` | about 6 s |
| Lint | `mage lint` | 34 s, about 5 CPUs |
| Sandbox destroy | `mage sandbox destroy` | 2 s |
| Remove the worktree | `gs worktree remove <branch>` | 8 s |

A cold loop, from new worktree to a verified change and teardown, is about
3.5 minutes of tool time at that load. The warm inner loop is "edit,
reload, drive with `gs-as`" or "edit, `mage test unit <pkg>`", 5 to 30
seconds a turn.

## What works

- **Sandboxes are isolated per worktree.** The port is a hash of the
  worktree path (20000-29999). Each sandbox has its own database
  (`gitstack_sandbox_<port>`), bucket prefix, auth profiles
  (`sandbox-<port>-<handle>`) and state under `dev/sandbox/`, and
  `checkSandboxPort` refuses a port someone else holds. A sandbox came up
  next to two live peers with no interference.
- **Teardown is complete.** `mage sandbox destroy` removes the server, the
  database, the bucket prefix, the profiles and the global git credential
  helpers.
- **gs against a sandbox works from inside an agent's sandbox.** The
  profile's `ca_file` lets clone, commit, carve, approve and land run with
  no keychain lookup.
- **The seed is rich.** Each sandbox has the demo repo, a two-review stack,
  three users, and stand-ins for GitHub sign-in, the GitHub App and
  Buildkite. `mage sandbox adduser|agent|rmuser` mint more identities.
- **Test hygiene is good.** `mage test` caps parallelism at half the CPUs,
  turns off git's fsync, hides the developer's git config, and skips
  macOS's slow git launcher. Each test package and each server-building
  test gets a database of its own.
- **`mage lint` is CI's lint job**, and `TestLintMatchesCI` keeps the two
  in step.
- **`gs worktree add` branches from freshly fetched `origin/main`**, whatever
  the primary checkout has checked out.
- **Main heals itself.** `push(p)` in `.gitstack/policy.star` reruns the
  checks after each land and reverts a land that breaks main.
- **One e2e spec runs in about 25 seconds** with `GITSTACK_E2E_SPECS`.

## What does not work

### Builds and tests need the agent sandbox turned off

`go build`, `go test`, `mage` and `golangci-lint` all write the shared Go
build cache, and gs writes git metadata under `.git/worktrees/<name>/`.
Inside an agent's sandbox both are blocked, so nearly every build, test
and gs write in a worktree fails once and is retried outside it. A
private `GOCACHE` works for a small `go test`, but mage compiles the
magefiles into the shared cache. None of this was written down for
agents until AGENTS.md gained a table of it (plan item 1). This doc
leaves the agent harness's own settings alone.

### Nothing limits CPU across runs

`mage test` caps one run at half the CPUs, so two runs take a half each
and a third overloads the machine. With `mage test changed` and `mage test
integration` running at once, load reached 57 on 10 cores and free memory
fell to about 140 MB. `mage ui test` and `mage ui e2e` had no cap at all.
Under that load a warm first build took 50 seconds.

### Hung tests hold a run for ten minutes

`panic: test timed out after 10m0s` recurs in agent sessions. Neither
`mage test` nor `mage test changed` set `-timeout`, so a deadlocked test,
or one starved by load, kept the agent waiting go test's full default per
package before anything printed. The packages that fail most are also the
slowest: `internal/server/httpapi`, `ui/server` and `test/integration`.

### Reload and integration runs redo work

`mage sandbox reload` runs templ, `bun install`, vite, the CSS build, the
budget check and `go build ./...` every time, even with nothing changed
(26 s). The integration `TestMain` builds gs and the server into a fresh
temp folder on every run, about 25 s even for one `-run` test.

### Seeding any state beyond the fixed seed is manual

Builders, policies, GitHub-linked state (issues, PRs, check runs,
webhooks), lanes, invites and plans have no seed command. An agent works
each one out through gs, the API or the UI, and there is no way to feed a
GitHub webhook event to a sandbox, so issue, PR and checks flows can only
be tested in Go tests.

### CI steps with no single local entry point

Templ drift, sqlc drift, the changelog test, the magefiles tests, the
secret scan, git-probes, vitest and e2e each need a command of their own.
`mage test changed` tests only the packages holding changed files, so it
misses reverse dependencies and the characterization goldens
(`ui/server/testdata/snapshots`, the `Characterize` tests), which has
failed CI before.

### Migration numbers still collide after landing

Nothing before landing checks a stack's new migration numbers against
main. Main now reverts such a land, but the stack still bounces.

### The shared Postgres and MinIO have no guard

`gitstack-pg` held about 260 databases, among them orphaned sandbox
databases and about 50 `notgst_sweeptest_*` databases. `TestSweepLeftovers`
makes one of those on purpose, a database the sweep must not touch, and it
leaked whenever the test was killed before its cleanup ran. `mage db down`
and `mage db reset` take out every other worktree's tests and sandboxes
with no warning: one-word commands an agent might run to fix its own
database.

### Orphans pile up

Of 27 sandbox auth profiles, two belonged to live sandboxes. The global git
config held credential helpers for the same dead ports. Destroy runs only
when an agent remembers it before removing the worktree, and nothing
sweeps what agents that died left behind.

### Guidance is split up

The facts an agent needs (which commands need the sandbox off, never
running gs from a subfolder, the characterization goldens, migration
renumbering) live partly in AGENTS.md, partly in the gs skill, and partly
in notes that fresh agents never see.

### A wrong working directory drives the wrong worktree

gs resolves its state from the working directory rather than the
repository top level (#195), mage's `repoRoot` uses the working
directory's top level, and the sandbox port comes from it too. A Bash
tool whose working directory drifted can silently drive another agent's
sandbox or branch.

## Plan

Ranked by agent independence gained over effort.

### Quick wins

1. **Write down what needs the agent sandbox off, and fold in the durable
   facts.** About 40 lines of AGENTS.md and 15 of the gs skill: what works
   sandboxed (read-only gs, gs against a sandbox through `gs-as`, curl
   with `--cacert`, a private `GOCACHE`), what does not (go, mage,
   golangci-lint, docker, `gs worktree add/remove`, gs writes in a gs
   worktree), and the subfolder hazard and characterization goldens.
   The table is done, in AGENTS.md ("Commands under an agent's OS
   sandbox"). The gs skill's part and the other facts are future work.
2. **Let mage run without `cd`.** A `GITSTACK_ROOT` override for
   `repoRoot`, or a small wrapper that runs `mage -d <wt>/magefiles -w
   <wt>`, so an agent can name its worktree by absolute path in one
   command. Done: mage's own `-d` and `-w` flags are enough, and AGENTS.md
   now says to use them.
3. **Cap `mage ui test` and `mage ui e2e`.** Done. Both pass go test the
   same `-p` and `-parallel` cap as `mage test` (half the CPUs,
   `GITSTACK_TEST_PROCS`), and vitest gets `--maxWorkers` of the same
   size. The e2e tests already run one at a time; the cap keeps it so.
4. **A machine-wide test slot lock.** Done. `mage test`, `mage ui test` and
   `mage ui e2e` each take one of two slots before they start: an `flock`
   on a file in the user's cache folder, which every worktree shares and
   the kernel releases when the process exits. A run that finds both
   slots busy prints who holds them and waits.
   `GITSTACK_TEST_SLOTS` changes the count; `0` turns the lock off.
5. **A migration number check before landing.** A policy rule or test that
   warns when a stack adds a migration number main already has. Future
   work.
6. **Sweep orphans.** Done. `mage sandbox gc [--dry-run]` removes the
   databases, bucket prefixes, auth profiles and git credential helpers of
   sandboxes that are gone. A sandbox is gone when no worktree of the
   clone has an env file naming its port and nothing listens on that
   port. Each sandbox database now records the env file that owns it, so
   a database made from here on is judged by that file even when it
   belongs to another clone. A database with clients connected is kept.
   `TestSweepLeftovers` now drops foreign databases that earlier killed
   runs left, once they are an hour old.
7. **Fail fast on hung tests.** Done. Each test binary gets `-timeout 5m`,
   about twice the slowest unit package's time. The integration suite, one
   binary of about 8 minutes on CI, gets 20m, or 5m with `-run`.
   `GITSTACK_TEST_TIMEOUT` or a `-timeout` flag of the caller's overrides
   it.
8. **Guard the shared Postgres.** Done. `mage db down` and `mage db reset`
   refuse while clients are connected to any database but this worktree's
   own sandbox databases, and name them; `--force` goes ahead anyway. The
   same guard for `mage minio down|reset` is future work.

### Medium investments

9. **`mage check [--quick|--full]`**, one local pre-land gate: changed
   packages with their reverse dependencies, templ and sqlc drift, the
   changelog test, the magefiles tests when magefiles changed, and lint;
   `--full` adds integration, vitest and e2e. It writes a small JSON
   report an orchestrator can read, and a test keeps it in step with
   `ci.yml` as `TestLintMatchesCI` does for lint.
10. **`mage test changed` with reverse dependencies and golden owners.** One
    `go list -deps -test -json ./...`, then the packages that import a
    changed one, plus the characterization tests when their inputs change,
    with a cap past about 15 packages.
11. **Incremental reload and integration.** Skip vite and CSS when nothing
    under `ui/` is newer than the bundle, skip templ when no `.templ` is
    newer than its output, drop the extra `go build ./...` from the
    sandbox path, and let the integration `TestMain` reuse binaries `mage`
    built once (`GITSTACK_TEST_BIN_DIR`). Keep a `--full` reload.
12. **Tie sandbox teardown to worktree removal.** `gs worktree remove`
    refuses while a sandbox server is alive in that worktree, or runs a
    repo hook first.

### Bigger investments

13. **A declarative sandbox scenario seeder.** `mage sandbox seed <scenario>`
    describing users, repos, stacks with approvals and CI results, a
    `policy.star`, builders, lanes, invites and a GitHub link with issues,
    PRs and check runs, run through the public API and gs so it exercises
    real code paths. A dev-auth-only `POST /_dev/github/events` would feed
    webhook payloads through the real handler. This is the largest gain in
    agent independence.
14. **Size or split the shared services.** A bigger Colima VM, or a second
    Postgres per heavy-test agent on a derived port
    (`GITSTACK_TEST_DATABASE_URL` already supports it). Measure first.
15. **Offload heavy suites to CI.** `gs review ci R<n>` on a pushed review
    already runs integration remotely; document it as the default for
    agents and keep local integration to one `-run` test while debugging.
16. **`mage doctor`**: load, free memory, disk, the VM's size, database and
    connection counts, orphaned sandboxes and worktrees, stale browser
    processes, tool versions against CI, and DNS reachability.

## How parallel agents collide

| Resource | Today | Fix |
|---|---|---|
| Sandbox port | Hash of the worktree path; a held port is refused | Already good; `sandbox gc` for leftovers (6) |
| Auth profiles, git credential helpers | Global, named by port; orphans accumulate | `sandbox gc` (6), teardown tied to worktree removal (12) |
| Postgres | One container, a database per sandbox and test package | gc (6), the down/reset guard (8), more headroom (14) |
| MinIO | One container, a prefix per sandbox | gc (6); the guard for minio is future work |
| CPU and memory | Half the CPUs per run, no limit across runs | Test slots (4), ui caps (3), offload (15) |
| Go and lint caches | Shared, which is what makes builds fast | Keep them shared; run mage without `cd` (2) |
| Working directory | One per agent shell | Absolute-path mage (2), gs resolving from the top level (#195) |
| Migration numbers | Picked by hand | A pre-land warning (5); main already reverts |
