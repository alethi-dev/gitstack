---
title: Scoped tokens for CI
description: Give a scheduled job a token for one repo and one branch, so it can open and update a review there and nothing else.
section: guides
date: 2026-12-25
tags: [ci, tokens, agents, cli]
---

# Scoped tokens for CI

Some jobs run without anyone at the keyboard and still propose changes:
a nightly run that copies files from an upstream project, bumps
dependencies or regenerates code, then asks a person to review the
result. Such a job needs a credential, and a `gs login` token is the
wrong one: it can do anything your account can, in every repo, and
anyone who reads the CI secret holds all of that.

A scoped token is made for this job. It reaches one repo, may read it,
and may push only the branches you name. With it the job can open a
review on its branch, push new patchsets to it, and delete the branch
once the review lands. It cannot land or approve anything, comment or
resolve review threads, push the base branch or another branch, reach
another repo, or change settings.

This page sets one up for a job in `alice/dotfiles` that keeps a review
open on the branch `sync-upstream`.

## Make the token

Make the token as yourself, on a machine where you are signed in:

```bash
gs token create --repo alice/dotfiles --push sync-upstream --name "upstream sync"
```

```text
made token 01JFXR6S2Q8V3K4M5N6P7Q8R9T "upstream sync" for alice/dotfiles: read, push sync-upstream; expires 2027-03-25

This is the only time the token is shown. Store it as the secret GS_TOKEN where the job runs, with GS_SERVER beside it:

  GS_TOKEN=gst_...
  GS_SERVER=https://gitstack.sh
```

Or open **Settings**, **Tokens** in the web console, which asks for the
same things and shows the token once.

- `--push` takes a branch or a pattern such as `sync-*`. Repeat it for
  more. A pattern's `*` does not cross a `/`. The base branch is never
  allowed, whatever the pattern says.
- `--expires` is 90 days unless you say otherwise (`30d`, `365d`, or a
  duration such as `36h`), and a year at most. Every token expires.
- You need write access to the repo, and the token keeps needing it: if
  you lose write, the token loses it on its next request.

The token acts as you, and everything it pushes counts as an agent's. A
landing policy that asks for a person's approval, such as
`lgtms(1, by = HUMANS, self = True)`, treats its reviews as agent work:
you can approve them yourself with your own login, while the token can
never approve anything. See
[Working with coding agents](/docs/gitstack-for-agents).

## Store it in CI

Put the token in a secret named `GS_TOKEN` and the server's URL in
`GS_SERVER`. On GitHub Actions, for a repo mirrored to GitHub, a
scheduled workflow looks like this:

```yaml
name: sync upstream
on:
  schedule:
    - cron: "0 6 * * *"
jobs:
  sync:
    runs-on: ubuntu-latest
    environment: gitstack-sync
    env:
      GS_TOKEN: ${{ secrets.GS_TOKEN }}
      GS_SERVER: https://gitstack.sh
    steps:
      - run: curl -fsSL https://gitstack.sh/install.sh | sh
      - run: echo "$HOME/.local/bin" >> "$GITHUB_PATH"
      - uses: actions/checkout@v4
      - run: ./scripts/sync-upstream.sh
```

A secret can be read by any workflow that may use it, a review branch's
included. Keeping it in an environment that only the default branch may
deploy to narrows who can. The token's scope limits what a leak can do.

gs reads `GS_TOKEN` and `GS_SERVER` on every command and needs no
`gs login`. It hands the token to git for its own clones, fetches and
pushes, and writes nothing to disk.

## The job

`scripts/sync-upstream.sh` clones the repo, picks up the review an
earlier run left open, or starts a new branch once the earlier review
has landed, and pushes whatever changed:

```bash
#!/usr/bin/env bash
set -euo pipefail
branch=sync-upstream

gs clone alice/dotfiles "$RUNNER_TEMP/dotfiles"
cd "$RUNNER_TEMP/dotfiles"

open=$(gs review list --branch "$branch" --status open --json | jq length)
if [ "$open" -gt 0 ]; then
  gs switch "$branch"
  gs sync
else
  if git rev-parse -q --verify "refs/remotes/origin/$branch" >/dev/null; then
    gs cleanup "$branch" --force   # an earlier run's review has landed
  fi
  gs switch -c "$branch"
fi

./scripts/pull-upstream.sh   # your step: write upstream's files into the tree

if [ -z "$(git status --porcelain)" ]; then
  echo "nothing new upstream"
  exit 0
fi
gs add .
gs commit -m "sync: upstream $(date -u +%Y-%m-%d)"
if [ "$open" -gt 0 ]; then
  gs push
else
  gs review create -t "Sync from upstream"
fi
```

The first run opens a review. Later runs add a patchset to it while it
is open. Once a person lands it, the next run deletes the old branch
and opens a new review.

## When the token says no

Anything outside the token's scope is refused, and gs says what the
token may do and what to do instead:

```text
gs: push rejected: this token may push only sync-upstream on alice/dotfiles, not main (the base branch, which changes only through a land)
  next: push a branch the token allows and open a review; a person lands it into the base branch
```

```text
gs: this token may read alice/dotfiles and push only sync-upstream there; it cannot be used for POST /api/v1/repos/alice/dotfiles/reviews/R12/land
  next: run it with your own login instead (unset GS_TOKEN)
```

`gs whoami` shows which token a job holds:

```text
Signed in as alice (ulid: 01JFXQ0M4N5P6Q7R8S9T0V1W2X) with a scoped token
Token:       upstream sync (01JFXR6S2Q8V3K4M5N6P7Q8R9T)
Repo:        alice/dotfiles
Scopes:      read, push
Push:        sync-upstream
Expires:     2027-03-25
Profile:     default (via GS_TOKEN)
Server:      https://gitstack.sh
```

## Rotate and revoke

A token past its expiry stops working, and the job fails with the date
it expired and the way out:

```text
gs: this token expired on 2027-03-25
  next: make a new one (gs token create, or Settings > Tokens) and store it as GS_TOKEN
```

Make a new token before the old one expires and replace the secret.
`gs token list` shows each token's expiry and when it was last used, and
`gs token revoke <id>` stops one at once. Settings, Tokens lists and
revokes them too, and the repo's settings page lists every token that
reaches the repo, so its admins can revoke a writer's token there.

[Configuration & files](/docs/configuration-and-files#scoped-tokens)
has the full reference for `gs token`.
