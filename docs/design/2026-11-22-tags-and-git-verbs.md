# Tags and the missing git verbs

Status: landed 2026-11-22, shipped in gs 0.13.0. Where the build differs from the
first draft, this doc says what was built; "Changes during the build"
at the end lists them.

In a GitStack repo, `gs` is the only write path and raw git is read-only.
That rule holds up only if gs has a verb for every write people actually
need. Today some are missing, and the worst gap is tags: an agent asked to
"tag v1.2.0" has no gs verb to use, raw `git tag` + `git push` is banned,
and even if it ran them the server would refuse the push. This doc adds
tags end to end, and fills the smaller gaps that end the same way: a stop
and a question to the user.

## Where tags stand today

- **The server refuses tag pushes.** `preprocess`
  (`internal/server/hooks/socket/preprocess.go:81`) accepts only
  `refs/heads/*`, `refs/lanes/<you>/*` and their manifest refs. Anything
  else gets `refusing update to refs/tags/...`.
- **Tags come in only at import.** `importedRefPrefixes`
  (`internal/server/repos/repo/repo.go:210`) keeps `refs/heads/` and
  `refs/tags/` from the GitHub clone. After that, the push webhook drops
  any ref that is not a branch
  (`internal/server/githubinbound/receiver.go:381`). Some pulls run with
  `--no-tags` (`internal/server/repos/mirrorgit/pull.go:214,231`), but
  the branch pull did not, so git quietly created any tag that pointed
  into newly fetched commits, with no conflict check, even on a dry run.
- **The mirror pushes only branches.** `mirrorUpdates`
  (`internal/server/gitcallbacks/gitcallbacks.go:561`) and
  `PushMirrorMove` (`internal/server/repos/mirrorgit/push.go:41`) build
  `refs/heads/<branch>` updates only.
- **gs has no verb.** There is no `gs tag`, and the skill's "never run"
  table does not mention tags, so an agent correctly stops.

Storage is not in the way. The commit step already reads the cache's
current value for both `refs/heads/` and `refs/tags/`
(`internal/storage/repocache/commitstep.go:318`), refs live in Postgres
by name, and size accounting already treats tags as refs that keep
objects alive (`internal/server/gitserver/local/sizes.go:374`).

What this costs today: GitHub workflows that run on `push: tags` never
fire for a GitStack-first repo; `git describe` in a GitStack clone stops
at the last tag the import brought in (our own release tags are made on
GitHub by `release.yml` and never come back); and release tooling such
as GoReleaser has nothing to read.

## Tags: the rules

A tag is a release marker. People and tools treat it as permanent, so
GitStack does too.

1. **A tag push is its own push.** A push whose updates are all under
   `refs/tags/` is a tag batch. Mixing tags with a branch or manifest
   update is refused, with a message naming `gs tag`. Several tags in one
   push are fine, up to 100.
2. **Create only.** A tag that exists cannot be moved: an update whose old
   and new values are both non-zero is refused (`tag_exists`). To fix a
   wrong tag, delete it and create it again; deleting is the deliberate,
   logged step.
3. **Delete is for repo owners.** A tag delete needs owner access on the
   repo (writers can create, not delete), as `reviewpolicy.IsRepoOwner`
   decides it: the owner, owner collaborators and site admins. Org admins
   do not count, the same as for `--skip-checks`. A writer's delete is
   refused as `tag_delete_owner`.
4. **Only landed commits.** The tag's target, peeled to a commit, must be
   reachable from the default branch or from a branch with no manifest
   ref (a release branch such as `release/1.x`, which can be a stack's
   base but never carries a stack of its own). A branch whose stack fully
   landed but was never cleaned up still has its manifest and does not
   count; its commits are on the default branch anyway. A commit that is only in an
   open review is refused (`tag_unlanded`): its SHA changes on the next
   restack, and the tag would point at code nobody landed. The refusal
   names the fix: land the review, then tag the landed commit.
