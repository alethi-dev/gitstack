---
name: gitstack
description: Use when staging, committing, amending, branching, pushing, rebasing, splitting work for review, landing changes, or responding to review comments in a repo that might be backed by GitStack (the gs CLI), and when unsure whether a repo is gitstack-backed — the skill contains the detection check. Also use when reading or editing a GitStack repo with no clone (gs repo cat, search, get, commit), and whenever tempted to run a raw git command that writes (add, rm, mv, commit, rebase, push, checkout, reset, cherry-pick, bisect, restore, stash) in such a repo.
---

# Using GitStack (gs)

## Overview

GitStack is a stacked-review forge. A branch holds a stack of **reviews**; each review covers a contiguous slice of commits. A manifest (`.gitstack/branch-reviews.json` plus a server-side copy) records every review's tip SHA, and every `gs` write verb keeps it consistent — including automatically rebasing the reviews above you when you edit mid-stack.

**`gs` is the only write path to commits, branches, and refs. Raw git is read-only** (working-tree-only `git restore`/`git stash` are the one sanctioned exception — see the Iron Rule). A raw `git commit`, `git rebase`, or `git push` moves SHAs the manifest still points at; the stack silently corrupts and later gs verbs fail or mislabel slices.

## Gate: confirm the repo is gitstack-backed FIRST

Before applying anything else in this skill, run the detection check from the repo:

```bash
root=$(git rev-parse --show-toplevel 2>/dev/null) && \
  { [ -d "$root/.gitstack" ] \
    || grep -qsE '^/?\.gitstack(/\*?)?$' "$root/.gitignore" \
    || git for-each-ref refs/gitstack/ | grep -q . ; } \
  && echo gitstack || echo not-gitstack
```

Any one signal proves it:

| Signal | Meaning |
|---|---|
| `.gitstack/` dir at the repo root | a gs verb has already run in this clone |
| `.gitstack` line in the committed `.gitignore` | committed by users or written by older gs versions — survives fresh clones only when committed |
| any ref under `refs/gitstack/` | local manifest ref from a prior `gs push`/`gs sync` |

All three absent but you still suspect gitstack (e.g. a brand-new clone)? Fall back in order:

1. Compare the origin host (`git remote get-url origin`) against the `server` in `~/.config/gs/config.toml` — a match means gitstack (only works where gs is set up).
2. Check landed history for the server's committer: `git log --format='%cn %ce' -20` on the default branch — server-created land commits carry the deployment's committer identity (default `gitstack-server` / `server@gitstack`; deployments can override it).
3. With network access: `git ls-remote origin 'refs/gitstack/*'` — any output is proof positive (the server keeps stack manifests and patchset pins under that namespace).

Still unsure after all of these → ask the user; don't guess.

**`not-gitstack` → STOP.** Nothing below applies; use normal git conventions. Never point gs verbs at a non-gitstack remote (e.g. GitHub).

**`gitstack` → everything below is mandatory.**

## The Iron Rule

Every state-changing operation goes through `gs`. **Violating the letter of this rule is violating its spirit.**

| Never run | Run instead |
|---|---|
| `git add` | `gs add <pathspec>` |
| `git rm` / `git mv` | `gs rm <pathspec>` / `gs mv <source> <destination>` |
| `git commit` | `gs add ... && gs commit -m "..."` |
| `git commit --amend` / `--fixup` | `gs amend` |
| `git rebase` (any form, incl. `-i`, `--autosquash`) | `gs amend`/`gs commit` mid-stack (they rebase downstream for you), or `gs review rebase` for base moves |
| `git push` (any flags) | `gs push` |
| `git checkout` / `git switch` | `gs checkout` / `gs switch` |
| `git branch -d` / `git branch -D` | `gs cleanup <branch>` (landed) or `gs cleanup <branch> --discard-unlanded` (a junk branch whose content never landed) |
| `git cherry-pick` | `gs pick <rev>...` (see "Bringing a commit over") |
| `git reset` / `git merge` | restructure with `gs review split/fold/reorder`; navigate with `gs checkout` / `gs top` |
| `git bisect` | `gs bisect <args>`, ended by `gs bisect reset` (see "Finding a regression") |
| `git revert` (to undo a LANDED review) | `gs revert <review-id>...` / `gs revert --branch <name>` — forward-reverts landed reviews as a new stack you land normally (see "Reverting a landed review") |
| `git tag <name>` / `git push --tags` / `git push origin <tag>` | `gs tag <name> [<rev>]` makes the tag and pushes it (`-m <msg>` annotated, `-s` signed); `gs tag -d <name>` deletes it (repo owners). A tag names a landed commit and never moves: tag `origin/<default>` or another landed commit, and on a stack commit the server refuses (`tag_unlanded`) and gs prints the fix |
| `git worktree add` / `git worktree remove` | `gs worktree add <branch>` / `gs worktree remove <branch>` — raw `worktree add -b` creates the branch outside gs; raw removal judges safety by ancestry, which squash-landing breaks |
| `git clone` / `git init` | `gs clone` / `gs init` |

Read-only forms are fine — they can't touch the manifest: `gs diff`, `gs log`, `gs show`, `gs blame`, `gs grep`, `gs fetch`, and read-only `gs remote` forms pass through to git (so does `gs remote set-url <name> <url>`, which only re-points a clone, as at a renamed repo), and plain read-only git (`rev-parse`, `for-each-ref`, `ls-remote`, `cat-file`, `tag -l`, `describe`) is allowed too. Prefer `gs status` over `git status` (it adds stack position and recovery state), and use `gs status --remote` for remote branch diagnostics.

**Working-tree-only writes are the one sanctioned raw-git exception.** `git restore <file>` and `git stash` touch neither commits nor the manifest, and gs has no verbs for them — typing `gs restore` or `gs stash` prints exactly this guidance. Two cautions: never `git stash --all` (it stashes `.gitstack/`, the manifest itself), and for a whole-tree discard when returning from a mid-stack checkout, `gs top --discard` does it natively (tracked files only). Typing any other blocked verb as `gs <verb>` (`pull`, `rebase`, `merge`, `reset`, `cherry-pick`) prints the right gs replacement.

**No exceptions:**
- Not "git add is just staging anyway" — use `gs add`.
- Not "fixup + autosquash is how stacked-diff tools work" — that is exactly the move that corrupts the manifest here. Mid-stack edits are `gs checkout rN` + `gs amend`.
- Not "I'm in a hurry, `git push --force` will work" — `gs push` already force-with-leases automatically when history was rewritten. If `gs push` refuses, it prints the recovery command; run that instead.
- Not "gs has no verb for this, so raw git just this once" — outside the working-tree-only exception above, it almost certainly does have one (try the verb as `gs <verb>` and read the guidance), or your gs binary is outdated — check `gs version` against the server's upgrade nudge. Otherwise stop and ask the user.

## How we write code here — read this twice

This is the working agreement for ALL code, not a style preference:

**Every change is a stack of small, well-labeled reviews on one branch.** Never one monolithic commit; never an unlabeled pile of commits. Slices are carved for the *reviewer's comprehension*:

1. **One idea per review.** A reviewer should hold the whole slice in their head. Typical seams: data model → service logic → API surface → UI wiring. Also: mechanical rename separate from behavior change; test scaffolding separate from the feature it tests.
2. **Reviews do NOT need to build or pass tests individually.** Reviews land bottom-up in batches we choose, so only the *batch boundary* must be green. It's fine for R1 to add a function nothing calls yet, or for R2 to call an endpoint that R3 registers. Standalone-buildable slices are welcome when natural — never contort a readable narrative to make every slice compile.
3. **Label every review for the reviewer.** Specific, content-first titles:
   - Good: `billing: subscription model + migrations`, `billing: proration service`, `billing: POST /api/billing endpoint`, `billing: settings UI`
   - Bad: `part 1`, `more changes`, `fixes`, `WIP`
4. **Commits are the carving material.** Each commit should be one coherent step — `gs stack --commits` numbers them and split points anchor to them. Commit as you finish each step; don't accumulate a day of work into one staging dump.
5. **Describe the stack.** `gs stack describe -m "..."` — a few Markdown sentences on why the stack exists and how it lands, written simple, concise, and clear (shape and example under "Stack description" below), and updated as reviews land. Reviewers read it before any review; never push a multi-review stack without one.

When a feature is "done", the deliverable is not the diff — it's the readable stack.

## The canonical flow

