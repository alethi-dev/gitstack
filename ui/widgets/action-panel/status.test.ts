import { describe, it, expect } from "vitest";
import type {
  AggregateReview,
  Capabilities,
  CheckRow,
  ReviewApproval,
  ReviewChecks,
} from "../shared/api-types";
import { middleEllipsis, needRow, reviewStatus } from "./status";

const pass = (name: string): CheckRow => ({ name, state: "passing" });
const run = (name: string): CheckRow => ({ name, state: "running" });
const fail = (name: string): CheckRow => ({ name, state: "failing" });
const miss = (name: string): CheckRow => ({ name, state: "missing" });

function checks(state: ReviewChecks["state"], required: CheckRow[], optional: CheckRow[] = []) {
  return { state, required, optional };
}

function approval(
  lgtms: number,
  needed: number,
  over: Partial<ReviewApproval> = {},
): ReviewApproval {
  return {
    approved: lgtms >= needed,
    lgtms,
    lgtms_needed: needed,
    waiting_on: [],
    owner_lgtm_needed: false,
    summary: "",
    ...over,
  };
}

// A three-review stack R22..R24 viewed at R24 (the top), approved, CI green.
function agg(over: Partial<AggregateReview> = {}): AggregateReview {
  return {
    review_id: "R24",
    status: "open",
    base_branch: "main",
    lgtms: [],
    re_review_requests: [],
    reviewers: [],
    manifest: {
      branch: "feat",
      branch_tip: "c",
      reviews: [
        { review_id: "R22", tip_sha: "a" },
        { review_id: "R23", tip_sha: "b" },
        { review_id: "R24", tip_sha: "c" },
      ],
    },
    stack_approved: { R22: true, R23: true, R24: true },
    approval: approval(1, 1),
    checks: checks("success", [pass("build"), pass("test")]),
    ...over,
  } as unknown as AggregateReview;
}

function caps(over: Partial<Capabilities> = {}): Capabilities {
  return { can_land: true, land_blocked_by: null, land_targets: [], ...over } as Capabilities;
}

const tones = (s: ReturnType<typeof reviewStatus>) => s.tiles.map((t) => `${t.gate}:${t.tone}`);

