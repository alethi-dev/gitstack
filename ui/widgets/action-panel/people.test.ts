import { describe, it, expect } from "vitest";
import { askAgain, identityLabel, isDraft, ownersRequested, signalPeople } from "./people";
import type { AggregateReview, Identity, LGTM, ReviewerState } from "../shared/api-types";

function ident(handle: string): Identity {
  return { ulid: "U-" + handle.toUpperCase(), handle, name: handle, avatar_url: "" };
}

function lgtm(handle: string, patchset = 1, extra: Partial<LGTM> = {}): LGTM {
  return {
    reviewer: ident(handle),
    status: "active",
    withdrawn: false,
    granted_at_patchset: patchset,
    latest_created_at: "2026-07-01T00:00:00Z",
    op_id: "op-" + handle,
    ...extra,
  };
}

// outdated is an LGTM a patch with new content withdrew (a system op).
function outdated(handle: string, patchset: number): LGTM {
  return lgtm(handle, patchset, { status: "withdrawn", withdrawn: true, client_kind: "system" });
}

// rs is a requested person's reviewer state.
function rs(
  handle: string,
  state: ReviewerState["state"],
  extra: Partial<ReviewerState> = {},
): ReviewerState {
  return {
    key: "U-" + handle.toUpperCase(),
    kind: "person",
    person: ident(handle),
    requested: true,
    state,
    open_threads: 0,
    source: "gitstack",
    ...extra,
  };
}

function agg(over: Partial<AggregateReview>): AggregateReview {
  return {
    review_id: "R4",
    status: "open",
    reviewers: [],
    reviewer_states: [],
    lgtms: [],
    re_review_requests: [],
    comments: [],
    patchsets: [
      { num: 1, kind: "initial" },
      { num: 2, kind: "rebase" },
      { num: 3, kind: "fast_forward" },
    ],
    ready: true,
    stack_ready: { R4: true },
    ...over,
  } as unknown as AggregateReview;
}

const rows = (a: AggregateReview) =>
  signalPeople(a).map((p) => [p.label, p.state, p.stateLabel, p.detail]);

