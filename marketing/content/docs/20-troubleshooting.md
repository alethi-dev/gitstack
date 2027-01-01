---
title: Troubleshooting
description: What gs means when it refuses a command or prints a banner, and what to run next.
section: reference
order: 20
tags: [troubleshooting, errors, cli]
---

# Troubleshooting

When `gs` refuses a command, it prints what is wrong on a `gs:` line and
the command that fixes it on a `next:` line. This page lists what you may
see, grouped by what you were doing, with what it means and what to do.
Search it for the words gs printed or for the code in parentheses.

## Reading a refusal

A refusal from the server ends with its code in parentheses. When the
refusal is about one review, the line starts with that review's id:

```text
gs: R8: needs 2 more LGTMs (0 of 2) (no_lgtm)
next: ask a writer or owner to run gs review approve R8
```

A refusal from gs itself has no code on the line:

```text
gs: local manifest diverged from server
  next: gs sync
```

In most states that block writes, `gs status` prints the same text as a
banner starting with `!`. Under `--json`, every failure ends
with an envelope that carries the code, gs's own codes included:

```json
{"error":{"code":"manifest_diverged","message":"local manifest diverged from server","hint":"gs sync"}}
```

[CLI conventions](/docs/cli-conventions#json-output-and-errors) describes
the envelope.

Start with the `next:` line. Some fixes need a repo owner or a decision
about whose commits to keep, and the entries below say so.

## Work paused mid-operation

A conflict pauses the command that hit it. Until you finish or abort, every
gs write verb refuses with the paused command's `next:` line.

| What you see | What it means | What to do |
| --- | --- | --- |
| `rebase paused on conflict` (`rebase_conflict`) | A [`gs commit`](/docs/commits-and-syncing#gs-commit) or [`gs amend`](/docs/commits-and-syncing#gs-amend) in the middle of the stack rebased the reviews above it and hit a conflict. | Resolve the files, `gs add <files>`, then `gs commit --continue` or `gs amend --continue`, as the `next:` line says. `--abort` puts the stack back. |
| `rebasing the stack onto main hit a conflict` | A [`gs sync`](/docs/commits-and-syncing#gs-sync) replayed your stack onto the moved base, and a commit conflicts with it. | Resolve, `gs add <files>`, `gs sync --continue`. `gs sync --abort` restores the branch. |
| `rebase in progress` (`rebase_in_progress`), `sync in progress` (`sync_in_progress`), `revert in progress` (`revert_in_progress`) | You ran another write verb while a commit, amend, sync or revert is paused. A paused commit or amend says `rebase in progress`; sync and revert name themselves. | Run the command on the `next:` line: `gs commit --continue`, `gs amend --continue`, `gs sync --continue` or `gs revert --continue`. |
| `conflict resolution is not staged: two.txt` | You ran `--continue` before staging a resolved file. | `gs add` the files it names, then `--continue` again. |
| `picking 1a2b3c4 hit a conflict in api.go` (`pick_conflict`), or `pick in progress` (`pick_in_progress`) | A [`gs pick`](/docs/commits-and-syncing#gs-pick) paused on a conflict or on a commit hook that refused the commit. | Resolve, `gs add <files>`, `gs pick --continue`. `gs pick --abort` puts the branch back as it was before the pick. |
| `reverting R3 hit a conflict (later work changed the same lines)` | `gs revert` could not undo a landed review cleanly. | Resolve, `gs add <files>`, `gs revert --continue`, or `gs revert --abort`. |
| `bisect in progress (started on add-billing); gs write verbs would act on the commit the bisect checked out` (`bisect_in_progress`) | A [`gs bisect`](/docs/stacks-and-navigation#gs-bisect) has HEAD on a commit it picked. | Finish the bisect, then `gs bisect reset` to return to the branch it started on. |

## Committing and moving around

| What you see | What it means | What to do |
| --- | --- | --- |
| `HEAD is not at any review tip - committing here would corrupt the stack` (`not_at_review_tip`) | HEAD is on a commit inside a review, not at a review's last commit or the branch tip, so a new commit would split that review. | `gs top` to go back to the top of the stack, or [`gs checkout`](/docs/stacks-and-navigation#gs-checkout) the review you meant to change. |
| `no staged changes to commit (run 'gs add <files>' first)` | `gs commit` doesn't stage anything for you. | `gs add <files>`, then commit. |
| `the pre-commit hook failed (exit status 1)`, or the same for `commit-msg` | One of the repo's [git hooks](/docs/commits-and-syncing#git-hooks) refused the commit. Nothing was committed. | Fix what the hook printed, `gs add` the fix, and commit again. |
| `no commits to review - every commit on this branch is already covered by a review` (`no_uncovered_commits`) | [`gs review create`](/docs/reviews#gs-review-create) found no commits above the top review. | Commit first, or use `gs commit --review -t "..."` to commit and carve in one step. |
| `main has no commits yet, so there is nothing to stack reviews on` | The repo was created empty. | [`gs repo seed`](/docs/repo-lifecycle#gs-repo-seed) gives `main` an empty first commit and moves your branch onto it. |

## Push refusals

| What you see | What it means | What to do |
| --- | --- | --- |
| `uncommitted changes are not pushed` (`uncommitted_changes`) | [`gs push`](/docs/commits-and-syncing#gs-push) pushes commits, and the tree has changes that aren't in one. | Commit them first. If they are meant to stay local, run `gs push --allow-dirty`: it pushes the commits and leaves the files as they are. |
| `local manifest diverged from server` (`manifest_diverged`) | Another clone, a teammate or an agent changed this stack on the server since this clone last pushed or synced. | `gs sync`. See [The stack changed somewhere else](#the-stack-changed-somewhere-else) when it refuses. |
| `you have read access to dana/payments, but pushing to it needs write access` (`forbidden`) | Your account can read this private repo and can't push to it. | Ask an owner of the repo for write access. |
| `last push was rejected; local and remote are out of sync` (`push_rejected`) | The server refused the last push, and gs holds back further writes until the clone is reconciled. | `gs sync`, then push again. |
| `remote moved under you`, `force-with-lease rejected: remote ref changed` (`remote_moved`) | The branch moved on the server after this clone fetched it. | `gs sync`, then push again. |
| `1 commit above R4 is in no review, and the server takes a change to the stack only when every commit on the branch is in one; nothing was pushed` (`uncovered_above_stack`) | You changed the stack (an amend, a split, a restack) while commits above the top review were not carved yet. | `gs review create -t "<title>"` carves them into a review on top and pushes everything. |
| `refusing direct push to refs/heads/main: use gs submit` | You committed on the base branch. Changes reach it by landing a review. | See [You committed on main](#you-committed-on-main). |
| `push rejected: acme/web is archived, so it is read-only` (`repo_archived`) | An owner archived the repo. Nothing can be pushed, reviewed or landed. | Only a repo owner can run `gs repo unarchive` ([archive and unarchive](/docs/repo-lifecycle#gs-repo-archive-and-gs-repo-unarchive)). Ask one if the repo should be writable again. |
| `push rejected: this name now belongs to another repo, and your branch shares no history with it` (`unrelated_history`) | The repo this clone came from was renamed, and a new repo took its old name. | Run the `gs remote set-url origin <url>` the refusal prints ([reusing a renamed repo's name](/docs/repo-lifecycle#reusing-a-renamed-repos-name)), then push again. |
| `--fixes ENG-12: no issue tracker of this repo uses that prefix (its prefixes: #, I)` (`issue_prefix_unknown` or `issue_ref_invalid`) | The stack names an issue reference no tracker of the repo answers to. | `gs stack fixes remove ENG-12`, then add the right one with [`gs stack fixes add`](/docs/stacks-and-navigation#gs-stack-fixes). |
| `release is managed on GitHub (.gitstack/policy.toml [mirror] github_managed); push it there` (`github_managed`) | The repo's policy says GitHub owns that branch, and GitStack only follows it. | Push that branch to GitHub. |
| `push rejected: the trial of private repos for this namespace ended, so this repo is read-only` (`trial_ended`), or `push rejected: this namespace is over its plan limits and is read-only` (`plan_read_only`) | The namespace's plan no longer covers the repo. | See [Billing and plans](/docs/billing-and-plans#when-a-plan-lapses-or-you-downgrade). |
| `gs-history-rewritten: this push contains commits the owner removed` (`history_rewritten`) | An owner [rewrote the repo's history](/docs/removing-content-from-history) after you cloned it, and your branch is on the old commits. | `gs sync`, then push again. It needs gs 0.25.0 or newer; with an older one, `gs update` first. |
| `gs-file-removed: this push contains a file the owner removed` (`file_removed`) | Your commits hold a file a rewrite took out of the repo. | Take the file out of your commits and push again. If it belongs in the repo, an owner can allow it under **History rewrites** in the repo's settings. |
| `tag_unlanded`, `tag_exists` | A tag must name a landed commit, and tags never move. | See [gs tag](/docs/landing-and-cleanup#gs-tag). |

### The stack changed somewhere else

`gs sync` takes the server's version of the stack when this clone has
nothing the server lacks. When this clone does have commits the server
never saw, sync refuses rather than drop them:

```text
gs: refusing to reset ts-feature to 261f8b3ceecd: it would discard 1 committed local commit(s) not on the server:
  156218f add four
  next: gs sync --take-remote   (takes the server's stack; your commits are kept under refs/gitstack/backup/ts-feature/)
```

The list names only commits the server has no record of, so older versions
of your reviews, which the server keeps, never show up in it. Take the
server's stack, then pick the listed commits back on top:

```bash
gs sync --take-remote
# took the server's stack; your local commits are kept at refs/gitstack/backup/ts-feature/1796768254
# next: gs pick 156218f, then gs push
gs pick 156218f
gs push
```

Copy the `gs pick` line that sync prints. It lists every commit to bring
back, in order.

A split, fold or reorder that you never pushed reads differently:
`your stack has a change the server has not seen (adds R9)`.
`gs sync --discard-local-edits` adopts the server's stack and drops that
change. Redo it afterwards, and `gs review abandon` any review the refusal
names.

### You committed on main

A commit made on the base branch can't be pushed there. Move it onto a
branch of its own and carve it into a review:

```bash
gs switch -c fix-typo
gs sync
gs review create -t "docs: fix the typo"
```

If you already tried to push `main`, the new branch inherits that refused
push, and `gs sync` clears it. Once the review lands, `gs cleanup` returns you to `main` and
resets it to the server's copy, since your commit is there now. Until
then, `gs sync` on `main` refuses with
`local main has diverged from origin/main and carries commits not present upstream`.

## Sync problems

| What you see | What it means | What to do |
| --- | --- | --- |
| `you have uncommitted changes` | [`gs sync`](/docs/commits-and-syncing#gs-sync) rebases, so it needs a clean tree. | Commit the changes, or `git stash` them, then sync. |
| `HEAD is detached at 1a2b3c4, which is not a commit of add-billing's stack` (`detached_head`) | HEAD is off the stack, so sync has no review to return you to. | `gs top`, then `gs sync`. |
| `R2 landed on the server, but this branch's copy of it has changes main does not have; sync will not drop them` | Your branch's copy of a review has changes that didn't land with it. | `gs checkout R2` and `gs amend` it to match what landed, carrying the extra change in a review above it, then `gs sync`. |
| `the manifest slot holds an unpushed stack for other-branch; syncing add-billing would overwrite it` | Another branch in this clone has stack changes that were never pushed. | `gs checkout other-branch && gs push`, then sync here. |
| `the stack was rebased onto main locally, but pushing failed: ...` | The rebase worked and the push after it didn't. | `gs push`. |
| `needs rebase: R4 (conflicts: api.go)` after a land, or a review flagged `needs_rebase` after [`gs review rebase`](/docs/reviews#gs-review-rebase) or a land that conflicted with the base | The server rebased the reviews above a land or onto a new base, or tried to land the review onto a moved base, and one of them conflicts. | `gs sync`. It replays that review and the ones above it, and pauses on the conflict for `gs sync --continue`. |
| `base release/1.x no longer exists; retarget with gs review rebase --stack --onto <branch>` | The branch the stack lands into was deleted. | `gs review rebase --stack --onto <branch>`, then `gs sync`. |

## Submit (land) refusals

A refused [`gs submit`](/docs/landing-and-cleanup#gs-submit) lands nothing.
It may still mark the review and the ones below it ready for review, and
then it prints `R4 and the reviews below it are now ready for review`.

| What you see | What it means | What to do |
| --- | --- | --- |
| `needs 2 more LGTMs (0 of 2)` (`no_lgtm`) | The [landing policy](/docs/writing-a-landing-policy) asks for more approvals than the review has. | Ask a writer or owner other than the author to [`gs review approve`](/docs/feedback-and-approvals#gs-review-approve) it. |
| `approved R5 (doesn't count toward landing: you have read access)` | On a public repo anyone may LGTM, and the review page shows it, but only a writer's or owner's LGTM counts toward the policy. | Nothing is wrong. Ask a writer or owner to approve. |
| `waiting on requested reviewers: dev2` (`reviewers_pending`) | The policy asks every requested reviewer to approve. | Ask them to approve. A repo admin can drop one who no longer needs to with `gs review reviewers R<n> --remove dev2` ([reviewers](/docs/feedback-and-approvals#gs-review-reviewers)); the review's author can't while the policy returns `reviewers()`. |
| `changes to owner-controlled .gitstack policy require an owner LGTM` (`owners_approval_required`) | The review changes `.gitstack/policy.star`, `.gitstack/policy.toml` or the CLA file, or the policy asks for an owner. | A repo owner other than the author approves it. |
| `policy_invalid` | `.gitstack/policy.star` or `.gitstack/policy.toml` on the base branch is broken, and the message names the file and line. | A repo owner lands the fix. See [Failures](/docs/policy-star#failures). |
| `policy_blocked` | The policy's `block()` stops the review, with a message saying why. `this review's policy.star fails` means the review's own edit to the script is broken. | Change the review as the message says. For a broken script, fix it and run `gs policy check`. |
| `the landing policy needs the stack to name an issue` (`issue_required`) | The repo's policy requires every stack to name an issue. | `gs stack fixes add <ref>`, then submit again. |
| `required checks are failing` (`checks_failed`), or `required checks failed on R4 (1a2b3c4): build` | A check the policy requires failed on the commit being landed. | Fix it, push, and submit again. |
| `required checks are still running` (`checks_pending`), `checks started on R4` | The checks haven't finished. | No action needed. `gs submit` waits and lands once they pass. With `--no-wait` it returns at once; submit again later, or `gs stack automerge on`. |
| `required checks have not reported for this review tip` (`checks_missing`) | No result for the commit being landed. | See [Checks that never report](#checks-that-never-report). |
| `policy broken: no builder named triage-bot` (`checks_missing`) | The policy asks for a check that no builder of the repo can run. | A repo owner adds the builder in the repo's settings or fixes the policy ([policy.star](/docs/policy-star#failures)). |
| `review R4 conflicts with the moved base branch; rebase and push` (`behind_base`) | See [Conflicts with the base](#conflicts-with-the-base). | `gs sync`, resolve, submit again. |
| `GitStack no longer lands with a merge commit` (`merge_kind_removed`) | History on every base branch is linear. | Land with `--squash` (the default) or `--rebase`. |
| `@eve hasn't agreed to CLA.md` (`cla_required`) | The repo asks contributors to agree to a CLA, and this one hasn't. | The contributor agrees on the review page or with `gs cla agree`. See [Agree to the CLA](/docs/contributing-through-a-lane#agree-to-the-cla). |
| `a commit is authored ..., which isn't the contributor's or a maintainer's` (`cla_author_mismatch`) | A commit's author email isn't one of the contributor's accounts. | The contributor fixes the email with `gs amend --reset-author --no-edit` and pushes. |
| `only a repository owner or site admin may skip required checks` (`checks_override_forbidden`) | `--skip-checks` is an owner's emergency override. | Get the checks green, or ask a repo owner. |
| `landed; your local checkout was not updated (uncommitted changes)` | The land went through, and gs exits 0. Bringing your clone up to date afterwards needs a clean tree. | Commit or stash, then `gs sync`. Don't submit again. |

### Conflicts with the base

A stack lands even after its base branch moves: the server replays each
review onto the new base. Only a conflict between the review's changes and
the base's stops it:

```text
gs: R4: review R4 conflicts with the moved base branch; rebase and push (behind_base)
conflicting files: two.txt
next: gs sync   (rebases the stack onto the moved base; resolve, gs add <files>, gs sync --continue), then submit again
```

`gs sync` rebases the stack onto the base and pauses on the conflict.
Resolve it, `gs add` the files, run `gs sync --continue`, which pushes, and
then submit again.

The refused land also flags the review as needing a rebase. Its page and
`gs stack` show it, and every land until your push, an automerge's
included, is refused with `needs_rebase`. The push clears the flag, and a
stack with automerge on then lands by itself.

### Checks that never report

When the checks a land needs haven't run on its top commit, `gs submit`
asks the repo's builders for them, prints `checks started on R4`, waits for
them, and lands once they pass. That covers a review below the top of the
stack too. A `checks_missing` refusal that still comes back has one of
these causes:

- `The GitHub mirror is behind: the mirror has ..., the forge has ...`
  means GitHub never received the commit, so a CI that runs on GitHub
  can't test it. Run `gs repo resync-github`, then submit again.
- The checks were asked for and ended without a result, such as a run that
  was cancelled. [`gs checks <commit>`](/docs/reviews#gs-checks) shows each
  check's state with a link to its run. Re-run it at the builder, then
  submit again.

Don't reach for `--skip-checks` in either case. It lands commits no CI has
seen, and it is an owner's override for an emergency.

## GitHub mirror problems

These come from repos with a GitHub mirror. `gs repo mirror-status` shows
where each branch stands on both sides
([mirror-status](/docs/repo-lifecycle#gs-repo-mirror-status)).

| What you see | What it means | What to do |
| --- | --- | --- |
| `The repo's history was rewritten, and GitHub does not have the new one yet` (`rewrite_github_open`) | GitHub refused the force push of a [rewritten history](/docs/removing-content-from-history#after-the-switch). Lands and fetches from GitHub wait for it. | A repo owner allows the GitStack app past the rule the message names, then runs `gs repo rewrite-history retry`. |
| `GitHub has not received this commit yet; the push is on its way` (`mirror_pending`) | Only with `--no-wait`. The push to GitHub hasn't finished. | `gs submit` again without `--no-wait`. It waits for the push, then for the checks. |
| `GitHub's main kept moving while this land pushed to it (3 attempts). Nothing was landed. Run gs submit again.` (`mirror_moved`) | Someone kept pushing to GitHub's base branch during the land. | Run the same `gs submit` again. |
| `GitHub's main (...) and GitStack's main (...) have diverged` (`mirror_diverged`) | The two copies of the base branch each have commits the other lacks, or GitHub's was moved back. Nothing was landed. | See [When GitHub and GitStack disagree](#when-github-and-gitstack-disagree). |
| `GitHub's main (...) has commits that change owner-controlled .gitstack files` (`mirror_owner_files`) | Someone changed the landing policy on GitHub, and GitStack takes that only from a repo owner. Nothing was landed. | A repo owner checks the change and runs [`gs repo pull-github --accept-owner-files`](/docs/repo-lifecycle#gs-repo-pull-github), then you submit again. |
| `warning: the land is on GitStack, but GitHub does not have it yet.` | The land happened and the push to GitHub failed. gs exits 0. | Don't submit again. `gs repo resync-github` retries the push. If GitHub refused it (a protection rule, missing permissions), that has to be fixed on GitHub first. |
| A branch shows `moved` in `gs repo mirror-status` | Someone pushed to that branch on GitHub directly, and GitStack leaves it alone. | Pick a side: `gs repo pull-github --force <branch>` keeps GitHub's, `gs repo resync-github --force <branch>` keeps GitStack's. Either one drops the other side's commits on that branch, so check both first. Only a repo owner can pull. |

### When GitHub and GitStack disagree

`mirror_diverged` names both commits and the command that keeps GitStack's
copy:

```text
GitHub's main (4d5e6f7) and GitStack's main (1a2b3c4) have diverged: each has commits the other lacks, so GitHub would refuse this land. Nothing was landed. To keep GitStack's main, run gs repo resync-github --force main; it drops the commits only GitHub has, so bring those over as a review first. gs repo mirror-status shows both sides.
```

`gs repo resync-github --force main` overwrites GitHub's `main` with
GitStack's, and whatever only GitHub had is gone from that branch. Any
writer can run it, so check with the repo's owners before you do. Look at
what GitHub has first and bring anything worth keeping over as a review.

## Lanes and contributions

On a public repo you can't write, your stacks go to your own lane
([Contributing through a lane](/docs/contributing-through-a-lane)).

| What you see | What it means | What to do |
| --- | --- | --- |
| `you do not have write access to acme/web, so you cannot push refs/heads/fix.` (`lane_only`) | A plain branch push from someone without write. | `gs submit` sends your stack to your lane. |
| `acme/web is private; lanes are only on public repositories` (`lanes_private`) | Lanes exist only on public repos. | Ask a maintainer for access. |
| `acme/web takes lane stacks only from vouched contributors.` (`vouch_required`) | The repo takes contributions only from accounts on its trust list. The next line names the entry a maintainer would add and where to ask. | Ask there. Only a maintainer can add you ([Vouching for contributors](/docs/vouching-for-contributors#what-it-gates)). |
| `the maintainers of acme/web denounced you in VOUCHED.td` (`vouch_denounced`) | The maintainers listed the account as denounced. | No gs command gets past it. Take it up with the maintainers. |
| `the trust list of acme/web could not be read; retry in a moment` (`vouch_unavailable`) | The server couldn't read the list. | Retry the same command. |
| `the maintainers of acme/web blocked you` (`blocked`) | The maintainers blocked the account. | Nothing local will fix it. |
| `you have 10 open lanes in this repository, the most one contributor may have.` or `your open lanes in this repository would hold ... of unlanded changes.` | A contributor's lanes are capped per repo. | Abandon the reviews of a lane you no longer need (`gs review abandon`), or ask a maintainer to land one. |
| `needs CI approval` in `gs stack` | A lane's CI runs only after a maintainer approves it, and each new patchset needs a new approval. | Wait for a maintainer ([approving CI](/docs/taking-contributions#approve-ci-for-a-contributors-change)). |
| `fix was changed on the server by ..., and this clone has 1 commit(s) it never pushed` | A maintainer pushed to your lane while you had unpushed work. | `gs sync --take-remote` takes their patchset and keeps your commits under `refs/gitstack/backup/`. Bring them back with `gs pick`, as in [The stack changed somewhere else](#the-stack-changed-somewhere-else). |

## Sign-in and profiles

| What you see | What it means | What to do |
| --- | --- | --- |
| `not logged in; run gs login first` (`not_signed_in`) | No credentials for the profile gs picked. | [`gs login`](/docs/repo-lifecycle#gs-login). |
| `... - run gs login if your session expired` (`token_rejected`) | The server refused the saved token. | `gs login` again. |
| `profile "work" (from GS_PROFILE) does not exist` (`unknown_profile`) | `--profile`, `GS_PROFILE` or the repo's pin names a profile this machine doesn't have. | `gs login --profile work`, or `gs auth list` to see the ones you have. |
| `no profile signs in to https://git.example.com, this repository's server` (`no_profile_for_remote`) | This clone's origin is a GitStack server none of your profiles signs in to. | `gs login --server <url> --profile <name>`, or pin a profile with `gs auth use <name> --repo`. |
| `profiles work, personal all sign in to https://gitstack.sh, this repository's server` (`ambiguous_profile`) | More than one profile could answer for this clone. | Pin one: `gs auth use <name> --repo` ([auth profiles](/docs/configuration-and-files#auth-profiles)). |
| `cannot reach the gitstack server at ...` (`server_unreachable`) | The connection failed. The message says how: refused, timed out, a name that doesn't resolve, or blocked by a sandbox or firewall. | `gs status --remote` shows the server and branch this clone uses. |

## Version mismatches

gs and the server each need the other to be recent enough
([gs and the server](/docs/self-host-upgrades#gs-and-the-server)).

| What you see | What it means | What to do |
| --- | --- | --- |
| `this server needs gs 0.20.0 or newer, and this is gs 0.18.2. Upgrade gs to continue: gs update` (`client_upgrade_required`) | The server no longer serves this gs. | Upgrade gs with [`gs update`](/docs/cli-conventions#gs-update). If an agent sees this, it should tell you rather than upgrade gs on its own. |
| `the server at ... runs GitStack 0.19.0, and this gs (0.21.0) needs a server running 0.20.0 or newer. Ask the server's admin to upgrade it` (`server_upgrade_required`) | This gs is newer than the server supports. Nothing local is wrong. | Tell the server's admin. Retrying or syncing won't help until the server is upgraded. |
| `gs 0.22.0 is available (you have 0.21.0).` | A nudge, not a refusal. | `gs update` when it suits you. |
| `manifest: parse: ... unknown field "base"` or `cannot unmarshal string into Go struct field Manifest.fixes of type int` | Another machine wrote this stack with a newer gs than yours. | `gs update` on this machine, then retry. |
| `R3 would carry 4 commits from main that are not on release/1.x; upgrade gs and run gs sync` | An older gs restacked a stack that lands into another branch onto the default branch. | `gs update`, then `gs sync`. |

## Review storage unavailable

```text
gs: the server's review storage is unavailable, so reviews cannot be read or changed right now; try again in a few minutes
```

The server can't reach the database that holds reviews, comments and
approvals (`review_storage_unavailable`). A push says
`the server's review storage is unavailable, so it refused the push; nothing was pushed`.
Clones, fetches and plain branch pushes still work. Nothing in your clone
is wrong: wait a few minutes and run the same command again. Don't
`gs sync`, force a push, or restructure the stack to get around it.

If you run the server, see
[The database is unavailable](/docs/self-host-operations#the-database-is-unavailable).
