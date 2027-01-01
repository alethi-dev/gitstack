// TS mirrors of the Go aggregate wire shapes in
// internal/server/review/aggregate (aggregate.go, capabilities.go).
// The Go struct json tags are the source of truth; drift is caught by
// ui/server/contract_wire_test.go, which asserts every reachable Go wire
// field appears here.

export interface Identity {
  ulid: string;
  handle: string;
  name: string;
  avatar_url: string;
  // bot: an integration's token wrote it (a CI service), not a person.
  bot?: boolean;
}

export interface Predecessor {
  review_id: string;
  patchset_num: number;
}

export interface Patchset {
  num: number;
  kind: string;
  tip_sha: string;
  tip_tree_sha: string;
  base_sha: string;
  base_tree_sha: string;
  commit_shas: string[];
  old_tip_sha?: string;
  predecessor?: Predecessor;
  branch_push_id: string;
  created_at: string;
  pushed_by: Identity;
  pushed_by_agent?: boolean;
  rewrite_id?: string;
}

export type AnchorKind = "review" | "change" | "file" | "line" | "range";

// AnchorSide is the side of the diff a line anchor's numbers count on:
// "old" lines are lines of the diff's base (a removed line), "new" (or no
// side, every anchor before sides existed) lines of the change.
export type AnchorSide = "new" | "old";

export interface Anchor {
  kind: AnchorKind;
  commit_sha?: string;
  file?: string;
  start_line?: number;
  end_line?: number;
  side?: AnchorSide;
}

export interface DisplayPosition {
  status: "active" | "outdated" | "deleted";
  file?: string;
  start_line?: number;
  end_line?: number;
  // "old" when the lines are old-side lines of the view's default diff
  // base; absent on the new side.
  side?: "old";
}

export interface Thread {
  resolved: boolean;
}

export interface Comment {
  comment_id: string;
  review_id: string;
  author: Identity;
  body: string;
  body_html?: string; // server-rendered sanitized HTML (internal/markdown)
  anchor: Anchor;
  display?: DisplayPosition;
  thread: Thread;
  created_at: string;
  edited: boolean;
  parent_id?: string;
  client_kind?: string;
  tool_name?: string;
  // A maintainer hid the comment, or blocked its author on the repo; it
  // comes with no body.
  hidden?: boolean;
}

// StackThread is a thread-root comment on a sibling review of the same
// stack — slim rows (no bodies) for the review page's stack-wide comment
// rail. Mirrors aggregate.StackThread on the Go side.
export interface StackThread {
  comment_id: string;
  review_id: string;
  review_title: string;
  author: Identity;
  anchor: Anchor;
  created_at: string;
  resolved: boolean;
}

export interface LGTM {
  reviewer: Identity;
  status: "active" | "withdrawn";
  withdrawn: boolean;
  granted_at_patchset: number;
  latest_created_at: string;
  op_id: string;
  client_kind?: string;
  // The landing policy never counts this LGTM (its giver has no write
  // access): shown, never counted.
  non_member?: boolean;
}

/** A group a review can request: the repo's owners, or a named group()
 * of its policy.star. */
export interface ReviewerGroup {
  /** "owners" or "policy:<name>". */
  key: string;
  name: string;
  size: number;
}

/** One requested reviewer, or someone else holding an LGTM, and where
 * they stand (aggregate.ReviewerState). */
export interface ReviewerState {
  /** A user's ULID, a group key, or a requested handle naming no user. */
  key: string;
  kind: "person" | "group";
  person?: Identity;
  group?: ReviewerGroup;
  /** On the review's reviewer list; false for an unrequested LGTM. */
  requested: boolean;
  state: "approved" | "outdated" | "commented" | "waiting" | "cannot_approve";
  /** The patchset and client of the LGTM behind approved or outdated
   * (outdated: a new patchset with new content withdrew it). */
  lgtm_patchset?: number;
  lgtm_client_kind?: string;
  /** Unresolved threads they started (a group: the member who met it). */
  open_threads: number;
  source: "github" | "gitstack";
  /** The review's own change, apart from its stack's list. */
  override?: "add" | "remove";
  /** The member whose LGTM met a group request. */
  met_by?: Identity;
  /** A person's groups among those the review may request ("owners", a
   * policy group's name). */
  groups?: string[];
}