describe("reviewStatus", () => {
  it("approved and green: three quiet tiles, Approved", () => {
    const s = reviewStatus(agg(), caps(), "R24");
    expect(tones(s)).toEqual(["approvals:ok", "checks:ok", "stack:ok"]);
    expect([s.headline, s.headTone]).toEqual(["Approved", "ok"]);
    expect(s.checks.summary).toBe("2 of 2 passing");
    expect(s.stack.summary).toBe("R22 to R24, up to date");
  });

  it("a missing LGTM leaves passing checks green", () => {
    const s = reviewStatus(
      agg({ approval: approval(1, 2) }),
      caps({ can_land: false, land_blocked_by: "no_lgtm" }),
      "R24",
    );
    expect(tones(s)).toEqual(["approvals:wait", "checks:ok", "stack:ok"]);
    expect([s.headline, s.headTone]).toEqual(["1 more LGTM", "wait"]);
    expect(s.approvals.count).toBe("1 of 2");
  });

  it("a missing LGTM is named before running checks", () => {
    const s = reviewStatus(
      agg({ approval: approval(0, 1), checks: checks("pending", [run("build"), pass("test")]) }),
      caps({ can_land: false, land_blocked_by: "no_lgtm" }),
      "R24",
    );
    expect(tones(s)).toEqual(["approvals:wait", "checks:wait", "stack:ok"]);
    expect(s.headline).toBe("1 more LGTM");
  });

  it("counts only required checks; runs GitStack never requested are listed apart", () => {
    const s = reviewStatus(
      agg({
        checks: checks("pending", [run("a"), run("b"), run("c"), pass("d")], [run("preview")]),
      }),
      caps({ can_land: false, land_blocked_by: "checks_pending" }),
      "R24",
    );
    expect(s.headline).toBe("3 running");
    expect(s.checks.unrequestedSummary).toBe("1 run");
    expect(s.checks.unrequested.map((c) => c.name)).toEqual(["preview"]);
  });

  it("a failing required check blocks; failing while others run is marked", () => {
    const s = reviewStatus(
      agg({ checks: checks("failure", [fail("test"), run("build"), pass("lint")]) }),
      caps({ can_land: false, land_blocked_by: "checks_failed" }),
      "R24",
    );
    expect(s.tiles[1]).toEqual({ gate: "checks", tone: "bad", mix: true });
    expect([s.headline, s.headTone]).toEqual(["1 failing", "bad"]);
    expect(s.checks.summary).toBe("1 failing, 1 running, 1 passing");
  });

  it("a repo that needs no LGTMs hides the approvals tile", () => {
    const s = reviewStatus(
      agg({ approval: approval(0, 0), checks: checks("pending", [run("a")]) }),
      caps({ can_land: false, land_blocked_by: "checks_pending" }),
      "R24",
    );
    expect(tones(s)).toEqual(["checks:wait", "stack:ok"]);
    expect(s.approvals.hidden).toBe(true);
  });

  it("re-review and requested reviewers name the person", () => {
    const rr = agg({
      approval: approval(0, 1),
      re_review_requests: [
        { addressee: { ulid: "U1", handle: "dana", name: "", avatar_url: "" } },
      ] as AggregateReview["re_review_requests"],
    });
    expect(reviewStatus(rr, caps({ can_land: false }), "R24").headline).toBe("Re-review from dana");
    const waiting = agg({ approval: approval(1, 1, { approved: false, waiting_on: ["dana"] }) });
    expect(reviewStatus(waiting, caps({ can_land: false }), "R24").headline).toBe(
      "Waiting on dana",
    );
  });

  it("an untested mid-stack review is idle, not failing", () => {
    const s = reviewStatus(
      agg({ review_id: "R23", checks: checks("missing", [miss("build")]) }),
      caps({
        can_land: false,
        land_blocked_by: "checks_missing",
        land_targets: [{ review_id: "R23", can_run_ci: true } as never],
      }),
      "R23",
    );
    expect(s.tiles[1].tone).toBe("idle");
    expect([s.headline, s.headTone]).toEqual(["Untested", "quiet"]);
  });

  it("a tip GitHub has not received yet waits for GitHub", () => {
    const s = reviewStatus(
      agg({ checks: checks("missing", [miss("build")]) }),
      caps({ can_land: false, land_blocked_by: "checks_missing", mirror_pending: true }),
      "R24",
    );
    expect([s.tiles[1].tone, s.checks.summary, s.headline, s.headTone]).toEqual([
      "wait",
      "Waiting for GitHub",
      "Waiting for GitHub",
      "wait",
    ]);
  });

  it("no checks reported at the top of the stack is missing", () => {
    const s = reviewStatus(
      agg({ checks: checks("missing", [miss("build")]) }),
      caps({ can_land: false, land_blocked_by: "checks_missing" }),
      "R24",
    );
    // Nothing failed: grey, not red.
    expect([s.tiles[1].tone, s.headline, s.headTone]).toEqual(["missing", "No checks", "quiet"]);
  });

  it("stack blockers come first", () => {
    for (const [code, head] of [
      ["needs_rebase", "Needs rebase"],
      ["behind_base_branch", "Below not pushed"],
      ["issue_required", "Needs a linked issue"],
    ]) {
      const s = reviewStatus(
        agg({ approval: approval(0, 1) }),
        caps({ can_land: false, land_blocked_by: code }),
        "R24",
      );
      expect(s.tiles[2]).toEqual({ gate: "stack", tone: "bad" });
      expect([s.headline, s.headTone]).toEqual([head, "bad"]);
    }
  });

  it("a missing issue an owner may land past waits instead of blocking", () => {
    const s = reviewStatus(agg({ issue_required: true }), caps({ can_land: true }), "R24");
    expect(s.tiles[2]).toEqual({ gate: "stack", tone: "wait" });
    expect([s.headline, s.headTone]).toEqual(["Needs a linked issue", "wait"]);
    expect(s.stack.summary).toContain("needs a linked issue");
  });

  it("landed and abandoned", () => {
    const landed = reviewStatus(
      agg({ status: "landed", approval: null, lgtms: [{ status: "active" } as never] }),
      caps({ can_land: false }),
      "R24",
    );
    expect(tones(landed)).toEqual(["approvals:ok", "checks:ok", "stack:landed"]);
    expect([landed.headline, landed.headTone]).toEqual(["Landed in main", "landed"]);
    const gone = reviewStatus(agg({ status: "abandoned", approval: null }), caps(), "R24");
    expect(gone.tiles.at(-1)?.tone).toBe("gone");
    expect(gone.headline).toBe("Abandoned");
  });

  it("a GitHub PR shown as a review has no stack tile", () => {
    const s = reviewStatus(agg(), caps({ is_pr_synced: true }), "R24");
    expect(tones(s)).toEqual(["approvals:ok", "checks:ok"]);
  });

  it("a lower review's missing LGTM waits the approvals tile", () => {
    const s = reviewStatus(
      agg({ stack_approved: { R22: false, R23: true, R24: true } }),
      caps({
        can_land: false,
        land_blocked_by: "no_lgtm",
        land_approval: {
          review_id: "R22",
          lgtms: 0,
          lgtms_needed: 1,
          waiting_on: [],
          owner_lgtm_needed: false,
          summary: "",
        },
      }),
      "R24",
    );
    expect(s.tiles[0].tone).toBe("wait");
    expect(s.headline).toBe("1 more LGTM on R22");
  });

  it("an owner LGTM reads as a requirement, the same for every viewer", () => {
    const needsOwner = agg({
      stack_approved: { R22: true, R23: true, R24: false },
      approval: approval(0, 0, { approved: false, owner_lgtm_needed: true }),
    });
    for (const c of [
      caps({ can_bypass_approvals: true }),
      caps({ can_land: false, land_blocked_by: "owners_approval_required" }),
    ]) {
      const s = reviewStatus(needsOwner, c, "R24");
      expect(s.tiles[0].tone).toBe("wait");
      expect([s.headline, s.headTone]).toEqual(["Owner approval required", "wait"]);
      // The popover row says it too: there is no count to show.
      expect(s.approvals.detail).toBe("Owner approval required");
    }
    // A short count speaks for itself.
    const short = reviewStatus(
      agg({ approval: approval(1, 2) }),
      caps({ can_land: false, land_blocked_by: "no_lgtm" }),
      "R24",
    );
    expect(short.approvals.detail).toBe("1 of 2");
  });

  it("a pull request whose pusher is unknown reads as that, not as more LGTMs", () => {
    // No LGTM counts on it, so asking for one more would never be met.
    const s = reviewStatus(
      agg({
        stack_approved: { R22: true, R23: true, R24: false },
        approval: approval(0, 1, { approved: false, unmeetable: true, unknown_pusher: true }),
      }),
      caps({ can_land: false, land_blocked_by: "no_lgtm" }),
      "R24",
    );
    expect([s.headline, s.headTone]).toEqual(["Unknown pusher", "wait"]);
    expect(s.approvals.detail).toBe("Unknown pusher");
  });
});

