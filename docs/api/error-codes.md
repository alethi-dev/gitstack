# Error codes reference

Every error response from the `gs` API uses this envelope:

```jsonc
{
  "error": {
    "code": "<snake_case stable identifier>",
    "message": "<human-readable, not parsed by clients>",
    "details": { /* optional, populated when actionable */ },
    "request_id": "<5xx only: the X-Request-Id of the failed request>"
  }
}
```

Clients switch on `code`. `message` is for humans. `details` is
populated only when the handler has structured context the UI can
react to. `request_id` appears on 5xx responses only; it is the same
value as the `X-Request-Id` response header every request carries, and
the key to that request's server log lines.

Source of truth: `writeErr` / `writeErrDetails` call sites in
`internal/nodes/httpserver/server/*.go` and `internal/uiserver/*.go`.

## Pre-receive (git-push) carve-out

Errors emitted by the pre-receive hook travel out via `git push`'s
stderr as `remote:`-prefixed lines, not via the JSON envelope. They're
listed here for completeness but marked `transport: git-push`.

| code                       | transport | when it fires                                                                                                          |
|----------------------------|-----------|------------------------------------------------------------------------------------------------------------------------|
| `manifest_moved`           | git-push  | Concurrent push raced our manifest update. Message: "manifest moved (concurrent push from another client); run 'gs sync' and retry". |
| `process_review_push`      | git-push  | Per-review validation rejected the push (ancestry, branch_tip mismatch, a merge commit in a review, etc.). Message comes from `ProcessReviewPush`. |
| `vouch_required`           | git-push  | A lane push to a repo whose `[vouch]` policy requires a vouch for lanes, from an account its trust list does not vouch for. Message: "<repo> takes lane stacks only from vouched contributors.", then a line naming the entry a maintainer can add and, with `request` set, where to ask. |
| `vouch_denounced`          | git-push  | A lane push from an account the repo's trust list (or a `denounce_from` repo's) denounces. Message: "the maintainers of <repo> denounced you in <file or repo>". |
| `vouch_unavailable`        | git-push  | The repo's policy or trust list could not be read (or the list is over 1 MiB); the gate fails closed. Message ends "retry in a moment". |
| `repo_archived`            | git-push  | A push to an archived repo, from anyone. The first line starts `gs-repo-archived:`, the tag gs reads; the transport refuses `git-receive-pack` at `info/refs` with the same line. |
| `forbidden`                | git-push  | A signed-in reader of a private repo (where there are no lanes) pushes. The transport refuses `git-receive-pack` at `info/refs`, and at the RPC, with a 403 and a plain-text body git prints as `remote:` lines: "error: you have read access to <repo>, but pushing to it needs write access." and "Ask an owner of <repo> for write access." Anonymous and bad-token pushes still get 401 with a Basic challenge. |
| `unrelated_history`        | git-push  | A push to a repo that took over a renamed repo's name moves a branch to history unrelated to the repo's (a clone of the renamed repo still pointed at its old name). The message names where the renamed repo went and the `gs remote set-url` that points the clone there. An owner turns the check off with `PATCH {unrelated_history_check: false}` or the settings page. |
| `token_scope`              | git-push  | A push made with a scoped token (`gst_`) updates a ref the token may not: a branch none of its patterns match, the base branch, a tag, a lane or any other `refs/gitstack/*` ref; or its manifest resolves review threads, or names a review whose record has no branch; or the token was revoked, does not reach the repo, or may only read. The first line starts `gs-token-scope:`, the tag gs reads, as in "gs-token-scope: this token may push only sync-upstream on alice/dotfiles, not main (the base branch, which changes only through a land)". The transport refuses `git-receive-pack` for a token that may only read with a 403 and the same tag: "gs-token-scope: this token may only read <repo>; it cannot push." A revoked or unknown scoped token gets a 403 on any git request, fetch included: "gs-token-scope: this token is not valid: it was revoked, or it does not exist". |
| `token_expired`            | git-push  | A fetch or push with a scoped token past its expiry. The transport refuses it with a 403 (not a 401, which git's credential helpers would read as a bad password) and a plain-text body git prints as a `remote:` line: "gs-token-scope: this token expired on YYYY-MM-DD; make a new one". Pre-receive refuses a token that expired during the push with the same tag. |
| `review_storage_unavailable` | git-push | A manifest push to a repo whose review data the server cannot reach (Postgres not answering, or a review data setting in error). Message: "review storage is unavailable, try again". Plain branch pushes are not affected. An API commit gets it as a 503. |

---

## HTTP envelope codes

Grouped by domain. HTTP status is given; many codes overload e.g. 400
across multiple handlers — the row says *when* the code fires.

### Auth & perm

| code            | status | when                                                                       | details                |
|-----------------|--------|----------------------------------------------------------------------------|------------------------|
| `unauthorized`  | 401    | Missing or invalid bearer token / basic auth.                              | —                      |
| `forbidden`     | 403    | Authenticated reader lacking write or admin permission for the repo / op. Callers who cannot read a private repo get `not_found` instead, so 403 always implies the repo exists. | —                      |
| `checks_override_forbidden` | 403 | A non-owner attempted to bypass required checks while landing or merging a pull request (`skip_checks`). | — |
| `agent_own_review` | 403 | An agent token gave an LGTM (a verdict, an `lgtm_given` op or a stack approval) on a review its own account wrote, as the approval policy counts authors. The account's person may approve it with their own token. | `review_id`, `required_action` |
| `person_lgtm` | 403 | An agent token tried to give or withdraw an LGTM while its account has an active LGTM given with a person's token, which it would replace or take back. The person may change it with their own token. | `review_id`, `required_action` |
| `agent_cannot_skip_checks` | 403 | An agent token asked to bypass required checks (`skip_checks`) under a base-branch `policy.star` that sets `AGENTS_BYPASS = False`. Its person may, with their own token. | `review_id`, `required_action` |
| `owner_required` | 403 | A non-owner asked a GitHub pull to accept changes to owner-controlled `.gitstack` files (`accept_owner_files`). | — |
| `owners_approval_required` | 403 | Non-owner attempted to LGTM a review that changes an owner-controlled file (`.gitstack/policy.toml` or `.gitstack/policy.star`). | —                      |

### Client version

| code              | status | when                                                                       | details |
|-------------------|--------|----------------------------------------------------------------------------|---------|
| `client_upgrade_required` | 426    | The request's `X-GS-Client-Version` is below the server's floor on gs: the higher of the floor built into the server (`MinClient` in `internal/buildinfo/release.go`) and `GITSTACK_MIN_CLIENT_VERSION`, which can raise it but never lower it. Only gs sends that header, so only gs is refused: a request without it (the web UI, curl, other API clients) is served, and a `dev` build is never refused. Every `/api/v1` response carries `X-GS-Server-Version` and `X-GS-Min-Client-Version`. Git smart-HTTP is never refused this way. gs reads the status and headers only. Older servers answered `client_outdated`. | `min`: the floor |

gs has its own floor on the server. It is not an API response, but gs
reports it with a code of its own under `--json`:

| code | when |
|---|---|
| `server_upgrade_required` | The server runs a version below the oldest this gs works with (`MinServer` in `internal/buildinfo/release.go`). gs asks the server's public `/api/v1/health` for its version at most once an hour, and again before refusing, and refuses before the command writes anything. A `dev` server is never refused. The fix is the server admin's, so the error carries no hint. |

### Validation

| code                    | status | when                                                                                  | details |
|-------------------------|--------|---------------------------------------------------------------------------------------|---------|
| `bad_request`           | 400    | Malformed JSON, missing required field, or generic shape violation.                   | —       |
| `invalid_review`        | 400    | `review_id` does not match `^R[0-9]+$`.                                               | —       |
| `invalid_ulid`          | 400    | A ULID-shaped path/query param does not parse.                                        | —       |
| `invalid_ref`           | 400    | A git ref string is malformed.                                                        | —       |
| `invalid_name`          | 400    | A repo namespace / name is malformed.                                                 | —       |
| `invalid_branch`        | 400    | Branch name fails the SSE/branch-param regex.                                         | —       |
| `invalid_cursor`        | 400    | The review list's `cursor` does not parse, or was issued for other filters (`status`, `branch`, `author`, `reviewer`). Start the walk again without it (`docs/api/reviews.md`). | —       |
| `invalid_op_envelope`   | 400    | A submit-bundle op fails ULID/timestamp validation in `reviewop.ApplyServerOverrides`. | —       |
| `invalid_text`          | 400    | A comment, reply, edit, resolve or other op, a stack description, or a review's title, abandon reason or reviewer holds a NUL character, which review data cannot store. The message names the field, e.g. "body cannot contain a NUL character" (submit prefixes the op's index). Invalid UTF-8 in a JSON request is decoded as U+FFFD and stored so; a web form's invalid UTF-8 description is refused with the same wording. | —       |
| `bad_role`              | 400    | Collaborator role is not `read` or `write`.                                           | —       |
| `invalid_repos_disposition` | 400 | Admin user delete's `?repos=` param is neither absent nor `delete`.                  | —       |