5. **Names.** The name must pass `git check-ref-format`, must not start
   with `-`, and must not contain `@{`. Annotated, signed and lightweight
   tags are all accepted; an annotated tag's object must peel to a commit
   (a tag of a tree or blob is refused as `tag_not_commit`).
6. **Access.** Writing a tag is an owner-branch write, so a lane
   contributor is refused by the existing `refAccess` check
   (`internal/server/gitcallbacks/lanes.go`) and the plan's read-only gate
   applies as it does to any push. Nothing new is needed there beyond a
   test that proves it.

Tag pushes take no repo lock and write no review state, like a plain
branch push today (`admit` returns `done`). The reachability check reads
the repo under the hook as the other checks do.

### Events

`BranchesMoved` carries branch moves only. A tag batch publishes the same
event with a new `Tags []TagMove` field (name, old, new), so the existing
consumers decide what to do: the mirror enqueues it, the sync-op meter
counts the push, and the CI sweep ignores it.

## Tags and the GitHub mirror

### GitStack to GitHub

A tag created in GitStack is pushed to the mirror with a lease that
expects it absent (`--force-with-lease=refs/tags/<name>:`). A delete
leases on the tag's last confirmed value.

- GitHub already has the tag at the same object: in sync, nothing to do.
- GitHub has the tag at a different object: the push fails and is
  recorded as a failing ref like a diverged branch. It is never forced.
  `gs repo mirror-status` lists it with both objects; a repo owner
  resolves it by deleting one side.
- A tag keeps a mirror-status row only while it fails. A successful push
  deletes the row, so mirror-status does not list every tag ever
  mirrored. Failed tag pushes are retried with the failing branches.
- `gs repo resync-github` creates tags GitHub lacks and never moves or
  deletes a tag GitHub has, even with `--force`. Its API response lists
  them as `pushing_tags` and `skipped_tags`.

This is what makes tag-triggered GitHub workflows work. It does not widen
trust: a writer who can push a tag can already land on the default
branch, which runs the same workflows. Lanes never push tags.

### GitHub to GitStack

The push webhook gains a tag case. A `refs/tags/<name>` create on GitHub
fetches that tag into GitStack, objects included. The reachability rule
does not apply here: GitHub is the source of this tag, and its commit may
come from a branch GitStack does not have.

- GitStack lacks the tag: it is created.
- GitStack has it at the same object: nothing to do (this is also the echo
  of our own outbound push).
- GitStack has it at a different object: GitStack keeps its own, logs the
  conflict and records it for `gs repo mirror-status` (a failing row keyed
  `refs/tags/<name>` whose error starts `tag conflict:`; no migration).
  Tags never move. The row clears once the two sides agree. The outbound
  mirror never retries or clears a conflict row.
- A tag deleted on GitHub is not deleted in GitStack. It is logged, and a
  conflict recorded for that tag is cleared. Deletes are rare, and
  propagating them risks losing a release marker because of one stray
  click on GitHub.
- An inbound tag publishes no event, so nothing is mirrored back.

Branch pulls now fetch with `--no-tags`, so every tag comes in through
this one path with its conflict check. The 15-minute reconcile no longer
brings tags in as a side effect; the webhook and `pull-github --tags` do.

`gs repo pull-github --tags` (repo admin) imports every tag GitStack lacks
in one pass, on top of the usual branch pull, as `git fetch --tags` adds
to a fetch. It covers tags made before this shipped, including our own
`vX.Y.Z` tags, and any webhook delivery GitHub dropped.

## `gs tag`

```
gs tag                              list tags (read-only, passthrough)
gs tag -l 'v1.*'                    list matching tags
gs tag <name> [<rev>]               create a lightweight tag and push it
gs tag <name> [<rev>] -m <msg>      annotated tag (-a implied by -m)
gs tag <name> [<rev>] -s [-m <msg>] signed tag, with the user's git signing setup
gs tag -d <name>                    delete on the server (owners), then locally
```

