// The review bar's status button, as data: three tiles in a fixed order
// (approvals, checks, stack) and a headline naming the next thing to happen
// ("1 more LGTM"). Each tile reads its own gate, so passing CI stays green
// while an LGTM is missing. Fill means severity: ok is done, wait is
// waiting, bad is a real failure, missing is expected but not reported and
// idle is not run yet (both grey: nothing failed), landed and gone end a
// review. Pure: no DOM.
import type {
  AggregateReview,
  Capabilities,
  CheckRow,
  LandApproval,
  LandTarget,
  PolicyNeed,
} from "../shared/api-types";
import { laneCIOf, laneCINote } from "./laneCI";

export type Gate = "approvals" | "checks" | "stack";
export type Tone = "ok" | "wait" | "bad" | "missing" | "idle" | "landed" | "gone";
// The headline's color: green when ready, amber while waiting, red when
// blocked, quiet for a state that needs nobody (untested), violet once landed.
export type HeadTone = "ok" | "wait" | "bad" | "quiet" | "landed";

export interface Tile {
  gate: Gate;
  tone: Tone;
  // A failing check while others still run.
  mix?: boolean;
}

// The review header's status chip beside the title (views.reviewChip):
// one state named by the same chain as the headline, so the chip and the
// bar never disagree. ui/server/review_chip.go computes it for the first
// paint; the island stamps it from here after that (headerChip.ts). The
// chip says the state in a word: "need" Needs LGTM, "cla" Needs CLA,
// "approval" Needs approval (a lane's CI waits on a maintainer), "syncing"
// Syncing (GitHub does not have the tip yet), "running", "failing",
// "rebase", "blocked" (another stack blocker, or the landing policy), "ready", "landed",
// "abandoned" and "neutral" No checks. "reverted" is the server's alone: the
// aggregate does not know a landed review was reverted.
export type ChipState =
  | "ready"
  | "need"
  | "cla"
  | "approval"
  | "syncing"
  | "running"
  | "failing"
  | "rebase"
  | "blocked"
  | "landed"
  | "reverted"
  | "abandoned"
  | "neutral";

export interface Status {
  // chip: the header chip's state (ChipState).
  chip: ChipState;
  // cla: the land waits on the lane's contributor agreeing to the repo's
  // CLA; null when it does not.
  cla: { owner: string; path: string } | null;
  // claCheck: the open lane's CLA check row, the land gate's verdict;
  // null with no CLA. It is never one of the CI checks.
  claCheck: CheckRow | null;
  tiles: Tile[];
  headline: string;
  headTone: HeadTone;
  approvals: ApprovalsState;
  checks: ChecksState;
  stack: StackState;
  // warnings: the repo's policy.star warn() messages for this open review;
  // they never block.
  warnings: string[];
  // Accessible name: every gate in words.
  label: string;
}

export interface ApprovalsState {
  // hidden: the repo asks no approvals of this review (or of the reviews
  // below it), so the bar shows no approvals tile.
  hidden: boolean;
  tone: Tone;
  // "1 of 2" against the policy's minimum; "" when it asks none.
  count: string;
  // The next thing approvals need, "" when approved.
  next: string;
  // The popover row's right-hand text: the count, or what is missing when
  // the count does not show it ("Owner approval required").
  detail: string;
  // needs: the popover's line for each thing the review lacks, its
  // policy.star blocks marked: every one while a block stops the land,
  // else while it lacks more than the row's detail can say; empty
  // otherwise.
  needs: PolicyNeed[];
}

export interface ChecksState {
  tone: Tone;
  mix: boolean;
  // The required checks' line in the popover ("4 of 4 passing").
  summary: string;
  next: string;
  required: CheckRow[];
  optional: CheckRow[];
  optionalSummary: string;
  optionalTone: "ok" | "wait" | "bad" | "quiet";
  // waiting: nothing has run because the run waits on someone (a lane's
  // contributor waits on a maintainer to approve CI): the headline and the
  // summary read amber though the tile stays grey.
  waiting?: boolean;
  // missingWord: what a required check that has not reported reads as,
  // "not reported" unless a lane's CI approval explains it ("not run",
  // "cancelled").
  missingWord?: string;
  // note: the line under the required checks: a lane's CI approval
  // (laneCINote), or, while a writer may approve CI, that it runs with the
  // repo's secrets; "" for none.
  note?: string;
  // approval: a lane's CI has not run because a maintainer has not
  // approved it on this tip. syncing: GitHub does not have the tip yet.
  // claHeld: a failing CLA check holds otherwise green checks.
  approval?: boolean;
  syncing?: boolean;
  claHeld?: boolean;
}

