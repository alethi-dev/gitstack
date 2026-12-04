# Changelog and build ID

Mocks: a design canvas (boards 1-6 are referenced below by number).

## Problem

Two gaps, one feature.

1. **Users can't see what changed.** The web app deploys on every land and
   gs ships numbered releases, but nothing tells a user that stack bases
   exist, or that a gs upgrade fixes the bug they hit. Commit history is
   too fine-grained and too internal to serve as release notes.
2. **We can't tell what a user was running.** The server binary is never
   stamped: the Dockerfile builds with `-ldflags="-s -w"` and no `-X`, so
   `buildinfo.Version` is `"dev"` in prod, and the `X-GS-Server-Version`
   header and admin state both report `dev`. Only the admin header shows a
   real SHA, through the `RAILWAY_GIT_COMMIT_SHA` fallback. Feedback
   reports carry no build, page, browser or gs version, and 500s are plain
   text with no reference to search the logs by.

## Decisions

- **Two version streams, never merged.** The server gets a build ID; gs
  stays on semver.
- **The changelog is curated markdown in the repo,** written in the same
  stack as the feature. An entry can't announce something that hasn't
  deployed, and it's reviewed like code. No admin CRUD, no third-party
  widget.
- **The UI stays quiet by default.** A dot on the Help icon and a panel the
  user opens. The only thing that appears unasked is the one-time corner
  card (board 3a), and only for entries marked `highlight: true`.
- **Unread state is per user, in the DB,** so it follows the user across
  devices.

## Build identity

Format: `YYYY.MM.DD-<sha7>`, UTC build date plus short commit, e.g.
`2026.10.02-01ad601`. It sorts, it reads, and it is exact. No counter
state.

Stamping: the Dockerfile declares `ARG RAILWAY_GIT_COMMIT_SHA` (Railway
passes service variables as build args when declared) and adds
`-X .../internal/buildinfo.Version=<id> -X .../buildinfo.Commit=<sha>
-X .../buildinfo.Date=<rfc3339>` to the server build. A local or sandbox
build without the arg keeps `dev`. Once the stamp is real, the admin
header's `RAILWAY_GIT_COMMIT_SHA` fallback and `buildVCSInfo` can read
`buildinfo` instead. Verify on the first deploy that the arg actually
arrives (admin header shows the ID, not `dev`).

Where it shows:

| Surface | What | Board |
|---|---|---|
| Help menu footer | `Build <id>` + copy button | 1 |
| What's new panel footer | `You're on <id> · gs <ver>` + copy | 2 |
| Copy debug info | clipboard blob: build, page path, browser + OS + viewport, gs version, handle, UTC time | 5A |
| Feedback dialog | same fields stored on the report, shown in a "Sent with your report" disclosure | 5B |
| PostHog | `app_build` super property on client events, `build` on server `$exception` | - |
| `gs version` | adds `server: <host> build <id>` from the response header | 6 |

**gs version per device.** The server already reads `X-GS-Client-Version`
on every API call (`version_middleware.go`). Record it as
`devices.last_client_version` (throttled, at most once an hour per
device). That feeds the debug blob's gs line and gives the admin users
page a "which gs is this user on" column, useful whenever a release has a
manifest-compat edge (like the `base` field and 0.7.0).

**Feedback.** New columns on `feedback`: `build`, `page_url`,
`user_agent`, `gs_version`. The dialog fills them from the page; the
server fills `build` itself (it knows its own build better than the
client). The admin feedback console shows them.

## Changelog entries

One file per entry, `changelog/YYYY-MM-DD-<slug>.md` at the repo root:

```markdown
---
title: Stacks can land into any branch
date: 2026-10-01
summary: Start a stack on a release branch with --base, or retarget one later with gs review rebase --stack --onto.
surface: both          # web | cli | both
gs_version: 0.7.0      # required when surface is cli or both
highlight: true        # eligible for the corner card
link: /docs/stack-bases
link_label: How retargeting works
---

Full body for the /changelog page: paragraphs, a command block, a
screenshot.
```

- `summary` is what the panel shows (two lines, plain text). A test caps it
  at 160 characters and rejects em-dashes in user-facing fields.
- The slug is the entry ID and the page anchor; a CLI entry also gets
  `#gs-<version>` so the gs nudge can link to it.
- Package `changelog` (repo root) embeds `*.md` with `go:embed`, parses
  frontmatter at startup, validates, and sorts newest first. A bad entry
  fails the test suite, not a deploy.
