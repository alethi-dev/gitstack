import { describe, it, expect } from "vitest";
import { askAgain, identityLabel, isDraft, signalPeople } from "./people";
import type { AggregateReview, Comment, Identity, LGTM } from "../shared/api-types";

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

// cleared is an LGTM a patch with new content withdrew (a system op).
function cleared(handle: string, patchset: number): LGTM {
  return lgtm(handle, patchset, { status: "withdrawn", withdrawn: true, client_kind: "system" });
}

function comment(handle: string, extra: Partial<Comment> = {}): Comment {
  return {
    comment_id: "c-" + handle,
    review_id: "R4",
    author: ident(handle),
    body: "",
    anchor: { kind: "review" },
    thread: { resolved: false },
    created_at: "2026-07-01T00:00:00Z",
    edited: false,
    ...extra,
  } as Comment;
}

function agg(over: Partial<AggregateReview>): AggregateReview {
  return {
    review_id: "R4",
    status: "open",
    reviewers: [],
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
  it("lists the requested reviewers in order, each with one word, then who approved unasked", () => {
    const a = agg({
      reviewers: [ident("dana"), ident("sam"), ident("kai"), ident("priya")],
      lgtms: [lgtm("dana", 3), cleared("sam", 1), lgtm("ruth", 2)],
      comments: [
        comment("kai"),
        comment("kai", { comment_id: "c2" }),
        comment("kai", { comment_id: "c3", thread: { resolved: true } }),
      ],
    });
    expect(rows(a)).toEqual([
      ["dana", "lgtm", "approved", "LGTM on patch 3"],
      ["sam", "rereview", "cleared", "LGTM on patch 1, cleared by patch 3"],
      ["kai", "none", "commented", "2 open threads, no LGTM"],
      ["priya", "none", "waiting", "No LGTM yet"],
      ["ruth", "lgtm", "approved", "LGTM on patch 2, not requested"],
    ]);
  });

  it("reads a draft's waiting reviewers as queued", () => {
    const a = agg({ reviewers: [ident("priya")], ready: false, stack_ready: { R4: false } });
    expect(isDraft(a)).toBe(true);
    expect(rows(a)).toEqual([["priya", "none", "queued", "Notified when R4 is ready"]]);
  });

  it("strikes an LGTM the policy never counts", () => {
    const people = signalPeople(agg({ lgtms: [lgtm("mallory", 1, { non_member: true })] }));
    expect(people.map((p) => [p.label, p.state, p.stateLabel, p.struck])).toEqual([
      ["mallory", "noted", "can't approve", true],
    ]);
  });

  it("strikes a requested reviewer the server says can't approve", () => {
    const a = agg({ reviewers: [ident("rory"), ident("dana")], lgtms: [lgtm("dana", 3)] });
    expect(
      signalPeople(a, ["U-RORY", "U-DANA"]).map((p) => [p.label, p.stateLabel, p.detail, p.struck]),
    ).toEqual([
      ["rory", "can't approve", "Can't approve this review", true],
      ["dana", "can't approve", "LGTM on patch 3, not counted", true],
    ]);
  });

  it("names an agent's LGTM, a self-approval and a re-review request in the title", () => {
    const a = agg({
      reviewers: [ident("bo")],
      lgtms: [lgtm("bo", 3, { client_kind: "agent" }), lgtm("dana", 3)],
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

  it("leaves out an LGTM its giver withdrew, and carries avatars", () => {
    const dana = { ...ident("dana"), avatar_url: "https://avatars.githubusercontent.com/u/7?v=4" };
    const a = agg({
      reviewers: [dana],
      lgtms: [lgtm("sam", 1, { status: "withdrawn", withdrawn: true })],
    });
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
