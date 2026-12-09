---
title: CLI conventions
description: Global gs behavior covering output flags, git passthrough commands, and the version, help, skill, and ui utilities.
section: reference
date: 2026-07-17
tags: [cli, reference, git]
---

# CLI conventions

A few behaviors hold across every `gs` command. There is one set of global
output flags for humans and scripts, and one design rule worth stating up
front. `gs` is the only tool that writes to a GitStack repo, so raw git stays
read-only. This page documents those flags, the git commands `gs` forwards
straight through, and the utility commands (`version`, `help`, `skill`, `ui`)
that sit outside the stacking workflow.

## Global flags

Every command accepts the same output flags. They are persistent, so they work
before or after the subcommand name.

```bash
gs [--plain] [--json] [--no-color] [--verbose] [--profile <name>] <command> [args]
```

| Flag | Effect |
| --- | --- |
| `--plain` | Stable, uncolored, untruncated output for scripts. |
| `--json` | Machine-readable JSON instead of the formatted view. |
| `--no-color` | Drop color but keep the normal layout. |
| `--verbose`, `-v` | Expand detail the default view collapses. |
| `--profile <name>` | Run this one command as a named auth profile. See [Configuration & files](/docs/configuration-and-files) for how profiles resolve. |
| `--help`, `-h` | Show help for `gs` or the current subcommand. |
| `--version` | Print the version and exit. |

Reach for `--plain` when a shell pipeline reads the output. Columns stay stable
and nothing is truncated or recolored, so `grep` and `awk` see the same text on
every run. Reach for `--json` when a program consumes the result and you want
structured fields for `jq`. The default view is tuned for reading in a terminal
and may truncate or recolor as the window changes.

> [!tip] Flags work in either position
>
> Because the output flags are persistent, `gs --plain stack` and
> `gs stack --plain` do the same thing. Put the flag wherever it is easiest to
> type.

Three environment variables also choose who gs acts as. `GS_PROFILE` names an
auth profile, like `--profile` for every command in the shell. `GS_TOKEN` and
`GS_SERVER` supply a token and its server directly, for machines with no
`gs login`; `GS_TOKEN` wins over any profile. `gs auth token` prints the token
gs would use, for scripts that call the API. See
[Configuration & files](/docs/configuration-and-files) for the details.

> [!warn] `-v` is overloaded
>
> `-v` is the short form of `--verbose` on a subcommand, but on its own
> `gs -v` prints the version. If you want verbose output, pair `-v` with a
> command or spell out `--verbose`.

## JSON output and errors

Under `--json` a command that supports it prints one JSON document to
stdout. Progress text that would normally print goes to stderr, so stdout
always parses. The commands tools run most often print these shapes, each on
one line:

| Command | Prints |
| --- | --- |
| `gs push` | `{"branch", "up_to_date", "patchsets": [{"review_id", "num", "kind"}]}` |
| `gs commit`, `gs amend` | `{"sha", "review_id"}`, where `review_id` is the review the commit joined (absent when it joined none) |
| `gs review create` | `{"review_id", "url", "position", "push"}` |
| `gs commit --review` | the commit fields and the create fields together, with `review_id` naming the new review |
| `gs whoami` | `{"handle", "ulid", "server", "profile"}` |

A patchset `kind` is `initial`, `extended`, `revised` or `rebased`. When a
create or commit also pushes, the push is nested as `push`, in the `gs push`
shape. When it does not push (`--no-push`, a `gs review create` carve below
uncovered commits, or a `gs commit --review` that leaves other uncommitted
changes in the tree), `push` is absent and
`"push_deferred": true` says the stack still needs one. With `--description`,
`description` reports `set`, `kept` (the stack already had one) or `failed`.

When a command fails under `--json`, stdout stays empty, the exit status is
non-zero, and stderr ends with an error envelope:

```json
{"error":{"code":"manifest_diverged","message":"local manifest diverged from server","hint":"gs sync"}}
```

