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
lives in a `.gitstack/` directory inside each clone. One repo file is tracked
and travels with the repository: `.gitstack/policy.toml`, which sets what a
review needs before it lands. Who can read, write, and own a repo is not a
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
| `GS_TOKEN` | A device token. gs sends it on every API call and gives it to git for clones, fetches and pushes to the server. |
| `GS_SERVER` | The server the token belongs to, such as `https://gitstack.sh`. Without it, gs uses the server of the profile it would otherwise pick, and fails if there is none. It has no effect unless `GS_TOKEN` is set. |

`GS_TOKEN` wins over `--profile`, `GS_PROFILE` and a repo pin, the way an
explicit token variable does for other CLIs: if it is set, it is the
credential. `gs whoami` reports the account it belongs to, `gs auth token`
prints it, and `gs login` and `gs logout` refuse to run until you unset it,
since there is no stored login for them to change. Nothing is written to disk:
gs hands git the token for its own invocations only, through a credential
helper scoped to the server's URL. Plain `git` run outside gs does not see it.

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

The same directory holds the repo's committed config: `policy.toml`,
`checks.toml` and `policy.star`. The `*.toml` and `policy.star` exceptions
keep those visible,
so you change them like any other file: edit, `gs add .gitstack/policy.toml`,
commit, and land the review. `gs add` stages config files even in clones
that ignore the whole directory.

> [!warning] Do not hand-edit the bookkeeping files
>
> Everything in `.gitstack/` other than the `.toml` config is gs-owned state.
> gs reads and rewrites it between commands, and the manifest is hashed and
> pushed verbatim, so a manual edit either gets clobbered or desynchronizes
> your local view from the server.

The directory holds the manifest, a couple of navigation and autostack
sidecars, and a set of short-lived files that carry state from one command to
the next:

| File | Written by | Read by |
| --- | --- | --- |
| `branch-reviews.json` | most review verbs | everything that needs the stack shape |
| `last-branch` | `gs checkout` when it detaches | `gs checkout` on the way back |
| `autostack-fixes.json` | `gs autostack` | inspection after a gated autostack run |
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

## .gitstack/autostack-fixes.json

A sidecar written by `gs autostack` when its gate applies auto-fixes on top of
your reorganized work. It records what the gate flagged and the exact diff the
fixes introduced, kept separate from "your work, reorganized" so you can review
the machine's changes on their own.

```json
{
  "flags": [ /* findings the gate raised */ ],
  "gate_delta": "diff --git a/... (unified diff of the auto-fixes)"
}
```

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
organization, members reach every repo through their org role as well. Repo
owners, org owners and admins can add someone by handle, change a role, or
remove someone. A change takes effect right away and is recorded in the audit
log.

Repos created with an older GitStack may still have a `.gitstack/owners.toml`.
GitStack no longer reads it, so you can delete it.

## .gitstack/policy.toml

The repo's landing policy: which CI checks must pass and who must approve a
review before it lands, and what happens when a land turns the default branch
red. It also lists branches `gs repo prune` must keep. It is tracked, lives on the
default branch, and changes only through a review that a repo owner approves. The
policy that applies to a land is the one already on the default branch, never
the one in the review being landed.

```toml
# .gitstack/policy.toml
[checks]
enabled = true
required = ["build-and-test", "lint"]

[approvals]
min_lgtms = 2
require_requested_reviewers = true
owners_bypass = false

[[approvals.rules]]
paths = ["docs/**", "CHANGELOG.md"]
min_lgtms = 0

[[approvals.rules]]
paths = ["src/billing/**"]
min_lgtms = 3
owner_lgtm = true

[prune]
keep = ["staging", "release/*"]

[mirror]
github_managed = ["production"]
pull_requests = "import"

[landing]
on_red = "revert"

[ci]
branches = ["release/*"]
tags = ["v*"]
```

Every table is optional. Without the file, a review needs no LGTM, owners
may land anything, and no checks are required. A change to an
owner-controlled file still needs an owner's LGTM.

`[approvals]`:

| Key | Type | Default | Meaning |
| --- | --- | --- | --- |
| `min_lgtms` | integer, 0 to 10 | `0` | Active LGTMs a review needs from writers or owners other than its author. `0` lets a writer land their own review with no LGTM. |
| `require_requested_reviewers` | bool | `false` | Every requested reviewer who can approve (a writer or owner other than the author) must LGTM. Readers are skipped. |
| `owners_bypass` | bool | `true` | Repo owners may land without meeting the rest of the policy. Set it to `false` and owners need the same approvals as everyone, automerge included. |

