---
title: Checks from policy.star, run by builders
date: 2026-12-05
summary: policy.star now says which checks run and on which builder. Agent reviews can report findings, stacks have a ready line, and gs push prints verdicts.
surface: both
gs_version: 0.22.0
link: /docs/writing-a-landing-policy#checks
link_label: Checks in policy.star
---

`check("build-and-test", by = "gha")` in `.gitstack/policy.star` now both
requires a check and asks a builder to run it. Add builders in a repo's
**Settings**, **Builders**: a GitHub Actions workflow, a Buildkite pipeline,
or a webhook. Only results that answer GitStack's request count toward a
land.

![Settings, Builders with two builders: gha, a GitHub Actions builder that runs ci.yml for build-and-test, and triage-bot, a webhook builder for triage. Both show ok.](/assets/changelog/policy-star-builders.270303a4.png)

The review bar's status lists each requested check and the builder that
runs it. A check that errored has **Rerun**. Runs GitStack never asked for
are listed under **Not requested** and never count.

![The review bar's status open on R5, blocked by policy: the blocking finding Query built from user input in users.go, build-and-test errored on gha with a Rerun button, triage passing on R4 and R5, two findings, and a coverage run under Not requested.](/assets/changelog/policy-star-review-bar.850a8829.png)

A check runs once for a batch of reviews or once per review. A per-review
check can report labels and findings that the script reads, so an agent's
review can relax a rule or block on what it found. Findings show under
their line in the diff, and any writer can dismiss one with a reason; the
script decides whether a dismissal counts. `always(r)` adds rules no check
result can relax.

![A high-severity finding from triage-bot under line 13 of users.go: Query built from user input, with its detail and a Dismiss button.](/assets/changelog/policy-star-finding.227733ff.png)

`push(p)` names the checks for the default branch, tags and other
branches, and `on_fail = "revert"` reverts a land that turns one red.

Each stack has a ready line. New reviews are drafts until you run
`gs stack ready` or choose **Ready through here** on the web, and only
ready reviews run checks and notify reviewers.

![The stack sidebar with R4 and R5 ready and R6 and R7 drafts, and Ready through here on R6.](/assets/changelog/policy-star-ready-line.e503f2dc.png)

`gs stack` tags drafts `draft` and landable reviews `approved`, and
`gs push` prints each review's verdict; `--wait` waits for verdicts that
depend on a check. `gs checks main` shows a commit's checks.

The `[checks]`, `[ci]` and `[landing]` tables of `.gitstack/policy.toml`
are retired. A policy that still has them is invalid until they move to
`policy.star`; the error names the new spelling of each key.
