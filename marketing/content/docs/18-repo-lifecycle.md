---
title: Repos & auth
description: Sign in, manage your session, and create, clone, import, rename, archive, or delete repositories on a GitStack server.
section: reference
date: 2026-07-17
tags: [cli, auth, repositories]
---

# Repos & auth

These commands cover the edges of GitStack: getting signed in, and getting a
repository to exist on the server in the first place. Everything else in the CLI
assumes you have a session token and a repo to work in. Auth commands sit at the
top level (`gs login`, `gs logout`, `gs whoami`); repository lifecycle lives
under `gs repo`, with `gs clone` and `gs init` as the two shortcuts you reach
for most.

Every command below also accepts the global `--plain`, `--json`, `--no-color`,
and `--verbose` flags. See [CLI conventions](/docs/cli-conventions) for those.

## gs login

Sign in to GitStack through a browser handshake and store a session token
locally.

```bash
gs login [--server <url>] [--device-name <label>] [--agent]
```

| Flag | Description |
| --- | --- |
| `--server <url>` | GitStack endpoint. Defaults to `https://gitstack.sh`, the hosted service, and that is the value you want. The flag exists for testing gs against a development build. |
| `--device-name <label>` | Label for this device in your account. Defaults to the machine hostname. |
| `--agent` | Mint an agent token for a coding agent. Pushes and LGTMs made with it count as an agent's, which `.gitstack/policy.star` can tell apart (`by = HUMANS`, `by = AGENTS`). |

`gs login` prints a code and a URL, opens the URL in your browser, and waits
for you to approve the device there. The page asks for the code from your
terminal before it approves. Never type in a code someone else sent you.
Once the server confirms, gs writes the token to your config
file and installs a git credential helper so plain `git push` can authenticate
too. Token and config paths live in
[Configuration & files](/docs/configuration-and-files).

```bash
gs login --device-name work-laptop
gs whoami
```

> [!note] Headless machines
>
> If gs cannot open a browser (no desktop session over SSH), it prints the URL
> and keeps polling. Open the URL on any device. The handshake waits up to ten
> minutes before it gives up.

To give a coding agent its own token, sign it in to a profile of its own and
select that profile wherever the agent runs, with `--profile agent` or
`GS_PROFILE=agent`:

```bash
gs login --agent --profile agent
```

Run it outside any clone. Inside a clone of the same server, `gs login` pins
that repository to the profile it just signed in, so every gs command you run
there afterwards acts as the agent. `gs auth use <name> --repo` changes the pin.

## gs logout

Revoke every device token on your account and clear local config.

```bash
gs logout
```

This command takes no flags. It signs out every device you have registered, not
just the current machine, then deletes the local token and config file. It is
safe to run when you are already signed out.

> [!warn] Logout is account-wide
>
> `gs logout` revokes all of your device tokens, so every other machine you use
> gets signed out too. To revoke a single device, use the devices page in the
> web UI instead.

## gs whoami

Print who you are signed in as, which server, and your registered devices.

```bash
gs whoami
```

It reads your local config, asks the server who the token belongs to, and
lists your devices. When no config is present it prints `Not signed in.` and
exits non-zero. It also exits non-zero when the server rejects the token or
cannot be reached. A zero exit means gs can act as you; to learn why a call
failed, run `gs whoami --json` and read the error envelope's `code`
(`not_signed_in`, `token_rejected`, `server_unreachable`, `server_error`).

