# Review content: commits, patch and diff size

What a review changes, for an API client that shows reviews without a
clone: the commits of a patchset, its whole diff, and the diff's size on
the review itself. Each needs read access to the repo and the same bearer
token as every other API call. A caller who cannot read a private repo
gets the same answer as for a repo that does not exist (see
[error-codes.md](error-codes.md)).

## The diff a review shows

A patchset's diff runs from its own base to its tip. The base is:

- the base the patchset recorded: for a review higher in a stack, the tip
  of the review below it when the patchset was pushed;
- for a review synced from a GitHub pull request, where the PR's branch
  forked from the base it recorded, the way GitHub shows a PR;
- for the bottom review of a stack, which records no base, where its tip
  forked from the stack's base branch (their merge-base); once such a
  review has landed with its own commits (a fast-forward rebase land), the
  commit the land put them on.

This is the diff `gs review diff R<n> --patchset N` prints, and on the
latest patchset the one the review page shows by default. The server
resolves the base, so a client never has to: `/patch` names it as
`base_sha`.

## GET /api/v1/repos/{ns}/{name}/reviews/{id}/commits

A patchset's commits, oldest first, in the order the patchset records
them.

| Parameter | Rules |
|---|---|
| `patchset` | A patchset number. Default: the latest. |

```jsonc
{
  "review_id": "R12",
  "patchset": 3,
  "commits": [
    {
      "sha": "3f9c2a...",                 // full commit id
      "subject": "auth: reject empty passwords",
      "body": "Why, in more words.",       // the rest of the message; absent when there is none
      "author": {
        "handle": "ada",                   // the review author's handle when the commit email is theirs, else ""
        "name": "Ada Lovelace"             // the name git recorded
      },
      "committed_at": "2026-10-30T12:00:00Z", // committer date, RFC 3339
      "additions": 12,                     // lines, against the commit's first parent
      "deletions": 3
    }
  ]
}
```

`author.handle` is the review author's handle when the commit was written
with one of their emails, compared without case: their account email,
for a user signed in with GitHub every other email GitHub had verified
for them at their last sign-in, and their GitHub noreply addresses. An
email another user also holds is nobody's, and any other email gets
`""`: the API never says which user another email belongs to. The author
email itself is not returned.

The response carries an `ETag`; a request with a matching
`If-None-Match` gets `304 Not Modified`.

## GET /api/v1/repos/{ns}/{name}/reviews/{id}/patch

A patchset's whole diff ([above](#the-diff-a-review-shows)), one page of
files at a time. Each file has the shape `/compare` uses.

| Parameter | Rules |
|---|---|
| `patchset` | A patchset number. Default: the latest. |
| `limit` | Files per page, at least 1; larger values are capped at 100. Default: 100. |
| `cursor` | `next_cursor` from the previous page. Absent: the first page. |

```jsonc
{
  "review_id": "R12",
  "patchset": 3,
  "base_sha": "9e1b04...",       // the commit the diff starts from
  "tip_sha": "3f9c2a...",        // the patchset's tip
  "total_files": 240,            // files in the whole diff, on every page
  "files": [
    {
      "path": "src/auth/login.go",
      "old_path": "src/login.go",  // a rename's or copy's source; absent otherwise
      "status": "R",               // git's letter: A, M, D, R, C or T
      "added": 4,
      "removed": 1,
      "binary": false,
      "patch": "diff --git a/src/login.go b/src/auth/login.go\n...", // git diff's own output for the file
      "patch_omitted": false       // absent unless true: the file's patch is over the size cap
    }
  ],
  "truncated": false,            // a file on this page has patch_omitted
  "more": true,                  // files follow this page
  "next_cursor": "100.4be2c09d1f3a" // absent on the last page
}
```

Paging is by files and by size. A page holds at most `limit` files and
about 2 MiB of patches. When the next file's patch would not fit what is
left of a page, the page ends there and that file opens the next one, so
reading every page until `more` is `false` returns every file exactly
once. A single file whose patch is over 512 KiB is listed with its
counts and `patch_omitted: true` and no `patch`, and its page is marked
`truncated`.

A cursor belongs to the diff it came from. When the review gets a new
patchset while a client pages the latest one without naming it, the next
page is refused with `cursor_stale`: start again, or pin `patchset`.

Base and tip are commits, which never change, so each page has a strong
`ETag`; a request with a matching `If-None-Match` gets `304 Not
Modified`.

## The size on the review

`GET /api/v1/repos/{ns}/{name}/reviews/{id}`, and every review mutation
that answers with the review, carries the latest patchset's diff size:

```jsonc
{
  "review_id": "R12",
  // ...
  "additions": 812,      // added lines, summed over the files /patch lists
  "deletions": 140,
  "changed_files": 240   // /patch's total_files
}
```

A binary file counts as a changed file with no lines. The three fields
are absent when the size could not be read. The count comes from the
same cached file list the review page shows for that diff. Each row of
the review list ([reviews.md](reviews.md)) carries the same three fields
with the same numbers.

## Errors

| code | status | when |
|---|---|---|
| `invalid_review` | 400 | `id` is not `R<n>`. |
| `bad_request` | 400 | `patchset` or `limit` is not a positive number. |
| `invalid_cursor` | 400 | `cursor` is not one `/patch` returned. |
| `unknown_review_id` | 404 | The repo has no such review. |
| `unknown_patchset` | 404 | The review has no patchset with that number. |
| `cursor_stale` | 409 | `cursor` came from another diff of the review. Start again without one. |