export interface ReReviewRequest {
  addressee: Identity;
  author: Identity;
  message?: string;
  created_at: string;
  op_id: string;
}

// Go side is *string with no omitempty (always serialized, null when
// unset). A permissive string|null avoids fixture churn as the backend
// adds new block reasons.
export type LandBlockedBy = string | null;

// LandApproval details an approval blocker (no_lgtm, reviewers_pending,
// owners_approval_required, policy_invalid, policy_blocked) under the repo's
// landing policy (.gitstack/policy.star): the blocking review's LGTMs against
// what its lgtms() asks for, the requested reviewers still to approve, and
// whether it needs an owner's LGTM.
// summary spells out everything missing. Null for any other blocker.
export interface LandApproval {
  review_id: string;
  lgtms: number;
  lgtms_needed: number;
  waiting_on: string[];
  owner_lgtm_needed: boolean;
  summary: string;
  // unknown_pusher: a pull request's review GitStack can't tell who pushed
  // to, so no LGTM counts on it.
  unknown_pusher?: boolean;
  // needs: summary's pieces, its policy.star blocks marked; absent from a
  // server too old to send them.
  needs?: PolicyNeed[];
}

// PolicyNeed is one thing a review lacks (policy.Need), or one policy.star
// warning. text is the whole of it on one line; name and key are the same
// split short: a few words naming it ("Migration edited") and what it is
// about (a path, a place in policy.star, "1 of 2"). detail and source say
// more. An older server, or a policy.toml, sends text alone. block: a
// policy.star block, which no LGTM clears.
export interface PolicyNeed {
  text: string;
  name?: string;
  key?: string;
  detail?: string;
  source?: PolicySource;
  block?: boolean;
  // always: always(r) asked for it, so no check result can reach it.
  always?: boolean;
  // groups: the groups an LGTM need asks LGTMs of ("owners", a policy
  // group's name); empty when anyone who can approve meets it.
  groups?: string[];
}

// PolicySource is the policy.star line a script error points at (policy.Source).
// base: the base branch's file, the policy reviews are judged by, not the
// review's own.
export interface PolicySource {
  path: string;
  line: number;
  col: number;
  text: string;
  base?: boolean;
  // review: the review whose own policy.star this is, when it is not the
  // one on the page (set by the page, never sent).
  review?: string;
}