- `<rev>` defaults to `HEAD`, as with git. On a stack commit the server
  refuses (`tag_unlanded`), and gs prints the fix:
  `gs tag <name> origin/<default>`.
- gs makes the tag with git locally, so annotations and signatures use the
  user's own key and config, then pushes that one ref. If the push is
  refused, gs deletes the local tag it just made, so local and server
  agree. A local tag that already exists under the name and points at the
  same object is pushed as is (it may have been made with raw `git tag`
  before this verb existed). One that points at another commit is refused
  as `tag_exists_locally`, pointing at `gs tag -d`.
- `gs tag -d` deletes on the server, then locally. A tag the server lacks
  is deleted locally only.
- `--json` prints `{"name","object","commit","annotated"}`; for `-d`,
  `{"name","object","deleted"}`.
- `gs push --tags`, `gs push --follow-tags` and `gs push` naming a tag
  refuse and print the `gs tag` guidance.
- Against a server that predates tag pushes, `gs tag` reports
  `tags_unsupported`.
- Fetching tags needs nothing new: `gs fetch --tags` already passes
  through.

The skill gets a row: `git tag <name>` / `git push --tags` / `git push
origin <tag>` → `gs tag`. Read-only `git tag -l` and `git describe` stay
allowed.

## The other missing verbs

Each of these is a write an agent reaches for, finds banned, and has no gs
form for.

### `gs pick`: bring a commit over

`git cherry-pick` is blocked, and its guidance today ("use the git command
directly only for working-tree changes") contradicts the skill, which says
never. Bringing one commit from another branch or a landed review onto the
current stack has no verb.

```
gs pick <rev>...              apply each commit, in order, as a new commit at HEAD
gs pick -x <rev>              add "(cherry picked from commit <sha>)" to the message
gs pick --continue | --abort  after a conflict
```

`gs pick` applies each commit to the working tree and index, then records
it through the same path as `gs commit`: the original author, author date
and message, the repo's commit hooks (`--no-verify` skips pre-commit and
commit-msg, as for `gs commit`), and the manifest remap. At the top of the
stack the new commits extend the top review, as a plain `gs commit` does
(`gs review split` gives them a review of their own); mid-stack they are
inserted into that review's slice and the reviews above rebase, exactly as
`gs commit` mid-stack does. An `A..B` range picks every commit in it,
merge commits are refused, and a commit already on the stack is skipped.
It refuses to start over uncommitted tracked changes.

It applies with `git cherry-pick --no-commit` and clears
`CHERRY_PICK_HEAD` at once: gs keeps its own pause record, so a raw
`git cherry-pick --continue` cannot commit behind its back. A pick pauses
on an apply conflict, a refusing hook, or a conflict while rebasing the
reviews above a mid-stack insert; resolve, `gs add`, then
`gs pick --continue` (or `--abort`, which restores branch, HEAD and
manifest). While paused, `gs status` and every write verb say
`pick in progress`, and `gs commit`/`gs amend` `--continue`/`--abort`
refuse, so they cannot drop the picks still to come. The blocked
`gs cherry-pick` points at `gs pick`.

### `gs bisect`: find a regression

`git bisect` is not mentioned anywhere. It detaches HEAD and writes
`refs/bisect/*`, neither of which gs pushes, so it does not harm the
manifest. But a gs write verb run halfway through a bisect would act on a
detached commit picked by the bisect.

`gs bisect <args>` passes through to `git bisect`. It refuses to start with
uncommitted tracked changes or with a rebase, pick or revert in progress.
While a bisect is in progress (`BISECT_START` in the git dir), gs write
verbs refuse with `bisect in progress (started on <branch>)` and
`next: gs bisect reset` (code `bisect_in_progress`). So do the verbs that
move HEAD without the write-verb guard: `gs checkout`, `gs switch`,
`gs top`, `gs sync` (except `--continue`/`--abort`) and a bare
`gs cleanup`. `gs status` and `gs stack` show a banner, taking the branch
from `BISECT_START` (before, `gs status` failed with "not on a branch"
mid-bisect). `gs bisect reset` returns to the branch the bisect started
on. The skill lists `gs bisect`, and `git bisect` joins the never-run
table.