`code` is a stable snake_case name. Server refusals keep the server's own
code (`no_lgtm`, `behind_base`, `branch_not_found`, and so on), and gs adds
its own, such as `not_signed_in`, `token_rejected`, `server_unreachable`,
`uncommitted_changes`, `manifest_diverged`, `remote_moved`, `detached_head`
and `no_uncovered_commits`. An error gs cannot classify reports `error`. `hint` is
the command that fixes it, the same text as the `next:` line a terminal
shows, and is empty when there is none. If `gs review create` or
`gs commit --review` creates a review and then fails to push it, the envelope
also carries `"review": {"review_id", "url", "position"}`. The review exists;
run `gs push` (the hint) rather than creating it again.

## Exit status

gs exits 0 when a command succeeds and non-zero when it fails, with or
without `--json`. A few commands answer a question with their exit status, so
a script can branch on it without parsing output:

| Command | Exit status |
| --- | --- |
| `gs whoami` | Non-zero when you are signed out, the server rejects the token, or gs can't reach the server. |
| `gs cleanup --dry-run` | 0 only when every review on the branch landed or was abandoned and its content is on the base. |
| `gs checks --wait` | Non-zero when a requested check failed. |
| `gs policy check` | 1 when `.gitstack/policy.star` doesn't compile or fails on a review. |
| `gs vouch check <user>` | 0 vouched, 1 denounced, 2 unknown. |

## Git passthrough commands

The manifest tracks each review's tip SHA, and every `gs` write verb keeps it
consistent. A raw `git commit` or `git rebase` would move SHAs the manifest
still points at and corrupt the stack. Raw git stays read-only.

To keep read-only work in one tool, `gs` forwards the common git read commands
straight to git:

| Command | Runs |
| --- | --- |
| `gs diff` | `git diff` |
| `gs log` | `git log` |
| `gs show` | `git show` |
| `gs blame` | `git blame` |
| `gs grep` | `git grep` |
| `gs fetch` | `git fetch` |

Everything after the command name is handed to git unchanged, flags included, so
`gs log --oneline -20` and `gs diff HEAD~2 -- internal/` behave exactly like
their git equivalents.

```bash
gs log --oneline -10
gs diff --stat HEAD~3
```

> [!info] `gs <passthrough> --help` shows git's manual
>
> Because arguments pass through untouched, `gs diff --help` runs `git diff
> --help` and opens git's own man page, not a gs help screen. For gs behavior,
> read this page instead.

Three write commands also hand their arguments to git, each with a guard in
front:

| Command | Runs | Guard |
| --- | --- | --- |
| `gs rm` | `git rm` | refuses a path that names gs's own files in `.gitstack/` |
| `gs mv` | `git mv` | refuses such a path as source or destination, and refuses moving `.gitstack/` itself |
| `gs bisect` | `git bisect` | starts only from a clean tree, and holds every gs write verb until `gs bisect reset` |

