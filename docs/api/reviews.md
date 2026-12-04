# GET /api/v1/repos/{ns}/{name}/reviews

The repo's reviews. Needs read access to the repo: a caller who cannot
read a private repo gets `not_found` (404), the same answer as for a repo
that does not exist. Public repos answer anonymous callers too.

Without `limit`, `cursor` or `sort` the list is unpaged and answers what it always
has: every matching review, ordered by review number (R2 before R10),
each with its full patchset history. `gs review list` and older gs
clients read it this way. The fields below marked "new" are added to every
row; nothing was removed or renamed.

## Query parameters

| param      | meaning |
|------------|---------|
| `status`   | `open`, `landed` or `abandoned`; absent lists every status. |
| `branch`   | Reviews on this branch only. |
| `author`   | Reviews written by this user, named by handle or ULID. A value that names no user matches an author ULID as given (the only form older servers accepted), so an unknown handle lists nothing. |
| `reviewer` | Reviews that request this user's review, by handle or ULID: the review's `reviewers` list, which `gs review reviewers --add` fills (the server stores each entry as the user's ULID). People who only approved or commented do not count here; `involves` counts them. |
| `involves` | Reviews this user takes part in, by handle or ULID: reviews they wrote (for a review synced from a GitHub pull request, kept after an eject, the user linked to the GitHub account that wrote the PR, matched by GitHub user id, or by login without case where no id was recorded; a handle that matches the login does not count), reviews whose `reviewers` list asks for them, and reviews they commented on, replied on, or gave an LGTM. A comment later deleted and an LGTM later withdrawn still count; resolving a thread or asking for a re-review alone does not. A value that names no user is compared with the ULIDs as given, as `author` does. |
| `limit`    | Page size, 1 to 200 (larger values are cut to 200). Turns on paging. |
| `cursor`   | `next_cursor` from the previous page. Turns on paging (default `limit` 50). |
| `sort`     | The paged list's order: `updated` (the default) or `activity`, newest `activity_at` first. Turns on paging (default `limit` 50). |
| `fields`   | `summary`: each row carries only its latest patchset, without `commit_shas`. `full` (the default): every patchset with its commits. |
| `signals`  | `1`: open rows also carry `checks_state`, `lgtm_count`, `open_threads` and `approval`, as the [branch manifest endpoint](branches.md) sends them, and `checks_started_at` and `checks_started_tip` while a run GitStack started has not reported (see [checks.md](checks.md#started-not-reported-yet)). |

All filters combine. `status`, `branch`, `author`, `reviewer`,
`involves` and `sort` must stay the same across the pages of one walk; a
cursor sent with other values is refused with `invalid_cursor`. `fields`
and `signals` may change between pages.

## Response

```jsonc
{
  "reviews": [
    {
      "review_id": "R12",
      "branch_name": "add-billing",
      "base_branch": "main",
      "position_in_stack": 2,
      "status": "open",
      "created_at": "2026-10-20T14:02:11Z",
      "updated_at": "2026-10-21T09:15:40Z",   // new
      "activity_at": "2026-10-22T16:03:12Z",  // new
      "stack_size": 3,                          // new
      "stack": {                                // new
        "id": "R11",
        "branch": "add-billing",
        "base": "main",
        "url": "https://gitstack.sh/acme/web/branches/add-billing"
      },
      "additions": 812,                         // new
      "deletions": 140,                         // new
      "changed_files": 24,                      // new
      "patchsets": [ /* ... */ ],
      // ... every other field the list always sent
    }
  ],
  "next_cursor": "eyJ2IjoxLC..."   // paged only, absent on the last page
}
```

- `updated_at` is the latest event the review record dates: its creation,
  its newest patchset (a push, a rebase, a land's restack), its land or its
  abandon. A title, base or reviewer edit, a needs-rebase flag, and
  comments and approvals do not move it. Watch the ETag, not `updated_at`,
  to learn that anything about a row changed.
- `activity_at` is when anything last happened on the review: the latest
  of `updated_at`'s events, its ops (a comment, reply, edit or delete, a
  resolve or unresolve, an LGTM given or withdrawn, a re-review request)
  and edits to its title, default merge kind or reviewers. It is never
  older than `updated_at`. An op counts at the `created_at` the server
  stamped on it, RFC 3339 in UTC to the second. Title and reviewer edits
  made before the server began dating them (October 2026) do not count.
  Like `updated_at`, it can move back only when reopening a PR-synced
  review clears its land or close time.
- `stack_size` is how many open reviews the row's stack has, as `gs stack`
  shows them; 0 once every review of the stack has landed or been
  abandoned.
- `stack.id` is the id of the review that opened the stack. A stack opens
  when a review is created on a branch with no open review on it, and
  every review created while the stack still has an open review joins it.
  The id does not change as the stack lands (landing the bottom review
  keeps it), and a branch name reused after its stack closed starts a new
  stack with a new id. Abandoning every review and carving again (`gs
  autostack --reset`) also starts a new stack. Nothing about a stack is
  stored; the id is read back from the review records' timestamps, which
  makes it stable for native reviews. A PR-synced review whose GitHub pull
  request is reopened can change it.
- `stack.url` is the stack's page in the web UI, the branch page, under
  the server's public URL (a bare path on a server with none configured).
  It shows the stack the branch holds now, so for a closed stack it may
  show a newer stack on the same branch, or nothing once the branch is
  deleted.
- `stack.base` is the branch the stack lands into.
- `additions`, `deletions` and `changed_files` size the row's latest
  patchset against its diff base, the same numbers `GET .../reviews/{id}`
  gives (see [review-content.md](review-content.md#the-size-on-the-review)),
  with `fields=summary` too. They are absent on a row whose size could not
  be read, such as a review whose commits the repo no longer has.

`GET .../reviews/{id}` carries `updated_at`, `activity_at` and `stack` too. Its `stack_size` is older than the list's and counts the reviews in the branch's current manifest, which is what the review page shows; it can differ from the list's, most visibly for a closed review whose branch now holds a newer stack.

## Paging

A paged list is ordered by `updated_at`, or by `activity_at` with `sort=activity`, newest first, ties broken by review number, highest first. `next_cursor` holds the last row's time in that order and its number, and the next page lists the reviews that sort after it, as they are when that page is read. So:
- A review that changes during a walk moves to the front of the order, ahead of the cursor, and the rest of that walk does not list it; the next walk's first page does. To follow changes, poll the first page (its ETag makes an unchanged poll cheap).
- A review created during a walk is not listed by it.
- A review that stops matching the filters mid-walk drops out; one that starts matching is listed if it sorts after the cursor.
- Reopening a PR-synced review clears its land or close time, which can move its `updated_at` back, so a walk can, rarely, list it twice. Key rows by `review_id`.
- With `sort=activity` a comment or an approval counts as a change too, so a busy repo moves rows ahead of the cursor more often.

The server reads the reviews matching `status`, `branch`, `author` and `reviewer` for each page and sorts them; `involves` is applied after the read. A page's stack fields read only the branches of its own rows. The ops are read once per request, to date each row's `activity_at` and say who took part. In the default order that read covers only the page's rows. `sort=activity` and `involves` need every review the other filters match, so they read the ops of all of those. Their cost grows with the number of matching reviews and with how many comments and approvals those have, while the default order's does not. Using both still reads the ops once. On a large repo, narrow the list with `status`, `branch`, `author` or `reviewer`.

## Cost of the sizes

The server keeps each row's size in memory once it has read it, keyed by
the commits that decide the diff, so listing the same reviews again runs
no git. A row it has not sized since it started costs one or two git
reads: a merge-base for a bottom review or one synced from a GitHub pull
request, and a `git diff --numstat`,
four at a time. The first unpaged list of a large repo after a restart
pays that for every review; a paged list pays it for its page.

## Conditional requests

Every list response carries an `ETag`, a hash of its body. Send it back
in `If-None-Match` and an unchanged list answers `304 Not Modified` with
no body. It changes when anything in the body would.

## Cost of `signals=1`

Per page: one read of the landing policy, one query for the checks
reported on every open row's tip, one batched read of the open rows'
LGTMs and threads, and, when the policy needs them, one git read per open
row for its changed files. Closed rows add nothing. Use it with `limit`
on a large repo.

## Errors

| code             | status | when |
|------------------|--------|------|
| `bad_request`    | 400    | `limit` is not a positive integer, `fields` is neither `summary` nor `full`, or `sort` is neither `updated` nor `activity`. |
| `invalid_cursor` | 400    | `cursor` does not parse, or was issued for other filters. Start the walk again without it. |
| `not_found`      | 404    | The caller cannot read the repo, or it does not exist. |