```bash
gs switch -c add-billing                     # new branch (NOT git checkout -b)

# Commit in steps as you work — each commit one coherent change:
gs add internal/billing/model.go migrations/0042_billing.sql
gs commit -m "billing: subscription model"
gs add internal/billing/plan.go
gs commit -m "billing: plan catalog"
gs add internal/billing/proration.go
gs commit -m "billing: proration service"
gs add internal/api/billing.go internal/api/routes.go
gs commit -m "billing: POST /api/billing"    # handler not wired into UI yet — fine
gs add ui/widgets/billing.tsx
gs commit -m "billing: settings UI"

gs stack --commits                           # numbers commits c1 (oldest) .. c5 (newest)

# Carve bottom-up. Ranges are git revspecs: A..B = after A, through B inclusive.
# create pushes for you; the create that reaches the branch tip pushes the
# manifest and allocates patchset 1 for every review carved (mid-stack carves
# print "push deferred" until then). --no-push restores the manual flow.
gs review create HEAD~5..HEAD~3 -t "billing: subscription model + plan catalog"  # c1+c2
gs review create c2..c3 -t "billing: proration service"                          # just c3
gs review create c3..c4 -t "billing: POST /api/billing endpoint"                 # just c4
gs review create -t "billing: settings UI"   # no range = all remaining uncovered (c5)
                                             # reaches the tip → pushes; R1..R4 patchset 1
gs stack describe -m "Customers currently cannot pay us: there is no billing at all. This stack adds the first billable path: store what plan a customer is on, compute fair mid-cycle charges, expose an endpoint to change plans, and give users a settings page for it. Model -> proration -> API -> UI, bottom-up; lands as one batch."
gs stack                                     # verify the stack reads like a story
```

Carve-as-you-go variant for long-running work: at each natural checkpoint, bare `gs review create -t "title"` (sweeps all uncovered commits and pushes), continue. For a single-commit review at the top there's a one-step form (it carves and pushes too, allocating patchset 1 — unless the tree still has other uncommitted work, which defers the push to a manual `gs push`):

```bash
gs commit -m "billing: POST /api/billing" --review -t "billing: POST /api/billing endpoint"
```

Already have clean commits but nothing carved? Run `gs stack --commits` and carve them bottom-up with `gs review create <range> -t "..."`, as in the flow above.

### Git hooks

`gs commit` and `gs amend` run the repo's `pre-commit`, `prepare-commit-msg`, `commit-msg` and `post-commit` hooks as `git commit` does (found through `core.hooksPath` or the git dir's `hooks` folder). Expect a commit to run linters or formatters, and expect what `pre-commit` stages to land in the commit. A failing `pre-commit` or `commit-msg` stops the commit with `the <hook> hook failed`; nothing is committed. Fix what the hook reports, `gs add` the fix, and commit again. `--no-verify` (`-n`) skips those two hooks, but never reach for it to get past a failing hook unless the user says to. Hooks run once, for your commit only: restacks, `gs sync`, `--continue` and revert never run them, and `gs repo commit` has no local hooks.

### Linking issues (`--fixes`)

`gs review create --fixes I12` (repeatable; also on `gs commit --review`) declares that the **stack** fixes issue I12. A reference is the tracker's prefix and the issue's key: `I12` is a GitStack issue, `#12` a GitHub issue, and a repo's other trackers have prefixes of their own (`ENG-12`); a bare number means `#12`. Quote `#12` in a shell (`--fixes '#12'`), where `#` starts a comment. The link is branch-scoped, not per-review: declaring it on any one review is enough, and `gs stack` shows the linked issues with each tracker's prefix as it is now. A push that adds a reference whose prefix no tracker of the repo uses is refused (`issue_prefix_unknown`), and the refusal lists the repo's prefixes. Nothing changes in a tracker until the stack lands: once every review in the manifest is landed or abandoned and at least one actually landed, each linked issue closes with a back-reference to the landed reviews. A fully abandoned stack closes nothing.

Change a stack's issues after carving with `gs stack fixes`: `gs stack fixes add I12 [#7 ...]` names more, `gs stack fixes remove I12` takes one out (its link goes, and the land will not close it; a link whose close already happened stays as history), and bare `gs stack fixes` lists them. Each edits the stack's fixes and pushes, and a push the server refuses leaves the fixes as they were. Never hand-edit `fixes` in `.gitstack/branch-reviews.json`. When a carve's `--fixes` was refused, `gs stack fixes remove <ref>` is the fix: it takes the reference out and pushes the stack.

References in `--fixes` need gs 0.15.0 or newer on every machine that touches the stack: an older gs fails on its manifest with `cannot unmarshal string into Go struct field Manifest.fixes of type int`. Check `gs version`; the user upgrades with `gs update`.

### Issues (`gs issue`)

A repo's issues come from every tracker it uses: GitStack's own (`I12`), GitHub's when the repo is linked (`#12`), and any other its owner connected. `gs issue` reads and files them through the server, so it works without a clone: every verb takes `--repo <ns>/<name>` (default: the clone's origin).

| Command | Does |
|---|---|
| `gs issue` | the open issues assigned to you |
| `gs issue list [--state open\|closed\|all] [--tracker gitstack\|github] [--mine] [--label bug] [--assignee alice\|none] [--author bob]` | every tracker's issues, newest update first, narrowed by the flags |
| `gs issue show I12` | the issue, its comments, and the stacks that name it with their state |
| `gs issue open I12` | open the issue's page in a browser (it prints the URL too) |
| `gs issue create -t "Flaky login" [-m body \| --body-file f] [--label bug] [--assign alice] [--tracker github] [--template bug_report]` | file an issue in the repo's default tracker (GitStack's unless the owner changed it); `--template` starts from a template in `.gitstack/issue_templates/` (its title prefix, its text when `-m` is empty, its labels) |
| `gs issue start I12 [--branch name]` | in a clone: make a branch named from the issue (`i12-flaky-login`) at the default branch's tip and switch to it; the branch's first `gs review create` or `gs commit --review` carries `--fixes I12` |
| `gs issue comment I12 -m "..."` | comment; `--edit <id> -m "..."` rewrites your comment, `--delete <id>` removes it (ids from `gs issue show`) |
| `gs issue edit I12 [-t "..."] [-m body] [--label +bug] [--label -wontfix] [--assign +alice]` | change the title, body, labels or assignees |
| `gs issue close I12 [--reason completed\|not-planned\|duplicate] [--duplicate-of I4] [-m "why"]` / `gs issue reopen I12` | close (as done by default, `--duplicate-of` as a duplicate of another issue of the repo) or reopen |

Starting work on an issue: `gs issue start I12`, commit, then `gs review create -t "..."`; the create prints `fixes I12 (gs issue start)` and links the stack, so landing it closes the issue. Under `--json`, `create` prints `{"ref","url"}`, ready for `--fixes`, and `show` includes `stacks` (each with `state` open, landed or abandoned), so an agent can see whether someone is already on an issue before starting it. Anyone who can read a public repo may file and comment on GitStack issues; labels, assignees and closing someone else's issue need write, and GitHub issues take writes only from people with write.

### Stack description (`gs stack describe`)

`gs stack describe -m "why this stack exists and how it lands"` attaches a description to the stack as a whole — what a reviewer reads before any single review. Write one for every multi-review stack. It renders as Markdown in the web UI (same support as comments — see "Formatting comments and descriptions"). Omit `-m` to edit in `$EDITOR` prefilled with the current text; `--clear` removes it. It is branch-scoped and server-stored: restructuring never loses it, `gs stack` and the web UI show it, and it retires when the stack fully lands and the branch is cleaned up.

You can write it in the same step as a carve: `gs review create -t "..." --description "..."` (or `--description-file <path>`, `-` for stdin; `gs commit --review` takes both too). The create writes it only when the stack has none yet, so a later create never replaces it; change it with `gs stack describe`.

**Write it simple, concise, and clear.** Open with a plain-language overview a teammate could repeat without reading the code:

1. What was wrong or missing, in plain words.
2. What the stack changes and why that fixes it.
3. How the reviews build on each other and how the batch lands.

Name a technical mechanism only if you explain its effect in the same sentence. Identifiers and SHAs go after the overview, never in it.

Example — instead of `Fixes patchset misclassification when slice diffs shift under rebase`:

> When you fix a review low in a stack, the reviews above it get moved on top of your fix. Their content is unchanged, but the server compared raw diff text, which bakes in line numbers and file version ids, so an unchanged review could look changed and silently lose its approvals. This stack makes the comparison ignore those position markers and double-checks equal-looking diffs by replaying the old change onto the new base. R1 normalizes the comparison, R2 adds the replay check, R3 covers the edge cases with tests. Lands as one batch.

**Update it as reviews land.** The overview is the starting state. After each batch lands, re-run `gs stack describe` keeping the overview and adding one plain sentence per landed review saying what it did:

> Landed so far:
> - R1: the comparison now ignores line numbers and file ids, so a moved-but-unchanged review keeps its approvals.