export interface Capabilities {
  // can_write: the viewer may write the repo; absent for a viewer who
  // cannot, who then gets no land step.
  can_write?: boolean;
  can_land: boolean;
  land_blocked_by: LandBlockedBy;
  // Optional so older fixtures without it still type-check.
  land_approval?: LandApproval | null;
  land_review_count: number;
  // The owner bypass: the caller is a repo owner (or site admin) the policy
  // lets land without its LGTMs (OWNERS_BYPASS), and one who may land past
  // required checks (skip_checks). can_land already counts the LGTM bypass;
  // the bar offers either only as an explicit "land anyway". Optional for
  // old fixtures.
  can_bypass_approvals?: boolean;
  can_skip_checks?: boolean;
  can_abandon: boolean;
  // can_abandon_stack: the caller may abandon every open review of the stack
  // at once (a repo owner, or the author of each). Optional for old fixtures.
  can_abandon_stack?: boolean;
  can_lgtm: boolean;
  can_withdraw_lgtm: boolean;
  // stack_lgtm_ids: the open reviews of the stack, bottom first and this one
  // included, the viewer may LGTM, which POST .../lgtm_stack LGTMs. Empty on
  // their own review. Optional for old fixtures.
  stack_lgtm_ids?: string[];
  can_request_re_review: boolean;
  can_comment: boolean;
  re_review_eligible_addressees: Identity[];
  resolvable_thread_ids: string[];
  // Resolved threads the viewer may reopen (unresolve). Optional so older
  // fixtures without it still type-check.
  reopenable_thread_ids?: string[];
  splittable_at_shas: string[];
  mergeable_with_lower: string | null;
  mergeable_with_upper: string | null;
  reorderable: boolean;
  editable_comment_ids: string[];
  deletable_comment_ids: string[];
  // PR-synced reviews (Origin == "github-pr"): stacking ops are suppressed and
  // these PR-specific actions become available. False/absent on native reviews.
  is_pr_synced: boolean;
  can_eject: boolean;
  can_merge_pr: boolean;
  can_close_pr: boolean;
  can_comment_pr: boolean;
  // Open PR-synced review + write access: caller may reply to inline review
  // comments and start new inline comments (write-back to GitHub). False/absent
  // on native reviews and closed PRs.
  can_comment_pr_inline: boolean;
  // Open PR-synced review + write access, and the caller did not write the
  // PR: they may approve or request changes on GitHub as themselves
  // (POST .../pr/review). Absent on older payloads.
  can_review_pr?: boolean;
  // can_set_automerge: caller may toggle the stack-level automerge flag (write
  // access, the review's author or a repo owner, open native review). The
  // flag's current value rides on ActionPanelProps.automergeEnabled, not here.
  can_set_automerge: boolean;
  // can_set_ready: the caller may move the stack's ready line at this
  // review (POST .../reviews/{id}/ready): open in its stack, native, and
  // the caller may push to the stack. Absent when false.
  can_set_ready?: boolean;
  // can_revert: the caller may open a revert stack for this landed review
  // (POST .../revert): write access and a squash or merge land.
  can_revert?: boolean;
  // can_run_checks: the caller may start the required checks on this review's
  // tip (POST .../checks/run): write access, a [checks] dispatch workflow,
  // and the open top of its stack with GitHub's branch at its tip.
  // checks_started: GitStack started them on this tip in the last few minutes.
  can_run_checks?: boolean;
  checks_started?: boolean;
  // can_cancel_checks: the caller may cancel the CI GitStack started on this
  // review's tip (POST .../checks/cancel): write access, a native open
  // review, and a start that may still be running (on GitHub Actions
  // through a mirror whose App can cancel runs, or a CI integration's
  // build).
  can_cancel_checks?: boolean;
  // mirror_pending: the open top review's required checks have not reported
  // and the push of its tip to GitHub is still queued or running.
  mirror_pending?: boolean;
  // land_targets: each stack prefix the caller could land from this review,
  // this review first, then each open review below it down to the bottom.
  // Empty when the caller can't write or the review isn't a native open one.
  land_targets?: LandTarget[];
  // lane_starts_ci: the open top of a contributor's lane whose required
  // checks have not run; the viewer's land starts them instead of landing.
  lane_starts_ci?: boolean;
  // can_approve_ci: the viewer can write, and this is the open top of a
  // contributor's lane whose required checks have not run on a tip no
  // approval covers, so POST .../reviews/{id}/ci approves CI on the tip
  // and runs it without landing.
  can_approve_ci?: boolean;
  // ci_approval: the lane review's newest CI approval, on whichever tip;
  // compare its tip with the latest patchset's. Absent off a lane, or when
  // the review has none.
  ci_approval?: CIApproval | null;
  // ci_files: with can_approve_ci, the files the lane's change touches
  // that CI setup reads; an approval of them sends confirm_ci_files.
  ci_files?: CIFile[];
  // blocked: the repo's maintainers blocked the viewer.
  blocked?: boolean;
  // denounced: the repo's trust list denounces the viewer, who may not
  // comment or LGTM here.
  denounced?: boolean;
  // can_resolve_threads: the viewer may resolve threads here at all (a
  // writer, or a contributor on their own lane).
  can_resolve_threads?: boolean;
  // can_hide_comments: the viewer may hide and show again comments here.
  can_hide_comments?: boolean;
  // blockable_authors / blocked_authors: for a repo owner, the ULIDs of
  // comment authors here they may block, and the ones already blocked.
  blockable_authors?: string[];
  blocked_authors?: string[];
}

// CIApproval is a writer's approval of CI on one tip of a contributor's
// lane review: who approved (a handle), the tip and the patchset it was,
// and who withdrew it with a cancel (absent while it stands).
export interface CIApproval {
  by: string;
  tip: string;
  patchset: number;
  cancelled_by?: string;
}

