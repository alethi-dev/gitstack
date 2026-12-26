---
title: Working with coding agents
description: Set up coding agents to work in GitStack repos, with the gs skill, an agent identity and a worktree each, and decide where a person approves.
section: guides
date: 2026-12-08
tags: [agents, cli, policy]
---

# Working with coding agents

A coding agent works in a GitStack repository the way you do. It commits
with `gs`, carves its work into reviews, and pushes them for review. To
set up agents that run shell commands, give each one the skill that
teaches it `gs`, an identity of its own and a worktree, then write a
landing policy that says where a person approves.
[How GitStack works](/docs/how-gitstack-works) covers the ideas this page
builds on.

## Install the skill

The gs skill is a document an agent reads to learn the workflow.
`gs skill install` writes it out:

```bash
gs skill install ~/.claude/skills/
```

That writes `~/.claude/skills/gitstack/SKILL.md`, where Claude Code looks
for skills. When the path is a directory that exists or ends in `/`, the
skill goes to `<path>/gitstack/SKILL.md`; any other path is the file to
write. With no path, gs prints the skill to stdout, for an agent that reads
its instructions from somewhere else.

The skill teaches the agent to:

- Check whether a repository is GitStack's before anything else, and use
  plain git where it isn't.
- Make every write through `gs`. A table maps each git write to its gs
  verb: `git commit` to `gs commit`, a rebase to `gs amend` on the review
  it changes, `git push` to `gs push`.
- Commit in small steps, carve them into reviews with specific titles, and
  describe the stack.
- Answer review threads, and fix a lower review with `gs checkout r2` and
  `gs amend`.
- Read a refusal and run the `next:` command it prints.
- Leave some calls to you: turning on automerge, approving its own work,
  agreeing to a CLA, vouching for someone.

### Why raw git breaks a stack

GitStack records the tip commit of each review in the stack's manifest,
and `gs push` moves the branch and the manifest together. A raw
`git commit --amend` or `git rebase` rewrites commits the manifest still
names, and a raw `git push` moves the branch without it. After that, gs
commands fail or put commits in the wrong review. Agents learned git
everywhere else, so without the skill they reach for these first.
Read-only git (`git log`, `git diff`, `git show`) is fine.

### Keeping it current

gs stamps the copy it installs with its version and remembers where it put
it. Each time a released gs runs, it looks at every copy it installed, and
at `~/.claude/skills/gitstack/SKILL.md`:

- A copy from an older release that nobody edited is rewritten, with one
  line on stderr:
  `gs: updated gitstack skill (0.21.0 -> 0.22.0): /home/dana/.claude/skills/gitstack/SKILL.md`.
- A copy you edited stays as it is. gs reminds you at most once a day,
  naming the `gs skill install ... --force` that would replace it. The
  reminder prints only in a terminal, never under `--json` or `--plain`.
- A copy written by a newer gs is never replaced by an older one, and a gs
  built from source never rewrites or reminds.

The skill printed to stdout carries no stamp and isn't recorded, so gs
never updates it. Print it again after you upgrade gs.

Running `gs skill install` again over a copy gs wrote needs no flag;
`--force` replaces a copy you edited. To get the reminder without the
rewrite, add this to `~/.config/gs/config.toml`:

```toml
[skill]
auto_refresh = false
```

`GS_SKILL_REFRESH=off` in the environment turns the check off altogether,
for a harness that runs gs and must not touch the installed skill.

## Give the agent an identity

An agent can run gs with your own login, but then its pushes and LGTMs
look like yours. Sign it in with an agent token instead, under a profile
of its own:

```bash
cd ~
gs login --agent --profile agent --device-name laptop-agent
```

The browser page that approves the login lists the token as Agent. Run
the command outside any clone, because inside one `gs login` pins the
repository to the profile that just signed in, and every command there
would then act as the agent. `gs auth use default --repo` undoes such a pin.

