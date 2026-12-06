---
title: "Quickstart: CI with Buildkite"
description: The shortest path from a repository with no CI to a land that waits for a Buildkite build.
section: guides
date: 2026-11-22
tags: [ci, buildkite, quickstart, landing]
---

# Quickstart: CI with Buildkite

This page takes a GitStack repository with no CI to one where every land
waits for a Buildkite build, step by step. It uses an example repository,
`acme/api`, and a Buildkite pipeline also called `api`, on Buildkite's
hosted agents. Swap in your own names as you go.
[CI with Buildkite](/docs/ci-with-buildkite) has the same steps with every
option, and the setup for agents you run yourself.

You need owner access to the repository and a Buildkite organization.

## 1. Add the pipeline file

Buildkite reads the steps from a file in the repository. Give each step a
`key`: the landing policy names a check by its step's key, so these two
steps are the checks `lint` and `test`. Each `if:` runs its step only when
GitStack's request lists it. The `env` block lets the agent clone from
GitStack, with the token step 5 stores:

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
variable when it uploads the file. Land the file as a review. Nothing
requires a check yet, so it lands at once:

```bash
gs switch -c buildkite
gs add .buildkite/pipeline.yml
gs commit -m "ci: Buildkite pipeline" --review -t "ci: Buildkite pipeline"
gs submit
```

## 2. Create the pipeline in Buildkite

In Buildkite, create a pipeline named `api`:

- **Repository**: the GitStack clone URL, `https://gitstack.sh/acme/api.git`.
- **Steps**: the same `env` block, and one step that runs
  `buildkite-agent pipeline upload`, which reads `.buildkite/pipeline.yml`
  from the commit being built. The agent clones before it reads anything
  from the repository, so the `env` block has to be here too:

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

If `acme/api` is public, make the pipeline public too (its **Settings**,
**General**), so contributors can read a build's log from the review.

## 3. Make an API token

Under your Buildkite user's **API Access Tokens**, make a token for the
pipeline's organization with the `read_builds` and `write_builds` scopes.

## 4. Add the builder in GitStack

In GitStack, open the repository's **Settings**, then **Builders**, and
choose **Add builder**:

| Field | Value |
| --- | --- |
| Name | `buildkite`, what `policy.star` calls it |
| Kind | Buildkite |
| Organization slug | Your Buildkite organization |
| Pipeline slug | `api` |
| API token | The token from step 3 |
| Timeout | 90 minutes, the default |

Choose **Add builder**. GitStack shows two values once, so copy both now:

- **Signing secret**
- **Token**, which starts with `gsi_`

The builder's row also shows its **Webhook URL**,
`https://gitstack.sh/hooks/buildkite/<id>`.

## 5. Store the token in Buildkite

In Buildkite, open **Agents**, then the cluster your hosted agents run in,
then **Secrets**. Add a secret named `GITSTACK_FETCH_TOKEN` with the
token as its value, and give it an access policy that names the `api`
pipeline. The `env` block reads it whenever git asks for a password, so
the token never shows in a build's environment or log.

## 6. Add the webhook in Buildkite

In Buildkite, open **Settings**, then **Notification Services**, and add a
**Webhook** with these settings:

| Setting | Value |
| --- | --- |
| Webhook URL | The webhook URL from GitStack |
| Token | The signing secret from GitStack |
| Token mode | Send the token as `X-Buildkite-Signature` |
| Events | `build.scheduled`, `build.running`, `build.failing`, `build.finished`, `build.skipped`, `job.started`, `job.finished` |
| Pipelines | `api` |

## 7. Require the checks

Name the checks in the repository's landing policy, `.gitstack/policy.star`.
`review(r)` makes every review wait for the two steps, and `push(p)`
builds the default branch after each land and reverts a land that turns
`test` red:

```starlark
# .gitstack/policy.star
def review(r):
    return [check("lint", by = "buildkite"), check("test", by = "buildkite")]

def push(p):
    if p.kind == "base":
        return [check("test", by = "buildkite", on_fail = "revert")]
    return []
```

With one builder in the repository, `by` can be left out. Land the policy
as a review. The policy that applies to a land is the one already on the
default branch, so this land doesn't wait for the checks it adds:

```bash
gs switch -c require-ci
gs add .gitstack/policy.star
gs commit -m "policy: require the Buildkite checks" --review -t "policy: require the Buildkite checks"
gs submit
```

## 8. Land a change

Make any change and submit it:

```bash
gs switch -c first-build
gs add README.md
gs commit -m "docs: say how to run the tests" --review -t "docs: say how to run the tests"
gs submit
```

## What success looks like

`gs submit` marks the review ready, sees that the checks haven't run on
its commit, asks Buildkite to build it, and waits:

```text
checks started on R12 (a1b2c3d); waiting for lint, test (Ctrl-C to stop)
```

In Buildkite, a new build of the `api` pipeline appears for that commit,
with `GITSTACK_EVENT=checks` and `GITSTACK_CHECKS=["lint","test"]` in its
environment. When both steps pass, `gs submit` lands the review:

```text
submitted R12 → main 9f3e2d1c4b5a6d7e8f90a1b2c3d4e5f6a7b8c9d0
```

On the review page, the required checks row shows both checks passing,
each linked to its Buildkite job. Right after the land, `push(p)` asks
Buildkite to build the new tip of `main` (`GITSTACK_TARGET=push`), and
`gs checks main` shows that build's checks. If `test` fails there,
GitStack retries the failed jobs once and reverts the land when they fail
again (see
[When the default branch goes red](/docs/ci-with-buildkite#when-the-default-branch-goes-red)).

In **Settings**, **Builders**, the builder's status reads **ok** once
the first webhook delivery arrives. If it still reads **no deliveries**,
check the webhook's URL, token and token mode. If a build fails to clone,
check the secret's name and its access policy, and that the pipeline's
own steps carry the `env` block.

In a stack of several reviews, push them as drafts while you work.
`gs stack ready` marks them ready, and only then does GitStack ask
Buildkite for their checks.

## Next

- [CI with Buildkite](/docs/ci-with-buildkite): your own agents, retries
  and cancels, what happens when the default branch goes red, and what
  each Buildkite state means.
- [Builders](/docs/builders): timeouts, statuses and which results count,
  for every kind of builder.
- [Moving from GitHub Actions](/docs/moving-from-github-actions): switch an
  existing repository over without a gap in its required checks.
- [CI with any builder](/docs/ci-with-any-builder): connect a builder
  GitStack has no connector for.