describe("reviewStatus, a lane waiting on its CLA", () => {
  it("reads Waiting on CLA, amber, and names whom it waits on", () => {
    const agg = {
      review_id: "R5",
      status: "open",
      approval: {
        approved: true,
        lgtms: 0,
        lgtms_needed: 0,
        waiting_on: [],
        owner_lgtm_needed: false,
        summary: "",
      },
      checks: { state: "success", required: [], optional: [] },
      cla: { path: "CLA.md", url: "/x", agreed: false, owner: "eve", waiting: true },
    } as unknown as AggregateReview;
    // The same for a viewer who could land it and one who could not.
    for (const caps of [
      { land_blocked_by: "cla_required" },
      { can_land: false, land_blocked_by: null },
    ] as unknown as Capabilities[]) {
      const st = reviewStatus(agg, caps, "R5");
      expect(st.headline).toBe("Waiting on CLA");
      expect(st.headTone).toBe("wait");
      expect(st.cla).toEqual({ owner: "eve", path: "CLA.md" });
    }
    const agreed = {
      ...agg,
      cla: { ...agg.cla!, agreed: true, waiting: false },
    } as AggregateReview;
    expect(
      reviewStatus(agreed, { land_blocked_by: null } as unknown as Capabilities, "R5").cla,
    ).toBeNull();
  });
});

