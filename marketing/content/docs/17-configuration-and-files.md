---
title: Configuration & files
description: Every file the gs CLI reads or writes on your machine, from your login token to the per-repo bookkeeping directory and the owners file.
section: reference
date: 2026-07-17
tags: [reference, configuration, files]
---

# Configuration & files

The `gs` CLI keeps two kinds of state on disk: your logins, which live in your
home directory and are shared across every repo, and per-repo bookkeeping, which
lives in a `.gitstack/` directory inside each clone. Two repo files are tracked
and travel with the repository: `.gitstack/policy.star`, which sets what a
review needs before it lands and what runs on it, and `.gitstack/policy.toml`,
which holds the repo's other settings. Who can read, write, and own a repo is not a
file; it is set on the repo's settings page (see
[Repository access](#repository-access)). This page documents each file, its
schema, and which commands write it.

## ~/.config/gs/config.toml

Your default login. `gs login` writes it after a successful browser handshake,
and every command that talks to the server reads it (unless a named profile is
selected; see below). Absence means "logged out": commands that need auth print
`not logged in; run gs login first`.

```toml
server = "https://gitstack.sh"
token  = "gsd_9f3c...redacted"
handle = "alice"
```

| Field | Type | Meaning |
| --- | --- | --- |
| `server` | string | Normalized base URL of the GitStack endpoint this login talks to. Always `https://gitstack.sh` unless you logged in with `gs login --server` against a development build. |
| `token` | string | The device token minted during the handshake. Sent as a bearer token on every API call. |
| `handle` | string | The account handle this login belongs to. `gs auth list` shows it per profile. |
| `default_profile` | string, optional | Name of the profile that answers when nothing else selects one. Set by `gs auth use <name>`. Absent means the default login in this file answers. |
| `[update]` | table, optional | Cadence for the update nudge gs prints when the server advertises a newer release. |

The file is written with `0600` permissions inside `~/.config/gs/` (created
`0700`). `gs whoami` prints a summary of the active login without exposing the
token.

`gs logout` revokes every device token you own on the server, then removes the
selected profile's `config.toml` and `token` file. Other profiles keep their
sessions. It is idempotent: running it while already logged out does nothing.
It also removes the git credential helper entry its login added for that
server, unless another profile still uses the same server (see
[The git credential helper](#the-git-credential-helper)).

## Auth profiles

One machine can hold several signed-in identities, say a personal account and a
work account on the same server, or accounts on two different servers. Each
extra identity is a named profile:

```bash
gs login --profile work
```

That writes `~/.config/gs/profiles/work/` with its own `config.toml` (server,
token, handle) and `token` sidecar, in the same shapes described on this page.
The plain `gs login` identity is the default profile and stays where it always
was, directly in `~/.config/gs/`.

Every command picks exactly one profile to act as, checking in order:

1. The `--profile <name>` flag on the command itself.
2. The `GS_PROFILE` environment variable.
3. The repository pin, if the current repo has one.
4. The global default: `default_profile` in `config.toml`, else the default
   login itself.

A selector that names a profile that does not exist is a hard error. gs never
falls through to a different identity than the one you asked for.

`GS_TOKEN` comes before all four: when it is set, gs uses that token whatever
profile they select (see [Tokens for scripts and headless machines](#tokens-for-scripts-and-headless-machines)).

Two commands manage the roster:

```bash
gs auth list              # every profile: server, handle, default marker,
                          # and which one answers in this directory
gs auth use work          # set the global default
gs auth use work --repo   # pin the current repository instead
```

The repo pin is a one-line file at `.git/gs-profile` (in the git common
directory, so every linked worktree of the checkout shares it). It is
machine-local and never committed: your clone acts as `work` without imposing
anything on anyone else who clones the repo.

## Tokens for scripts and headless machines

A program that calls the GitStack API as you should ask gs for the token
instead of reading files under `~/.config/gs`:

```bash
gs auth token          # the token, then a newline
gs auth token --json   # {"token": ..., "server": ..., "profile": ..., "source": ...}
```

It answers for the current directory exactly as every other command would, so
a repo pin or `GS_PROFILE` picks the profile the same way. When you are signed
out it prints nothing and exits non-zero. `source` says what chose the
credential: `GS_TOKEN`, or the selector that picked the profile (`--profile`,
`GS_PROFILE`, `repo pin`, `default`). This is the only command that prints a
token.

On a machine where `gs login` cannot open a browser, such as a CI runner or a
remote server, set two environment variables instead:

| Variable | Meaning |
| --- | --- |
| `GS_TOKEN` | A device token, or a [scoped token](#scoped-tokens). gs sends it on every API call and gives it to git for clones, fetches and pushes to the server. |
| `GS_SERVER` | The server the token belongs to, such as `https://gitstack.sh`. Without it, gs uses the server of the profile it would otherwise pick, and fails if there is none. It has no effect unless `GS_TOKEN` is set. |

`GS_TOKEN` wins over `--profile`, `GS_PROFILE` and a repo pin, the way an
explicit token variable does for other CLIs: if it is set, it is the
credential. `gs whoami` reports the account it belongs to, `gs auth token`
prints it, and `gs login` and `gs logout` refuse to run until you unset it,
since there is no stored login for them to change. Nothing is written to disk:
gs hands git the token for its own invocations only, through a credential
helper scoped to the server's URL. Plain `git` run outside gs does not see it.

## Scoped tokens

A device token can do anything your account can. For a job that runs
without you, such as a scheduled CI run, make a scoped token instead: it
reaches one repo, may read it, and may push only the branches its
patterns match. With it a job can open reviews on those branches, push
new patchsets to them and delete them once they land. It cannot land,
approve, comment, push the base branch or any other branch, reach another
repo, or call the account's routes. It acts as you, and what it pushes
counts as an agent's, so a landing policy that asks for a person's
approval applies to it.

```bash
gs token create --repo alice/dotfiles --push sync-upstream --name "upstream sync"
gs token list
gs token revoke 01JFXR6S2Q8V3K4M5N6P7Q8R9T
```

`gs token create` prints the token once, with the two variables a job
sets to use it, `GS_TOKEN` and `GS_SERVER`. Its flags:

| Flag | Meaning |
| --- | --- |
| `--repo` | The repo, `<ns>/<name>`. Inside a clone it defaults to the clone's origin. You need write access to it. |
| `--push` | A branch the token may push, or a pattern (`sync-*`, matched as by Go's `path.Match`, so `*` does not cross a `/`). Repeat it for more. Without it the token may only read. The base branch is never allowed. |
| `--expires` | How long the token lives: days (`90d`) or a duration (`36h`), from one hour to 365 days. The default is 90 days. |
| `--name` | What the token is for, shown in lists and the audit log. Required. |

`gs token list` shows your tokens with their repo, branches, expiry and
last use (`--json` prints the records). `gs token revoke <id>` stops a
token at once. Settings, Tokens in the web console does the same three
things, and a repo's settings page lists every token that reaches the
repo, so its admins can revoke a writer's token there.
[Scoped tokens for CI](/docs/tokens-for-ci) walks through a job that
uses one.

`gs whoami` run with a scoped token in `GS_TOKEN` names the account, the
repo, the scopes, the branch patterns and the expiry. A refusal starts
with what the token may do and ends with a `next:` line, for example:

```text
gs: push rejected: this token may push only sync-upstream on alice/dotfiles, not feature
  next: push sync-upstream, or make a token that allows feature: gs token create --repo alice/dotfiles --push feature --name <name>
```

## The git credential helper

`gs login` also sets up plain `git push` to authenticate against the same
server, so pushes from inside a stack do not prompt for a password. Alongside
`config.toml` it writes two more files into `~/.config/gs/`:

| File | Mode | Purpose |
| --- | --- | --- |
| `token` | `0600` | The device token as a bare string. The helper reads it. |
| `credential-helper.sh` | `0700` | A short shell script that answers `git`'s credential query with username `gs` and the token as the password. When gs runs git on your behalf it exports `GS_PROFILE`, so the helper answers with the active profile's token; outside gs it uses the default profile. |

It then adds a global git config entry so git runs that helper for your
server's URL only:

```
credential.https://gitstack.sh.helper = !/Users/you/.config/gs/credential-helper.sh
```

The entry is reset before it is added, which clears any inherited helper (such
as the macOS keychain helper Xcode ships) for that one URL. Everything else in
your git config is left alone.

When `gs logout` signs the last profile out of a server, it removes that
server's entry again. It takes out only the gs helper, and the reset with it
when nothing else is left under that URL; a helper you added under the same URL
stays, along with the reset ahead of it. `credential-helper.sh` itself stays,
since other profiles share it, and a later `gs login` rewrites it.

Older versions of gs never removed these entries, and local development servers
on changing ports can leave many behind. `gs auth prune` removes the gs entry
for every server that no profile on this machine uses, printing each one:

```bash
gs auth prune --dry-run   # list what would go
gs auth prune             # remove it
```

## The .gitstack/ directory

Every clone has a `.gitstack/` directory at its root holding gs's per-repo
bookkeeping. gs creates it on first use and adds four lines to the repo's
machine-local ignore file, `.git/info/exclude`: `/.gitstack/*`,
`!/.gitstack/*.toml`, `!/.gitstack/issue_templates/` and
`!/.gitstack/policy.star`. The bookkeeping never shows up in `git status`, never
lands in a commit, and is never imposed on anyone else who clones the repo.
The exclude lines are written once and shared across every worktree of the
clone.

The same directory holds the repo's committed config: `policy.star` and
`policy.toml`. The `*.toml` and `policy.star` exceptions keep those visible,
so you change them like any other file: edit, `gs add .gitstack/policy.toml`,
commit, and land the review. `gs add` stages config files even in clones
that ignore the whole directory.

> [!warning] Do not hand-edit the bookkeeping files
>
> Everything in `.gitstack/` other than the committed config is gs-owned state.
> gs reads and rewrites it between commands, and the manifest is hashed and
> pushed verbatim, so a manual edit either gets clobbered or desynchronizes
> your local view from the server.

The directory holds the manifest, a navigation sidecar, and a set of
short-lived files that carry state from one command to the next:

| File | Written by | Read by |
| --- | --- | --- |
| `branch-reviews.json` | most review verbs | everything that needs the stack shape |
| `last-branch` | `gs checkout` when it detaches | `gs checkout` on the way back |
| `pending-force.json` | `gs commit` / `gs amend` after a non-fast-forward rewrite | `gs push` (then cleared) |
| `pending-resolves.json` | commits carrying `--resolves` | `gs push` (then cleared) |
| `push-rejected.json` | `gs push` on a rejected push | reconciliation gates (then cleared) |

## .gitstack/branch-reviews.json

The manifest. It maps the current branch to its tip commit and lists, bottom to
top, the reviews carved out of the branch with each review's tip SHA. gs pushes
this file to the server as a git blob, so the on-disk bytes and the pushed blob
hash to the same SHA when they match.

```json
{
  "branch": "add-billing",
  "branch_tip": "8f2a1c9e4b7d0a6f3c5e8b1d2f4a7c9e0b3d6f8a",
  "reviews": [
    { "review_id": "R412", "tip_sha": "1a2b3c4d5e6f7081920a1b2c3d4e5f6071829304" },
    { "review_id": "R413", "tip_sha": "8f2a1c9e4b7d0a6f3c5e8b1d2f4a7c9e0b3d6f8a" }
  ],
  "fixes": [188, 190]
}
```

| Field | Type | Meaning |
| --- | --- | --- |
| `branch` | string | Branch this manifest describes. A manifest loaded on a different branch is refused as stale. |
| `branch_tip` | 40-char SHA | Current tip of the branch. Must equal the last review's `tip_sha`. |
| `reviews` | array | Reviews in stack order, bottom first. Each row is a `review_id` (like `R412`) plus its `tip_sha`. |
| `fixes` | array of ints | Issue numbers this stack closes. The link is branch-scoped: the server closes each issue only once every review on the branch has landed or been abandoned, never when a single review lands. |

A `resolves` field also exists on the wire to carry drained comment-thread ids
to the server on push, but it is stripped from the persistent on-disk form.

For how reviews and stacks map onto this file, see
[Stacks & navigation](/docs/stacks-and-navigation) and
[Reviews](/docs/reviews).

## .gitstack/last-branch

A one-line file naming the branch you were on. `gs checkout r5` detaches HEAD at
a review's tip so you can inspect it; before detaching, gs records your branch
here. Switching back to a real branch clears the file. That is how gs knows
which branch to return you to after you finish looking at a detached review.

## Repository access

Who can read, write, and own a repo is set on the repo's settings page, under
Access. It is not a file in the repository, so moving a branch never changes
who has access.

| Role | Grants |
| --- | --- |
| owner | Full control: manage access, land anyone's review, administer the repo. |
| write | Push branches and land their own reviews. |
| read | Read-only access. |

The person who created the repo is always an owner and is not listed. In an
organization, every member can write to its repos, and its owners and admins
are owners of every repo in it, for the landing policy too. Repo owners, org
owners and admins can add someone by handle, change a role, or remove
someone. A change takes effect right away and is recorded in the audit
log.

Repos created with an older GitStack may still have a `.gitstack/owners.toml`.
GitStack no longer reads it, so you can delete it.

## .gitstack/policy.toml

The repo's settings that are neither rules nor checks: branches
`gs repo prune` must keep, how the GitHub mirror behaves, what a land needs
of its issues, and who may push lanes and file issues. What a review needs
before it lands, and what runs on it, is in
[`.gitstack/policy.star`](#gitstackpolicystar). The file is tracked, lives
on the default branch, and changes only through a review that a repo owner
approves, or that the repo's only owner lands. The policy that applies is
the one already on the default branch, never the one in the review being
landed.

```toml
# .gitstack/policy.toml
[prune]
keep = ["staging", "release/*"]

[mirror]
github_managed = ["production"]
pull_requests = "import"

[issues]
require_fixes = true
```

Every table is optional, and so is the file.

`[prune]`:

| Key | Type | Meaning |
| --- | --- | --- |
| `keep` | array of globs | Branches [`gs repo prune`](/docs/landing-and-cleanup#gs-repo-prune) never deletes, whoever runs it. `*` does not cross a `/`, so `release/*` keeps `release/1.2` but not `release/1/hot`. |

`[mirror]`:

| Key | Type | Default | Meaning |
| --- | --- | --- | --- |
| `github_managed` | array of globs | none | Branches GitHub owns, such as a deploy branch a script pushes to GitHub directly. GitStack never pushes them, always takes GitHub's version (rollbacks included), refuses pushes and lands into them, and never prunes or deletes them. Can't match the default branch. |
| `pull_requests` | `"import"` or `"close"` | `"import"` | What the GitStack App does with a pull request opened on a public repository's GitHub mirror. `"import"` leaves it open on GitHub. `"close"` comments with the way to [contribute through a lane](/docs/contributing-through-a-lane) and closes it. Private repositories are never affected. See [Keep the GitHub mirror honest](/docs/taking-contributions#keep-the-github-mirror-honest). |

An invalid file counts as `"import"`.

`[issues]`:

| Key | Type | Default | Meaning |
| --- | --- | --- | --- |
| `require_fixes` | bool | `false` | A stack lands only once it names an issue it fixes (`gs push --fixes`). Owners may land without one. |

`[vouch]` keeps a trust list of who may push lane stacks and file issues:
`require`, `file`, `request` and `denounce_from`. See
[Vouching for contributors](/docs/vouching-for-contributors).

The file is read strictly. An unknown key, a wrong type, a malformed glob,
a `pull_requests` other than `"import"` or `"close"`, a `github_managed`
glob that matches the default branch, or a retired key (below) makes it
invalid. An invalid policy refuses every land except a repo owner's, so an
owner can land the fix. It also refuses every prune, since the branches it
means to keep are unknown. The repo settings page shows the policy in
force, and flags an invalid file.

### Retired keys

`policy.toml` used to hold the approval and check rules, and a few keys
that started CI. They now live in `policy.star`, and each one left in
`policy.toml` makes the policy invalid with a message naming its new
spelling, such as `.gitstack/policy.toml: [landing] is retired; write
check(name, on_fail = "revert") in push(p) in .gitstack/policy.star`.

| Retired key | In `policy.star` |
| --- | --- |
| `[approvals] min_lgtms` | `lgtms(n)` |
| `[[approvals.rules]]` | `if r.touches(...):` around the requirement |
| `owner_lgtm` in a rule | `lgtms(1, by = OWNERS)` |
| `[approvals] require_requested_reviewers` | `reviewers()` |
| `[approvals] owners_bypass` | `OWNERS_BYPASS = False` at the top level |
| `cla` | `signed(path)` |
| `[checks] required` | `check(name)` |
| `[checks] enabled` | `check(name)`: a review that asks for a check needs it |
| `[checks] dispatch` | `check(name, by = "builder")`, with a [builder](/docs/builders) for the workflow |
| `[ci] branches` | `push(p)` returning checks for `p.kind == "branch"` |
| `[ci] tags` | `push(p)` returning checks for `p.kind == "tag"` |
| `[landing]` (`on_red`) | `check(name, on_fail = "revert")` in `push(p)` |
| `.gitstack/checks.toml` | `check(name)` for each of its checks; then delete the file |

[Moving from policy.toml](/docs/writing-a-landing-policy#moving-from-policytoml)
shows each one as code.

## .gitstack/policy.star

What a review needs before it lands, which checks run on it, and which
checks run on every other ref update. `.gitstack/policy.star` is a
[Starlark](https://github.com/bazelbuild/starlark) file. `review(r)` gets
what a review changes and who wrote it, and returns what it needs;
`always(r)` adds a floor no check result can reach; `push(p)` names the
checks for the default branch after a land, tags and other branches.

```starlark
# .gitstack/policy.star
def review(r):
    reqs = [lgtms(1), check("build-and-test")]
    if r.agent:
        reqs.append(lgtms(1, by = HUMANS, reason = "agent change"))
    if r.touches("billing/**"):
        reqs.append(lgtms(1, by = OWNERS, reason = "billing"))
    return reqs

def push(p):
    if p.kind == "base":
        return [check("build-and-test", on_fail = "revert")]
    return []
```

Like `policy.toml`, it is read from the default branch and is
owner-controlled. Without it, a review needs no LGTM and no checks, and
owners may land. The checks it names run on the repository's
[builders](/docs/builders), which a repo owner adds in the repository's
settings. `gs policy check` runs the working tree's script on your stack
before you push it.

The repo settings page shows the script read-only, with a link to the file.
A repo without one is offered starting policies there (Solo, Team, Agents
and Open source), each opened as a review.

[Writing a landing policy](/docs/writing-a-landing-policy) walks through a
first policy and recipes to copy; the
[policy.star reference](/docs/policy-star) lists every field, builtin and
limit.
