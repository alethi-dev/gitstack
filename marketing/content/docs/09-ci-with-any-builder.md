---
title: CI with any builder
description: Run checks on any service with a webhook builder. GitStack posts a signed request for the checks policy.star asks for, and your service reports each result to the checks API.
section: guides
date: 2026-12-05
tags: [ci, webhooks, checks, api, builders]
---

# CI with any builder

GitStack has named [builders](/docs/builders) for GitHub Actions and
[Buildkite](/docs/ci-with-buildkite). Any other service, including one you
wrote or an [agent that reviews code](/docs/writing-an-agent-check), runs
checks as a **webhook** builder. Its contract is fixed:

- **Out:** GitStack sends each request for checks as a signed `POST` of
  JSON to a URL you choose.
- **In:** your service reports each check's result to the checks API with
  the builder's token.

`.gitstack/policy.star` names the checks and the builder that runs them.
GitStack asks for exactly those checks, and only results that answer its
request count toward a land.

## Add the builder

1. Open the repository's **Settings**, then **Builders**, and choose
   **Add builder**.
2. Enter a **Name**, such as `ci`. It is what `policy.star` calls the
   builder.
3. Pick the **Webhook** kind and enter the **Builder URL**, the HTTPS
   address GitStack posts requests to.
4. Set the **Timeout**: how long the builder has to report the checks a
   request lists. The default is 20 minutes, and the most is 24 hours.
5. Choose **Add builder**, then copy what GitStack shows:
   - **Signing secret**, to verify each request. It is shown once.
   - **Token**, which starts with `gsi_`. It is shown once. It can clone
     the repository and post checks.
   - **Checks API**,
     `https://gitstack.sh/api/v1/repos/<namespace>/<name>/commits/{sha}/checks`.

Then ask the builder for checks in `.gitstack/policy.star`, and land that
change as a review:

```starlark
def review(r):
    return [lgtms(1), check("lint", by = "ci"), check("test", by = "ci")]
```

## Requests

GitStack sends a request when a review becomes ready, when the ready line
moves, after a land, and on any other ref update `push(p)` asks checks
for (see [When GitStack asks](/docs/builders#when-gitstack-asks)). Each
request is one target and lists every check wanted from the builder
there:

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
    "stack": "billing",
    "ref": "refs/heads/billing"
  },
  "checks": [
    {"name": "lint", "labels": []},
    {"name": "test", "labels": []}
  ],
  "clone_url": "https://gitstack.sh/acme/api.git",
  "deadline": "2026-12-05T13:20:00Z"
}
```

| Field | Meaning |
| --- | --- |
| `delivery` | This send's id. It stays the same when the send is tried again. |
| `request` | The request's id. Every result that answers it names it. |
| `event` | `checks`, or `cancel` (see [Cancels](#cancels)). |
| `repo` | The repository, `<namespace>/<name>`. |
| `target.kind` | `batch` (the tip at a stack's ready line), `review` (one review's range) or `push` (a ref update outside a review). |
| `target.sha` | The full commit id to check. |
| `target.review` | On a `review` target, the review's id. |
| `target.base` | On a `review` target, the commit the review's range starts from: check `base..sha`. |
| `target.stack` | On a `batch` or `review` target, the stack's branch. |
| `target.ref` | The full ref: the stack's branch, or for a `push` target, the ref that moved, such as `refs/heads/main` or `refs/tags/v1.4.0`. |
| `target.before` | On a `push` target, the ref's commit before the update. |
| `checks` | The checks to run, at most 100. Each has a `name` and the `labels` it may report, as `policy.star` declared them. |
| `clone_url` | Where to clone from, with the token as the git password. |
| `deadline` | When a listed check with no result becomes an error: the request's time plus the builder's timeout. |

Fields that don't apply to a target are left out. The request's headers:

| Header | Value |
| --- | --- |
| `Content-Type` | `application/json` |
| `User-Agent` | `GitStack-Webhook` |
| `X-GitStack-Event` | The `event` field |
| `X-GitStack-Delivery` | The `delivery` field |
| `X-GitStack-Signature` | `t=<unix seconds>,v1=<hex>` |

Answer with any `2xx` status as soon as you have the request. GitStack
gives up on an answer after 10 seconds, follows no redirect and doesn't
read the body. Run the checks afterward, and report each one through the
checks API.

`gs review ci` and a maintainer's CI approval on a lane still send the
older build request: `"event": "review"` with `ref`, `sha`, `review`,
`stack`, `integration` and `clone_url` at the top level, and no `request`.
Results for it show on the review as information and never meet a
requirement.

## Verify the signature

`v1` is the hex HMAC-SHA256 of `<t>.<body>`, keyed with the signing secret,
where `<t>` is the `t` value and `<body>` is the raw request body. Check it
against the bytes you received, before parsing them. Each attempt is
signed when it is sent, so you can also refuse an old `t`:

```python
import hashlib
import hmac
import time


