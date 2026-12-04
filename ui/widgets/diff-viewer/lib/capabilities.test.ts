import { describe, expect, it } from "vitest";
import { canDelete, canEdit, canResolve } from "./capabilities";
import type { Capabilities } from "../../shared/api-types";

const caps = {
  resolvable_thread_ids: ["c_a"],
  editable_comment_ids: ["c_e"],
  deletable_comment_ids: ["c_d"],
} as Capabilities;

describe("canEdit", () => {
  it("returns true iff comment id is in editable_comment_ids", () => {
    expect(canEdit({ comment_id: "c_e" }, caps)).toBe(true);
    expect(canEdit({ comment_id: "c_other" }, caps)).toBe(false);
  });

  it("is false when caps missing the array", () => {
    expect(canEdit({ comment_id: "c_e" }, {} as Capabilities)).toBe(false);
  });
});

describe("canDelete", () => {
  it("returns true iff comment id is in deletable_comment_ids", () => {
    expect(canDelete({ comment_id: "c_d" }, caps)).toBe(true);
    expect(canDelete({ comment_id: "c_e" }, caps)).toBe(false);
  });
});

describe("canResolve", () => {
  it("returns true iff thread root id is in resolvable_thread_ids", () => {
    expect(canResolve("c_a", caps)).toBe(true);
    expect(canResolve("c_b", caps)).toBe(false);
  });
});
