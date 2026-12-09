# Agent-authored reviews and self-approval

Status: decided 2026-12-08, built in the reviews above this note. Joel's
decision: on a review whose code an agent wrote, the LGTM of the agent's
person, given as a person, can count, so that `lgtms(1, by = HUMANS)` can
mean "a human read it". The first draft of this note left five
questions open; "Decisions" records Joel's answers, and "Alternatives
considered" keeps what was weighed.

A coding agent signs in with `gs login --agent`, which mints a device
token on the person's own account. GitStack marks everything done with
that token as an agent's: its pushes, its comments and its LGTMs. A
`policy.star` can then ask a human to approve agent work with
`lgtms(1, by = HUMANS)`.

The trouble is who the review belongs to. The agent's token is the
person's account, so every review the agent opens is authored by the
person, and the landing policy never counts an author's own LGTM. A
person supervising an agent can't approve the agent's work, even when
they read every line of it. On a repo with one writer, no one else can
either, so the only way to land agent work is the owner bypass, which
skips the policy altogether. The agent holds the owner's account too, so
its own `gs submit` takes that bypass: on a solo repo,
`lgtms(1, by = HUMANS)` asks for nothing.

The main use of GitStack is one person supervising several agents. For
that person, "a human read it" should be something the policy can
require and they can give.

## Where things stand

**Agent tokens.** `devices.Device.Agent`
(`internal/server/identity/devices/device.go`) is set when a token is
minted and never changes. `gs login --agent` (`cmd/gs/commands_auth.go`,
`login.WithAgent` in `internal/gs/login/login.go`) asks the CLI handshake
for one (`internal/server/httpapi/cli_handshake.go`, the `agent` field of
the begin request); `gitstack-server dev mint-device-token --agent`
(`mintDeviceTokenAction` in `cmd/gitstack-server/main.go`, through
`devauth.MintDeviceToken`) mints one in a dev sandbox. The auth middleware
(`internal/server/httpapi/auth_middleware.go`) puts `ctxKeyAgent` on the
request when the device is an agent's, and `AgentToken(ctx)` reads it. A
browser session never carries it.

**Pushes.** A git push over HTTP copies `AgentToken` into
`TransportRequest.ActorAgent` (`internal/server/httpapi/git.go`), which
the local transport passes to the hooks as `GITSTACK_PUSHER_AGENT=1`
(`internal/server/gitserver/local/transport.go`). When the push allocates
patchsets, each records `Patchset.PushedByAgent`
(`internal/server/review/store/reviewstore.go`), set in the hook's
allocation (`internal/server/hooks/socket/catchup.go`) only when the
patchset's pusher is the authenticated pusher. `gs repo commit` takes the
same path: `handleRepoCommit` sets `CommitFilesRequest.ActorAgent`
(`internal/server/httpapi/repo_commits.go`), and the git side records
the resulting patchset as an agent's (`PusherAgent` in
`internal/server/gitserver/local/commitfiles.go`). So a `gs repo commit`
made with an agent token is an agent's push, patchset and all. The
column is `review_patchsets.pushed_by_agent`, added by
`internal/server/review/reviewdb/migrations/00007_pushed_by_agent.sql`;
patchsets older than it read false.

**LGTMs.** Every op written through the API passes
`ops.ApplyServerOverrides` (`internal/server/review/ops/override.go`),
which stamps `client_kind = "agent"` for an agent token whatever the
client sent, and otherwise keeps the client's value, `"human"` by
default. An LGTM is made by `lgtmGivenOp`
(`internal/server/httpapi/reviews_submit.go`, also used by
`reviews_lgtm_stack.go` for `gs review approve --stack`) and withdrawn
in `lgtms_withdraw.go`. The projection keeps one LGTM per account,
latest op wins (`collapseLGTMOps` in
`internal/server/review/projection/lgtm.go`), with the latest op's
`ClientKind`, stored in `review_lgtms.client_kind`
(`internal/server/review/reviewdb/summary.go`). So an account's agent and
its person share one LGTM slot: whichever approved last is the one that
stands.

**LGTMs on old patchsets.** An LGTM names the patchset it approves: the
one on screen in the browser (`view_patchset`, sent by
`ui/widgets/action-panel/mutations.ts`), the latest from the CLI unless
`gs review approve --patchset N` names another. Postgres's `AppendOps`
refuses an LGTM on a patchset that a later `fast_forward` or `force_push`
patchset replaced (`store.CheckLGTMCurrent` in
`internal/server/review/store/lgtm.go`, run by `checkLGTMs` in
`internal/server/review/reviewdb/ops.go`), as `409 lgtm_outdated`, in the
same transaction that appends it. A push's reset withdraws the LGTMs
given before it. An LGTM on a patchset followed only by rebases is
allowed, since its diff is unchanged.

