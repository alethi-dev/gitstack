import { describe, it, expect } from "vitest";
import { identityLabel, signalPeople } from "./people";
import type { Identity, LGTM } from "../shared/api-types";

function ident(handle: string): Identity {
  return { ulid: "U-" + handle.toUpperCase(), handle, name: handle, avatar_url: "" };
}

function lgtm(handle: string, patchset = 1): LGTM {
  return {
    reviewer: ident(handle),
    status: "active",
    withdrawn: false,
    granted_at_patchset: patchset,
    latest_created_at: "2026-07-01T00:00:00Z",
    op_id: "op-" + handle,
  };
}

describe("signalPeople", () => {
  it("merges reviewers, LGTM holders, and re-review addressees, LGTMs first", () => {
    const rr = (h: string) => ({
      addressee: ident(h),
      author: ident("joel"),
      created_at: "2026-07-01T00:00:00Z",
      op_id: "op-" + h,
    });
    const dana = { ...ident("dana"), ulid: "U-DANA" };
    const priya = { ...ident("priya"), ulid: "U-PRIYA" };
    const sam = { ...ident("sam"), ulid: "U-SAM" };
    const got = signalPeople(
      [sam, priya, dana],
      [{ ...lgtm("dana", 3), reviewer: dana }],
      [{ ...rr("priya"), addressee: priya }],
    );
    expect(got.map((p) => [p.label, p.stateLabel, p.initial])).toEqual([
      ["dana", "LGTM on patch 3", "D"],
      ["priya", "re-review requested", "P"],
      ["sam", "no vote", "S"],
    ]);
  });
  it("carries each person's avatar URL", () => {
    const dana = { ...ident("dana"), avatar_url: "https://avatars.githubusercontent.com/u/7?v=4" };
    const got = signalPeople([ident("sam")], [{ ...lgtm("dana"), reviewer: dana }], []);
    expect(got.map((p) => [p.label, p.avatarUrl])).toEqual([
      ["dana", "https://avatars.githubusercontent.com/u/7?v=4"],
      ["sam", ""],
    ]);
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

describe("signalPeople, non-member LGTMs", () => {
  it("shows an LGTM the policy never counts without the LGTM state, after counted ones", () => {
    const people = signalPeople(
      [],
      [{ ...lgtm("mallory"), non_member: true }, lgtm("dana", 2)],
      [],
    );
    expect(people.map((p) => [p.label, p.state, p.stateLabel])).toEqual([
      ["dana", "lgtm", "LGTM on patch 2"],
      ["mallory", "noted", "LGTM on patch 1, not counted"],
    ]);
  });
});

describe("signalPeople, self-approvals", () => {
  it("marks an author's own LGTM on their agent's work", () => {
    const people = signalPeople([], [lgtm("dana", 2), lgtm("sam")], [], ["dana"]);
    expect(people.map((p) => [p.label, p.state, p.stateLabel])).toEqual([
      ["dana", "lgtm", "LGTM on patch 2 (self, agent-written)"],
      ["sam", "lgtm", "LGTM on patch 1"],
    ]);
  });
});
