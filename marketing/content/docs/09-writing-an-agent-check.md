---
title: Writing an agent check
description: Run an agent's review as a check on a webhook builder. It reports labels and findings, and policy.star decides what they change, with an always(r) floor no agent can reach.
section: guides
date: 2026-12-05
tags: [agents, checks, policy, webhooks]
slug: writing-an-agent-check
---

# Writing an agent check

An agent's review is one more check. A webhook builder receives the
request, the agent reads the review's diff, and it reports a result with
labels and findings. `.gitstack/policy.star` reads that result and
decides what the review needs: a docs-only change might skip the human
LGTM, and a high-severity finding might block the land. A floor written
in `always(r)` applies whatever the agent reports.

GitStack holds no model keys and pays for no model calls. The agent runs
on your service, with your keys.

A reference agent implements this contract with a prompt from the
repository, read from the default branch so a change can never pick the
prompt that judges it, even through the review below it in a stack: see
[contrib/check-agent](https://github.com/alethi-dev/gitstack/blob/main/contrib/check-agent/README.md)
for how to run it. This page covers the contract it implements and the
policy side.

## Add the builder

In the repository's **Settings**, **Builders**, choose **Add builder**,
name it `triage-bot`, pick the **Webhook** kind and enter the agent's
HTTPS URL. Copy the **Signing secret** and the **Token**: they are shown
once. [CI with any builder](/docs/ci-with-any-builder#add-the-builder)
has the details.

## Ask for the check

A per-review check runs on each ready review's own range, and only a
per-review check's result is readable by the script. Declare the labels
the agent may report:

```starlark
def review(r):
    reqs = [check("triage", by = "triage-bot", per = "review", labels = ["docs-only"])]
    if "docs-only" not in r.checks["triage"].labels:
        reqs.append(lgtms(1))
    return reqs
```

`check("triage", ...)` both requires the check and asks `triage-bot` for
it. GitStack sends the request when the review becomes ready, and again
on each push that changes its diff.

## What the agent receives

The request is a signed `POST` to the builder's URL:

```json
{
  "delivery": "01JEK4Q0B9V5X2M7N3C8R6T1WZ",
  "request": "01JEK4Q0B9F7H1D4S6A2P8Y3KM",
  "event": "checks",
  "repo": "acme/api",
  "target": {
    "kind": "review",
    "review": "R12",
    "base": "4b5a6d7e8f90a1b2c3d4e5f6a7b8c9d09f3e2d1c",
    "sha": "9f3e2d1c4b5a6d7e8f90a1b2c3d4e5f6a7b8c9d0",
    "stack": "dana/tagline",
    "ref": "refs/heads/dana/tagline"
  },
  "checks": [{"name": "triage", "labels": ["docs-only"]}],
  "clone_url": "https://gitstack.sh/acme/api.git",
  "deadline": "2026-12-05T13:20:00Z"
}
```

The agent should:

1. Verify `X-GitStack-Signature` with the signing secret (see
   [Verify the signature](/docs/ci-with-any-builder#verify-the-signature)),
   and answer `2xx` at once.
2. Fetch `target.sha` from `clone_url`, with the token as the git
   password. The token can fetch any commit by id, review commits
   included.
3. Read the review's own change: `git diff <base>..<sha>`.
4. Post `running`, then the result, to the checks API.

## Report the result

Post to `/api/v1/repos/<namespace>/<name>/commits/<sha>/checks` with the
token, naming the request:

```json
{
  "request": "01JEK4Q0B9F7H1D4S6A2P8Y3KM",
  "name": "triage",
  "outcome": "pass",
  "labels": ["docs-only"],
  "findings": [
    {
      "key": "secret-in-docs:docs/setup.md:51e0",
      "severity": "high",
      "path": "docs/setup.md",
      "line": 14,
      "message": "Example shows a real-looking token",
      "detail": "Replace it with a placeholder such as gsi_example."
    }
  ],
  "summary": "Docs only; one finding"
}
```

- `labels` keeps only those the request declared for the check.
- A finding's `key` should change when the flagged code does: the rule,
  the path and a fingerprint of the code. A dismissal follows the key.
- `outcome` is `error` when the agent itself broke (the model timed out,
  say). The review page then shows "1 check errored" and offers **Rerun**.
- Post a final outcome before the request's `deadline`, or the check
  becomes an error.

The full field list, errors and limits are in
[Report results](/docs/ci-with-any-builder#report-results).

## Read the result in policy.star

`r.checks["triage"]` has the result: `state`, `outcome`, `labels`,
`findings`, `summary` and `url`. Before the agent reports, it reads as
`state = "none"` or `"requested"`, with no labels. This script relaxes the
review when the agent says the change is docs only, and turns its
high-severity findings into blocks:

```starlark
def review(r):
    reqs = [check("triage", by = "triage-bot", per = "review", labels = ["docs-only"])]
    t = r.checks["triage"]
    if t.state == "done" and t.outcome == "pass" and "docs-only" in t.labels:
        return reqs
    reqs.append(lgtms(1))
    for f in t.findings:
        if f.severity == "high" and not f.dismissed:
            reqs.append(block(f.message, path = f.path, detail = f.detail))
    return reqs
```

While the script has read a check that hasn't finished, the verdict is
provisional: the review page shows "Waiting on triage", with what it needs
now listed under "Needs now". `gs push` prints `waiting on triage`, and
`gs push --wait` waits until the check reports. A land that meets the current
needs still goes through.

## Keep a floor with always(r)

An agent can be wrong, or prompted into a wrong answer by the code it
reads. Put what must hold whatever it reports in `always(r)`. Its `r`
has no `checks`, so nothing a check reports can reach its requirements.
The review needs both functions' requirements:

```starlark
def always(r):
    reqs = [check("build-and-test", by = "gha")]
    if r.touches("internal/auth/**", "**/migrations/**"):
        reqs.append(lgtms(1, by = HUMANS, reason = "auth or schema"))
    return reqs

def review(r):
    reqs = [check("triage", by = "triage-bot", per = "review", labels = ["docs-only"])]
    t = r.checks["triage"]
    if t.state == "done" and t.outcome == "pass" and "docs-only" in t.labels:
        return reqs
    reqs.append(lgtms(1))
    for f in t.findings:
        if f.severity == "high" and not f.dismissed:
            reqs.append(block(f.message, path = f.path, detail = f.detail))
    return reqs
```

A docs-only review here skips the LGTM, but still needs `build-and-test`,
and a person's LGTM if it touches auth or a migration. The review page
tags those needs "always".

## Dismissals

Each finding shows on its line in the diff, with **Dismiss**. Any writer
can dismiss one, with any token, choosing a reason: false positive,
accepted risk or fixed elsewhere, plus optional text. The dismissal
applies to the finding's key while the review is open, and reopens if the
flagged line's code changes.

A dismissal re-runs the script, which sees who dismissed each finding and
why, and decides whether that counts:

| Field | Meaning |
| --- | --- |
| `f.dismissed` | Someone dismissed it. |
| `f.dismissed_by.handle` | Who. `dismissed_by` is `None` when the finding isn't dismissed. |
| `f.dismissed_by.agent` | They dismissed it with an agent token. |
| `f.dismissed_as` | `false_positive`, `accepted_risk` or `fixed_elsewhere`. |
| `f.dismissed_reason` | Their text. |

This script counts only a person's dismissal, and only a security
member's acceptance of a risk:

```starlark
SECURITY = ["alice", "bob"]

def counts(f):
    if not f.dismissed or f.dismissed_by.agent:
        return False
    if f.dismissed_as == "accepted_risk":
        return f.dismissed_by.handle in SECURITY
    return True

def review(r):
    reqs = [lgtms(1), check("triage", by = "triage-bot", per = "review")]
    for f in r.checks["triage"].findings:
        if f.severity == "high" and not counts(f):
            reqs.append(block(f.message, path = f.path, detail = f.detail))
    return reqs
```

Next: [Writing a landing policy](/docs/writing-a-landing-policy) covers
the rest of `policy.star`, and the [policy.star reference](/docs/policy-star)
lists every field. [Builders](/docs/builders) covers when GitStack asks
for checks and which results count.
