import { afterEach, describe, it, expect, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@solidjs/testing-library";
import "@testing-library/jest-dom/vitest";

import { ActionPanel } from "./ActionPanel";
import { laneCIOf, laneCINote } from "./laneCI";
import { reviewStatus } from "./status";
import { createStore, type Store } from "../shared/store";
import { aggregate } from "../shared/resources";
import type { SSEBus } from "../shared/sse";
import type {
  AggregateReview,
  Capabilities,
  CheckRow,
  CIApproval,
  ReviewChecks,
} from "../shared/api-types";

// Approving CI on a contributor's lane (docs/design/2026-11-24-lane-ci-approval.md):
// the maintainer's Approve CI and Cancel CI in the bar's CI slot, the
// warning when the change touches CI setup files, the status lines, and
// the contributor's "Waiting on maintainer".

const stubSSE: SSEBus = { subscribe: () => () => {}, connectionCount: () => 0 };

const TIP1 = "1111111aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa";
const TIP2 = "3f9c2a1bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb";
const TIP3 = "7e0d4c9ccccccccccccccccccccccccccccccccc";
const TIPS = [TIP1, TIP2, TIP3];

const miss = (name: string): CheckRow => ({ name, state: "missing" });
const run = (name: string): CheckRow => ({ name, state: "running" });
const pass = (name: string): CheckRow => ({ name, state: "passing" });
const fail = (name: string): CheckRow => ({ name, state: "failing" });

const notRun: ReviewChecks = {
  state: "missing",
  required: [miss("build-and-test"), miss("lint")],
  optional: [],
};
const running: ReviewChecks = {
  state: "pending",
  required: [run("build-and-test"), pass("lint")],
  optional: [],
};
const passed: ReviewChecks = {
  state: "success",
  required: [pass("build-and-test"), pass("lint")],
  optional: [],
};
const failed: ReviewChecks = {
  state: "failure",
  required: [fail("build-and-test"), pass("lint")],
  optional: [],
};
const failedRunning: ReviewChecks = {
  state: "failure",
  required: [fail("build-and-test"), run("lint")],
  optional: [],
};
const cancelled: ReviewChecks = {
  state: "missing",
  required: [miss("build-and-test"), pass("lint")],
  optional: [],
};

// The maintainer's capabilities on the open top of a lane: they can write
// but not land yet (no check ran), and they have given no LGTM to give.
const maintainer = (over: Partial<Capabilities> = {}): Capabilities =>
  ({
    can_write: true,
    can_land: false,
    land_blocked_by: "checks_missing",
    land_review_count: 0,
    can_abandon: false,
    can_lgtm: false,
    can_withdraw_lgtm: false,
    can_request_re_review: false,
    can_comment: true,
    re_review_eligible_addressees: [],
    resolvable_thread_ids: [],
    splittable_at_shas: [],
    mergeable_with_lower: null,
    mergeable_with_upper: null,
    reorderable: false,
    editable_comment_ids: [],
    deletable_comment_ids: [],
    is_pr_synced: false,
    can_eject: false,
    can_merge_pr: false,
    can_close_pr: false,
    can_comment_pr: false,
    can_comment_pr_inline: false,
    can_set_automerge: false,
    land_targets: [],
    ...over,
  }) as Capabilities;

const contributor = (over: Partial<Capabilities> = {}): Capabilities =>
  maintainer({ can_write: false, land_blocked_by: null, ...over });

// laneAgg is R5 on @alice's lane with patchsets 1..n (patch n's tip is
// TIPS[n-1]).
function laneAgg(caps: Capabilities, checks: ReviewChecks, n = 2): AggregateReview {
  return {
    review_id: "R5",
    repo: "joel/gs",
    status: "open",
    branch_name: "@01HPABCDEFGHJKMNPQRSTVWXYZ/fix",
    base_branch: "main",
    comments: [],
    reviewers: [],
    lgtms: [],
    re_review_requests: [],
    manifest: null,
    patchsets: TIPS.slice(0, n).map((tip, i) => ({ num: i + 1, tip_sha: tip })),
    approval: {
      approved: true,
      lgtms: 0,
      lgtms_needed: 0,
      waiting_on: [],
      owner_lgtm_needed: false,
      summary: "",
    },
    checks,
    capabilities: caps,
  } as unknown as AggregateReview;
}

const approvedBy = (patchset: number, over: Partial<CIApproval> = {}): CIApproval => ({
  by: "bob",
  tip: TIPS[patchset - 1],
  patchset,
  ...over,
});

const json = (body: unknown, status = 200, etag = '"e"') =>
  new Response(JSON.stringify(body), {
    status,
    headers: { "content-type": "application/json", ETag: etag },
  });

const apiError = (status: number, code: string, message: string, details?: unknown) =>
  json({ error: { code, message, details } }, status);

// storeServing answers the aggregate fetch with each of aggs in turn (the
// last one again after that).
function storeServing(...aggs: AggregateReview[]): { store: Store; fetches: () => number } {
  let n = 0;
  const store = createStore({
    fetcher: () => {
      const a = aggs[Math.min(n, aggs.length - 1)];
      n++;
      return Promise.resolve(json(a, 200, `"agg-${n}"`));
    },
    sse: stubSSE,
  });
  return { store, fetches: () => n };
}

function mount(agg: AggregateReview, store: Store, patchset = agg.patchsets.length) {
  return render(() => (
    <ActionPanel
      reviewId="R5"
      repo="joel/gs"
      patchset={patchset}
      capabilities={agg.capabilities}
      reReviewEligibleAddressees={[]}
      initialAggregate={agg}
      initialAggregateEtag='"seed"'
      viewerIsAuthor={false}
      viewerUlid="U-BOB"
      store={store}
      sse={stubSSE}
    />
  ));
}

const action = (name: string) => document.querySelector<HTMLElement>(`[data-action="${name}"]`);
const headline = () => screen.getByTestId("status-headline");
const note = () => screen.queryByTestId("ci-approval-note");
const rowState = (name: string) =>
  document.querySelector(`[data-check="${name}"] .state`)?.textContent ?? "";

// postBody is the JSON body of the fetch call to url.
function postBody(fetchMock: ReturnType<typeof vi.fn>, url: string): Record<string, unknown> {
  const call = fetchMock.mock.calls.find((c) => c[0] === url);
  expect(call, `a POST to ${url}`).toBeDefined();
  return JSON.parse((call![1] as RequestInit).body as string) as Record<string, unknown>;
}

const CI_URL = "/api/v1/repos/joel/gs/reviews/R5/ci";
const CANCEL_URL = "/api/v1/repos/joel/gs/reviews/R5/checks/cancel";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe("laneCI", () => {
  it("reads the newest approval against the latest tip", () => {
    const live = laneCIOf(
      laneAgg(maintainer(), running),
      maintainer({ ci_approval: approvedBy(2) }),
    );
    expect(live).toMatchObject({ lane: true, live: true, cancelled: false, earlier: false });
    expect(laneCINote(live)).toBe("CI approved by bob on patch 2 (3f9c2a1).");

    const gone = laneCIOf(
      laneAgg(maintainer(), cancelled),
      maintainer({ ci_approval: approvedBy(2, { cancelled_by: "carol" }) }),
    );
    expect(gone).toMatchObject({ live: false, cancelled: true });
    expect(laneCINote(gone)).toBe("carol cancelled CI on patch 2 (3f9c2a1).");

    const old = laneCIOf(
      laneAgg(maintainer(), notRun, 3),
      maintainer({ ci_approval: approvedBy(2) }),
    );
    expect(old).toMatchObject({ live: false, earlier: true, latestNum: 3 });
    expect(laneCINote(old)).toBe("CI approved on patch 2 (3f9c2a1), not on patch 3.");

    // A cancelled approval of an earlier patch says nothing.
    const oldGone = laneCIOf(
      laneAgg(maintainer(), notRun, 3),
      maintainer({ ci_approval: approvedBy(2, { cancelled_by: "bob" }) }),
    );
    expect(laneCINote(oldGone)).toBe("");
    expect(laneCINote(laneCIOf(laneAgg(maintainer(), notRun), maintainer()))).toBe("");
  });

  it("is no lane off one", () => {
    const a = { ...laneAgg(maintainer(), notRun), branch_name: "feat" } as AggregateReview;
    expect(laneCIOf(a, maintainer()).lane).toBe(false);
  });
});

describe("lane CI status", () => {
  const status = (caps: Capabilities, checks: ReviewChecks, n = 2) =>
    reviewStatus(laneAgg(caps, checks, n), caps, "R5");

  it("a maintainer before approval: CI not approved, checks not run", () => {
    const s = status(maintainer({ can_approve_ci: true, lane_starts_ci: true }), notRun);
    expect(s.headline).toBe("CI not approved");
    expect(s.headTone).toBe("quiet");
    expect(s.checks.tone).toBe("idle");
    expect(s.checks.summary).toBe("Not approved");
    expect(s.checks.missingWord).toBe("not run");
    expect(s.checks.note).toBe("CI runs with the repo's secrets.");
  });

  it("a contributor before approval: Waiting on maintainer, in amber", () => {
    const s = status(contributor(), notRun);
    expect(s.headline).toBe("Waiting on maintainer");
    expect(s.headTone).toBe("wait");
    expect(s.checks.tone).toBe("idle");
    expect(s.checks.waiting).toBe(true);
    expect(s.checks.summary).toBe("Waiting on maintainer");
    expect(s.checks.missingWord).toBe("not run");
  });

  it("a draft lane keeps its CI approval headline", () => {
    const draft = (caps: Capabilities) =>
      reviewStatus(
        { ...laneAgg(caps, notRun), ready: false, ready_through: "" } as AggregateReview,
        caps,
        "R5",
      );
    expect(draft(contributor()).headline).toBe("Waiting on maintainer");
    expect(draft(maintainer({ can_approve_ci: true, lane_starts_ci: true })).headline).toBe(
      "CI not approved",
    );
  });

  it("approved and running: the checks as usual, and who approved", () => {
    for (const caps of [maintainer(), contributor()]) {
      const s = status({ ...caps, ci_approval: approvedBy(2) }, running);
      expect(s.headline).toBe("1 running");
      expect(s.checks.note).toBe("CI approved by bob on patch 2 (3f9c2a1).");
      expect(s.checks.missingWord).toBeUndefined();
    }
  });

  it("approved, checks not reported yet: CI approved", () => {
    const s = status(contributor({ ci_approval: approvedBy(2) }), notRun);
    expect(s.headline).toBe("CI approved");
    expect(s.checks.summary).toBe("CI approved");
  });

  it("after a cancel: not approved again, the checks read cancelled", () => {
    const caps = maintainer({
      can_approve_ci: true,
      ci_approval: approvedBy(2, { cancelled_by: "bob" }),
    });
    const s = status(caps, cancelled);
    expect(s.headline).toBe("CI not approved");
    expect(s.checks.summary).toBe("Not approved");
    expect(s.checks.missingWord).toBe("cancelled");
    expect(s.checks.note).toBe("bob cancelled CI on patch 2 (3f9c2a1).");
  });

  it("a new patchset after an approval needs approval again", () => {
    const s = status(maintainer({ can_approve_ci: true, ci_approval: approvedBy(2) }), notRun, 3);
    expect(s.headline).toBe("CI not approved");
    expect(s.checks.note).toBe("CI approved on patch 2 (3f9c2a1), not on patch 3.");
    expect(s.checks.missingWord).toBe("not run");
  });

  it("checks passed: Ready, the approval line kept", () => {
    const s = status(maintainer({ can_land: true, ci_approval: approvedBy(2) }), passed);
    expect(s.headline).toBe("No approval needed");
    expect(s.checks.note).toBe("CI approved by bob on patch 2 (3f9c2a1).");
  });

  it("a lower review of a lane stack reads Untested for everyone", () => {
    // CI approval lives on the open top (R5); R4 under it never has one.
    for (const caps of [contributor(), maintainer()]) {
      const agg = {
        ...laneAgg(caps, notRun),
        review_id: "R4",
        manifest: {
          branch: "@01HPABCDEFGHJKMNPQRSTVWXYZ/fix",
          branch_tip: TIP2,
          reviews: [
            { review_id: "R4", tip_sha: TIP1 },
            { review_id: "R5", tip_sha: TIP2 },
          ],
        },
        stack_approved: { R4: true, R5: true },
      } as unknown as AggregateReview;
      const s = reviewStatus(agg, caps, "R4");
      expect(s.checks.next).toBe("Untested");
      expect(s.checks.summary).toBe("Not tested on its own, CI runs on R5");
    }
  });
});

describe("ActionPanel: Approve CI on a lane", () => {
  it("shows Approve CI in the CI slot before Land, and the popover says not run", () => {
    const caps = maintainer({ can_approve_ci: true, lane_starts_ci: true });
    mount(laneAgg(caps, notRun), storeServing(laneAgg(caps, notRun)).store);
    const approve = action("approve-ci")!;
    expect(approve).toHaveTextContent("Approve CI");
    expect(approve).toHaveClass("rv-btn", "rv-run-ci");
    expect(approve).not.toHaveClass("rv-ci-warn");
    expect(approve).toHaveAttribute("title", "Approve CI on R5");
    expect(approve.querySelector("svg")).toBeNull();
    // The slot comes before Land, in a wrapper of its own.
    const land = action("land")!;
    expect(approve.compareDocumentPosition(land) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(approve.parentElement).not.toBe(land.parentElement);
    expect(screen.queryByTestId("approve-ci-files")).toBeNull();
    expect(headline()).toHaveTextContent("CI not approved");
    expect(rowState("build-and-test")).toBe("not run");
    expect(action("cancel-ci")).toBeNull();
  });

  it("one press approves the tip the page shows, with no confirm_ci_files", async () => {
    const caps = maintainer({ can_approve_ci: true });
    const after = maintainer({ ci_approval: approvedBy(2), can_cancel_checks: true });
    const fetchMock = vi.fn().mockResolvedValue(json({ checks_started: true }));
    vi.stubGlobal("fetch", fetchMock);
    const { store } = storeServing(laneAgg(after, running));
    mount(laneAgg(caps, notRun), store);
    fireEvent.click(action("approve-ci")!);
    await waitFor(() => expect(action("cancel-ci")).not.toBeNull());
    expect(postBody(fetchMock, CI_URL)).toEqual({ tip_sha: TIP2 });
    expect(fetchMock).toHaveBeenCalledTimes(1);
    // No confirm step opened.
    expect(document.querySelector(".rv-confirm")).toBeNull();
    expect(action("approve-ci")).toBeNull();
  });

  it("sends the viewed patchset's tip, never a newer one a push brought in", async () => {
    // The page shows patch 2; a live refresh already knows patch 3, whose
    // change touches CI files.
    const caps = maintainer({
      can_approve_ci: true,
      ci_files: [{ path: ".github/workflows/ci.yml", added: 3, removed: 0 }],
    });
    const fetchMock = vi
      .fn()
      .mockResolvedValue(
        apiError(409, "tip_moved", "R5 has a new patchset", { tip_sha: TIP3, patchset: 3 }),
      );
    vi.stubGlobal("fetch", fetchMock);
    const latest = laneAgg(caps, notRun, 3);
    const { store, fetches } = storeServing(latest);
    mount(latest, store, 2);
    fireEvent.click(action("approve-ci")!);
    await waitFor(() =>
      expect(screen.getByTestId("action-panel-error")).toHaveTextContent("Review moved to patch 3"),
    );
    const open = screen.getByRole("link", { name: "Open patch 3" });
    expect(open).toHaveAttribute("href", "/joel/gs/reviews/R5/3");
    // The files were of patch 3, not of the tip it sent.
    expect(postBody(fetchMock, CI_URL)).toEqual({ tip_sha: TIP2 });
    // The review state is read again.
    await waitFor(() => expect(fetches()).toBeGreaterThan(0));
  });

  it("other refusals show in the panel's error", async () => {
    const caps = maintainer({ can_approve_ci: true });
    vi.stubGlobal(
      "fetch",
      vi
        .fn()
        .mockResolvedValue(
          apiError(403, "lane_ci_approval", "a maintainer approves CI for a contributor's lane"),
        ),
    );
    mount(laneAgg(caps, notRun), storeServing(laneAgg(caps, notRun)).store);
    fireEvent.click(action("approve-ci")!);
    await waitFor(() =>
      expect(screen.getByTestId("action-panel-error")).toHaveTextContent(
        "lane_ci_approval: a maintainer approves CI for a contributor's lane",
      ),
    );
  });
});

describe("ActionPanel: Approve CI when the review changes CI", () => {
  const files = [
    { path: ".github/workflows/ci.yml", added: 3, removed: 0 },
    { path: ".buildkite/pipeline.yml", added: 2, removed: 1 },
  ];

  it("warns on the button, and its card lists the files", () => {
    const caps = maintainer({ can_approve_ci: true, ci_files: files });
    mount(laneAgg(caps, notRun), storeServing(laneAgg(caps, notRun)).store);
    const approve = action("approve-ci")!;
    expect(approve).toHaveClass("rv-ci-warn");
    expect(approve).not.toHaveClass("rv-run-ci");
    expect(approve).toHaveTextContent("Approve CI");
    const icon = approve.querySelector("svg.rv-i");
    expect(icon).not.toBeNull();
    expect(icon!.querySelectorAll("path").length).toBe(3);
    expect(approve).toHaveAttribute("aria-describedby", "rv-ci-files");
    const card = screen.getByTestId("approve-ci-files");
    expect(card).toHaveAttribute("id", "rv-ci-files");
    expect(card).toHaveAttribute("role", "tooltip");
    // The card sits beside the button, so hover and focus on its wrapper
    // open it (CSS).
    expect(card.parentElement).toBe(approve.parentElement);
    const head = card.querySelector(".rv-ci-files-head")!;
    expect(head).toHaveTextContent("This review changes the CI you are about to run.");
    expect(head.querySelector("svg.rv-i")).not.toBeNull();
    const rows = card.querySelectorAll(".rv-ci-file");
    expect(rows).toHaveLength(2);
    expect(rows[0]).toHaveTextContent(".github/workflows/ci.yml");
    expect(rows[0].querySelector(".state")).toHaveTextContent(/^\+3$/);
    expect(rows[1]).toHaveTextContent(".buildkite/pipeline.yml");
    expect(rows[1].querySelector(".state")).toHaveTextContent(/^\+2 -1$/);
    expect(rows[1].querySelector(".rv-ci-del")).toHaveTextContent("-1");
  });

  it("one press confirms the files it showed", async () => {
    const caps = maintainer({ can_approve_ci: true, ci_files: files });
    const fetchMock = vi.fn().mockResolvedValue(json({ checks_started: true }));
    vi.stubGlobal("fetch", fetchMock);
    const after = maintainer({ ci_approval: approvedBy(2), can_cancel_checks: true });
    mount(laneAgg(caps, notRun), storeServing(laneAgg(after, running)).store);
    fireEvent.click(action("approve-ci")!);
    await waitFor(() => expect(action("cancel-ci")).not.toBeNull());
    expect(postBody(fetchMock, CI_URL)).toEqual({ tip_sha: TIP2, confirm_ci_files: true });
  });

  it("files that changed under the button turn it into the warning", async () => {
    const caps = maintainer({ can_approve_ci: true });
    vi.stubGlobal(
      "fetch",
      vi.fn().mockResolvedValue(
        apiError(409, "ci_files_changed", "R5 changes the CI you are about to run", {
          files,
          tip_sha: TIP2,
        }),
      ),
    );
    const warned = maintainer({ can_approve_ci: true, ci_files: files });
    mount(laneAgg(caps, notRun), storeServing(laneAgg(warned, notRun)).store);
    fireEvent.click(action("approve-ci")!);
    await waitFor(() => expect(action("approve-ci")).toHaveClass("rv-ci-warn"));
    expect(screen.getByTestId("approve-ci-files")).toHaveTextContent(".github/workflows/ci.yml");
    expect(screen.queryByTestId("action-panel-error")).toBeNull();
  });
});

describe("ActionPanel: Land on a lane that changes CI", () => {
  const files = [
    { path: ".github/workflows/ci.yml", added: 3, removed: 0 },
    { path: ".buildkite/pipeline.yml", added: 2, removed: 1 },
  ];
  const LAND_URL = "/api/v1/repos/joel/gs/reviews/R5/land";
  const landAs = async () => {
    fireEvent.click(action("land")!);
    await waitFor(() => expect(action("land-confirm")).not.toBeNull());
    fireEvent.click(screen.getByRole("radio", { name: /Rebase and merge/ }));
    fireEvent.click(action("land-confirm")!);
  };

  it("warns on Land, and its card lists the files", () => {
    const caps = maintainer({ can_approve_ci: true, lane_starts_ci: true, ci_files: files });
    mount(laneAgg(caps, notRun), storeServing(laneAgg(caps, notRun)).store);
    const land = action("land")!;
    expect(land).toHaveClass("rv-primary", "rv-ci-warn");
    expect(land.querySelector("svg.rv-i")).not.toBeNull();
    expect(land).not.toHaveAttribute("title");
    expect(land).toHaveAttribute("aria-describedby", "rv-land-ci-files");
    const card = screen.getByTestId("land-ci-files");
    expect(card).toHaveAttribute("id", "rv-land-ci-files");
    expect(card).toHaveAttribute("role", "tooltip");
    expect(card.parentElement).toBe(land.parentElement);
    expect(card.querySelector(".rv-ci-files-head")).toHaveTextContent(
      "This review changes the CI you are about to run.",
    );
    const rows = card.querySelectorAll(".rv-ci-file");
    expect(rows).toHaveLength(2);
    expect(rows[1]).toHaveTextContent(".buildkite/pipeline.yml");
    expect(rows[1].querySelector(".state")).toHaveTextContent(/^\+2 -1$/);
    // Approve CI warns as before, with its own card.
    expect(action("approve-ci")).toHaveClass("rv-ci-warn");
    expect(screen.getByTestId("approve-ci-files")).toHaveAttribute("id", "rv-ci-files");
  });

  it("a lane that changes no CI file lands with no warning", () => {
    const caps = maintainer({ can_approve_ci: true, lane_starts_ci: true });
    mount(laneAgg(caps, notRun), storeServing(laneAgg(caps, notRun)).store);
    expect(action("land")).not.toHaveClass("rv-ci-warn");
    expect(action("land")).toHaveAttribute(
      "title",
      "Runs the checks on R5; land again once they pass",
    );
    expect(screen.queryByTestId("land-ci-files")).toBeNull();
  });

  // The lane's open top as its land target, at the tip the page shows.
  const target = [{ review_id: "R5", tip_sha: TIP2, review_count: 1, can_land: false }];

  it("one press of the land confirms the files it showed, for the tip the page shows", async () => {
    const caps = maintainer({
      can_approve_ci: true,
      lane_starts_ci: true,
      ci_files: files,
      land_targets: target as Capabilities["land_targets"],
    });
    const fetchMock = vi
      .fn()
      .mockResolvedValue(apiError(409, "checks_started", "the lane's required checks had not run"));
    vi.stubGlobal("fetch", fetchMock);
    mount(laneAgg(caps, notRun), storeServing(laneAgg(caps, notRun)).store);
    await landAs();
    await waitFor(() => expect(fetchMock).toHaveBeenCalled());
    expect(postBody(fetchMock, LAND_URL)).toEqual({
      merge_kind: "rebase",
      expected_tips: { R5: TIP2 },
      confirm_ci_files: true,
    });
  });

  it("a land of a lane with no CI files confirms nothing", async () => {
    const caps = maintainer({ can_approve_ci: true, lane_starts_ci: true });
    const fetchMock = vi
      .fn()
      .mockResolvedValue(apiError(409, "checks_started", "the lane's required checks had not run"));
    vi.stubGlobal("fetch", fetchMock);
    mount(laneAgg(caps, notRun), storeServing(laneAgg(caps, notRun)).store);
    await landAs();
    await waitFor(() => expect(fetchMock).toHaveBeenCalled());
    expect(postBody(fetchMock, LAND_URL)).not.toHaveProperty("confirm_ci_files");
  });

  it("files that changed under Land turn it into the warning", async () => {
    const caps = maintainer({ can_approve_ci: true, lane_starts_ci: true });
    vi.stubGlobal(
      "fetch",
      vi.fn().mockResolvedValue(
        apiError(409, "ci_files_changed", "R5 changes the CI you are about to run", {
          files,
          tip_sha: TIP2,
        }),
      ),
    );
    const warned = maintainer({ can_approve_ci: true, lane_starts_ci: true, ci_files: files });
    mount(laneAgg(caps, notRun), storeServing(laneAgg(warned, notRun)).store);
    await landAs();
    await waitFor(() => expect(action("land")).toHaveClass("rv-ci-warn"));
    expect(screen.getByTestId("land-ci-files")).toHaveTextContent(".github/workflows/ci.yml");
    expect(action("land-confirm")).toBeNull();
    expect(screen.queryByTestId("action-panel-error")).toBeNull();
  });
});

describe("ActionPanel: Cancel CI on an approved lane", () => {
  it("shows Cancel CI while the approved tip's checks run, and the approval line", () => {
    const caps = maintainer({ ci_approval: approvedBy(2), can_cancel_checks: true });
    mount(laneAgg(caps, running), storeServing(laneAgg(caps, running)).store);
    const cancel = action("cancel-ci")!;
    expect(cancel).toHaveTextContent("Cancel CI");
    expect(cancel).toHaveClass("rv-btn", "rv-ci-cancel");
    expect(cancel).toHaveAttribute("title", "Cancel CI on R5");
    expect(cancel.querySelector("svg.rv-i rect")).not.toBeNull();
    expect(action("approve-ci")).toBeNull();
    expect(note()).toHaveTextContent("CI approved by bob on patch 2 (3f9c2a1).");
  });

  it("cancelling withdraws the approval: Approve CI is back, the checks read cancelled", async () => {
    const caps = maintainer({ ci_approval: approvedBy(2), can_cancel_checks: true });
    const after = maintainer({
      can_approve_ci: true,
      ci_approval: approvedBy(2, { cancelled_by: "bob" }),
    });
    const fetchMock = vi
      .fn()
      .mockResolvedValue(json({ cancelled: [], ci_approval_withdrawn: true }));
    vi.stubGlobal("fetch", fetchMock);
    mount(laneAgg(caps, running), storeServing(laneAgg(after, cancelled)).store);
    fireEvent.click(action("cancel-ci")!);
    await waitFor(() => expect(action("approve-ci")).not.toBeNull());
    expect(fetchMock).toHaveBeenCalledWith(CANCEL_URL, expect.objectContaining({ method: "POST" }));
    expect(action("cancel-ci")).toBeNull();
    expect(headline()).toHaveTextContent("CI not approved");
    expect(rowState("build-and-test")).toBe("cancelled");
    expect(rowState("lint")).toBe("passing");
    expect(note()).toHaveTextContent("bob cancelled CI on patch 2 (3f9c2a1).");
  });

  it("no Cancel CI without an approval of the latest tip", () => {
    const caps = maintainer({ can_cancel_checks: true });
    mount(laneAgg(caps, running), storeServing(laneAgg(caps, running)).store);
    expect(action("cancel-ci")).toBeNull();
  });

  it("checks finished: the slot is gone and Land is as today", () => {
    const caps = maintainer({ can_land: true, land_blocked_by: null, ci_approval: approvedBy(2) });
    mount(laneAgg(caps, passed), storeServing(laneAgg(caps, passed)).store);
    expect(action("approve-ci")).toBeNull();
    expect(action("cancel-ci")).toBeNull();
    expect(action("land")).toBeEnabled();
  });
});

describe("ActionPanel: Re-run CI on an approved lane's failed checks", () => {
  it("offers Re-run CI once the approved tip's checks finished with a failure", () => {
    const caps = maintainer({ land_blocked_by: "checks_failing", ci_approval: approvedBy(2) });
    mount(laneAgg(caps, failed), storeServing(laneAgg(caps, failed)).store);
    const rerun = action("rerun-ci")!;
    expect(rerun).toHaveTextContent("Re-run CI");
    expect(rerun).toHaveClass("rv-btn", "rv-run-ci");
    expect(rerun).not.toHaveClass("rv-ci-warn");
    expect(rerun).toHaveAttribute("title", "Re-run CI on R5");
    expect(action("approve-ci")).toBeNull();
    expect(action("cancel-ci")).toBeNull();
  });

  it("one press asks the approved tip again", async () => {
    const caps = maintainer({ land_blocked_by: "checks_failing", ci_approval: approvedBy(2) });
    const after = maintainer({ ci_approval: approvedBy(2), can_cancel_checks: true });
    const fetchMock = vi.fn().mockResolvedValue(json({ rerun: [42] }));
    vi.stubGlobal("fetch", fetchMock);
    mount(laneAgg(caps, failed), storeServing(laneAgg(after, running)).store);
    fireEvent.click(action("rerun-ci")!);
    await waitFor(() => expect(action("cancel-ci")).not.toBeNull());
    expect(postBody(fetchMock, CI_URL)).toEqual({ tip_sha: TIP2 });
    expect(fetchMock).toHaveBeenCalledTimes(1);
    expect(action("rerun-ci")).toBeNull();
  });

  it("confirms the CI files when the server still names them", async () => {
    const files = [{ path: ".github/workflows/ci.yml", added: 3, removed: 0 }];
    const caps = maintainer({ ci_approval: approvedBy(2), ci_files: files });
    const fetchMock = vi.fn().mockResolvedValue(json({ rerun: [42] }));
    vi.stubGlobal("fetch", fetchMock);
    mount(laneAgg(caps, failed), storeServing(laneAgg(caps, running)).store);
    expect(action("rerun-ci")).toHaveClass("rv-ci-warn");
    fireEvent.click(action("rerun-ci")!);
    await waitFor(() => expect(action("rerun-ci")).toBeNull());
    expect(postBody(fetchMock, CI_URL)).toEqual({ tip_sha: TIP2, confirm_ci_files: true });
  });

  it("a moved review links the latest patch", async () => {
    const caps = maintainer({ ci_approval: approvedBy(2) });
    vi.stubGlobal(
      "fetch",
      vi
        .fn()
        .mockResolvedValue(
          apiError(409, "tip_moved", "R5 has a new patchset", { tip_sha: TIP3, patchset: 3 }),
        ),
    );
    mount(laneAgg(caps, failed), storeServing(laneAgg(caps, failed)).store);
    fireEvent.click(action("rerun-ci")!);
    await waitFor(() =>
      expect(screen.getByTestId("action-panel-error")).toHaveTextContent("Review moved to patch 3"),
    );
    expect(screen.getByRole("link", { name: "Open patch 3" })).toHaveAttribute(
      "href",
      "/joel/gs/reviews/R5/3",
    );
  });

  it("is hidden while a check still runs, after a pass, and without a live approval", () => {
    const approved = maintainer({ ci_approval: approvedBy(2) });
    mount(laneAgg(approved, failedRunning), storeServing(laneAgg(approved, failedRunning)).store);
    expect(action("rerun-ci")).toBeNull();
    cleanup();
    mount(laneAgg(approved, passed), storeServing(laneAgg(approved, passed)).store);
    expect(action("rerun-ci")).toBeNull();
    cleanup();
    const withdrawn = maintainer({ ci_approval: approvedBy(2, { cancelled_by: "bob" }) });
    mount(laneAgg(withdrawn, failed), storeServing(laneAgg(withdrawn, failed)).store);
    expect(action("rerun-ci")).toBeNull();
    cleanup();
    // The approval is of patch 2; patch 3 needs a new one.
    mount(laneAgg(approved, failed, 3), storeServing(laneAgg(approved, failed, 3)).store);
    expect(action("rerun-ci")).toBeNull();
  });

  it("is never offered to the contributor", () => {
    const caps = contributor({ ci_approval: approvedBy(2) });
    mount(laneAgg(caps, failed), storeServing(laneAgg(caps, failed)).store);
    expect(action("rerun-ci")).toBeNull();
  });
});

describe("ActionPanel: a lane's contributor", () => {
  it("waits on a maintainer, with no CI button", () => {
    const caps = contributor();
    mount(laneAgg(caps, notRun), storeServing(laneAgg(caps, notRun)).store);
    expect(headline()).toHaveTextContent("Waiting on maintainer");
    expect(headline()).toHaveClass("is-wait");
    expect(screen.getByTestId("gate-checks")).toHaveClass("is-wait");
    expect(rowState("build-and-test")).toBe("not run");
    expect(action("approve-ci")).toBeNull();
    expect(action("cancel-ci")).toBeNull();
    expect(action("land")).toBeNull();
  });
});

describe("ActionPanel: live updates to a lane's CI", () => {
  it("follows another writer's approval and cancel, and a new push", async () => {
    const mine = maintainer({ can_approve_ci: true });
    const approved = maintainer({ ci_approval: approvedBy(2), can_cancel_checks: true });
    const withdrawn = maintainer({
      can_approve_ci: true,
      ci_approval: approvedBy(2, { cancelled_by: "carol" }),
    });
    const pushed = maintainer({ can_approve_ci: true, ci_approval: approvedBy(2) });
    const { store } = storeServing(
      laneAgg(approved, running),
      laneAgg(withdrawn, cancelled),
      laneAgg(pushed, notRun, 3),
    );
    const agg = laneAgg(mine, notRun);
    mount(agg, store);
    const res = aggregate("joel/gs", "R5", 2, agg.branch_name);
    expect(action("approve-ci")).not.toBeNull();

    await store.refresh(res);
    await waitFor(() => expect(action("cancel-ci")).not.toBeNull());
    expect(note()).toHaveTextContent("CI approved by bob on patch 2 (3f9c2a1).");

    await store.refresh(res);
    await waitFor(() => expect(action("approve-ci")).not.toBeNull());
    expect(note()).toHaveTextContent("carol cancelled CI on patch 2 (3f9c2a1).");

    await store.refresh(res);
    await waitFor(() =>
      expect(note()).toHaveTextContent("CI approved on patch 2 (3f9c2a1), not on patch 3."),
    );
    expect(headline()).toHaveTextContent("CI not approved");
  });
});

// prAgg is laneAgg as R5, the review of pull request #7 (gh-pr/7), which a
// writer approves CI on as on a lane.
function prAgg(caps: Capabilities, checks: ReviewChecks, n = 2): AggregateReview {
  const tip = TIPS[n - 1];
  return {
    ...laneAgg(caps, checks, n),
    branch_name: "gh-pr/7",
    origin: "github-pr",
    manifest: { branch: "gh-pr/7", branch_tip: tip, reviews: [{ review_id: "R5", tip_sha: tip }] },
  } as unknown as AggregateReview;
}

const prWriter = (over: Partial<Capabilities> = {}): Capabilities =>
  maintainer({ is_pr_synced: true, can_merge_pr: true, can_close_pr: true, ...over });

describe("ActionPanel: Approve CI on a pull request's review", () => {
  it("reads as a lane: not approved, and approved on a tip", () => {
    expect(laneCIOf(prAgg(prWriter(), notRun), prWriter()).lane).toBe(true);
    const s = reviewStatus(
      prAgg(prWriter({ can_approve_ci: true }), notRun),
      prWriter({ can_approve_ci: true }),
      "R5",
    );
    expect(s.checks.next).toBe("CI not approved");
  });

  it("a writer before approving a pull request's CI: the secrets line", () => {
    expect(
      reviewStatus(
        prAgg(prWriter({ can_approve_ci: true }), notRun),
        prWriter({ can_approve_ci: true }),
        "R5",
      ).checks.note,
    ).toBe("CI runs with the repo's secrets.");
    expect(reviewStatus(prAgg(prWriter(), notRun), prWriter(), "R5").checks.note).toBe("");
  });

  it("one press approves the tip the page shows, then offers Cancel CI", async () => {
    const caps = prWriter({ can_approve_ci: true });
    const after = prWriter({ ci_approval: approvedBy(2), can_cancel_checks: true });
    const fetchMock = vi.fn().mockResolvedValue(json({ checks_started: true }));
    vi.stubGlobal("fetch", fetchMock);
    const { store } = storeServing(prAgg(after, running));
    mount(prAgg(caps, notRun), store);
    const approve = action("approve-ci")!;
    expect(approve).toHaveTextContent("Approve CI");
    fireEvent.click(approve);
    await waitFor(() => expect(action("cancel-ci")).not.toBeNull());
    expect(postBody(fetchMock, CI_URL)).toEqual({ tip_sha: TIP2 });
    expect(action("approve-ci")).toBeNull();
  });

  it("a reader sees no Approve CI", () => {
    const caps = prWriter({ can_write: false });
    mount(prAgg(caps, notRun), storeServing(prAgg(caps, notRun)).store);
    expect(action("approve-ci")).toBeNull();
  });
});