export interface StackState {
  hidden: boolean;
  tone: Tone;
  // The popover's stack line ("R22 to R24, up to date").
  summary: string;
  next: string;
}

const STACK_BLOCKERS: Record<string, string> = {
  needs_rebase: "Needs rebase",
  behind_base_branch: "Below not pushed",
  dependency_not_landed: "Below not open",
  not_in_stack: "Not in the stack",
  issue_required: "Needs a linked issue",
};

// stackBlocker is the short reason a stack code blocks the land, or null
// when the code is not about the stack.
export function stackBlocker(code: string | null | undefined): string | null {
  return (code && STACK_BLOCKERS[code]) || null;
}

function plural(n: number, one: string, many: string): string {
  return `${n} ${n === 1 ? one : many}`;
}

// openStack is the open reviews of the stack bottom first: the manifest's
// rows that the aggregate judges (stack_approved lists every open review),
// else just this review.
export function openStack(agg: AggregateReview | undefined, reviewId: string): string[] {
  const judged = agg?.stack_approved ?? {};
  const rows = (agg?.manifest?.reviews ?? [])
    .map((r) => r.review_id)
    .filter((id) => id in judged || id === reviewId);
  return rows.length > 0 ? rows : [reviewId];
}

function approvalsOf(
  agg: AggregateReview | undefined,
  caps: Capabilities,
  reviewId: string,
): ApprovalsState {
  const status = agg?.status ?? "open";
  const active = (agg?.lgtms ?? []).filter((l) => l.status === "active" && !l.withdrawn);
  if (status !== "open") {
    return {
      hidden: active.length === 0,
      tone: "ok",
      count: "",
      next: "",
      detail: "",
      needs: [],
    };
  }
  const own = agg?.approval;
  const needed = own?.lgtms_needed ?? 0;
  const count = needed > 0 ? `${Math.min(own?.lgtms ?? 0, needed)} of ${needed}` : "";
  // The repo's policy.star blocks this review, or the review below it that
  // blocks the land: no LGTM clears that, only a change to the review.
  // The landing policy itself is broken (a policy.toml that does not
  // parse, a policy.star that fails): no LGTM clears it, only a fix to it.
  if (caps.land_blocked_by === "policy_invalid") {
    return {
      hidden: false,
      tone: "bad",
      count,
      next: "Policy invalid",
      detail: "Invalid",
      needs: needsOf(caps.land_approval ?? own, true).map((n) => ({ ...n, block: true })),
    };
  }
  const blockedBelow = caps.land_blocked_by === "policy_blocked" ? caps.land_approval : null;
  if (own?.policy_blocked || blockedBelow) {
    const on =
      !own?.policy_blocked && blockedBelow && blockedBelow.review_id !== reviewId
        ? ` on ${blockedBelow.review_id}`
        : "";
    return {
      hidden: false,
      tone: "bad",
      count,
      next: `Blocked by policy${on}`,
      detail: "Blocked",
      needs: needsOf(own?.policy_blocked ? own : blockedBelow, true),
    };
  }
  // The land takes this review and every open review below it, so their
  // verdicts count too.
  const stack = openStack(agg, reviewId);
  const upTo = stack.slice(0, stack.indexOf(reviewId) + 1);
  const judged = agg?.stack_approved ?? {};
  const lowerUnapproved = upTo.some((id) => id !== reviewId && judged[id] === false);
  const ownApproved = own ? own.approved : true;
  const asksNone = !own || (needed === 0 && !own.owner_lgtm_needed && own.waiting_on.length === 0);
  if (ownApproved && !lowerUnapproved) {
    return { hidden: asksNone, tone: "ok", count, next: "", detail: count, needs: [] };
  }
  const blocking: LandApproval | null | undefined =
    caps.land_approval ?? (own ? { review_id: reviewId, ...own } : null);
  let next = approvalNext(agg, blocking);
  if (blocking && blocking.review_id !== reviewId) next = `${next} on ${blocking.review_id}`;
  const short = own ? !own.unknown_pusher && own.lgtms < own.lgtms_needed : false;
  const needs = needsOf(own, false);
  return {
    hidden: false,
    tone: "wait",
    count,
    next,
    detail: short ? count : next,
    needs: needs.length > 1 ? needs : [],
  };
}

