# Issue trackers: GitHub, GitStack's own, and any other

## Status

Accepted 2026-11-24 after review with Joel. Nothing built.

Revisits two decisions in
[2026-10-03-connectors.md](2026-10-03-connectors.md): "Issues (repo level,
GitHub only for now)" and, under Not doing, "A generic issue integration".
See [The earlier decision](#the-earlier-decision).

Companion: [2026-11-24-vouch.md](2026-11-24-vouch.md), which can gate who
files issues.

## Why

GitStack is building an alternative to each thing GitHub adds on top of
git: sign-in and CI are done, issues are next, releases after. A repo
should be able to drop GitHub entirely, and a repo that keeps GitHub
should still be able to use other trackers beside it.

Today, a repo that removes its GitHub mirror loses `--fixes` and its Issues
tab: `closeStackFixesIfComplete` returns early unless
`repoRec.GitHubLink.Configured()` (`internal/server/httpapi/stack_fixes.go`),
and the Issues nav entry needs the same (`ui/server/nav_goto.go`).
Self-hosted servers without the GitHub App have no issues at all.

## Decisions

1. **Several trackers per repo, one list.** A repo can use GitHub issues,
   GitStack issues and outside trackers at once. The Issues tab is one list
   of all of them; each row carries a source chip, and the list filters by
   source.
2. **GitStack has its own tracker,** on by default for every repo.
3. **Each source has its own spelling:** GitHub `#12`, GitStack `I12`
   (numbered per repo), Linear `ENG-12`. Prefixes are per repo and can be
   renamed or aliased.
4. **Every tracker on a repo is an `integrations` row** (`job = 'issues'`),
   GitHub and GitStack included. A tracker's prefixes live in its row's
   settings.
5. **One new table holds links:** `issue_links`, one row per stack and
   issue, resolved at push. It is the only source of truth for which
   stacks name which issues.
6. **`--fixes` is the only way to link,** and nothing changes in a tracker
   until the stack lands. No closing words are parsed from text, and no
   issue moves to "In Progress".
7. **The public sees nothing it couldn't already see at the source,** by
   default, configurable per repo and per tracker.
8. **New trackers are added two ways,** as CI's are: a Go package in this
   repo, or the generic HTTP tracker kind that calls an adapter the owner
   runs.
9. **Build order:** the seam with GitHub behind it, then GitStack issues,
   then the HTTP kind. Linear and other named trackers wait until someone
   asks.

## What exists today

Counted on main `ccde04a0`.

- **Stack-scoped `fixes`.** `gs review create --fixes N` and
  `gs commit --review --fixes N` add issue numbers to
  `Manifest.Fixes []int` (`internal/manifest/manifest.go`). When a land or
  abandon leaves no open review in the stack and at least one landed, the
  server comments a back-reference on each GitHub issue and closes it
  (`stack_fixes.go`, from `reviews_land.go` and `reviews_abandon.go`). The
  close runs in a goroutine; failures are logged and lost.
- **Per-review links, unused.** `POST .../reviews/{id}/link-issue` writes
  `gh_review_issue_links`, and a land closes those issues. Nothing calls
  the route. The table is also read by `ReviewIDsNamedByApp`
  (`queries/review_numbers.sql`).
- **GitHub issue pages.** `githubinbound` projects issues and comments
  (`gh_issues`, `gh_issue_comments`) from webhooks and a poll. The UI
  serves `/{ns}/{name}/issues` and `/issues/{number}` with comment, close
  and reopen through `githubinbound.WriteBack`. Since R3202-R3207
  (main `3816123a`) the pages use the Linked layout, keep GitHub's label
  colors, and take a source-neutral view model (`views.IssueSource`) and a
  nil linked-stack seam, `Options.IssueStacks` in `ui/server/server.go`.
- **13 call sites** outside `githubinbound` read or write GitHub issues:
  `httpapi/issues_handlers.go` (3), `pr_handlers.go` (2), `reviews_land.go`
  (3), `stack_fixes.go` (3), `ui/server/repo_handler.go` (1),
  `review_pr_comments.go` (1).
- **`Fixes []int`** is in 12 non-test files and 12 test files.
- **No reference parsing** and **no `gs issue` verbs.**

## The earlier decision

| Earlier call | Now |
|---|---|
| Issues stay GitHub code until a second implementation ships (an interface needs two) | Kept. GitStack issues are the second implementation; GitHub moves behind the interface in the phase before them, and the interface is not public until GitStack issues land. |
| No generic issue integration; a script reads `--fixes` from the `branch.landed` webhook | Replaced. Org webhooks were never built. Trackers are code (named packages) or the HTTP tracker kind, which has a fixed contract and no request templates, as the CI `webhook` kind does. |
| One tracker per repo | Replaced by several trackers per repo, one list. |

Kept: integrations live in the database, policy never names an
integration, and core never branches on a provider name.

## The model

### Trackers are integration rows

Each tracker a repo uses is one row in `integrations`
(`00018_integrations.sql`, which already has `repo_id`, `kind`, `job`,
`settings_json` and `secrets_sealed`), with `job = 'issues'`:

| kind | Row created | Secrets |
|---|---|---|
| `gitstack` | with every repo; a migration adds one to existing repos | none (empty) |
| `github` | when a repo links to GitHub; the migration adds one to linked repos | none; uses the App installation |
| `http` | when an owner connects an adapter | signing secret |
| `linear`, `jira`, ... (later) | when an owner connects one | API key |

Turning a built-in tracker off is a state of its row (status `off`),
never a delete, because links are kept forever and `issue_links` and
`issue_closes` cascade from the row. While GitStack issues are off they
are left out of the combined list, the new-issue picker and the default
tracker choice, and a push adding an `I12` reference is refused as an
unknown prefix; existing links stay on their stacks, and a stack that
lands meanwhile still closes them. Turning it on restores the row as it
was. Rows are few per repo (one to three).

`settings_json` for an issues row holds:

- `prefixes`: the spellings this tracker answers to, the first one
  canonical. Defaults: GitStack `["I"]`, GitHub `["#"]`.
- `public`: whether people without write see this tracker's issues (see
  [Visibility](#visibility)).
- Tracker-specific settings (an adapter URL, a completed-state name).

The repo's default tracker for new issues is a repo setting, `gitstack`
unless changed.

### References

A reference is a prefix and a key: `I12`, `#12`, `ENG-12`. Core keeps a
per-repo map from prefix to tracker, built from the rows' `prefixes`, and
the tracker validates the key's syntax.

- **Setting a prefix** refuses one another tracker on the repo already
  uses, and refuses `R` (reviews).
- **Two trackers with `#` numbering** (GitHub and GitLab, say): the second
  is connected with a different prefix, such as `gitlab#`.
- **Resolving is syntax only.** A push never calls a tracker. An unknown
  prefix refuses the push and lists the repo's prefixes. Whether the issue
  exists is learned on the first lookup; a missing one shows "not found".

### Links: `issue_links`

```sql
CREATE TABLE issue_links (
    repo_id        text NOT NULL REFERENCES repos (id) ON DELETE CASCADE,
    branch         text NOT NULL,
    integration_id text NOT NULL REFERENCES integrations (id) ON DELETE CASCADE,
    issue_key      text NOT NULL,   -- the tracker's own key: "12", "ENG-12"
    created_at     text NOT NULL,
    closed_at      text NOT NULL DEFAULT '',
    PRIMARY KEY (repo_id, branch, integration_id, issue_key)
);
CREATE INDEX issue_links_by_issue ON issue_links (integration_id, issue_key);
```

- A push whose manifest adds a `--fixes` reference resolves it and writes
  one row. The manifest keeps the text as typed, as input only; nothing
  reads it back for display or closing.
- Renaming or aliasing a prefix edits the tracker row only. Links store
  the tracker and its key, so every chip, list and `gs stack` line prints
  with the current prefix.
- Rows are kept after the stack lands, as the issue page's "closed by
  R24" history. One row per `--fixes`, usually zero to two per stack.
- It fills `Options.IssueStacks`: the issue page's linked stacks, the
  list's Linked column and its "In a stack" tab.

### Closing on land

When a stack completes (no open review, at least one landed), core writes
one `issue_closes` row per link, and a `jobs.Cluster` job delivers them
with `FOR UPDATE SKIP LOCKED`, the shape of `ci_build_requests` and
`ci-deliver`. Retries back off for 24 hours; a 401 or 403 marks the
integration broken, as a CI integration is marked. Rows are unique per
link and completion, so a land and an abandon racing to complete one stack
close once.

The same queue carries the Link calls a tracker that hears of links (the
HTTP kind) is owed: each row's `op` is `close` or `link` (migration
00032), a link row has no completion, and there is one per link. Both go
out through the same job and retries.

A fully abandoned stack closes nothing. A revert reopens nothing.

### The combined list

The Issues tab merges every tracker on the repo, newest update first, 25 a
page. Each source is asked for its next page with the same filters (state,
title words, `label:`, a reference), and the page cursor holds one
position per source.

- GitHub reads its `gh_issues` projection, GitStack its own tables:
  local, no API calls.
- An outside tracker is asked live, with a short timeout (2 seconds). A
  source that fails or times out shows one "Linear unavailable" line and
  the rest of the list renders.
- Nothing from an outside tracker is copied into GitStack: no bodies,
  comments or labels. Its rows link out.
- Tab counts come from each source's count; an outside source without a
  cheap count shows none.

### Visibility

Default: the public sees nothing it could not already see at the source.

- **GitStack issues** follow the repo: public repo, public issues.
- **GitHub issues** are public only if the GitHub repository is public. A
  public GitStack repo mirrored to a private GitHub repo shows its GitHub
  issues only to people with write.
- **Outside trackers** show only to people with write.

An owner changes this per tracker with the row's `public` setting. On a
private repo every source shows to everyone who can read the repo.

### Creating issues

- New issues go to the repo's default tracker (GitStack unless changed).
  The web form has a source picker; `gs issue create --tracker github`
  files elsewhere.
- GitStack and GitHub accept new issues. Outside trackers are list, read,
  link and close only; people file those in the tracker.
- On a public repo anyone signed in may file a GitStack issue. When the
  repo's `[vouch]` policy covers issues, issue create and comment call
  `vouch.Check` first ([2026-11-24-vouch.md](2026-11-24-vouch.md)).

### Landing rule: `require_fixes`

`[issues] require_fixes = true` in `.gitstack/policy.toml` refuses a land
whose stack has no `issue_links` row, with code `issue_required`. Off by
default. It follows the existing sections in
`internal/server/review/policy/file.go`; the review bar and `gs stack`
show it as a missing requirement, as they show approvals; the settings
policy form gets a checkbox. Changing it needs an owner's LGTM like the
rest of the file. The approval bypass covers it: a repo owner under
`[approvals] owners_bypass` (or a site admin) may land a stack that names
no issue, and the review bar offers that land only as "land anyway".
Automerge never bypasses it.

## Interface

In `internal/server/connect`, beside `CI`. `Field`, `Validated`,
`Integration` and `Error` are the existing types.

```go
// Tracker is one issue tracker. Core resolves prefixes, keeps links and
// decides when to close; a tracker answers for its own issues.
type Tracker interface {
	Kind() string  // "gitstack", "github", "http", "linear"
	Label() string // "GitHub", as people read it
	Setup() []Field
	Validate(ctx context.Context, settings, secrets map[string]string) (Validated, error)

	// ValidKey reports whether key is well formed for this tracker
	// ("12", "ENG-12"). Syntax only; never calls the tracker.
	ValidKey(in Integration, key string) bool
	// List answers one page of the combined list for this source.
	List(ctx context.Context, in Integration, q IssueQuery) (IssuePage, error)
	// Lookup reads what keys name. A key the tracker does not have is
	// absent from the map, not an error.
	Lookup(ctx context.Context, in Integration, keys []string) (map[string]Issue, error)
	// Link tells the tracker a stack names key, so the issue shows it.
	// Safe to call twice. It never changes the issue's state.
	Link(ctx context.Context, in Integration, key string, s Stack) error
	// Close marks key done with a back-reference to the landed reviews.
	// An issue already closed is success.
	Close(ctx context.Context, in Integration, key string, done Done) error
}

// Pages is a tracker whose issues GitStack renders in full: GitStack and
// GitHub. Others link out.
type Pages interface {
	Get(ctx context.Context, in Integration, key string) (Issue, []IssueComment, error)
	Comment(ctx context.Context, in Integration, key, body string, actor Actor) error
	SetState(ctx context.Context, in Integration, key string, state State, reason string, actor Actor) error
}

// Creator is a tracker GitStack files new issues in: GitStack and GitHub.
type Creator interface {
	Create(ctx context.Context, in Integration, n NewIssue, actor Actor) (Issue, error)
}

type Issue struct {
	Key    string
	Title  string
	State  State  // open or closed
	Status string // the tracker's own name: "In Progress", "Done"
	Reason string // completed or not_planned, when closed
	Labels []Label
	Assignees []string
	Author    string
	UpdatedAt time.Time
	URL       string
}
```

`Actor` is the neutral actor the connectors doc asks for in place of
`githubinbound.Actor`; `stack_fixes.go`, `reviews_land.go` and
`issues_handlers.go` pass it.

`internal/server/issues` (new, neutral) holds the prefix map, writes
`issue_links` at push, runs the combined list, writes `issue_closes` and
runs the close job. It replaces `stack_fixes.go`. A depguard rule keeps
`githubinbound` out of it.

## Adding a tracker

Two paths, as for CI.

**A Go package** in `internal/server/connect/<kind>`, implementing
`Tracker` (and `Pages` or `Creator` if it renders or files issues). A
shared conformance suite in `connect/trackertest` runs every tracker
against the same cases (keys, lookup of a missing issue, link twice,
close an already-closed issue, list paging), with a fake server per
tracker as `fakebuildkite` is for Buildkite. A docs page, "Writing a
tracker", walks through one.

**The HTTP tracker kind** (`http`) calls an adapter the owner runs, at an
HTTPS URL given once in the connect form. Every request is a POST of JSON
signed `X-GitStack-Signature` as the CI `webhook` kind signs, through the
same dialer (no redirects; private, loopback and metadata addresses
refused unless the server allows them). One operation per request:

| op | Request | Response | Timeout |
|---|---|---|---|
| `list` | filters, cursor, limit | issues, next cursor, optional count | 2 s |
| `lookup` | keys | issues found | 2 s |
| `link` | key, stack | 2xx | 10 s, queued, retried |
| `close` | key, stack, landed reviews | 2xx | 10 s, queued, retried |

The adapter declares its key syntax as a regular expression in the
connect form. There are no request templates: the contract is fixed, and
an adapter translates it to its tracker.

## GitStack issues

A to-do list that lives with the code, built for `gs` first: title, body,
state, labels, assignees and comments. No boards, milestones, estimates or
custom fields.

**Data** (app database):

- `issues (repo_id, number, title, body, state, state_reason, author_id,
  created_at, updated_at, closed_at, closed_by, closed_by_branch)`,
  primary key `(repo_id, number)`.
- `issue_comments (id, repo_id, number, author_id, body, created_at,
  updated_at, deleted)`.
- `issue_labels (repo_id, name, color)` and
  `issue_label_assignments (repo_id, number, name)`.
- `issue_assignees (repo_id, number, user_id)`. Any account with write on
  the repo can be assigned.
- `repos.issue_counter`, raised in the insert's statement, so numbers are
  per repo and never reused.

Review comments live in `review_ops` as events with threads and anchors,
which don't fit issues, so issues get plain tables. Reused: markdown
rendering (`internal/server/render/markdown`), the Linked-layout pages,
`hidden_comments` and `repo_blocks`, live updates through
`internal/server/events`, and repo permissions (read to see, file and comment, and
on a public repo anyone signed in may file and comment; write to label,
assign, and close others' issues).

**API** (`/api/v1/repos/{ns}/{name}/issues`): list, create, get (with
comments and linked stacks), update (title, body, state, labels,
assignees), comment. The existing comment and state routes dispatch
through `Pages`, so GitHub issues keep working on the same paths.

**gs:**

```
gs issue list [--state open|closed|all] [--tracker <kind>] [--json]
gs issue show I12 [--json]
gs issue create -t "Flaky login" [-m body | --body-file f] [--label bug] [--assign alice] [--tracker github] [--json]
gs issue comment I12 -m "..."
gs issue edit I12 [--label +bug] [--assign +alice] [-t "..."]
gs issue close I12 [--not-planned] [-m "why"]
gs issue reopen I12
```

Each takes `--repo <ns>/<name>` and works without a clone. `show --json`
includes the stacks that name the issue and their state, so an agent can
see whether someone is on it; `create --json` prints `{"ref","url"}`,
ready for `--fixes`.

**`--fixes` takes references.** `Manifest.Fixes` becomes `[]string` in the
12 files above. The server reads both numbers and strings, and a number
reads as `#<n>`. An older gs fails to decode a string, so this ships with
a gs release and a minimum gs version, as `base` did. No manifests are
migrated (Joel is the only user).

## GitHub as one implementation

`connect/githubissues` wraps what exists: keys are numbers; `List`,
`Lookup` and `Get` read the projection; `Link` does nothing; `Close`
comments then closes as completed, skipping an issue already closed;
`Pages` and `Creator` use `WriteBack`. Filing a GitHub issue from
GitStack is new (`WriteBack` gains a create).

What goes:

- `stack_fixes.go` moves into `internal/server/issues`.
- The per-review link path: `handleLinkIssue` and its route, the land
  block in `reviews_land.go`, `ReviewIssueLink` and 4 store methods, 4
  queries, and `gh_review_issue_links` with its arm of
  `ReviewIDsNamedByApp`. **The table is dropped only if prod has no
  rows** (checked before the migration lands; the drop is one-way).

GitStack's own repo keeps its GitHub repository for CI and so people can
file GitHub issues, and runs GitStack issues beside them. Nothing is
imported.

## Phases

Each phase lands and deploys on its own.

**1. The seam, with GitHub behind it.**

- `connect.Tracker`, `Pages`, `Creator` and their types; the conformance
  suite.
- `connect/githubissues`.
- `internal/server/issues`: prefix map, `issue_links` written at push,
  `issue_closes` and the close job. 1 migration (the two tables, a
  `github` row per linked repo).
- `stack_fixes.go` replaced; the 13 call sites go through the interface;
  neutral `Actor`; depguard rule.
- `Options.IssueStacks` filled from `issue_links`, so GitHub issues show
  their linked stacks.
- The per-review link path deleted (table dropped only with zero prod
  rows).

**2. GitStack issues.**

- The tables, a `gitstack` row per repo (migration plus repo creation), the
  API, `gs issue`, the new-issue form with its picker, labels and
  assignees in the Linked layout.
- The combined list across sources, with source chips and the source
  filter.
- `Manifest.Fixes` as references, the gs release and minimum version.
- Repo settings, Issues section: trackers, prefixes and aliases, the
  default tracker, `public` per tracker.
- Last review: `[issues] require_fixes`.

**3. The HTTP tracker kind,** with a small reference adapter in the docs
and the "Writing a tracker" page.

## Not doing

- Copying an outside tracker's issues, comments or labels.
- Parsing closing words from titles, descriptions or commit messages.
- Changing an issue's status before the stack lands.
- Reopening issues on revert.
- Creating issues in outside trackers.
- Request templates for trackers.

## Later

- Linear, then Jira, GitLab or Plane, when someone asks. Each is one
  package and one docs page. Research notes for Linear: API keys have
  2,500 requests an hour; `attachmentCreate` is idempotent per URL and
  issue, which suits `Link`; its webhooks need a workspace admin.
- Tracker webhooks, if outside chips go stale.
- "Move to In Progress on link" as a per-tracker setting.
- Creating issues in outside trackers.

## Sources

- Linear GitHub integration: https://linear.app/docs/github
- Linear rate limits: https://linear.app/developers/rate-limiting
- Linear attachments: https://linear.app/developers/attachments
- Jira Cloud webhooks: https://developer.atlassian.com/cloud/jira/platform/webhooks/
- GitLab issue closing pattern: https://docs.gitlab.com/administration/issue_closing_pattern/
- Plane API: https://developers.plane.so/api-reference/introduction
