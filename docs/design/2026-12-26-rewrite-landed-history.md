# Rewriting landed history: removing content for good

Status: accepted (2026-12-29), being built in the order of
[Proposed stacks](#proposed-stacks). The [open questions](#open-questions)
are settled as recommended.

## Overview

Text sometimes lands that must not stay: a credential, a customer's name,
a file someone had no right to publish. A normal review removes it from the
current files, but every older commit still holds it, and GitStack serves
every older commit to anyone who can read the repo.

This document designs `gs repo rewrite-history`: a repo owner names the texts
and files to remove, `gs` rewrites the history in a local clone and sends the
result to the server, and the owner reads a report of what would change and
confirms. The repo keeps
its name, reviews, comments, approvals, grants and GitHub link.

The design rests on three ideas:

1. **The rewrite covers review pins as well as branches and tags, and comes
   with a complete map from old commits to new ones.** Every patchset gets
   a clean replacement, so every review keeps a diff. No review has to show
   a hole.
2. **The server builds the clean repo beside the old one and switches to it
   in one database transaction.** Removed objects are never filtered out of
   answers. They are absent from the repo being served.
3. **The server remembers the ids of what was removed** and refuses to take
   them back, from a push or from GitHub.

**Rotate a leaked credential first.** No rewrite can recall a copy that
someone already fetched.

### Recommendations in brief

| Question | Recommendation |
|---|---|
| One operation or two? | One operation. The base branch need not change, so a secret in a review that never landed uses the same one. "Remove this patchset's diff" can come later as a shortcut over the same engine. |
| Open stacks and lanes? | First version: refuse, and list them, when they hold a changed commit. Next: carry them over through the map. Never restack them by replay. |
| Tags, other branches, release branches? | All rewritten together, in the same switch. |
| Forks and imports? | Nothing is shared between GitStack repos. Each copy needs its own rewrite. |
| Safe to retry? | One transaction makes the switch. Everything before it can be thrown away, and everything after it is a recorded step that can run again. |
| Undo? | The old copy stops being served at once, and its files are kept for 7 days. In that time an operator can switch back, if nothing has been pushed or landed since. |
| Comments and stored diff hunks? | Never redact comments automatically. List the ones on changed files. Stop storing GitHub's diff hunks, which nothing reads. |
| Site admins? | Same operation and route, with a required reason that the owners can see. |
| Smallest useful first version? | Stacks 1 and 2 of the [proposed stacks](#proposed-stacks). |

## What stands in the way today

| Fact | Where |
|---|---|
| Direct pushes to the base branch are refused. | `rejectBaseBranchPush`, `internal/server/hooks/socket/preprocess.go` |
| One route can move the base backwards, `POST .../restore/main` (`gs repo restore`), but it refuses once any review has landed. | `restoreBase`, `internal/server/gitserver/local/repair.go` |
| `gs repo pull-github --force` never applies to the default branch. The help does not say so; only the command's output does. | `internal/server/gitserver/local/github.go`, `cmd/gs/commands_repo.go` |
| Every patchset is pinned at `refs/gitstack/reviews/<R>/patchsets/<n>`, and pins are advertised to anyone who fetches. | `internal/server/gitserver/local/transport.go` |
| `refs/gitstack/github-base/<branch>`, written when a GitHub pull request syncs, is a second lasting ref that can reach old commits. | `internal/server/gitserver/local/pullrequests.go` |
| Objects no ref reaches are kept, and no job removes them. Compaction copies them forward. | [Cloud storage design](2026-10-17-cloud-storage.md), known limit 7; `internal/storage/repocache/compact.go` |

### Deleting refs is not enough

Git's protocol v2 answers a fetch for any object the repository holds,
whether or not a ref reaches it. Tested with git 2.54.0 and the settings
GitStack passes to `upload-pack`, after moving `main` off a commit:

| Request by id | Protocol v0 | Protocol v2 |
|---|---|---|
| the removed commit | refused | **served** |
| a file only that commit has | **served** | **served** |

The web and API have the same property: any commit id present in the
server's copy resolves (`internal/server/gitserver/local/revs.go`). So
the only dependable meaning of "stop serving" is that the objects are not
there.

### Three traps in the current code

These shaped the design. Each would quietly defeat a simpler version.

- **Repair deletes patchset records whose objects are missing.** On every
  push, `FindDanglingPatchsets` looks for patchsets whose tip commit is
  gone, and `RepairDanglingPatchsets` drops their rows
  (`internal/server/review/store/dangling.go`). Removing objects without
  updating the review data in the same step would erase review history on
  the next push.
- **A warm cache keeps old packs.** A server's cache of a repo adds packs
  and corrects refs when it syncs. It never removes a pack, even in a full
  sync (`syncFrom`, `internal/storage/repocache/repocache.go`). Replacing
  packs in the bucket leaves every warm server serving the old ones.
- **A refused ref update can leave its objects behind.** Git moves a push's
  objects out of quarantine after `pre-receive` and before the ref
  transaction. A fetch from GitHub writes objects before it touches a ref.
  A check made only at the storage commit step would refuse the ref and
  still leave the objects in that server's cache, ready to be fetched by
  id.

## What the owner does

```
$ gs repo rewrite-history remove acme/web --text-file removed.txt
line 1: in 38 commits, the first is 4c1d09a
  files    docs/partners.md
  reviews  R31, R57, R58

  commits rewritten    340 of 1204, the first is 4c1d09a
  files that change    docs/partners.md (in 38 commits)
  branches and tags    main  9f2ab10 to 77de0c4
  reviewed diffs       4 patchsets read differently, of R31, R57, R58
  comments             9 on files that change; they stay as they are, so read them first
  GitHub               acme/web: 4 branches and 0 tags will be force-pushed
    refuses main       <the rule on GitHub that blocks it>
    pull requests      #12, #40 keep the old commits
```

An open stack on a changed commit is refused by name, and nothing is kept:
land or abandon it, then run the command again.

When nothing is in the way, the command ends with a link to the page that
applies it ([The page](#the-page)).

`gs repo rewrite-history status` reports the steps that follow the switch,
`retry` runs the ones that are left now, and `cancel` discards a rewrite
that has not been applied. Once a rewrite is applied, its report no longer
names files, since a name can be what was removed.

### The page

One page follows a rewrite from the upload to the end. Under the title is its
state: not started, in progress, complete or failed. A list beside it marks the
same states on the steps: confirm, update GitStack, push to GitHub. A notice
appears only when something is in the way, and says what to do.

- **While it waits**, the page shows what changes: each file at its newest
  changed commit, before and after, and the commits with their old and new
  ids. Each branch opens to its commits, and a commit to its diff. The new
  history is not in the repo yet, so these diffs read the uploaded store beside
  the current one. Only people who can apply the rewrite can open them.
- **Confirming** asks for the repo's name. The request returns once the repo
  serves its new history, and the steps after it run in the background while the
  page updates itself.
- **When GitHub is in the way**, the page says what GitHub said, with a link to
  its rules or to the commits only GitHub has, and a button to try again.
- **Afterwards** it lists what is left for people to do. The diffs are gone,
  and so are the file names.

### How `remove` rewrites

`remove` is `prepare`, a rewrite, `check` and `submit` in one command. `gs`
makes the rewrite itself, on git's own objects, rather than ask the owner to
install `git filter-repo` and know its flags.

- **A commit with nothing to remove, in itself or before it, keeps its id.**
  filter-repo passes every commit through an export that drops signatures, so
  in a repo with signed commits all of them change, from the first signed one
  on. Here only the first commit with the content and the ones built on it do.
- **Texts are found before any is replaced.** Where two overlap, the whole
  stretch goes. A short text that is part of a longer one cannot leave the rest
  of it behind.
- **Files, messages, author names and tags are covered.** A text inside a file
  that is not text, or in a file's name, stops the command and names the file.
- **An item found nowhere stops it.** A leaked key with a typo would otherwise
  look removed.
- **git checks the result.** `git diff-tree` compares each changed folder with
  the old one. A difference that is not a named path gone, or the same file
  without the texts, stops the command before a ref moves. Then the new history
  is searched for the texts from the start. The server's checks come after, and
  trust none of this.
- **It leaves nothing half done.** All of it happens in a folder the command
  made. A refusal, an error or an interrupt removes the folder. It stays only
  once the server has the upload, or may have it, as after an interrupt during
  the upload: the folder has the backup.

### Input: a bundle and a commit map

The steps are commands of their own too, for a rewrite `remove` cannot make.
`prepare` makes a bare clone of the branches, tags, lanes and pins, and
records the value of every ref the server lists. `submit` sends three
things:

- a git bundle of the rewritten refs;
- the `commit-map` that `git filter-repo` writes. Any tool can be used if
  it produces the same file. Where each ref must point follows from it;
- the ref values `prepare` recorded. These are the lease.

This was tried on a small repo with two pins, a stack manifest, a light tag
and an annotated tag. `git filter-repo` rewrote the pins with everything
else, left the manifest alone, gave each old commit exactly one line in the
map, kept parents consistent with the map, and updated an abbreviated
commit id quoted in a message.

**`--prune-empty never` is required.** By default filter-repo drops a commit
whose whole change was the removed text. In the same test the default
dropped one commit and mapped it to zeros, which would leave a patchset or
a landed review with no commit. The server refuses a map with a dropped
commit (`commit_dropped`) and names this flag.

A bundle rather than a push, because a push would need a staging
namespace, an exception to the base branch rule and one push per branch.
It would also put new objects in the store about to be retired. The upload
may be as large as a push plus the repo itself, since it is a whole copy.

### What the server verifies

All of this runs in a scratch folder with no lock held.

1. Every ref still has the value `prepare` saw. If not: `refs_moved`, with
   the refs that moved. A busy repo can be archived first; the rewrite's
   routes are allowed on an archived repo.
2. Every commit the old refs reach has one new commit in the map.
3. For every changed commit, the new commit's parents are the mapped old
   parents, in order. The rewrite may change content and messages. It may
   not reorder, drop, join or add history.
4. The new value of every ref is the mapped old value. The server computes
   this itself; the bundle only supplies objects.
5. The bundle passes git's object checks.
6. It brings back nothing an earlier rewrite removed (`removed_content`).
   To do that on purpose, an owner allows the files first.

Then it computes the **removed set**: every object the old refs reach, less
every object the new refs reach. The files in it are refused in later pushes,
except the empty file: removing a folder with the repo's only empty file must
not keep out every `__init__.py` that comes after. The report also lists differences in
author, date and message, and signed commits and tags, because filter-repo
drops signatures.

To check the result, `gs repo rewrite-history check --text-file <file>`
searches every file and message of every rewritten commit for the text. It
runs in the clone, so the text never leaves the machine.

### Who may run it

- Repo owners, organization owners and admins, and site admins: the
  existing `authz.PermAdmin`.
- Never a scoped token. The API gate already refuses those on every write
  (`internal/server/httpapi/authz_middleware.go`).
- Never an agent token. Nothing refuses these in general today, so the new
  routes check `AgentToken(ctx)` themselves.
- **Applying needs a browser session signed in within the last 10
  minutes**, not a token. A coding agent often runs on a machine where a
  person's own token is also available, and a name typed at a terminal
  proves nothing about who typed it. The sign-in rule exists already
  (`sessions.RecentAuth`).

## How the switch works

### A repo's storage gets its own id

Today a repo's id is also its key in storage: its refs, packs, lease,
bucket prefix and cache folder. This design adds one table:

```sql
CREATE TABLE repo_stores (
    repo_id  text PRIMARY KEY,   -- the repo's id in the app
    store_id text NOT NULL UNIQUE REFERENCES repo_state (repo_id)
);
```

A repo with no row uses its own id, so nothing is backfilled and only
rewritten repos ever have a row. A server looks the store up when the one it
knows turns out to be gone, and remembers the answer, so a repo that was
never rewritten pays nothing. The lookup lives in `repocache.Locker`, the one door through
which the rest of the server reaches storage. The 18 places that build a
`repolock.Repo` do not change.

Review data and app tables stay keyed by the repo's id.

### The steps

**Before the switch** (nothing is visible, and any failure is discarded):

1. Import the scratch folder as a new store, with `Locker.Import`, which
   imports from GitHub already use. It holds the rewritten refs, the
   manifests of unaffected open stacks, and nothing else. It has a purge
   date from the start, which the switch clears, so one that is never used
   goes away by itself.
2. Prove it: read back the new store's packs and check that no id in the
   removed set is in them. A store that fails is never used.
3. Record the rewrite in `repo_rewrites`, state `verified`, with its report,
   the commit map and the removed file ids. The two lists count only once
   the switch happens. Writing them here keeps the switch short.

**The switch.** The server takes the old store's write lease, which waits
for a running push or land and holds off new ones. It checks again that
every ref has the leased value, that no push or land is half recorded, and
that no open stack is in the way. Then, in one Postgres transaction:

- point `repo_stores` at the new store;
- mark the old store deleted, with a purge date;
- replace old commit ids in the review data, and save the old values;
- write the audit row, and set the rewrite's state to `switched`.

**After the switch** (each step is recorded, and safe to run again):

4. Write a marker file under the old store's bucket prefix
   ([why](#restoring-the-database)).
5. Update the app tables.
6. Force-push GitHub, each ref leased.
7. Purge the old store when its date comes.

A cluster job resumes any rewrite that has a step left, and `repo_rewrites`
keeps how each stands: `marker`, `app`, `github` and `files`.

### Why one transaction works, and what is new about it

Storage, review data and app tables share one Postgres database, but three
packages own them, each with its own pool. Nothing today writes across
them in one transaction. The switch needs storage and review data to change
together: between them lies the state in which repair would delete patchset
rows. So `refstore` gains a function that runs the switch and accepts a
callback on its transaction, and `reviewdb` gains functions that take a
transaction. Both use pgx, so they can share one. The app tables use
`database/sql` and follow as step 5; only the audit row is written inside.

### Why every server stops at once

Every read checks `repo_state` before it uses a cache. After the switch
that check returns a different store, whose cache folder has a different
name. There is nothing to invalidate on disk, and no server has to be told.
The [server caches](#caches) section covers memory.

What "at once" means exactly: requests that start after the switch get the
new history. A request already running finishes on what it opened. For a
clone, that is at most the transport's own time limit.

Three races that would hurt an in-place design are harmless here. A
compaction, an upload or an integrity check still running against the old
store can only write under the old store's prefix, which is purged whole.

### Alternatives rejected

- **Filter removed ids at each route.** 62 read routes, of which 16 accept
  any commit or object id, plus every route added later. One omission
  serves the content, and git's own server has no such filter.
- **Rewrite packs in place** (the "purge secret" tool sketched in the cloud
  storage design). It must also make warm caches drop packs, cancel racing
  compactions and uploads, and delete by pack instead of by prefix. The new
  store does the same job with the import and purge code that exists. This
  design replaces that sketch.
- **Move the refs and leave the objects.** Shown above not to work.
- **Delete pins that reach removed commits.** Every pin made after the
  content landed reaches it, so this would delete the diffs of every later
  review, most of them unrelated.

## What it touches

### Refs

| Ref | What happens |
|---|---|
| `refs/heads/*` | mapped |
| `refs/tags/*` | mapped; an annotated tag is taken from the bundle and must point at the mapped commit |
| `refs/gitstack/reviews/<R>/patchsets/<n>` | mapped |
| `refs/gitstack/branches/<b>/manifest` | unaffected open stack: copied. Affected open stack: refused in the first version. Finished stack (every review landed or abandoned): left behind |
| `refs/lanes/*`, `refs/gitstack/lanes/*` | the same three rules |
| `refs/gitstack/github-base/<b>` | left behind; the next pull request sync writes it again |
| temporary and retired names under `refs/gitstack/` | left behind |

### Tables

30 of the 105 tables hold a git object id. They fall into five groups.

| Group | Tables | What happens |
|---|---|---|
| Storage | `repo_refs`, `repo_push_pending`, `repo_ref_anomalies` | the new store starts with its own rows; the old rows go with the purge |
| Review data, in the switch | `reviews` (`landed_commit_sha`, `tip_sha`, and `landed_base_sha`, `rebase_onto_sha` in `record`), `review_patchsets` (6 columns), `review_ops` (the comment anchor's commit), `review_branches` | ids replaced through the map; the `review_branches` row of a finished stack is retired with its manifest |
| Must be empty to switch | `land_journals`; `land_reds` in an open state; `stack_automerge` for an affected stack | refused with a reason |
| App tables, step 5 | `server_commits` | ids replaced |
| Left alone | `repo_mirror_refs` and `repos.gh_last_mirror_sha`, which the push to GitHub in step 6 writes; `cla_agreements`, which name the CLA file by its own id; `checks`, `gh_checks`, `check_requests`, `check_results`, `push_evaluations`, `land_red_commits`, `reverted_reviews`, `lane_ci_approvals`, `issue_closes`, the GitHub pull request tables, `review_pushes`, `admin_audit`, `webhook_events` | history about commits that no longer exist here; the pages reach them through the map |

`repo_commit_index` rebuilds itself when its tip is not in the history.

`review_ops` is append-only today. This is its one exception. The
alternative is to translate on every read, forever, in each place that
resolves an anchor.

New: `repo_stores` and `repo_state.purge_after` in storage;
`repo_rewrites`, `repo_rewritten_commits` (old id, new id),
`repo_removed_blobs` and a `review_patchsets.rewrite_id` column in review
data. The last marks patchsets whose own diff changed.

A patchset whose commit no ref keeps has nothing to map to. The report
counts those.

### What readers see

- **A review whose diff did not change** looks as it did.
- **A review whose diff changed** says so once, above the diff: "Rewritten
  by the owner on 26 Dec 2026. This is not the diff that was approved."
  Approvals stay, because they are keyed by patchset number and record what
  happened.
- **An old commit id** on a page answers with a temporary redirect to the
  new commit. The API answers `410 commit_rewritten` with the new id.
  `gs review for <old id>` answers as before.
- **`Reviewed-on:` trailers** name the review's URL and not a commit, so
  they keep working.
- **A comment on a changed file** can sit a few lines off if the rewrite
  added or removed lines above it.

### Caches

31 in-process caches hold something derived from git, and 13 of them hold
file text, diffs or commit messages.

- **13 are keyed by the cache folder's path.** The new store has a new path,
  so they miss, and old entries age out.
- **18 are not**, and 7 of these have no repo in the key at all (for
  example highlighted HTML by file id). They register with one small package,
  `internal/gitcaches`. When a server sees a repo's store change, it empties
  all of them before that read goes on, and once more shortly after, for a
  request that was still filling one. They refill on use.
  Emptying them all is easier to prove than working out which entries
  matter, and rewrites are rare.

One response needs a fix of its own: `GET /diff-context` answers
`304 Not Modified` from the request's parameters without looking at git
(`internal/server/httpapi/diff_context.go`). It now resolves the commit
first.

On disk, cache folders of retired stores are dropped by the eviction pass.
Today a deleted repo's cache goes only when something asks for that repo
again, and nothing will ask for a retired store. The integrity check's kept
packs are pruned after 24 idle hours and are never served.

### Postgres text

The rewrite covers git. Text people or tools copied into the database is
separate:

| Where | What happens |
|---|---|
| Comment bodies, review titles, stack descriptions, issues | The report lists comments on changed files. The owner edits or deletes them. |
| Earlier versions of edited and deleted comments | Still in `review_ops`, though no page shows them. The scrub in [stack 3](#proposed-stacks) removes them. |
| `gh_pr_review_comments.diff_hunk` | Lines of code from GitHub. Nothing reads the column. It is no longer stored, for any repo, and is cleared. |
| `check_results.findings_json`, `push_evaluations.error_line` | Cleared in step 5 for removed commits when they concern a changed file. |
| `webhook_events.payload` | Raw deliveries from GitHub. No page shows them. Applied ones are deleted after 30 days. Failed ones are kept, and have no repo column to find them by. |

Automatic redaction is rejected because the server does not know what the
secret is, and asking for it would put it in one more place. A comment that
describes the content without quoting it needs a person's judgment anyway.

## Keeping it out

The server refuses any new object whose id is in the rewrite's lists of old
commits and removed files. Commit ids catch an old clone or branch. File
ids catch the same file rebased or cherry-picked onto the new history.

The check has to run while objects are still in quarantine:

1. **Pushes:** in `pre-receive`, before the repo lock, over the objects the
   push adds.
2. **Fetches from GitHub:** eight `git fetch` commands in four files
   (`mirrorgit/pull.go`, `pull_tags.go`, `prune_content.go`, and
   `gitserver/local/pullrequests.go`) go through one helper. For a
   rewritten repo it fetches into a quarantine folder, checks, and only
   then moves the objects in.
3. **Everything else that moves a ref:** the storage commit step
   (`CommitStep.upload`) already lists each new object, so it checks them
   too. It is the backstop. A refusal there also drops that server's cache,
   since the objects are already in it.

A repo that was never rewritten skips all three without a query, since the
server already knows whether it left its first store.

A removed file that belongs in the repo has a way back. The refused push
prints a link to a page where an owner confirms it, and the rewrite's page
then lists the file, who allowed it and when. `repo_removed_blobs` keeps a
path for each file so both can name it. A path can be what was removed, so
it is shown only to an owner who opens that link, and for files already
allowed. An allowed file stays allowed.

This stops exact copies. A file with the removed text and one other byte
changed has a new id and gets through. A scanner for patterns is a
different feature.

### Moving old clones over

```
remote: gs-history-rewritten: this push contains commits the owner removed
remote: from acme/web on 26 Dec 2026.
next: gs sync   (needs gs 0.25.0 or newer)
```

`gs sync` is the right command, but not as it works today. After a rewrite,
the newest commit an old branch shares with the new `main` is the last one
before the rewrite. `gs sync` replays everything above that point as if it
belonged to the stack. In a test with a one-commit stack, git tried to
replay all five commits above the shared point and stopped on a conflict
with the removed text in the working tree. On `main` itself, `gs sync`
either resets cleanly or refuses and suggests moving the old commits to a
new branch and landing them, depending on whether a later review had
already removed the text.

The fix is small, because the map says exactly where each stack starts:

- On `main`: if everything local is landed content, nothing is lost, so
  reset to the new `main`. With commits of its own, refuse as today.
- On a stack: walk down to the first commit that is in the map. Replay only
  what is above it, onto that commit's new id. Then sync as usual.

The client asks the server about its branch's commits on each sync, 50 at a
time, from the newest down. The first old one is where its own work starts.
A server answers for a repo that was never rewritten without a query.

`gs cleanup --force-base` is the wrong command: run on the base branch it
does nothing.

A clone still holds the old objects afterwards, in its reflog, backup refs
and tags. `gs sync` says so and suggests a fresh clone for anyone who must
not keep them.

## GitHub

The switch comes first and GitHub second. Stopping GitStack from serving
the content should not wait on a setting in another system.

- Every mirrored branch and tag that changed is pushed with
  `--force-with-lease`, on the value read from GitHub just before. A branch
  is moved only from a commit the rewrite replaced, or one GitStack had
  pushed. The mirror never moves a tag today, so moving tags is new.
- That includes branches the policy gives to GitHub, and branches only
  GitHub has when they point at a replaced commit. A branch with commits
  only GitHub has is left alone and named, for the owner to decide.
- The report reads branch protection first, as the repo's GitHub settings
  page does. A rule against force pushes only warns today; here it is shown as a
  step to take before confirming.
- If GitHub refuses, the step stays open. The repo's page and
  `gs repo rewrite-history status` show the refusal and how to retry.

**Until that step finishes, the server does not fetch from GitHub for this
repo, or prune its branches there.** Otherwise the reconcile poll, about every 15 minutes, would try to
bring the old commits back. Lands on a mirrored repo are refused in that
time, with this reason in place of the general `mirror_diverged` message,
whose advice would be wrong here.

One case needs care. If the new `main` were an ancestor of the old one, a
pull would fast-forward straight back to the old history. Rule 3 of the
verification excludes it, since a rewrite must keep every commit.

### What GitStack cannot remove

The guide says this in full, and the page lists what can be done about it:

- **On GitHub:** `refs/pull/*`, pages for old commits by id, and forks.
  [GitHub's guide](https://docs.github.com/en/authentication/keeping-your-account-and-data-secure/removing-sensitive-data-from-a-repository)
  says Support may remove its internal references to affected pull
  requests, for sensitive data whose risk rotation cannot remove. It asks
  for the first changed commit, which the report shows, and the number of
  affected pull requests, which the owner counts on GitHub.
- **Open pull requests from forks** still contain the old commits. They stop
  syncing until their author rebases, and the pull request's page says so.
- **Existing clones, builder caches and module proxies.** A public Go module
  proxy keeps versions it has already served.
- **Browser caches.** A diff at an exact version is cached by the browser
  that opened it for up to a year (`cachePinnedDiff`). It is marked
  private, so no shared cache holds it.
- **What was already sent:** issue emails, comments copied to GitHub, build
  titles, and diffs a review agent sent to its model provider.

## Deletion, undo and backups

| When | State of the removed content |
|---|---|
| The switch | not served by any server, by any route |
| 7 days later | deleted from the bucket by the purge |
| up to 30 days after that | recoverable by a bucket administrator, through the bucket's own soft delete |
| about 4 weeks after the switch | gone from database backups (text in rows only) |

The first two rows are GitStack's to promise. The others depend on how the
server is hosted. **Deletes are
off unless `GITSTACK_STORAGE_DELETES=on`.** On a server without it, the
report says that the files will stop being served but will stay in the
bucket.

A repo purge waits 45 days today (`MinDeleteAge`). A retired store carries
its own date in `purge_after`, so the general rule does not change.

**Undo.** Because the old store is unserved but intact, "stop serving at
once" and "can be undone" do not conflict. Undo points `repo_stores` back
and restores the old values saved on the rewrite's row. It is allowed only while no ref has moved since the switch; later work
has no old commits to return to.

In the first version undo is an operator command. The strict map and the
report catch most mistakes before the switch, and a button that brings a
secret back deserves its own design. An owner can choose "delete now" on
the page when confirming, which gives up undo and sets the purge date to the
moment GitHub's step finishes.

### Restoring the database

The 45-day rule exists because a database restore can go back about 4
weeks, and its rows must still find their files. A restore to a moment
before a rewrite would do worse than miss files: it would name the old
store as live and serve the content again.

So step 4 writes `repos/<old store>/replaced.json`, with the new store's
id, its refs, its packs and the commit map. Filling a cache checks for that file and
refuses a store that has it. `gsadmin storage doctor` lists such stores, and
`gsadmin rewrite recover` points the repo at the replacement and replaces the
commit ids in the review data in the same step. Without the map, the restored review data
would name missing commits and repair would delete it. The purge leaves the marker in
place.

## No dead ends

The rule: **in every state a rewrite can be in, someone can act to get out
of it, and nothing is deleted while a step is unfinished.**

### Guardrails before the switch

- `remove` works in a folder of its own and leaves the server's repo and the
  owner's clones alone. Each way it can stop has a next step that is not
  "undo something first" ([how it rewrites](#how-remove-rewrites)).
- The server checks the finished result, not only the input. Inside the
  switch's transaction, every patchset the review data now names must match
  its pin in the new store. One that does not rolls the whole switch back.
- `prepare` saves the untouched history as `before-rewrite.bundle` in the
  clone's folder. It is a copy that does not depend on the server. Delete it
  with the folder, since it still holds the removed content.
- An owner may abandon anyone's review, so another person's open stack
  cannot block a rewrite for good.

### Guardrails after the switch

- **The old files are kept while any step is unfinished**, even past 7 days
  or after "delete now".
- **Repair follows the map.** For a commit id the map knows, repair replaces
  the id instead of deleting the patchset row. On a rewritten repo it also
  saves any row it does delete, so an operator can put it back.
- **The deploy command refuses to roll back past stack 1** while any repo
  has a row in `repo_stores`, and names those repos. When it cannot ask the
  server, it warns and goes on, so that it never blocks a fix. An operator
  can also skip the check.

### The way out of each state

| Stuck because | Way out |
|---|---|
| The rewrite was wrong, and nothing has landed or been pushed since | An operator undoes it, while the old files are kept. |
| The rewrite was wrong, and work has landed since | Undo is no longer possible without losing that work. Restore a file with a normal review, or fix the history with a second rewrite. |
| The file to restore is on the removed list, so its push is refused | The refusal prints a link. There an owner allows that file again, on the same kind of confirm page, and the rewrite's page lists it from then on. A second rewrite that brings removed files back is refused until they are allowed the same way. |
| GitHub keeps refusing the force push, so landing is paused | Fix the rule and retry, or stop mirroring to GitHub. An operator can also skip the step. Landing resumes each way. |
| Stopping the mirror is itself refused | Today open reviews made from pull requests, and branches the policy gives to GitHub, block it. The second needs a land to change, and landing is paused. So while this step is open, neither blocks it. The page lists what will stop following GitHub. |
| A second rewrite is needed while GitHub's step is open | Allowed. It takes over the pending force push. |
| Updating the app tables keeps failing | An operator skips the step. Only history on pages is affected, and those pages can follow the map. |
| The server dies in the middle of an undo | The rewrite is in the state `undoing`, and the job finishes it. |
| The database was restored to before the rewrite | `gsadmin rewrite recover` applies the marker file, which holds the commit map as well as the refs and packs, so storage and review data move together. Until then the repo is offline, not wrong. |
| An old server version is running | Deploy the newer version again. No data has changed. |

One thing has no way back, on purpose: removed content, once the old files
are deleted and nobody kept a copy.

## Failure cases

| What happens | Result |
|---|---|
| The server dies during upload, verification or import | Nothing changed. An unapplied rewrite expires after 7 days, and its store is purged. |
| A ref moves between the report and the confirmation | `refs_moved`, with the names. Nothing changed. |
| Someone comments while the report is open | Kept. The switch maps whatever rows exist at that moment. |
| The server dies inside the transaction | It rolls back. The lease expires and the old history is still served. |
| The commit's answer is lost | The next attempt reads the rewrite's state and continues from it. |
| The server dies after the switch | Reads are correct everywhere. The job resumes the remaining steps. |
| Another server is running a compaction on the old store | It fails or writes under the old prefix. Either way it is purged. |
| A push was waiting for the lease | It finds the old store retired, resolves the new one and is judged there. If it carries old commits, it is refused. |
| An older server binary runs after a rewrite (a rolling deploy or a rollback) | It knows only the repo's own id, finds that store deleted, and answers "not found". It cannot serve removed content, but the repo is down on that server. |
| GitHub is unreachable, or refuses | GitStack is clean. The step retries, fetches stay off, and the page says so. |
| GitHub moved since the report | A branch with commits GitStack never had is left alone and named, and the owner decides. |
| The repo is deleted | Its current store is marked deleted. A retired one keeps its own purge date. |
| A second rewrite starts while one is unfinished | Before the switch: refused, cancel the first. After it: allowed once the app tables are done or skipped ([why](#no-dead-ends)). |
| The same content must be removed again later | A second rewrite. The map answers for older ids by following both steps. |

## Audit

The switch writes one `admin_audit` row, `repo.rewrite_history`, in its own
transaction: who, when, the repo, old and new base tips, how many commits
changed, and the reason if given. It never records file names, because a
name can be the content being removed. Audit rows elsewhere are best-effort
and written after the change; this one cannot be lost.

Only site admins can read the audit log. Owners get their own record on the
repo's settings page, read from `repo_rewrites`: when, who, how many
commits, and the state of each step.

**Site admins** pass `PermAdmin` on every repo, so they already could use
the route for a legal or privacy request. When the person confirming is not
one of the repo's owners, a reason is required and shown on that settings
page. For an owner who will not cooperate, the admin needs the same
`prepare` and `submit` steps, with nothing special in the engine.

## Tests

The aim is to show that removed content cannot be read, not that the code
paths chosen for it work.

### The canary test

One test, two servers over one database and one bucket, and a repo with a
unique marker string in a file, a file name, a commit message and a
patchset that never landed.

1. **Warm everything.** Request every read route on both servers, and keep
   each URL and `ETag`. Check that the marker **does** appear wherever that
   route should show it. A probe that never saw the marker proves nothing.
2. **Rewrite.**
3. **Ask again**, on both servers: the same URLs, the same URLs with
   `If-None-Match`, and every route that takes an id with the id of every
   removed commit, folder and file, in full and shortened.
4. **Pass only if** no body contains the marker, plain or HTML-escaped, and
   nothing answers `304` for a removed id.

The route list comes from the router itself (`chi.Walk`, as four tests
already do), against a table with one entry per route: how to call it, or
why it has no repo content. A new route without an entry fails the test.
That keeps the proof true for the 62 read routes of today and for those
added later.

### The rest

| Area | What is checked |
|---|---|
| Git | For protocols v0, v1 and v2 on both servers: `ls-remote`, a full clone, a partial clone, and a fetch by id for each removed object. |
| Storage | Every pack in the new store, read back, has no removed id. After the purge the old prefix holds only the marker file. |
| Postgres | Dump every text, JSON and bytes column of all three migration sets and search for the marker. The only hits allowed are the ones in the [Postgres text](#postgres-text) table that are left to the owner. |
| Crashes | Stop at each numbered step and inside the transaction, restart, and compare with an uninterrupted run. The storage tests already have crash points. |
| Coming back | Push old history as a branch, a stack, a lane and a tag; then through `gs repo commit`, a pull from GitHub, a pull request sync and a tag sync. Each is refused, **and** a fetch by id afterwards finds nothing, on the server that refused it. |
| Repair | After a rewrite, a push runs repair and audit: no patchset row is dropped and no drift is reported. |
| Reviews | For each kind of land: `gs review for` with old and new ids, revert, blame links, comment positions, approvals. |
| Ways out | Put a repo into each state in [No dead ends](#no-dead-ends), take the way out, then push, land and clone. |
| Clients | `gs sync` in an old clone: on `main`, on a stack, with uncommitted work, with unpushed commits, and in a partial clone. |
| Refusals | Each verification rule, a scoped token, an agent token, a person's token on the confirm route, and a stale sign-in. |
| Old binary | The previous release against a rewritten repo answers "not found". |
| By hand | A full run on a throwaway repo mirrored to a real GitHub repo with a rule against force pushes. |

Two of the design's parts are removed in turn to prove that the canary test
notices: emptying the in-process caches, and the quarantine on fetches.

## Proposed stacks

### Stack 1: a store id apart from the repo id

No behavior changes. It must be **deployed on every server before stack 2
can be used**, so that no running server is too old to follow the pointer.

| # | Review | Touches |
|---|---|---|
| 1 | storage: `repo_stores`, resolved with the repo's state | 1 migration, 1 table, 2 queries in `refstore.go` |
| 2 | storage: `Locker` works on the resolved store, and retries once if it was retired | `locker.go` (14 methods) |
| 3 | storage: purge date per store, and dropping caches of retired stores | 1 column, `purge.go`, `evict.go` |
| 4 | storage: doctor, explain and history show a repo's stores | `view.go`, `inspect.go`, `history.go` |

### Stack 2: the first version

| # | Review | Touches |
|---|---|---|
| 1 | reviews: tables for rewrites, the commit map and removed files | 1 migration, 3 tables, 1 column |
| 2 | rewrite: verify a bundle against its map and build the report | 1 new package, no writes |
| 3 | rewrite: build and prove the new store | `Locker.Import`, 1 check |
| 4 | rewrite: the switch, its audit row and the marker file | 4 review tables, 1 storage function, cold fill |
| 5 | rewrite: resume the later steps, and update app tables | 1 job, 7 app tables |
| 6 | push: refuse removed commits and files | `pre-receive`, commit step |
| 7 | github: quarantine fetches on rewritten repos | 8 fetches in 4 files |
| 8 | web, api: follow old commit ids, and empty caches when a store changes | `revs.go`, `commitreview.go`, `diff_context.go`, 18 caches |
| 9 | the canary test | 1 test, 1 route table |
| 10 | rewrite: the ways out: operator undo and skip, repair that follows the map, recovery from the marker, the rollback check | `dangling.go`, `gsadmin`, the deploy command |
| 11 | github: force-push the rewrite, hold fetches and lands until it is done, and let an owner stop mirroring instead | `githubapp`, `land_mirror.go`, `github_mirror_remove.go` |
| 12 | api, web: upload, report, confirm page, allowing a file again, settings record, note on changed diffs | 6 routes, 1 page, 2 partials |
| 13 | gs: `repo rewrite-history` prepare, check, submit, status, retry, cancel | 6 subcommands |
| 14 | gs: `sync` moves an old clone over | `syncop`, `trunk`, `restack` |
| 15 | docs: guide, error codes, skill, and the default-branch exception in `pull-github --force` help | 4 files |
| 16 | gs: `remove`, with its own rewrite, and the report's GitHub pull requests | 1 subcommand, 2 files in `rewritehistory`, 1 remote read |

Reviews 1 to 11 can land and deploy in parts, since nothing calls the switch
until review 12.

**This is the smallest version worth giving to owners.** Leaving out any
one of the push refusal, the GitHub quarantine or the cache work would make
"removed" untrue, and leaving out review 10 would leave dead ends. If it
has to be smaller, drop review 14 first: the
refusal can say "clone again". Then replace the page and commands in 12 and
13 with one operator command.

### Stack 3 and later, each on its own

- **Carry open stacks and lanes over.** The map already gives each new tip.
  The server writes a new manifest and updates `review_branches`. No replay,
  so no conflicts, and approvals stay. This removes the main reason a
  rewrite is refused.
- **Scrub text in Postgres.** The owner sends the text once over the
  confirm route. The server lists every comment, title and description that
  holds it, earlier versions included, and replaces it where told to. It
  neither stores nor logs the text.
- **Remove one patchset's diff** without a local rewrite, for a secret in a
  review that never landed. It needs what the first version avoids: a
  "diff removed by the owner" state, which repair, the review page, the
  diff API and `gs` must all understand.
- **Owner undo.**
- **Redact text from a form.** The owner pastes the exact text, and the
  server runs the rewrite itself, then the same checks, report and switch.
  It would need no terminal. The cost is that the text is sent to the server,
  which must neither store nor log it.

## Prior art

**GitHub** has no tool for this. Its
[guide](https://docs.github.com/en/authentication/keeping-your-account-and-data-secure/removing-sensitive-data-from-a-repository)
has the owner merge or close open pull requests, lift any rule against
force pushes, run `git filter-repo`, force-push, and then contact Support.
Until that cleanup, old commits are still served by id. Afterwards the
diffs of affected closed pull requests can no longer be viewed, including
later ones built on that history. Forks keep the content, and
collaborators are asked to rebase, because one merge can bring the old
history back.

**GitLab** has
[tools for owners](https://docs.gitlab.com/user/project/repository/repository_size/)
in the project's settings. "Remove blobs" takes file ids and "Redact text"
takes exact strings, and both rewrite history on the server. The owner
then runs housekeeping and a prune. Merge request diffs made before the
removal still contain the data. A separate cleanup tool takes
filter-repo's `commit-map` and removes internal refs, which makes the
affected merge request diffs unavailable.

On both, an old review either loses its diff or keeps the content. Mapping
the pins avoids that choice, and refusing removed ids means nobody has to
remember to rebase. GitLab's redact form is easier to use than a local
rewrite, so it is listed as a later step.

## Open questions

1. **Is a browser confirmation acceptable, instead of typing the name in
   the terminal?** Recommended, because it is the only step that tells a
   person from an agent holding the person's token.
2. **Is 7 days right for keeping the old files?** Shorter is safer for a
   secret and leaves less time to notice a mistake. "Delete now" is there
   either way.
3. **Can the first version refuse while affected stacks are open?** It
   keeps stack 2 smaller. The cost is that an owner must land or abandon
   other people's open work before removing something urgent.
4. **Is it acceptable that rolling back past stack 1 takes rewritten repos
   offline?** It fails closed, so nothing leaks. But once one repo has been
   rewritten, a rollback that far needs an operator to follow it up.