// approvalNext words what approvals still need, shortest first: who to wait
// on, then how many more LGTMs. A pull request whose pusher is unknown takes
// no LGTM, so it says that instead.
function approvalNext(
  agg: AggregateReview | undefined,
  a: LandApproval | null | undefined,
): string {
  const rereview = (agg?.re_review_requests ?? []).map((r) => r.addressee.handle).filter(Boolean);
  if (a && a.review_id === agg?.review_id && rereview.length > 0) {
    return `Re-review from ${rereview.join(", ")}`;
  }
  if (a?.unknown_pusher) return "Unknown pusher";
  if (a && a.waiting_on.length > 0) return `Waiting on ${a.waiting_on.join(", ")}`;
  if (a && a.lgtms < a.lgtms_needed) {
    const more = a.lgtms_needed - a.lgtms;
    return `${more} more ${more === 1 ? "LGTM" : "LGTMs"}`;
  }
  if (a?.owner_lgtm_needed) return "Owner approval required";
  return "Needs an LGTM";
}

function checksOf(
  agg: AggregateReview | undefined,
  caps: Capabilities,
  reviewId: string,
): ChecksState {
  const c = agg?.checks;
  const required = c?.required ?? [];
  const optional = c?.optional ?? [];
  const n = (rows: CheckRow[], state: CheckRow["state"]) =>
    rows.filter((r) => r.state === state).length;
  const failing = n(required, "failing");
  const running = n(required, "running");
  const passing = n(required, "passing");
  const missing = n(required, "missing");
  const opt = optionalOf(optional);
  const base = { required, optional, optionalSummary: opt.text, optionalTone: opt.tone };
  const status = agg?.status ?? "open";
  if (!c || c.state === "disabled") {
    return { ...base, tone: "ok", mix: false, summary: "None", next: "" };
  }
  if (c.state === "success") {
    return {
      ...base,
      tone: "ok",
      mix: false,
      summary: `${passing} of ${required.length} passing`,
      next: "",
    };
  }
  if (status !== "open") {
    return { ...base, tone: "idle", mix: false, summary: tally(required), next: "" };
  }
  if (c.state === "failure") {
    return {
      ...base,
      tone: "bad",
      mix: running > 0,
      summary: tally(required),
      next: `${failing} failing`,
    };
  }
  if (c.state === "pending") {
    return {
      ...base,
      tone: "wait",
      mix: false,
      summary: tally(required),
      next: `${running} running`,
    };
  }
  // missing: no required check has reported on this tip, or not all of them.
  const self: LandTarget | undefined = (caps.land_targets ?? []).find(
    (t) => t.review_id === reviewId,
  );
  // GitHub does not have the tip yet; CI cannot report until the push lands.
  if (caps.mirror_pending) {
    return {
      ...base,
      tone: "wait",
      mix: false,
      summary: "Waiting for GitHub",
      next: "Waiting for GitHub",
      syncing: true,
    };
  }
  // A contributor's lane runs CI on a tip only once a writer approves it
  // (or lands it). A cancel withdrew the approval of this tip, so nothing
  // the land started before still counts.
  const lane = laneCIOf(agg, caps);
  const isTop = openStack(agg, reviewId).at(-1) === reviewId;
  const unapproved = lane.lane && isTop && !lane.live && (lane.cancelled || !self?.ci_requested);
  if (unapproved && caps.can_approve_ci) {
    return {
      ...base,
      tone: "idle",
      mix: false,
      summary: "Not approved",
      next: "CI not approved",
      missingWord: "not run",
      approval: true,
    };
  }
  if (unapproved && !caps.can_write) {
    return {
      ...base,
      tone: "idle",
      mix: false,
      waiting: true,
      approval: true,
      summary: "Waiting on maintainer",
      next: "Waiting on maintainer",
      missingWord: "not run",
    };
  }
  if (self?.ci_requested) {
    return { ...base, tone: "idle", mix: false, summary: "CI requested", next: "CI requested" };
  }
  // GitStack can start the checks on this tip (the policy's dispatch
  // workflow), so nothing reporting is not a dead end.
  if (caps.checks_started) {
    return { ...base, tone: "idle", mix: false, summary: "Checks started", next: "Checks started" };
  }
  // A writer approved CI on this tip and its checks have yet to report.
  if (lane.live) {
    return { ...base, tone: "idle", mix: false, summary: "CI approved", next: "CI approved" };
  }
  // A contributor's lane runs its checks only through a writer's land.
  if ((caps.can_run_checks || caps.lane_starts_ci) && missing === required.length) {
    return { ...base, tone: "idle", mix: false, summary: "Not run", next: "Not run" };
  }
  const stack = openStack(agg, reviewId);
  const top = stack[stack.length - 1];
  if (top !== reviewId && passing + failing + running === 0) {
    return {
      ...base,
      tone: "idle",
      mix: false,
      summary: `Not tested on its own, CI runs on ${top}`,
      next: "Untested",
    };
  }
  return {
    ...base,
    tone: "missing",
    mix: false,
    summary: missing === required.length ? "Not reported" : tally(required),
    next: missing === required.length ? "No checks" : `${missing} not reported`,
  };
}

