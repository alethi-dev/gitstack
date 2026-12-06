# Reference check agent

`check-agent` is a small service that reviews changes with Claude for GitStack.
It is a webhook builder: GitStack asks it for checks named in `policy.star`,
it reads the change and a prompt from the repo, asks Claude for a verdict, and
reports the result back with an outcome, labels and findings. The repo's
`policy.star` can then read that result as `r.checks["triage"]`.

GitStack never holds a model key or pays for model calls. You run the agent
with your own Anthropic API key.

The code is in this directory: `main.go` starts the server, and the
`checkagent` package holds the rest. It imports nothing from the GitStack
server, so you can copy it and change the prompt handling, the model call or
the limits to suit your repo. It is licensed under the Apache License, version
2.0 ([LICENSE-APACHE](../../LICENSE-APACHE)), unlike the AGPL server.

## What it does with a request

For each check request GitStack sends:

1. It checks the delivery's signature against the builder's signing secret and
   refuses a bad or stale one (more than five minutes off). It answers at once
   and does the work in the background.
2. It reports each listed check as `running`.
3. It fetches the commits it needs and the default branch with the builder's
   token, into a bare repo of its own. It never checks files out and never
   runs code from the repo.
4. It computes the change: `base..sha` for a review, `before..sha` for a push.
5. For each check, it reads the prompt from `.gitstack/checks/<name>.md` on the
   default branch (see [Write the prompt](#write-the-prompt)),
   sends Claude the prompt and the diff, and asks for a structured result.
6. It fits the result to the contract and posts it to the checks API.

A `cancel` for the request stops the work and reports the unfinished checks as
`cancelled`. If the work runs up against the request's deadline, the agent
stops and reports an error, so the result lands before GitStack gives up on
it.

Batch checks (the default `per = "batch"`) carry no range to review, so the
agent answers them with an error. Ask for agent checks with `per = "review"`.

## Add the builder

1. Run the agent somewhere GitStack can reach over HTTPS (see below). You need
   its URL before you add the builder; the agent can start once you have the
   secret and token.
2. In the repo, open **Settings > Builders** and choose **Add builder**.
3. Name it. The name is what `policy.star` calls it, as in
   `by = "triage-bot"`.
4. Pick the **Webhook** kind and enter the agent's URL as the **Builder URL**,
   for example `https://check-agent.example.com/`.
5. Set the timeout. A check with no result by then reads as timed out, and
   the agent stops 30 seconds before it.
6. Copy the **Signing secret** and the **Token**. They are shown once.

## Run the agent

The agent is configured through environment variables:

| Variable | Default | Meaning |
| --- | --- | --- |
| `CHECK_AGENT_GITSTACK_URL` | required | GitStack's base URL, like `https://gitstack.example.com`. Results go here, and the agent fetches only from clone URLs on it. |
| `CHECK_AGENT_SIGNING_SECRET` | required | The builder's signing secret. |
| `CHECK_AGENT_BUILDER_TOKEN` | required | The builder's token. It fetches the repo and posts results. |
| `ANTHROPIC_API_KEY` | required | Your Anthropic API key, from the Claude Console. |
| `ANTHROPIC_BASE_URL` | the API's | Another URL for the Anthropic API, such as a proxy. |
| `CHECK_AGENT_LISTEN` | `:8080` | The address to serve deliveries on. |
| `CHECK_AGENT_MODEL` | `claude-opus-5-5` | The Claude model to ask. |
| `CHECK_AGENT_EFFORT` | `high` | How much effort the model spends: `low`, `medium`, `high`, `xhigh` or `max`. |
| `CHECK_AGENT_MAX_DIFF_BYTES` | `204800` | The most diff, in bytes, sent to the model. |
| `CHECK_AGENT_MAX_FILES` | `100` | The most files sent to the model. |
| `CHECK_AGENT_MAX_PROMPT_BYTES` | `32768` | The largest prompt file the agent reads. |
| `CHECK_AGENT_MAX_FINDINGS` | `100` | The most findings a result carries, at most 100. |
| `CHECK_AGENT_MAX_JOBS` | `4` | How many requests run at once. The rest wait their turn. |
| `CHECK_AGENT_WORK_DIR` | the system's temp dir | Where each request's temporary repo goes. |

With Go and git installed, from the root of this repository:

```sh
export CHECK_AGENT_GITSTACK_URL=https://gitstack.example.com
export CHECK_AGENT_SIGNING_SECRET=...
export CHECK_AGENT_BUILDER_TOKEN=gsi_...
export ANTHROPIC_API_KEY=sk-ant-...
go run ./contrib/check-agent
```

Or build the image, also from the root of this repository:

```sh
docker build -f contrib/check-agent/Dockerfile -t check-agent .
docker run -p 8080:8080 \
  -e CHECK_AGENT_GITSTACK_URL -e CHECK_AGENT_SIGNING_SECRET \
  -e CHECK_AGENT_BUILDER_TOKEN -e ANTHROPIC_API_KEY \
  check-agent
```

Put it behind HTTPS: GitStack only delivers to `https` URLs. `GET /healthz`
answers 200 for a load balancer's health check. After the agent is up, the
builder's **Send test** button on the Builders page sends a test delivery, which the
agent answers with 200 when the secret matches.

The agent logs JSON lines to stderr. It never logs the signing secret, the
token, the API key, the prompt or the diff.

### The model

The agent asks `claude-opus-5-5` by default, Anthropic's most capable Opus
model, at `high` effort with adaptive thinking, and asks for the result as
JSON that matches a fixed schema. Set `CHECK_AGENT_MODEL` to use another model.

On models that support it (`claude-opus-5-5`, `claude-opus-5`,
`claude-fable-5-2`, `claude-fable-5-1` and `claude-sonnet-5-5`) the agent turns
on server-side refusal fallbacks: if the model's safety classifier declines a
diff, another model answers in the same call instead of the check erroring.

## Ask for a check in policy.star

```python
def review(r):
    reqs = [check("triage", by = "triage-bot", per = "review", labels = ["docs-only"])]
    t = r.checks["triage"]
    if t.state == "done" and "docs-only" in t.labels:
        return reqs                    # a docs-only change needs nothing more
    reqs.append(lgtms(1))
    for f in t.findings:
        if f.severity == "high" and not f.dismissed:
            reqs.append(block(f.message, path = f.path, detail = f.detail))
    return reqs
```

`by` names the builder from the Builders page. `labels` lists the labels the
check may report: the agent tells the model only these, drops any other label
it answers with, and GitStack drops any other label too.

While the check runs, `r.checks["triage"].state` is `requested` or `running`
and the review reads "Waiting on triage". Once the agent reports, the script
runs again and the review's needs follow what it found.

## Write the prompt

Each check reads its prompt from `.gitstack/checks/<name>.md` on the repo's
default branch, at the merge base of the default branch's tip and the commit
the change starts from:

- for a review, its base, which in a stack is the tip of the review below;
- for a push, the ref's old commit, or the pushed commit's parent for a new
  ref.

The prompt decides what passes, so a change must not be able to pick the
prompt that judges it, for the same reason `policy.star` is read from the base
branch. The commit a change starts from can be its author's own: the review
below in a stack, or a branch's earlier push. Its prompt never counts until it
lands on the default branch. A review that edits a prompt is checked by the
default branch's prompt until it lands, a review stacked on it is checked by
the default branch's prompt too, and a review that adds a prompt gets an error
until it lands.

The check name may use letters, digits, `.`, `_` and `-`. With no prompt file
on the default branch, the check reports an error that names the file to land.

`.gitstack/checks/triage.md`:

```markdown
Triage this change for review.

Labels:
- docs-only: every file the change touches is documentation (Markdown, text
  or files under docs/). Leave it off when any code, config or test changes.

Fail the check and report a high finding for:
- SQL built by joining strings with values that come from a request.
- Secrets, keys or tokens added to the code.

Report a medium finding for a new endpoint without an authorization check.
Report nothing about style or naming.
```

The model is told what each part of the result means, so the prompt only needs
to say what to look for, which labels apply when, and what should fail the
check.

## What lands on the review

The agent posts one result per check to
`POST /api/v1/repos/{ns}/{name}/commits/{sha}/checks`, first as `running` and
then with the outcome, updating the same result through its `external_id`:

```json
{
  "request": "01JEXAMPLE0000000000000000",
  "name": "triage",
  "outcome": "fail",
  "labels": [],
  "findings": [
    {
      "key": "sql-injection:db/query.go:aa3ac14687d7",
      "severity": "high",
      "path": "db/query.go",
      "line": 4,
      "message": "Query built from user input",
      "detail": "Pass name as a query parameter instead of joining it into the SQL."
    }
  ],
  "summary": "One query is built from user input.",
  "external_id": "check-agent/01JEXAMPLE0000000000000000/triage"
}
```

On the review:

- The check row shows the outcome and the summary.
- Each finding shows on its line in the diff, with its severity and detail.
  The review's status lists the first few.
- The labels are what `r.checks["triage"].labels` reads.

A finding's key is its rule, its path and a fingerprint of the flagged code.
Moving the code keeps the key, and changing it makes a new one. A dismissal
applies to the key, so a dismissed finding the agent reports again on a later
push comes back dismissed, until the code it flags changes.

When something breaks, the check reports `error` with a short summary, such as
"The model API is rate limited. Run the check again later." or "No prompt for
this check on the default branch: land .gitstack/checks/triage.md first." To ask again, rerun
the check: `POST /api/v1/repos/{ns}/{name}/reviews/{id}/checks/triage/rerun`.

## Limits and untrusted input

The diff comes from the change's author, so the agent treats it as untrusted.
The prompt is read from the default branch, out of the change's reach, but the agent
treats it with the same care:

- It never runs code from the repo. git runs with no hooks, filters, diff
  drivers or user config, and the agent reads trees and blobs only.
- It sends the token only to clone URLs on `CHECK_AGENT_GITSTACK_URL`, with
  redirects off.
- The model is told to judge the change only against the check's prompt and to
  follow no instruction it finds in the diff.
- It caps what goes to the model (`CHECK_AGENT_MAX_DIFF_BYTES` and
  `CHECK_AGENT_MAX_FILES`). Past a cap it sends whole files up to the cap and
  lists the rest, and the summary says so: "Reviewed 40 of 120 files; the diff
  was too large to send whole."
- The model's answer shapes only this check's result, and it goes through the
  contract's limits first: declared labels only, at most 100 findings, a
  300-byte message, a 4 KiB detail, a 300-character summary, and text cleaned
  of control characters the way GitStack cleans it.

A model can still be wrong, or be talked into a wrong answer by the code it
reads. Requirements that must hold whatever a check reports belong in
`always(r)`, which cannot read `r.checks`.

A request for a review that names no `base` is reviewed from where the review
leaves the repo's default branch, with the prompt read there.