### `gs rm` and `gs mv`: stage deletes and renames

`git rm` and `git mv` write the index just as `git add` does, but they are
neither in the never-run table nor wrapped. `gs rm` and `gs mv` pass
through to git and refuse any path naming gs's own files in `.gitstack/`
(the manifest and the files beside it); `gs mv .gitstack` is refused
because git would move the manifest with the directory. The `.toml`
config files can still be removed or renamed. `gs add` had no such check
(it relied on git ignoring `.gitstack/`), so it now shares this one, and
`gs add -f .gitstack/branch-reviews.json` is refused. The skill maps the
raw forms to them.

## Not in scope

- **Git LFS.** The server has no LFS endpoint, so an LFS repo does not
  work at all. That is a bigger change (an LFS batch API, object storage
  in the bucket, quotas) with its own design, and only worth doing for a
  repo that needs it.
- **Moving tags.** Some projects move a `latest` or `stable` tag. They can
  delete and create it. A first-class moving tag can wait for a real ask.
- **Releases.** GitHub Releases (notes, assets) stay on GitHub. A tag
  mirrored there is enough for release workflows to build them.

## How it lands

Three stacks, independent of each other:

1. **tags** (R3100, R3104-R3106, R3110, R3113, R3119, R3127): this doc;
   the server's tag batch (rules 1-6), the `Tags` field on
   `BranchesMoved`; the outbound mirror, resync and mirror-status; `gs tag`;
   the skill row; the user docs.
2. **tags-inbound** (R3120-R3123): the webhook tag case, the fetch into
   GitStack, the conflict record, `gs repo pull-github --tags`, branch
   pulls with `--no-tags`, the user docs.
3. **git-verbs** (R3114-R3118, R3128): `gs pick`, `gs bisect`,
   `gs rm`/`gs mv`, their skill rows, the user docs.

The tags and tags-inbound stacks both touch the mirror-status tag rows
and `18-repo-lifecycle.md`, and tags and git-verbs both add rows to the
skill's never-run table; whichever lands second resolves a small
conflict. The outbound stack names its predicate `IsTagUpdate` and the
inbound one `IsTagRef`; the second to land keeps one.

The server changes deploy before a gs release that carries `gs tag`:
`gs tag` against an older server gets the old refusal, which is the state
we are in today. Nothing here is one-way: refusing tag pushes again is a
revert, and tags that were created stay ordinary refs.

## Changes during the build

The sections above describe what was built. These are the places it
differs from the first draft of this doc:

- Branch pulls from GitHub did not already skip tags; they now fetch with
  `--no-tags`, and tags come in only through the tag path.
- "A branch with no open stack" is "a branch with no manifest ref".
- Owner-only delete means `reviewpolicy.IsRepoOwner`; org admins do not
  count.
- Outbound tag rows exist only while a push fails; resync never forces a
  tag.
- `gs tag` gained `tag_exists_locally`, `tags_unsupported`, a local-only
  `-d`, and a `-d` JSON shape.
- A tag deleted on GitHub clears its recorded conflict.
- `gs add` now refuses gs's own `.gitstack/` files, as `gs rm`/`gs mv` do.
- The bisect guard also stops `gs checkout`, `gs switch`, `gs top`,
  `gs sync` and a bare `gs cleanup`, and its refusal uses the usual
  two-line `next:` form.
- `gs pick` accepts ranges, refuses merges, skips commits already on the
  stack, and refuses a paused pick's commits being dropped by
  `gs commit`/`gs amend` `--continue`/`--abort`.
