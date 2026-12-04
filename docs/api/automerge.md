# Auto-merge

```
POST /api/v1/repos/{ns}/{name}/reviews/{id}/automerge
```

Turns a stack's auto-merge on or off. With it on, the server lands the
whole stack, as one land like `land_stack`, once every review is approved
under the landing policy, the required checks pass on the stack's head,
and no commit on the branch is outside a review. Auto-merge never uses an
owner's bypass. The flag belongs to the stack (its branch), so any review
of the stack sets it. The caller needs write access and must be the
review's author or a repo owner (`can_set_automerge`). A contributor's
lane cannot turn it on (`lane_automerge`), nor can a pull request's
review (`pr_automerge`): it would land whatever the pull request's author
pushes next.

## Request

```jsonc
{
  "enabled": true,
  "expected_tips": {          // optional
    "R11": "3f9c2a...",       // full commit ids
    "R12": "8d01be..."
  }
}
```

### `expected_tips`: pinned auto-merge

Without it, auto-merge lands whatever each review holds when the stack
becomes eligible, including commits pushed after the user turned it on.
With it, auto-merge is pinned to the tips the client showed:

- The map is review id to the latest patchset's `tip_sha`, the same form
  the land routes take (see [land.md](land.md#expected_tips)): a full
  lowercase commit id, never matched by prefix.
- It must name every open review of the stack at its current tip. If one
  moved, or is not named, the request is refused with `409 stale_tip`
  (details `review_id`, `tip`, `expected_tip` when it was named,
  `required_action`) and the flag is left as it was. Entries for other
  reviews are ignored.
- The automerge land sends the pin as its `expected_tips`, so the server
  compares it under the repo's write lock and never merges a tip the pin
  does not name.
- A push that moves a named review to another tip, or adds an open review
  to the stack, turns auto-merge off and records why (see `disarmed`
  below). So does a land or rebase that restacks a named review onto a new
  tip, since the pinned tips can then never land. Should the server miss
  such a change, the automerge land refuses `stale_tip` and turns the flag
  off then (`cause: "land_refused"`).
- Turning auto-merge on again, with or without a pin, or off, clears the
  recorded reason.

`expected_tips` is ignored when `enabled` is false. Without it the flag
behaves as it always has.

## Response

```jsonc
{ "enabled": true, "branch": "add-billing", "expected_tips": { "R11": "3f9c2a...", "R12": "8d01be..." } }
```

`expected_tips` is absent when the flag is not pinned. Every change is
also published to the stack's live-update topics as `automerge.changed`
with `review_id`, `branch`, `enabled`, `expected_tips` when pinned, and
`disarmed` when the server turned it off.

## Reading the state

The branch manifest (`GET .../branches/{branch}/manifest`, see
[branches.md](branches.md)) carries it as `automerge_state`, beside the
bare `automerge` flag older clients read, and `GET .../reviews/{id}`
carries it as `automerge` on an open review:

```jsonc
{
  "enabled": false,
  "expected_tips": { "R11": "3f9c2a..." },  // only while enabled and pinned
  "disarmed": {                            // only after the server turned a pinned flag off
    "code": "tip_moved",                   // or "review_added"
    "review_id": "R12",
    "expected_tip": "8d01be...",           // absent for review_added
    "tip": "c47e90...",                    // the tip that turned it off
    "cause": "push",                       // "push", "land", "restack", ..., or "land_refused"
    "message": "R12 moved from 8d01be... to c47e90... after auto-merge was turned on",
    "at": "2026-11-01T20:14:03Z"
  }
}
```

Both responses' ETags change with it.

## Errors

| code                 | status | when |
|----------------------|--------|------|
| `bad_request`        | 400    | The body is not JSON, or an `expected_tips` key is not `R<n>` or a value is not a full lowercase commit id. |
| `not_author_or_owner`| 403    | The caller is neither the review's author nor a repo owner. |
| `unknown_review_id`  | 404    | No such review. |
| `lane_automerge`     | 409    | The review is on a contributor's lane. |
| `pr_automerge`       | 409    | The review is a pull request's (`gh-pr/<n>`); it merges through Merge PR. |
| `stale_tip`          | 409    | `expected_tips` does not match the stack's open reviews and their tips. |
| `automerge_disabled` | 503    | The server has no auto-merge store. |
