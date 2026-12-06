---
title: Builders
description: Name the services that run a repository's checks in its settings, and how GitStack asks them for checks and which results count.
section: guides
order: 7
date: 2026-12-05
tags: [ci, builders, checks, github-actions]
---

# Builders

A builder is a service that runs checks for a repository: a GitHub
Actions workflow, a Buildkite pipeline, or any service that takes a
webhook, such as an agent that reviews code. A repo owner adds each one in
the repository's settings under a short name. `.gitstack/policy.star`
names the checks a review needs and the builder that runs each one, and
GitStack asks that builder for exactly those checks:

```starlark
def review(r):
    return [lgtms(1), check("build-and-test", by = "gha")]
```

A repository with exactly one builder can leave out `by`. Each kind has a
page of its own: [CI with Buildkite](/docs/ci-with-buildkite),
[CI with any builder](/docs/ci-with-any-builder) for the webhook kind, and
[GitHub Actions](#github-actions) below.

## Add a builder

You need owner access to the repository.

1. Open the repository's **Settings**, then **Builders**, and choose
   **Add builder**.
2. Enter a **Name**. It is what `policy.star` calls the builder, as in
   `by = "gha"`: 1 to 32 lowercase letters, digits, `-` and `_`, starting
   with a letter or digit.
3. Pick its **Kind** and fill in its fields (below).
4. Set the **Timeout**, then choose **Add builder**.

| Kind | Fields |
| --- | --- |
| GitHub Actions | **Workflow file**: a file under `.github/workflows` with a `workflow_dispatch` trigger, such as `ci.yml`. The repository must be [mirrored to GitHub](/docs/repo-lifecycle). |
| Buildkite | **Organization slug**, **Pipeline slug** and an **API token** with the `read_builds` and `write_builds` scopes. |
| Webhook | **Builder URL**: the HTTPS address GitStack posts each request to. |

GitStack then shows the builder's **Token**, and for a Buildkite or
webhook builder its **Signing secret**. Copy them now: they are shown
once. **New token** and **New secret** on the builder make new ones and
retire the old.

A builder's name can't be changed, since `policy.star` refers to it. To
rename one, remove it and add it again. Removing a builder that the
default branch's `policy.star` uses asks first, and names the checks that
would have nothing to run them.

## Ask a builder for checks

`check(name, by = "...")` both requires a check and asks the builder for
it. The check's name is what the builder reports:

| Kind | A check is |
| --- | --- |
| GitHub Actions | A job, by the name GitHub reports for it: its `name:`, or its id when it has none. |
| Buildkite | A step, by its `key`. The pipeline's slug names the whole build. |
| Webhook | Whatever your builder posts. |

A `by` that names no builder of the repository makes the check impossible
to meet. The review page reads "Policy broken" and names the missing
builder, with an **Add builder** link for owners, and a land is refused
with `policy broken: no builder named triage-bot`. A check with no `by` in
a repository with several builders is refused the same way.

## When GitStack asks

GitStack asks only for checks that `policy.star` returns, and only for
reviews below the stack's [ready line](/docs/stacks-and-navigation#the-ready-line):

- **Batch checks** (`check(name)`, the default) run once on the tip of the
  ready line's top review, and count for every ready review below it.
  Moving the line up asks again on the new tip. A land below the line asks
  on its own top commit.
- **Per-review checks** (`check(name, per = "review")`) run once for each
  ready review, on its own range, when it becomes ready and again on each
  push that changes its diff. A rebase that leaves the diff alone keeps
  the result.
- **Push checks** come from `push(p)`, for every other ref update: the
  default branch after a land, tags and other branches.

A contributor's lane, or a review synced from a fork's pull request, gets
its checks only once a maintainer approves CI for that review at its
current tip. A pull request from a branch of the same repository gets
them like any ready review.

Each builder gets one request per commit or review range, listing every
check wanted from it there. When a check is no longer wanted (a push
changed what the script returns, or the ready line moved down), GitStack
cancels it. A check that errored or timed out has **Rerun** on the review
page, which sends a new request.

## Which results count

A result counts only if it answers a request GitStack sent: from the
builder the script named, on the requested commit, for a check the
request listed, from the run that request started. Runs started any other
way (a workflow's own `on: push` trigger, a manual run, a pipeline
schedule) show as information and never meet a requirement. `gs checks`
marks them `(not requested)`.

## Timeouts

Each builder has a timeout: how long it has to report the checks a
request lists. A listed check with no result by then is an error, and the
review reads "1 check errored" until it is rerun.

| Kind | Default |
| --- | --- |
| GitHub Actions | 60 minutes |
| Buildkite | 90 minutes |
| Webhook | 20 minutes |

The timeout is 1 minute to 24 hours (1440 minutes). Change it with
**Edit** on the builder.

## Status

The Builders list shows each builder's status, and which checks the
default branch's `policy.star` asks it for:

| Status | Means |
| --- | --- |
| **ok** | The last request reached the builder. |
| **no deliveries** | GitStack hasn't sent it anything yet. |
| **last delivery failed** | The last request didn't reach it. The row shows the error and when. |
| **broken** | The service refused the builder's credentials, such as a revoked Buildkite token. Give it new ones with **Edit** (a new API token, URL or workflow) or **New secret**, and the builder is ok again with its error cleared. Saving the same settings or a new timeout leaves it broken. |

A webhook builder has **Send test**, which posts a signed delivery with
`"event": "test"` to its URL and shows the status the URL answered.

## GitHub Actions

A GitHub Actions builder runs one workflow, which GitStack starts with
`workflow_dispatch`. For each request GitStack pushes a branch named
`gitstack/ci/<request id>` to the GitHub mirror, holding exactly the
commit the request is for, and dispatches the workflow on that branch, so
the run tests that commit. It deletes the branch once the request is done,
cancelled or expired. The server's GitHub App needs the **Actions: read
and write** permission.

The workflow needs no `on: push` trigger for `gitstack/ci/**`. Leave those
branches out of any push trigger: a run it started would answer no request
and never count.

The workflow takes four inputs:

| Input | Value |
| --- | --- |
| `request` | The request's id. |
| `checks` | The checks the request lists, as a JSON list of names: `["lint","build-and-test"]`. |
| `target` | `batch`, `review` or `push`. |
| `review` | The review's id for a `review` target, empty otherwise. |

It must set `run-name: gitstack ${{ inputs.request }}`: that is how
GitStack ties a run to its request. Give each job an `if:` so it runs
only when the request lists it:

```yaml
# .github/workflows/ci.yml
name: ci
on:
  workflow_dispatch:
    inputs:
      request: {type: string}
      checks: {type: string}
      target: {type: string}
      review: {type: string}
run-name: gitstack ${{ inputs.request }}

jobs:
  lint:
    if: contains(fromJSON(inputs.checks), 'lint')
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - run: make lint

  build-and-test:
    if: contains(fromJSON(inputs.checks), 'build-and-test')
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - run: make test
```

```starlark
# .gitstack/policy.star
def review(r):
    return [lgtms(1), check("lint", by = "gha"), check("build-and-test", by = "gha")]
```

GitStack reads the jobs' results from GitHub. A job that should report
labels or findings, such as an agent's review, posts its result to the
checks API instead, with its run's GitHub Actions OIDC token as the bearer
(see [Report results](/docs/ci-with-any-builder#report-results)). Don't
store the builder's token as an Actions secret: every workflow in the
mirror can read secrets, a review's included, and the builder's token
can't post checks. Runs from a fork's own workflows never count.

The job asks GitHub for a token with the GitStack server's URL as its
audience:

```yaml
  triage:
    if: contains(fromJSON(inputs.checks), 'triage')
    runs-on: ubuntu-latest
    permissions:
      id-token: write
      contents: read
    steps:
      - uses: actions/checkout@v4
      - run: ./review.sh > result.json   # {"outcome": "pass", "labels": [...], "findings": [...]}
      - name: Report to GitStack
        env:
          REQUEST: ${{ inputs.request }}
        run: |
          token=$(curl -sSf -H "Authorization: Bearer $ACTIONS_ID_TOKEN_REQUEST_TOKEN" \
            "$ACTIONS_ID_TOKEN_REQUEST_URL&audience=https://gitstack.sh" | jq -r .value)
          jq --arg r "$REQUEST" '. + {request: $r, name: "triage"}' result.json |
            curl -sSf -X POST "https://gitstack.sh/api/v1/repos/acme/api/commits/$GITHUB_SHA/checks" \
              -H "Authorization: Bearer $token" -H "Content-Type: application/json" -d @-
```

GitStack checks the token against GitHub's keys, and takes the post only
for the request the run answers: the token must name the repository the
repo is mirrored to, the request's commit, the builder's workflow file,
and the request's own branch, `gitstack/ci/<request id>`. A push of the
default branch that runs on the branch itself counts only from the run
named for its request. A post for any other request is refused with
`403 oidc_mismatch`.

A cancel stops the request's run on GitHub. **Rerun** dispatches the
workflow again with a new request.

Next: [Writing a landing policy](/docs/writing-a-landing-policy) covers
`check()`, batch and per-review checks, and `push(p)`.