describe("reviewStatus, the CLA check", () => {
  const agg = (cla: Record<string, unknown>) =>
    ({
      review_id: "R5",
      status: "open",
      checks: { state: "disabled", required: [], optional: [] },
      cla: { path: "CLA.md", url: "/x", owner: "eve", ...cla },
    }) as unknown as AggregateReview;
  const caps = {} as Capabilities;

  it("is a CLA check row with the gate's reason, counted among the required checks", () => {
    const st = reviewStatus(
      agg({
        agreed: false,
        waiting: true,
        state: "failing",
        detail: "@eve hasn't agreed to CLA.md",
      }),
      caps,
      "R5",
    );
    expect(st.claCheck).toEqual({
      name: "CLA",
      state: "failing",
      detail: "@eve hasn't agreed to CLA.md",
    });
    // It is not one of the CI rows, but the required checks' line and
    // tile count it: a failing CLA waits on its owner.
    expect(st.checks.required).toEqual([]);
    expect(st.checks.summary).toBe("1 failing");
    expect(st.checks.tone).toBe("wait");
    expect(st.tiles.find((t) => t.gate === "checks")?.tone).toBe("wait");
    expect(st.headline).toBe("Waiting on CLA");
  });

  it("names the accepted emails when a commit's author is refused", () => {
    const st = reviewStatus(
      agg({
        agreed: true,
        waiting: true,
        state: "failing",
        detail: "a commit is authored as x@y.test, which isn't the contributor's or a maintainer's",
        accepted_emails: ["eve@example.com", "eve@work.test"],
      }),
      caps,
      "R5",
    );
    expect(st.claCheck?.detail).toBe(
      "a commit is authored as x@y.test, which isn't the contributor's or a maintainer's. Accepted: eve@example.com, eve@work.test",
    );
  });

  it("tells anyone but the contributor what to do, without their emails", () => {
    const st = reviewStatus(
      agg({
        agreed: true,
        waiting: true,
        state: "failing",
        detail: "a commit is authored as x@y.test, which isn't the contributor's or a maintainer's",
        unknown_author: "x@y.test",
      }),
      caps,
      "R5",
    );
    expect(st.claCheck?.detail).toBe(
      "a commit is authored as x@y.test, which isn't the contributor's or a maintainer's. The contributor recommits with an email of their GitStack account",
    );
  });

  it("passes once the gate would", () => {
    const st = reviewStatus(agg({ agreed: true, state: "passing" }), caps, "R5");
    expect(st.claCheck).toEqual({ name: "CLA", state: "passing" });
    expect(st.headline).not.toBe("Waiting on CLA");
  });

  it("is absent with no CLA, or on a closed review", () => {
    expect(
      reviewStatus({ ...agg({}), cla: undefined } as AggregateReview, caps, "R5").claCheck,
    ).toBeNull();
    expect(
      reviewStatus(
        { ...agg({ state: "passing" }), status: "landed" } as AggregateReview,
        caps,
        "R5",
      ).claCheck,
    ).toBeNull();
  });
});

describe("reviewStatus, the CLA among the required checks", () => {
  const caps = {} as Capabilities;
  const agg = (checks: Record<string, unknown>, cla: Record<string, unknown>) =>
    ({
      review_id: "R5",
      status: "open",
      checks,
      cla: { path: "CLA.md", url: "/x", owner: "eve", ...cla },
    }) as unknown as AggregateReview;
  const none = { state: "disabled", required: [], optional: [] };
  const green = { state: "success", required: [pass("build"), pass("test")], optional: [] };

  it("with no CI, a passing CLA reads 1 passing, not None", () => {
    const st = reviewStatus(agg(none, { agreed: true, state: "passing" }), caps, "R5");
    expect(st.checks.summary).toBe("1 passing");
    expect(st.checks.tone).toBe("ok");
  });

  it("joins green CI in the count", () => {
    const st = reviewStatus(agg(green, { agreed: true, state: "passing" }), caps, "R5");
    expect(st.checks.summary).toBe("3 of 3 passing");
    expect(st.checks.tone).toBe("ok");
  });

  it("turns green CI to waiting while the owner has not agreed", () => {
    const st = reviewStatus(
      agg(green, { agreed: false, waiting: true, state: "failing", detail: "x" }),
      caps,
      "R5",
    );
    expect(st.checks.summary).toBe("1 failing, 2 passing");
    expect(st.checks.tone).toBe("wait");
    expect(st.headline).toBe("Waiting on CLA");
  });

  it("leaves failing CI failing, and counts the CLA in its tally", () => {
    const red = { state: "failure", required: [fail("build")], optional: [] };
    const st = reviewStatus(agg(red, { agreed: true, state: "passing" }), caps, "R5");
    expect(st.checks.tone).toBe("bad");
    expect(st.checks.summary).toBe("1 failing, 1 passing");
  });
});