def verify(header: str, body: bytes, secret: str) -> bool:
    parts = dict(p.split("=", 1) for p in header.split(",") if "=" in p)
    t = parts.get("t", "")
    if not t.isdigit() or abs(time.time() - int(t)) > 300:
        return False
    mac = hmac.new(secret.encode(), t.encode() + b"." + body, hashlib.sha256)
    return hmac.compare_digest(mac.hexdigest(), parts.get("v1", ""))
```

## Cancels

When no target wants a request's checks any more, GitStack asks the
builder to stop. That happens when a push changes what `policy.star`
returns, when a newer push replaces the review's diff, and when someone
moves the ready line down, once the move's undo window has passed. A
request GitStack hasn't sent yet is never sent.

A cancel is the request's envelope again, signed the same way, with
`"event": "cancel"` and a `delivery` id of its own. The `request` field
names the request to stop. Stop its run if it still runs. A builder that
ignores cancels keeps working: the run goes to its end.

## Report results

Post each check's result to the checks API with the token, naming the
request it answers:

```bash
curl -sS -X POST "https://gitstack.sh/api/v1/repos/acme/api/commits/$SHA/checks" \
  -H "Authorization: Bearer $GITSTACK_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"request": "'"$REQUEST"'", "name": "test", "outcome": "running",
       "url": "https://ci.example.com/runs/812", "external_id": "812"}'
```

`$SHA` is `target.sha` from the request, the full lowercase commit id.
Post again with the same `request` and `name` when the check finishes: the
newest report replaces the one before. A result takes at most 20 reports.

| Field | Required | Meaning |
| --- | --- | --- |
| `request` | yes, to count | The `request` id this result answers. |
| `name` | yes | A check the request lists, one line of at most 100 characters. |
| `outcome` | yes | `running`, `pass`, `fail`, `cancelled`, `skipped`, or `error` when the builder broke rather than the code. |
| `labels` | no | Labels the check found, from those the request declared for it. |
| `findings` | no | What the check found, each on a line of the diff (see [Labels and findings](#labels-and-findings)). |
| `summary` | no | One line about the result, at most 300 characters, such as `12 failed of 340`. It shows under the check's name, as plain text. |
| `url` | no | The run's page, an `http` or `https` URL. The check links to it. |
| `external_id` | no | Your id for the run, at most 200 characters. |

What each outcome means for a land:

| `outcome` | The land |
| --- | --- |
| `running` | Waits. |
| `pass` | Counts the check as passing. |
| `skipped` | Counts the check as passing. |
| `fail` | Refuses, and names the check. |
| `error` | Refuses, and reads "1 check errored". **Rerun** on the review sends a new request. |
| `cancelled` | Counts the check as not reported. |

A check still `running` at the request's deadline becomes an error, so
always post a final outcome.

The API answers `201` with the check it recorded, and `"answered"`:
`true` when the result answers the request, `false` when it came after
the deadline. A late result is kept and shows as information only.

A report without `request` is taken only on a commit GitStack sent this
builder a request for, and it shows as information only: it never meets a
requirement, and it can't carry labels or findings.

Errors:

| Status | `code` | Why |
| --- | --- | --- |
| `400` | `bad_request` | The body isn't JSON, or is over 1 MiB. |
| `422` | `invalid_check` | A field is out of range: the name, the outcome, the URL, the length of `summary` or `external_id`, `error` without `request`, or labels or findings without `request`. |
| `422` | `invalid_result` | Labels or findings are over their [limits](#limits), or a finding is malformed. The message names the finding by its index. |
| `401` | `unauthorized` | The token is missing, or belongs to another repository. A GitHub Actions token that doesn't verify, or whose repository isn't the one the repo is mirrored to. |
| `403` | `token_scope` | The token lacks the `checks` right. |
| `403` | `oidc_required` | A GitHub builder's token. Its workflow posts with the run's GitHub Actions OIDC token (see [Builders](/docs/builders#github-actions)). |
| `403` | `oidc_mismatch` | A GitHub Actions token for another request: another commit, workflow or branch, or a request that isn't a GitHub builder's. |
| `403` | `forbidden` | A person's token or session. Only a builder's token can post checks. |
| `404` | `unknown_request` | This builder has no request with that id in the repository. |
| `404` | `unknown_commit` | The repository has no such commit. |
| `409` | `wrong_commit` | The request is for another commit. The message names it. |
| `409` | `not_listed` | The request doesn't list a check by that name. |
| `409` | `not_requested` | A report without `request` on a commit GitStack never sent this builder a request for. |
| `429` | `too_many_updates` | The result already took 20 reports. |
| `503` | `no_requests` | The server keeps no check results. |

The builder comes from the token, never from the body, so only the builder
`policy.star` named can meet its check. A GitHub Actions token names no
builder: the request it answers does, and the token counts only for that
one request.

## Labels and findings

A per-review check can tell the script more than pass or fail.
`policy.star` declares the labels a check may report, and reads them, with
its findings, as `r.checks[name]`:

```starlark
def review(r):
    reqs = [check("triage", by = "ci", per = "review", labels = ["docs-only"])]
    if "docs-only" not in r.checks["triage"].labels:
        reqs.append(lgtms(1))
    return reqs
