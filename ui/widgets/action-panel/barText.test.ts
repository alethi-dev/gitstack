import { describe, expect, it } from "vitest";
import {
  blockedText,
  landLabel,
  landRowState,
  landShortLabel,
  landTargetCaption,
  landTitle,
  stackLGTMFailure,
  stackLGTMLabel,
  stackLGTMTitle,
} from "./barText";
import type { LandApproval, LandTarget } from "../shared/api-types";

describe("land labels", () => {
  it("counts the reviews a land takes", () => {
    expect(landLabel(1)).toBe("Land");
    expect(landLabel(3)).toBe("Land 3 reviews");
    expect(landShortLabel(1)).toBe("Land");
    expect(landShortLabel(3)).toBe("Land 3");
  });

  it("explains the land in the tooltip", () => {
    expect(landTitle("R803", 1)).toBe("Lands R803");
    expect(landTitle("R803", 2)).toBe("Lands R803 and the review below it");
    expect(landTitle("R803", 3)).toBe("Lands R803 and the 2 reviews below it");
  });
});

describe("blockedText", () => {
  it("maps blocker codes to short human reasons", () => {
    expect(blockedText("no_lgtm")).toBe("needs an LGTM");
    expect(blockedText("checks_failed", { failing: 1, pending: 0 })).toBe("1 check failing");
    expect(blockedText("checks_failed", { failing: 2, pending: 0 })).toBe("2 checks failing");
    expect(blockedText("checks_failed")).toBe("checks failing");
    expect(blockedText("checks_pending")).toBe("checks running");
    expect(blockedText("cla_required")).toBe("waiting on the CLA");
    expect(blockedText("issue_required")).toBe("needs a linked issue");
    expect(blockedText("needs_rebase")).toBe("needs a rebase");
    expect(blockedText("not_in_stack")).toBe("not in the branch's stack");
    expect(blockedText("some_new_code")).toBe("some new code");
  });

  it("words approval blockers with the server's summary", () => {
    const approval = (summary: string): LandApproval => ({
      review_id: "R1",
      lgtms: 1,
      lgtms_needed: 2,
      waiting_on: [],
      owner_lgtm_needed: false,
      summary,
    });
    expect(blockedText("no_lgtm", undefined, approval("needs 1 more LGTM (1 of 2)"))).toBe(
      "needs 1 more LGTM (1 of 2)",
    );
    expect(blockedText("reviewers_pending", undefined, approval("waiting on dev2"))).toBe(
      "waiting on dev2",
    );
    expect(blockedText("no_lgtm", undefined, null)).toBe("needs an LGTM");
    expect(blockedText("reviewers_pending")).toBe("waiting on requested reviewers");
    expect(blockedText("owners_approval_required")).toBe("needs an owner's LGTM");
    expect(blockedText("policy_invalid")).toBe("the landing policy is invalid");
    expect(blockedText("policy_blocked")).toBe("blocked by the landing policy");
    expect(
      blockedText(
        "policy_blocked",
        undefined,
        approval("Schema queries changed without a migration"),
      ),
    ).toBe("Schema queries changed without a migration");
    expect(
      blockedText(
        "policy_unavailable",
        undefined,
        approval("can't read the landing policy, try again"),
      ),
    ).toBe("can't read the landing policy, try again");
  });

  it("gives no reason where Land should simply not show", () => {
    expect(blockedText(null)).toBeNull();
    expect(blockedText("forbidden")).toBeNull();
    expect(blockedText("not_open")).toBeNull();
  });
});

describe("landRowState", () => {
  const t = (over: Partial<LandTarget>): LandTarget => ({
    review_id: "R1",
    title: "",
    review_count: 1,
    can_land: false,
    land_blocked_by: null,
    ...over,
  });
  it("says a landable prefix is ready", () => {
    expect(landRowState(t({ can_land: true, checks_state: "success" }))).toEqual({
      text: "Approved",
      tone: "ok",
    });
  });
  it("names up to two failing checks, then counts", () => {
    const failing = (names: string[]) =>
      landRowState(t({ land_blocked_by: "checks_failed", failing_checks: names })).text;
    expect(failing(["e2e"])).toBe("e2e failing");
    expect(failing(["e2e", "lint"])).toBe("e2e and lint failing");
    expect(failing(["a", "b", "c"])).toBe("3 checks failing");
  });
  it("words other blockers short, approvals in amber", () => {
    expect(landRowState(t({ land_blocked_by: "no_lgtm" }))).toEqual({
      text: "Needs an LGTM",
      tone: "wait",
    });
    const approval: LandApproval = {
      review_id: "R2",
      lgtms: 1,
      lgtms_needed: 2,
      waiting_on: [],
      owner_lgtm_needed: false,
      summary: "needs 1 more LGTM (1 of 2)",
    };
    expect(landRowState(t({ land_blocked_by: "no_lgtm", land_approval: approval })).text).toBe(
      "Needs 1 more LGTM (1 of 2)",
    );
    expect(landRowState(t({ land_blocked_by: "needs_rebase" }))).toEqual({
      text: "Needs rebase",
      tone: "bad",
    });
    expect(landRowState(t({ land_blocked_by: "checks_pending" })).tone).toBe("wait");
  });
  it("mutes an untested prefix, then says CI was requested", () => {
    expect(landRowState(t({ land_blocked_by: "checks_missing", can_run_ci: true }))).toEqual({
      text: "Untested",
      tone: "muted",
    });
    expect(
      landRowState(t({ land_blocked_by: "checks_missing", can_run_ci: true, ci_requested: true }))
        .text,
    ).toBe("CI requested");
    expect(landRowState(t({ land_blocked_by: "checks_missing" })).text).toBe("Checks not reported");
  });
  it("captions each row", () => {
    expect(landTargetCaption(3, true)).toBe("this review, 3 reviews");
    expect(landTargetCaption(1, false)).toBe("1 review");
  });
});

describe("stack LGTM copy", () => {
  it("counts the reviews it LGTMs, and names one", () => {
    expect(stackLGTMLabel(["R1", "R2", "R5"])).toBe("LGTM all 3 reviews");
    expect(stackLGTMLabel(["R3"])).toBe("LGTM R3");
    expect(stackLGTMTitle(["R1", "R2", "R5"])).toBe("LGTM R1, R2 and R5");
  });

  it("names the reviews it could not LGTM", () => {
    expect(
      stackLGTMFailure([
        { review_id: "R2", message: "review is not open" },
        { review_id: "R4", message: "internal error" },
      ]),
    ).toBe("Could not LGTM R2 and R4: review is not open");
  });
});
