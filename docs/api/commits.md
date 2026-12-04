# POST /api/v1/repos/{ns}/{name}/commits

A commit built on the server from file contents, with no clone. `gs repo
commit` sends it. Needs write access to the repo and the same bearer
token as every other API call.

The server builds the commit on `base`, the commit the files were read
from, never on whatever `branch` holds when the request arrives. Then it
records the commit exactly as a `gs push` of it would: the same gates, the
same manifest, the same patchset and its classification, one metered sync
operation, the same live updates and GitHub mirror push.

- A `branch` that does not exist is created at the new commit.
- An existing `branch` must still be at `base`, or the commit is refused
  with `branch_moved`.
- On a branch with a stack of reviews, the commit extends the top review
  as a new patchset (`fast_forward`), or, with `new_review`, opens a new
  review on top. When the branch has commits above its top review, the
  commit joins them outside any review, as `gs commit` there would.
- On a branch with no stack, `new_review` opens its first review; without
  it the branch just moves.
- A `base` that is the tip of a review below the top of the stack is
  refused with `mid_stack`. Edit those from a clone.

## Request

```jsonc
{
  "branch": "fix-login",
  "base": "3f9c2a...",              // full 40-character commit id
  "message": "auth: reject empty passwords\n\nWhy.",
  "new_review": true,               // optional, default false
  "title": "auth: reject empty passwords", // optional; default: the message's first line
  "files": [
    { "path": "src/auth/login.go", "content": "package auth\n..." },
    { "path": "assets/logo.png", "content": "iVBORw0KGgo...", "encoding": "base64" },
    { "path": "src/auth/old.go", "delete": true }
  ]
}
```

| Field | Rules |
|---|---|
| `branch` | A branch name GitStack accepts (no leading dash, no `..`, not the repo's default branch, not under `gitstack/ci/`, not GitHub-managed in `.gitstack/policy.toml`). |
| `base` | A full commit id in the repo. |
| `message` | Required, at most 64 KiB. |
| `files` | 1 to 1000 entries. `path` is relative to the repo root: no leading `/`, no `.`, `..` or `.git` segment, no backslash, no control character, valid UTF-8. Each path appears once. |
| `content` | The file's new bytes: text when `encoding` is `utf-8` (the default), base64 when it is `base64`. Required unless `delete`. |
| `delete` | Deletes the file. It must exist at `base`. Takes no `content`. |

The new objects are written into a quarantine, as a pushed pack is, and
reach the repo only once every check passed. They are checked the way
`receive.fsckObjects` checks a push (`index-pack --strict` with the same
rules), so content a clone must not receive, such as a `.gitmodules` with
an option-shaped url, is refused as `invalid_objects`. A refused commit
leaves nothing in the repo. The server builds at most four commits at a
time, and at most two for one account; past that it answers
`commit_busy` with `Retry-After`. The request body must arrive within 60
seconds, or the commit is refused with `request_timeout`.

A file that already matches `base` is skipped. A modified file keeps its
mode (an executable stays executable); a new file is a regular file
(`100644`). Symlinks and submodules cannot be written or deleted here. The
whole body is capped at 32 MiB, and the decoded content at the repo's
per-push cap.

The commit's author and committer are the signed-in user: their display
name (or handle), with `<id>+<login>@users.noreply.github.com` when they
sign in with GitHub, else `<handle>@users.noreply.gitstack.sh`.

## Response

`200`:

```jsonc
{
  "commit": "8d1e4b...",
  "branch": "fix-login",
  "base": "3f9c2a...",
  "created_branch": true,
  "review": {                        // null when the commit is in no review
    "review_id": "R12",
    "patchset": 1,
    "kind": "initial",               // or fast_forward, ...
    "created": true,
    "url": "https://gitstack.sh/acme/web/reviews/R12"
  },
  "warning": "..."                   // only when recording failed, see below
}
```

`warning` is set, and `review` is null, when the commit is on the branch
but recording it on its review failed, as a push whose post-receive fails.
The branch has moved either way; pushing the branch from a clone
(`gs sync`, then `gs push`) records it.

Refusals use the standard error envelope. Their codes are listed under
"Commits without a clone" in [error-codes.md](error-codes.md).