- The marketing site reads the same files with `import.meta.glob`, the way
  the blog reads `content/blog/*.md` (may need Vite `server.fs.allow` for
  the out-of-root path in dev).

Writing an entry is part of the feature's stack, usually its top review.
Not every stack gets one: only things a user would notice or act on.

## In-app surfaces

**Unread dot (board 1).** A 7px blue dot on the Help icon, the same
treatment as the admin dot on the avatar, when any entry is newer than
`users.changelog_seen_at`. The Help menu gains a top row, "What's new",
with an `N new` pill. New accounts start with `changelog_seen_at` = signup
time, so nobody arrives to a backlog.

**What's new panel (board 2).** Opening the row swaps the Help menu body
for the panel (lazy fragment from `/-/nav/whats-new`, like the other nav
menus). All / Web / CLI filter, entries grouped by week, unread dots,
"Mark all read", "Full changelog" link, build footer. Opening the panel
sets `changelog_seen_at = now`.

**Corner card (board 3a).** Shown when the newest `highlight` entry is
newer than `changelog_seen_at`, newer than the account, and under 14 days
old. One card at a time. "See what's new" opens the panel; "Got it"
dismisses. Both set `changelog_seen_at` (one field for dot and card; if
that proves too coarse, add a separate dismissed-entry field later).
Rules that keep it unobtrusive:

- Dashboard and repo home only. Never on review, diff, settings or
  checkout-flow pages; the review page's pinned bottom bar owns the
  bottom of the screen.
- Server-rendered into the layout; dismiss is an `hx-post` to
  `/-/changelog/seen` that removes the card. No inline script (CSP).
- No animation beyond a fade; never covers the top bar or a dialog.

## The /changelog page (board 4)

Public, on the marketing bundle, alongside blog and docs. All / Web app /
gs CLI filter, RSS feed, per-entry anchors. Recent entries render in full
(date column, version for CLI entries, tags, body, optional command block
or screenshot); entries older than ~30 days collapse into a one-line
"Earlier" list linking to their anchors.

## CLI (board 6)

- `gs version` prints a `server:` line from `X-GS-Server-Version` on a
  short-timeout request; offline it prints `server: unreachable` and still
  exits 0.
- The upgrade nudge (`update.MaybeNudge`) adds up to one `New:` line (the
  newest CLI entry's title for the latest version) and a changelog link.
  The server already tracks the latest release (`internal/server/release`);
  it can serve the matching entry summary alongside it.

## Error reference (board 5C, later phase)

A request-ID middleware: short random ID per request, set as
`X-Request-Id`, added to the request's log attrs and to `$exception`
events. Today 500s are plain-text `http.Error` calls, so showing
"ref <id> · build <id>" to users needs a styled 500 page first. That makes
it its own phase, not part of the first stack.

## Files

| Area | Files |
|---|---|
| Stamping | `Dockerfile`, `internal/buildinfo`, `ui/server/admin_handler.go`, `ui/server/server.go` |
| Entries | `changelog/*.md`, `changelog/changelog.go` (+ test) |
| DB | migration: `users.changelog_seen_at`, `devices.last_client_version`, `feedback.{build,page_url,user_agent,gs_version}`; `queries/*.sql` |
| Nav | `ui/views/navbar_menus.templ` (row, dot, footer), new `ui/views/whats_new.templ` (panel, card), nav fragment route |
| Feedback | `ui/views/feedback.templ`, `internal/server/feedback`, admin feedback console |
| Client version | `internal/server/httpapi/version_middleware.go` |
| Marketing | `marketing/src/changelog/` (page + content loader), RSS |
| CLI | `cmd/gs/commands_help.go`, `internal/gs/update` |

## Rollout

Ship in stacks small enough to land on their own:

1. **Build ID:** stamp the server, admin header reads `buildinfo`, Help
   menu footer + copy debug info, PostHog `app_build`.
2. **Debug context:** feedback columns + dialog disclosure,
   `devices.last_client_version`, `gs version` server line.
3. **Changelog:** entries package + first entries, unread dot, panel,
   corner card, `/changelog` page + RSS, nudge line.
4. **Error reference:** request IDs, styled 500 page.

## Out of scope

- Admin-authored entries, scheduling, or editing without a deploy.
- Generating entries from review metadata (a possible later product
  feature: release notes from stacks).
- Email digests of the changelog.
- A stale-tab "reload for the new build" toast; revisit only if stale
  tabs cause real bugs.
