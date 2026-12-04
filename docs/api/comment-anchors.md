# Comment anchors

Every `comment_created` op carries an `anchor` that says where the comment
sits. Clients post it through `POST
/api/v1/repos/{ns}/{name}/reviews/{review_id}/submit` (`gs review comment`
does). The review aggregate returns it unchanged on each comment, next to
a `display` that places the comment on the patchset being viewed.

## Shape

```jsonc
{
  "kind": "line",          // "review" | "file" | "line" | "range"
  "commit_sha": "3f9c2a...", // the commit whose file the lines count in
  "file": "src/auth/login.go",
  "start_line": 42,        // line: start_line == end_line
  "end_line": 42,          // range: end_line > start_line
  "side": "old"            // optional: "new" (the default) or "old"
}
```

- `review` anchors take nothing else.
- `file` anchors take `commit_sha` and `file`.
- `line` and `range` anchors take `commit_sha`, `file` and the lines.

The lines are lines of `file` in `commit_sha`'s tree.

## Sides

A line anchor sits on one side of the review's diff.

- **New side** (`side` absent or `"new"`): a line of the change.
  `commit_sha` is a commit of the review, usually the patchset tip the
  reviewer saw. Every anchor written before sides existed is a new-side
  anchor.
- **Old side** (`"old"`): a line of the diff's base, which is how a comment
  lands on a removed line. `commit_sha` is the base commit the diff was
  drawn against.

`side: "old"` is refused (`invalid_anchor`) on `review` and `file`
anchors, and on an anchor with a legacy `patchset` and no `commit_sha`.

An old-side anchor may leave `commit_sha` out. The server fills in the base
the review page draws the diff against by default: for the bottom review
of a stack, the merge-base of its tip with the base branch (or the
recorded base); above it, the current tip of the review below in the stack
as it stands now. For the latest patchset that is its `base_sha` once the
stack is restacked; for an earlier patchset, after the review below was
revised, it is not, so a client drawing an earlier patchset's diff from
`base_sha` sends that `commit_sha` itself. It uses the submit's
`view_patchset`, or the latest patchset. A client that knows only "removed
line N" of the diff it shows can post that.

## Display

`display` is where the comment sits on the viewed patchset:

```jsonc
{ "status": "active", "file": "src/auth/login.go", "start_line": 42, "end_line": 42, "side": "old" }
```

- `status` is `active` (the lines are where the anchor put them, shifted
  past changes above), `outdated` (the code under the anchor changed),
  `stale` (the file is gone) or `anchor_lost` (the anchor's commit cannot
  be read). Only `active` and `outdated` carry a file and lines.
- A new-side anchor is carried from its commit to the viewed patchset's
  tip.
- An old-side anchor is carried from its base to the viewed patchset's
  default diff base (the commit described under Sides), and `display.side`
  is `"old"`: its lines count on the
  left side of that diff. When the base did not move, the anchor stays
  `active` on the same line. When a rebase moved the base, the line shifts
  past changes above it, and turns `outdated` if the base changed the line
  itself.

The review page compares against other bases on request (an earlier
patchset, the base branch). Old-side line numbers count lines of the
default base only, so against another base the page lists old-side
threads with the outdated ones instead of on a line.