The description is re-writable any time while the stack is open; it retires when the whole stack has landed and the branch is cleaned up.

### Range syntax (exact)

- `A..B` — git revspec: commits **after A up to and including B**. A must equal the previous review's tip; contiguity is enforced from the second review on (the first review's base is always read as the merge-base, whatever A you pass — so get the first carve's intent right yourself). `c1..HEAD` = everything after c1 through the branch tip.
- `c<n>` — the nth commit on the branch, oldest-first, as shown by `gs stack --commits`. Works as either endpoint (`c2..c4` covers c3 and c4 — left side exclusive). Copy numbers fresh from the branch tip; numbering can drift while detached mid-stack.
- Bare endpoint (`c3`, a SHA, `HEAD~1`) — **just that one commit**. (Changed 2026-06: it used to mean endpoint-through-HEAD; that now requires the explicit `c3..HEAD` form.)
- No range — all uncovered commits above the topmost review.
- `--last N` — same as no range, but errors unless exactly N commits are uncovered (a guard, not a selector).

## Responding to review feedback

Read the threads first; thread IDs are shown as short unique prefixes:

```bash
gs review comments r3 --unresolved
```

**Comment on the topmost review** — fix at the top:

```bash
gs add ui/widgets/login-form.tsx
gs commit -m "billing: add CSRF token to form" --resolves 01H3   # extends R3
gs push                                                          # R3 patchset 2 (extended)
```

Use `gs amend --resolves 01H3` instead when the fix belongs *inside* the existing commit rather than as a new step. `--resolves` is repeatable, expands against the current review's threads, accumulates across commits/amends (surviving a conflicted rebase's `--continue`), and is sent on the next push. Every push that carries resolves — including ones gs makes for you during sync restacks — confirms each outcome: `resolved thread <id>` per success, a warning per failure. Trust those lines, not a later look at the thread list.

**Comment on a lower review — never rebase by hand:**

```bash
gs checkout r2                       # move to R2's tip
# edit files
gs add internal/billing/proration.go
gs amend --no-edit --resolves 01H8   # rewrites R2's commit; everything above rebases automatically
gs push                              # works from anywhere in the stack:
                                     #   R2 patchset N (revised), R3 (rebased), R1 silent
gs top                               # back to the top of the stack
```

