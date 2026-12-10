# Requesting and managing reviewers on the review page

Status: proposal, direction chosen. Mocks: [canvas](https://claude.ai/artifact/SCJs5jbYjN4uiz8fKcz6zC).

## The problem

The first web version of reviewer requests (reviews R5192 to R5195, not
landed) adds a Reviewers item to the meta row under the review title and,
for writers, a button that opens a checkbox list of every writer and owner
except the author. That works for a repo with three people but not for an
organization with 200 members:

- Before you type, the list shows everyone, sorted by handle. Nothing says
  who should review this change.
- The filter runs in the browser over the full list, so the page fetches
  every candidate on open.
- The list says nothing about the people already requested: whether they
  approved, whether a new patchset made that approval outdated, or whether
  they can approve at all.
- It does not show what the landing policy needs for this change, such as
  "auth needs an LGTM from one of security".
- A writer can add but not remove, and nothing on screen says why.

The design below covers finding people and groups at any repo size,
suggesting the right ones, showing each reviewer's state, and the
permission, policy, stack and GitHub cases.

## Decisions

Made with Joel on 2026-12-09:

1. Direction A, the popover from the console kit. Rows keep `.gs-check`
   as it is.
2. The review's author can remove reviewers, except when the review's
   policy returns `reviewers()`; there only a repo admin removes.
3. Each toggle saves at once, with Undo.
4. The meta row's separate "LGTM" item folds into Reviewers. People who
   approved without being requested appear in the same list.
5. Little text. State is carried by the avatar ring and at most one short
   word ("approved", "outdated", "waiting"); the details are in the hover
   title. Tags appear only where they decide something.
6. A "This review | Whole stack" setting in the picker, defaulting to
   Whole stack and remembered per user. The stack's list is the base; a
   This review change is an override for that one review.
7. On a synced GitHub pull request, writers can add GitStack reviewers.
   Reviewers GitHub requested are marked and locked: remove them on
   GitHub.
8. A policy group can be requested. A group request is met by an LGTM
   from any one member, under `reviewers()` too. A large group shows as
   one row with its size; its members open on demand.
9. Names never wrap. A long handle or display name is cut with an
   ellipsis and shown whole on hover.
10. The CLI follows the web: `gs review reviewers` changes the whole
    stack by default, and `--only` limits a change to the named review.
11. Every draft's status headline reads "Draft", and the people it waits
    on read "queued": nobody has been notified yet.

## What GitStack has today

Each fact below comes from the code on main.

- **Who can approve.** `reviewpolicy.Approvers`: the repo owner, owner
  collaborators, write collaborators and, on an organization's repo,
  every org member whatever their role. Disabled accounts are left out.
  Private repos are capped at 3 (Free) or 10 (Pro) members, so the 200+
  case is an organization's public repo or an Enterprise plan.
- **Candidates endpoint.** `GET .../reviewer-candidates` (write
  permission) returns every approver as `{ulid, handle, name,
  avatar_url}`, sorted by handle, with an optional `?q=` prefix match on
  handle or display name. There is no limit, ranking or total, and it
  reads each user with its own query.
- **Add and remove.** `POST .../reviews/{id}/reviewers` needs write and
  accepts a ULID or a handle; an unknown handle is stored as typed.
  `DELETE .../reviewers/{ulid}` needs repo admin: the repo owner, owner
  collaborators, an organization's owners and admins, and site admins.
  The CLI is `gs review reviewers R3 --add dana --remove sam`, one
  review at a time. Requests are stored per review, in the review
  record's `ReviewerULIDs` and the `review_reviewers` table, which is
  indexed by reviewer for the queue.
- **Policy.** `reviewers()` in `.gitstack/policy.star` requires an LGTM
  from every requested reviewer who can approve. Readers, unknown handles
  and the author are skipped, so they never block a land. Without
  `reviewers()`, a request only puts the review in that person's queue.
  `lgtms(n, by = GROUP)` names who must approve: `WRITERS`, `OWNERS`,
  `HUMANS`, `AGENTS`, or a `group("alice", "bob", name = "security")`
  defined in the script. The judged result carries each requirement's
  groups and their handles (up to 1,000 per group).
- **No teams.** Orgs have members with roles (owner, admin, member) and no
  teams. GitHub team review requests are not carried over. Policy groups
  are the only named sets of people.
- **LGTM history.** `review_lgtms` keeps each reviewer's latest LGTM with
  the patchset it named, through a withdrawal. A content patchset (extend
  or revise) withdraws LGTMs with a system op; a rebase keeps them. So
  "approved patch 1; patch 3 changed the code" is recorded data.
- **Asking again.** A `request_re_review` op lets the author ask a
  reviewer to look again. Its validator requires the addressee to hold an
  active LGTM, and the status popover shows it as a Re-request button on
  each LGTM holder's row.
- **Comments.** `review_ops` records who wrote each comment, so "commented,
  no LGTM" is a query.
- **Drafts.** Only reviews at or below the stack's ready line ask their
  requested reviewers to look. Requesting someone on a draft records it;
  they see it when the review becomes ready (`gs stack ready` prints how
  many reviewers it notified).
- **GitHub pull requests.** On a synced PR, GitHub is the source of truth
  for the reviewers it requested: one removed in GitStack comes back on
  the next sync. Reviewers added in GitStack are kept. They are not sent
  to GitHub: the GitHub write-back (`githubinbound.WriteBack`) posts
  comments, reviews, merges, closes and issue changes, and has no call
  that requests reviewers. The provider only reads `requested_reviewers`.
- **Stacks.** Reviewers, LGTMs, policy verdicts and queues are all per
  review. `gs review approve R3 --stack` approves every review of a stack
  in one call; there is no stack form for reviewers. Per-stack data
  already lives in tables keyed by `(repo_id, branch)`, such as
  `stack_descriptions`.
- **Status popover.** The review bar's status button and the stack
  overview's card both render `LandGates`. Under the first LGTM need it
  lists people as `rv-person` rows: "LGTM on patch N", "re-review
  requested", or "no vote" for everyone else.

## Directions

The canvas has three directions, each drawn with the stylesheets the app
ships.

**A. Popover, from the console kit (chosen).** Keeps the meta-row item
and the button from the first version and rebuilds the panel from
existing classes: the issue picker (`iss-pick-*`), `.gs-check`, the
status popover's section heading and reviewer row (`rv-pop-sec`,
`rv-person`, whose avatar ring turns green for an LGTM and amber for an
outdated one), `rv-tag` and `iss-seg`.

