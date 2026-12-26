---
title: Scoped tokens for CI
date: 2026-12-25
summary: Give a CI job a token for one repo that pushes only the branches you name and expires. Make one with gs token create or in Settings, Tokens.
surface: both
gs_version: 0.24.0
quiet: true
link: /docs/tokens-for-ci
link_label: Scoped tokens for CI
---

A scheduled job that proposes changes no longer needs a login that can do
everything your account can. A scoped token reaches one repo, may read it,
and may push only the branches its patterns match, so the job can open a
review there, push new patchsets and delete the branch once it lands. It
cannot land, approve, comment, resolve threads, push the base branch or
reach another repo, and it expires, after 90 days unless you choose
otherwise.

Make one with `gs token create --repo alice/dotfiles --push sync-upstream
--name "upstream sync"` or under **Tokens** in Settings, and store it as
`GS_TOKEN` beside `GS_SERVER`. What it pushes counts as an agent's.
`gs token list` and Settings show when each token was last used, and a
repo's settings page lists every token that reaches the repo for its
admins to revoke.