- `gs checkout`/`gs switch` are pure navigation and do NOT guard a dirty tree: uncommitted edits ride along to the new position (or git refuses when they'd be overwritten). Commit or stash before navigating mid-stack, so a later `gs amend` can't swallow unrelated edits into the wrong commit.
- `gs amend` mid-stack = replace the commit at HEAD → review classifies **revised** (LGTM resets).
- `gs commit` mid-stack = insert a new commit into that review's slice → **extended** (LGTM resets).
- Reviews above are rebased for you and classify **rebased** → their LGTMs stick.
- Moved all of a higher review's change down into this one? That review is kept as an empty commit, so every review keeps its own tip, and gs prints `R<n> now changes nothing`. `gs push`, then `gs review abandon R<n>`.
- Rebase conflict? Resolve files, then `gs commit --continue` / `gs amend --continue` (or `--abort` to discard).

**Replying without code:**

```bash
gs review reply r2 <thread> -m "done in patchset 2"
gs review resolve r2 <thread>
```

### Formatting comments and descriptions

Comment bodies (inline and review-wide threads, replies) and the stack description are Markdown, rendered in the web UI (the CLI prints the raw text). Full GFM works: fenced code blocks with a language tag get syntax highlighting; tables, task lists, strikethrough, blockquotes, and `<details><summary>` (fold away long logs) all render. Not supported: images (stripped), relative links (absolute http/https/mailto only), and any other raw HTML (sanitized away). Single newlines become hard line breaks — don't re-wrap prose mid-sentence. Use the structure: a fenced snippet or a small table beats a plain-text dump.

Order matters: a reply posted on an already-resolved thread **auto-unresolves it** — including threads a push's `--resolves` just resolved. Reply first, resolve last; don't follow a `--resolves` push with closing replies, or the threads you just resolved reopen and the push looks like it never worked.

## Restructuring the stack

All of these keep server + manifest consistent. Verify with `gs stack` after.

| Goal | Command |
|---|---|
| Review too big | `gs review split r2 --at <c4\|sha\|HEAD~k>` — `--at` becomes the tip of r2; commits above it form a new review (pushes its manifest automatically; `--no-push` defers) |
| Two reviews should be one | `gs review fold r1 r2` (adjacent only; pushes its manifest automatically; `--no-push` defers) |
| Bad title | `gs review retitle r2 -t "better title"` |
| Wrong order | `gs review reorder r2 r1 r3` (full bottom-up order; pushes its manifest automatically) |
| Drop a review | `gs review abandon r3 --reason "superseded"` |
| Base branch moved | `gs sync` (rebases the stack onto its current base and pushes) |
| Stack should land into another branch | `gs review rebase --stack --onto <branch>` (server-side rebase; the branch becomes the stack's base) |

### Bringing a commit over (`gs pick`)

`gs pick <rev>...` applies each commit (from another branch, a landed review, or every commit of an `A..B` range) as a new commit at HEAD, recorded as `gs commit` records it: the original author and message, the repo's commit hooks, and the manifest remap. `-x` appends `(cherry picked from commit <sha>)`.

- At the top of the stack the picks extend the top review, as a plain `gs commit` does; `gs review split` carves them into a review of their own.
- After `gs checkout r2`, the picks are inserted into R2 and the reviews above rebase, as `gs commit` mid-stack does.
- A conflict, or a hook that refuses the commit, pauses the pick: resolve, `gs add <files>`, then `gs pick --continue`. `gs pick --abort` puts the branch, HEAD and manifest back as they were before the first pick.
- A pick whose change is already on the stack is skipped. Merge commits are refused; pick the commits they merged.

### Finding a regression (`gs bisect`)

`gs bisect <args>` passes through to `git bisect` (`start <bad> <good>`, `good`, `bad`, `skip`, `run <cmd>`, `log`). It starts only from a clean tree with no gs operation paused. While it runs, HEAD sits on commits the bisect picks, so gs write verbs and navigation refuse with `bisect in progress`. `gs bisect reset` ends it and returns to the branch it started on.

### Ready for review (`gs stack ready` / `gs stack draft`)

Each stack has a ready line: the reviews at or below it are ready, the ones above it are drafts. A new review starts as a draft, above the line. Only ready reviews ask their requested reviewers to look, show on other people's dashboards, and run their checks; anyone may still comment on or LGTM a draft, and you see your own stack whole.

- `gs stack ready [R<n>]` marks R<n> and every review below it ready (default: the top of the current stack). Run it when the stack, or its lower part, is worth a reviewer's time.
- `gs stack draft R<n>` makes R<n> and every review above it drafts again; the reviews below it stay ready. `gs stack draft` on the bottom review leaves nothing ready.
- Both print one line (`R12 to R14 ready; 2 reviewers notified`); `-v` adds a line per review naming whom it notified. Putting reviews back to ready moments after a `gs stack draft` notifies no one again.
- `gs submit R<n>` raises the line to R<n> if it is lower, even when the land is refused (it prints `R<n> and the reviews below it are now ready for review`). A lane's `gs submit` marks its whole stack ready.
- The line stays with the reviews: a push to a ready review keeps it ready, and a restack keeps what was ready. When the line's review is abandoned or folded, the line drops to the review below it.
- `gs stack` tags each review above the line `draft` and draws a dashed line under the drafts; `--json` keeps the review's state and adds `ready` per review and the stack's `ready_through`.

## Landing

Reviews land bottom-up. Pick a batch whose **top boundary is green** — build/tests pass at that review's tip; reviews inside the batch needn't pass individually:

```bash
gs checkout r2 && go test ./... && gs top   # verify the R1+R2 batch boundary
gs submit r2                                # explicitly land the tested R1+R2 prefix
```

Or land everything: `gs submit --stack` — one atomic operation. The whole stack lands, or, if any review fails a gate (LGTM, checks, needs-rebase), **nothing lands** and the refusal names the blocker. It never lands a partial prefix; to land what's ready below a blocked review, use `gs submit r<n>`.

Or let the server land it: **automerge** lands the whole stack, as one atomic land like `gs submit --stack`, as soon as every review is approved and CI is green. Turn it on only when the user asks for it.

- At creation: `gs review create --automerge` or `gs commit --review --automerge` (on any review; the flag covers the whole stack). It turns on when the stack is pushed, so a mid-stack carve whose push is deferred waits for the carve that reaches the tip.
- Later: `gs stack automerge on` / `gs stack automerge off`; bare `gs stack automerge` reports it, and `gs stack` prints `automerge on`. `--automerge=false` on a create turns it off.
- Automerge never uses the owner bypass: the policy's LGTMs and required checks always apply.

- History on every base branch is linear: a land puts commits on top of the base, never a merge commit. Default strategy is **squash** per review (one commit per review; a review can carry its own default kind). Override with `--rebase` (the review's commits as they are) or `--squash`. `-m/--message` sets the squash commit message of the review you submit; it is refused with `--rebase` or `--stack`. `--merge` is refused (history is linear); a review an older gs created with `--merge` lands as squash.
- Bare `gs submit` targets only the bottom review and never expands the batch silently; to land more, name the batch's top review: `gs submit R<n>`.
- To land only a lower part of a stack, `gs submit R<n>`. When R<n>'s tip has no batch checks yet, the land asks the repo's builders for them there (`checks_started`), and gs waits and lands once they pass.
- `gs review ci R<n>` runs a review's checks without landing, as `gs checks run R<n>` does: the stack's batch checks go to the ready line's top tip, per-review checks to each ready review. Asking again for the same tip asks for nothing new. A draft is refused (`not_ready`; `gs stack ready` first), and so is a repo with no builder (`ci_unavailable`). `gs review ci R<n> --cancel` stops the review's per-review checks and the stack's batch checks at or above it. A GitHub Actions builder runs each request on its own `gitstack/ci/<request id>` branch of the GitHub mirror, deleted once the request finishes, is cancelled or times out (so a push of a branch named `gitstack/ci/...` is refused); other builders get the request directly.
- Approvals follow the repo's landing policy, `.gitstack/policy.star` on the base branch (Starlark: `review(r)` returns requirements such as `lgtms(1)`, `lgtms(1, by = HUMANS)`, `lgtms(1, by = OWNERS)`, `reviewers()` (every requested reviewer who can approve must LGTM), `check("build")`, `signed("CLA.md")`, `block("...")`, `warn("...")`; `if r.touches("src/**"):` scopes a requirement to paths; a top-level `OWNERS_BYPASS = False` stops owners landing unapproved; a top-level `AGENTS_BYPASS = False` stops agent tokens landing unapproved, using the only owner's land, or using `--skip-checks`, refused `agent_cannot_skip_checks`). LGTMs count from writers/owners other than the author; on an org repo every org member counts as a writer, and org owners/admins are repo owners. No policy.star = no LGTM needed, no required checks, owners may land unapproved; a change to an owner-controlled `.gitstack` file still needs an owner's LGTM, except that a repo's only owner may land their own (`next: gs submit RN  (as the only owner, lands without another owner's LGTM)`), even under `OWNERS_BYPASS = False`. `.gitstack/policy.toml` holds only the settings that are not rules or checks (`[prune]`, `[mirror]`, `[issues]`, `[vouch]`); its old `[approvals]`, `cla`, `[checks]`, `[ci]` and `[landing]` keys, and `.gitstack/checks.toml`, are retired: any of them makes the policy invalid, and the error names the policy.star spelling to use instead. `gs policy check` runs the working tree's script against the current stack locally (exit 1 = the script is broken; fix it before pushing). Pushes and LGTMs made with a token from `gs login --agent` count as an agent's, and such a script may ask a human to approve them. An agent token can't approve a review its own account wrote (`agent_own_review`) or approve over or withdraw its person's LGTM (`person_lgtm`); on either refusal, do what its `next:` says and never switch to the person's profile to get past it. A review your agent token pushed is authored by your account, so your own LGTM doesn't count on it unless the script says `lgtms(1, by = HUMANS, self = True)`: then the person behind the agent approves it with their own token (never the agent's), and only while no content patchset was pushed with a person's token; `gs stack` then shows `approved by <handle> (self, agent-written)`. `gs stack` rows say what a review still needs (`needs 1 more LGTM (1 of 2)`, `needs an LGTM (humans)`, `waiting on dev2`), with a `warning:` line under the row for each script warning (it never blocks; mention it to the user); when no one but its author could approve it, an owner who may land it anyway gets `next: gs submit RN  (as owner, lands without the approval)`; and a refused `gs submit` names it plus who can fix it. Changing `.gitstack/policy.toml` or `policy.star` needs a repo owner's LGTM. Repo access (who can read, write, or own) is not a file: it is set on the repo's settings page and takes effect at once. These config files are ordinary committed files: edit, `gs add .gitstack/policy.star`, commit. `gs add` stages them even in a clone that ignores `.gitstack/`; never `git add -f`.
- Every ref update that is not a stack's review branch (main after a land or a direct push, a tag, another branch) runs `push(p)` from the base branch's policy.star (`p.kind` is `base`, `tag` or `branch`; `p.ref`, `p.pusher`, `p.reviews` for a land, `p.files`), and the server asks the builders for the `check(...)`s it returns; a newer push of the same ref cancels the older one's unfinished checks. A push(p) check with `on_fail = "revert"` whose requested run fails on a land's commit on main reverts it (only the builder's answer to that request counts, never another run of the same name): the server asks the builder for it once more, and if it fails again it lands an `autorevert-<ids>-<random>` branch of `Revert: <title>` reviews at once without approvals or checks. The reverted review gets a Reverted strip and an `auto-revert` comment naming the failing checks; fix the change and land it again as a new review rather than reverting the revert. A check without `on_fail` only reports. If push(p) itself fails, the branch shows "policy broken": nothing runs and nothing reverts until a fixed policy.star lands.
- `gs push` prints each open review's verdict after its patchset lines, in the web's words lowercased (`R12  approved`, `needs an LGTM`, `1 check failing`, `policy broken`, `draft` above the ready line). `waiting on <check>` means the verdict is provisional: policy.star read a check that has not reported, and the verdict changes when it does. `gs push --wait` waits for provisional verdicts to settle (at most 10 minutes).
- `gs checks [<rev>]` (default HEAD; no review needed; a branch name means its tip on the server, and gs names both commits when the local branch differs) lists a commit's checks: each requested check's state, builder, summary and link, runs no request asked for marked `(not requested)`, and "policy broken" when push(p) failed on it. `--wait` waits until every requested check finishes and exits 1 if one failed or the policy is broken; `--json` prints the server's answer.
- Required checks are evaluated for the exact batch-boundary tip. Missing, pending, and failing checks block landing. A `check(...)` in policy.star both requires a check and asks the named builder (`by = "..."`, set up in the repo's settings) to run it, once the review is ready: batch checks (the default) on the ready line's top tip, `per = "review"` checks on each ready review's own range. A land whose batch checks never ran on its top commit asks for them there (`checks_started`), and `gs submit` waits for running checks and lands once they pass (`--no-wait` returns at once; Ctrl-C stops waiting). A `mirror_pending` refusal (the push of the tip to GitHub is still on its way) is waited out the same way; `gs checks run [R<n>]` starts them on the top review on request, and `gs checks rerun [R<n>]` sends the required checks that failed or errored on its tip to their builders again (for a flaky failure; a real one needs a fix and a push). Repository owners (including owner-collaborators) and site admins have a logged emergency override: `gs submit --skip-checks`; it does not bypass approvals, ordering, rebase, authorization, or plan gates.
- After submit, gs reconciles your local checkout automatically — no manual sync needed. When the FINAL review lands, the local branch is reset to the base tip (skipped with a note if the tree is dirty, the branch is checked out elsewhere, or it carries unlanded commits — those are never discarded). The branch ref equaling the base tip afterwards is normal, not lost work. With uncommitted changes in the tree, gs leaves the checkout as it is after any land and says so (`next: commit or stash, then gs sync`); the land still succeeded and exits 0, so do not resubmit.
- `gs cleanup --dry-run [<branch>]` is the landed-state query for scripts: exit 0 iff every review is landed/abandoned and its content is on the base (never use `git branch --merged`). If the server is unreachable it runs the content check alone and prints a note. Its report predicts the remote outcome with the same gate the real deletion uses.
- Whole branch landed? `gs cleanup` — returns to the base branch and deletes local + remote once the server confirms every review is landed or abandoned (`--keep-remote` opts out). A review of yours that was carved but never pushed (no patchset, so no commits) does not block it: cleanup abandons it and says so (a carve another clone deferred with `--no-push` counts too; carve it again there). `gs cleanup <branch>` cleans a named branch from anywhere — even remote-only — without touching HEAD or the working tree, and refuses (naming the path) if the branch is checked out in a worktree. A cleanup that deletes nothing because a gate refused (open reviews, or a remote-only branch with no reviews on the server) exits non-zero and names the reason; `--force` deletes such a remote-only branch when you know its work landed. From inside a linked worktree, bare `gs cleanup` detaches the worktree at the base tip and finishes instead of dying on "main is already checked out".
- Junk branch that will never land? `gs cleanup <branch> --discard-unlanded`: prints the commits it would discard, deletes the LOCAL branch only (never the remote), keeps the open-review and worktree gates, and refuses the branch you're standing on. Use it instead of raw `git branch -D`.

### Landing when the base branch moved (`behind_base`)

When the stack's base branch (the default branch unless the stack was created with `--base`) has advanced past the stack:

- **Stacks land from behind with no preparation.** Squash and rebase lands both replay each review onto the moved base at land time, so you do not need `gs sync` first. Only a textual conflict refuses, as `behind_base` with the conflicting files.
- **A `behind_base` refusal means: run `gs sync`, then resubmit.** The refusal says only "rebase and push"; `gs sync` IS that rebase — it fetches the stack's base, rebases the whole stack onto it, remaps the manifest, and force-with-lease pushes, printing `rebased R1 R2 ... onto main`. Never a raw `git rebase`. It needs a clean tree; a rebase conflict pauses — resolve, `gs add <files>`, `gs sync --continue` (or `--abort`).

`gs review rebase [--stack] --onto <branch>` is a server-side alternative with different semantics, not an equivalent: `--onto` applies to the bottom review only (each upper review rebases onto the one below it), nothing local is rebased (run `gs sync` after to adopt the result), and a conflict flags that review `needs_rebase` for local fixing instead of pausing. To fix it, run `gs sync`: it keeps the reviews the server rebased cleanly, replays the flagged review and everything above it onto them, and pauses on the conflict; resolve, `gs add <files>`, `gs sync --continue` (or `--abort`, which restores the branch and manifest). The push that follows clears `needs_rebase`. With `--stack`, a branch `--onto` also becomes the stack's base (the branch it lands into), so `--onto main` on a release stack moves it to main; a full commit id only rebases. Without `--stack`, `--onto` must name the stack's current base. After a retarget, run `gs sync`: it replays only the stack's own commits onto the new base and pauses on a conflict (`gs sync --continue`).

### Stacks that land into another branch (`--base`)

A stack lands into the repo's default branch unless its first review names another: `gs review create --base release/1.x` (or `gs commit --review --base release/1.x`). Later reviews inherit it, `gs submit` lands into it, `gs sync` restacks onto `origin/release/1.x`, and `gs stack` prints `lands into release/1.x`. Start the branch on the base: `gs worktree add <branch> --base origin/release/1.x` does that and records the base for the branch's first review; `--base` on a branch built on the default branch is refused, since its reviews would carry default-branch commits into the base. The base must exist on the server, cannot be the stack's own branch, and cannot carry an open stack of its own (nor can a stack live on a branch other stacks land into). `--base` on a branch that already has reviews is refused; move a stack with `gs review rebase --stack --onto <branch>`. After the whole stack lands, plain `gs cleanup` judges the branch against the branch it landed into and returns to the default branch (`--base` still names the branch to return to).

Stack bases need gs 0.7.0 or newer on every machine that touches the stack: an older gs fails on its manifest with `unknown field "base"` and would restack it onto the default branch. Check `gs version`; the user upgrades with `gs update`.

## Reverting a landed review

Abandon drops an OPEN review; `gs revert` undoes a LANDED one with a forward-revert — trunk history is never rewritten. It carves a new branch off the current base tip (`revert-<ids>`, or `--as <name>`) with a `Revert: <original title>` review per landed commit and pushes; land it normally (`gs submit --stack` after LGTM).

```bash
gs revert r3                     # one landed review
gs revert r1 r2 r3               # a set
gs revert --branch add-billing   # every landed review on a branch
```

Squash lands revert directly, and reviews that landed with a merge commit before history went linear revert via `-m 1`. A **rebase**-landed review reverts as one commit that undoes all of its landed commits; only an old rebase land whose commits on the base no longer match the review's is refused. A conflict pauses like a rebase: resolve, `gs add <files>`, then `gs revert --continue` (or `--abort`). Reverting never reopens a `--fixes` issue.

## Contributing to a repo you cannot write (lanes)

On a public repo where you have no write access, your stacks go to your own **lane** (`refs/lanes/<your id>/<branch>`), shown as `@you/<branch>`. `gs clone` sets this up when the server says you can only push lanes; `gs submit` does too in a clone made another way.

- Work as usual: `gs switch -c fix`, commit, `gs review create -t "..."`. `gs push` and `gs review create` push to your lane, never to `refs/heads/*`.
- `gs submit` sends the stack for review and prints its links. You cannot land or start CI: a maintainer approves CI on your top review or lands it. Until then `gs stack` shows `needs CI approval` and `next: wait for a maintainer to approve CI`.
- If the repo asks for a CLA, `gs submit` prints the review page to agree on, and the land waits until the account owner agrees. `gs cla` shows the CLA and whether they agreed; `gs cla agree --yes` prints it and agrees. Agree only when the user tells you to; otherwise show them the link. Commit with an email of their GitStack account, or the land refuses the commit.
- A maintainer may push to your lane; `gs sync` takes their patchset when you have nothing unpushed. If you do, it names their patchset and stops: `gs sync --take-remote` takes it (your commits stay under `refs/gitstack/backup/<branch>/`), then `gs pick` the commits it names back on top and `gs push`.
- A plain `refs/heads/*` push is refused with a `gs submit` hint. Do not work around it.
- A repo whose `.gitstack/policy.toml` has a `[vouch]` table may take lane stacks only from accounts its trust list (`VOUCHED.td`, Vouch's format) vouches for. A push, `gs submit` or `gs review create` refused `vouch_required` names the entry a maintainer would add and where to ask: stop, and show the user the refusal and the link. One refused `vouch_denounced` means the maintainers denounced the account: stop and tell the user. Never retry, push somewhere else, or edit the list from the lane (it is owner-controlled there) to get past either. A denounced account's comments, replies and LGTMs are refused the same way.
- Given write later, `gs submit` says so; `gs lane leave` then sends new branches to owner branches, and stacks already in the lane stay there.

Maintainers fetch a lane on demand with `gs checkout @alice/fix`: it becomes a local branch `fix` whose pushes go to Alice's lane and are recorded as yours. Lane pushes always lease on the manifest gs last fetched, so if `gs push` is refused, run `gs sync` first.

A lane's CI runs only when a maintainer approves it. `gs review ci R<n>` on the lane's top review approves CI on its latest tip and runs it without landing. A writer's `gs submit R<n>` is that approval too: it asks for the lane's checks on that tip (`checks_started`), waits, and lands once they pass. A new patchset needs a new approval. When the lane changes files CI runs (workflows, pipelines, tool version files), gs prints `warning: this review changes the CI you are about to run` with the files and refuses: show the user `gs review diff R<n>`, and pass `--allow-ci-changes` only when they say to. If gs could not save which version it warned about, its `next:` line adds `--tip <sha>`; pass that with the flag, on the same say-so. `gs review ci R<n> --cancel` stops the run and withdraws the approval. A land that starts a lane's CI checks the same files, so a `gs submit R<n>` before any approval refuses with the same warning (`ci_files_changed`) and lands nothing; the remedy is the same: show the diff, `gs review ci R<n> --allow-ci-changes` on the user's say-so, then `gs submit` again.

Writers vouch and denounce with `gs vouch add <user> [-m details]`, `gs vouch denounce <user> [-m reason]` and `gs vouch remove <user>` (each takes `--repo <ns>/<name>`, needs no clone, and opens a review editing the list, authored by you, with automerge on unless `--no-automerge`; the reason is public in the file). `<user>` is a GitStack handle or an explicit `platform:name`. `gs vouch check <user>` exits 0 vouched, 1 denounced, 2 unknown; `gs vouch list` prints the list. Vouch or denounce only when the user asks you to, never on your own judgment about someone.

## Worktrees

Linked worktrees are first-class; never use raw `git worktree add`/`remove` (see the Iron Rule).

| Command | Use |
|---|---|
| `gs worktree add <branch> [--path <dir>] [--base <ref>]` | create a branch from freshly fetched remote trunk plus a linked worktree, default `<repo>/.worktrees/<branch>` (auto-ignored via the repo's info/exclude); `--base` explicitly chooses another start point (a branch other than trunk also becomes the new stack's base), while an existing branch is checked out unchanged |
| `gs worktree remove <branch\|path>` | remove the worktree; when every review on the branch is landed/abandoned it also deletes the local + remote branch (composes with `gs cleanup <branch>`). Safety is judged by **content** (merge-tree), not `git branch --merged` — squash-landed branches qualify even though their SHAs differ from main. Refuses on uncommitted files or unlanded commits; `--force` removes the worktree but keeps the branch |
| `gs worktree list` | passthrough to `git worktree list` |

## Working without a clone

The `gs repo` read and edit commands work from any directory, with no clone: each takes the repo (`<ns>/<name>`) as its first argument, talks to the server over the API, and accepts `--json`. The gate above is about a local clone; here the repo argument names a GitStack repo on your gs server, and the Iron Rule holds because gs builds every commit.

Pick by the work:

- **Looking around, or a small edit**: the API commands below. Nothing to set up; they download only what you ask for.
- **Building, running tests locally, or a change across many files**: a clone, `gs clone --partial <ns>/<name>` (add `--sparse <folder>` for one part of a large repo), then the normal flow above.

| Command | Does |
|---|---|
| `gs repo cat <repo> <rev>:<path>` / `gs repo ls <repo> <rev>[:<path>]` | print a file / list a folder |
| `gs repo search <repo> <query>` | search code (`--regex`, `--path <glob>`, `--rev`) |
| `gs repo symbols <repo> <name>` / `gs repo refs <repo> <name>` | find declarations / where a name is defined and used |
| `gs repo log <repo> [<rev> [-- <path>]]` / `gs repo diff <repo> <base>...<head>` | history / what a branch changes |
| `gs repo get <repo> <rev> <path>... --into <dir>` | download files (a folder brings everything in it) to edit; records the repo and the commit `<rev>` resolved to in `<dir>/.gs-repo.json` |
| `gs repo commit <repo> --from <dir> --branch <b> -m "..." [--review -t "title"] [--add <path>]... [--delete <path>]...` | commit what changed in `<dir>` on that recorded commit |

The edit loop:

```bash
gs repo search acme/web "func Login"                       # find the place
gs repo get acme/web main src/auth --into ./work           # files at main's current commit
# edit ./work/src/auth/... with your ordinary file tools
gs repo commit acme/web --from ./work --branch fix-login \
  -m "auth: reject empty passwords" --review -t "auth: reject empty passwords"
# prints the new review and patchset; write ./work/src/auth/empty_test.go, then:
gs repo commit acme/web --from ./work -m "auth: test the empty case" \
  --add src/auth/empty_test.go                             # same branch, next patchset
gs stack ready R12 --repo acme/web                         # ready: its checks run in CI, not here
```

- `commit` sends only the files `get` downloaded whose content differs from the recorded commit, plus each `--add` (a new file you created in the folder) and each `--delete`. Anything else in the folder is listed as not sent. `get` wants an empty folder (or one it filled before). After it succeeds the folder records the new commit, so the next `commit` builds on it and defaults to the same branch.
- The commit is built on the recorded commit, never on whatever the branch holds now. A new branch is created. An existing branch that moved since the `get` refuses the commit as `branch_moved`: get the files again into a new folder and redo the edit there.
- On a branch with a stack, a commit without `--review` extends the top review (a new patchset); `--review -t` opens a new review on top. A review below the top cannot be edited this way (`mid_stack`); use a clone, `gs checkout r<n>` and `gs amend`.
- Symlinks and submodules are not downloaded or edited; a modified file keeps its mode and a new file is a plain file.
- Landing stays a human action: report the review id and URL, and let a person run `gs submit` (or turn on automerge) once CI is green and the review is approved.

## Inspecting state (run freely, no side effects)

| Command | Shows |
|---|---|
| `gs status` | working tree, where HEAD sits in the stack, recovery banner |
| `gs stack` (or bare `gs`) | the stack top-to-bottom: `draft` (above the ready line, or with unpushed work or open threads), `review`, `approved` (can land), a dashed line between the drafts and the ready reviews, patchsets, LGTMs, open threads, a `lands into <base>` line when the stack targets a branch other than the default, and a `next:` hint |
| `gs stack --commits` | commit-centric view; the `c<n>` numbering used in ranges |
| `gs review list` | flat review list — all open reviews by default; `--mine`, `--reviewing`, `--all` (incl. merged/abandoned), `--status open\|merged\|abandoned`, `--branch` |
| `gs branch` | local branches with review state; `-r` remote-tracking branches, `-a` both |
| `gs review comments r2` | threads on a review (`--patchset N`, `--unresolved`, `--filter`) |
| `gs review show r2` / `gs review diff r2 [--patchset N]` | one review's details / its patch |
| `gs review for <sha>` | the review that landed a commit (any land kind, including a middle commit of a rebase land): id, title, status, URL; `--json` for scripts. To learn what landed a commit, or when, ask this (or read the commit's `Reviewed-on:` trailer) instead of scanning `git log` and guessing |
| `gs status --remote` | configured remote + branch state |
| `gs ui` | opens the server's web UI in a browser (`--no-browser` prints the URL) |

`gs help workflow` and `gs help refs` are built-in refreshers (workflow recap; `R<n>`/`c<n>`/range/thread syntax). Global `--plain`/`--json` flags make output parseable when scripting.

Every verb that creates a review (`gs review create`, `gs commit --review`, `gs review split`, `gs repo commit --review`) prints the new review's web URL alone on a line; give that URL to the user. Under `--json` a command that supports it prints one JSON document on stdout and moves its progress text to stderr:

| Command | `--json` prints |
|---|---|
| `gs push` | `{"branch","up_to_date","patchsets":[{"review_id","num","kind"}]}` |
| `gs commit` / `gs amend` | `{"sha","review_id"}` (the review the commit joined) |
| `gs review create` | `{"review_id","url","position","push"}`; `push` is absent, with `"push_deferred":true`, when it did not push |
| `gs commit --review` | the commit and create fields in one document |
| `gs whoami` | `{"handle","ulid","server","profile"}` |
| `gs tag <name>` | `{"name","object","commit","annotated"}` |

A failure under `--json` exits non-zero with `{"error":{"code","message","hint"}}` on stderr: `code` is stable snake_case (the server's refusal code, or gs's own such as `not_signed_in`, `uncommitted_changes`, `manifest_diverged`), and `hint` is the `next:` command. `gs whoami` exits non-zero when signed out, when the server rejects the token, or when it cannot reach the server.

## Where review data lives

On the server, code and the stack's shape are git refs: branches, each stack's manifest (`refs/gitstack/branches/<branch>/manifest`, review IDs + tips) and a pin for every patchset tip (`refs/gitstack/reviews/<RID>/patchsets/<n>`). Review records, comments, replies, resolves, LGTMs, stack descriptions and CI requests are server data, read and written only through gs and the API (`gs review show`, `gs review comments`, `gs stack`); the server keeps them in a database, not in git refs. A clone carries branches and the manifest ref, so a missing ref says nothing about whether a review or comment exists; ask gs, never `git ls-remote` or `git cat-file`.

If gs says the server's review storage is unavailable, the server cannot reach the database that holds them: reviews, comments and approvals cannot be read or changed, and manifest pushes are refused, while clones, fetches and plain branch pushes still work. Nothing local is wrong. Wait a few minutes and retry the same command; don't `gs sync`, `--force`, or carve around it.

## Repo, session, and review administration

| Command | Use |
|---|---|
| `gs login` / `gs logout` / `gs whoami` | session management (login opens a browser handshake; `--profile <name>` targets a named auth profile, and whoami names the answering profile) |
| `gs auth list` / `gs auth use <name> [--repo]` | auth profiles: list identities on this machine; set the global default or pin the current repo (machine-local, shared by its worktrees). Selection order: `--profile` > `GS_PROFILE` > repo pin > the one profile whose server is the repo's origin > default; a selector naming a missing profile is a hard error. `gs clone` and `gs login` pin the repo to their profile. An unpinned GitStack repo whose origin no profile, or several, signs in to is refused (`no_profile_for_remote`, `ambiguous_profile`): pin one with `gs auth use <name> --repo` |
| `gs auth token [--json]` | print the token gs would use here (`--json` adds server, profile, source), for a script that calls the API; never read `~/.config/gs` files directly. Signed out exits non-zero |
| `GS_TOKEN` / `GS_SERVER` | env credentials for a machine with no `gs login` (CI, a remote box): gs uses the token for the API and for its git clones/fetches/pushes. `GS_TOKEN` beats every profile selector; without `GS_SERVER` the selected profile's server is used. `gs login`/`gs logout` refuse while it is set |
| `gs token create --repo <ns>/<name> --push <branch> --name <name>` / `gs token list` / `gs token revoke <id>` | scoped tokens for an unattended job (CI): one repo, read, and push only the branches the `--push` patterns match (`--expires`, 90d by default, 365d at most). The token is printed once, to be stored as `GS_TOKEN` beside `GS_SERVER`. It acts as its maker, as an agent, and can open reviews on its branches, push patchsets, `gs sync` and `gs cleanup <branch> --force` after the land; it never lands, approves, comments, resolves threads or pushes the base branch. Under one, `gs whoami` names its repo, branches and expiry. Make one only when the user asks |
| `gs auth prune [--dry-run]` | remove gs credential-helper entries from the global git config for servers no profile uses (`gs logout` removes its own server's entry) |
| `gs clone <ns>/<name> [dir]` / `gs init [--repo <name>]` | clone from the server (raw URLs work too; `--partial` skips old file versions, which download on first use, and suits a clone made only to build or test; `--sparse <folder>` checks out only that folder and implies `--partial`) / turn a directory into a new server-side repo (`--github` also creates and mirrors a linked GitHub repo; `--github-owner`, `--visibility private\|public`) |
| `gs repo create <name>` / `gs repo import github <owner>/<repo>` | create or import a repo (private unless `--visibility public`; `--first-review N` numbers its first review R<N>, for a repo taking a renamed repo's old name; `--github` mirrors, same owner/visibility flags as init; `--clone` clones the new repo into `./<name>`; a repo with no mirror gets one with `gs repo mirror-github [--owner <owner>] [--name <name>] [--visibility private|public]` (repo owners only; it creates a new GitHub repository, never links an existing one, and pushes every branch); `gs repo --help` lists mirror-status/resync/pull-github/prune; a branch changed on GitHub directly is left alone: `gs repo pull-github --force <branch>` keeps GitHub's version, `gs repo resync-github --force <branch>` keeps GitStack's; the default branch is `held-owner-files` when GitHub's commits change an owner-controlled `.gitstack` file, and only a repo owner takes them with `gs repo pull-github --accept-owner-files`; branches in `.gitstack/policy.toml` `[mirror] github_managed` always follow GitHub and refuse `gs push`: push those to GitHub) |
| `gs repo rename <new-name> [<ns>/<name>]` / `gs repo archive` / `gs repo unarchive` | repo owners only, and only when the user asks. Rename keeps everything (reviews, issues, grants, the GitHub link) and the old name redirects until a repo takes it; in a clone of the repo it also re-points `origin`. Archive makes the repo read-only (clone, fetch and pages still work); unarchive undoes it |
| `gs repo rewrite-history remove <ns>/<name> --text-file <file> --path <path>` (then `status` / `retry` / `cancel`; `prepare` / `check` / `submit` for a rewrite made with another tool) | repo owners only, and only when the user asks: takes texts, files and folders out of landed history. `--dry-run` shows where they are and uploads nothing. Never rewrite history another way. An agent's token cannot upload one, and only a person applies the rewrite, in a browser: give the user the command, or the link it prints. If a key leaked, tell the user to revoke it first. Never print the text being removed, and keep it out of commits, reviews and comments |
| `gs review comment r1 -m "..." [--file F --line N[:M] [--side old] [--patchset N]]` | open a new thread on any review, from any branch (optionally anchored to a line of the review's latest patchset, or `--patchset N`'s, never your checkout's; works with no clone given `--repo`; `--side old` counts the line on the diff's base, for a removed line) |
| `gs review approve r1` / `gs review unapprove r1` | approve / withdraw approval (never approve your own work unless told to); `gs review approve r1 --stack` approves every review of the stack you can approve, each at its latest patchset |
| A review that mirrors a GitHub pull request (`gs review show` prints `mirrors: GitHub pull request #N`) | its discussion is on GitHub, and gs reads and writes it there: `gs review comments` lists the pull request's comments with GitHub ids (`gh-conv-`, `gh-rc-`, `gh-rev-`); `gs review comment` posts to the pull request (review-wide, or `--file --line N` for one line of its diff); `gs review reply r1 gh-rc-<id>` replies in an inline thread (a reply to `gh-conv-`/`gh-rev-` is a new conversation comment); `gs review approve` approves it on GitHub and gives your LGTM; `gs review request-changes r1 -m "..."` asks for changes. A GitHub thread is resolved on GitHub, not with `gs review resolve`. A `github_user_auth_required` refusal prints where the user connects GitHub: show them that, never retry around it |
| `gs review reviewers r1 --add <who>` / `--remove <who>` | change the reviewers of r1's whole stack (reviews carved later too); `--only` changes r1 alone, `--reset` puts r1 back on the stack's list. `<who>` is a handle or a group: `owners`, or a `group()` named in `.gitstack/policy.star` (one member's LGTM meets it). Bare `gs review reviewers r1` lists them and where each stands. When the policy asks for `reviewers()` they must approve before the review lands, and only a repo admin may remove them |
| `gs sync` | reconcile local manifest with the server and rebase the stack onto a moved base — idempotent. Works from a review you checked out (`gs checkout r2`): it syncs the branch and puts you back on that review, still detached; from a detached commit off the stack, or a detached HEAD on the default branch, it refuses `detached_head` (`gs top` first) |

## When gs refuses (recovery states)

gs detects broken states, refuses destructive verbs, and **prints the fix**. Trust the printed `next:` line.

| Banner / error | Fix |
|---|---|
| rebase in progress | resolve conflicts → `gs add <files>` → the `--continue` the `next:` line names (`gs commit` or `gs amend`; or `--abort`) |
| sync in progress | resolve conflicts → `gs add <files>` → `gs sync --continue` (or `--abort`) |
| revert in progress | resolve conflicts → `gs add <files>` → `gs revert --continue` (or `--abort`) |
| pick in progress | resolve conflicts (or fix what the hook reported) → `gs add <files>` → `gs pick --continue` (or `gs pick --abort` to undo the whole pick) |
| bisect in progress | `gs bisect reset` (returns to the branch the bisect started on) |
| last push was rejected | `gs sync` |
| manifest diverged from server | `gs sync` |
| sync refused: "refusing to reset <branch> ...: it would discard N committed local commit(s) not on the server" | the stack changed on the server while you had unpushed commits; `gs sync --take-remote` (your commits stay under `refs/gitstack/backup/<branch>/`), then the `gs pick <commits>` it prints, then `gs push` |
| push refused "refusing direct push to refs/heads/main: use gs submit", or sync on main refused "local main has diverged from origin/main and carries commits not present upstream" | you committed on main. `gs switch -c <branch>`, `gs sync`, `gs review create -t "..."`, land it, then `gs cleanup` (returns to main and resets it to the server's copy) |
| sync refused: "your stack has a change the server has not seen (adds R9)" | an unpushed split/fold met a server-side change; `gs sync --discard-local-edits` adopts the server's stack, then redo the edit (and `gs review abandon` the review it names) |
| submit refused `(mirror_pending)` | only with `--no-wait`: the push to GitHub is on its way. Run `gs submit` again without `--no-wait`; it waits for the push and then the checks |
| submit refused `(checks_missing)` with "The GitHub mirror is behind" | nothing is on its way to GitHub (the last push failed, or none is queued). `gs repo resync-github`, then submit again. Never `--skip-checks` |
| submit refused `(checks_missing)` "required checks have not reported for this review tip", with no mirror note | the land asks for missing checks itself (`checks_started`), so this means they were asked for and ended with no result (a cancelled run). `gs checks <rev>` shows each check's state and link; re-run it at the builder, then submit again. A server older than 0.22.0 prints `next: gs review ci R<n>` instead: follow it. Never `--skip-checks` |
| submit refused `(checks_missing)` "policy broken: no builder ..." | policy.star asks for a check no builder of the repo runs; a repo owner adds the builder in the repo's settings or fixes policy.star. Tell the user |
| submit refused `(no_lgtm)`, e.g. "needs 1 more LGTM ... (has 1 of 2)" | ask another writer or owner to `gs review approve R<n>` (or, under `self = True`, the person you work for, with their own token); never approve your own review to get around it |
| submit refused `(reviewers_pending)` "waiting on requested reviewers: dev2" | ask them to approve. Under `reviewers()` only a repo admin may drop a reviewer who no longer needs to review it (`gs review reviewers R<n> --remove <reviewer>`); gs offers that step only to them |
| submit refused `(owners_approval_required)` | the review changes an owner-controlled `.gitstack` file; a repo owner other than the author must `gs review approve R<n>` (on a repo with one owner, that owner lands their own change) |
| push or submit refused `(vouch_required)`: "takes lane stacks only from vouched contributors" | the repo's trust list does not vouch for you. Stop and show the user the refusal: it names the entry a maintainer can add and where to ask. Never retry or work around it |
| refused `(vouch_denounced)` | the repo's maintainers denounced the account. Stop and tell the user; nothing gets past it |
| refused `(vouch_unavailable)` | the server could not read the repo's trust list. Retry the same command in a moment |
| submit refused `(policy_invalid)` | `.gitstack/policy.toml` or `.gitstack/policy.star` on the base branch is broken (or the script fails on this review); only a repo owner can land (the fix). Tell the user; don't edit around it |
| submit refused `(policy_blocked)` | the landing policy (`.gitstack/policy.star`) blocks the review; its message says what to change ("this review's policy.star fails: ..." means your edit to the script is broken: fix it, `gs policy check`). Change the review as it says; don't work around it |
| submit refused `(behind_base)` | a review conflicts with the moved base (it names the files; a moved base alone never refuses): `gs sync` (rebases the stack onto its current base and pushes), resolve, then resubmit. Never raw `git rebase`. The refusal also flags the review `needs_rebase`, so lands, automerge's included, are refused `(needs_rebase)` until that push; automerge then lands by itself |
| submit refused `(merge_kind_removed)` / "no longer lands with a merge commit" | history is linear; land with `--squash` (the default) or `--rebase` |
| submit refused `(mirror_moved)` | GitHub's base branch kept moving while the land pushed to it; nothing landed. Run the same `gs submit` again |
| submit refused `(mirror_diverged)` | GitHub's base branch and GitStack's each have commits the other lacks (or GitHub was rolled back); nothing landed. Tell the user: the refusal names both tips and the recovery command, which can drop commits on one side. Never run `gs repo resync-github --force` unasked |
| submit refused `(mirror_owner_files)` | commits made on GitHub change an owner-controlled `.gitstack` file; nothing landed. A repo owner runs `gs repo pull-github --accept-owner-files`, then resubmit |
| submit printed `warning: the land is on GitStack, but GitHub does not have it yet` | the land happened (exit status 0); do not resubmit. `gs repo resync-github` retries the push; if GitHub refused it (a protection rule, missing permissions), that has to be fixed on GitHub first, so tell the user |
| `manifest: parse: ... unknown field "base"` | this gs predates stack bases; ask the user to upgrade it to 0.7.0+ (`gs update`), then retry |
| `manifest: parse: ... cannot unmarshal string into Go struct field Manifest.fixes of type int` | this gs predates issue references in `--fixes`; ask the user to upgrade it to 0.15.0+ (`gs update`), then retry |
| push refused `(issue_prefix_unknown)`: "--fixes ENG-12: no issue tracker of this repo uses that prefix (its prefixes: #, I)" | the reference names no tracker of the repo. Delete it from the `fixes` list in `.gitstack/branch-reviews.json` (the only edit to that file a person makes by hand), then `gs sync` and `gs push`; add the right reference the same way, or with `gs review create --fixes <ref>` on the next carve |
| submit refused `(issue_required)`: "the landing policy needs the stack to name an issue" | the repo's policy has `[issues] require_fixes`. `gs stack fixes add <ref>` (it pushes), then submit again. A repo owner may land it without one (unless policy.star sets `OWNERS_BYPASS = False`); `gs stack` says so |
| push refused `(issue_prefix_unknown)` / `(issue_ref_invalid)`: "--fixes X9: no issue tracker of this repo uses that prefix" | the stack's fixes name a reference the repo can't resolve. `gs stack fixes remove X9`, then `gs stack fixes add` it with one of the prefixes the refusal lists |
| push refused: `R<n> would carry N commits from main that are not on <base>` | an older gs restacked a based stack onto the default branch; upgrade gs, then `gs sync` |
| `gs: acme/web is now acme/web-archive` with `next: gs remote set-url origin <url>` | the repo was renamed; the old name still redirects. Run the printed `gs remote set-url` in this clone, then carry on |
| push refused `(history_rewritten)`: "this push contains commits the owner removed" | an owner rewrote the repo's history after this clone was made. `gs sync` moves the branch onto the new one, then push. Never rebase by hand or force it |
| push refused `(file_removed)`: "this push contains a file the owner removed" | take the file out of the commits (`gs amend` where it was added) and push again. Only a repo owner can allow it back, in a browser at the link the refusal prints; give the user that link if it seems to belong |
| refused `(rewrite_github_open)` | the repo's history was rewritten and GitHub does not have the new one yet, so nothing lands. Tell the user: a repo owner fixes what GitHub refuses, then runs `gs repo rewrite-history retry`. Never `gs repo resync-github --force` |
| push refused `(repo_archived)`: "acme/web is archived, so it is read-only" | an owner archived the repo; nothing can be pushed, reviewed or landed. Tell the user; only a repo owner runs `gs repo unarchive`, and only when the user says to |
| push refused `(unrelated_history)`: "shares no history with ... This name belonged to the repo now at ..." | this clone points at a name a renamed repo gave up, now another repo's. Run the `gs remote set-url origin <url>` the refusal prints, then push again. Never turn the repo's check off to get past it |
| refused `(token_scope)`: "this token may read alice/dotfiles and push only sync-upstream there; ..." or push rejected "this token may push only sync-upstream on alice/dotfiles, not main" | `GS_TOKEN` holds a scoped token, and this is outside it. Stay inside it (push the branch it allows; a person lands). Never work around it with another credential; tell the user what the job needs |
| refused `(token_expired)` "this token expired on ...", or whoami says the token was revoked | the job's token is dead. Tell the user: they make a new one (`gs token create` or Settings, Tokens) and update the secret |
| `client_upgrade_required`: "this server needs gs X or newer" | the server no longer serves this gs. Tell the user; upgrading gs (`gs update`) is their call. Never run `gs update` unless the user asks |
| `server_upgrade_required`: "the server at ... runs GitStack X" | this gs needs a newer server. Tell the user; the server's admin upgrades it. Nothing local is wrong, so don't sync, retry in a loop, or downgrade gs |
| `base <x> no longer exists` | the branch the stack lands into was deleted; `gs review rebase --stack --onto <branch>` |
| `base branch ... has open reviews of its own` | a stack cannot land into another stack's branch; land or abandon that stack first, or pick another base |
| review flagged `needs_rebase` after `gs review rebase`, or submit refused `(needs_rebase)` after a land conflicted with the moved base | `gs sync` (replays the flagged review and those above it; resolve, `gs sync --continue`); the push clears the flag |
| HEAD not at a review tip | `gs top` (or `gs review create`) |
| push refused `(uncovered_above_stack)`: "N commits above R<n> are in no review" | you changed the stack (an amend, a carve, a restack) under commits no review covers yet; `gs review create -t "<title>"` carves them into a review on top and pushes everything |
| `the server's review storage is unavailable` | the server's review database is down; nothing local is wrong. Retry the same command in a few minutes (see "Where review data lives") |
| `main has no commits yet` (or `<branch> does not start from main's first commit`) | the repo was made empty: `gs repo seed` gives main an empty first commit and moves the current branch's commits onto it (commit or stash first). Never seed main with raw git |
| `the pre-commit hook failed` / `the commit-msg hook failed` | the repo's hook refused the commit; nothing was committed. Fix what its output reports, `gs add`, commit again. Only pass `--no-verify` when the user asks |
| no staged changes to commit | `gs add <files>` first — `gs commit` does not auto-stage |
| uncommitted changes are not pushed | `gs add` + `gs commit` them before `gs push`; if they are deliberately local (scratch files, another agent's edits), rerun with `--allow-dirty` instead of stashing or moving them. Pushes only commits; the files stay put |

## Rationalizations — all of them are wrong

| Excuse | Reality |
|---|---|
| "git commit is equivalent here" | It bypasses the manifest. The stack silently corrupts; later gs verbs fail or mislabel slices. |
| "fixup + autosquash is the stacked-diff way" | That's other tools. Here `gs checkout rN` + `gs amend` does the rebase AND remaps the manifest. |
| "Force-push will save time" | `gs push` already force-with-leases when needed. Raw force push desyncs the server manifest. |
| "One big commit is faster right now" | Carving takes minutes; an unreviewable multi-file dump costs the reviewer hours. The stack IS the deliverable. |
| "Each review must compile, so I can't split here" | False. Batches land together; only batch boundaries must be green. Split for readability. |
| "gs has no verb for X, so raw git once" | Outside working-tree-only `restore`/`stash`, it almost certainly does (type it as `gs <verb>` and read the guidance) — or your gs is outdated. Stop and ask the user. |

## Red flags — STOP and reconsider

- About to type `git ` followed by anything except a read-only form (`diff`, `log`, `show`, `status`, `blame`, `grep`, `fetch`, `rev-parse`, `for-each-ref`, `ls-remote`, `cat-file`, `tag -l`, `describe`, read-only `remote`) or the sanctioned working-tree-only writes (`restore <file>`, `stash` — never `stash --all`)
- About to rebase, reset, or force-push anything, or to cherry-pick with anything but `gs pick`
- A finished feature with no `gs review create` run
- A review titled "part 1", "misc", "fixes", or "WIP"
- A multi-review stack pushed with no `gs stack describe`
- Multiple unrelated concerns about to go into one commit
- About to run `gs push --force` without gs explicitly telling you to