**B. Line.** Reviewers move to their own line under the meta row, each
written as a handle and a state word. Requesting someone is an inline
field in that line. It wraps with four or more reviewers.

**C. Rail.** Reviewers become a section of the review rail between Stack
and Files. Their state stays in view while you read the diff, but the
section takes rail height on every review and pushes the diff down on a
phone.

## The design

### States and words

Every list (meta row hover, picker, status popover) uses the same five
states, each an avatar ring plus one word:

| State | Ring | Word | Hover title |
| --- | --- | --- | --- |
| Approved | green | approved | LGTM on patch 3 |
| Outdated | amber | outdated | LGTM on patch 1; patch 3 changed the code |
| Commented | none | commented | 2 open threads, no LGTM |
| Waiting | none | waiting | Requested 2 days ago |
| Cannot approve | none, handle struck | can't approve | Reader, can't approve |

On a draft, waiting reads "queued" ("Notified when R412 is ready"). An
agent's LGTM, an LGTM nobody asked for, and the patchset number live in
the title, not in the row. Tags appear only for overrides ("only here",
"not here", see Stacks), because those change what a later stack-wide
edit does.

### Meta row (A4)

A4 draws four options in eight states (no one, one, three, eight,
groups, GitHub PR, draft, a long handle): every handle (the first
version), avatars only, three handles then `+N`, and the recommendation.

Recommended: up to three entries show avatar and handle; four or more
show only overlapped avatars with their rings, six at most, then `+N`.
The meta row has no state words and no GitHub marks; hovering an avatar
gives its handle and state, and the popover gives the rest. The item's
width stays about the same from four reviewers to forty, and a small
review still reads as names. People who approved without being asked
join the list after the requested ones. A group shows a two-person glyph
in place of an initial.

