# Repository endpoints

Reads about one repository, under `/api/v1/repos/{ns}/{name}`. Each takes
the same bearer token as every other API call (a public repo's reads also
answer anonymous callers where noted).

A caller who cannot read a private repo gets the same answer as for a repo
that does not exist: `401 unauthorized` when anonymous, `404 not_found`
when signed in. A `403 forbidden` means the caller can read the repo but
lacks the access the route needs. See [error-codes.md](error-codes.md).

## GET /api/v1/repos/{ns}/{name}

The repository's record. Anyone who can read the repo gets it, including
an anonymous caller on a public repo.

```jsonc
{
  "namespace": "alice",
  "name": "site",
  "qualified_name": "alice/site",
  "owner": { "ulid": "01J...", "handle": "alice", "name": "Alice", "avatar_url": "" },
  "created_at": "2026-05-19T00:00:00Z",
  "visibility": "public",          // "public" | "private"
  "default_branch": "main",

  // Repo admins only (the owner, owner collaborators, org owners and
  // admins, site admins). Absent, not null, for every other reader.
  "github_mirror": { /* the linked GitHub repo and mirror state, or null */ },
  "collaborators": [
    { "ulid": "01J...", "handle": "bob", "name": "Bob", "avatar_url": "", "role": "write" }
  ]
}
```

`PATCH` on the same path (change visibility) and `DELETE` stay admin only.
`PATCH` answers with the admin form.

The owner's and collaborators' `avatar_url` is empty here today.

## GET /api/v1/repos/{ns}/{name}/reviewer-candidates

The people a reviewer picker should offer on this repo. Needs write access,
the same access that requesting a reviewer
(`POST .../reviews/{id}/reviewers`) needs; a reader gets `403 forbidden`.

A candidate is someone whose LGTM the repo's approval policy counts: the
repo's owner, its owner collaborators, its write collaborators, and, on a
repo in an organization, every member of the organization (any org role:
membership grants write). So a reviewer picked from this list can meet
`min_lgtms` and, under `require_requested_reviewers`, is someone the land
waits on. Read collaborators who are not org members are not listed (their
LGTM never counts), nor are disabled accounts. Site admin is not an approver
grant, so a site admin without a grant or membership is not listed either.

The caller is included when they qualify. Hide them, and a review's
author, in the client: nobody's LGTM counts on their own review.

| Query | Meaning |
|---|---|
| `q` | Optional. Keeps candidates whose handle or display name starts with it, ignoring case. At most 100 characters. |

```jsonc
[
  { "ulid": "01J...", "handle": "alice", "name": "Alice", "avatar_url": "https://avatars.githubusercontent.com/u/1" },
  { "ulid": "01J...", "handle": "bob",   "name": "Bob",   "avatar_url": "" }
]
```

Sorted by handle; an empty list is `[]`. These four fields are all a
candidate carries: no email, no role. `avatar_url` is empty for an account
with no GitHub avatar. Request a candidate with
`POST .../reviews/{id}/reviewers` and `{"reviewer_ulid": "<ulid>"}`.

## GET /api/v1/repos/{ns}/{name}/vouch

The repo's trust list (`docs/operations/landing-policy.md`, `[vouch]`), for
anyone who can read the repo. It is read from the default branch whether or
not the policy has a `[vouch]` table; `enabled` says whether the gate is on.

| Query | Meaning |
|---|---|
| `user` | Optional. A GitStack handle (`alice`, `@alice`) or `platform:name`; adds `user`, that person's standing. |

```jsonc
{
  "enabled": true,
  "require": ["lanes"],
  "file": ".github/VOUCHED.td",          // where the next entry goes
  "exists": true,
  "request": "#1",
  "request_url": "https://gitstack.sh/acme/widget/issues/1",
  "platform": "gitstack",                // this server's accounts' platform name
  "invalid": "",                         // why [vouch] can't be used, when it can't
  "entries": [
    { "entry": "github:alice", "status": "vouched", "details": "first PR", "handle": "alice", "avatar_url": "..." },
    { "entry": "github:spammer", "status": "denounced", "details": "spam" },
    { "entry": "gitstack:fern", "status": "denounced", "details": "spam", "handle": "fern", "source": "acme/shared-trust" }
  ],
  "imports": [{ "repo": "acme/shared-trust", "path": "VOUCHED.td", "denounces": 3 }],
  "reviews": [{ "review": "R12", "url": "https://...", "title": "Vouch for @alice", "author": "wren", "vouches": ["@alice"] }],
  "user": { "user": "alice", "handle": "alice", "entry": "github:alice", "status": "vouched", "enabled": true,
            "details": "first PR", "file": ".github/VOUCHED.td", "file_exists": true, "require": ["lanes"] }
}
```

`entries` holds the list's own entries and the denounces it imports through
`denounce_from`, each of those with its `source`, sorted by name. Each open
vouch review says what it does: `turns_on` (with `require`) when it adds the
`[vouch]` table, and `vouches`, `denounces`, `removes`, naming an account
`@handle`.

In `user`, `status` is `vouched`, `denounced` or `unknown`; a denounce from a
`denounce_from` repo carries its `source`, an account with write is marked
`writer` (the gate never asks it), and `pending` names an open vouch review
that would vouch for them. A list over 1 MiB answers 503
`vouch_unavailable`.

## POST /api/v1/repos/{ns}/{name}/vouch

A writer vouches for, denounces or removes someone. Needs write.

```json
{ "user": "@alice", "action": "vouch", "reason": "fixed the parser", "automerge": true }
```

`action` is `vouch`, `denounce` or `remove`. `user` is a handle, written as
that account's entry (`github:<login>` when it has a linked GitHub identity,
else `<platform>:<handle>`), with every other entry under the account's names
removed first; or `platform:name`, written as given. `reason` is one line,
public in the file. `automerge` defaults to true.

It opens a review on `settings/vouch-<caller's handle>`, authored by the
caller, editing the list, or adds to that review when it is open. Answers
201 for a new review, 200 for an addition:

```json
{ "review": "R12", "url": "https://gitstack.sh/acme/widget/reviews/R12", "entry": "github:alice", "created": true, "automerge": true }
```

Refusals: `already_vouched`, `already_denounced`, `not_listed`,
`denounced_elsewhere` (a vouch for someone a `denounce_from` repo denounces,
which a vouch here could not lift) (409), `user_not_found` (404),
`bad_request` (400).
