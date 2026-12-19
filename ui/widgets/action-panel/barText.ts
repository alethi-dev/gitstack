// Pure copy helpers for the review bar's action group: the Land button's
// label and tooltip, the short human text for a land blocker, and the Land
// menu rows' states. No DOM.
import type { LandApproval, LandTarget } from "../shared/api-types";
import { stackBlocker } from "./status";

// landLabel is the Land button text at full width: "Land 3 reviews", or
// plain "Land" when only this review lands.
export function landLabel(count: number): string {
  return count > 1 ? `Land ${count} reviews` : "Land";
}

// landShortLabel is the narrow-bar variant: "Land 3", or "Land".
export function landShortLabel(count: number): string {
  return count > 1 ? `Land ${count}` : "Land";
}

// landTitle explains what Land covers: "Lands R803 and the 2 reviews below
// it". A land always takes this review plus every open review below it,
// never any above.
export function landTitle(reviewId: string, count: number): string {
  const below = count - 1;
  if (below <= 0) return `Lands ${reviewId}`;
  return `Lands ${reviewId} and the ${below === 1 ? "review" : `${below} reviews`} below it`;
}

export interface CheckCounts {
  failing: number;
  pending: number;
}

// blockedText maps a land_blocked_by code to its short reason ("1 check
// failing"). Returns null for codes that mean the viewer simply can't land
// here (forbidden, not open), which need no explaining. An approval code reads the server's summary
// of what the repo's landing policy still needs ("needs 1 more LGTM (1 of
// 2)", "waiting on dev2"), so the wording lives in one place (Go).
export function blockedText(
  code: string | null | undefined,
  checks?: CheckCounts,
  approval?: LandApproval | null,
): string | null {
  switch (code) {
    case null:
    case undefined:
    case "":
    case "forbidden":
    case "not_open":
      return null;
    case "no_lgtm":
      return approval?.summary || "needs an LGTM";
    case "reviewers_pending":
      return approval?.summary || "waiting on requested reviewers";
    case "owners_approval_required":
      return approval?.summary || "needs an owner's LGTM";
    case "policy_invalid":
      return approval?.summary || "the landing policy is invalid";
    case "policy_blocked":
      return approval?.summary || "blocked by the landing policy";
    case "checks_failed": {
      const n = checks?.failing ?? 0;
      if (n > 0) return `${n} ${n === 1 ? "check" : "checks"} failing`;
      return "checks failing";
    }
    case "checks_pending":
      return "checks running";
    case "checks_missing":
      return "checks not reported";
    case "needs_rebase":
      return "needs a rebase";
    case "behind_base_branch":
      return "a review below is not pushed";
    case "dependency_not_landed":
      return "a review below is not open";
    case "not_in_stack":
      return "not in the branch's stack";
    case "cla_required":
      return "waiting on the CLA";
    case "cla_author_mismatch":
      return "a commit's author is not accepted";
    case "cla_missing":
      return "the CLA file is missing";
    case "issue_required":
      return "needs a linked issue";
    default:
      // Newer approval codes (policy_unavailable) carry their own summary.
      return approval?.summary || code.replace(/_/g, " ");
  }
}

// landTargetCaption is a Land menu row's dim caption: "this review, 3
// reviews" for the page's own review, else "2 reviews" / "1 review".
export function landTargetCaption(count: number, isThisReview: boolean): string {
  const n = count === 1 ? "1 review" : `${count} reviews`;
  return isThisReview ? `this review, ${n}` : n;
}

function listNames(names: string[]): string {
  if (names.length <= 1) return names[0] ?? "";
  return `${names.slice(0, -1).join(", ")} and ${names[names.length - 1]}`;
}

// stackLGTMLabel is the stack LGTM menu item for the reviews it LGTMs,
// bottom first: "LGTM all 3 reviews", or "LGTM R3" when it is one, and
// stackLGTMTitle its tooltip naming them, "LGTM R1, R2 and R5".
export function stackLGTMLabel(ids: string[]): string {
  return ids.length === 1 ? `LGTM ${ids[0]}` : `LGTM all ${ids.length} reviews`;
}

export function stackLGTMTitle(ids: string[]): string {
  return `LGTM ${listNames(ids)}`;
}

// stackLGTMFailure is the bar's error for the reviews a stack LGTM could not
// approve, with the first one's reason.
export function stackLGTMFailure(failed: { review_id: string; message: string }[]): string {
  return `Could not LGTM ${listNames(failed.map((f) => f.review_id))}: ${failed[0]?.message ?? ""}`;
}

// landRowState is a Land menu row's one-line state: whether that prefix can
// land now, and if not, the short reason. Checks that have not run or
// reported on a prefix are muted, not bad: CI tests only the top of a stack
// until someone runs it lower, and nothing failed. Waiting on people or
// running checks is amber; red is a real failure or a broken stack.
export function landRowState(t: LandTarget): {
  text: string;
  tone: "ok" | "muted" | "wait" | "bad";
} {
  // can_land counts an owner landing past the approvals, and a policy that
  // asks none, so it claims no approval.
  if (t.can_land) return { text: "Ready", tone: "ok" };
  const code = t.land_blocked_by;
  if (code === "checks_missing" && t.can_run_ci) return { text: "Untested", tone: "muted" };
  const failing = t.failing_checks ?? [];
  if (code === "checks_failed" && failing.length > 0 && failing.length <= 2) {
    return { text: `${listNames(failing)} failing`, tone: "bad" };
  }
  if (code === "checks_pending") return { text: "Checks running", tone: "wait" };
  if (code === "checks_missing") return { text: "Checks not reported", tone: "muted" };
  const stack = stackBlocker(code);
  if (stack) return { text: stack, tone: "bad" };
  const why = blockedText(code, { failing: failing.length, pending: 0 }, t.land_approval);
  const text = why ? why.charAt(0).toUpperCase() + why.slice(1) : "Blocked";
  const approval =
    code === "no_lgtm" || code === "reviewers_pending" || code === "owners_approval_required";
  return { text, tone: approval ? "wait" : "bad" };
}