Start the agent with `GS_PROFILE=agent` in its environment. `GS_PROFILE`
comes before a repository's pin, so the agent acts as `agent` while you
keep working as yourself in the same repository.

What the agent token changes:

- **Its pushes are an agent's.** In `.gitstack/policy.star`, `r.agent` is
  true for a review whose content an agent token pushed.
- **Its LGTMs are an agent's.** They count for `AGENTS` and `WRITERS`,
  never for `HUMANS`. It can't approve a review your account wrote, and
  it can't approve over or withdraw an LGTM you gave yourself; gs tells
  it to ask you instead.
- **It is still your account.** The reviews it opens are yours, so your
  own LGTM doesn't count on them, as on any review you wrote, unless the
  policy says `self = True` (see
  [Approve your agent's work yourself](#approve-your-agents-work-yourself)).
  Otherwise someone else with write access approves them. If you own the
  repository, the agent can land what you can land, unless the policy sets
  `AGENTS_BYPASS = False`.

The token shows under **Devices** in your settings with an **Agent** tag,
and **Revoke** there signs out that one token. `gs logout` revokes every
device token on your account, the agent's included.

[Repos & auth](/docs/repo-lifecycle#gs-login) covers the login handshake,
and [Configuration & files](/docs/configuration-and-files#auth-profiles)
how profiles are stored and picked.

### On a server or in CI

`gs login --agent` prints a code and a URL, and when it can't open a
browser it keeps waiting. On a remote machine, open the URL on any device
where you're signed in to GitStack and enter the code there.

Where you can't run a login at all, such as a CI runner, mint the token
on your own machine and hand it over in the environment:

```bash
gs login --agent --profile ci-agent --device-name ci-agent
gs --profile ci-agent auth token     # store the output as a CI secret
```

```bash
# on the runner, with GS_TOKEN set from the CI secret
export GS_SERVER=https://gitstack.sh
gs clone acme/payments
```

`GS_TOKEN` wins over every profile. gs sends it on API calls and gives it
to git for its own clones, fetches and pushes, and writes nothing to disk.
`gs whoami` names the account, and `gs login` and `gs logout` refuse to
run while it is set. See
[Tokens for scripts and headless machines](/docs/configuration-and-files#tokens-for-scripts-and-headless-machines).

An agent token can do anything your account can. For a scheduled job
that only proposes changes on one branch, give it a scoped token
instead: one repo, the branches you name, and an expiry. See
[Scoped tokens for CI](/docs/tokens-for-ci).

## How an agent reads gs

A command that leaves something to do ends with a `next:` line naming
the command that does it. A refusal prints the error and the fix:

```text
gs: local manifest diverged from server
  next: gs sync
```

`gs stack` ends with one too, such as `next: gs submit R12`. The skill
tells the agent to run it rather than improvise.

With `--json`, a command that supports it prints one JSON document on
stdout and sends its progress text to stderr. `gs review create --json`
prints `{"review_id", "url", "position", "push"}`; the other shapes are in
[CLI conventions](/docs/cli-conventions#json-output-and-errors). When a
command fails under `--json`, stdout stays empty and stderr ends with an
error envelope:

```json
{"error":{"code":"manifest_diverged","message":"local manifest diverged from server","hint":"gs sync"}}
```

`code` is a stable snake_case name, either the server's own code for a
refusal (`no_lgtm`, `behind_base`) or one of gs's (`not_signed_in`,
`uncommitted_changes`). `hint` is the `next:` command, empty when there is
none.

`--plain` prints stable, uncolored, untruncated text, for a command with
no JSON output or a script that reads lines.

gs exits 0 when a command succeeds and non-zero when it fails, and a few
commands answer a question with their exit status:

| Command | Exit status |
| --- | --- |
| `gs whoami` | Non-zero when signed out, when the server rejects the token, or when it can't reach the server. |
| `gs cleanup --dry-run` | 0 only when every review on the branch landed or was abandoned. |
| `gs checks --wait` | Non-zero when a requested check failed. |
| `gs policy check` | 1 when the script doesn't compile or fails on a review. |

## Run several agents at once

One checkout has one branch checked out, one index and one manifest. Two
agents in it move each other's HEAD (a `gs checkout r2` changes the files
the other is editing), stage each other's files, and a `gs amend` can
fold one agent's edits into the other's review. Give each agent a
worktree of its own:

```bash
gs worktree add billing-api
gs worktree add billing-ui
```

Each creates a branch from the freshly fetched default branch and a
linked worktree at `.worktrees/<branch>`, then prints `next: cd <path>`.
Start each agent in its worktree, and its stack lives on that branch.
`--base origin/release/1.x` starts the branch on another branch, which
the stack then lands into.

The worktrees share the clone's history and its profile pin, so give each
agent its identity with `GS_PROFILE` rather than a pin. When a stack has
landed, `gs worktree remove billing-api` removes the worktree and deletes
the branch. Use these over raw `git worktree add` and `remove`, which
create branches outside gs and can't tell that a squash-landed branch has
landed. See [gs worktree](/docs/stacks-and-navigation#gs-worktree).

## Work without a clone

To look around a repository or make a small edit, an agent needs no
clone. The `gs repo` commands take the repository as their first argument
and run from any directory:

```bash
gs repo search acme/payments "func Login"
gs repo cat acme/payments main:src/auth/login.go
gs repo symbols acme/payments Login
gs repo refs acme/payments Login --from src/auth/login.go --line 42
gs repo log acme/payments main -- src/auth
gs repo diff acme/payments main...fix-login --stat
```

To edit, the agent downloads the files, changes them with its own tools,
and commits them back:

```bash
gs repo get acme/payments main src/auth --into ./work
# the agent edits ./work/src/auth/login.go
gs repo commit acme/payments --from ./work --branch fix-login \
  -m "auth: reject empty passwords" --review -t "auth: reject empty passwords"
```

`commit` sends only the downloaded files that changed, plus any
`--add <path>` and `--delete <path>`. The server builds the commit on the
commit `get` recorded, so if the branch moved since then the commit is
refused (`branch_moved`) and the agent gets the files again. A commit
without `--review` adds a patchset to the top review; a review lower in
the stack needs a clone. No git hooks run, since there is no local
repository to hold them.

A clone is the better choice when the agent builds the code, runs tests
locally, or changes many files. `gs clone --partial acme/payments`
downloads old file versions only when a command needs them, and
`--sparse <folder>` checks out one folder of a large repository.
[Repos & auth](/docs/repo-lifecycle#read-a-repo-without-a-clone) lists
every flag.

## Keep a person in the loop

What a review needs before it lands is the repository's landing policy,
`.gitstack/policy.star`. Each recipe below is a complete `policy.star`;
combine them by appending to one `reqs` list. Before you push one, run it
against your current stack as if an agent token had pushed the reviews:

```bash
gs policy check --agent
```

[Writing a landing policy](/docs/writing-a-landing-policy) explains how a
policy works.

### A person approves agent changes

```starlark
def review(r):
    reqs = [lgtms(1)]
    if r.agent:
        reqs.append(lgtms(1, by = HUMANS, reason = "agent change"))
    return reqs
```

An agent's review reads `needs an LGTM (agent change)` in `gs stack`
until someone approves it with a person's token. An agent's LGTM counts
toward `lgtms(1)` but never toward the second rule. The person has to be
someone else with write access, since the agent's reviews are authored by
your account; the next recipe lets it be you. To ask for a person on every
review, whoever pushed it, return `lgtms(1, by = HUMANS)` alone.

A repository without a policy offers a version of this as the **Agents**
starting policy, under **Landing policy** in its settings, with **Open as
review** to propose it.

### Approve your agent's work yourself

Working alone, no one else can approve your agent's reviews. `self = True`
lets your own LGTM count on them, given with your own login (the web, or
gs under your profile), never with the agent's token:

```starlark
def review(r):
    return [lgtms(1, by = HUMANS, self = True)]
```

Your LGTM counts while every change to the review's content came from one
of your agent tokens. Push a change to it yourself and the review needs
someone else from then on, since part of it is now yours. Like any LGTM,
it must be on the latest patchset, and a later change to the review
resets it. `gs stack` shows `approved by dana (self, agent-written)` under
the row, and the review page marks the LGTM the same way.

### Hold owners to it too

By default a repository owner may land past the policy's LGTMs and
blocks, and skip required checks with `gs submit --skip-checks`. An agent
token on an owner's account can do both. `AGENTS_BYPASS = False` takes
them away from agent tokens and leaves them to you:

```starlark
AGENTS_BYPASS = False

def review(r):
    return [lgtms(1, by = HUMANS, self = True)]
```

Under this policy your agent lands a review only once you have approved
it, and its `--skip-checks` is refused `agent_cannot_skip_checks`. You
keep the bypass under your own login. `OWNERS_BYPASS = False` goes
further and holds owners themselves to the rules, agents included.

### Owners approve sensitive paths

```starlark
def review(r):
    reqs = [lgtms(1)]
    if r.touches("internal/auth/**", "billing/**"):
        reqs.append(lgtms(1, by = [OWNERS, HUMANS], reason = "auth or billing"))
    return reqs
```

`by = [OWNERS, HUMANS]` asks for an owner approving with a person's
token. `OWNERS` alone would accept an owner's agent.

### Land on its own once a person approved

Automerge lands every review of a stack at once, as soon as each one is
approved and its checks pass. It never uses the owner bypass, so the
policy's LGTMs apply to it. Take this policy:

```starlark
def review(r):
    reqs = [check("build-and-test")]
    if r.agent:
        reqs.append(lgtms(1, by = HUMANS, reason = "agent change"))
    return reqs
```

The agent turns automerge on as it carves its last review:

```bash
gs review create -t "billing: settings UI" --automerge
```

or later, with `gs stack automerge on`. The stack lands once a person has
approved each review and `build-and-test` passes. When the agent changes
a review's own commits after the approval, the review's LGTMs reset and
the stack waits for a new one. The skill tells an agent to turn automerge
on only when you ask, so say so in its instructions.

### An agent reviews the code

Another agent can review each change as a check. A webhook builder runs
it, the agent reports labels and findings, and the policy decides what
they change. Put the person's LGTM in `always(r)`, which no check result can
relax:

```starlark
def always(r):
    if r.agent:
        return [lgtms(1, by = HUMANS, reason = "agent change")]
    return []

def review(r):
    reqs = [check("triage", by = "triage-bot", per = "review")]
    for f in r.checks["triage"].findings:
        if f.severity == "high" and not f.dismissed:
            reqs.append(block(f.message, path = f.path, detail = f.detail))
    return reqs
```

[Writing an agent check](/docs/writing-an-agent-check) covers the
builder and what the agent receives and reports.

### What the agent hands back

When an agent finishes a stack, have it report:

- **Each review's URL.** Every command that creates a review prints the
  URL alone on a line, and `--json` returns it as `url`.
- **A stack description.** `gs stack describe -m "..."` says what was
  missing, what the stack changes, and how its reviews build on each other
  and land. Reviewers read it first, in the web console and in
  `gs stack`.
- **Whether the stack is ready.** A new review is a draft, which notifies
  no one and runs no checks until `gs stack ready` marks it ready. Decide
  whether the agent does that or leaves it to you.

`gs stack` shows each review's state and what it still needs, such as
`needs an LGTM (agent change)` or `waiting on dana`.

## Where to go next

- [Writing a landing policy](/docs/writing-a-landing-policy): more
  recipes, and how checks and verdicts work.
- [policy.star reference](/docs/policy-star): `HUMANS`, `AGENTS`,
  `r.agent` and every other field.
- [CLI conventions](/docs/cli-conventions): output flags, JSON shapes and
  `gs skill`.
