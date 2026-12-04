# Landing policy

A repository's landing rules live in `.gitstack/policy.toml` on its default
branch. The file has two landing tables: `[checks]` (required CI checks, see
[required-checks.md](required-checks.md)) and `[approvals]` (who has to approve
a review before it lands). A third, `[prune]`, names branches `gs repo prune`
never deletes, a fourth, `[mirror]`, names branches GitHub owns, a fifth,
`[landing]`, says what happens when a land turns the base branch red, and a
sixth, `[vouch]`, says who may push lane stacks and file issues (see below).

```toml
# .gitstack/policy.toml
[checks]
enabled = true
required = ["build-and-test", "lint"]

[approvals]
min_lgtms = 2                       # LGTMs from writers or owners other than the author
require_requested_reviewers = true  # every requested reviewer must approve
owners_bypass = false               # owners need the same approvals as everyone

[[approvals.rules]]                 # docs need no LGTM
paths = ["docs/**", "CHANGELOG.md"]
min_lgtms = 0

[[approvals.rules]]                 # the land gate needs 3 and an owner
paths = ["internal/server/review/**"]
min_lgtms = 3
owner_lgtm = true

[prune]
keep = ["staging", "release/*"]     # gs repo prune never deletes these

[mirror]
github_managed = ["production"]     # GitHub owns these; GitStack follows them

[landing]
on_red = "revert"                   # revert a land that breaks the base branch
```

With no `policy.toml` (and no `checks.toml`), a review needs no LGTM, owners
bypass, and no checks are required. A review that changes an owner-controlled
file still needs an owner's LGTM (see below). Both tables are optional; a
missing table or key takes its default. Before the default dropped to 0,
every repo needed one LGTM; set `min_lgtms = 1` to keep that rule.

## Where it is read from

The server reads the file from the base branch with one `git cat-file`, so
only the landed version counts. The policy that applies to a land is always
the one already on the base branch, never the one in the review being landed:
a review that raises `min_lgtms` is itself judged by the old rule.

`policy.toml` is owner-controlled, like `checks.toml`. A
review that changes it needs an LGTM from a repo owner other than its author,
and only owners can give that LGTM. With `owners_bypass = true` an owner can
still land such a review without one, as they always could. When no other
owner could approve it, `gs stack` suggests that land to them
(`next: gs submit R3  (as owner, lands without the approval)`), and the review
page offers it as Land as owner.

On a repo mirrored to GitHub, the default branch never takes a commit made on
GitHub that changes `policy.toml` or `checks.toml`: the webhook
sync, the 15-minute reconcile, and `gs repo pull-github` hold the branch and
report it `held-owner-files`. After checking the change on GitHub, a repo
owner takes it with `gs repo pull-github --accept-owner-files`, which is
audited.

## [approvals]

| Key | Type | Default | Meaning |
| --- | --- | --- | --- |
| `min_lgtms` | integer 0 to 10 | `0` | Active LGTMs a review needs from writers or owners other than its author. `0` lets a writer land their own review with no LGTM. |
| `require_requested_reviewers` | bool | `false` | Every requested reviewer (`gs review reviewers --add`) who can approve must hold an active LGTM. |
| `owners_bypass` | bool | `true` | A repo owner may land without meeting the rest of the policy. |

### Path rules

`[[approvals.rules]]` entries set the approvals for the files they match,
so human review goes to the risky parts of a repo and the easy parts can
land with less.

| Key | Type | Default | Meaning |
| --- | --- | --- | --- |
| `paths` | array of globs | required | The files the rule covers. At least one. |
| `min_lgtms` | integer 0 to 10 | required | LGTMs a review changing a matched file needs. It replaces the top-level `min_lgtms` for those files; it is not added to it. |
| `owner_lgtm` | bool | `false` | A review changing a matched file also needs an LGTM from a repo owner other than its author. |

How a review's requirement is worked out:

- The files are the review's own slice: what its latest patchset changes
  against its base, not the whole stack. A rename counts both the old and the
  new path, so moving a file out of a guarded directory is still guarded.
