# GET /api/v1/repos/{ns}/{name}/branches/{branch}/manifest

A branch's stack: its manifest (the order and tip of each review) joined
with the review records. `gs sync` and `gs stack` read it, and so do tools
that poll a branch for its open review. Needs read access to the repo.
`{branch}` is path-escaped, so `feature/flow` is sent as `feature%2Fflow`.

## Query parameters

| param     | meaning |
|-----------|---------|
| `signals` | `1`: open reviews also carry `lgtm_count`, `open_threads` and `approval`. Each costs a projection of the review's comments and LGTMs, so ask only when you show them. |

## Response

```jsonc
{
  "manifest": { "branch": "add-billing", "branch_tip": "9f2c...", "reviews": [ /* review_id, tip_sha */ ] },
  "reviews": [ /* each manifest review's record: id, title, status, patchsets, ..., checks_state, and
                   checks_started_at and checks_started_tip while a run GitStack started has not
                   reported (checks.md) */ ],
  "description": "Why this stack exists ...",
  "checks_dispatch": true,  // only when a land asks the builders for missing checks itself
  "automerge": false,       // absent when the server cannot say
  "automerge_state": {      // absent when the server cannot say
    "enabled": false,
    "expected_tips": { /* review id: tip, only while pinned */ },
    "disarmed": { /* why the server turned a pinned auto-merge off */ }
  }
}
```

`automerge_state` is described in [automerge.md](automerge.md#reading-the-state).

A branch with no stack, or whose whole stack has landed, answers
`{"manifest": null, "reviews": [], "description": ...}`.

`approval.owner_bypass` is the caller's own: it says whether this caller
may land past the approval policy, so two people can get different bodies
for the same branch.

## Conditional requests

Every 200 carries an `ETag`, a hash of its body. Send it back in
`If-None-Match` and an unchanged answer is `304 Not Modified` with no
body. It changes when anything in the body would: a push, a land or
abandon, a CI result, a policy change, the description or the automerge
flag (its pin and disarm reason included), and with `signals=1` a new or resolved thread or an LGTM (a reply
on an existing thread does not). With `signals=1` it is also per caller
where the body is (`owner_bypass`). The response stays `Cache-Control: private,
no-cache`, so every poll still reaches the server.

A 304 saves the transfer, not the work: the server builds the whole answer
before comparing, signals included. A gzipped response's ETag is weak
(`W/"..."`); send it back as is.

## Errors

| code               | status | when |
|--------------------|--------|------|
| `invalid_branch`   | 400    | `{branch}` does not path-unescape, or is not a git ref name (it carries revision syntax such as `~`, `^`, `:` or `@{`). |
| `branch_not_found` | 404    | The branch does not exist on the server, or its name is one no stack can use: a stack name is letters, digits, `.`, `_`, `/` and `-`, not starting with `-`, or a lane key `@<ulid>/<branch>`. |
| `not_found`        | 404    | A signed-in caller cannot read the repo, or it does not exist. An anonymous caller on a private repo gets a 401. |