describe("reviewStatus, a pull request's CI approval", () => {
  it("names who approved CI on which patch", () => {
    const tip = "3f9c2a1d0e";
    const pr = agg({
      origin: "github-pr",
      branch_name: "gh-pr/7",
      manifest: {
        branch: "gh-pr/7",
        branch_tip: tip,
        reviews: [{ review_id: "R24", tip_sha: tip }],
      },
      patchsets: [{ num: 1, tip_sha: tip }],
      checks: checks("pending", [miss("build")]),
    } as unknown as Partial<AggregateReview>);
    const st = reviewStatus(pr, caps({ ci_approval: { by: "tester", tip, patchset: 1 } }), "R24");
    expect(st.checks.note).toBe("CI approved by tester on patch 1 (3f9c2a1).");
  });

  it("a policy.star block reads as blocked, with the block's message", () => {
    const blocked = agg({
      stack_approved: { R22: true, R23: true, R24: false },
      approval: approval(1, 1, {
        approved: false,
        policy_blocked: true,
        summary: "Schema queries changed without a migration",
      }),
    });
    const s = reviewStatus(
      blocked,
      caps({ can_land: false, land_blocked_by: "policy_blocked" }),
      "R24",
    );
    expect(tones(s)).toEqual(["approvals:bad", "checks:ok", "stack:ok"]);
    expect([s.headline, s.headTone, s.chip]).toEqual(["Blocked by policy", "bad", "blocked"]);
    expect(s.approvals.detail).toBe("Blocked");
    // An older server sends no needs: the summary is the one block.
    expect(s.approvals.needs).toEqual([
      { text: "Schema queries changed without a migration", block: true },
    ]);
  });

  it("a policy.star block below this review names the review", () => {
    const s = reviewStatus(
      agg({ stack_approved: { R22: true, R23: false, R24: true } }),
      caps({
        can_land: false,
        land_blocked_by: "policy_blocked",
        land_approval: {
          review_id: "R23",
          lgtms: 0,
          lgtms_needed: 0,
          waiting_on: [],
          owner_lgtm_needed: false,
          summary: "this review's policy.star fails: boom",
        },
      }),
      "R24",
    );
    expect(s.approvals.tone).toBe("bad");
    expect(s.headline).toBe("Blocked by policy on R23");
    expect(s.approvals.needs).toEqual([
      { text: "this review's policy.star fails: boom", block: true },
    ]);
  });

  it("an invalid landing policy reads as blocked, with where it fails", () => {
    const why = 'the landing policy fails: .gitstack/policy.star:15:35: key "Ticket" not in dict';
    const s = reviewStatus(
      agg({
        stack_approved: { R22: true, R23: true, R24: false },
        approval: approval(0, 0, { approved: false, summary: why, needs: [{ text: why }] }),
      }),
      caps({
        can_land: false,
        land_blocked_by: "policy_invalid",
        land_approval: {
          review_id: "R24",
          lgtms: 0,
          lgtms_needed: 0,
          waiting_on: [],
          owner_lgtm_needed: false,
          summary: why,
          needs: [{ text: why }],
        },
      }),
      "R24",
    );
    expect(s.approvals.tone).toBe("bad");
    expect([s.headline, s.headTone, s.chip]).toEqual(["Policy invalid", "bad", "blocked"]);
    expect(s.approvals.detail).toBe("Invalid");
    expect(s.approvals.needs).toEqual([{ text: why, block: true }]);
  });

  it("lists each need of a blocked review, blocks marked", () => {
    const needs = [
      { text: "Key material committed: deploy.pem", block: true },
      { text: "needs an LGTM" },
    ];
    const s = reviewStatus(
      agg({
        stack_approved: { R22: true, R23: true, R24: false },
        approval: approval(0, 1, {
          approved: false,
          policy_blocked: true,
          summary: "Key material committed: deploy.pem; needs an LGTM",
          needs,
        }),
      }),
      caps({ can_land: false, land_blocked_by: "policy_blocked" }),
      "R24",
    );
    expect(s.approvals.needs).toEqual(needs);
  });

  it("lists every need of an unapproved review as a row, one need too", () => {
    const st = (needs: { text: string; name?: string; key?: string }[]) =>
      reviewStatus(
        agg({
          stack_approved: { R22: true, R23: true, R24: false },
          approval: approval(0, 1, {
            approved: false,
            summary: needs.map((n) => n.text).join("; "),
            needs,
          }),
        }),
        caps({ can_land: false, land_blocked_by: "no_lgtm" }),
        "R24",
      );
    const one = st([
      { text: "needs an LGTM (agent change)", name: "Needs an LGTM", key: "agent change" },
    ]);
    expect([one.approvals.tone, one.approvals.detail]).toEqual(["wait", "0 of 1"]);
    expect(one.rows.map((r) => [r.kind, r.name, r.key])).toEqual([
      ["need", "Needs an LGTM", "agent change"],
    ]);
    // An older server sends no needs: what approvals lack is the one row.
    const bare = st([]);
    expect(bare.rows.map((r) => [r.name, r.key])).toEqual([["1 more LGTM", "0 of 1"]]);
  });

  it("opens a name too long for its line to itself whole", () => {
    const text = "Queries changed with no new migration in this stack: check the schema has them";
    expect(needRow({ text, name: text }, "warn").detail).toBe(text);
    expect(
      needRow({ text: "TODO added in key.go", name: "TODO added in key.go" }, "warn").detail,
    ).toBe("");
  });

  it("carries policy.star warnings while the review is open, as rows", () => {
    const warned = {
      policy_warnings: [
        { text: "TODO added: cmd/x.go", name: "TODO added", key: "cmd/x.go" },
        { text: "big diff" },
      ],
    };
    const open = reviewStatus(agg(warned), caps(), "R24");
    expect(open.warnings).toEqual(warned.policy_warnings);
    expect(open.label).toMatch(/, 2 policy warnings$/);
    expect(open.warnRows.map((r) => [r.kind, r.name, r.key])).toEqual([
      ["warn", "TODO added", "cmd/x.go"],
      ["warn", "Big diff", ""],
    ]);
    // They never block.
    expect([open.headline, open.headTone, open.verdict]).toEqual(["Approved", "ok", "Approved"]);
    expect(open.rows).toEqual([]);
    expect(reviewStatus(agg(), caps(), "R24").warnings).toEqual([]);
    expect(reviewStatus(agg({ ...warned, status: "landed" }), caps(), "R24").warnings).toEqual([]);
  });
});

