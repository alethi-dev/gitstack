---
title: Taking contributions
description: Accept changes from people who can't write your public repository, and keep its GitHub mirror from bypassing review.
section: guides
date: 2026-11-01
tags: [contributing, lanes, maintainers]
---

# Taking contributions

Anyone signed in can send a stack to a public repository through their own
lane ([Contributing through a lane](/docs/contributing-through-a-lane)). This
page is for the repository's maintainers.

## Review and land a lane

Open lane reviews that no maintainer has approved appear in your Queue as
**Contribution**. The repository page lists every lane under **Lanes**.

Check a lane out to try it or fix it up:

```bash
gs checkout @eve/fix-typo
gs amend --no-edit   # your patchset is recorded as yours
gs push
gs submit
```

Any writer can land a lane. Its required checks run as part of the land: the
land approves CI on the lane's latest version, asks the repository's builders
for the checks, waits for them, then lands. A lane that changes anything under
`.github/` or `.buildkite/`, or a Buildkite pipeline file (`buildkite.yml`,
`.yaml` or `.json` at the root, or `buildkite/pipeline.yml`, `.yaml` or
`.json`), needs an owner's LGTM.

An LGTM from someone without write access shows on the review and never
counts toward the landing policy.

## Approve CI for a contributor's change

A lane's CI never runs on its own. To see its checks before you land it,
select **Approve CI** in the bar of the lane's top review. CI runs on that
exact version of the change, and nothing lands. From the terminal:

```bash
gs review ci R123
```

- While the checks run, the button reads **Cancel CI**. It stops the runs
  and takes the approval back. `gs review ci R123 --cancel` does the same.
- An approval covers one version. When the contributor pushes again, the
  new version needs a new approval. If they pushed after you opened the
  page, nothing runs and the bar links to the latest patch.
- When a check fails on the version you approved, the button reads
  **Re-run CI**. It re-runs the failed checks under the same approval, as
  `gs review ci R123` does.
- **Land** works as before. Once the approved checks pass, Land lands at
  once; while they run, it waits for them. An LGTM does not approve CI.

### When the change edits CI

Approving runs the contributor's version of the files CI itself runs, with
your CI's secrets. When the change touches one (anything under `.github/`
or `.buildkite/`, a Buildkite pipeline file, or a tool version file such as
`go.mod`, `.nvmrc` or `package.json`), **Approve CI** turns amber, and its
hover card lists those files. Read them before you press it.

`gs review ci` prints the same files and approves nothing:

```
$ gs review ci R123
warning: this review changes the CI you are about to run
  .github/workflows/ci.yml  +3
gs: CI not approved
next: gs review diff R123, then gs review ci R123 --allow-ci-changes
```

`--allow-ci-changes` approves the version gs warned you about. If the
contributor pushed since, gs refuses, and a plain `gs review ci R123` lists
the new version's files. When gs could not save which version it warned you
about, it says so and prints the command with `--tip <sha>` added, which
names that version.

Landing such a lane starts its CI too, so Land warns the same way. On the
review page, **Land** turns amber and its hover card lists the files;
pressing it runs CI on that version. `gs submit` prints the warning and the
files, lands nothing, and points at `gs review diff R123`, then
`gs review ci R123 --allow-ci-changes`, then `gs submit` again. Once CI is
approved on a version, landing it asks nothing more.

## Ask for a CLA

Require the agreement for lanes in `.gitstack/policy.star` and land it:

```starlark
def review(r):
    reqs = [lgtms(1)]
    if r.is_lane:
        reqs.append(signed("CLA.md"))
    return reqs
```

Contributors agree on their lane's review page, or with `gs cla agree`. A
lane lands only once its contributor agreed to the CLA as the base branch
has it, even when you wrote every commit in it. Each commit must also be
authored with the contributor's email or a maintainer's; a commit by anyone
else, or with no email, refuses the land. A noreply address counts only as
the contributor's, since anyone can type a maintainer's. Editing the CLA asks
every contributor to agree again.

Pull requests imported from the GitHub mirror are held to the same CLA, by
the GitStack account linked to the author's GitHub account. The GitStack App
comments on each new one with a link to its review page, where the author
signs in with GitHub and agrees, and **Merge PR** waits until they have. A
pull request opened by someone with write access needs no agreement, as
their own branches need none.

## Moderate

- Hide a comment from its menu; maintainers can still read it and show it
  again.
- Block a user from a comment, or in the repository's settings under
  **Blocked**. Their comments and LGTMs are hidden, their pushes and comments
  are refused, and their lanes are dropped.
- Making the repository private drops every lane.
- To take lane stacks only from people a maintainer vouched for, keep a
  trust list: [Vouching for contributors](/docs/vouching-for-contributors).

## Keep the GitHub mirror honest

People who find your project on GitHub will open pull requests there.
GitStack imports each one as a review, and you merge it from GitStack, which
holds it to your CLA. Merging on GitHub itself would skip the CLA, so let only
GitStack push the default branch (the ruleset below).

**To take changes only through lanes, have the GitStack App close pull
requests.** Add this to `.gitstack/policy.toml`:

```toml
[mirror]
pull_requests = "close"
```

The App then comments on each new pull request with the way to contribute
through a lane, and closes it. Without the key, pull requests stay open on
GitHub.

**Add a CONTRIBUTING.md** to the repository, so GitHub shows contributors the
way in. For a repository that closes pull requests:

```markdown
# Contributing

This repository takes changes on GitStack. The GitHub repository is a
read-only mirror, so pull requests here are closed.

1. Install gs: `curl -fsSL https://gitstack.sh/install.sh | sh`
2. Sign in: `gs login`
3. Clone: `gs clone <owner>/<repo>`
4. Commit on a branch, then run `gs submit`.

The full guide: https://gitstack.sh/docs/contributing-through-a-lane
```

**Let only GitStack push the default branch.** In the GitHub repository's
settings, under Rules, Rulesets, import this ruleset, with the GitStack App's
ID as the bypass actor:

```json
{
  "name": "Only GitStack pushes the default branch",
  "target": "branch",
  "enforcement": "active",
  "conditions": { "ref_name": { "include": ["~DEFAULT_BRANCH"], "exclude": [] } },
  "rules": [{ "type": "update" }, { "type": "deletion" }, { "type": "non_fast_forward" }],
  "bypass_actors": [{ "actor_id": 0, "actor_type": "Integration", "bypass_mode": "always" }]
}
```

Replace `0` with the App's ID. The repository's settings page on GitStack
warns you when a rule would refuse GitStack's own pushes.

**Keep deploy secrets out of reach.** A lane reaches GitHub only through a
maintainer's land or CI approval, but the push to the CI branch runs the
workflows the lane carries. Put deploy secrets in GitHub Environments that only protected
branches can use, and set the repository's default workflow permissions to
read-only (Settings, Actions, General, Workflow permissions).