// tally words required rows by state, worst first: "1 failing, 2 running".
function tally(rows: CheckRow[]): string {
  const parts: string[] = [];
  for (const [state, word] of [
    ["failing", "failing"],
    ["running", "running"],
    ["missing", "not reported"],
    ["passing", "passing"],
  ] as const) {
    const k = rows.filter((r) => r.state === state).length;
    if (k > 0) parts.push(`${k} ${word}`);
  }
  return parts.join(", ") || "None";
}

function optionalOf(rows: CheckRow[]): { text: string; tone: ChecksState["optionalTone"] } {
  if (rows.length === 0) return { text: "None", tone: "quiet" };
  const text = tally(rows);
  if (rows.some((r) => r.state === "failing")) return { text, tone: "bad" };
  if (rows.some((r) => r.state === "running")) return { text, tone: "wait" };
  return { text, tone: "ok" };
}

function stackOf(
  agg: AggregateReview | undefined,
  caps: Capabilities,
  reviewId: string,
): StackState {
  const status = agg?.status ?? "open";
  if (caps.is_pr_synced) return { hidden: true, tone: "ok", summary: "", next: "" };
  if (status === "landed") {
    const where = agg?.base_branch ? `Landed in ${agg.base_branch}` : "Landed";
    return { hidden: false, tone: "landed", summary: where, next: where };
  }
  if (status === "abandoned") {
    return { hidden: false, tone: "gone", summary: "Abandoned", next: "Abandoned" };
  }
  const stack = openStack(agg, reviewId);
  const span = stack.length > 1 ? `${stack[0]} to ${stack[stack.length - 1]}` : reviewId;
  const why = stackBlocker(caps.land_blocked_by);
  if (why)
    return { hidden: false, tone: "bad", summary: `${span}, ${why.toLowerCase()}`, next: why };
  // The stack names no issue the landing policy needs, but the viewer's
  // owner bypass lands it anyway: waiting, not blocked, so the bar can
  // offer that land as "land anyway".
  if (agg?.issue_required) {
    const need = STACK_BLOCKERS.issue_required;
    return { hidden: false, tone: "wait", summary: `${span}, ${need.toLowerCase()}`, next: need };
  }
  return { hidden: false, tone: "ok", summary: `${span}, up to date`, next: "" };
}

// claCheckOf is an open lane's CLA check row, the land gate's verdict, with
// its reason when it fails; null with no CLA. A refused commit author names
// the emails the gate accepts to the contributor alone; anyone else reads
// what the contributor has to do.
function claCheckOf(agg: AggregateReview | undefined): CheckRow | null {
  const c = agg?.cla;
  if ((agg?.status ?? "open") !== "open" || !c?.state) return null;
  const row: CheckRow = { name: "CLA", state: c.state };
  if (c.state === "failing" && c.detail) {
    let fix = "";
    if (c.accepted_emails?.length) fix = `. Accepted: ${c.accepted_emails.join(", ")}`;
    else if (c.unknown_author)
      fix = ". The contributor recommits with an email of their GitStack account";
    row.detail = c.detail + fix;
  }
  return row;
}

// withCLA counts a lane's CLA check among the required checks' line and
// tone, though it is no CI run (its row stays apart from cs.required): it
// joins a tally, and a failing one holds otherwise green checks at waiting,
// since the land waits on the owner agreeing.
function withCLA(cs: ChecksState, cla: CheckRow | null): ChecksState {
  if (!cla) return cs;
  const rows = [...cs.required, cla];
  const tallied =
    cs.required.length === 0
      ? cs.summary === "None"
      : cs.summary === tally(cs.required) || cs.tone === "ok";
  let summary = cs.summary;
  if (tallied) {
    const passing = rows.filter((r) => r.state === "passing").length;
    summary =
      cs.required.length > 0 && passing === rows.length
        ? `${passing} of ${rows.length} passing`
        : tally(rows);
  }
  const claHeld = cla.state === "failing" && cs.tone === "ok";
  return { ...cs, summary, tone: claHeld ? "wait" : cs.tone, claHeld };
}