// CIFile is a file a lane's change touches that CI setup reads (a
// workflow, a pipeline, a tool version file), with its line counts.
export interface CIFile {
  path: string;
  added: number;
  removed: number;
}

export interface LandTarget {
  review_id: string;
  title: string;
  review_count: number;
  // The tip of the review's latest patchset, which a land through it merges.
  tip_sha?: string;
  can_land: boolean;
  land_blocked_by: LandBlockedBy;
  land_approval?: LandApproval | null;
  // Required-checks verdict for the target's tip ("success", "failure",
  // "pending", "missing", "disabled"), and the failing check names.
  checks_state?: string;
  failing_checks?: string[];
  // On-demand CI for the target's tip: blocked only because no checks
  // reported, the tip is not the branch head, and the repo mirrors to
  // GitHub, so POST .../reviews/{id}/ci can run CI on it.
  can_run_ci?: boolean;
}

// Loosely typed: the Go side is *manifest.Manifest. Plan 4 never reads
// its fields, so a permissive shape avoids coupling to the manifest pkg.
export interface BranchManifest {
  branch: string;
  branch_tip: string;
  reviews: Array<{ review_id: string; tip_sha: string }>;
  resolves: string[];
  // Stack-scoped linked issues: closed by the server once every review on
  // the branch is landed or abandoned and at least one landed — a stack
  // abandoned wholesale never closes its issues.
  fixes?: number[];
  // The branch the stack lands into when it is not the repo's default
  // branch; absent means the default.
  base?: string;
}

// ReviewApproval is the repo's approval-policy verdict on an open review, the
// same for every viewer (no owner bypass): LGTMs from writers or owners
// against what lgtms() asks for, requested reviewers still to approve,
// whether an owner's LGTM is needed, and a summary of what is missing.
export interface ReviewApproval {
  approved: boolean;
  lgtms: number;
  lgtms_needed: number;
  waiting_on: string[];
  owner_lgtm_needed: boolean;
  summary: string;
  // unmeetable: only the author could give what it lacks (no other owner
  // for its owner LGTM, too few other writers for its LGTMs), so it can't
  // be approved and auto-merge would wait forever.
  unmeetable?: boolean;
  // unknown_pusher: a pull request's review GitStack can't tell who pushed
  // to, so no LGTM counts on it (unmeetable is set too).
  unknown_pusher?: boolean;
  // self_approved: handles of authors whose own LGTM counted on their
  // agent's work (lgtms(self = True) in policy.star).
  self_approved?: string[];
  // policy_blocked: the repo's policy.star blocks the review (a block(), or
  // the review's own policy.star failing on it); summary says why.
  policy_blocked?: boolean;
  // needs: summary's pieces, its policy.star blocks marked.
  needs?: PolicyNeed[];
  // pending: the per-review checks policy.star read before they finished;
  // the verdict is provisional ("Waiting on triage") and needs are what it
  // needs now.
  pending?: string[];
}

// ReviewChecks is aggregate.Checks. state is the required-check verdict:
// "success", "pending", "failure", "missing", or "disabled" (none required).
export interface ReviewChecks {
  state: "success" | "pending" | "failure" | "missing" | "disabled";
  required: CheckRow[];
  optional: CheckRow[];
  // advisory: checks the review's own new policy.star asks for and the
  // base's does not; they never gate, so a failing one is amber.
  advisory?: CheckRow[];
  // errored: how many required checks errored or timed out.
  errored?: number;
  // policy_broken: a required check names a builder the repo lacks (its
  // row's reason says which); can_add_builder: the viewer owns the repo.
  policy_broken?: boolean;
  can_add_builder?: boolean;
}

