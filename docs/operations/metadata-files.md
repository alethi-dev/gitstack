# Metadata files

GitStack keeps its state in three kinds of files: policy files committed to
the repository, machine-local sidecars the `gs` client writes under
`.gitstack/`, and per-user client files in `~/.config/gs/`. This page lists
all of them. Server-side state is not a file in the repository: manifest
copies and patchset pins are git refs inside the bare repositories, and
review records, comments and approvals are rows in Postgres; see
[backup-and-recovery.md](backup-and-recovery.md) for that inventory.

## Committed policy files

These files live in `.gitstack/` at the repository root and are read from the
default branch. Editing them is a normal code change: commit, review, land.

| File                    | Purpose                                                                                                                                                            |
| ----------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| `.gitstack/policy.toml` | Landing policy: `[checks]` (required CI checks) and `[approvals]` (LGTMs needed, requested reviewers, owner bypass). See [landing-policy.md](landing-policy.md). |
| `.gitstack/checks.toml` | Required-checks land gate, the original form of `[checks]`. Applies only when `policy.toml` sets no `[checks]`. See [required-checks.md](required-checks.md).    |

The server reads them with `git cat-file` against the default branch, so only
the committed version counts. An edit takes effect when it lands.

Both are guarded. A review that touches either needs an LGTM from an existing
repository owner other than its author before it can land (unless an owner
lands it under the owner bypass), and only owners can give that LGTM.

Repository access is not a file. Who can read, write, or own a repo is a
grant the server stores, changed on the repo's settings page or through the
collaborators API by a repo owner, an org owner or admin, or a site admin.
A change takes effect on the next request and is recorded in the audit log.
`.gitstack/owners.toml`, where grants used to live, is no longer read: a repo
that still has one grants nothing through it.

## Machine-local sidecars

The `gs` client writes its working state to `.gitstack/` in the worktree
root, next to the committed policy files. Each linked worktree has its own
set. They stay untracked because `gs` adds `/.gitstack/*`,
`!/.gitstack/*.toml`, `!/.gitstack/issue_templates/` and
`!/.gitstack/policy.star` to `.git/info/exclude`: the sidecars are ignored
and the policy files and issue templates stay visible, so a new
`policy.toml`, `policy.star` or template can be staged with plain `gs add`.
Clones made by older gs versions excluded the whole directory; gs rewrites
that line on its next manifest write, and `gs add` force-stages
`.gitstack/*.toml` and `.gitstack/policy.star` either way.

| File                    | Holds                                                                                                                                                                                                                                               |
| ----------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `branch-reviews.json`   | The manifest: the branch tip, each review's tip SHA, pending thread resolves, and linked issues. Pushed verbatim as a git blob; the server keeps its copy at `refs/gitstack/branches/<branch>/manifest`.                                            |
| `pending-force.json`    | Branches whose next `gs push` must use `--force-with-lease` because a gs verb rewrote history.                                                                                                                                                      |
| `pending-resolves.json` | Thread resolves accumulated from `--resolves` flags, sent with the next push.                                                                                                                                                                       |
| `push-rejected.json`    | The last rejected push. Drives the recovery banner in `gs status` and the `gs sync` hint.                                                                                                                                                           |
| `last-branch`           | The branch HEAD was on before a detached checkout (`gs checkout rN`). `gs top`, `gs push`, `gs commit`, and `gs sync` use it to find the stack while detached; `gs sync` checks that branch out to rebase it, then returns HEAD to the same review. |
| `autostack-fixes.json`  | Autostack pipeline record: the findings its review gate flagged and the diff its auto-fixes introduced.                                                                                                                                             |

The sidecars are how one `gs` invocation hands state to the next. Do not
edit or delete them by hand. A wrong manifest silently corrupts the stack,
and the others degrade recovery. If the manifest and the server disagree,
`gs sync` reconciles them.

One more machine-local file lives in the git directory rather than the
worktree: `<git-common-dir>/gs-profile` (`.git/gs-profile` in a plain
checkout) pins the repository to an auth profile, written by
`gs auth use <name> --repo`. It sits in the common dir on purpose: the pin
is per-repository, shared by every linked worktree of the checkout, and is
never committed.

## Client files outside the repository

Per-user, in `~/.config/gs/`:

| File                   | Holds                                                                                                                                            |
| ---------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------ |
| `config.toml`          | The default profile: server URL, session token, account handle, the optional `default_profile` pointer, the `[update]` nudge cadence, and `[skill] auto_refresh`. |
| `token`                | The default profile's token copy read by the git credential helper.                                                                              |
| `credential-helper.sh` | The git credential helper `gs login` installs. Answers with the profile named by `GS_PROFILE` (exported by gs), else the default profile.        |
| `profiles/<name>/`     | One named auth profile (`gs login --profile <name>`): its own `config.toml` (server, token, handle) and `token` sidecar.                          |
| `update-state.json`    | Machine-managed update-nudge state: the latest version seen and when the last nudge fired. Kept separate so it never churns your settings file.  |
| `skill-state.json`     | Where `gs skill install` put the agent skill, and when gs last reminded you it was out of date. gs keeps those copies current after an upgrade. |

Which profile answers is resolved per invocation: `--profile` flag, then
`GS_PROFILE`, then the repo pin, then the global `default_profile` (falling
back to the default profile). A selector naming a nonexistent profile is a
hard error, never a silent fallthrough to the default identity.

`config.toml` and the `token` files contain session tokens. Treat them like
credentials: keep them out of commits, logs, and pastes.
