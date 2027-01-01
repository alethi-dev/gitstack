---
title: Server commands
description: The gitstack-server subcommands and their flags, how to run each one inside Docker Compose, and the gsadmin commands an operator of a self-hosted server uses.
section: self-host
slug: self-host-commands
date: 2026-11-15
tags: [self-hosting, reference, cli, gsadmin]
---

# Server commands

This reference is for whoever operates a server, which takes two programs.
`gitstack-server` ships in the image. It runs the server, and its
subcommands check settings and repair state from inside the container.
`gsadmin` runs on your own machine and talks to the server over HTTPS as a
site admin, for the day-to-day work of managing accounts, repos and
storage.

## Running gitstack-server in compose

Beside the running server, `exec` starts a subcommand in the server's
container, as the server's own user:

```bash
docker compose exec -u gitstack gitstack gitstack-server <command>
```

When the server is not running, or must not be, `run` starts it in a fresh
container with the same image, environment and volumes:

```bash
docker compose run --rm --no-deps --entrypoint gitstack-server gitstack <command>
```

`--no-deps` leaves Postgres as it is, so start it first if it is down
(`docker compose up -d --wait postgres`). A `run` command runs as root, and
the image's entrypoint gives anything it wrote under `/data` back to the
server's user the next time the server starts.

