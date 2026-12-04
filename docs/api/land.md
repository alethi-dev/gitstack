# Landing reviews

```
POST /api/v1/repos/{ns}/{name}/reviews/{id}/land
POST /api/v1/repos/{ns}/{name}/reviews/land_stack
```

`/reviews/{id}/land` lands every open review from the bottom of the stack
up to and including `{id}`, as one all-or-nothing operation. `land_stack`
does the same through the top of the stack on `branch`. Reviews above
the landed ones are rebased onto the new base, and any that conflict are
flagged `needs_rebase`. `gs submit` calls the first, `gs submit --stack`
the second. Both need write access to the repo.

## Request

```jsonc
// POST .../reviews/R12/land
{
  "merge_kind": "squash",      // or "rebase"; absent: each review's default
  "message": "...",            // squash message for R12 only
  "skip_checks": false,        // owners and site admins only
  "delete_branch": false,      // delete the branch if nothing on it is left open
  "expected_tips": {           // optional, see below
    "R11": "3f9c2a...",        // full commit ids
    "R12": "8d01be..."
  }
}

// POST .../reviews/land_stack
{
  "branch": "add-billing",     // required
  "merge_kind": "squash",
  "skip_checks": false,
  "expected_tips": { "R11": "3f9c2a...", "R12": "8d01be...", "R13": "c47e90..." }
}
```

### `expected_tips`

Without it, a land merges whatever each review holds when the land runs,
including commits pushed after the client last read the stack. With it,
the client names the tip it showed for each review, and the land merges
only those tips.

- The map is review id to the latest patchset's `tip_sha`, as the review
  list and `GET .../reviews/{id}` give it: a full lowercase commit id.
  Abbreviated ids are refused, never matched by prefix.
- It must name every review the land merges: for `/reviews/{id}/land`,
  every open review from the bottom of the stack through `{id}`; for
  `land_stack`, every open review in the stack. Entries for other
  reviews (above the target, or already landed) are ignored.
- The server compares the tips under the repo's write lock, against the
  plan the land is about to carry out, so no push can come between the
  check and the land.
- If any review the land merges has another tip, or is not named, the
  land is refused with `409 stale_tip` and nothing lands. The refusal
  names the first such review, bottom first.
- An absent or `null` field lands as before. An empty map `{}` names no
  review, so it refuses any land that would merge one.

Pinned auto-merge sends it too: the tips the client named when it turned
auto-merge on (see [automerge.md](automerge.md)).

The review page's Land sends it: the tip of the patchset the page shows
for the review it is on, and each other merged review's `tip_sha` from
its `land_targets` entry, so a push the page has not shown refuses the
land. `gs submit` does not send it: it asks for no confirmation and shows
no tips before it lands.

## Response

```jsonc
{
  "landed": [{ "review_id": "R11", "landed_commit_sha": "..." }, { "review_id": "R12", "landed_commit_sha": "..." }],
  "new_base_sha": "...",
  "base_branch": "main",
  "restacked": [{ "review_id": "R13", "new_patchset": 3, "new_tip": "..." }],
  "needs_rebase": [],
  "github_mirror": { "ref": "refs/heads/main", "state": "ok", "sha": "..." }  // mirrored repos only
}
```

`land_stack` on a branch with no open reviews answers 200 with empty
arrays.

## Errors

The land's refusals, approval and checks codes among them, are listed in
[error-codes.md](error-codes.md). The ones specific to this request:

| code          | status | when |
|---------------|--------|------|
| `bad_request` | 400    | `land_stack` without `branch`, or an `expected_tips` key that is not `R<n>` or a value that is not a full lowercase commit id. |
| `stale_tip`   | 409    | `expected_tips` was sent and a review the land merges is at another tip, or is missing from it. Details: `review_id`, `tip` (its tip now), `expected_tip` (absent when the review was not named), `required_action`. |
| `pr_land`     | 409    | The land would merge a pull request's review (`gh-pr/<n>`). A pull request merges through Merge PR (`POST .../reviews/{id}/pr/merge`), never natively; nothing landed. Details: `review_id`. |
| `tip_moved`   | 409    | A writer's land of a contributor's lane whose required checks had not run, and the lane got a new patchset between the land's check and the start of its CI. The land runs CI only on the tip it checked, so nothing ran and nothing landed. Land again. Details: `review_id`. |
