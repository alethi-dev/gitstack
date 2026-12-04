// Where a contributor's lane, or a pull request's review, stands on CI
// approval (docs/design/2026-11-24-lane-ci-approval.md): a writer approves
// CI on one tip of the review, and the newest approval
// (capabilities.ci_approval) says on which tip, by whom, and whether a
// cancel withdrew it. Pure: no DOM.
import type { AggregateReview, Capabilities, CIApproval } from "../shared/api-types";

export interface LaneCI {
  // lane: the review is on a contributor's lane ("@<owner>/<branch>") or
  // is a pull request's (origin github-pr): an outsider's code, whose CI
  // runs only on a writer's approval.
  lane: boolean;
  approval: CIApproval | null;
  // The latest patchset, the tip an approval has to cover.
  latestNum: number;
  latestTip: string;
  // live: the approval stands on the latest tip. cancelled: a cancel
  // withdrew the approval of the latest tip. earlier: the approval is of an
  // earlier patchset's tip.
  live: boolean;
  cancelled: boolean;
  earlier: boolean;
}

export function laneCIOf(agg: AggregateReview | undefined, caps: Capabilities): LaneCI {
  const patchsets = agg?.patchsets ?? [];
  const latest = patchsets[patchsets.length - 1];
  const latestTip = latest?.tip_sha ?? "";
  const approval = caps.ci_approval ?? null;
  const onTip = approval !== null && latestTip !== "" && approval.tip === latestTip;
  return {
    lane: (agg?.branch_name ?? "").startsWith("@") || agg?.origin === "github-pr",
    approval,
    latestNum: latest?.num ?? 0,
    latestTip,
    live: onTip && !approval.cancelled_by,
    cancelled: onTip && !!approval.cancelled_by,
    earlier: approval !== null && latestTip !== "" && !onTip,
  };
}

// at names the approved tip: "patch 2 (3f9c2a1)", or the short sha alone
// when the server could not place it on a patchset.
function at(a: CIApproval): string {
  const sha = a.tip.slice(0, 7);
  return a.patchset > 0 ? `patch ${a.patchset} (${sha})` : sha;
}

// laneCINote is the status popover's line under the required checks: who
// approved CI on which patch, who cancelled it, or that the approval is of
// an earlier patch than the latest. "" for none. A cancelled approval of an
// earlier patch says nothing: the latest has none either way.
export function laneCINote(s: LaneCI): string {
  const a = s.approval;
  if (!a) return "";
  if (s.live) return `CI approved by ${a.by} on ${at(a)}.`;
  if (s.cancelled) return `${a.cancelled_by} cancelled CI on ${at(a)}.`;
  if (s.earlier && !a.cancelled_by) return `CI approved on ${at(a)}, not on patch ${s.latestNum}.`;
  return "";
}
