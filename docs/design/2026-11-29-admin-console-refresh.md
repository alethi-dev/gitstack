# Admin console refresh

## Status

Accepted 2026-11-29: Joel picked direction A ("Settings shape") from the
mocks in the [Admin console refresh canvas](https://claude.ai/artifact/HL4gnygTwXMamozD3zpstV)
(private). Nothing built yet. The build plan is under [Stacks](#stacks).

## Why

The admin console (`/admin/*`) looks like a different app from the rest of
the console:

- Everything is set in IBM Plex Mono: tabs, labels, table cells, key-value
  rows. Settings, the dashboard and repo settings use Plex Sans for labels
  and prose and keep mono for data.
- It has its own header band (`GITSTACK ADMIN` eyebrow, title, rev and
  Refresh, a mono tab bar). No other page has one.
- It is built from boxes: the overview stacks 8 check tiles, 5 key-number
  cells and 3 cards, Users has 7 filter tiles, Repos 6, Storage 7. Detail
  pages use lowercase mono key-value tables where Settings uses grouped
  rows.
- `/admin/server` already uses the Settings section pattern, so the console
  is inconsistent with itself too.

It also shows things nobody acts on (a Load table of mostly zeros, a Links
card) and misses things that exist elsewhere: the 24-hour error counts the
usage ping computes, the audit trail, billing beyond a past-due count.

## What the admin answers

Every admin page answers one of three questions. Anything that answers none
of them moves to the collapsed Server internals or stays in `gsadmin`.

1. **Is anything wrong?** A Needs a look list with one action per item, the
   health checks, and error counts for the last 24 hours. The nav carries a
   status line per page, so it shows on every admin page.
2. **Is it being used?** One row of numbers: users, active this week,
   reviews created and landed this week, repos, paying. No charts.
3. **Who needs me?** Feedback awaiting a reply, past-due namespaces with
   their grace date, signups near the cap. Each links to where it gets
   handled.

## Layout

The admin pages take the Settings layout: a left rail and a content column
of sections, nothing else.

- **Rail.** `settingsRailNav` with `SettingsRailItem`s (`ui/views/settings.templ`),
  so the admin rail is the Settings rail, phone behaviour included (a
  horizontal scrolling strip). Head: a shield mark, "Admin", the host. Foot:
  the revision and a Refresh button, which replaces the header band's.
  Items, each with a square count chip for the page's main number (mono
  11px, `rounded-[3px]`, blue while it needs the viewer) and a one-line
  status of tokens, the number in mono at full ink and the words in
  `ink-65`, never a sentence with commas. A tone dot shows only when the
  item needs attention:

  | Item | Chip | Status line | Tone |
  |---|---|---|---|
  | Overview | none | `N need a look` / `All clear` | amber when anything needs a look |
  | Users | total users | `3 active this week` | none |
  | Repos | repo count | `none failing` / `1 mirror failing` (`mirrors not checked` until the repos page has measured) | red on a failing mirror |
  | Billing | paying | `all current` / `1 past due` | red when past due |
  | Feedback | awaiting (blue), only when > 0 | `awaiting a reply` / `Nothing waiting` | blue when awaiting |
  | Storage | none | `cache 12% of budget` / the check's value | amber or red from the storage check |
  | Server | none | `Signups open` then `up 3d` | amber when an update is available |

  On a phone the chip stays beside the label and the status line hides.
  The update notice (`adminUpdateNotice`) moves to the top of the Overview
  content.
- **Sections.** The Settings section head: a 20px sans `h2` over a
  `border-console-line-strong` hairline, an optional right-aligned mono
  aside (`6 of 8 checks pass`, `refreshed 56s ago`) or a small button. No
  explanatory paragraph under admin section titles.
- **Grouped rows.** The Settings row group: `rounded border
  border-console-line-strong bg-console-bg-1`, rows `grid
  grid-cols-[minmax(0,1fr)_auto] px-[18px] py-4` with a 14px sans title, a
  13px `ink-65` sub line, and a chip, value or button on the right. Data in
  sub lines (counts, versions, IPs, times) is mono.
- **Filters.** One segmented control replaces every filter-tile grid: the
  dashboard's `All 1 / Yours 1` pattern, a label plus a mono count, the
  active segment on `bg-console-bg-3`.
- **Tables.** The existing admin table (`admin_list.templ`): mono uppercase
  10px headers, but cells in sans except numbers, versions and dates.
- **Status.** Square chips (`rounded-[3px]`, mono 10.5px) with an SVG mark
  (`OK`, `Warn`, `Down`); dots only in the rail, list rows and Last seen.
- Buttons are `gs-btn` (`gs-btn-sm` in rows). Destructive actions use the
  secondary-danger button.

## Pages

### Overview (`/admin`)

1. **Update notice**, when there is one.
2. **Needs a look**, only when something does: one row per failing or
   warning check, past-due namespace, feedback awaiting a reply and signup
   cap above 90%. Title, one sub line, one button (`Storage`, `Open in
   Stripe`, `Feedback`). Replaces `adminBanner`.
3. **Health**: the 8 checks as a two-column row group, name, one mono line,
   status chip. Aside `6 of 8 checks pass`. Replaces the check tiles.
4. **Usage**: one row of 5 numbers, Users (+new this week), Active this
   week (today), Repos (disk), Reviews this week (landed), Paying (past due).
   Reviews come from the usage ping's `Activity` source.
5. **Last 24 hours**: server errors (5xx), panics, job errors (with the
   noisiest job name), failed mirror pushes, failed emails, from the usage
   ping's `Errors` source, with a PostHog button when
   `GITSTACK_POSTHOG_PROJECT_URL` is set.
6. **Admin actions**: the last 3 entries from `adminstate.ListAudit`, with
   an Audit log button to the Server page.

Removed: the Load table (non-zero values already show in the Git processes
and Queues checks), the Capacity card (the cache bar becomes the Storage
check's sub line, DB size moves to Server), the Links card, and Server
internals (moves to Server).

### Users (`/admin/users`) and User (`/admin/users/{handle}`)

- List: the segmented filter (All, Active, New, Dormant, Admins, Disabled),
  handle search, plan select. Columns: User (with an Admin chip), Sign-in
  method chips, Plan chip, Repos, CLI (newest gs version seen, `never`, old
  versions in amber), Last seen, Joined. Devices, gs and Last sign-in fold
  into CLI and Last seen.
- Detail: a header (avatar, handle, joined and last seen, plan chip), then
  sections Account (contact email and whether it is confirmed, sign-in
  methods, plan and the namespace that pays for it, commit identity,
  invites), Devices and sessions (Sign out everywhere in the section head),
  Repos (table with role and open reviews), Feedback they sent, and Access
  (Make or remove admin, Disable or enable). The actions already exist in
  `admin_user_actions.go`. ULID and recovery codes go into one details row;
  empty sections hide instead of printing "No X".

### Repos, Repo, Storage

- Repos list: segmented filter (All, Private, Public, Mirrored, Mirror
  failing, Needs rebase); the disk and mirror totals move into the section
  aside.
- Repo detail: grouped rows for Repository and GitHub, plus storage state
  and last check (from `AdminStorageExplain`), and one line each for the
  landing policy and CI connector. Collaborators and reviews stay tables.
- Storage: the 7 stat tiles become the segmented filter (Matching, Behind,
  Mismatched, ...); the prose paragraph becomes grouped rows (writer, cache
  budget, evictions, last runs). The Problems column is a short label,
  never a truncated sentence: `Purge Dec 7` for a deleted repo (plain,
  mono date), and red chips `Check failed`, `Not in storage`, `Deleted,
  still listed`, `Not listed`, or an amber `2 pushes waiting`; the full
  text is the tooltip. The repo page opens with a State group of plain
  rows under the head's state chip (Deleted, Purge after, Listed by the
  app, Check, Pushes waiting), any error text in a row of its own,
  wrapping. Each problem is a short title and one action line; the
  storage's full sentence, the command and the guide section sit in a
  closed Details under it.

### Billing (`/admin/billing`, new)

Read-only. Paying namespaces (plan, seats used, status), past due with the
grace end and an Open in Stripe link, and comped namespaces. Today this is
only in `gsadmin billing` and `gsadmin plan`. Plan changes stay in gsadmin.

### Feedback (`/admin/feedback`)

One list with a kind chip (Bug, Feature) and a status filter (Awaiting a
reply, Answered, Resolved, Archived) in place of the two sections and the
View archived toggle. Each item: title, chips (kind, visibility, votes),
one mono line of context (author linking to their user page, age, page,
browser, build, gs version), the details, then Respond, Resolve and Archive.
Respond opens the reply box inline under the item, with Send reply and Send
and resolve. Same htmx endpoints as today.

### Server (`/admin/server`)

Keeps Sign-up, GitHub and Usage ping. Adds: Client IP as one row (the
`/admin/client-ip` page and tab go away; the route redirects to
`/admin/server#client-ip`), DB size and build, the full audit log, and
Server internals in a closed disclosure at the bottom.

## Data

New providers, all read-only, assembled where the existing admin data is
(`httpapi` assemblies exposed as `uiserver.Options` funcs, the
`AdminBilling` pattern):

| Provider | Source |
|---|---|
| `AdminUsage` (errors 24h, reviews created and landed 7d) | the usage ping's `Errors` and `Activity` sources (`internal/server/usageping`) |
| `AdminAudit` (recent entries, a limit) | `adminstate.ListAudit` |
| `AdminBillingList` (paying, past due, comped) | the billing store behind `gsadmin billing` and `gsadmin plan` |

Nothing changes in the database. No migrations.

## Stacks

All of it is rollback-safe: templates, view models and read-only
providers, no schema or stored-state changes. Each stack lands on its own;
deploys stay manual.

**Wave 1, in parallel (touch different files):**

1. `admin-shell` (UI): admin kit components in `ui/views/admin_kit.templ`
   (section head, row group, row, segmented filter, status chip), then the
   rail layout replacing `adminShell`'s header band and tabs, then the
   Overview rebuilt on the data it has today, then test and snapshot
   updates.
2. `admin-data` (backend): the three providers above, wired into
   `uiserver.Options`, with tests. Nothing renders them yet.

**Wave 2, after both land, in parallel (one page group each):**

3. Users and User.
4. Repos, Repo and Storage.
5. Feedback.
6. Server (Client IP fold, internals, audit log) plus the Overview's Last
   24 hours and Admin actions sections.
7. Billing page.

Every stack keeps its pages working at phone width and passes `mage lint`,
the targeted Go tests, templ drift and the admin e2e specs.