describe("signalPeople", () => {
  it("words each reviewer state in the server's order", () => {
    const a = agg({
      reviewer_states: [
        rs("dana", "approved", { lgtm_patchset: 3 }),
        rs("sam", "outdated", { lgtm_patchset: 1, lgtm_client_kind: "system" }),
        rs("kai", "commented", { open_threads: 2 }),
        rs("priya", "waiting", { source: "github" }),
        rs("ruth", "approved", { lgtm_patchset: 2, requested: false }),
      ],
    });
    expect(rows(a)).toEqual([
      ["dana", "lgtm", "approved", "LGTM on patch 3"],
      ["sam", "rereview", "outdated", "LGTM on patch 1; patch 3 changed the code"],
      ["kai", "none", "commented", "2 open threads, no LGTM"],
      ["priya", "none", "waiting", "No LGTM yet, requested on GitHub"],
      ["ruth", "lgtm", "approved", "LGTM on patch 2, not requested"],
    ]);
  });

  it("reads a draft's waiting reviewers as queued", () => {
    const a = agg({
      reviewer_states: [rs("priya", "waiting")],
      ready: false,
      stack_ready: { R4: false },
    });
    expect(isDraft(a)).toBe(true);
    expect(rows(a)).toEqual([["priya", "none", "queued", "Notified when R4 is ready"]]);
  });

  it("strikes whoever the policy would not count", () => {
    const a = agg({
      reviewer_states: [
        rs("rory", "cannot_approve"),
        rs("mallory", "cannot_approve", {
          lgtm_patchset: 3,
          lgtm_client_kind: "web",
          requested: false,
        }),
      ],
    });
    expect(
      signalPeople(a).map((p) => [p.label, p.state, p.stateLabel, p.detail, p.struck]),
    ).toEqual([
      ["rory", "none", "can't approve", "Can't approve this review", true],
      ["mallory", "noted", "can't approve", "LGTM on patch 3, not counted, not requested", true],
    ]);
  });

  it("draws groups with the group glyph and says who met them", () => {
    const sec = { key: "policy:security", name: "security", size: 3 };
    const a = agg({
      reviewer_states: [
        {
          key: sec.key,
          kind: "group",
          group: sec,
          requested: true,
          state: "approved",
          lgtm_patchset: 2,
          met_by: ident("hal"),
          open_threads: 0,
          source: "gitstack",
        },
        {
          key: "owners",
          kind: "group",
          group: { key: "owners", name: "owners", size: 1 },
          requested: true,
          state: "waiting",
          open_threads: 0,
          source: "gitstack",
        },
      ],
    });
    expect(signalPeople(a).map((p) => [p.label, p.group, p.stateLabel, p.detail])).toEqual([
      ["security", true, "approved", "Met by hal, LGTM on patch 2"],
      ["owners", true, "waiting", "Any 1 of 1 person in owners"],
    ]);
    expect(ownersRequested(a)).toBe(true);
    expect(ownersRequested(agg({}))).toBe(false);
  });

  it("names an agent's LGTM, a self-approval and a re-review request in the title", () => {
    const a = agg({
      reviewer_states: [
        rs("bo", "approved", { lgtm_patchset: 3, lgtm_client_kind: "agent" }),
        rs("dana", "approved", { lgtm_patchset: 3, requested: false }),
      ],
      re_review_requests: [
        { addressee: ident("bo"), author: ident("olive"), created_at: "", op_id: "rr" },
      ],
      approval: { self_approved: ["dana"] } as AggregateReview["approval"],
    });
    expect(signalPeople(a).map((p) => p.detail)).toEqual([
      "LGTM on patch 3 from an agent, asked to look again",
      "LGTM on patch 3 (self, agent-written), not requested",
    ]);
  });

  it("carries avatars", () => {
    const dana = { ...ident("dana"), avatar_url: "https://avatars.githubusercontent.com/u/7?v=4" };
    const a = agg({ reviewer_states: [rs("dana", "waiting", { person: dana })] });
    expect(signalPeople(a).map((p) => [p.label, p.avatarUrl, p.initial])).toEqual([
      ["dana", "https://avatars.githubusercontent.com/u/7?v=4", "D"],
    ]);
  });
});

describe("askAgain", () => {
  it("offers the eligible people whose LGTM is on an earlier patch, not yet asked", () => {
    const a = agg({
      lgtms: [lgtm("dana", 3), lgtm("sam", 1), lgtm("kai", 2)],
      re_review_requests: [
        { addressee: ident("kai"), author: ident("olive"), created_at: "", op_id: "rr" },
      ],
    });
    const eligible = [ident("dana"), ident("sam"), ident("kai")];
    expect(askAgain(a, eligible, 3).map((p) => p.handle)).toEqual(["sam"]);
    expect(askAgain(a, [], 3)).toEqual([]);
  });

  it("offers whoever's LGTM a new patch made outdated", () => {
    const a = agg({
      lgtms: [outdated("sam", 1), lgtm("lee", 1, { status: "withdrawn", withdrawn: true })],
    });
    expect(askAgain(a, [ident("sam"), ident("lee")], 3).map((p) => p.handle)).toEqual(["sam"]);
  });
});

describe("identityLabel", () => {
  it("prefers handle, then name, then truncated ulid", () => {
    expect(identityLabel(ident("ana"))).toBe("ana");
    expect(identityLabel({ ulid: "x", handle: "", name: "Ana B", avatar_url: "" })).toBe("Ana B");
    expect(
      identityLabel({ ulid: "01ARZ3NDEKTSV4RRFFQ69G5FAV", handle: "", name: "", avatar_url: "" }),
    ).toBe("01ARZ3NDE...");
  });
});