### Not found

| code                  | status | when                                                                       | details |
|-----------------------|--------|----------------------------------------------------------------------------|---------|
| `not_found`           | 404    | Authenticated caller names a repo that does not exist or that they cannot read; the two cases are deliberately indistinguishable, so 404 is not proof the name is free. Anonymous callers get `unauthorized` for both. | —       |
| `repo_not_found`      | 404    | Repo dir-resolution failed on a handler path.                              | —       |
| `branch_not_found`    | 404    | Branch ref absent on the server.                                           | —       |
| `unknown_review_id`   | 404    | `reviewstore.LoadReview` returned `ErrNotFound`.                           | —       |
| `unknown_reviewer`    | 404    | A reviewer edit or candidates `group=` names no user and no group the review's policy defines. | `{reviewer}` |
| `reviewers_policy`    | 403    | A review-scope reviewer removal by the review's author when its policy.star returns `reviewers()`; only a repo admin may. | `{reviewer}` |
| `github_reviewer`     | 409    | A review-scope removal of a reviewer GitHub requested on the mirrored pull request. | `{reviewer}` |
| `review_not_open`     | 409    | A reviewer edit on a review that landed or was abandoned.                  | —       |
| `unknown_namespace`   | 400    | `POST /repos` namespace does not match any user.                           | —       |
| `unknown_user`        | 400    | Collaborator add references a non-existent ULID.                           | —       |
| `unknown_patchset`    | 404    | Explicit `?view_patchset=<n>` (or a review's `/commits` or `/patch` `?patchset=<n>`) is set but there is no such patchset. | —       |
| `unknown_comment`     | 404    | Comment edit/delete targets an id not on the actor's ref.                  | —       |
| `unknown_thread`      | 404    | Thread resolve/unresolve targets an id not in projection.                  | —       |

### Repo content reads

The reads that work without a clone: `/tree`, `/blob`, `/search`,
`/symbols`, `/references`, `/log` and `/compare` under
`/api/v1/repos/{ns}/{name}`.

A rev is a branch or tag name (`main`, `user/feature` sent as
`user%2Ffeature` in a path, `v1.2.0`, `refs/heads/main`), `HEAD`, a
full commit id, or one abbreviated to at least 4 hex digits, optionally
followed by `~N` (the Nth first-parent ancestor) and `^N` (the Nth
parent) steps that walk at most 1000 commits in all, as in `main~2` or
`3fff9bf^2`. Other git revision syntax, such as `^{...}`, `:/text`,
`<rev>:<path>`, `@{...}` and ranges, is refused with `invalid_ref`, here
and on a commit's `/commit/{sha}/diff`.

| code               | status | when                                                                                         | details |
|--------------------|--------|----------------------------------------------------------------------------------------------|---------|
| `unknown_rev`      | 404    | A rev (or either side of a compare) names no commit.                                         |         |
| `invalid_ref`      | 400    | A rev (or either side of a compare) is not one of the forms above, or is longer than 256 bytes. |         |
| `invalid_path`     | 400    | A path is absolute, has a `.` or `..` segment, a backslash or a control byte, or is too long. |         |
| `path_not_found`   | 404    | `/tree` or `/blob`: nothing at that path in the commit.                                      |         |
| `not_a_tree`       | 400    | `/tree` named a file.                                                                        |         |
| `not_a_blob`       | 400    | `/blob` named a folder.                                                                      |         |
| `blob_too_large`   | 413    | `/blob`: the file is over the size the server will return.                                   |         |
| `bad_request`      | 400    | A required parameter is missing (`q`, `name`) or a `limit` or `line` is not a positive number. |         |
| `invalid_query`    | 400    | `/search`, `/symbols`, `/references`: the engine refused the query (a bad regex or path glob, an over-long pattern). The message says why. |         |
| `search_busy`      | 503    | The search engine is running its maximum of concurrent searches. `Retry-After` is set.       |         |
| `invalid_compare`  | 400    | The `/compare` spec is not `<base>...<head>` or `<base>..<head>`.                            |         |
| `no_merge_base`    | 400    | `/compare/<base>...<head>`: the two share no history. Compare them with two dots instead.    |         |
| `file_not_in_diff` | 404    | `/compare?path=` (or a commit diff's `file`) names a file the diff does not change.          |         |

### Review content reads

`GET .../reviews/{id}/commits` and `GET .../reviews/{id}/patch` (shape in
[review-content.md](review-content.md)). Besides `invalid_review`,
`bad_request` (a `patchset` or `limit` that is not a positive number),
`unknown_review_id` and `unknown_patchset`:

| code             | status | when                                                                                   | details |
|------------------|--------|----------------------------------------------------------------------------------------|---------|
| `invalid_cursor` | 400    | `/patch?cursor=` is not a cursor `/patch` returned.                                    |         |
| `cursor_stale`   | 409    | `/patch?cursor=` came from another diff of the review (it got a new patchset while the client paged the latest). Start again without a cursor, or name the patchset. |         |

### Commits without a clone

`POST /api/v1/repos/{ns}/{name}/commits` (shape in [commits.md](commits.md)).
Besides the generic `bad_request` (missing field, bad JSON, bad base64,
an unknown `encoding`, over 1000 files) and `forbidden` (a reader):

| code                  | status | when                                                                                                   | details |
|-----------------------|--------|--------------------------------------------------------------------------------------------------------|---------|
| `invalid_path`        | 400    | A file path is empty, absolute, not clean, has a `.`, `..` or `.git` segment, a backslash or a control character, or is named twice. | `{path}` |
| `invalid_base`        | 400    | `base` is not a full commit id.                                                                        |         |
| `invalid_branch`      | 400    | `branch` is not a name GitStack accepts.                                                               |         |
| `invalid_push`        | 400    | The push the commit makes is refused by its shape, such as a branch under `gitstack/ci/`.             |         |
| `unknown_base`        | 404    | `base` names no commit in the repo.                                                                    |         |
| `path_not_found`      | 404    | A delete names a file `base` does not have.                                                            | `{path}` |
| `path_is_folder`      | 422    | A path is a folder at `base`.                                                                          | `{path}` |
| `path_conflict`       | 422    | A path sits under a file, at `base` or in the same request.                                            | `{path}` |
| `unsupported_file`    | 422    | A path is a symlink or submodule at `base`.                                                            | `{path}` |
| `no_change`           | 422    | Every file already matches `base`.                                                                     |         |
| `invalid_objects`     | 422    | The new objects fail the checks a push gets (`receive.fsckObjects`), such as a `.gitmodules` with an option-shaped url or a path that escapes the work tree. The message names the problem. |         |
| `branch_moved`        | 409    | `branch` exists and is no longer at `base` (or moved while the commit was written). Fetch the files again and redo the edit. | `{branch, branch_tip, base}` |
| `mid_stack`           | 409    | `base` is the tip of a review below the top of the branch's stack. Edit it from a clone.               | `{branch, branch_tip, base, review_id}` |
| `base_branch`         | 409    | `branch` is the repo's default branch, which only lands change.                                        |         |
| `github_managed`      | 409    | `branch` is GitHub-managed in `.gitstack/policy.toml`.                                                 |         |
| `bad_base`            | 409    | `new_review` on a branch that cannot hold a new stack, such as one other stacks land into. The message says why. |         |
| `push_in_flight`      | 409    | A push to the branch is still being recorded. Retry in a moment.                                       |         |
| `manifest_moved`      | 409    | The branch's stack changed concurrently. Retry.                                                        |         |
| `push_rejected`       | 409    | The push's stack failed the checks a pushed manifest gets (for example, it would drop an open review the server's stack still lists). The message says why. |         |
| `plan_readonly`       | 403    | The namespace is over its plan limits and read-only.                                                   |         |
| `sync_quota_exceeded` | 403    | The namespace has used its monthly sync-operation allowance.                                           |         |
| `commit_too_large`    | 413    | The body is over 32 MiB, or the files are over the per-push cap.                                       |         |
| `repo_over_size_cap`  | 413    | The repo is at or over its size cap.                                                                   |         |
| `storage_readonly`    | 503    | The server's data volume is low on space. `Retry-After` is set.                                        |         |
| `commit_busy`         | 503    | The server is building its maximum of concurrent commits (four), or the caller's share of them (two). `Retry-After` is set. |         |
| `request_timeout`     | 408    | The request body did not arrive within 60 seconds.                                                     |         |

### Conflict / domain rules

| code                          | status | when                                                                                            | details |
|-------------------------------|--------|-------------------------------------------------------------------------------------------------|---------|
| `not_open`                    | 409    | Action requires `status=open` (land, abandon, lgtm) but review is landed / abandoned.           | —       |
| `dependency_not_landed`       | 409    | Land called on a review that is not bottom-of-stack.                                            | `{review_id, position_in_stack}` |
| `not_in_stack`                | 409    | Land called on an open review that the branch manifest does not list (a stray left by an earlier push, or a carve whose push never landed). | `{review_id}` |
| `stale_tip`                   | 409    | Land called with `expected_tips` ([land.md](land.md)), and a review the land would merge is at another tip than the one named, or is not named. Nothing landed. The message names the review; reload the stack and land again. A pull request merge (`POST .../pr/merge`) answers it when the pull request's head is no longer the review tip GitStack judged, before or at GitHub's merge; nothing merged. | `{review_id, tip, expected_tip?, required_action}` |
| `eject_fork_pr`               | 409    | Eject (`POST .../reviews/{id}/eject`) on a PR-synced review whose pull request comes from a fork (its head repo is not the linked GitHub repo, or GitHub no longer names one). Ejecting it would push the fork's code to GitHub as a branch of this repo, where its workflows run with the repo's secrets. Nothing changed. | — |
| `behind_base_branch`          | 409    | Land called on a review with no patchsets.                                                      | —       |
| `behind_base`                 | 409    | Land refused: the base branch moved after the stack was pushed, and replaying a landing review onto it (squash or rebase) hits a textual conflict. Nothing landed. Rebase the stack locally (`gs sync`), resolve, push, and land again. A base that moved without a conflict is not refused: the land replays onto it. | `{review_id, required_action, conflicting_files}` |
| `foreign_base`                | 409    | Land refused: a landing review's latest patchset records a base with commits that are neither on the base branch nor under the review below it, so those commits are in no review and would land with it. Nothing landed. Run `gs review rebase --stack --onto <base>` (it replays only the reviews' own commits), then `gs sync`. | `{review_id, base_sha, base_branch}` |
| `records_behind`              | 409    | Land refused: a landing review's latest recorded tip is not the tip the branch's manifest names (a push not recorded yet). Nothing landed. Push again. | `{review_id, recorded_tip, manifest_tip}` |
| `records_ahead`               | 409    | Land refused: the branch's manifest names one of a landing review's earlier patchsets, so the server moved the review past it and the manifest was never brought along (a `gs review rebase --stack` that stopped part way). Nothing landed. Run `gs review rebase --stack --onto <base>` again to finish it, or `gs sync`. | `{review_id, recorded_tip, manifest_tip}` |
| `merge_kind_removed`          | 400    | A land (`merge_kind`), review create (`merge_kind`) or split (`new_merge_kind`) asked for `merge`, or a PR merge (`POST .../pr/merge`) asked for `merge_method` `merge`. History on every base branch is linear, so a land makes a squash commit or rebases the review's commits on top; use `squash` or `rebase`. A review stored with `merge` by an older server lands as squash. Any other unknown kind is `bad_request`. | —       |
| `no_lgtm`                     | 409    | Land refused: the review has fewer active LGTMs from writers/owners other than its author than the repo's approval policy requires (an `lgtms(n)` in `.gitstack/policy.star`; without the file a review needs none, so a repo without one never sees this code). An unmet `lgtms`, `any_of` or `all_of` is `no_lgtm` (an `lgtms(..., by = OWNERS)` is `owners_approval_required`, a `reviewers()` is `reviewers_pending`): the message is the judge's phrase ("needs an LGTM (humans)", "needs 1 more LGTM (1 of 2, review engine)"), every unmet requirement joined by "; ", `lgtm_rule` is the requirement's label, and `requirement` renders it as the script would write it. | `{review_id, required_action, lgtms, lgtms_needed, owner_lgtm_needed, waiting_on?, lgtm_rule?, requirement?, warnings?}` |
| `reviewers_pending`           | 409    | Land refused: the review's `.gitstack/policy.star` asks for `reviewers()` and a requested reviewer who can approve (a writer or owner other than the author) has no active LGTM, or a requested group has no LGTM from a member. `waiting_on` names them (handles, group names); `can_remove_reviewers` says the caller may remove them, which under `reviewers()` only a repo admin may. | `{review_id, required_action, lgtms, lgtms_needed, owner_lgtm_needed, waiting_on, can_remove_reviewers}` |
| `merge_in_review`             | 409    | Land, or a server rebase (`gs review rebase`), refused: a review's commits past the base branch and the review below hold a merge commit. A land replays a review's commits one by one and git leaves a merge out and replays the commits it brought in, which the review's diff never showed, so such a review never lands or rebases. Nothing changed. Rebuild the review without merges and push it again (a push with a merge in a review is refused too). A land's restack of a review above flags such a review `needs_rebase` instead. Creating a review from the web (over a compared branch, or the commits above a stack) refuses commits with a merge the same way, before the review exists, with `{merge_sha}`. | `{review_id, merge_sha}` |
| `policy_unavailable`          | —      | Not a land error: a `land_blocked_by` code (capabilities) only. The review page could not read the landing policy (a git failure, or what the review changes when `.gitstack/policy.star` needs it), so it shows the land blocked instead of guessing the default rules; the dashboard, stacks page, and repo home show such reviews as not approved. The land itself re-reads the policy and fails closed (`landing_policy`, 500). | `land_approval.summary`: "can't read the landing policy, try again" |
| `policy_invalid`              | 409    | Land refused: the landing policy on the base branch is invalid: `.gitstack/policy.toml` (TOML error, unknown key, a retired key such as `[approvals] min_lgtms`, `cla`, `[checks]` or `[ci]`, whose message names the `policy.star` spelling), a `.gitstack/checks.toml` (retired), or a `.gitstack/policy.star` that does not compile (`.gitstack/policy.star:<line>:<col>: <error>`), fails on the landing review (a runtime error, an exhausted step budget, a diff over its 1 MiB cap, a bad return value, running out of memory or time), or asks for two different `signed()` files across the landing reviews. The message names the file and the error, and `required_action` names the file to fix. Under an invalid `policy.toml` repo owners and site admins still land, under the default rules; under a failing `policy.star` only their land that changes `.gitstack/policy.star` (not from a lane or a pull request's review) does. `POST .../prune-merged` returns it too (no details): its `[prune]` keep list can't be read, so nothing is pruned. | `{review_id, required_action, policy_error}` |
| `policy_blocked`              | 409    | Land refused: the repo's `.gitstack/policy.star` returned `block(message)` for the review, or the review changes `policy.star` and its own new version fails on it. The message is the block's message ("this review's policy.star fails: <error>" for the latter), followed by anything else missing. Change the review so the policy no longer blocks it; don't work around it. A repo owner's bypass lands it anyway. Also a `land_blocked_by` code, with the message in `land_approval.summary`. | `{review_id, required_action, lgtms, lgtms_needed, owner_lgtm_needed, requirement?, warnings?}` |
| `base_github_managed`         | 409    | The stack lands into a branch `.gitstack/policy.toml` marks `[mirror] github_managed`. GitHub owns that branch; open a PR into it on GitHub. Returned by a land, and as the stack-base refusal of `gs review create --base`, a push naming that base, and `gs review rebase --stack --onto`. | `{base_branch}` (land only) |
| `github_managed`              | 400    | `POST .../mirror/retry` refused: `force` names a GitHub-managed branch. Remove it from `[mirror] github_managed` first. | `{branches}` |
| `github_unreadable`           | 502    | `POST .../mirror/retry`: GitHub's branches could not be read, so nothing was pushed. Transient; retry. | |
| `github_credentials`          | 502    | `POST .../mirror/retry`: no credentials for the mirror (the GitHub App's access may be suspended or revoked). Nothing was pushed. | |
| `checks_missing`              | 409    | Required checks have not reported for the exact batch-boundary tip.                              | `{review_id, checks, required_action}` |
| `checks_pending`              | 409    | Required checks for the exact batch-boundary tip are still running.                              | `{review_id, checks, required_action}` |
| `checks_failed`               | 409    | One or more required checks for the exact batch-boundary tip failed.                              | `{review_id, checks, required_action}` |
| `actions_forbidden`           | 409    | `POST .../checks/cancel` ([checks.md](checks.md#cancel-checks)): the GitStack GitHub App lacks the Actions read and write permission on the mirror. Nothing was cancelled. | `{review_id, tip_sha, required_action, run_id?, cancelled?}` |
| `lane_ci_approval`            | 403    | `POST .../reviews/{id}/ci` on a contributor's lane by a caller who cannot write the repo: "a maintainer approves CI for a contributor's lane" ([checks.md](checks.md#approving-ci-for-a-contributors-lane)). | — |
| `ci_files_changed`            | 409    | `POST .../reviews/{id}/ci`: the lane's or pull request review's change touches files CI setup reads, and the body has no `confirm_ci_files`. Nothing was approved or run. | `{review_id, tip_sha, files: [{path, added, removed}], required_action}` |
| `tip_required`                | 400    | `POST .../reviews/{id}/ci` on a lane or a pull request's review: the body has no `tip_sha`, the tip the writer approves. Nothing was approved or run. | — |
| `tip_moved`                   | 409    | `POST .../reviews/{id}/ci` on a lane or a pull request's review: the review's latest tip is not the body's `tip_sha` (a new patchset arrived after the writer looked), or a new patchset arrived between the approval and the start of its CI. Nothing ran; approve the new tip. Also a writer's land of a lane whose required checks had not run ([land.md](land.md#errors)): a new patchset arrived between the land's check and the start of its CI. Nothing ran or landed; land again. | `{review_id, tip_sha, patchset}` for a stale `tip_sha`; `{review_id}` otherwise |
| `pr_ci`                       | 409    | `POST .../reviews/{id}/checks/run` on a pull request's review (`gh-pr/<n>`): it names no tip, so a CI service would build whatever head the pull request had by then. A writer approves CI on one tip with `POST .../reviews/{id}/ci` ([checks.md](checks.md#a-pull-requests-review)). Nothing ran. | — |
| `pr_automerge`                | 409    | `POST .../reviews/{id}/automerge` turning it on for a pull request's review: it would land whatever the pull request's author pushes next. The pull request merges through Merge PR. | — |
| `pr_land`                     | 409    | A land (by review, by stack, or by automerge) that would merge a pull request's review natively. The pull request merges through Merge PR (`POST .../reviews/{id}/pr/merge`). Nothing landed. | `{review_id}` |
| `ci_rerun_failed`             | 502    | `POST .../reviews/{id}/ci` on an approved lane tip: re-running its failed GitHub Actions runs failed. | `{review_id, tip_sha, error, rerun}` |
| `checks_cancel_failed`        | 502    | `POST .../checks/cancel`: GitHub or a CI integration's service refused or failed to list or cancel the runs. The runs listed in `cancelled` were stopped; the start is still recorded, so retry. | `{review_id, tip_sha, error, run_id?, cancelled?}` |
| `owners_approval_required`    | 409    | Land called on a review changing an owner-controlled file (`.gitstack/policy.toml`, `policy.star`), or one whose `policy.star` asks for `lgtms(..., by = OWNERS)`, without an LGTM from an owner other than its author, by a caller the approval policy gives no owner bypass. | `{review_id, required_action: "ask a repo owner to lgtm", lgtms, lgtms_needed, owner_lgtm_needed, lgtm_rule?}` |
| `no_patchsets`                | 409    | Split called on a review with no patchsets.                                                     | —       |
| `at_tip`                      | 400    | Split's `at_commit_sha` equals the latest patchset's tip.                                       | —       |
| `at_commit_not_in_slice`      | 400    | Split's `at_commit_sha` is not among the latest patchset's commit_shas.                         | —       |
| `different_branches`          | 400    | Merge-adjacent or reorder references reviews on different branches.                             | —       |
| `not_adjacent`                | 400    | Merge-adjacent reviews are not in stack-order positions (lower, lower+1).                       | —       |
| `invalid_reorder`             | 400    | Reorder body doesn't form a contiguous permutation of the branch's reviews.                     | —       |
| `op_id_collision`             | 409    | Submit attempted to reuse an op_id recently seen on the actor's ref.                            | —       |
| `ref_contention`              | 409    | CAS retries exhausted (concurrent writes to the same ref).                                      | —       |
| `already_exists`              | 409    | `POST /repos` against an existing namespace/name.                                               | —       |
| `conflict`                    | 409    | Generic conflict (currently: server-side rebase deferred).                                      | `{required_action}` when present |
| `owns_repos`                  | 409    | User delete refused while the handle's namespace still holds repos. Retry after moving/deleting them, or pass `?repos=delete` on the admin endpoint. | `{owned_repos}` |
| `sole_org_owner`              | 409    | User delete refused while the user is the only owner of an org that has other members. Make someone else an owner first. | `{orgs}` |
| `org_namespace_occupied`      | 409    | GitHub org import refused: the org login matches a namespace that still holds a deleted account's repos. | —       |

### LGTM domain

| code                              | status | when                                                                                  | details |
|-----------------------------------|--------|---------------------------------------------------------------------------------------|---------|
| `not_review_author`               | 403    | Only the review author may call `lgtms/request_re_review`.                            | —       |
| `not_author_or_admin`             | 403    | Abandon called by a non-author non-admin.                                             | —       |
| `addressee_no_active_lgtm`        | 400    | request_re_review specifies an addressee who never LGTM'd or withdrew their own LGTM (one a new patchset made outdated may be asked again). | `{addressee}` |
| `no_lgtm_to_withdraw`             | 400    | Withdraw called when the caller has no active LGTM on this review.                    | —       |
| `nothing_to_lgtm`                 | 409    | `reviews/{id}/lgtm_stack` called when the stack has no review the caller may LGTM (the capability `stack_lgtm_ids` is empty): each is their own, already has their LGTM, or needs an owner's. | —       |
| `lgtm_outdated`                   | 409    | An LGTM names a patchset that a later patchset replaced with new code (a `fast_forward` or `force_push` patchset, which resets LGTMs). The message names both patchsets. It refuses the whole submit bundle, comments and resolves sent with the LGTM included. | —       |
| `invalid_lgtm_op`                 | 400    | An `lgtm_given` or `lgtm_withdrawn` op is malformed, or a submit with a verdict names a `view_patchset` below 1 ("view_patchset must be 1 or more for a verdict"), or the review has no patchset to approve yet. | —       |

### Pull request reviews

`POST .../reviews/{id}/pr/review` approves or requests changes on the
pull request a PR-synced review mirrors, as a GitHub review by the caller
with their own GitHub token (never the app's).

GitHub approvals do not count toward the landing policy, so an approval is
also the caller's LGTM on the review's latest patchset when `can_lgtm`
allows one, and Request changes withdraws the caller's LGTM
(`can_withdraw_lgtm`). That LGTM must be on `commit_id`: when the latest
patchset ends elsewhere the approval is refused as `pr_head_moved` before
GitHub is asked. If GitHub took the review but the LGTM change then failed
(a push replaced the patchset in between, say), the answer is still 200
and carries `lgtm_error`, the reason.

| code                        | status | when                                                                                     | details |
|-----------------------------|--------|------------------------------------------------------------------------------------------|---------|
| `bad_request`               | 400    | `event` is not `APPROVE` or `REQUEST_CHANGES`, or the body is not JSON.                  | —       |
| `body_required`             | 400    | `REQUEST_CHANGES` with an empty `body`: GitHub needs a comment to request changes.       | —       |
| `pr_not_open`               | 409    | The pull request is closed or merged.                                                    | —       |
| `commit_required`           | 400    | An approval without `commit_id`, the pull request head the page showed.                  | —       |
| `pr_head_moved`             | 409    | `commit_id` is not the pull request's head as GitStack last saw it, or, for an approval that is also an LGTM, not the review's latest patchset tip. | `{head_sha}` |
| `pr_review_own_pr`          | 422    | The caller wrote the pull request (their GitHub login matches its author), or GitHub said so. | — |
| `pr_review_rejected`        | 422    | GitHub refused the review for another reason; the message is GitHub's.                  | —       |
| `github_user_auth_required` | 403    | The caller has no usable GitHub token (none stored, expired, or unreadable). Send them through `auth_url`, which returns to the review. | `{auth_url}` |
| `github_forbidden`          | 403    | GitHub answered 403 or 404: the caller's GitHub account cannot review pull requests in the repository. | — |
| `github_writeback`          | 502    | Any other failure talking to GitHub.                                                     | —       |

### GitHub create and import

`POST /api/v1/repos/create/github` (`gs repo create --github`, `gs init
--github`) and `POST /api/v1/repos/import/github` (`gs repo import
github`) link a GitStack repo to a GitHub repository. Both need the
caller's GitHub; an account that never connected GitHub (a passkey
signup) is asked to connect it.

| code                            | status | when                                                                                     | details |
|---------------------------------|--------|------------------------------------------------------------------------------------------|---------|
| `github_app_user_auth_required` | 403    | The caller has no usable GitHub authorization. Create: none to create with, or no GitHub account to default the owner to (this was a 400 `invalid_github_owner` before). Import into the caller's own namespace: an account that never connected GitHub (this was a 403 `github_owner_mismatch` before), or no authorization to confirm org membership with. The message says Connect for an account that never connected GitHub, else Reconnect. Send them through `auth_url`, which returns to their namespace. | `{auth_url}` |
| `github_app_install_required`   | 403    | The GitHub App is not installed on the repository. | `{install_url}` |
| `invalid_github_owner`          | 400    | Create: `github_owner` is not a GitHub account name, names another account than an org namespace's, or is empty for a connected account with no GitHub login. | — |
| `github_owner_mismatch`         | 403    | Import: GitHub does not confirm the caller is a member of the repository's organization, or the repository is not the org namespace's. | — |
| `org_membership_required`       | 403    | Import into an org already on GitStack that the caller is not a member of. Only an admin of the GitHub org joins on import; an org owner or admin on GitStack adds anyone else. | — |

### GitHub mirror of an existing repo

`POST /api/v1/repos/{ns}/{name}/mirror/github` (`gs repo mirror-github`,
the settings page's Mirror to GitHub) creates a GitHub repository for a repo
with no GitHub link, links it and pushes every branch. Body:
`{github_owner?, name?, visibility?}`. It needs repo admin (the repo's
owners, org owners and admins, site admins) and answers `{github_url,
github_mirror, pending_install, install_url?, pushing, managed, warnings?}`.
On a repo already linked to a GitHub repository the app could not reach
(`pending_install` was true), calling it again checks the caller's
installations again: it completes the link and starts the push, or answers
`pending_install` with `install_url` again.
Besides the create codes above (`github_app_user_auth_required`,
`invalid_github_owner`, `github_repo_create`, `create_import_overloaded`):

| code                          | status | when                                                                 | details |
|-------------------------------|--------|----------------------------------------------------------------------|---------|
| `github_link_exists`          | 409    | The repo already has a complete GitHub link (or got one while this request ran), or a pending one and the request names another owner or name. | `{owner, repo}` when known |
| `github_app_install_required` | 403    | The GitHub App is not installed on the owner's GitHub account. Nothing was created. | `{install_url}` |
| `github_repo_exists`          | 409    | GitHub already has a repository with that name. GitStack never links to or pushes over it. | — |
| `repo_too_large`              | 413    | The repo is over the per-repository size cap an import of it would get. | — |
| `invalid_github_repo`         | 400    | `name` is not a GitHub repository name.                              | — |
| `invalid_visibility`          | 400    | `visibility` is neither `private` nor `public`.                      | — |
| `github_installation_lookup`  | 502    | GitHub could not be asked which accounts the app is installed on.    | — |

### Repo changes (rename, archive)

`PATCH /api/v1/repos/{ns}/{name}` takes one change per request: `{visibility,
drop_lanes?}`, `{name}`, `{archived}`, `{unrelated_history_check: false}`
(turns off the check below on a repo that took over a renamed repo's name)
or `{first_review}` (the number a repo with no reviews gives its first;
`POST /api/v1/repos` takes it too). It needs repo admin (the repo's owners, org owners
and admins, site admins) and answers the admin repo envelope, under the new
name after a rename.

| code                   | status | when                                                                 | details |
|------------------------|--------|----------------------------------------------------------------------|---------|
| `one_change`           | 400    | The body sets more than one of the fields a PATCH changes.           | — |
| `missing_visibility`   | 400    | The body sets none of them.                                          | — |
| `invalid_name`         | 400    | `name` is not a repo name.                                           | — |
| `same_name`            | 400    | `name` is the repo's name already.                                   | — |
| `name_taken`           | 409    | A repo in the namespace has that name. An old name that only redirects does not count. | — |
| `github_link_unpinned` | 409    | The repo's GitHub link does not record the GitHub repository's id. `gs repo resync-github` records it. | `{hint}` |
| `repo_busy`            | 409    | A push to the repo has not finished; try again in a moment.          | — |
| `invalid_first_review` | 400    | `first_review` is not a number from 1 to 1000000000.               | — |
| `repo_has_reviews`     | 409    | `first_review` on a repo that has reviews already.                  | — |
| `unrelated_history_check_on` | 400 | `unrelated_history_check` is `true`: the check can only be turned off. | — |
| `repo_archived`        | 409    | A write to an archived repo: a push, a stack operation, a land, a comment, an issue, CI. Reads, clone and fetch work, and so do the repo's settings (unarchive, rename, visibility, delete, collaborators, blocks, removing the GitHub mirror). | `{hint}` |

### Comment & thread domain

| code                       | status | when                                                                                     | details |
|----------------------------|--------|------------------------------------------------------------------------------------------|---------|
| `invalid_thread_op`        | 400    | Thread op references a comment that is itself a reply.                                   | —       |
| `forbidden_thread`         | 403    | Thread resolve/unresolve attempted by neither thread author nor change author. (Surfaced as code `forbidden`.) | — |

### Scoped tokens

A scoped token (`gst_`, `POST /api/v1/tokens`) reaches one repo: it may read it and, with `push`, push the branches its patterns match and create, describe, retitle and abandon reviews on them. Outside that it is refused.

| code               | status | when                                                                                     | details |
|--------------------|--------|------------------------------------------------------------------------------------------|---------|
| `token_scope`      | 403    | A request a scoped token may not make: any route outside its repo's reads and the stack operations on its branches (land, LGTM, comments, settings, `/me`, `/devices`, the token routes, the event stream), a stack operation on a branch its patterns do not match or on the base branch, a review created into a base other than the default branch, or any write by a token that may only read. Message: "this token may read <repo> and push only <patterns> there; <why>" or "this token may only read <repo>; <why>". | |
| `token_expired`    | 401    | A request with a scoped token past its expiry. Message: "this token expired on YYYY-MM-DD; make a new one". A revoked or unknown token gets plain `unauthorized`. | |
| `not_scoped`       | 404    | `GET /api/v1/tokens/self` with any credential other than a scoped token. | |
| `invalid_repo`     | 400    | `POST /api/v1/tokens` with a `repo` that is not `namespace/name`. | |
| `invalid_scope`    | 400    | `POST /api/v1/tokens` with an unknown scope, an invalid branch pattern, `push` without a pattern, or a pattern without `push`. | |
| `invalid_name`     | 400    | `POST /api/v1/tokens` with no `name`, one over 100 characters, or one with a line break or another control character. | |
| `invalid_expiry`   | 400    | `POST /api/v1/tokens` with an `expires_in` that is neither days (`90d`) nor a Go duration (`36h`), or outside 1h to 365d. | |
| `tokens_disabled`  | 503    | `POST /api/v1/tokens` on a server built without the scoped token store. | |

`POST /api/v1/tokens` also answers `not_found` for a repo the caller cannot read and `forbidden` for one they cannot write; `DELETE /api/v1/tokens/{id}` answers `not_found` to anyone but the token's user, a site admin or an admin of its repo.

### Vouch

| code                       | status | when                                                                                     | details |
|----------------------------|--------|------------------------------------------------------------------------------------------|---------|
| `vouch_required`           | 403    | An account without write on a repo whose `[vouch]` policy requires a vouch for the surface (lanes through `AuthorizeStack`; issues once GitStack has them), and the trust list does not vouch for it. Message as the push's, on one line. | `entry` (the line that would let them in), `file`, `request_url` when set |
| `vouch_denounced`          | 403    | A comment, reply, LGTM, GitHub issue comment or lane stack change by an account the trust list denounces. | `source` (the file, or the `denounce_from` repo) |
| `vouch_unavailable`        | 503    | The repo's policy or trust list could not be read; the gate fails closed. Also `GET .../vouch` when the list is over 1 MiB. | — |
| `already_vouched`          | 409    | `POST .../vouch` with `action: "vouch"` for someone the list (or the caller's open vouch review) already vouches for. Nothing is opened. | — |
| `already_denounced`        | 409    | The same for `action: "denounce"`. | — |
| `not_listed`               | 409    | `action: "remove"` for someone with no entry. | — |
| `denounced_elsewhere`      | 409    | `POST .../vouch` with `action: "vouch"` for someone a `denounce_from` repo denounces: a vouch here would not lift it, so nothing is opened. | — |
| `user_not_found`           | 404    | `POST .../vouch` naming a handle no account has; name them as `platform:name` instead. | — |

### Overload / admission

| code                       | status | when                                                                                     | details |
|----------------------------|--------|------------------------------------------------------------------------------------------|---------|
| `create_import_overloaded` | 503    | Repo create or GitHub import shed by the bounded create/import admission pool. `Retry-After` header is set. | — |
| `server_overloaded`        | 503    | A discussion mutation (comment, reply, resolve, LGTM, submit bundle) hit the server-side deadline. `Retry-After` header is set. `details.saved` says whether the op was durably appended before the deadline; retry only when `saved` is false. | `{saved}` |
| `review_storage_unavailable` | 503  | Review data the request needs is in Postgres and Postgres cannot answer: unreachable, past its deadline, or a review data setting in error. Any handler's internal error that is this condition answers with this code instead of its own. `Retry-After` header is set. | — |

### Server-side

| code               | status | when                                                                  | details |
|--------------------|--------|-----------------------------------------------------------------------|---------|
| `internal_error`   | 500    | Unhandled internal failure surfaced as opaque to the client.          | —       |
| `load_review`      | 500    | `reviewstore.LoadReview` failed for a non-`ErrNotFound` reason.       | —       |
| `etag`             | 500    | ETag computation (`computeReviewETag`) failed.                        | —       |
| `manifest`         | 500    | Branch manifest read/parse failed inside the aggregate handler.       | —       |
| `walk_refs`        | 500    | `reviewread.WalkReviewRefs` failed.                                   | —       |
| `lgtm_state`       | 500    | `reviewread.LGTMState` failed.                                        | —       |
| `pr_author_lookup` | 500    | Land refused: reading the accounts to find a PR-synced review's author (whose LGTM does not count) failed. | `{review_id}` |
| `landing_policy`   | 500    | Reading the landing policy files from the base branch failed during land (an unreadable repo). | —       |
| `resolution_state` | 500    | `reviewread.ResolutionState` failed.                                  | —       |
| `rereview_state`   | 500    | `reviewread.ReReviewRequests` failed.                                 | —       |
| `read_manifest`    | 500    | Reading the manifest blob failed.                                     | —       |
| `parse_manifest`   | 500    | Parsing the manifest blob failed.                                     | —       |
| `manifest_inconsistent` | 500 | Manifest references a review_id with no meta ref.                    | —       |
| `commit_tree`      | 500    | `buildLandedCommit` git plumbing failed.                              | —       |
| `update_base`      | 500    | CAS update of base branch ref failed during land.                     | —       |
| `mark_landed`      | 500    | `reviewstore.Mutate` failed marking review landed.                    | —       |
| `store`            | 500    | `repos.Store` mutation failed.                                        | —       |
| `git_init`         | 500    | Creating the bare repo on disk failed.                                | —       |
| `hook_install`     | 500    | Writing the pre-/post-receive hook stubs failed.                      | —       |
| `fs_remove`        | 500    | Removing the on-disk repo failed during `DELETE /repos`.              | —       |
| `path`             | 500    | Resolving the repo path on disk failed.                               | —       |
| `sse_unsupported`  | 500    | ResponseWriter does not implement `http.Flusher`. (Sentinel only.)    | —       |
