---
title: Moving from GitHub Actions
description: Replace a repository's GitHub Actions workflows with Buildkite, concept by concept, with no gap in the checks that gate landing.
section: guides
date: 2026-11-22
tags: [ci, buildkite, github-actions, migration]
---

# Moving from GitHub Actions

A GitStack repository mirrored to GitHub can run its checks on GitHub
Actions, through a GitHub Actions [builder](/docs/builders). This page
moves it to a Buildkite builder instead: what replaces each part of a
workflow, a converted example, and an order of changes that keeps a
required check in place at every step.

The split is the same as on GitHub. GitStack decides what runs, from
`.gitstack/policy.star`, gates landing on the results and issues the
builder's token. Buildkite runs the jobs on your agents and holds the
pipeline and its secrets. If your builder isn't Buildkite, the same plan
works with [CI with any builder](/docs/ci-with-any-builder).

## What replaces what

| GitHub Actions | On GitStack with Buildkite |
| --- | --- |
| `on: pull_request` | `check()` in `review(r)`. GitStack asks for a review's checks once it is ready (`gs stack ready`, or `gs submit`), and again when its diff changes. Pushing a draft starts nothing. `GITSTACK_TARGET` is `batch` or `review`. |
| `on: push` to the default branch | `push(p)` for `p.kind == "base"`, after every land. `GITSTACK_TARGET` is `push`. |
| `on: push` with `branches` | `push(p)` for `p.kind == "branch"`, matching `p.ref`. |
| `on: push` with `tags` | `push(p)` for `p.kind == "tag"`. Only new tags build, since a tag never moves. |
| `on: schedule` | A Buildkite pipeline schedule. Scheduled builds show as information only: they never gate a land or start an auto-revert. |
| `on: workflow_dispatch` | **New Build** in Buildkite, or its API. Those builds show as information only too. |
| A job, and the check name branch protection requires | A step with a `key`, required as `check("<key>", by = "buildkite")` in `policy.star`. The step runs only when `GITSTACK_CHECKS` lists it. |
| `needs:` | A `wait` step or `depends_on` in the pipeline. |
| `if: startsWith(github.ref, 'refs/tags/')` | `if: build.env("GITSTACK_REF") =~ /^refs\/tags\//`, or ask for the step only from `push(p)` when `p.kind == "tag"`. A tag build's branch is the tag's name, and Buildkite's own `build.tag` is empty. |
| `github.sha`, `github.ref`, `github.event_name` | `BUILDKITE_COMMIT`, `GITSTACK_REF`, `GITSTACK_TARGET`. `GITSTACK_REPO`, `GITSTACK_REVIEW` and `GITSTACK_STACK` name the repository, review and stack. |
| `runs-on` | The agent queue a step runs on (`agents: queue:`), on Buildkite's hosted agents or your own. |
| `actions/checkout` | The agent clones the pipeline's repository URL, the GitStack clone URL, with the builder's token as the git password. On hosted agents the token is a Buildkite secret (see [Set it up](/docs/ci-with-buildkite#set-it-up)). |
| `secrets.*` | Your agents' secrets. GitStack never sees them and puts none of its own in a build. |
| `GITHUB_TOKEN` with `contents: write`, to push tags | The token's `tags` right. It creates tags on landed commits and never moves or deletes one. A tag GitStack makes is pushed to the GitHub mirror too. |
| `GITHUB_TOKEN` with `contents: write`, to push branches | The token's `branches` right, limited to the patterns you give it. Never the default branch or a review branch. |
| `GITHUB_TOKEN` with `pull-requests: write`, to comment | The token's `comment` right: a review comment shown as the builder with a bot label. |
| `checks: write`, `statuses: write` | Not needed: Buildkite reports its builds to GitStack itself. A builder without a connector posts checks with the `checks` right. |
| Re-run failed jobs | Retry the job in Buildkite, or **Rerun** on the review for a check that errored or timed out. |
| `concurrency` with `cancel-in-progress` | GitStack cancels a build no review or ref update wants any more, such as an older tip of the default branch, and never one auto-revert is using. Leave Buildkite's **Cancel intermediate builds** off. |
| A step named `Setup: ...`, so auto-revert reads its failure as setup | Exit status `75` from the step's setup commands (see [When the default branch goes red](/docs/ci-with-buildkite#when-the-default-branch-goes-red)). |
| A red default branch, reverted by hand | `check(name, on_fail = "revert")` in `push(p)` for `p.kind == "base"`: GitStack retries the failed jobs once, then reverts the land that broke the branch. |
| The GitHub mirror | Optional. Buildkite builds from GitStack directly. |

The token's rights are set when you make it (see
[Writing back from a build](/docs/ci-with-buildkite#writing-back-from-a-build)).

## A worked example

A typical workflow lints and tests every pull request and every push to
`main`, and publishes a release for each `v*` tag:

```yaml
# .github/workflows/ci.yml
name: ci
on:
  pull_request:
  push:
    branches: [main]
    tags: ["v*"]

jobs:
  lint:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - run: make lint

  test:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - run: make test

  release:
    if: startsWith(github.ref, 'refs/tags/v')
    needs: [lint, test]
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - run: make release
        env:
          REGISTRY_TOKEN: ${{ secrets.REGISTRY_TOKEN }}
```

In Buildkite, with a pipeline named `api`, the same work is one file. The
checkout is the agent's, and `REGISTRY_TOKEN` comes from the agent's
secrets rather than the file. Each step runs only when GitStack's request
lists it:

```yaml
# .buildkite/pipeline.yml
steps:
  - label: "Lint"
    key: lint
    if: build.env("GITSTACK_CHECKS") =~ /"lint"/
    command: make lint

  - label: "Test"
    key: test
    if: build.env("GITSTACK_CHECKS") =~ /"test"/
    command: make test

  - wait

  - label: "Release"
    key: release
    if: build.env("GITSTACK_CHECKS") =~ /"release"/
    command: make release
```

The triggers move into `.gitstack/policy.star`, with a Buildkite builder
named `buildkite`. Reviews need both checks, the default branch builds
both after a land and reverts one that turns them red, and a `v*` tag
runs all three:

```starlark
# .gitstack/policy.star
CHECKS = ["lint", "test"]

def review(r):
    return [check(name, by = "buildkite") for name in CHECKS]

def push(p):
    if p.kind == "base":
        return [check(name, by = "buildkite", on_fail = "revert") for name in CHECKS]
    if p.kind == "tag" and p.ref.startswith("refs/tags/v"):
        return [check(name, by = "buildkite") for name in CHECKS + ["release"]]
    return []
```

## Switch over without a gap

Each policy change below lands as a review, and the policy that applies to
a land is the one already on the default branch. Every land along the way
is gated by at least one builder. The steps assume the GitHub Actions
builder is named `gha`.

1. **Add the Buildkite builder.** Land `.buildkite/pipeline.yml`, then
   create the pipeline and add the builder as in
   [Quickstart: CI with Buildkite](/docs/buildkite-quickstart), steps 1 to
   6. GitHub Actions still gates landing.
2. **Require both.** Ask both builders for each check:

   ```starlark
   # .gitstack/policy.star
   def review(r):
       return [
           check("lint", by = "gha"),
           check("test", by = "gha"),
           check("lint", by = "buildkite"),
           check("test", by = "buildkite"),
       ]
   ```

   Each land now waits for both, so you can compare the two on the same
   changes. A result counts only from the builder its check names, so
   neither can meet the other's check.
3. **Require only Buildkite.** Once the Buildkite checks have passed and
   failed where GitHub's did, drop the `gha` checks, and move any
   `push(p)` checks to `by = "buildkite"` as in the worked example.
4. **Remove the GitHub Actions builder and its workflow.** In
   **Settings**, **Builders**, choose **Remove builder** on `gha`. It asks
   first if the default branch's `policy.star` still names it. Then delete
   the files under `.github/workflows` in a review. GitHub stops running
   them once the mirror receives the change.
5. **Remove the GitHub mirror, if you don't need it.** Keep it if
   anything else reads the GitHub copy. Otherwise, in the repository's
   **Settings**, **GitHub**, choose **Remove mirror**. GitStack stops
   pushing to GitHub and stops importing its pull requests and issues;
   nothing on GitHub changes. Two things have to go first, and the
   section lists each one before you press the button:
   - Branches under `github_managed` in `[mirror]`. GitHub owns them, so
     remove them from the list in a review first.
   - Open reviews made from GitHub pull requests. Merge or close each pull
     request on GitHub, or abandon the review.

   Owners can also remove the mirror with
   `DELETE /api/v1/repos/<namespace>/<name>/mirror/github`, and mirror the
   repository again later with `gs repo mirror-github`.

## What doesn't carry over

- **Marketplace actions.** A `uses:` step has no Buildkite equivalent.
  Replace it with the command it wraps, a script in the repository, or a
  Buildkite plugin.
- **GitHub Releases, GitHub Packages and the GitHub Container Registry.**
  These are GitHub's hosting, not CI. The release step publishes wherever
  the repository chooses: a container registry, a package index, a file
  store.
- **Caches and artifacts** from `actions/cache` and
  `actions/upload-artifact`. Use Buildkite's artifacts and your agents'
  own caches.
- **Environments and deployment approvals.** Use Buildkite's block steps
  and its own permissions.