**Authors.** A carved review's `AuthorULID` is whoever carved it
(`reviews_create.go`, `CarveRequest.AuthorULID`); a review a push creates
gets the pusher (`autoCreatedReview` in
`internal/server/hooks/socket/allocate.go`). Each patchset records its
pusher (`newPatchset`, `PushedByULID`). `ReviewAuthors`
(`internal/server/review/policy/authors.go`) is everyone whose LGTM never
counts on a review: the `AuthorULID`, the pull request's author accounts,
and everyone who pushed a content patchset (any kind but `rebase`, and
not an abandon's absorb patchset), stickily. `PRAuthors.Lookup` adds the
authors of reviews an abandon absorbed. Because an agent token is its
account, the agent's pushes make the person an author.

**The judge.** `EvaluateApprovals`
(`internal/server/review/policy/approvals.go`) runs the policy and hands
a `policy.star` result to `judgeScript`
(`internal/server/review/policy/script_judge.go`). `scriptJudge.count`
skips every LGTM whose reviewer is in `ReviewAuthors`, every
`client_kind = "system"` LGTM, and every reviewer the repo does not
count (`ApprovalInput.counts`: writers, owners, org members).
`inGroups` reads `HUMANS` as "the LGTM's `client_kind` is not `agent`"
and `AGENTS` as "it is". `available` counts who else could still
approve, and a requirement nobody but the authors could meet marks the
status `Unmeetable`. `dropImplied` hides an unmet `lgtms(n)` from anyone
that a narrower unmet need already covers. The hard-coded rule for
owner-controlled files (`HasActiveOwnerLGTM` in
`internal/server/review/policy/policy.go`) also skips authors.

**Owner bypass.** `EvaluateApprovals` and `Bypasses` let a repo owner or
site admin land past the approval rules, unless `policy.star` sets
`OWNERS_BYPASS = False` (site admins always). The constant is read when
the script compiles (`Compile` in `internal/policyscript/engine.go`) and
carried as `Result.OwnersBypass`. The caller is an
`Approver{ULID, IsAdmin}`, built in `validateLandPolicy`
(`internal/server/httpapi/reviews_land.go`), `issue_required.go`,
`branches_manifest_get.go` (`gs stack`), `pr_merge_gate.go` and
`internal/server/review/aggregate/capabilities.go` (the review page).
`Approver` carries no agent flag, so an agent token of an owner gets the
owner bypass, and also the owner's `--skip-checks` override
(`canSkipChecks`, checked in `landStartGate` in
`internal/server/httpapi/land_gate.go`).

**Automerge.** `evaluateAutomerge`
(`internal/server/httpapi/automerge_eval.go`) lands through the same
gate with no caller (`automergeLandPolicy`), so it never bypasses. An
agent may turn automerge on; nothing lands until the policy is met. When
the status is `Unmeetable`, automerge waits forever and `gs stack`
offers the owner bypass (`internal/gs/stack/stack.go`, "as owner, lands
without the approval").

**Resets.** A push whose patchset kind is `fast_forward` (extended) or
`force_push` (revised) withdraws every active LGTM on the review as the
system actor in the same unit of work (`store.ResetsLGTMs`,
`withdrawLGTMs` in `allocate.go`); a `rebase` patchset keeps them.

## Decisions

1. **Self-approval of agent work is opt-in, per requirement.**
   `lgtms(n, by = HUMANS, self = True)` lets the review's own author
   account count toward that one requirement, when the person approves
   code their agent pushed. `self = True` without `HUMANS` in `by` is a
   script error. Without `self = True` nothing changes. (Recommended in
   the draft; Joel agreed, and chose the name `self`.)
2. **"Agent-written" is decided per account, by its pushes, strictly.**
   An account may self-approve a review only if it pushed content to the
   review and every content patchset it pushed was pushed with an agent
   token. One content push by its person makes it an ordinary author on
   that review for good. (Recommended; Joel agreed.)
3. **Any person credential self-approves; an agent token never does.**
   An LGTM given in the browser or with a person's CLI token counts. An
   agent token's LGTM never counts as its person's. (The draft
   recommended browser-only, to make it harder for an agent to use its
   person's CLI token. Joel chose any person credential: the person's
   own token is theirs to guard, and approving from the terminal is a
   normal way to work.)
4. **Agent tokens keep the owner bypass unless the policy says no.** A
   top-level `AGENTS_BYPASS = False` in `policy.star` takes the owner and
   site admin bypass and `--skip-checks` away from agent tokens. It
   mirrors `OWNERS_BYPASS`: a top-level constant, `True` when unset.
   (The draft recommended taking the bypass away by default. Joel chose
   to keep today's behavior by default and let a repo opt out, so no
   one's agents stop landing without the policy saying so.)
5. **An LGTM counts only on the current diff, for everyone.** This was
   already built (`lgtm_outdated`, above) when the draft was written; the
   draft missed it and proposed it for self-approvals only. It stays as
   it is: the web approves the patchset on screen, the CLI the latest,
   and the server refuses one a later content push replaced. The reset
   rules are unchanged.
6. **The rule that protects the rules stays as it is.** Self-approval
   never meets the hard-coded owner LGTM for owner-controlled files, nor
   `reviewers()`.
7. **Two LGTM guards for agent tokens.** On every LGTM write (a
   verdict, a raw op, a stack approval, a withdrawal) the server refuses
   an agent token's LGTM on a review its own account wrote (the authors
   the approval policy counts), `403 agent_own_review`, and its LGTM or
   withdrawal over its account's active person LGTM, `403 person_lgtm`.
   The person can still replace or withdraw their own, and a person's
   LGTM still replaces the agent's. gs answers both with a `next:` that
   names the person. (Listed as undecided under Later; Joel chose to
   build both.)

## Design

### What makes a review agent-written

Identity comes from the token that pushed, never from commit trailers
(`2026-12-03-policy-star.md`, decision 5). GitStack can't see who typed a
commit; it can see who pushed it and with which kind of token. So the
question is answered per account, from the review's patchsets, with the
same rules `ReviewAuthors` uses for what counts as content:

- A **content patchset** is any patchset but a `rebase` (which replays
  the same change onto a new base) and an abandon's absorb patchset
  (which moves another review's commits). This is the definition
  `ReviewAuthors` and `ScriptInput` already share.
- An account is an **agent-only author** of a review if it pushed at
  least one content patchset of the review, every one of them with an
  agent token, and it is not one of the accounts `PRAuthors.Lookup`
  names (a pull request's author, or an author of a review an abandon
  absorbed into this one). That is the only kind of author whose LGTM
  `self = True` can count.
- The review's `AuthorULID` alone changes nothing: carving a review
  writes no code. An `AuthorULID` that pushed no content (someone else
  pushed every patchset) stays an ordinary author, as today.
- The authors of an absorbed review count as hand authors, because
  `PRAuthors.Lookup` does not say how they pushed. A person whose agent
  abandons a review mid-stack can't self-approve the review that took
  its commits. That errs toward asking someone else; see "Later".

The cases the first draft asked about:

| Case | Result |
|---|---|
| The agent commits, carves and pushes (`gs commit`, `gs review create`) | Agent-only author: the person may self-approve. |
| The agent commits locally; the person carves and pushes with their own profile | Ordinary author: patchset 1 was the person's push. The server can't tell the commits came from an agent. Let the agent carve and push. |
| The person amends or extends the agent's review with a person token | Ordinary author from that push on, for good. LGTMs reset anyway. |
| The agent amends or extends a review the person pushed | The person was already an ordinary author: no self-approval. `r.agent` is true, so a `HUMANS` rule asks someone else. |
| The person runs `gs sync`, or amends a lower review so the agent's reviews above are rebased | Those are `rebase` patchsets: not content, nothing changes. |
| The person splits, folds or reorders the agent's reviews | Each new or changed review gets a content patchset pushed by the person: ordinary author. See "Later". |
| `gs repo commit` with an agent token | An agent push, like any other: agent-only author. |
| An agent of another account pushes to the review | That account is an author as today; nothing new for it. |

`r.agent` and `author.agent` in `policy.star` keep their meaning (some
content patchset was pushed with an agent token). The script needs
nothing new: it says whether self-approval is acceptable, and the judge
decides who qualifies.

### Whose LGTM newly counts, and toward what

An LGTM newly counts when all of these hold:

- its reviewer is an agent-only author of the review;
- its `client_kind` is neither `agent` nor `system`, so it was given in
  the browser or with a person's CLI token;
- it is active (it names a patchset with the current diff, or the
  server would have refused it, and no push has reset it since);
- the reviewer is someone the repo counts (`ApprovalInput.counts`);
- the requirement it is counted for says `self = True`.

It counts toward that requirement only:

- **`HUMANS`.** `self = True` is valid only together with `HUMANS` in
  `by`; anything else fails the script with
  `lgtms(): self = True needs HUMANS in by`. The point of the option is
  "a human read it", and saying `HUMANS` makes the rule read that way.
- **Plain `lgtms(n)`.** Not counted. A plain `lgtms(1)` keeps meaning
  "someone other than the author approved it".
- **`OWNERS`.** Counted only when the requirement asks for both and
  opts in: `lgtms(1, by = [OWNERS, HUMANS], self = True)` is met by a
  solo owner reading their agent's work. It never meets the hard-coded
  owner LGTM for `.gitstack/policy.star`, `policy.toml` and the other
  owner-controlled files: `HasActiveOwnerLGTM` keeps skipping every
  author. An agent can't get a change to the rules landed with its own
  person's approval.
- **`reviewers()`.** Unchanged: authors are never waited on.
- **Custom groups.** As for `OWNERS`: `by = [group("dana"), HUMANS],
  self = True` works.

Inside `any_of` and `all_of` the option works per child, as `by` does.
A lane contributor's LGTM never counts at all (they have no write), so
lanes are untouched.

`dropImplied` must not let an unmet `self = True` requirement hide an
unmet plain one: the person's own LGTM meets the first and not the
second. `available` counts an agent-only author as someone who could
still approve a `self = True` requirement, so a solo owner's agent work
is not `Unmeetable`: automerge waits for the person, and `gs stack` asks
for their LGTM instead of offering the bypass.

### Resets

- The person approves, then the agent pushes a `revised` or `extended`
  patchset: every LGTM is withdrawn, as today. The person reads the new
  version and approves again.
- The agent's push is a `rebase` (the base moved, the diff did not): the
  LGTM stays, as today.
- The person approves, then pushes a patchset of their own: LGTMs reset
  as for any content push, and the person is now an ordinary author, so
  a new LGTM of theirs no longer counts for `self = True`. Someone else
  approves, or the person asks the agent to make the change instead.
- The person approves a stale tab: the agent pushed patchset 4 while the
  page still showed patchset 3. The server refuses the LGTM as
  `lgtm_outdated`, for this LGTM as for every other.

### `AGENTS_BYPASS`

```python
AGENTS_BYPASS = False

def review(r):
    reqs = [check("build-and-test")]
    if r.agent:
        reqs.append(lgtms(1, by = HUMANS, self = True))
    return reqs
```

- `AGENTS_BYPASS` is a top-level constant like `OWNERS_BYPASS`: a bool,
  `True` when unset, and anything else fails the script when it
  compiles. It is carried as `Result.AgentsBypass` beside
  `Result.OwnersBypass`.
- With it `False`, a land or a verdict for an agent token is judged as
  automerge's is: an owner's or site admin's agent gets no bypass of the
  approval rules or of `issue_required`, and `gs stack` and the review
  page do not offer it the bypass. Nor does it get the only owner's
  waiver on their own change to an owner-controlled file
  (`ApprovalStatus.SoleOwnerFix`), which is an owner's like the bypass.
- With it `False`, `--skip-checks` with an agent token is refused as
  `403 agent_cannot_skip_checks`. The refusal comes where the land reads
  the policy (`landPlanGate`), since the earlier gate
  (`landStartGate`) has not read it yet.
- The caller's kind travels with the land: `Approver` gains `Agent`,
  and `LandRequest` and `LandPlan` gain `LanderAgent`, set from
  `AgentToken` by the HTTP land.
- Like `OWNERS_BYPASS`, it holds only while the script runs. A
  `policy.star` that fails on a review falls back to the defaults on the
  owner's fix path, where an agent's owner is treated as a person.
- Without a `policy.star` there is nowhere to set it, and agents keep
  the bypass.

With `AGENTS_BYPASS = False`, an agent token alone can land only what
the policy lets land without a person: checks, `lgtms` from others, and
nothing that asks for `HUMANS`.

### Can a person's token launder an agent's approval?

GitStack can tell an agent's token from a person's. It can't tell who is
using a token. An agent usually runs as the same operating system user,
on the same machine, as the person's own `gs` profile, and can run
`gs --profile dana review approve R12` or read `gs auth token`. Such an
LGTM counts as the person's. "A human read it" is only as strong as the
person's care with their own token, which is true of every credential.
The docs say plainly: give an agent only its agent token (a `--profile`
pinned in its worktree, or `GS_TOKEN`), and keep the person's own
profile away from places where agents run unattended.

### What people see

- **Review page.** A self-approval reads "LGTM on patch 3 (self,
  agent-written)" beside dana in the people panel
  (`ui/widgets/action-panel/people.ts`), so a later reader can see that
  no second person approved the review.
- **`gs stack`.** A review whose approval rests on a self-approval says
  `approved by dana (self, agent-written)` under its row.
- **API.** The approval verdict lists the accounts whose LGTMs counted
  as self-approvals (`ApprovalStatus.SelfApproved`), and the review
  summary and aggregate carry their handles, so the UI and gs read the
  judge's answer rather than recomputing it.
- **Audit trail.** The patchsets keep `pushed_by_ulid` and
  `pushed_by_agent`; the LGTM op keeps its author, `client_kind`, the
  patchset it names and its time. Nothing new is stored.

## Teams

A team's policy today, such as

```python
def review(r):
    reqs = [lgtms(1)]
    if r.agent:
        reqs.append(lgtms(1, by = HUMANS))
    return reqs
```

was written knowing the author's LGTM never counts: an agent's review
needs a person other than its author. If `HUMANS` included the author by
default, the author's own LGTM plus a teammate's agent's LGTM would land
it, and no second person need read it. Changing what an existing policy
admits, without the policy saying so, is the one thing a landing policy
must not do; so the option is per requirement.

A solo person supervising agents writes the policy under
`AGENTS_BYPASS` above. A team that wants a second person on everything
and a human reader of agent code writes `lgtms(1, by = HUMANS)` without
`self = True`. A team content with "the author read their agent's code,
and anyone else approved" writes `lgtms(1)` plus the `self = True` line.

`self = True` asserts that a human read the change. It never asserts
that a second person did. In particular it can't stop a person from
pushing their own code through their agent's token and approving it
themselves; that is the same person, and a policy that needs a second
person says so without `self = True`.

## Migration and compatibility

- **Existing policies.** Unchanged in what they admit: `self` defaults
  to `False` and `AGENTS_BYPASS` to `True`.
- **Existing reviews.** Nothing to backfill. Patchsets from before
  `pushed_by_agent` existed read false, so their pushers are ordinary
  authors and can't self-approve: the safe direction.
- **Storage.** No migration: everything the judge reads is stored
  already.
- **Older gs clients.** The verdict comes from the server, so an older
  gs shows the right state, without the self-approval line. It prints
  `agent_cannot_skip_checks` as a plain error with its message.
  `gs policy check` runs the script inside gs, so an older gs fails on a
  script that uses `self =` or `AGENTS_BYPASS` (the latter only if it is
  not a bool, which an older gs does not check) until it is updated.

## What changes where

- `internal/policyscript`: `lgtmsBuiltin` accepts `self = False` and
  fails unless `by` includes `HUMANS` when it is true; `Requirement`
  gains `Self`, in its JSON (so memoized results key on it), `String`
  and `Label`. `Compile` reads `AGENTS_BYPASS` as it reads
  `OWNERS_BYPASS`; `Result.AgentsBypass` rides the subprocess frame and
  `clone` as `OwnersBypass` does.
- `internal/server/review/policy`: `AgentOnlyAuthors(rev, prAuthors)`
  beside `ReviewAuthors`; `scriptJudge.count` and `available` admit an
  agent-only author for a `Self` requirement; `dropImplied` skips `Self`
  requirements as implying ones; `ApprovalStatus.SelfApproved`.
  `Approver.Agent` and `AgentsBypass(res)`; `EvaluateApprovals` and
  `Bypasses` grant an agent caller no bypass when the script says
  `AGENTS_BYPASS = False`.
- `internal/server/gitserver`: `LandRequest.LanderAgent` and
  `LandPlan.LanderAgent`, copied by `gitserver/local`.
- `internal/server/httpapi`: the land sets `LanderAgent`; the land gate
  passes it to `validateLandPolicy` and `issueRequiredErr`, and refuses
  `agent_cannot_skip_checks`; `branches_manifest_get.go` and
  `pr_merge_gate.go` pass `AgentToken(ctx)`.
- `internal/server/review/aggregate/capabilities.go`: the caller's kind
  for the bypass, and the self-approvers' handles.
- `ui/widgets/action-panel/people.ts`: the self-approval wording.
- `internal/gs/stack/stack.go`: the `approved by dana (self,
  agent-written)` line.
- Tests: the builtin and the constant; the judge (agent-only author
  counted under `self`, ordinary author not, an agent's LGTM not,
  `dropImplied`, `Unmeetable` with a solo owner); the bypass and
  `--skip-checks` for agent callers under both settings; an integration
  test of the solo flow (agent pushes, person approves, agent lands) and
  of a person's push ending self-approval.

## Docs and skill

- `marketing/content/docs/17-policy-star.md` and
  `10-writing-a-landing-policy.md`, and
  `docs/operations/landing-policy.md`: `self` in the `lgtms` reference;
  the agent-only author rule; `AGENTS_BYPASS`; the solo and team
  examples.
- `marketing/content/docs/03-gitstack-for-agents.md`: its identity and
  "keep a person in the loop" recipes.
- `docs/api/error-codes.md`: `agent_cannot_skip_checks`.
- `internal/gs/skill/gitstack.md`: that a person can approve their
  agent's reviews under `self = True` and the agent should give them the
  review's URL; that `AGENTS_BYPASS = False` takes the bypass and
  `--skip-checks` from agents; "let the agent carve and push its own
  work".

## Alternatives considered

- **Make `HUMANS` include the author by default.** The simplest change
  and what a solo user wants, but it silently widens every existing
  policy that uses `HUMANS` (see "Teams"). Not chosen.
- **A top-level constant** such as `SELF_APPROVE_AGENT_WORK = True`. Easy
  to read, but it can't be scoped by path or by group, and it reads as a
  switch for the whole repo when the decision is about one requirement.
  Not chosen.
- **A group** (`SELF` or `SUPERVISOR`). Groups describe who the reviewer
  is; this is about the reviewer's relation to the review, and
  combining it with the all-of-these-groups rule of `by` reads oddly
  (`by = [OWNERS, SELF]`). Not chosen.
- **Decide by the latest patchset, or by any patchset.** Both let
  hand-written code ride on one agent push. Not chosen (decision 2).
- **A separate account for each agent.** Works today: the agent's
  account is a writer and the person approves its reviews as an ordinary
  reviewer. It costs a seat and a grant per agent, splits attribution
  from the person who answers for the work, and lets the agent's account
  approve the person's reviews. It stays available to teams that prefer
  it.
- **Commit trailers** (`Co-authored-by: an agent`). Anyone can write
  them; identity comes from tokens. Not chosen.
- **Only a browser LGTM self-approves.** Proposed in the draft, with a
  server-stamped `via` on each LGTM, so that an agent holding its
  person's CLI token could not approve as them. Joel chose any person
  credential (decision 3), and the `via` field went with it.
- **Agent tokens never bypass, by default.** Proposed in the draft. Joel
  chose an opt-out, `AGENTS_BYPASS = False` (decision 4), so existing
  repos keep working as they do.
- **Two LGTM slots per account**, one for the person and one for its
  agents, so an agent's later LGTM can't replace its person's. Cleaner,
  but it changes the LGTM ops, the projection, the summary table and
  every surface that lists LGTMs. The draft proposed guards instead (an
  agent token may not approve its own account's review, nor replace or
  withdraw its person's LGTM); see "Later".

## Risks

- **Rubber stamps.** A self-approval proves a person approved the
  current diff, not that they read it. That is true of every LGTM; the
  "self, agent-written" label makes it visible to anyone who looks
  later.
- **Shared credentials.** An agent that can use its person's token can
  approve as them (see above). The docs say to keep them apart.
- **Losing self-approval by touching the review.** A person who fixes a
  typo in the agent's review can no longer self-approve it. The rule is
  strict on purpose; the docs say to ask the agent for the change.
- **An agent overwriting its person's LGTM.** The two share one slot, so
  an agent that approves after its person turns the review's LGTM into
  an agent's, and the review stops meeting `HUMANS`. That fails safe and
  the review page shows it; the guards under "Later" would prevent it.
- **Judge complexity.** `count`, `available` and `dropImplied` gain a
  case each. The judge tests cover each one, and `gs policy check`
  shares the code.

## Later

- Agent-only status through an abandon's absorb, so a person keeps
  self-approval on the review that took an abandoned agent review's
  commits.
- Restructuring without new content: a split, fold or reorder by the
  person whose resulting commits are exactly ones the agent already
  pushed could keep the agent-only status.