Site admins can always land, so a repo can't lock itself out. Automerge never
gets the owner bypass.

`[[approvals.rules]]` set the approvals for the files they match, so review
effort goes where the risk is:

| Key | Type | Meaning |
| --- | --- | --- |
| `paths` | array of globs, required | The files the rule covers. Repo-relative, no leading `/`. `*` stays within one directory; `**` as a whole segment matches any depth, so `docs/**` covers everything under `docs/`. |
| `min_lgtms` | integer, 0 to 10, required | LGTMs a review changing a matched file needs, in place of the top-level `min_lgtms`. |
| `owner_lgtm` | bool, default `false` | A review changing a matched file also needs a repo owner's LGTM. |

Each file a review changes takes the last rule that matches it, as in
CODEOWNERS; files no rule matches take the top-level `min_lgtms`. The review
needs the most any of its files needs, counting only the review's own
changes, not the rest of its stack. `gs stack`, `gs submit` and the review
page name the rule that decided: `needs 1 more LGTM (1 of 3, src/billing/**)`.
If GitStack can't list a review's files, it applies the strictest rule.

`[checks]`:

| Key | Type | Meaning |
| --- | --- | --- |
| `enabled` | bool | Turn the required-checks gate on or off. On a repo with CI (a GitHub mirror, or a connected CI service such as [Buildkite](/docs/ci-with-buildkite)) it defaults to on once `required` names a check. |
| `required` | array of strings | Check names that must pass on the exact commit being landed. Names match the check runs GitHub reports, or a connected service's checks (a Buildkite pipeline reports one check named after the pipeline, and `<pipeline>/<key>` for each keyed step). A name passes when some service reports it passing and none reports it failing. `kind:name` pins it to one kind of service, so no other can satisfy it: `"buildkite:deploy"`, `"github:test"`. A prefix that is not a service kind is part of the name. |
| `dispatch` | string | A GitHub Actions workflow file, like `"ci.yml"`, that GitStack starts on a review branch when the required checks have not run on its tip: at land time (`gs submit` waits and lands once they pass), from automerge, or on request with `gs checks run`. The workflow needs a `workflow_dispatch` trigger, and the GitHub App needs the Actions read and write permission. Empty (the default) leaves CI to GitHub's own triggers. |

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

`[landing]`:

| Key | Type | Default | Meaning |
| --- | --- | --- | --- |
| `on_red` | `"revert"` or `"notify"` | `"revert"` | What GitStack does when a land turns a required check red on the branch it landed into. `"revert"` reverts the land that broke it and lands the revert; `"notify"` only comments on the reviews. See [When a land breaks the branch](/docs/landing-and-cleanup#when-a-land-breaks-the-branch). |

An invalid file counts as `"notify"`.

`[ci]`:

| Key | Type | Meaning |
| --- | --- | --- |
| `branches` | array of globs | Branches whose pushes the repo's connected CI services build, like `"release/*"`. The default branch and review branches never match: they build through their lands and reviews. |
| `tags` | array of globs | New tags the connected CI services build, like `"v*"`. |

Without `[ci]`, pushes and tags build nothing. The default branch's new
tip always builds after a land.

The file is read strictly. A typo like `min_lgtm`, a wrong type, a
`min_lgtms` outside 0 to 10, a path rule missing `paths` or `min_lgtms`, a
malformed glob, an `on_red` other than `"revert"` or `"notify"`, a
`pull_requests` other than `"import"` or `"close"`, or a
`github_managed` glob that
matches the default branch makes it invalid, and an invalid policy refuses
every land except a repo owner's, so an owner can land the fix. It also
refuses every prune, since the branches it means to keep are unknown. The repo
settings page shows the policy in force, and flags an invalid file.

Repo owners can also change the policy from the repo settings page. Like a
collaborator change, saving does not touch the default branch: it opens (or
updates) a review on the reserved `settings/policy` branch that edits
`policy.toml` for you, and the new rules take effect when a repo owner lands
it.

### Migrating from checks.toml

Repos that set required checks before `policy.toml` existed have a
`.gitstack/checks.toml` with `enabled` and `required` at the top level. It
keeps working, and migrating is optional and manual:

1. In a review, add a `[checks]` table to `.gitstack/policy.toml` with the
   same `enabled` and `required` keys, and have a repo owner approve and land
   it.
2. Once it lands, `policy.toml` wins and `checks.toml` is ignored. The repo
   settings page says so. Delete `checks.toml` in a later review.

A partial migration is safe. A `policy.toml` with only an `[approvals]` table,
or with an empty `[checks]` table, leaves `checks.toml` in force.

## .gitstack/policy.star

A repo can write its approval and check rules as code instead of
`[approvals]` keys. `.gitstack/policy.star` is a
[Starlark](https://github.com/bazelbuild/starlark) file with one function,
`review(r)`: GitStack calls it with what a review changes and who wrote it,
and it returns what the review needs before it lands. GitStack judges those
requirements against the review's LGTMs and checks, and the review page,
`gs stack` and `gs submit` all show the same verdict.

```python
# .gitstack/policy.star
SECURITY = group("alice", "bob", name = "security")

def review(r):
    reqs = [lgtms(1), check("build-and-test")]
    if r.agent:
        reqs.append(lgtms(1, by = HUMANS, reason = "agent change"))
    if r.touches("src/billing/**"):
        reqs.append(lgtms(2, by = OWNERS, reason = "billing"))
    if r.touches("src/auth/**"):
        reqs.append(any_of(lgtms(2), lgtms(1, by = SECURITY)))
    if r.touches("**/queries/*.sql") and not r.adds("**/migrations/*.sql"):
        reqs.append(block("Schema queries changed without a migration"))
    if r.is_lane:
        reqs.append(signed("CLA.md"))
    return reqs
```

Like `policy.toml`, it is read from the base branch and is owner-controlled.
While it exists, the script decides `min_lgtms`, path rules,
`require_requested_reviewers`, `[checks] required` and `cla`; setting one of
them in `policy.toml` as well makes the policy invalid. `owners_bypass`,
`[checks] enabled` and `dispatch`, and the other tables stay in
`policy.toml`.

The script sees the review's id, title, base and branch, whether it is a
lane, its author and authors, whether an agent pushed it (`r.agent`), its
commits (with trailers), and its files: `r.files` for the review's own slice
and `r.stack_files` for everything from the base branch up. Each file has its
path, status, line counts and size, and `f.diff()` returns its added and
removed lines, up to 1 MiB of diff per review. `r.touches`, `r.adds`,
`r.deletes` and `r.stack_touches` match globs. The script can't read files,
the network or the clock, and runs under a step budget.

| Requirement | Met when |
| --- | --- |
| `lgtms(n, by = WRITERS, reason = "")` | `n` (0 to 10) LGTMs from people in every group of `by`, the author's excluded |
| `reviewers()` | every requested reviewer who can approve has LGTMed |
| `any_of(...)`, `all_of(...)` | any or all of the nested `lgtms`, `reviewers`, `any_of` and `all_of` |
| `check(name)` | the check passes on the commit being landed |
| `signed(path)` | in a lane, its contributor agreed to the file at `path` |
| `block(message)` | never; the message says why the review can't land |
| `warn(message)` | always; the message shows on the review and in `gs stack` |

The groups are `WRITERS` (everyone whose LGTM counts), `OWNERS`, `HUMANS`
(an LGTM given with a person's token), `AGENTS` (one given with an agent
token, from `gs login --agent`), and your own `group("alice", "bob")`.
Unmet requirements read like `needs an LGTM (humans)` or `needs 1 more owner
LGTM (1 of 2, billing)`, and a `block()` refuses the land with
`policy_blocked` and its message.

A script that does not compile, or fails on a review (runs out of memory or
time included), refuses every land of the reviews it fails on, a repo
owner's too, except an owner's land that changes `policy.star`: that is how
the fix lands. The server runs each script in a separate process capped at
1 GiB of memory and 3 seconds per review. A review that changes
`policy.star` is also checked against its own new version, and is blocked
when that fails. Before pushing a change to the script, try it:

```bash
gs policy check           # run the working tree's policy.star on this stack
gs policy check --agent   # as if an agent token pushed the reviews
```

It prints what each review needs, blocks and warns on, needs no server, and
exits 1 when the script is broken. With a `policy.star`, the repo settings
page links to it and its Landing policy form edits only the rules that stay
in `policy.toml`.