### Long names (L1)

Nothing wraps or pushes its neighbours:

- **Meta row:** a handle stops at 140px with an ellipsis.
- **Picker:** the handle takes up to half of the row; the display name
  takes what is left; the state word never shrinks. The list needs
  `grid-template-columns: minmax(0, 1fr)`, or one long name widens every
  row past the panel.
- **Status popover:** the handle cuts before the state word.

The full handle and name are in the row's title and accessible name.

### The panel before typing (A2)

1. **Requested**: people and groups, each with its state word.
2. **Needed by policy**: only when the review has an unmet `lgtms()`
   requirement that names a group or `OWNERS`. It offers the group
   ("security, 3 people"); the requirement is the row's title.
3. **Groups**: `OWNERS` and the other named groups in the policy.star that
   judges this review, with their size. `WRITERS`, `HUMANS` and `AGENTS`
   are not offered: one is everyone, the others are kinds of client.
4. **Suggested**: at most three people. The reason ("reviewed 9 of olive's
   last 20") is the row's title.

The footer holds "This review | Whole stack" (see Stacks). With eight or
fewer candidates the panel lists everyone and has no search box (A1).
Above that, the search box shows the count ("Search 214 people or
groups").

### Typing (A3, A10)

Typing replaces the sections with server results: matching groups first,
then up to eight people, a "Show N more" row, and matched text in bold.
People are ordered requested first, then policy group members, then
suggestions, then by handle.

### Large groups (A10, A10b)

A group is always one row with its size, never its members inline. A
group of more than eight people has a chevron in a fixed slot at the end
of its row; it opens the group in the same panel: a back button, the
group's own row (to request the whole group), and its members, eight at a
time with "Show 8 more", searchable through the panel's search box
("Search 42 in payments"). Members can be requested one by one from
there.

### Saving

Each toggle saves at once, so closing the tab cannot lose a change and a
screen reader can announce each one ("jonas requested"). A removal shows
an Undo line in the panel and what the land now waits on (A6).

### Permissions (A5, A6, A11)

| Viewer or state | Sees | Can |
| --- | --- | --- |
| Review author | panel | add; remove, unless this review's policy returns `reviewers()` |
| Repo admin (owner, org owner or admin) | panel | add and remove |
| Other writer | panel, requested rows locked | add |
| Reader, signed out | meta row only | nothing |
| Landed, abandoned, archived repo | meta row only, final states | nothing |
| GitHub PR | panel; GitHub's reviewers marked and locked | add and remove GitStack reviewers |
| Draft | panel | add and remove |

Without `reviewers()`, a request is only a queue entry, so the author
manages their own list. With `reviewers()`, a request is a land gate, and
an author who could remove a slow reviewer could skip the gate, so only a
repo admin removes there. A locked row's checkbox is disabled, with the
reason on the lock's title. Removing a request never withdraws the
person's LGTM.

### Stacks: a stack list with per-review overrides (A7, A7b)

The picker's footer has "This review | Whole stack". It defaults to Whole
stack and remembers the last choice for that user. It appears only when
the stack has more than one open review.

The model:

- **The stack list** is the base: the people and groups requested for the
  whole stack.
- **Overrides** belong to one review: an add (this person on this review
  only) or a removal (this person not on this review).
- **A review's reviewers** are the stack list, minus its removals, plus
  its adds.

What each action does:

- **Whole stack, check or uncheck** changes the stack list. Every open
  review follows, except where it has an override for that person.
  Landed reviews keep their history.
- **This review, check or uncheck** records an override on this review,
  or clears one when it undoes it (unchecking someone added only here
  removes that add).
- **A Whole stack change made on a review** also clears that review's
  override for the same person. Checking security on R412 with Whole
  stack selected brings security back to R412 (A7b, step 5). A Whole
  stack change made on another review leaves R412's overrides alone
  (step 3).
- **A review carved later** starts from the stack list, without anyone's
  overrides (step 4). On a draft that only records the request, as today.

The picker shows overrides quietly: an `only here` tag on an added row,
and a `not here` tag on an unchecked row that the stack list would
otherwise include. The footer counts them ("2 changes on R412 only")
with a Reset button that drops them all. Under `reviewers()`, a removal
the viewer may not make is skipped, and the Undo line names the reviews
it skipped.

A synced GitHub pull request is a single-review stack, so it has no
scope setting.

### Groups

A group request is stored as the group, not as its members, and is met
by an active LGTM from any one member who can approve, other than the
author.

- **Where it shows.** One entry with a group glyph and one word:
  "waiting", or "approved" once met, with "Met by ines, LGTM on patch 3"
  in its title.
- **Queue.** Every member gets the review in their queue, as with a
  person. Once one member's LGTM meets it, it leaves the other members'
  queues. If a content patchset clears that LGTM, the group is waiting
  again and the review returns to every member's queue. On a draft,
  members see it when the review becomes ready.
- **Under `reviewers()`.** Each requested group counts as one more
  required reviewer, met by one member's LGTM. A group with no member
  who can approve is skipped, like a reader, and the popover warns that
  it cannot be met.
- **A person in a group.** Requesting mateo and security together is
  allowed; mateo's LGTM meets both.
- **Membership changes.** The request names the group; its members are
  read from the policy each time the review is judged. A group that no
  longer exists in policy.star is shown struck through and is skipped.
- **Every member** is left for later. It would be a flag on the stored
  request.

### GitHub pull requests (A11)

Writers can add GitStack reviewers to a synced PR. GitHub's reviewers
carry the pull request mark in the picker and are locked, with
"Requested on GitHub; remove it there" on the lock, because the next sync
adds them back. GitStack's own requests are not sent to GitHub. Sending
them is possible later through the write-back with the user's GitHub
token, but it is not part of this design.

### Asking again (R1)

Today each LGTM holder's row in the status popover has a Re-request
button, which takes space on every row. R1 draws three replacements:

- **(a) One action at the end of the list (recommended).** When someone
  approved an earlier patch, the reviewer list ends with one line: "Ask
  sam again", or "Ask 3 again" for several, which asks all of them. No
  row has a control, and nothing appears or moves on hover.
- **(b) A fixed slot on every row** with a menu (Ask again, Remove). It
  does not shift, but every row pays for a control used rarely.
- **(c) Re-check in the picker.** The person is already checked, so it
  means unchecking and checking again: a removal and an add, which nobody
  would guess.

Asking again covers people whose LGTM is outdated (a content patchset
withdrew it), so the `request_re_review` validator needs to accept an
addressee whose LGTM was withdrawn by a system op, not only an active
one.

### Status popover (S1, S2)

S1 draws today's popover for a draft, a ready review waiting on people,
and an approved one. An outdated LGTM and a person who never voted both
read "no vote"; a policy group need lists nobody; and a draft says
"Waiting on sam, priya" about people who have not been told.

S2 is direction A's version:

- Rows use the same states and single words as the picker, including
  groups and people who approved unasked.
- No per-row buttons. The reviewers row has Edit, which opens the picker;
  an unmet group requirement has "Request owners" (or the group's name),
  which requests the group with the viewer's scope setting; the list ends
  with "Ask sam again" when it applies.
- In a draft the verdict reads "Draft" and waiting people read "queued".

The stack overview card shows the same rows without buttons.

### Checkboxes

Rows keep `.gs-check` as it is. K1 and K2 stay on the canvas as a record
of the options looked at (a tinted box, avatar selection, a check at the
row's end); none was chosen.

### Phone and keyboard (A8, A9)

On a phone the panel becomes a sheet from the bottom with 44px rows, a
full-width search box, the scope setting at the bottom and a Done
button. The button has `aria-expanded`; opening moves focus to the
search box, a `combobox` that controls a multi-select `listbox`. Up and
Down move the active option (`aria-activedescendant`), Space or Enter
toggles it, Escape closes and returns focus to the button. A polite live
region announces each save. Locked rows are `aria-disabled` with the
reason in their description.

### Kept out of the default state

How many reviews already wait on a person is cheap to count but says
little without context and risks reading as a workload score. GitStack
has no availability or "away" data. Neither appears until there is a
reason to add it.

## Server and API changes

1. **Candidates: search, limit, rank.** `GET .../reviewer-candidates`
   takes `q` (substring of handle or display name), `limit` (default 8)
   and `review` (the review to rank for), and returns `{total, groups:
   [{key, name, size}], people: [{ulid, handle, name, avatar_url, role,
   reason}]}`. `reason` is a kind and short text (`policy`,
   `author_reviewer`, `path_history`). Read users in one query, as
   `OrgApprovers` already does. A `group` parameter lists one group's
   members, paged, for the drill-in.
2. **Reviewer state on the review page.** For each entry, requested or
   holding an LGTM: `state` (approved, outdated, commented, waiting,
   cannot approve), the patchset and client kind of the LGTM, open
   threads, `source` (`github` or `gitstack`), `override` (`add`,
   `remove` or none), and for a group, the member whose LGTM met it.
   Plus whether the review's policy returns `reviewers()`.
3. **Named groups from the policy.** The script result lists every named
   `group()` the script defines, not only those a requirement used, with
   handles resolved to people. `OWNERS` resolves through `isOwnerULID`.
4. **Group requests.** A new table `review_reviewer_groups (repo_id, num,
   group_key, added_by, added_at)`, where `group_key` is `owners` or
   `policy:<name>`, and `review_group_members (repo_id, num, group_key,
   member_ulid)`, indexed by member, rewritten whenever the review is
   judged. The queue query adds members of unmet groups to today's
   `review_reviewers` match. The `reviewers()` judge treats each requested
   group as one requirement met by one counted LGTM from a member;
   `waitingOn` names unmet groups by name.
5. **Stack list and overrides.** Two new tables:
   - `stack_reviewers (repo_id, branch, reviewer_key, added_by, added_at)`,
     keyed like `stack_descriptions`, where `reviewer_key` is a ULID or a
     group key.
   - `review_reviewer_overrides (repo_id, num, reviewer_key, op, added_by,
     added_at)`, where `op` is `add` or `remove`.

   The effective list stays materialized in `review_reviewers` and
   `review_reviewer_groups`, so the queue, the policy judge and the
   review record read it as today. It is recomputed for every open
   review of the stack when the stack list changes, and for one review
   when its overrides change. `Stacks.CreateReview` seeds a new review
   from the stack list. The rows follow the stack when its branch is
   renamed and are deleted with the stack, as descriptions are.

   `POST` and `DELETE` on reviewers take `scope: "stack" | "review"` and
   return which reviews changed and which were skipped. A stack-scope
   call made on a review also clears that review's override for the same
   key. `DELETE .../reviewer-overrides` clears them all (Reset).
6. **Remembered scope.** The last scope a user picked is a user
   preference, so it follows them between browsers.
7. **Removal permission.** `DELETE .../reviewers/{key}` allows the
   review's author when the review's policy does not return
   `reviewers()`; repo admins as today. A stack-scope removal applies
   this per review.
8. **Asking again.** The `request_re_review` validator accepts an
   addressee whose LGTM is outdated (a content patchset withdrew it). The
   popover sends one op per addressee.
9. **Synced pull requests.** Lift the first version's `IsPRSynced` gate on
   the picker. `DELETE` refuses a key in `GitHubReviewerULIDs`.
10. **Author's frequent reviewers.** One query: this repo's reviews by the
    author (`reviews_by_author`), most recent 20, joined with
    `review_lgtms`.
11. **Path history (second step).** Recent commits on the base branch that
    touch the review's files, mapped to landed reviews by
    `landed_commit_sha`, giving their authors and approvers. Cache it per
    patchset. Ship the panel without it first.
12. **CLI.** `gs review reviewers R3 --add dana` takes `--add security` or
    `--add owners` for a group. It changes the whole stack by default;
    `--only` limits the change to R3.