`gs whoami --json` prints `{"handle", "ulid", "server", "profile"}`. Signed
out, it prints the error envelope from
[CLI conventions](/docs/cli-conventions#json-output-and-errors) with code
`not_signed_in` (or `token_rejected` for a token the server refuses).

## gs clone

Clone a repository from the GitStack server, or from a raw git URL.

```bash
gs clone [--partial] [--sparse <folder>]... <ns>/<name> | <url> [dir]
```

A `namespace/name` argument is expanded to the server's clone URL. A bare
`name` resolves against your own namespace. A full `http(s)://`, `git@`,
`ssh://`, or `file://` URL is passed straight through to `git clone`. The
optional `dir` sets the checkout directory.

By default the clone is a full one, with every version of every file.

| Flag | Effect |
|---|---|
| `--partial` | Download every commit, but only the file contents the checkout needs. An older version of a file downloads from the server the first time a command needs it, for example `git blame`, `git log -p`, or checking out an old commit. Builds, tests and editors work as in any clone. Those history commands need a connection to the server. |
| `--sparse <folder>` | Check out only this folder. The clone is partial, so files in other folders are not downloaded. Repeat it for more folders, or add one later with `git sparse-checkout add <folder>`. |

```bash
gs clone acme/payments
gs clone acme/payments payments-fork
gs clone --partial acme/payments
gs clone --sparse services/api acme/payments
gs clone https://gitstack.sh/acme/payments.git
```

> [!note] The name form needs a session
>
> `gs clone acme/payments` reads your config to find the server and namespace,
> so you must be logged in. The raw-URL form does not, since it hands the URL
> directly to git.

## gs init

Turn an existing directory into a new GitStack repository, creating it on the
server.

```bash
gs init [dir] [--repo <name>] [--branch <name>] [--github] [--github-owner <owner>] [--visibility <private|public>]
```

| Flag | Description |
| --- | --- |
| `--repo <name>` | Repo name on the server. Accepts `ns/name` or bare `name`. Defaults to the directory basename. |
| `--branch <name>` | Branch to check out after init. Defaults to `main`. |
| `--github` | Also create and mirror a GitHub repository. |
| `--github-owner <owner>` | GitHub user or org for `--github`. Defaults to your GitHub login. |
| `--visibility <private\|public>` | Visibility of the GitHub repo. Defaults to `private`. |

`gs init` prepares the working directory, creates the repo on the server, points
`origin` at the server clone URL, pushes an empty first commit to `main`, and
checks out the branch. Your files stay uncommitted, so they go up in your first
review like any other change. Run it with no argument to use the current
directory. With `--github` the server also creates
the linked GitHub repo and wires up the mirror, same as
`gs repo create --github`.

```bash
cd payments
gs init --repo payments
gs init --repo payments --github --visibility public
```

> [!note] init creates, clone connects
>
> `gs init` registers a brand new repo on the server, so it fails if that name
> already exists. To connect to a repo that is already there, use `gs clone`.

## gs repo create

Create an empty repository on the server, optionally mirrored to GitHub.

```bash
gs repo create <name> [--github] [--github-owner <owner>] [--visibility <private|public>] [--seed] [--clone] [--first-review <n>]
```

| Flag | Description |
| --- | --- |
| `--github` | Also create and mirror a GitHub repository. |
| `--github-owner <owner>` | GitHub user or org for `--github`. Defaults to your GitHub login. |
| `--visibility <private\|public>` | Visibility of the repo, and with `--github` of the GitHub repo too. Defaults to `private`. |
| `--seed` | Give `main` an empty first commit, the same as `gs repo seed`. |
| `--clone` | Clone the new repository into `./<name>` after creating it. |
| `--first-review <n>` | Number the repo's first review R`<n>`. Use it when the repo takes a renamed repo's old name, so old review links do not land on its reviews (see [Reusing a renamed repo's name](#reusing-a-renamed-repos-name)). GitStack-hosted repositories only. |

The `name` argument accepts `namespace/name` or a bare `name` in your own
namespace. On success the command prints the clone URL. With `--github` the
server also creates the linked GitHub repo and wires up the mirror. With
`--clone` the command then clones the new repo into a directory named after
it, the same as running `gs clone` yourself; it works with or without
`--github`.

```bash
gs repo create acme/payments
gs repo create acme/payments --visibility public
gs repo create acme/payments --github --visibility public
gs repo create acme/payments --clone
```

> [!note] --seed is GitStack-only
>
> You cannot combine `--seed` with `--github`. The seed commit is a
> GitStack-hosted artifact, so pairing the two is rejected.

## gs repo seed

Give an empty repository's default branch an empty first commit, so your first
review has something to stack on and land into.

```bash
gs repo seed [<ns>/<name>]
```

A repo made with `gs repo create` (without `--seed`) has no commits on `main`.
Until it does, `gs review create` and `gs stack --commits` stop with
`main has no commits yet` and point here. `gs init` seeds `main` for you.

Run it inside a clone to seed that clone's repo. Commits you already made on a
branch move on top of the new commit; commit or stash uncommitted changes
first. Pass `<ns>/<name>` to seed a repo from anywhere. The command refuses a
`main` that already has commits. On a GitHub-linked repo the mirror gets the
new `main` like any other push.

```bash
gs repo seed
gs repo seed acme/payments
```

## gs repo delete

Delete a repository you own. This is destructive and cannot be undone.

```bash
gs repo delete <ns>/<name> | <name> [--force]
```

| Flag | Description |
| --- | --- |
| `--force`, `-f` | Skip the confirmation prompt. |

A bare `name` resolves against your own namespace. In an interactive terminal
the command asks `Delete <repo> and all of its reviews? This cannot be undone.`
and waits for `y`. Deleting a repo removes its registry entry and bare repo on
the server; it does not touch a linked GitHub mirror.

```bash
gs repo delete acme/payments
gs repo delete acme/payments --force
```

> [!warn] No prompt means no delete
>
> In a non-interactive session (a pipe or CI job) without `--force`, delete
> refuses rather than block on a prompt nobody can answer. Pass `--force` when
> you script it. Any linked GitHub mirror is left in place.

## gs repo visibility

Make a repository public or private.

```bash
gs repo visibility <public|private> [<ns>/<name>] [--force]
```

| Flag | Description |
| --- | --- |
| `--force`, `-f` | Skip the confirmation prompt. |

Omit the repo to target the one in the current directory. Only the repo's
owners can change it. In an interactive terminal the command asks
`Make <repo> public?` (or private) and waits for `y`. A repo that already has
that visibility is left as it is, with no prompt. The change applies to
GitStack alone; a linked GitHub repository keeps its own setting.

```bash
gs repo visibility public acme/payments
gs repo visibility private --force
```

Making a repo private counts its collaborators toward your plan's member limit,
and the command refuses when that would go over it. In a non-interactive
session without `--force`, it refuses rather than wait on a prompt.

## gs repo rename

Rename a repository within its namespace.

```bash
gs repo rename <new-name> [<ns>/<name>] [--force]
```

| Flag | Description |
| --- | --- |
| `--force`, `-f` | Skip the confirmation prompt. |

Omit the repo to rename the one in the current directory. The repo's owners,
its org's owners and admins, and site admins can rename it. Everything stays
with the repo: commits, reviews and their threads, issues, CI history,
collaborators, settings and the GitHub link. Run in a clone of the repo, the
command also points `origin` at the new name.

```bash
gs repo rename payments-archive acme/payments
```

The old name keeps working, for the web pages, the API and git, until
someone creates a repository with that name. A clone that still
uses the old name keeps working too; gs says the repo moved and prints the
command that points the clone at the new name:

```text
gs: acme/payments is now acme/payments-archive
  next: gs remote set-url origin https://gitstack.sh/acme/payments-archive.git
```

The rename applies to GitStack alone. A linked GitHub repository keeps its
name; rename it on GitHub if you want, and the link follows. A repo whose
GitHub link does not record the GitHub repository's id cannot be renamed
until `gs repo resync-github` records it. A CI service configured with the
repo's clone URL (a Buildkite pipeline) needs its URL changed by hand.

## gs repo archive and gs repo unarchive

Make a repository read-only, or let it take writes again.

```bash
gs repo archive [<ns>/<name>] [--force]
gs repo unarchive [<ns>/<name>]
```

| Flag | Description |
| --- | --- |
| `--force`, `-f` | Skip the archive's confirmation prompt. |

An archived repo can be browsed, cloned, fetched and read through the API.
Nothing changes it: pushes (from anyone, site admins included), reviews,
lands, comments, LGTMs, issues, CI runs and the GitHub mirror's pushes are
all refused until an owner unarchives it. Its settings still work: rename,
visibility, collaborators, blocks, the profile, removing the GitHub mirror,
and delete. Archiving does not change visibility, and an archived repo
still counts toward your plan's limits.

A push to an archived repo stops with:

```text
gs: acme/payments-archive is archived, so it is read-only
  next: gs repo unarchive acme/payments-archive   (repo owners)
```

## Reusing a renamed repo's name

Creating a repo with the old name of a renamed repo ends that name's
redirect: from then on the name means the new repo. Two things keep old
links and old clones from landing on it by mistake.

- **Start the review numbers higher.** `gs repo create <name>
  --first-review 5000` numbers the new repo's first review R5000, so an old
  `Reviewed-on` link to R123 is a clean not-found on the new repo instead of
  an unrelated review. A repo with no reviews yet can also set it through
  `PATCH /api/v1/repos/{ns}/{name}` with `{"first_review": 5000}`.
- **Old clones are refused.** The new repo refuses a push of a branch whose
  history shares nothing with its own, naming where the renamed repo went
  and the `gs remote set-url` that points the clone there. An owner turns
  the check off in the repo's settings, Danger zone, when the new repo
  should take such pushes.

## gs remote set-url

Point a clone's remote at a renamed repo.

```bash
gs remote set-url origin https://gitstack.sh/acme/payments-archive.git
```

It changes the remote's URL in the clone's git config and nothing else: no
commit, branch or stack. The other `gs remote` forms (`gs remote -v`,
`get-url`, `show`) only read.

## gs repo import github

Import a GitHub repository into GitStack. Before running it, install the
GitStack GitHub App on the source repository (see the callout below).

```bash
gs repo import github <owner>/<repo>
```

This command takes no flags of its own. The server pulls the GitHub repo, keeps
it linked as a mirror, and prints the clone URL of the new GitStack repo. From
then on GitStack is the system of record and the GitHub copy stays connected.
Issues and comments flow both ways, and check results come in from GitHub.

```bash
gs repo import github acme/payments
```

> [!note] Needs the GitStack GitHub App
>
> The import requires the GitStack GitHub App installed on the source
> repository. Without it the server rejects the import and prints the install
> link. To install it up front, open
> [gitstack.sh/github/install/start](https://gitstack.sh/github/install/start)
> while signed in, and grant the app access to the repository you want to
> import.

## gs repo mirror-github

Mirror a repo that has no GitHub link to a new GitHub repository, and push
every branch to it.

```bash
gs repo mirror-github [--owner <owner>] [--name <name>] [--visibility <private|public>] [<ns>/<name>]
```

| Flag | Description |
| --- | --- |
| `--owner <owner>` | GitHub user or org to create the repository under. Defaults to the repo's namespace when the GitStack GitHub App is installed on a GitHub account of that name, else your GitHub login. In an org namespace it must be the org's GitHub account. |
| `--name <name>` | Name of the GitHub repository. Defaults to the repo's name. |
| `--visibility <private\|public>` | Visibility of the GitHub repository. Defaults to `private`. |

Omit the argument to target the repo in the current directory. Only the repo's
owners, and an org's owners and admins, can run it. The server creates the
GitHub repository with your GitHub authorization, links it as the repo's
mirror, and pushes every branch, the default branch first. gs prints the GitHub
URL and how each branch's push went. From then on the repo mirrors like one
made with `gs repo create --github`.

```bash
gs repo mirror-github acme/payments
gs repo mirror-github --owner acme --name payments-mirror --visibility public
```

The command refuses, and creates nothing on GitHub, when:

- the repo already has a working GitHub link;
- the GitStack GitHub App is not installed on the GitHub account (it prints
  the install link);
- GitHub already has a repository with that name. GitStack never links to or
  pushes over an existing repository; pick another `--name`, or import that
  repository with [gs repo import github](#gs-repo-import-github) instead;
- the repo is over the size limit an import would have.

If the GitStack app can't reach the new repository yet (an installation
limited to selected repositories), nothing is pushed and gs prints the install
link. Give the app access to the repository on GitHub, then run the command
again: it finishes the mirror and pushes every branch. Any owner of the repo
can finish it.

Owners can do the same from the repo's settings page, under GitHub, with
**Mirror to GitHub**, and **Check again** once the app has access.

## gs repo restore

Re-anchor a freshly restored server's base branch from a healthy local clone.
This is a disaster-recovery path, not a routine command.

```bash
gs repo restore [--repo <name>] [--branch <name>] [--base <ref>] [--remote <name>]
```

| Flag | Description |
| --- | --- |
| `--repo <name>` | Repo name. Defaults to inferring it from the `origin` remote. |
| `--branch <name>` | Stack branch to restore. Defaults to the current branch. |
| `--base <ref>` | Local base branch or ref. Defaults to `main`. |
| `--remote <name>` | Git remote to push through. Defaults to `origin`. |

When a server is rebuilt from backup and its base branch is behind, run
`gs repo restore` from a clone that still has the good history. It re-anchors
`main` on the server to the local base, then republishes the current branch and
its manifest.

```bash
gs repo restore --repo acme/payments
```

> [!warn] Needs a local manifest
>
> Restore reads the branch's stack manifest and refuses when it finds fewer than
> one review. Run it from inside a healthy clone that still has the stack.

## gs repo resync-github

Push GitStack's branches to the GitHub mirror where GitHub has fallen behind.

```bash
gs repo resync-github [--force <branch>]... [<ns>/<name>]
```

Omit the argument to target the repo in the current directory. Use it when an
automatic mirror push was rejected (a missing App permission, a GitHub outage)
and the GitHub copy is now stale. The server does the pushes in the background
and returns right away, so the output reads `started`, not `finished`.

A resync only pushes a branch when GitHub doesn't have it, or still has the
commit GitStack last pushed there. A branch someone moved on GitHub directly,
such as a deploy branch rolled back with a raw `git push`, is left alone and
listed in the output. To overwrite it with GitStack's version anyway, name it
(or keep GitHub's version with [gs repo pull-github](#gs-repo-pull-github)):

```bash
gs repo resync-github acme/payments
gs repo resync-github --force production acme/payments
```

If GitHub can't be read at that moment, the resync pushes nothing and asks you
to try again. GitHub-managed branches (`[mirror] github_managed` in
`.gitstack/policy.toml`) are never pushed, and `--force` refuses them.

Tags mirror too. Each tag made with [gs tag](/docs/landing-and-cleanup#gs-tag)
is pushed to GitHub only when GitHub lacks it, and a resync creates any tag
GitHub is missing. A tag GitHub has at another object is never overwritten:
the push shows as `failing` in `gs repo mirror-status` with both objects, and
`--force` does not apply to it. A repo owner settles it by deleting the tag on
one side.

> [!note] It runs in the background
>
> Because the resync is asynchronous, check per-branch results with
> `gs repo mirror-status` rather than waiting on this command.

## gs repo mirror-status

Show each branch's GitHub mirror state, checked against the branches GitHub has
right now.

```bash
gs repo mirror-status [<ns>/<name>]
```

This command takes no flags of its own. Omit the argument to target the repo in
the current directory. Each branch shows one of:

| State     | Meaning                                                                                                                             |
| --------- | ----------------------------------------------------------------------------------------------------------------------------------- |
| `ok`      | GitHub and GitStack have the same commit. A branch pushed to GitHub some other way is noted as updated outside GitStack.            |
| `missing` | GitHub doesn't have the branch. A resync pushes it.                                                                                 |
| `stale`   | GitHub still has the commit GitStack last pushed, and GitStack has moved on. A resync pushes it.                                    |
| `moved`   | Someone changed the branch on GitHub directly. gs leaves it alone; pick a side with `gs repo pull-github --force` (keep GitHub's) or `gs repo resync-github --force` (keep GitStack's). |
| `managed` | The branch is GitHub-managed (`[mirror] github_managed` in `.gitstack/policy.toml`): GitStack follows GitHub and never pushes it. |
| `failing` | The last mirror push failed, with the error and the last commit confirmed on GitHub. It stays `failing` until the branch's next successful push, or until a pull from GitHub finds the branch in sync. |
| `conflict` | A tag that GitHub and GitStack have at different objects. GitStack keeps its own, since tags never move. To take GitHub's, a repo owner deletes the tag in GitStack and runs `gs repo pull-github --tags`; to keep GitStack's, delete it on GitHub. |

The output ends with the command to run next, if any.

```bash
gs repo mirror-status acme/payments
```

## gs repo pull-github

Bring GitHub's branches into GitStack.

```bash
gs repo pull-github [--force <branch>]... [--accept-owner-files] [--tags] [--dry-run] [<ns>/<name>]
```

Omit the argument to target the repo in the current directory. It never pushes
to GitHub. Each branch is reported as up to date, fast-forwarded to GitHub's
commit, created (it existed only on GitHub), or skipped: when GitHub and
GitStack differ, or GitStack is ahead, the branch is left as it is. Name a
branch with `--force` to set GitStack's copy to GitHub's version, for example
after a rollback done on GitHub:

```bash
gs repo pull-github --force production acme/payments
```

`--force` never overwrites the default branch (land a revert there instead) or
a branch with open reviews (land or abandon them first); those are reported as
skipped. `--dry-run` shows what would change without changing anything. Only repository
owners can pull. GitStack also pulls every branch GitHub has moved ahead on its
own, every 15 minutes while the repo is active and at least hourly while it is
quiet.

The default branch is held when GitHub's commits change `.gitstack/policy.star`
or `.gitstack/policy.toml`, since those change only with a repo owner's approval. After checking the change on GitHub, a repo owner takes it with
`--accept-owner-files`:

```bash
gs repo pull-github --accept-owner-files acme/payments
```

A tag made on GitHub comes into GitStack on its own, with the commits it
points at. A tag deleted on GitHub stays in GitStack. `--tags` also creates
every tag GitHub has and GitStack lacks, in one pass: tags made before GitStack
followed them, or ones whose notice from GitHub never arrived. A tag the two
sides have at different objects stays as GitStack has it and shows as a
`conflict` in `gs repo mirror-status`.

```bash
gs repo pull-github --tags acme/payments
```

## gs repo prune

Delete branches already merged into the default branch, on both GitStack and its
GitHub mirror. Prune is part of the cleanup flow and is documented in
[Landing & cleanup](/docs/landing-and-cleanup).

```bash
gs repo prune [<ns>/<name>]
```

## gs repo rewrite-history

Remove content from a repository you own, its landed history included: a leaked
key, a customer's data, a file that should never have been committed. Every
commit after the first one that had it gets a new id, and reviews, comments and
approvals move over to the new commits.
[Removing content from history](/docs/removing-content-from-history) walks
through it.

Revoke a leaked key before anything else. Anyone who cloned the repository, or
read it before the rewrite, still has it.

```bash
gs repo rewrite-history remove acme/payments --text-file removed.txt --path docs/partners.md
```

| Command | Does |
| --- | --- |
| `gs repo rewrite-history remove [<ns>/<name>] [<dir>]` | Copies the repository's history into a new folder, takes the texts and paths you name out of every commit, checks the copy, and uploads it. `--text-file` has one text per line, and `--path` names a file or folder (repeatable). `--dry-run` shows where each one is and uploads nothing. A text or path that is nowhere stops it, unless you pass `--allow-missing`. |
| `gs repo rewrite-history prepare [<ns>/<name>] [<dir>]` | Clones every branch, tag, lane and patchset into a new folder, and saves the history as it is there in `before-rewrite.bundle`. |
| `gs repo rewrite-history check --text-file <file>` | Searches every file, file name and commit message of the rewritten clone. The file has one text per line, or is the one you gave `git filter-repo --replace-text`. The text never leaves your machine. |
| `gs repo rewrite-history submit` | Uploads the rewritten clone. The server checks it, prints what would change, and changes nothing. `--commit-map` names another tool's map of old to new commit ids; `--json` prints the server's answer. |
| `gs repo rewrite-history status [<ns>/<name>]` | Shows the repository's rewrites, and the steps left of one that was applied. |
| `gs repo rewrite-history retry [<ns>/<name>]` | Runs the steps that are left now, rather than at the server's next try. |
| `gs repo rewrite-history cancel [<ns>/<name>]` | Discards a rewrite that was not applied. |

`remove` and `submit` end with a link. The rewrite is applied on that page, by an owner who
signed in within the last 10 minutes. No token can apply it, and an agent's
token cannot upload one either. It waits 7 days, then expires.

The server takes a rewrite that changes content, messages, authors or dates. It
refuses one that drops, adds or reorders commits, which is what
`--prune-empty never` is for. It also refuses when a branch or tag moved since
`prepare`: prepare a new clone and rewrite that. On a busy repository, run
[gs repo archive](#gs-repo-archive-and-gs-repo-unarchive) first; an archived
repository can still be rewritten.

Open stacks built on commits that change are in the way. Land or abandon them,
then start again.

A rewrite that `remove` cannot make, such as one that changes an author's name
throughout or renames files, takes another tool in between:

```bash
gs repo rewrite-history prepare acme/payments
cd payments-rewrite.git
git filter-repo --prune-empty never --mailmap ../names.txt
gs repo rewrite-history submit
```

## Read a repo without a clone

These commands read a repository over the API, from any directory, with no
clone. Each takes the repo as its first argument (a bare `name` resolves
against your own namespace). A rev is a branch, tag or commit; when a branch
and a tag share a name, the branch wins. All of them accept `--json`.

```bash
gs repo cat acme/payments main:src/auth/login.go
gs repo ls acme/payments main:src/auth
gs repo search acme/payments "func Login" --path "src/**"
gs repo symbols acme/payments Login
gs repo refs acme/payments Login --from src/auth/login.go --line 42
gs repo log acme/payments main -- src/auth/login.go
gs repo diff acme/payments main...fix-login --stat
```

| Command | Shows |
|---|---|
| `gs repo cat <repo> <rev>:<path>` | A file's contents |
| `gs repo ls <repo> <rev>[:<path>]` | A folder's entries, folders ending in `/` |
| `gs repo search <repo> <query>` | Matching lines as `path:line:text`. `--regex` takes an RE2 expression, `--case` and `--word` narrow the match, `--path` limits it to files matching a glob, and `--rev` picks what to search |
| `gs repo symbols <repo> <query>` | Functions, types, constants and variables whose name matches |
| `gs repo refs <repo> <name>` | Where a name is defined and used. `--from` and `--line` say where you saw it, so the right definition comes first |
| `gs repo log <repo> [<rev> [-- <path>]]` | Commits, newest first, optionally only those touching a path. `-n` sets how many (50 by default, at most 500) |
| `gs repo diff <repo> <base>...<head> [-- <path>]` | What head changes since it split from base. `<base>..<head>` compares the two tips directly. `--stat` lists files with line counts and `--name-only` lists paths |

A large diff is cut at 100 files, 2 MiB in total, or 512 KiB for one file.
`gs repo diff` says when it cut one and prints the command that fetches that
file's diff on its own.

## Edit a repo without a clone

`gs repo get` and `gs repo commit` make small edits from any directory,
with no clone. `get` downloads the files you name (a folder brings
everything in it) into a folder and records the commit they came from.
Edit them with any tool, then `commit` sends back only the files that
changed, and the server builds the commit on that recorded commit.

```bash
gs repo get acme/payments main src/auth --into ./work
# edit ./work/src/auth/login.go
gs repo commit acme/payments --from ./work --branch fix-login \
  -m "auth: reject empty passwords" --review -t "auth: reject empty passwords"
# add ./work/src/auth/empty_test.go
gs repo commit acme/payments --from ./work -m "auth: test the empty case" \
  --add src/auth/empty_test.go
```

| Command | Does |
|---|---|
| `gs repo get <repo> <rev> <path>... --into <dir>` | Writes each file at its repo path under `<dir>` and records the repo and commit in `<dir>/.gs-repo.json`. A file you already edited there is never overwritten. Symlinks and submodules are skipped |
| `gs repo commit <repo> --from <dir> --branch <branch> -m <message>` | Commits the downloaded files that differ from the recorded commit. `--add <path>` (repeatable) commits a new file you created in the folder; anything else in the folder is listed and never sent. `--delete <path>` (repeatable) deletes a file. `--review -t <title>` opens a review with the commit. The folder then records the new commit, so the next commit builds on it and goes to the same branch |

The commit lands on the branch the way a push of it would:

- A new branch is created.
- On a branch with a stack, the commit adds a patchset to the top review,
  or opens a review on top with `--review`.
- An existing branch that moved since the `get` refuses the commit
  (`branch_moved`), so you never overwrite work you did not see. Get the
  files again into a new folder and redo the edit.
- A review below the top of a stack is edited from a clone.
- No git hooks run, since there is no local repo to hold them.

Builds and tests run in CI (`gs review ci`). To build and test locally,
clone instead: `gs clone --partial` downloads file contents only as they
are needed.