describe("needRow", () => {
  it("names a need by its name and key, else its text with a capital", () => {
    expect(
      needRow({ text: "x", name: "Migration edited", key: "a.sql", block: true }, "need"),
    ).toMatchObject({ kind: "block", name: "Migration edited", key: "a.sql", detail: "" });
    expect(needRow({ text: "needs an owner's LGTM" }, "need")).toMatchObject({
      kind: "need",
      name: "Needs an owner's LGTM",
      key: "",
      detail: "",
    });
  });

  it("opens to a long text-only need whole, since its one line cuts it", () => {
    const text = "the review touches the billing code and the auth code at once, split it";
    const r = needRow({ text, block: true }, "need");
    expect(r.name).toBe("The review touches the billing code and the auth code at once, split it");
    expect(r.detail).toBe(r.name);
  });

  it("cuts a path key in the middle so its file name stays", () => {
    const r = needRow(
      {
        text: "Migrations are append-only: internal/server/db/migrations/00001_init.sql",
        name: "Migration edited",
        key: "internal/server/db/migrations/00001_init.sql",
        block: true,
      },
      "need",
    );
    expect(r.key).toBe("internal/…/00001_init.sql");
    expect(r.fullKey).toBe("internal/server/db/migrations/00001_init.sql");
    // Words are never cut: CSS ends them if it must.
    expect(
      needRow({ text: "x", name: "Waiting on reviewers", key: "dev2, dev3" }, "need").key,
    ).toBe("dev2, dev3");
  });

  it("reads the server's N more line as a bare count, a block when a block is among the rest", () => {
    expect(needRow({ text: "and 8 more", name: "8 more", block: true }, "need")).toMatchObject({
      kind: "block",
      name: "8 more",
    });
    expect(needRow({ text: "and 3 more" }, "need")).toMatchObject({ kind: "more", name: "3 more" });
  });

  it("keeps a script's own block that reads like a count", () => {
    expect(
      needRow(
        { text: "3 more approvals needed", name: "3 more approvals needed", block: true },
        "need",
      ),
    ).toMatchObject({ kind: "block", name: "3 more approvals needed" });
  });

  it("tells apart rows that differ only by a number in the path", () => {
    const a = needRow(
      { text: "x", name: "Migration edited", key: "db/migrations/0001.sql", block: true },
      "need",
    );
    const b = needRow(
      { text: "x", name: "Migration edited", key: "db/migrations/0002.sql", block: true },
      "need",
    );
    expect(a.id).not.toBe(b.id);
  });

  it("keeps a row's id when only its counts change", () => {
    const before = needRow(
      { text: "needs 2 more LGTMs (1 of 3)", name: "Needs 2 more LGTMs", key: "1 of 3" },
      "need",
    );
    const after = needRow(
      { text: "needs 1 more LGTM (2 of 3)", name: "Needs 1 more LGTM", key: "2 of 3" },
      "need",
    );
    expect(after.id).toBe(before.id);
  });

  it("carries a script error's source line", () => {
    const source = { path: ".gitstack/policy.star", line: 15, col: 28, text: "x", base: true };
    const r = needRow(
      {
        text: "the landing policy fails: …",
        name: "Landing policy broken",
        key: ".gitstack/policy.star:15:28",
        detail: 'key "Ticket" not in dict',
        source,
        block: true,
      },
      "need",
    );
    expect(r.source).toEqual(source);
    expect(r.detail).toBe('key "Ticket" not in dict');
    expect([r.key, r.fullKey]).toEqual(["…/policy.star:15:28", ".gitstack/policy.star:15:28"]);
  });
});

