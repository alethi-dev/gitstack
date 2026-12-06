---
title: CI with Buildkite
description: Connect a Buildkite pipeline to a repository so its builds gate landing, on Buildkite's hosted agents or your own.
section: guides
date: 2026-11-22
tags: [ci, buildkite, checks, landing]
---

# CI with Buildkite

## What happens when you land

A Buildkite builder is a pipeline a repo owner adds in the repository's
settings under a short name, such as `buildkite`. `.gitstack/policy.star`
names the steps a review needs, and GitStack asks Buildkite to build
exactly those, on the commit the policy chose:

- **Batch checks**, the default, build once on the tip of the stack's
  [ready line](/docs/stacks-and-navigation#the-ready-line) and count for
  every ready review below it. A land below the line builds its own top
  commit.
- **Per-review checks** build each ready review's own range.
- **Push checks**, from `push(p)`, build the default branch after a land,
  and tags and other branches.

Pushing a draft review starts no build. `gs stack ready` moves the line,
and `gs submit` moves it up to what it lands. GitStack cancels a build no
target wants any more, such as an older tip of the default branch. If a
check with `on_fail = "revert"` fails on the default branch, GitStack runs
the failed jobs again, and reverts the land when they fail a second time.
Each build shows on the review as checks that link to the build in
Buildkite, and the repository's home page shows the default branch's
checks.

New to this? [Quickstart: CI with Buildkite](/docs/buildkite-quickstart)
walks through the same steps with an example repository. Moving a
repository off GitHub Actions? See
[Moving from GitHub Actions](/docs/moving-from-github-actions).
[Builders](/docs/builders) covers what every kind of builder shares.

## Set it up

You need owner access to the GitStack repository and a Buildkite
organization. These steps use Buildkite's
[hosted agents](https://buildkite.com/docs/pipelines/hosted-agents), which
need nothing installed. With your own agents, step 5 changes (see
[Your own agents](#your-own-agents)).

1. **Add the pipeline file.** Give each step a `key`: a check in
   `policy.star` is a step's key. The `if:` runs a step only when the
   request lists it. The `env` block lets the agent clone from GitStack
   (step 5 stores the token it reads):

   ```yaml
   # .buildkite/pipeline.yml
   env:
     GIT_CONFIG_COUNT: "1"
     GIT_CONFIG_KEY_0: credential.https://gitstack.sh.helper
     GIT_CONFIG_VALUE_0: >-
       !f() { test "$$1" = get || exit 0; echo username=buildkite;
       printf 'password=%s\n' "$$(buildkite-agent secret get GITSTACK_FETCH_TOKEN)"; }; f

   steps:
     - label: "Lint"
       key: lint
       if: build.env("GITSTACK_CHECKS") =~ /"lint"/
       command: make lint

     - label: "Test"
       key: test
       if: build.env("GITSTACK_CHECKS") =~ /"test"/
       command: make test
   ```

   Write `$$` where you mean `$`, since Buildkite reads a single `$` as a
   variable when it uploads the file. `GITSTACK_CHECKS` is a JSON list of
   the checks the request names, such as `["lint","test"]`. Land the file as a review. Nothing
   requires a check yet, so it lands at once.

2. **Create the pipeline in Buildkite.** Set its repository to the
   GitStack clone URL, such as `https://gitstack.sh/acme/api.git`. Give it
   the same `env` block and one step that uploads the file, since the
   agent clones before it reads anything from the repository:

   ```yaml
   env:
     GIT_CONFIG_COUNT: "1"
     GIT_CONFIG_KEY_0: credential.https://gitstack.sh.helper
     GIT_CONFIG_VALUE_0: >-
       !f() { test "$$1" = get || exit 0; echo username=buildkite;
       printf 'password=%s\n' "$$(buildkite-agent secret get GITSTACK_FETCH_TOKEN)"; }; f
   steps:
     - label: ":pipeline: upload"
       command: buildkite-agent pipeline upload
   ```

   Leave **Cancel intermediate builds** off: GitStack cancels the builds
   it no longer needs itself, and keeps the ones auto-revert is using. If
   the repository is public, make the pipeline public too (its
   **Settings**, **General**), so contributors can read a build's log
   from the review without a Buildkite account.

3. **Make an API token.** Under your Buildkite user's **API Access
   Tokens**, make one for the pipeline's organization with the
   `read_builds` and `write_builds` scopes.

4. **Add the builder in GitStack.** In the repository's **Settings**,
   **Builders**, choose **Add builder**. Name it (`buildkite`), pick the
   **Buildkite** kind, and enter the organization and pipeline slugs from
   the pipeline's URL (`buildkite.com/<organization>/<pipeline>`) and the
   API token. The timeout defaults to 90 minutes. Choose **Add builder**.
   GitStack shows two values once, so copy them now:
   - **Signing secret**
   - **Token**, which starts with `gsi_`

   The builder's row shows its **Webhook URL**,
   `https://gitstack.sh/hooks/buildkite/<id>`, which step 6 needs.

5. **Store the token in Buildkite.** In the cluster your hosted
   agents run in (**Agents**, then the cluster), open **Secrets** and add
   one named `GITSTACK_FETCH_TOKEN` with the token as its value.
   Give it an access policy that names the pipeline. The `env` block
   reads it whenever git asks for a password, so the token never shows in
   a build's environment or log.

6. **Add the webhook in Buildkite.** In the organization's **Settings**,
   **Notification Services**, add a **Webhook**:
   - **Webhook URL**: the webhook URL from GitStack.
   - **Token**: the signing secret from GitStack, with **Send the token as
     X-Buildkite-Signature**.
   - **Events**: `build.scheduled`, `build.running`, `build.failing`,
     `build.finished`, `build.skipped`, `job.started` and `job.finished`.
   - **Pipelines**: the connected pipeline.

   The builder's status in GitStack changes from **no deliveries** to
   **ok** once a delivery arrives.

7. **Require the checks.** Name the steps in `.gitstack/policy.star` and
   land that change as a review:

   ```starlark
   # .gitstack/policy.star
   def review(r):
       return [
           lgtms(1),
           check("lint", by = "buildkite"),
           check("test", by = "buildkite"),
       ]
   ```

   With one builder in the repository, `by` can be left out. The policy
   on the default branch applies to a land, so this land doesn't wait for
   the checks it adds. The next one does.

## Your own agents

Agents you run take the token from an agent `environment` hook
instead of a Buildkite secret. Leave the `env` block out of the pipeline
then:

```bash
# Buildkite agent hook: hooks/environment
export GITSTACK_FETCH_TOKEN="$(cat /etc/buildkite-agent/gitstack-fetch-token)"
git config --global credential.https://gitstack.sh.helper \
  '!f() { echo username=buildkite; echo "password=${GITSTACK_FETCH_TOKEN}"; }; f'
```

The agents need to reach `gitstack.sh` over HTTPS. The token fetches every
commit of this one repository, review commits too. Unless you give it more
rights ([Writing back from a build](#writing-back-from-a-build)), that is
all it does.

## Landing and running checks

`gs submit` lands what passed. When the land's checks haven't run on its
top commit (a land below the ready line), it asks Buildkite for them and
waits:

```bash
gs submit
# checks started on R12 (a1b2c3d); waiting for lint, test (Ctrl-C to stop)
```

A failed check refuses the land and names the check. A job you retry in
Buildkite counts, since it is part of the build GitStack asked for. A
check that errored or timed out (the builder's timeout passed with no
result) has **Rerun** on the review page, which asks Buildkite for a new
build. A land never retries on its own.

Buildkite builds any commit it is asked to, so a lower review of a stack
can land by itself: `gs submit R12` builds R12's commit. GitStack never
builds a contributor's lane on its own, since the build runs on your
agents. A maintainer's approval of the lane's CI builds it.

A build GitStack asked for and no longer wants (the review changed, or
the ready line moved down) is cancelled. A cancelled build reads as no
result, so the next request builds the commit again.

## When the default branch goes red

`push(p)` names the checks the default branch builds after a land. A
check with `on_fail = "revert"` reverts the land that broke it:

```starlark
# .gitstack/policy.star
def review(r):
    return [lgtms(1), check("lint"), check("test")]

def push(p):
    if p.kind == "base":
        return [check("lint"), check("test", on_fail = "revert")]
    return []
```

When a revert check fails there, GitStack retries the failed jobs once.
If they fail again and the commit before the land passed, GitStack
reverts the land: it opens a `Revert: <title>` review and lands it at
once. A check without `on_fail` shows red on the branch and reverts
nothing. A `push(p)` that fails shows "policy broken" on the branch, runs
nothing and never reverts. See
[When a land breaks the branch](/docs/landing-and-cleanup#when-a-land-breaks-the-branch)
for every case.

Three things keep this from reverting a land that wasn't at fault:

- **Setup failures don't count.** A step that fails while it installs a
  tool or starts a service never tested the land. Have your pipeline's
  scripts exit with status `75` for those failures, and for nothing else.
  GitStack runs such a job again, and only comments if setup keeps
  failing. Any other exit status counts as a failure. A land that changes
  `.buildkite/` or a file setup reads (`go.mod`, `.nvmrc`, `package.json`
  and the like) counts its setup failures as failures, since it may have
  broken setup itself.
- **Cancelled builds don't count.** When a land moves the default branch
  while an older tip's build still runs, GitStack cancels that build. A
  cancelled build is no result. If a later build fails, GitStack builds
  the commits it needs again before it decides which land to revert.
- **Auto-revert's own builds are never cancelled.** That covers the build
  it is retrying, the builds of the commits it is checking, and the build
  of its revert.

## Builds for branches and tags

`push(p)` also covers pushes to other branches and new tags. `p.kind` is
`base`, `branch` or `tag`, and `p.ref` is the full ref:

```starlark
# .gitstack/policy.star
def review(r):
    return [lgtms(1), check("lint"), check("test")]

def push(p):
    if p.kind == "base":
        return [check("test", on_fail = "revert")]
    if p.kind == "branch" and p.ref.startswith("refs/heads/release/"):
        return [check("test")]
    if p.kind == "tag" and p.ref.startswith("refs/tags/v"):
        return [check("release")]
    return []
```

A review's branch never builds this way: it builds through its review. A
tag builds once, when it is made with
[gs tag](/docs/landing-and-cleanup#gs-tag), a push or the tags API. It
names a landed commit and never moves, and deleting it builds nothing.
`gs checks <rev>` shows a commit's checks, with `--wait` to wait for them.

## Writing back from a build

A Buildkite builder's token can clone and fetch the repository and
nothing else. **New token** on the builder makes a new one and retires
the old at once. A token with more rights, each limited to this
repository, comes from the integrations API,
`POST /api/v1/repos/{namespace}/{name}/integrations/{id}/fetch_token` with
`{"scopes": [...], "branches": [...]}`, where `{id}` is the builder's id
from `GET /api/v1/repos/{namespace}/{name}/builders`:

| Right | Lets the token |
| --- | --- |
| `checks` | Post check results with the checks API, `POST /api/v1/repos/{namespace}/{name}/commits/{sha}/checks`. |
| `tags` | Create tags on landed commits, by push or `POST /api/v1/repos/{namespace}/{name}/tags`. It can never move or delete one. |
| `branches` | Push the branches matching the patterns you give it. Never the default branch or a review branch. |
| `comment` | Post a comment on a review, shown as the builder with a bot label. |

Branch patterns are globs where `*` stays within one path segment, so
`release/*` covers `release/1.2` but not `release/1/hot`.

From a build, the token works with git and the API:

```bash
# tags right, on a build of the default branch:
# tag the landed commit and push the tag
git tag "v1.4.0" "$BUILDKITE_COMMIT"
git push origin "v1.4.0"

# comment right: comment on the review being built
curl -sS -X POST "https://gitstack.sh/api/v1/repos/$GITSTACK_REPO/reviews/$GITSTACK_REVIEW/integration_comments" \
  -H "Authorization: Bearer $(buildkite-agent secret get GITSTACK_FETCH_TOKEN)" \
  -H "Content-Type: application/json" \
  -d '{"body": "Coverage is 81%, down 2 points from main."}'
```

Every push a token makes is recorded in the admin audit log under the
builder. A branch a token pushes never starts a build on its own
pipeline, so a job that pushes a branch can't start itself again.

## Reference

### Check names

A check in `policy.star` is a command step's `key` (`lint`), or the
pipeline's slug (`api`) for the whole build. GitStack reports each keyed
step as a check, and the whole build as one named after the pipeline.
Steps without a key report only through the pipeline's check, since
their labels can change.

| In `policy.star` | Passes when |
| --- | --- |
| `check("api")` | The whole build GitStack asked for passed. |
| `check("lint")` | The `lint` step of that build passed. The land doesn't wait for the rest of the build. |

A result counts only from the builder the check names (or the
repository's only builder) and from the build GitStack started for the
request. A step that soft fails counts as passing. See the
[policy.star reference](/docs/policy-star) for `check()`.

### Build states

| Buildkite state | Check |
| --- | --- |
| `scheduled`, `running`, `failing`, `waiting`, blocked at a block step | running |
| `passed` | passing |
| `failed`, `not_run`, `waiting_failed` | failing |
| `canceled`, `canceling`, `skipped` | no result, so the next request builds it again |

A job reads the same way. A job that soft fails is passing, and one that
never ran (skipped, or broken by a failed dependency) has no result. A
step the request doesn't list and that skips itself with `if:` never runs
and is never asked for.

### What a build carries

Each build GitStack asks for has these in its environment:

| Variable | Value |
| --- | --- |
| `GITSTACK_EVENT` | `checks` |
| `GITSTACK_REQUEST` | The request's id. Results name it. |
| `GITSTACK_CHECKS` | The checks the request lists, as a JSON list of names: `["lint","test"]`. |
| `GITSTACK_TARGET` | `batch` (the tip at the ready line, or a land's top commit), `review` (one review's range) or `push` (a ref update `push(p)` covers). |
| `GITSTACK_REPO` | The repository, `<namespace>/<name>`. |
| `GITSTACK_REF` | The full ref the build is for: the stack's branch, or the pushed branch or tag. |
| `GITSTACK_REVIEW` | The review id, on `review` targets only. |
| `GITSTACK_BASE` | The commit a `review` target's range starts from. The build's commit is its end. |
| `GITSTACK_STACK` | The stack's branch, on `batch` and `review` targets. |
| `GITSTACK_DELIVERY` | This send's id, the same if GitStack sends it again. |

The build's branch is the stack's branch (the tag's name for a tag), and
its message is the review's title for a review target. Its meta-data
holds the builder's id, `gitstack_integration`, and the request,
`gitstack_request`. Only the builds GitStack asked for count: a build you
start in Buildkite, by hand, on a schedule or from a trigger, shows as
information only, and never gates a land or starts an auto-revert.
Retrying a job of a build GitStack asked for still counts.

GitStack never sees your agents' secrets, and puts none of its own in a
build.

### Webhook events

The build events (`build.scheduled`, `build.running`, `build.failing`,
`build.finished`, `build.skipped`) carry the pipeline's check, and the job
events (`job.started`, `job.finished`) each step's as it happens. Without
the job events, the steps' results arrive when the build finishes.
GitStack refuses deliveries that carry the token in plain text, and
ignores deliveries for other pipelines. It also reads builds still running
every few minutes, so a delivery that never comes doesn't leave a check
waiting for good. A listed check with no result by the builder's timeout
(90 minutes unless you change it) is an error.

### Setup exit status

Exit status `75` from a job says it failed while setting up. GitStack
counts a failed job as setup only when it exited `75`, or expired before
any agent ran it, and a build's check only when every failed job did.
Make sure nothing else in a job exits `75`, so a failure in your tests
never reads as setup.

### API token scopes

GitStack uses `read_builds` to find and read its builds, and
`write_builds` to create, retry and cancel them. It cancels only builds it
started.

### When the builder breaks

If Buildkite refuses the API token (it was revoked, or lost its scopes),
the builder shows as **broken**, its checks have no result, and a land
names it. Remove the builder and add it again with a new API token.
**Remove builder** removes it, its token and the checks it reported.

### Self-hosting

The connector works the same on a self-hosted server. The server needs
outbound HTTPS to `api.buildkite.com`, and Buildkite needs to reach the
server's webhook URL. `GITSTACK_CI_POLL_INTERVAL` sets how often running
builds are read again (default `2m`).

For a builder other than Buildkite, see
[CI with any builder](/docs/ci-with-any-builder).