- Each file takes the last rule with a glob that matches it, as in
  CODEOWNERS. A file no rule matches takes the top-level `min_lgtms`.
- The review needs the largest `min_lgtms` of its files, and an owner's LGTM
  if any file's rule sets `owner_lgtm`. A review that changes no files takes
  the top level.
- An owner's LGTM counts toward `min_lgtms` like any writer's, so
  `min_lgtms = 2` with `owner_lgtm = true` is met by one owner and one writer.
- If the server can't list the review's files (a git failure), the review is
  held to the strictest rule: the largest `min_lgtms` anywhere in the table,
  and an owner's LGTM if any rule asks for one. The verdict says `changed
  files unknown`.

Globs are repo-relative, with no leading `/`. `*`, `?` and `[...]` match
within one path segment, as in Go's `path.Match`; `**` as a whole segment
matches any number of segments, none included. `docs/**` matches `docs/a.md`
and `docs/guide/b.md`; `*.md` matches only `README.md` at the root, while
`**/*.md` matches Markdown at any depth. A trailing `/`, an empty segment, or
`**` inside a segment (`a**b`) is malformed.

When a rule decides, the verdict names it by its first glob: `needs 1 more
LGTM (1 of 2, internal/server/review/**)`, `needs an owner's LGTM
(internal/server/review/**)`. The bypasses, requested reviewers, and the
owner LGTM for owner-controlled files apply as before, on top of the rules.

Rules the table does not change:

- Only an LGTM from a current writer or owner counts. A reader's LGTM, the
  author's own, and a withdrawn one never do. On a review synced from a
  GitHub pull request, or ejected from one, the author is whoever linked
  the GitHub account that wrote the PR (matched by GitHub user id, or by
  login without case where no id was recorded; never by handle), so their
  LGTM does not count either and they are skipped as a requested reviewer.
- The owners are the repo's recorded owner (whoever created or imported it)
  and its owner collaborators; the writers are its write collaborators and,
  on a repo in an organization, every member of the organization, whatever
  their org role, since membership alone grants write. A disabled account's
  LGTM never counts. Organization owners and admins manage the repo's
  settings but are not repo owners here: their LGTM is a writer's, it does
  not meet an owner LGTM, and they get no owner bypass.
- A requested reviewer counts toward `require_requested_reviewers` only while
  they resolve to a writer or owner of the repo. Readers, unknown handles, and
  the author are skipped, so they can never block a land forever. Reviewers
  are named by handle (`gs review reviewers R3 --add dana`) or ULID; both
  resolve, and `--remove` takes either spelling.
- LGTMs from requested reviewers are ordinary LGTMs: the sticky-LGTM reset on
  a revising push clears them like any other.
- A writer can land only their own reviews; an owner can land anyone's.
- Site admins always bypass the approval policy, even with
  `owners_bypass = false`, so a repository can't lock itself out.
- Automerge never gets the owner bypass. It lands only when every review meets
  `min_lgtms` (path rules included), the requested reviewers, and the owner
  LGTMs for policy files and `owner_lgtm` rules.
- With `owners_bypass = false`, an owner's change to an owner-controlled file
  still needs an LGTM from another owner.

## [checks]

The `[checks]` table has the keys and meaning of `.gitstack/checks.toml`
(`enabled`, `required`), plus `dispatch`. When `policy.toml` has no
`[checks]` table, `checks.toml` still applies. When both define checks,
`policy.toml` wins and the repo settings page says `checks.toml` is ignored.

| Key | Type | Default | Meaning |
| --- | --- | --- | --- |
| `dispatch` | workflow file name | `""` (off) | The GitHub Actions workflow GitStack starts on a review branch when the required checks have not run on its tip, like `"ci.yml"`. A bare `.yml` or `.yaml` file name in `.github/workflows`, with a `workflow_dispatch` trigger. |

With `dispatch` set, a review branch gets CI when GitStack asks for it rather
than on every push. A land whose batch boundary is the top of its stack and
has no required check reported at all starts the workflow on the branch and
is refused with `checks_started`; `gs submit` then waits for the checks and
lands once they pass. Automerge starts it the same way, and `gs checks run`
or the review page's Run checks button starts it on request. The same tip is
started at most once every 10 minutes. It needs a GitHub-linked repo whose
GitHub App has the Actions read and write permission, and GitHub's copy of
the branch must already be at the tip. A boundary below the top of its stack
still needs `gs review ci`. Pending and failing checks are refused as before.

An empty `[checks]` table (the header with no keys) counts as absent, so
`checks.toml` still applies. That keeps a half-finished migration from turning
a mirrored repository's required checks off.

## [prune]

| Key | Type | Default | Meaning |
| --- | --- | --- | --- |
| `keep` | array of globs | `[]` | Branches `gs repo prune` never deletes, on GitStack or GitHub. Globs use Go's `path.Match`, so `*` does not cross a `/`: `release/*` keeps `release/1.2` but not `release/1/hot`. |

The server applies the list to every prune, whoever runs it, on top of any
`--keep` globs the caller passes. Kept branches show in the plan as
`kept-policy`. The settings page's Landing policy form does not edit this
table, and carries it over unchanged when it rewrites the file.

An invalid `policy.toml` (a malformed glob counts) refuses the prune with
`policy_invalid`: the branches it means to keep are unknown, and a deleted
branch can't be restored.

## [mirror]

| Key | Type | Default | Meaning |
| --- | --- | --- | --- |
| `github_managed` | array of globs | `[]` | Branches GitHub owns, such as a deploy branch moved by a script that pushes to GitHub directly. Same glob rules as `[prune] keep`. Must not match the default branch. |

For a GitHub-managed branch:

- GitStack never pushes it to GitHub: not on a push, a land, a retry, or a
  resync. `gs repo resync-github` lists it as managed, and refuses
  `--force` for it until it is removed from the list.
- GitStack always takes GitHub's version, wherever GitHub moved it (back or
  sideways too, as a rollback does), on the 15-minute reconcile and on
  GitHub's push webhook for that branch.
- Pushes to it on GitStack (`gs push`, deletion included) are refused at the
  push hook ("push it there"). It can't be a stack's base either:
  `gs review create --base`, `gs review rebase --stack --onto` and a land
  into it are refused (`base_github_managed`); open a PR into it on GitHub.
- Even a forced pull never takes GitHub's version over a branch with open
  reviews, and never forces the default branch.
- `gs repo prune` keeps it (`kept-policy`), and a deletion on GitHub leaves
  GitStack's copy in place: deleting a managed branch is left to a person.
- `gs repo mirror-status` shows it as `managed`, with GitHub's commit.

Changing the list is a reviewed `policy.toml` edit like any other policy
change. If `policy.toml` is invalid for another reason, its `github_managed`
list still applies; only unparseable TOML (or a file that can't be read)
drops it, and then nothing is treated as managed. The default branch is
never managed. The settings page's Landing policy form carries the table over
unchanged.

## [landing]

| Key | Type | Default | Meaning |
| --- | --- | --- | --- |
| `on_red` | `"revert"` or `"notify"` | `"revert"` | What the server does when a land turns a required check red on the base branch. |

A land does not wait for CI on the commit it creates. CI runs on the base
branch after the land, and a land that turns a required check red is handled
like this:

1. The server re-runs the failed GitHub Actions jobs once
   (`rerun-failed-jobs` on their workflow run), to rule out a flake. A
   re-run that passes ends it.
2. If the retry fails too and the commit before the land passed, that land
   broke the branch. With `on_red = "revert"` the server reverts it (one
   `Revert: <title>` review per landed review, on a branch named
   `autorevert-<review ids>`) and lands the revert at once, without
   approvals or checks. Each reverted review shows a Reverted strip, and its
   author gets a comment naming the failing checks and the revert.
3. If the commit before the land has no result (CI was cancelled by a newer
   land), the server re-runs the cancelled workflow runs of earlier land
   commits until it finds the last green one. The land just after it is the one
   that broke the branch. Until then it only comments.
4. When reverting the breaking land alone conflicts with later lands, the
   server reverts those later lands with it. When that conflicts too, it only
   comments.

With `on_red = "notify"` the server does steps 1 and 3 and comments, but
never reverts. It also only comments when the breaking land is itself a
revert, or was not made by a land; when it is a rebase land from before
lands recorded where their commits start, and its commits on the branch no
longer match the review's; when the failed checks can't be
re-run; when a re-run or a probe reports nothing within two hours; and when
ten lands back are all red.

Only required checks count (see [required-checks.md](required-checks.md)): a
repo with no required checks has nothing to react to.

A check that failed while setting up, before it built or tested anything,
is no result rather than a failure. The server reads the failed GitHub
Actions job's steps. The failure is in setup only when every step that
failed is one of these:

- one of the runner's own steps (`Set up job`, `Initialize containers`,
  ...);
- an unnamed `uses:` step of `actions/checkout`, `actions/cache`, or a
  `setup-*` action from `actions` or `oven-sh` (`actions/setup-go`,
  `oven-sh/setup-bun`, ...), or its post step;
- a step whose name starts with `Setup: `.

Anything else that failed makes the check red as before: a `run:` step that
builds, lints or tests, an action that does the work itself like
`golangci/golangci-lint-action`, a `setup-*` action from another owner, and
any `uses:` step the workflow gave its own name (`name: Set up Go` counts as
real). Name a step `Setup: ...` only when it does nothing but install. A job
GitHub lists with no steps at all never got a runner, and counts as setup.

A land whose checks failed only in setup is re-run like a red one; if setup
fails again it is re-run twice more, and then the server comments and
reverts nothing. A check's failures after setup are counted across those
runs, and two confirm the red, even with setup failures between them. The
server waits for every re-run it asked for to report before it gives up.

Setup can also break because of the land itself: a toolchain bump, a new
version pin, a workflow edit. So when the land changes a file CI setup
reads, its setup failures count as real failures and the usual rules apply
(two confirm, then revert). The list is a fixed default, by path, for every
repo:

- anything under `.github/` or `.buildkite/`;
- the other pipeline files Buildkite's `pipeline upload` looks for:
  `buildkite.yml`, `buildkite.yaml` and `buildkite.json` at the repo root,
  and `buildkite/pipeline.yml`, `.yaml` and `.json`;
- in any folder, `go.mod`, `go.work`, `.nvmrc`, `.node-version`,
  `.tool-versions`, `package.json`, `bun.lock`, `bun.lockb` and
  `Dockerfile`.

`go.sum` is not on it: setup reads only `go.mod`, and a dependency bump
landed during an outage should not be reverted for it. A land that breaks
setup through some other file gets the comment, which asks to check the
land's tooling change, and is not reverted.

A revert land whose checks failed only in setup gets no "revert went red"
comment.

When GitHub can't list the steps right now, or has not yet recorded how
each one ended, the server waits and asks again (two hours at most, then it
comments). When it never can (another CI's check, no Actions permission),
the failure counts as real.

Re-running needs the GitHub App's **Actions: read and write** repository
permission, and works only for checks that are GitHub Actions jobs. When the
installation lacks the permission (GitHub answers 403, or the installation's
permissions say so), when a failing check comes from another CI (another
app's check run, or a commit status), or when GitHub refuses the re-run, the
server comments right away, saying why, and reverts nothing: a failure that
was not confirmed by a re-run is never reverted. So until an owner adds
Actions read and write to the App and accepts it on the installation, the
server only comments.

`on_red = "test_first"`, landing only after CI passes on the exact result
(a merge queue), is not built yet; the file is invalid with a message saying
so. An invalid `policy.toml` means notify only. The settings page's Landing
policy form carries the table over unchanged.

## [vouch]

A repository can take lane stacks (and, once GitStack has its own issues,
issues) only from accounts its trust list vouches for, and refuse denounced
accounts outright (`docs/design/2026-11-24-vouch.md`; the public guide is
`marketing/content/docs/06-vouching-for-contributors.md`).

```toml
[vouch]
require = ["lanes", "issues"]   # what an account without write needs a vouch for; unset is ["lanes"]; [] only refuses denounced ones
file = ".github/VOUCHED.td"     # the trust list; unset reads VOUCHED.td, then .github/VOUCHED.td
request = "#1"                  # where unvouched people ask: "#<n>" or an https URL, shown in every refusal
denounce_from = ["acme/shared-trust"]  # public repos on this server whose denounces apply here (at most 10)
```

- The list is Vouch's `VOUCHED.td` (Trustdown), parsed and written by
  `internal/vouch`, a port of Vouch's own code; GitStack's edits are the
  bytes `vouch add --write` writes. Entries name accounts by
  `github:<login>` (a bare `<login>` is GitHub's, as in Vouch) through the
  account's linked GitHub identity, and by `<platform>:<handle>`, where the
  platform is `gitstack` on gitstack.sh and the public URL's host elsewhere.
- No table, no gate. `require` left out means lanes only, so unvouched
  people can still file issues. Writers
  (`authz.CanWrite`) and the server's own actors are never asked.
- The table is read on its own (`vouchFromBody`), so a mistake elsewhere in
  the file never opens the gate, and an invalid `[vouch]` table, or a file
  too broken to parse that has a `[vouch]` header, gates both surfaces. An
  invalid table still makes the whole file invalid, like any bad key.
- Gated: a lane push in pre-receive (`refAccess`), a lane stack change
  through the API (`AuthorizeStack`), and, for denounced accounts only,
  comments, replies and LGTMs (`discussionAllowed`) and GitHub issue
  comments. Codes: `vouch_required`, `vouch_denounced`,
  `vouch_unavailable` (the policy or list could not be read, or the list is
  over 1 MiB: the gate fails closed).
- In a lane, the trust list is owner-controlled, as `.github/` already is,
  so a contributor cannot vouch for themselves: a root `VOUCHED.td`
  (`LaneOwnerControlledPaths`) and the path `file` names on the base branch
  (`LaneOwnerControlledFiles`, checked in `ReviewTouchesOwnersFile` and the
  land's `touchesOwnerControlled`). On owner branches the list is an
  ordinary file: add a path rule with `owner_lgtm = true` to want an owner
  on every vouch.
- `denounce_from` reads each listed repo's own `[vouch] file` (else the
  default places) from its default branch and applies only its `-`
  entries. A missing, private or unreadable repo is skipped and the
  settings page says why.
- The settings page's Landing policy form carries the table over
  unchanged (an invalid one is written back as the closed gate,
  `require = ["issues", "lanes"]`). Its Vouch section proposes the table
  together with vouches for the accounts already at work. That review, and
  each writer's later vouch edits, are the writer's own vouch review on
  `settings/vouch-<handle>`, authored by them, automerge on; the
  `policy.toml` change in it still needs another owner's LGTM, or an owner
  lands it past the rules.

## cla

A public repository can ask contributors to agree to a contributor
license agreement before their lanes land. The top-level `cla` key names
the agreement's file in the repository:

```toml
cla = "CLA.md"
```

- The file is owner-controlled, like `policy.toml`: a review that changes
  it needs an owner's LGTM.
- A lane's review page shows its contributor the file and an Agree
  button, and shows everyone else that the land waits on them. `gs submit`
  in a contributor's clone prints the page's link. Agents agree with
  `POST /api/v1/repos/{ns}/{name}/cla/agree` (optional body
  `{"base": "main", "blob": "<sha>"}`, the blob from
  `GET /api/v1/repos/{ns}/{name}/cla`).
- An agreement is to the file's blob on the base branch. A land of a lane
  checks the blob the base has at land time, so editing the file asks
  every contributor to agree again (`cla_required`).
- A lane lands only once its owner agreed, whoever authored its
  commits: author emails are self-declared and a maintainer's is public,
  so a commit authored as a maintainer never stands in for the
  agreement.
- Separately, each commit of the lane must be authored with an email of
  the lane's owner (their account email, the verified emails GitHub
  reported, their GitHub noreply address, or GitStack's
  `<handle>@users.noreply.<host>`) or of someone with write on the
  repository. A noreply address counts only as the owner's: a writer's
  can be typed by anyone. Any other author, or a commit with no author
  email, refuses the land (`cla_author_mismatch`, with the owner's
  accepted emails, their noreply address among them, in its details). The contributor recommits with one of them
  (`gs amend --reset-author`).
- Owner branches are never gated, and a repository without the key is
  not either.

## Invalid files

The file is decoded strictly. A TOML syntax error, an unknown key or table (a
misspelled `min_lgtm`, say), a wrong type, `min_lgtms` outside 0 to 10, a
path rule without `paths` or `min_lgtms`, a malformed path rule, `[prune]` or
`[mirror]` glob, a `github_managed` glob matching the default branch, or an
`on_red` other than `"revert"` or `"notify"` makes the policy invalid. An invalid policy fails closed: every land is refused with
`policy_invalid`, which names the file and the error, except a repository
owner's or site admin's, which proceed under the default rules so an owner can
land the fix. Required checks then fall back to `checks.toml`.

## Where the verdict shows

One evaluator (`reviewpolicy.EvaluateApprovals` in
`internal/server/review/policy`) answers "does this review meet the approval
policy, for this caller", and every surface asks it:

- the land gate (`gs submit`, the review page's Land button, the API) and
  automerge;
- the review page's land capability and Land menu, which say what is missing
  ("needs 1 more LGTM (1 of 2)", "waiting on dev2");
- the dashboard queue and stack chips, the repo home's stack rows and cards,
  and the stacks page, where a review counts as approved only when the policy
  is met;
- `gs stack`, whose rows say what a review still needs, and `gs submit`, whose
  refusal says what is missing and who can fix it.

Display surfaces fail toward "blocked". When the policy files can't be read at
all (a git failure), the review page shows the land blocked with
`policy_unavailable` ("can't read the landing policy, try again") and the
dashboard, stacks page, and repo home show the reviews as not approved; a
policy-file diff that fails counts as touching one, so the review needs an
owner's LGTM, and a review whose files can't be listed is held to the
strictest path rule. The land gate re-reads everything and fails the land
closed. The server lists a review's files only when the policy has path
rules, so a repo without them does no extra git work.

The repo settings page's Landing policy section shows the rules in force and
where the required checks come from. Anyone who can manage access (repo
owners, and on an org repo the organization's owners and admins) can edit
it there, but saving never writes the base branch: like a
collaborator change, it materializes a review on the reserved
`settings/policy` branch, authored by GitStack, that a repo owner LGTMs and
lands. Further saves update that same review (a new patchset, retitled to
describe the whole pending change) until it lands, and the form shows the
pending values beside the ones in force. The review always carries the whole
`[approvals]` table. It writes a `[checks]` table only when `policy.toml`
already has one or the checks change, and then deletes `checks.toml` in the
same commit, so nothing is left ignored. The form does not edit path rules:
it carries them over, and the section says how many there are. Saving from
an invalid `policy.toml` replaces it, which is how the page fixes a broken
file.

Refusal codes: `no_lgtm` (not enough LGTMs), `reviewers_pending` (a requested
reviewer has not approved), `owners_approval_required` (a policy-file change,
or a file under an `owner_lgtm` rule, without an owner LGTM), and
`policy_invalid`. Their details carry `lgtms`, `lgtms_needed`, `waiting_on`,
and `owner_lgtm_needed`, plus `lgtm_rule`, `owner_lgtm_rule`, and
`changed_files_unknown` when a path rule decided; see
[../api/error-codes.md](../api/error-codes.md).

## Migrating from checks.toml

Nothing forces a migration: `checks.toml` keeps working. To move, land a review
that adds a `[checks]` table with the same keys to `policy.toml` (an owner must
approve it). Once it lands, `checks.toml` is ignored and can be deleted in a
later review. Adding only an `[approvals]` table leaves `checks.toml` in force,
so a partial migration is safe.