```

The request lists each check's declared labels. A result keeps the ones
the request declared, each once, and drops any other.

A finding is one thing the check found, shown on its line in the review's
diff:

```json
{
  "request": "01JEK4Q0B9F7H1D4S6A2P8Y3KM",
  "name": "triage",
  "outcome": "pass",
  "labels": ["docs-only"],
  "findings": [
    {
      "key": "sqli:db/query.go:9f2c",
      "severity": "high",
      "path": "db/query.go",
      "line": 42,
      "message": "Query built from user input",
      "detail": "The id goes into the SQL text. Pass it as a parameter."
    }
  ],
  "summary": "Docs only; one finding"
}
```

| Field | Meaning |
| --- | --- |
| `key` | Your stable id for the finding, unique within the result. A dismissal applies to it while the review is open, so make it change when the flagged code does: the rule, the path and a fingerprint of the code. |
| `severity` | `high`, `medium` or `low`. Map your own levels onto these. |
| `path` | The file, repo-relative. Optional. |
| `line` | The line at `target.sha`. A line needs a path. |
| `message` | The problem in a few words. |
| `detail` | The rest: the risk, and what to do about it. |

GitStack cleans findings and summaries as it cleans a script's text:
control characters and text-direction controls become `�`. A detail keeps
its line breaks and tabs; in a message, summary, key or path they become
spaces. Any writer can dismiss a finding, and the script decides whose
dismissals count (see
[Writing an agent check](/docs/writing-an-agent-check#dismissals)).

## Limits

| Limit | Value |
| --- | --- |
| Checks one request lists | 100 |
| Labels a check declares, and a result carries | 20, each at most 40 bytes |
| Findings in one result | 100 |
| A finding's `key` | 1 to 200 bytes |
| A finding's `message` | 1 to 300 bytes |
| A finding's `detail` | 4 KiB |
| A finding's `path` | 1,000 bytes |
| Reports of one result | 20 |
| A report's body | 1 MiB |
| `summary` | 300 characters |
| `name` | 100 characters |
| `external_id` | 200 characters |
| `url` | 2,000 bytes |

## Retries and duplicates

When your URL doesn't answer `2xx` within 10 seconds, or the connection
fails, GitStack sends the request again: after 30 seconds, then waiting
twice as long each time, up to an hour between attempts, for 24 hours. A
redirect counts as a failure. A cancel is tried the same way, 8 times.

A send keeps its `delivery` id on every attempt. If a `delivery` you are
already running arrives again, keep the run you have. A new request for
the same checks (a rerun, or a later push) has a new `request` id, and its
results answer only it.

The builder's timeout runs from when GitStack made the request, retries
included: a check with no result by the `deadline` is an error.

## Test deliveries

**Send test** on the builder in **Settings**, **Builders** posts a signed
delivery with `"event": "test"` to the builder's URL and shows the status
it answered:

```json
{
  "delivery": "01JEK5A2T6W8Y0Z3B5D7F9H1JK",
  "event": "test",
  "repo": "acme/api",
  "clone_url": "https://gitstack.sh/acme/api.git"
}
```

Answer it with any `2xx` status. It asks for no checks.

## The token's rights

The token can clone and fetch the repository, including review commits a
plain clone doesn't download, and post checks. Use any username with it
as the git password. **New token** on the builder in **Settings**,
**Builders** makes a token with more rights and replaces the old one:

| Right | Lets the token |
| --- | --- |
| `checks` | Post checks. A webhook builder's token always has it. A GitHub builder's token never posts checks: its workflow uses the run's GitHub Actions OIDC token. |
| `tags` | Create tags on landed commits (see [gs tag](/docs/landing-and-cleanup#gs-tag) for the rules), by `git push` or `POST /api/v1/repos/<namespace>/<name>/tags` with `{"tag": "v1.4.0", "sha": "<full commit id>"}`. It can never move or delete one. |
| `branches` | Push the branches that match the patterns you give it, such as `release/*`. Never the default branch or a review branch. |
| `comment` | Post a comment on a review with `POST /api/v1/repos/<namespace>/<name>/reviews/<review id>/integration_comments` and `{"body": "<markdown>"}`, shown as the builder with a bot label. |

## Addresses GitStack won't deliver to

The Builder URL must use HTTPS, and can't carry a user name, password or
`#fragment`. GitStack refuses to deliver to these addresses, checked after
the name resolves, on every request:

- loopback, such as `127.0.0.1` and `::1`
- private networks: `10.0.0.0/8`, `172.16.0.0/12`, `192.168.0.0/16`,
  `fc00::/7`, and the shared range `100.64.0.0/10`
- link-local addresses, `169.254.0.0/16` and `fe80::/10`, which include
  the cloud metadata address `169.254.169.254`
- `fd00:ec2::254`, another cloud metadata address
- unspecified and multicast addresses

Requests don't go through a proxy set in the server's environment.

A self-hosted server whose builder is on its own network can allow private
addresses with `GITSTACK_CI_WEBHOOK_ALLOW_PRIVATE=true`. Loopback,
link-local and metadata addresses stay refused. See
[Configuration](/docs/self-host-configuration).