// laneChecks words a lane's or a pull request's review's required checks by
// its CI approval: the approval line under them, and what a check that has
// not reported reads as once a cancel withdrew the approval of this tip:
// "cancelled". Off a lane and a pull request's review, or on a review that
// is not open, the checks are as they were.
function laneChecks(
  cs: ChecksState,
  agg: AggregateReview | undefined,
  caps: Capabilities,
): ChecksState {
  const lane = laneCIOf(agg, caps);
  if (!lane.lane || (agg?.status ?? "open") !== "open") return cs;
  const missingWord = lane.cancelled ? "cancelled" : cs.missingWord;
  const note = laneCINote(lane) || (caps.can_approve_ci ? "CI runs with the repo's secrets." : "");
  return { ...cs, note, missingWord };
}

// reviewStatus is the status button for a review as the viewer sees it.
export function reviewStatus(
  agg: AggregateReview | undefined,
  caps: Capabilities,
  reviewId: string,
): Status {
  const approvals = approvalsOf(agg, caps, reviewId);
  const claCheck = claCheckOf(agg);
  const checks = laneChecks(withCLA(checksOf(agg, caps, reviewId), claCheck), agg, caps);
  const stack = stackOf(agg, caps, reviewId);
  const tiles: Tile[] = [];
  if (!approvals.hidden) tiles.push({ gate: "approvals", tone: approvals.tone });
  tiles.push({ gate: "checks", tone: checks.tone, mix: checks.mix || undefined });
  if (!stack.hidden) tiles.push({ gate: "stack", tone: stack.tone });

  // The headline names the most pressing gate: an ended review, then what
  // blocks, then what is waiting on someone, then what has yet to run.
  let headline = "Ready";
  let headTone: HeadTone = "ok";
  let chip: ChipState = "ready";
  const status = agg?.status ?? "open";
  const c = agg?.cla;
  const cla = status === "open" && c?.waiting ? { owner: c.owner, path: c.path } : null;
  if (status === "landed") {
    headline = stack.next || "Landed";
    headTone = "landed";
    chip = "landed";
  } else if (status === "abandoned") {
    headline = "Abandoned";
    headTone = "quiet";
    chip = "abandoned";
  } else if (stack.tone === "bad") {
    headline = stack.next;
    headTone = "bad";
    chip = caps.land_blocked_by === "needs_rebase" ? "rebase" : "blocked";
  } else if (approvals.tone === "bad") {
    headline = approvals.next;
    headTone = "bad";
    chip = "blocked";
  } else if (checks.tone === "bad") {
    headline = checks.next;
    headTone = "bad";
    chip = "failing";
  } else if (checks.tone === "missing") {
    headline = checks.next;
    headTone = "quiet";
    chip = "neutral";
  } else if (cla) {
    headline = "Waiting on CLA";
    headTone = "wait";
    chip = "cla";
  } else if (approvals.tone === "wait") {
    headline = approvals.next;
    headTone = "wait";
    chip = "need";
  } else if (stack.tone === "wait") {
    // The stack names no issue the policy needs, and the viewer's owner
    // bypass may land it anyway.
    headline = stack.next;
    headTone = "wait";
    chip = "blocked";
  } else if (checks.tone === "wait") {
    headline = checks.next;
    headTone = "wait";
    chip = checks.syncing ? "syncing" : checks.claHeld ? "cla" : "running";
  } else if (checks.tone === "idle") {
    headline = checks.next;
    headTone = checks.waiting ? "wait" : "quiet";
    chip = checks.approval ? "approval" : "neutral";
  }
  const words: Record<Tone, string> = {
    ok: "ok",
    wait: "waiting",
    bad: "blocked",
    missing: "not reported",
    idle: "not run",
    landed: "landed",
    gone: "abandoned",
  };
  const warnings = status === "open" ? (agg?.policy_warnings ?? []) : [];
  const warned =
    warnings.length > 0 ? `, ${plural(warnings.length, "policy warning", "policy warnings")}` : "";
  const label = [
    ...tiles.map((t) => `${t.gate} ${words[t.tone]}`),
    approvals.hidden && status === "open" ? "no approvals necessary" : "",
  ]
    .filter(Boolean)
    .join(", ");
  return {
    chip,
    cla,
    claCheck,
    tiles,
    headline,
    headTone,
    approvals,
    checks,
    stack,
    warnings,
    label: `${headline}: ${label}${warned}`,
  };
}

// needsOf is what a verdict lacks, one need each: the server's needs, else
// (a server too old to send them) its summary as one need, a block when
// blocked.
function needsOf(
  a: { summary: string; needs?: PolicyNeed[] } | null | undefined,
  blocked: boolean,
): PolicyNeed[] {
  if (!a) return [];
  if (a.needs) return a.needs;
  return a.summary ? [{ text: a.summary, block: blocked }] : [];
}

// countWord is "1 review" / "3 reviews".
export function countWord(n: number): string {
  return plural(n, "review", "reviews");
}
