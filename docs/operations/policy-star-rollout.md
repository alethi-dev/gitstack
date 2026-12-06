# Rolling out policy.star checks on alethi-dev/gitstack

The stack that brings builders, check requests and `push(p)`
(docs/design/2026-12-05-policy-star-checks.md) also moves this repo onto
them:

- `.gitstack/policy.star` asks the builder `gha` for `build-and-test`,
  `integration` and `lint` before a land, and `push(p)` asks for them again
  on main after each land (`on_fail = "revert"`), plus `git-probes` and
  `e2e`.
- `.gitstack/policy.toml` is gone: its only key, `[checks] dispatch`, is
  retired.
- `.github/workflows/ci.yml` has no `push` or `pull_request` trigger. GitStack
  dispatches it with `request`, `checks`, `target` and `review`, and each job
  runs only when `checks` lists it.
- Main's `push(p)` run happens on main, once GitHub's main is at the
  landed commit. The mirror has just pushed it after the land, so that is
  the normal case, and the deploy gate (`cmd/proddeploy`), `ci-scope.sh`
  and `ci.yml`'s main-only cache save see a run of main as before.
- Only the commit's first `push(p)` request runs on main: the one that
  lists all five checks. A later request for the same commit lists fewer,
  such as auto-revert asking again for the checks that failed, and its run
  would succeed with the rest skipped, so it runs on
  `gitstack/ci/<request id>`. The deploy gate, `ci-scope.sh`'s choice of
  base and release.yml's "Did ci pass" step also count a run of main only
  when each of `build-and-test`, `integration`, `lint`, `git-probes` and
  `e2e` concluded success, never skipped.
- Every other request's run happens on a branch of its own on the mirror,
  `gitstack/ci/<request id>`, which holds exactly the commit the request
  tests. GitStack pushes that branch, dispatches only once GitHub has it,
  and deletes it when the request finishes, is cancelled or expires. A
  review below a stack's top runs its own tip this way.
- When main has already moved past the landed commit (a newer land came
  first), that commit's `push(p)` run goes on `gitstack/ci/<request id>`
  too. It still gates `push(p)` and the revert, but it doesn't make the
  commit deployable or save the Go cache, and `ci-scope.sh` runs every job
  in it. The newer commit's run on main does both, and deploying that
  commit ships this one too.
- A land between GitStack's look at GitHub's main and its dispatch makes
  the run on main test the newer commit. GitStack then marks the older
  request's checks errors instead of reading the run as a pass; Rerun asks
  again.

## Order

The server in production before this deploy has no GitHub Actions builder:
there, GitHub Actions is the repo's GitHub link, with no workflow to name,
and the builders table comes with this stack's migration 00041. So the
builder is added after the deploy, not before.

1. **Land the stack** on the server in production. That server still reads
   main's `policy.toml`, so it starts `ci.yml` on the stack's branch with no
   inputs. The new `ci.yml` runs its default set for a dispatch without
   `checks` (every Go job), and the land waits for `build-and-test`,
   `integration` and `lint` as before. Land nothing else until step 4.
2. **Run ci on main by hand**, once GitHub has the landed commit:
   `gh workflow run ci -R alethi-dev/gitstack --ref main`. Nothing else
   starts it now, and the deploy needs a passing run of that commit. With
   no `checks` input it runs every Go job, `e2e` and `vulncheck`.
3. **Deploy** the landed commit: `mage deploy status`, then
   `mage deploy <sha>`. The deploy waits for the run from step 2.
4. **Add the builder**, as soon as the new server is live. On
   alethi-dev/gitstack, Settings, Builders: kind GitHub Actions, name `gha`,
   workflow file `ci.yml`, timeout 60 minutes. The name must be `gha`, the
   name `policy.star` uses in `by`.
5. **Rebase open stacks** onto main (`gs review rebase --stack`). A stack
   branched before the land carries the old `ci.yml`, whose
   `workflow_dispatch` declares no inputs, and GitHub refuses a dispatch
   with inputs the file on that branch doesn't declare.
6. **Check it works.**
   - Mark a stack ready (`gs stack ready R<n>`). In GitHub Actions
     (`gh run list -R alethi-dev/gitstack --workflow ci --limit 5`) a run
     named `gitstack <request id>` starts on `gitstack/ci/<request id>`, at
     the stack's tip at its ready line, running
     `build-and-test`, `integration` and `lint` and skipping the rest. The
     review lists those three checks from `gha`.
   - Land it. `gs checks main` lists the five `push(p)` checks from `gha`,
     the first three marked to revert, and a `gitstack <request id>` run on
     main, at the landed commit, runs those five jobs. The ready line's
     `gitstack/ci/<request id>` branch is gone from GitHub once its run
     finished; one whose deletion was lost goes within the hour (the
     check-deadlines job's sweep), as do the old `gitstack/ci/R<n>`
     branches of the review CI runs. `mage deploy status`
     shows the commit as deployable once main's run passes.

## When the order goes wrong

- **The builder is missing after the deploy** (step 4 late or skipped).
  Each review's checks read "no builder named gha", so nothing lands.
  `push(p)` has no builder to ask, so main gets no CI and a red land is
  never reverted, and the deploy gate finds no run for what landed. To
  recover, add the builder, then run `gs checks run R<n>` on each waiting
  stack so it asks at once. For a main commit that landed meanwhile, run ci
  on main by hand (step 2) before deploying it.
- **The deploy comes before step 2.** `mage deploy` finds no `ci` run of the
  commit and refuses. Run step 2 and deploy again.
- **Another stack lands between steps 1 and 3.** The old server no longer
  finds a `policy.toml` and doesn't read `policy.star`, so that land needs
  no checks and nothing reverts it. Run ci on main by hand for its commit
  and look at the result before deploying it.
- **An old stack is not rebased** (step 5). Its check requests fail at
  dispatch, GitHub's 422 "Unexpected inputs provided", and the builder
  shows the failed delivery. Rebase the stack onto main; the planner asks
  again for its new tip.
- **The new server is rolled back.** The schema is safe for the old server,
  which never reads the new tables. That server finds no `policy.toml` and
  `ci.yml` has no `push` trigger, so nothing gates a land and main gets no
  CI. Land nothing until the new server is back, or land a review that
  restores `policy.toml` (`[checks]` with `required` and `dispatch`) and
  the `push` trigger on main.

## GitHub App permissions

The App needs nothing new. Dispatching a workflow, cancelling a run and
re-running failed jobs all take Actions read and write, which the App's
manifest asks for (`internal/server/githubapp/manifest.go`) and the
production installation granted for auto-revert's re-runs and the old
`[checks] dispatch`. Pushing and deleting each request's
`gitstack/ci/<request id>` branch takes Contents read and write, which the
mirror already uses, and pushing the new `ci.yml` through the mirror takes
Workflows read and write, which it also has ([github-app.md](github-app.md)).
