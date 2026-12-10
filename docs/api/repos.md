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
a policy.star's `lgtms()` and, under `reviewers()`, is someone the land
waits on. Read collaborators who are not org members are not listed (their
LGTM never counts), nor are disabled accounts. Site admin is not an approver
grant, so a site admin without a grant or membership is not listed either.

The caller is included when they qualify. With `review`, that review's
author is left out (nobody's LGTM counts on their own review); without it,
hide them in the client.

| Query | Meaning |
|---|---|
| `q` | Optional. Keeps people whose handle or display name contains it, and groups whose name does, ignoring case. At most 100 characters. |
| `review` | Optional. A review id to rank for: people the review's policy.star groups name come first (reason `policy`), then those who most often approved its author's last 20 reviews (reason `author_reviewer`), then everyone else by handle. The groups list then includes the policy.star's named groups. |
| `group` | Optional. A group key (`owners`, `policy:<name>`): list that group's members instead, with no groups. `404 unknown_reviewer` for a group the policy does not define. |
| `limit` | Optional. People per page, default 8, at most 100. |
| `offset` | Optional. People to skip, default 0. |

```jsonc
{
  "total": 12,
  "groups": [
    { "key": "owners", "name": "owners", "size": 2 },
    { "key": "policy:security", "name": "security", "size": 3 }
  ],
  "people": [
    { "ulid": "01J...", "handle": "dana", "name": "Dana", "avatar_url": "",
      "role": "writer", "reason": { "kind": "policy", "text": "in security" } },
    { "ulid": "01J...", "handle": "bob", "name": "Bob", "avatar_url": "", "role": "owner" }
  ]
}
```

`total` counts the people who match before `limit` and `offset`.
`role` is `owner`, `writer` or `member` (an organization member), and `""`
for a group member whose LGTM would not count. `reason` is absent when
there is none. A group's `key` is what `POST .../reviews/{id}/reviewers`
takes.

## Reviewers of a review

A stack has one list of reviewers, which every open review of it requests,
reviews carved later included. A review can also add or remove a reviewer
for itself alone (an override), which it keeps when the stack's list
changes. A reviewer is a person or a group: `owners` (the repo's owners)
or `policy:<name>` (a `group()` with that `name` in the review's
policy.star). A group request is met by an active LGTM from any one member
who can approve.

`POST /api/v1/repos/{ns}/{name}/reviews/{id}/reviewers` (write access)
adds one:

```jsonc
{ "reviewer": "dana", "scope": "stack" }
```

`reviewer` is a handle, a ULID, a group key, or a group's bare name
(`security`). `reviewer_ulid` is its older name. `scope` is `stack` (the
stack's list, and every open review of the stack that does not remove the
reviewer itself) or `review` (this review alone); it defaults to `review`.
A name that is no user and no group is `404 unknown_reviewer`.

`DELETE .../reviews/{id}/reviewers/{reviewer}?scope=stack|review` removes
one. A repo admin may remove anyone. The review's author may, unless the
review's policy.star returns `reviewers()`: then the requested reviewers
are part of what it must meet, and a review-scope removal is
`403 reviewers_policy`. Nobody removes a reviewer GitHub requested on the
pull request the review mirrors (`409 github_reviewer`). A stack-scope
removal applies this per review and skips the reviews it may not change.

`DELETE .../reviews/{id}/reviewer-overrides` drops the review's overrides,
so it requests its stack's list again. Dropping its own addition is a
removal, allowed as above.

Each answers:

```jsonc
{
  "ok": true,
  "reviewer": "01J...",
  "changed": ["R3", "R4"],
  "skipped": [{ "review_id": "R5", "reviewer": "01J...", "reason": "override" }]
}
```

A skip's `reason` is `override` (the review sets the reviewer itself),
`reviewers_policy` or `github`. On a review that landed or was abandoned,
each is `409 review_not_open`.

`GET .../reviews/{id}` lists the requested reviewers and anyone else
holding an LGTM in `reviewer_states`, each with `key`, `kind` (`person` or
`group`), `person` or `group` (`{key, name, size}`), `requested`, `state`
(`approved`, `outdated`, `commented`, `waiting`, `cannot_approve`),
`lgtm_patchset` and `lgtm_client_kind`, `open_threads`, `source` (`github`
or `gitstack`), `override` (`add`, `remove` or absent), for a met
group `met_by`, and for a person `groups`: the groups they are in among
those the review may request (`owners` and the policy.star's named
groups). An LGTM need in `approval.needs` names the groups it asks LGTMs
of in `groups`, so a page can list who could meet it. `policy_reviewers`
says the review's policy.star returns `reviewers()`.

`PUT /api/v1/me/reviewer-scope` `{"scope": "stack" | "review"}` keeps the
scope the caller last picked, and `GET /api/v1/me` returns it as
`reviewer_scope` (`stack` until they pick).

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