| Command | Run it with | When |
| --- | --- | --- |
| [`serve`](#gitstack-server-serve) | the image's entrypoint | It is the server. |
| [`check-config`](#gitstack-server-check-config) | `run` | Before you start or change the server. |
| [`admin login-link`](#gitstack-server-admin-login-link) | `exec` | Someone cannot sign in. |
| [`settings forget-github`](#gitstack-server-settings-forget-github) | `run` | `GITSTACK_SECRET_KEY` is lost and the stored GitHub App does not open. |
| [`storage bind`](#gitstack-server-storage-bind) | `run` after a restore, `exec` for a new bucket | When the server refuses its object store, or a new bucket needs linking. |
| [`storage time-reads`](#gitstack-server-storage-time-reads) | `exec` | To measure how fast the server reads its bucket. |
| [`reviews raise-counters`](#gitstack-server-reviews-raise-counters) | `run`, server stopped | A repo's review counter is behind the numbers its refs name. |

`gitstack-server hook` is for git's hooks, which the server installs
itself, and `gitstack-server dev` refuses to run without
`GITSTACK_DEV_AUTH=true`, which only a server on `localhost`, listening on
a loopback address, accepts.

## gitstack-server serve

Runs the server. The image's entrypoint starts it, so you never type it in
compose. It takes no flags; every setting is an environment variable (see
[Server configuration](/docs/self-host-configuration)).

On `SIGTERM` it shuts down in steps, so a push in flight can finish:

1. It stops taking new git requests, which get a 503 with `Retry-After`
   that `gs` retries, and waits up to 120 seconds for the pushes and
   fetches already running.
2. It gives HTTP requests 5 seconds to finish.
3. It waits up to 15 seconds for queued pushes to the GitHub mirror.

`compose.yaml` sets `stop_grace_period` on the `gitstack` service to cover
the first two steps, so `docker compose stop`, `down` and `up -d` wait for
running pushes to finish. A `compose.yaml` without that line lets Docker
kill the server after 10 seconds; take the current one from a release
([Upgrades](/docs/self-host-upgrades#upgrade)).

## gitstack-server check-config

Checks the server's settings without starting it, and exits 0 when the
server would start and 1 when it would not:

```bash
docker compose run --rm --no-deps --entrypoint gitstack-server gitstack check-config
```

| Flag | Effect |
| --- | --- |
| `--json` | Print the result as one JSON object. |

[Check the settings](/docs/self-host-configuration#check-the-settings)
lists what it checks and what it leaves out.

## gitstack-server admin login-link

Prints a one-time link that signs in to an account, for someone who has
lost every way in. Before you mint one, confirm who is asking through a
channel outside GitStack, since whoever opens the link has the account.

```bash
docker compose exec -u gitstack gitstack gitstack-server admin login-link alice
```

```text
One-time link to @alice, valid until <time>:
https://git.example.com/login/link#<token>
```

| Flag | Effect |
| --- | --- |
| `--admin` | Make the account a site admin once the recovery completes. |

The link works once, for 10 minutes. Its session reaches only a recovery
page, where the person adds a sign-in method (a passkey, GitHub or the OIDC
provider) before anything else. The link itself goes to standard output and
the notes to standard error, so `> link.txt` keeps the link alone.

- On a server with no accounts, it first creates the account with that
  handle. Pass `--admin` to make it the server's admin.
- It refuses a disabled account; enable it first with
  `gsadmin user enable`.
- It warns when the server offers no sign-in method the account could
  add, because the recovery cannot finish until you configure one and
  restart.
- Each link is recorded in the audit log as `auth.login_link`.

See [Claim the server and sign in](/docs/self-host-sign-in) for account
recovery.

## gitstack-server settings forget-github

Removes the GitHub App that Connect GitHub stored in the database, for a
server whose `GITSTACK_SECRET_KEY` is lost. The App's keys are sealed with
that key, so a server started with another one waits on them and answers
503 ([The secret key](/docs/self-host-backups#the-secret-key)). The command
needs only `GITSTACK_DATABASE_URL`, no secret key, and runs with the server
up or down:

```bash
docker compose run --rm --no-deps --entrypoint gitstack-server gitstack settings forget-github
```

It lists the App's stored settings, marking the sealed ones, and asks
`Remove them? [y/N]`. It then removes all ten `gh_app_*` settings, the same
ones Disconnect on Admin, Server removes, and records
`settings.forget_github` in the audit log. A server waiting on those
settings starts serving within a few seconds; one already serving keeps
the App it loaded until it restarts. The App itself stays on GitHub, so
delete it there, then connect a new one at `/admin/server#github`.

| Flag | Effect |
| --- | --- |
| `--yes` | Remove without asking. |

## gitstack-server storage bind

Links the object store to the database. The server checks that the two
belong together when it starts and refuses an object store that another
database owns, which is what a database restored from a dump looks like.
It needs no running server, so after a restore, which the server will not
start on, run it in a fresh container:

```bash
docker compose run --rm --no-deps --entrypoint gitstack-server gitstack storage bind
```

After a restore, the first run refuses and names the store's id. If the
dump is the backup of the database that owned the store, run it again with
that id:

```bash
docker compose run --rm --no-deps --entrypoint gitstack-server gitstack storage bind --adopt <id>
```

| Flag | Effect |
| --- | --- |
| `--adopt <id>` | Make this database the store's owner, after a restore or a move to a new database. The id must be the one the refusal names. |
| `--force` | Link a store that has no marker yet but already holds repo files this database never recorded. |

It prints `already linked: <id>` when there is nothing to do. A folder
store (`file://`) links itself the first time the server starts. A bucket
is linked once, beside the running server, with `exec` or with
[`gsadmin storage bind`](#gsadmin-storage)
([An S3-compatible bucket](/docs/self-host-storage#an-s3-compatible-bucket)).

## gitstack-server storage time-reads

Times downloads of existing packs from the object store. It fetches the
largest, the median and the smallest pack in full, then the largest in
ranged parts at once.
It only reads, so it can run beside the serving server, and it tells you
how fast the server's own machine reaches an S3 bucket.

```bash
docker compose exec -u gitstack gitstack gitstack-server storage time-reads
```

| Flag | Default | Effect |
| --- | --- | --- |
| `--rounds <n>` | `3` | Downloads of each pack. |
| `--parts <n>` | `4` | Ranged parts the largest pack is split into, downloaded at once. |

## gitstack-server reviews raise-counters

Raises each repo's review and push counters past every review number and
push number its refs and records name, so new reviews and pushes get
numbers no earlier one used. A restore from
[Backups and restore](/docs/self-host-backups) needs no raise, since the
counters and the refs are both in Postgres and come back together. It
needs the server stopped (or in maintenance mode):

```bash
docker compose stop gitstack
docker compose run --rm --no-deps --entrypoint gitstack-server gitstack reviews raise-counters --all
docker compose up -d
```

It prints `<ns>/<name>: counters raised to R<n> and P<n>` for each repo.
Name repos (`alice/api alice/web`) in place of `--all` to raise only
theirs. With the server running it refuses and says to stop it.

| Flag | Effect |
| --- | --- |
| `--all` | Every registered repo. |

## gsadmin

`gsadmin` is the operator CLI. It runs on your own machine rather than in
the server's container, so it comes as a release download beside `gs`,
built for macOS and Linux on `amd64` and `arm64`. There is no Windows
build. Take the release your server runs, check the archive against the
release's checksums, and put `gsadmin` on your `PATH`:

```bash
v={{release}}   # the release your server runs, the one its compose.yaml came from
os=$(uname -s | tr '[:upper:]' '[:lower:]')
arch=$(uname -m | sed 's/x86_64/amd64/; s/aarch64/arm64/')
base=https://github.com/alethi-dev/gitstack-releases/releases/download/v$v
curl -fsSLO "$base/gsadmin_${v}_${os}_${arch}.tar.gz"
curl -fsSLO "$base/gitstack_${v}_checksums.txt"
sha256sum --ignore-missing -c "gitstack_${v}_checksums.txt"
tar -xzf "gsadmin_${v}_${os}_${arch}.tar.gz" gsadmin
sudo install gsadmin /usr/local/bin/
gsadmin version
```

On macOS, check the archive with `shasum -a 256 --ignore-missing -c`
instead of `sha256sum`. The checksums file carries a minisign signature;
[Verify a release](/docs/self-host-upgrades#verify-a-release) checks it.
The archive also holds `LICENSE`, since `gsadmin` is under the AGPL like
the server. To build it yourself instead, see
[Build from source](/docs/self-host-from-source).

### Connect gsadmin to a server

`gsadmin` keeps the servers it can reach as named environments in
`~/.config/gsadmin/config.toml` (or the file `GSADMIN_CONFIG` names). Sign in to one with your admin account:

```bash
gsadmin login --env home --server https://git.example.com
```

That runs the same browser sign-in as `gs login` and stores the device
token it gets in the environment. The first environment you log in to
becomes the default. The file then reads:

```toml
default_env = "home"

[env.home]
server = "https://git.example.com"
token = "..."
```

| Flag | Effect |
| --- | --- |
| `--server <url>` | The server to sign in to. Needed the first time; later logins reuse the environment's. |
| `--device-name <name>` | The label the token gets on the server. Default `<hostname>-gsadmin`. |

The account must be a site admin, or the server refuses every admin
command with a 403. Every command takes two global flags:

| Flag | Effect |
| --- | --- |
| `--env <name>` | The environment to use. Without it, `default_env`, or the only one configured. |
| `--json` | Print JSON in place of tables. |

`gsadmin env` shows which environment a command would use and whether it
has a token, without printing the token. `gsadmin version` prints the
build.

Commands that destroy something ask you to type the target's name back,
or take it as `--yes <name>` when no terminal is attached.

### gsadmin status, users and repos

| Command | Does |
| --- | --- |
| `gsadmin status` | The server's version, uptime and state. |
| `gsadmin users` | Every account. |
| `gsadmin repos` | Every repo and its state. |
| `gsadmin repo show <ns>/<name>` | One repo in detail. |
| `gsadmin repo visibility <ns>/<name> <public\|private>` | Make a repo public or private. |
| `gsadmin repo delete <ns>/<name>` | Delete a repo. |
| `gsadmin repo rename <ns>/<name> <new-name>` | Rename a repo within its namespace. The old name redirects to it until someone creates a repo there. `--yes <ns>/<name>` confirms without a prompt. |
| `gsadmin repo archive <ns>/<name>` | Make a repo read-only: clones, fetches and pages keep working, and every push, review, comment, issue and CI run is refused. |
| `gsadmin repo unarchive <ns>/<name>` | Let an archived repo take writes again. |
| `gsadmin repo github-link <ns>/<name> --owner <owner> --repo <repo>` | Record the GitHub owner and name of a linked repository GitHub renamed or transferred, when the link did not follow it. The repository id stays; the server checks the new name against it. |
| `gsadmin repo restore-main <ns>/<name> --sha <sha>` | Reset the repo's default branch to a commit. |
| `gsadmin repo pull <ns>/<name>` | Bring GitHub's branches into the repo, moving them only forward. `--dry-run` shows the plan; `--force <branch>` (repeatable) overwrites a branch that has diverged. |
| `gsadmin repo mirror-retry <ns>/<name>` | Retry the push to the GitHub mirror. |
| `gsadmin repo resync <ns>/<name>` | Pull the repo's GitHub issues and pull requests again. |

### gsadmin user

| Command | Does |
| --- | --- |
| `gsadmin user show <handle>` | One account in detail. |
| `gsadmin user set-admin <handle>` | Make the account a site admin. |
| `gsadmin user unset-admin <handle>` | Take site admin away. |
| `gsadmin user disable <handle>` | Block sign-in and revoke the account's sessions and tokens. |
| `gsadmin user enable <handle>` | Let a disabled account sign in again. |
| `gsadmin user logout <handle>` | Revoke the account's sessions and device tokens. |
| `gsadmin user delete <handle>` | Delete the account. |
| `gsadmin user set-invite-quota <handle> <n>` | Set how many invites the account can send. |
| `gsadmin user invites <handle>` | The account's invites: issued, accepted and remaining. |

`gsadmin invites tree` prints who invited whom, at every depth.

To get someone back into an account, use
[`gitstack-server admin login-link`](#gitstack-server-admin-login-link).

### gsadmin org

| Command | Does |
| --- | --- |
| `gsadmin org members <org>` | The org's members, their roles and the seat count. |
| `gsadmin org member add <org> <handle>` | Add an account to the org. `--role` is `owner`, `admin` or `member` (the default). |
| `gsadmin org member remove <org> <handle>` | Remove a member. |
| `gsadmin org member set-role <org> <handle> <owner\|admin\|member>` | Change a member's role. |

### gsadmin storage

| Command | Does |
| --- | --- |
| `gsadmin storage status [<ns>/<name>]` | Each repo's storage state, with the reason for any problem and its last check. |
| `gsadmin storage check [<ns>/<name>]` | Check a repo, or every repo, now. `--full` runs a full `git fsck` (the daily check) in place of the connectivity check the server runs every 15 minutes. |
| `gsadmin storage doctor` | Check every storage invariant across all repos and print each problem with its fix. Exits non-zero unless all is healthy, and changes nothing. |
| `gsadmin rewrite list <ns>/<name>` | A repo's history rewrites, newest first, with how each step after the switch stands. |
| `gsadmin rewrite undo <ns>/<name> <id>` | Put a repo back on the history it had before its last rewrite. Refused once anything was pushed or landed after the rewrite, or once the old files are deleted. |
| `gsadmin rewrite skip <ns>/<name> <id> <step>` | Give up a step that keeps failing, so the ones after it go on. |
| `gsadmin rewrite recover <ns>/<name>` | Apply a rewrite again after the database was restored to before it. The repo is offline until then. |
| `gsadmin storage explain <ns>/<name>` | One repo's storage in plain language, with what to do about each problem. `-v` also lists every ref, pack and object store file behind it. |
| `gsadmin storage history <ns>/<name>` | A timeline of which refs in the repo moved, from what to what, when and by which git process. `--since` takes a duration back from now (`24h`) or an RFC 3339 time; `--ref main` limits it to one ref. |
| `gsadmin storage maintain` | Run the storage maintenance jobs once: compaction, the orphan sweep, the tombstone cleanup and the purge. |
| `gsadmin storage pause-deletes --reason <why>` | Pause the jobs that delete from the object store; they log what they would delete. The reason shows in the status and the audit log. |
| `gsadmin storage resume-deletes` | Show what the paused jobs would delete, then let them run again once you confirm. `--yes` skips the question. |
| `gsadmin storage bind` | Link a bucket to its database, through the running server. `--adopt` takes over the bucket's existing marker and asks you to type its id; `--yes-adopt <id>` does that without asking; `--force` links a bucket with no marker that already holds repo files. |

The deleting jobs delete only with `GITSTACK_STORAGE_DELETES=on`; see
[Storage](/docs/self-host-storage).

### gsadmin rewrite

The ways out of a [history rewrite](/docs/removing-content-from-history) that
went wrong. Owners start and confirm rewrites themselves.

| Command | Does |
| --- | --- |
| `gsadmin rewrite list <ns>/<name>` | The repo's rewrites, newest first, and how each step stands. |
| `gsadmin rewrite undo <ns>/<name> <id>` | Go back to the history from before the last rewrite. Refused once anything was pushed or landed after it, or once the old files are deleted. |
| `gsadmin rewrite skip <ns>/<name> <id> <step>` | Give up a step that keeps failing (`app` or `github`), so the ones after it go on. |
| `gsadmin rewrite recover <ns>/<name>` | Apply a rewrite again after the database was restored to a moment before it. |

### gsadmin reviews

| Command | Does |
| --- | --- |
| `gsadmin reviews check-summaries` | Compare every review's stored summary (its LGTMs and open threads) with its history. `--fix` rewrites the ones that differ, as the server's hourly job does. |
| `gsadmin reviews skip-push <ns>/<name> <branch>` | For a branch whose push the server keeps failing to record, record it as force pushes by the system, which resets those reviews' LGTMs. Shows what it would write unless `--yes <ns>/<name>` is given. |

### gsadmin activity

`gsadmin activity commits` counts each repo's default-branch commits for
the contribution chart on people's profiles. The server already counts new
commits whenever a default branch moves and checks every repo each hour,
so you need it only to recount. After a user's emails, GitHub link or time zone
change, `--rebuild` recounts their earlier commits with the new details.

| Flag | Effect |
| --- | --- |
| `--repo <ns>/<name>` | Only this repo. Without it, every repo. |
| `--rebuild` | Count every commit on each default branch again, in place of only the commits since the last count. |

### gsadmin webhooks

`gsadmin webhooks stats` sums up the webhooks GitHub delivered: volume, how
long each type took to apply, and why any failed.

| Flag | Default | Effect |
| --- | --- | --- |
| `--event <type>` | every type | One event type, such as `check_run`. |
| `--since <duration>` | `24h` | The window to sum over. |
| `--limit <n>` | `10` | How many distinct failure reasons to list, up to 100. |

### gsadmin audit

`gsadmin audit` prints the admin audit log, which records who did what to
which account or repo.

| Flag | Default | Effect |
| --- | --- | --- |
| `--actor <handle>` | everyone | Only what this account did. |
| `--target <id>` | everything | Only actions on this target, such as a repo or an account. |
| `--limit <n>` | `50` | The most rows to print. |

### gsadmin feedback

These commands manage the feature requests and bug reports people send
from the site.

| Command | Does |
| --- | --- |
| `gsadmin feedback list` | Every item. `--kind feature` or `--kind bug` filters; `--archived` lists archived items. |
| `gsadmin feedback show <id>` | One item. |
| `gsadmin feedback respond <id>` | Set the response shown on the item, from `-m <text>` or `-F <file>` (`-F -` reads standard input). |
| `gsadmin feedback resolve <id>` | Mark it resolved. |
| `gsadmin feedback reopen <id>` | Reopen a resolved item. |
| `gsadmin feedback archive <id>` | Hide it from the active list, recoverably. |
| `gsadmin feedback restore <id>` | Bring an archived item back. |
| `gsadmin feedback delete <id>` | Delete it for good. |

### gsadmin oidc

`gsadmin oidc rewrite-issuer <old issuer>` moves every OIDC sign-in from an
old issuer URL to the one in `GITSTACK_OIDC_ISSUER`, for a provider whose
issuer URL changed while its accounts did not. Without it, people whose
sign-in names the old issuer sign in another way and link the provider
again. Moving them to a provider that gives the same subject to a different
person would hand that person the account, so the command makes you say it
is the same provider.

```bash
gsadmin oidc rewrite-issuer https://old-sso.example.com --dry-run
gsadmin oidc rewrite-issuer https://old-sso.example.com --same-provider-same-subjects
```

| Flag | Effect |
| --- | --- |
| `--dry-run` | Count what would move and change nothing. |
| `--same-provider-same-subjects` | Confirm the new issuer is the same provider and gives each person the same subject. Required to move anything. |
| `--yes <old issuer>` | Confirm by repeating the old issuer, for a run with no terminal. |

### Commands for the hosted service

`gsadmin plan` and `gsadmin billing` manage plans and Stripe billing, and
a self-host enforces no plans and bills no one. `gsadmin errors` and
`gsadmin events` read PostHog, which a self-host sends nothing to.
`gsadmin demo` reseeds the hosted demo repos. `gsadmin help` lists every
command, these included.