// CheckRow is one check by name; "missing" is a required check that has not
// reported on the tip.
export interface CheckRow {
  name: string;
  state: "passing" | "failing" | "running" | "missing" | "errored";
  url?: string;
  // detail: why a check that is not a CI run fails (the CLA check).
  detail?: string;
  // summary: the builder's one line about the result. Plain text.
  summary?: string;
  // Under a policy.star: the builder the check is pinned to, the review a
  // per-review check gates, whether always(r) asked for it, whether it is
  // advisory, and why no builder can run it ("no builder named triage-bot").
  builder?: string;
  review?: string;
  always?: boolean;
  advisory?: boolean;
  reason?: string;
  // carried_from: the reviewed tip a landed check's result ran on, when the
  // row is for another commit: one a squash or rebase land made from it, or
  // a lower review's tip in a batch, whose batch checks ran on the land's
  // top tip. carried_review: the review whose tip it is.
  carried_from?: string;
  carried_review?: string;
}

// ReviewFindings is aggregate.Findings: the review's per-review checks'
// findings on its tip, at most 5 in top (blocking first), and the total.
export interface ReviewFindings {
  top: ReviewFinding[];
  total: number;
}

export interface ReviewFinding {
  check: string;
  builder?: string;
  key: string;
  severity: "high" | "medium" | "low";
  path?: string;
  line?: number;
  message: string;
  detail?: string;
  blocking?: boolean;
  dismissed?: boolean;
  dismissed_by?: string;
  dismissed_as?: "false_positive" | "accepted_risk" | "fixed_elsewhere";
  dismissed_reason?: string;
}

export interface AggregateReview {
  review_id: string;
  repo: string;
  branch_name: string;
  base_branch: string;
  position_in_stack: number;
  stack_size: number;
  title: string;
  status: "open" | "landed" | "abandoned";
  created_at: string;
  /** The latest of the review's creation, patchsets, land and abandon. */
  updated_at: string;
  /** When anything last happened on the review: updated_at's events, its
   * comments, replies, resolves and LGTMs, and title, merge kind or
   * reviewer edits. */
  activity_at: string;
  default_merge_kind: string;
  landed_at?: string;
  landed_merge_kind?: string;
  landed_commit_sha?: string;
  /** The commit the landed commits sit on; a rebase land reverts as landed_base_sha..landed_commit_sha. */
  landed_base_sha?: string;
  /** Who landed the review; absent on reviews landed before it was recorded. */
  landed_by?: Identity;
  /** Shared by every review landed in the same land operation. */
  land_id?: string;
  abandoned_at?: string;
  abandoned_reason?: string;
  author: Identity;
  reviewers: Identity[];
  /** Requested people and groups, and anyone else holding an LGTM. */
  reviewer_states: ReviewerState[];
  /** The review's policy.star returns reviewers(): its requested
   * reviewers gate the land, and only a repo admin removes them. */
  policy_reviewers: boolean;
  patchsets: Patchset[];
  comments: Comment[];
  lgtms: LGTM[];
  re_review_requests: ReReviewRequest[];
  manifest: BranchManifest | null;
  capabilities: Capabilities;
  // Thread roots on manifest-listed sibling reviews of the same stack;
  // omitted when no sibling has thread roots that survive the ?filter.
  stack_threads?: StackThread[];
  // The repo's approval-policy verdict on this open review, the same for
  // every viewer (no owner bypass); null when the review is not open. The
  // page's LGTM marks show when it is approved with at least one LGTM
  // (approval.lgtms): with no lgtms() an unreviewed review is approved.
  approval?: ReviewApproval | null;
  // Per open review of the stack (this one included): meets the approval
  // policy the same way, and how many LGTMs from writers or owners it
  // holds. The stack rail marks a row LGTM when both say so.
  stack_approved?: Record<string, boolean>;
  stack_lgtms?: Record<string, number>;
  // The ready line: ready says this open review is at or below it,
  // ready_through names the stack's top ready review ("" when nothing is
  // ready), and stack_ready says it per open review of the stack. Only
  // ready reviews notify requested reviewers and show on other people's
  // dashboards.
  ready?: boolean;
  ready_through?: string;
  stack_ready?: Record<string, boolean>;
  // The repo's policy.star warn() messages for this open review, split as
  // needs are; they never block. Omitted when there are none.
  policy_warnings?: PolicyNeed[];
  // The CI on the tip Land is gated on (the latest patchset), from the same
  // live read that gates can_land: the required-check verdict with one row
  // per required check, and the other checks reported on that tip. The
  // review bar counts only required. Absent before the server layers it on.
  checks?: ReviewChecks | null;
  // verdict: an open review's status in the status bar's words
  // ("Approved", "Waiting on triage", "Needs an LGTM", "Policy broken",
  // "2 checks errored"); provisional: it waits on checks policy.star read
  // before they finished.
  verdict?: string;
  provisional?: boolean;
  findings?: ReviewFindings;
  // Origin marks a PR-synced review ("github-pr"); origin_ref carries the PR
  // number. Both omitted (absent) on native reviews.
  origin?: string;
  origin_ref?: string;
  // The review's stack, added by the server's live aggregate (the API and
  // the review page's seed); absent when it could not be read.
  stack?: StackRef;
  // The latest patchset's own diff, sized (the diff GET
  // .../reviews/{id}/patch serves); absent when it could not be read.
  additions?: number;
  deletions?: number;
  changed_files?: number;
  // cla: a contributor's lane's standing under the repo's CLA, when its
  // policy names one; absent otherwise.
  cla?: CLAStatus;
  // issue_required: the landing policy's [issues] require_fixes needs the
  // stack to name an issue and it names none, the same for every viewer.
  // An owner whose bypass covers it keeps can_land; everyone else's land
  // is blocked issue_required.
  issue_required?: boolean;
  // automerge: the stack's auto-merge flag, the review tips it is pinned
  // to, and why the server turned a pinned flag off. Open reviews only;
  // absent when it could not be read.
  automerge?: AutomergeState;
}