describe("middleEllipsis", () => {
  it("keeps the first folder and the file, else the file, else the end", () => {
    const p = "internal/server/db/migrations/00001_init.sql";
    expect(middleEllipsis(p, 60)).toBe(p);
    expect(middleEllipsis(p, 25)).toBe("internal/…/00001_init.sql");
    expect(middleEllipsis(p, 20)).toBe("…/00001_init.sql");
    expect(middleEllipsis(p, 10)).toBe("…_init.sql");
  });
});

describe("reviewStatus, the popover's rows", () => {
  it("leads with the stack's blocker, then blocks, then LGTM needs", () => {
    const s = reviewStatus(
      agg({
        stack_approved: { R22: true, R23: true, R24: false },
        approval: approval(0, 1, {
          approved: false,
          policy_blocked: true,
          summary: "s",
          needs: [
            {
              text: "Key material committed: deploy.pem",
              name: "Key material committed",
              key: "deploy.pem",
              block: true,
            },
            { text: "needs an LGTM", name: "Needs an LGTM", key: "0 of 1" },
          ],
        }),
      }),
      caps({ can_land: false, land_blocked_by: "needs_rebase" }),
      "R24",
    );
    expect(s.rows.map((r) => [r.kind, r.name, r.key])).toEqual([
      ["block", "Needs rebase", "R22 to R24"],
      ["block", "Key material committed", "deploy.pem"],
      ["need", "Needs an LGTM", "0 of 1"],
    ]);
  });

  it("gives failing, running or unreported required checks one row", () => {
    const row = (c: ReviewChecks) => reviewStatus(agg({ checks: c }), caps(), "R24").checksRow;
    expect(row(checks("failure", [fail("lint"), pass("build")]))).toEqual({
      name: "Check failed",
      key: "lint",
      tone: "bad",
    });
    expect(row(checks("failure", [run("e2e"), fail("lint"), fail("test")]))).toEqual({
      name: "2 checks failed",
      key: "lint, test, e2e",
      tone: "bad",
    });
    expect(row(checks("pending", [run("build"), pass("lint")]))).toEqual({
      name: "Check running",
      key: "build",
      tone: "wait",
    });
    expect(row(checks("success", [pass("build")]))).toBeNull();
    expect(row(checks("disabled", []))).toBeNull();
  });
});

describe("reviewStatus, the ready line", () => {
  it("a draft whose checks have not started names itself and counts them", () => {
    const s = reviewStatus(
      agg({
        ready: false,
        ready_through: "R23",
        checks: checks("missing", [miss("lint"), miss("build"), miss("e2e")]),
      }),
      caps({ can_land: false, land_blocked_by: "checks_missing" }),
      "R24",
    );
    expect([s.headline, s.headTone, s.verdict]).toEqual(["Draft", "quiet", "Draft"]);
    expect(s.ready).toEqual({ draft: true, through: "R23" });
    expect(s.checksRow?.name).toBe("3 checks start when ready");
    expect(s.checks.missingWord).toBe("not started");
  });

  it("a draft waiting on people reads Draft: nobody has been told yet", () => {
    const s = reviewStatus(
      agg({
        ready: false,
        ready_through: "",
        approval: approval(1, 1, { approved: false, waiting_on: ["sam", "priya"] }),
      }),
      caps({ can_land: false }),
      "R24",
    );
    expect([s.headline, s.headTone, s.verdict]).toEqual(["Draft", "quiet", "Draft"]);
    expect(s.tiles.find((t) => t.gate === "approvals")?.tone).toBe("wait");
  });

  it("a draft waiting on a check keeps that headline", () => {
    const s = reviewStatus(
      agg({
        ready: false,
        ready_through: "",
        provisional: true,
        verdict: "Waiting on triage",
        approval: approval(0, 1, { pending: ["triage"] }),
      }),
      caps({ can_land: false }),
      "R24",
    );
    expect([s.headline, s.headTone]).toEqual(["Waiting on triage", "wait"]);
  });

  it("a draft's checks that did report show as they are", () => {
    const s = reviewStatus(
      agg({
        ready: false,
        ready_through: "",
        checks: checks("failure", [fail("lint"), miss("build")]),
      }),
      caps({ can_land: false, land_blocked_by: "checks_failed" }),
      "R24",
    );
    expect(s.headline).not.toBe("Draft");
    expect(s.checksRow?.name).toBe("Check failed");
  });

  it("a ready review keeps its verdict and says how far the line goes", () => {
    const s = reviewStatus(agg({ ready: true, ready_through: "R24" }), caps(), "R24");
    expect(s.headline).toBe("Approved");
    expect(s.ready).toEqual({ draft: false, through: "R24" });
  });

  it("a closed review, or a server that does not say, has no ready line", () => {
    expect(reviewStatus(agg({ status: "landed", ready: false }), caps(), "R24").ready).toBeNull();
    expect(reviewStatus(agg(), caps(), "R24").ready).toBeNull();
  });
});