`gs rm` and `gs mv` stage deletes and renames the way
[`gs add`](/docs/commits-and-syncing#gs-add) stages edits.
[`gs bisect`](/docs/stacks-and-navigation#gs-bisect) checks out the commits it
tests, so gs write verbs refuse until the bisect ends. For these three,
`--help` shows gs's own help screen.

The write verbs that would desync the manifest are guarded. `gs pull`,
`gs rebase`, `gs merge`, `gs reset`, and `gs cherry-pick` do not run git. They
print a short message pointing at the gs equivalent: `gs pull` sends you to
[`gs sync`](/docs/commits-and-syncing#gs-sync), `gs rebase` to
[`gs amend`](/docs/commits-and-syncing#gs-amend), and `gs cherry-pick` to
[`gs pick`](/docs/commits-and-syncing#gs-pick), which applies commits and
records them the way `gs commit` does.

Two raw git commands stay sanctioned because they touch only the working tree:
`git restore <file>` and `git stash`. Typing `gs restore` or `gs stash` prints
that guidance. Avoid `git stash --all`: it stashes `.gitstack/`, where the
manifest lives.

Tags work the same way. `gs tag` and `gs tag -l <pattern>` list tags through
`git tag -l`, and `git describe` stays fine to run. Making or deleting a tag is a
write, so it goes through [`gs tag`](/docs/landing-and-cleanup#gs-tag), which
pushes the one tag for you. `gs push --tags`, and `gs push` naming a tag, push
nothing and point you at `gs tag`.

## gs remote

Inspect git remotes without leaving the read-only boundary.

```bash
gs remote [-v]
gs remote get-url <name>
gs remote show [name]
```

`gs remote` is a passthrough like the others, but it accepts read-only forms
only. The allowed calls are `gs remote`, `gs remote -v`, `gs remote get-url
<name>`, and `gs remote show [name]`.

```bash
gs remote get-url origin
```

> [!warn] Mutating forms are refused
>
> Anything that would change a remote (`add`, `set-url`, `remove`) is rejected
> with a message listing the forms `gs remote` does accept. Use raw git if you
> must reconfigure a remote directly.

## gs version

Print the version and build metadata.

```bash
gs version
```

`gs version` prints the version followed by the commit, build date, builder, Go
version, and platform, one field per line. It takes no flags of its own.

```bash
$ gs version
gs 0.3.1
commit: b2e41f7
built: 2026-08-03T20:41:07Z
built-by: goreleaser
go: go1.26.5
platform: darwin/arm64
```

For a quick check, `gs --version` and `gs -v` print only a single
`gs version <v>` line, which is enough for a script that just needs the number.

## gs update

Upgrade gs to a newer release.

```bash
gs update            # the newest release your server supports
gs update 0.12.3     # a given release, never older than this gs
gs update --check    # say what would happen, change nothing
```

`gs update` installs only signed releases from GitStack's release repo. It
checks the release's signature and the archive's checksum before it replaces
the binary, and it never installs a version older than the one you run. With
no version it picks the newest release the active profile's server supports,
and says so when a newer one needs a newer server.

A gs installed by Homebrew, Scoop or a `.deb`/`.rpm` package is upgraded with
that tool instead: `gs update` prints the command and changes nothing. When
gs cannot write the folder it is installed in, it leaves the verified binary
in a temporary folder and prints the `sudo install` line that puts it in
place.

## gs help

Show help for `gs` or any command.

```bash
gs help [command]
```

| Form | Shows |
| --- | --- |
| `gs help` | The top-level command list (same as `gs --help`). |
| `gs help <command>` | Help for that command (same as `gs <command> --help`). |
| `gs help help` | The help command's own usage. |

`gs help commit` and `gs commit --help` print the same screen, so use whichever
reads better in the moment.

> [!info] Looking for the `workflow` and `refs` topics?
>
> For the everyday workflow, read the
> [Getting Started](/docs/getting-started) guide. For review, commit, and thread
> reference syntax, read [Reference syntax](/docs/reference-syntax).

## gs skill

Emit the GitStack agent skill so an AI coding agent reaches for `gs` instead of
raw git.

```bash
gs skill install [path]
```

| Flag | Effect |
| --- | --- |
| `--force`, `-f` | Overwrite a file you edited or that gs did not write. |

`gs skill install` writes the bundled SKILL.md, the document that teaches an
agent such as Claude Code how GitStack works and when to use `gs` rather than a
raw git write. With no path it prints the skill to stdout, so you can pipe or
redirect it anywhere. With a path it writes to that file and creates parent
directories as needed. If the path is an existing directory or ends in a
separator, the skill lands at `<path>/gitstack/SKILL.md`, the usual
skills-directory layout.

```bash
gs skill install ~/.claude/skills/
```

That writes `~/.claude/skills/gitstack/SKILL.md`. Running it again over a copy
gs wrote needs no flag; add `--force` to replace a copy you edited. A gs built
from source still installs when you ask, and says the copy is a dev copy.

> [!tip] Install it during setup
>
> If an agent works in your repos, install the skill when you install gs. An
> agent without it falls back on the raw git writes it learned everywhere else,
> and those bypass the stack tracking. The
> [getting started guide](/docs/getting-started) covers this as part of a fresh
> install.

## gs ui

Open the configured GitStack server UI in your browser.

```bash
gs ui [--no-browser]
```

| Flag | Effect |
| --- | --- |
| `--no-browser` | Print the URL but do not launch a browser. |

`gs ui` reads your saved server address and opens it with the system browser
opener (`open`, `xdg-open`, or `start`). It also prints the URL to stderr. Run
`gs login` first; without saved config the command cannot find the server.

```bash
gs ui --no-browser
```

Use `--no-browser` on a headless machine or when you would rather copy the URL
yourself.

> [!info] No local daemon
>
> `gs ui` is a shortcut to gitstack.sh. All UI rendering happens on the server;
> the CLI just points your browser at the right page.