export interface AutomergeState {
  enabled: boolean;
  // Review id to full commit id; absent when it lands whatever the tips are.
  expected_tips?: Record<string, string>;
  disarmed?: AutomergeDisarm;
}

// Why the server turned a pinned auto-merge off.
export interface AutomergeDisarm {
  code: "tip_moved" | "review_added";
  review_id: string;
  expected_tip?: string;
  tip: string;
  // "push", "land" (restacked by a land), another operation, or
  // "land_refused" (the automerge land found the pin stale).
  cause?: string;
  message: string;
  at: string;
}

/**
 * A review's stack. id is the id of the review that opened it, stable as
 * the stack lands; url is the branch page in the web UI.
 */
export interface StackRef {
  id: string;
  branch: string;
  base: string;
  url: string;
}

export interface ApiErrorEnvelope {
  error: {
    code: string;
    message: string;
    details?: Record<string, unknown>;
  };
}

// Slice 6 comment drafts. A draft is either a new-comment "compose" (keyed
// by its line anchor) or a "reply" to an existing thread root. Persisted in
// localStorage by drafts.ts; surfaced for batch submit by publishAll.ts.
export type DraftKind = "compose" | "reply";

export interface Draft {
  key: string; // stable localStorage key (see drafts.ts key scheme)
  kind: DraftKind;
  repo: string;
  reviewId: string;
  patchsetNum: number;
  anchor?: Anchor; // compose drafts only
  replyToCommentId?: string; // reply drafts only (root comment ULID)
  body: string;
  savedAt: number; // epoch ms
}

// CLAStatus is a lane's standing under its repo's CLA.
export interface CLAStatus {
  path: string;
  url: string;
  blob?: string;
  // agreed: the lane's owner, owner (a handle), agreed to the CLA as the
  // base branch has it.
  agreed: boolean;
  owner: string;
  // can_agree: the viewer is the lane's owner and has not agreed yet.
  can_agree?: boolean;
  // unknown_author: a commit author the land refuses (neither the owner's
  // email nor a writer's; "<>" for a commit with no email).
  unknown_author?: string;
  // waiting: the open lane's land waits on the CLA, until its check
  // passes, whoever is looking.
  waiting?: boolean;
  // state: the open lane's CLA check, the land gate's own verdict, with
  // detail saying why it fails; accepted_emails, the owner's emails a
  // commit may carry (for the owner alone, when one is refused).
  state?: "passing" | "failing";
  detail?: string;
  accepted_emails?: string[];
}