describe("reviewStatus under policy.star's checks", () => {
  const caps = { can_land: false, land_blocked_by: null } as unknown as Capabilities;

  it("reads Waiting on triage while provisional, its needs under Needs now", () => {
    const st = reviewStatus(
      agg({
        provisional: true,
        verdict: "Waiting on triage",
        approval: approval(0, 1, {
          pending: ["triage"],
          needs: [{ text: "needs an LGTM", name: "Needs an LGTM" }],
        }),
      }),
      caps,
      "R24",
    );
    expect(st.headline).toBe("Waiting on triage");
    expect(st.headTone).toBe("wait");
    expect(st.provisional).toBe(true);
    expect(st.rows.map((r) => r.name)).toEqual(["Needs an LGTM"]);
  });

  it("joins the names it waits on when the server gives no verdict", () => {
    const st = reviewStatus(
      agg({ approval: approval(1, 1, { pending: ["triage", "lint", "docs"] }) }),
      caps,
      "R24",
    );
    expect(st.headline).toBe("Waiting on triage, lint and docs");
  });

  it("tags a need always(r) asked for", () => {
    const st = reviewStatus(
      agg({
        approval: approval(0, 1, {
          needs: [{ text: "needs a person's LGTM", name: "Needs a person's LGTM", always: true }],
        }),
      }),
      caps,
      "R24",
    );
    expect(st.rows[0].always).toBe(true);
  });

  it("counts errored checks in the headline and the checks row", () => {
    const st = reviewStatus(
      agg({
        checks: {
          state: "failure",
          errored: 2,
          required: [
            { name: "triage", state: "errored", builder: "triage-bot" },
            { name: "e2e", state: "errored", builder: "buildkite" },
            pass("build"),
          ],
          optional: [],
        },
      }),
      caps,
      "R24",
    );
    expect(st.headline).toBe("2 checks errored");
    expect(st.headTone).toBe("bad");
    expect(st.checksRow?.name).toBe("2 checks errored");
    expect(st.errored.map((c) => c.name)).toEqual(["triage", "e2e"]);
  });

  it("lists advisory checks apart; they never change the verdict", () => {
    const st = reviewStatus(
      agg({
        checks: {
          ...checks("success", [pass("build")]),
          advisory: [{ name: "secrets-scan", state: "failing", advisory: true }],
        },
      }),
      caps,
      "R24",
    );
    expect(st.headline).toBe("Approved");
    expect(st.advisory.map((c) => c.name)).toEqual(["secrets-scan"]);
  });

  it("reads Policy broken in neutral ink when a check names no builder", () => {
    const st = reviewStatus(
      agg({
        // A check no builder can run never reports, so the verdict
        // waiting on it does not lead.
        verdict: "Waiting on triage",
        provisional: true,
        approval: approval(0, 0, { pending: ["triage"] }),
        checks: {
          state: "missing",
          policy_broken: true,
          required: [
            { name: "triage", state: "missing", reason: "no builder named triage-bot" },
            pass("build"),
          ],
          optional: [],
        },
      }),
      caps,
      "R24",
    );
    expect(st.headline).toBe("Policy broken");
    expect(st.headTone).toBe("quiet");
    expect(st.rows[0]).toMatchObject({
      kind: "broken",
      name: "No builder named triage-bot",
      key: "triage",
    });
  });

  it("lists the first findings, and how many more the diff has", () => {
    const st = reviewStatus(
      agg({
        findings: {
          total: 7,
          top: [
            {
              check: "triage",
              key: "sqli",
              severity: "high",
              path: "db/query.go",
              line: 42,
              message: "Query built from user input",
              blocking: true,
            },
            {
              check: "triage",
              builder: "triage-bot",
              key: "len",
              severity: "low",
              path: "api/tagline.go",
              line: 31,
              message: "Tagline length not checked",
              dismissed: true,
              dismissed_by: "dana",
              dismissed_as: "accepted_risk",
              dismissed_reason: "UI caps it",
            },
          ],
        },
      }),
      caps,
      "R24",
    );
    expect(st.findings.map((f) => [f.name, f.sev, f.href])).toEqual([
      ["Query built from user input", "high", "#file-db/query.go"],
      ["Tagline length not checked", "low", "#file-api/tagline.go"],
    ]);
    expect(st.findings[1].meta).toBe(
      "Low · triage · triage-bot · dismissed by dana, accepted risk: UI caps it",
    );
    expect(st.moreFindings).toBe(5);
  });
});
