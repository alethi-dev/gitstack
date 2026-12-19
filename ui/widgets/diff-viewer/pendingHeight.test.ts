import { describe, expect, it } from "vitest";
import {
  FILE_HEADER_PX,
  HUNK_ROW_PX,
  IMAGE_PX,
  MAX_BODY_PX,
  ROW_PX,
  SPLIT_ROW_PX,
  STUB_PX,
  estimateHunks,
  pendingBodyHeight,
  pendingFileHeight,
} from "./pendingHeight";
import type { DiffViewerFile } from "./view";

function file(over: Partial<DiffViewerFile>): DiffViewerFile {
  return { path: "a.go", old_path: null, status: "modified", binary: false, ...over };
}

describe("pendingBodyHeight", () => {
  it("sizes an added file as one hunk of its lines", () => {
    const f = file({ status: "added", added_lines: 40 });
    expect(pendingBodyHeight(f, "unified")).toBe(Math.round(HUNK_ROW_PX + 40 * ROW_PX));
    expect(pendingBodyHeight(f, "split")).toBe(Math.round(HUNK_ROW_PX + 40 * SPLIT_ROW_PX));
  });

  it("adds context and hunk rows around a modification", () => {
    // One changed line: about one hunk with three lines of context on each
    // side, a header above it and the gap expander below.
    const h = pendingBodyHeight(file({ added_lines: 1 }), "unified");
    const oneHunk = 2 * HUNK_ROW_PX + 7 * ROW_PX;
    expect(Math.abs(h - oneHunk) / oneHunk).toBeLessThan(0.1);
  });

  it("counts a modified line as two rows in unified and one in split", () => {
    const f = file({ modified_lines: 50 });
    const unified = pendingBodyHeight(f, "unified");
    const split = pendingBodyHeight(f, "split");
    const hunks = estimateHunks(100);
    const headers = (hunks + 1) * HUNK_ROW_PX;
    expect(unified).toBe(Math.round(headers + (hunks * 6 + 100) * ROW_PX));
    expect(split).toBe(Math.round(headers + (hunks * 6 + 50) * SPLIT_ROW_PX));
  });

  it("drops the hidden side in the single-side layouts", () => {
    const f = file({ added_lines: 30, removed_lines: 10 });
    const unified = pendingBodyHeight(f, "unified");
    expect(pendingBodyHeight(f, "new")).toBe(Math.round(unified - 10 * ROW_PX));
    expect(pendingBodyHeight(f, "old")).toBe(Math.round(unified - 30 * ROW_PX));
  });

  it("grows hunks more slowly than the change", () => {
    expect(estimateHunks(1)).toBeCloseTo(0.9, 1);
    expect(estimateHunks(100)).toBeGreaterThan(estimateHunks(10));
    expect(estimateHunks(100)).toBeLessThan(10);
  });

  it("reserves a stub for binary files and a panel for images", () => {
    expect(pendingBodyHeight(file({ path: "app.wasm", binary: true }), "unified")).toBe(STUB_PX);
    expect(pendingBodyHeight(file({ path: "logo.png", binary: true }), "unified")).toBe(IMAGE_PX);
  });

  it("has no body for a file with no changed lines", () => {
    expect(pendingBodyHeight(file({ status: "renamed", old_path: "b.go" }), "unified")).toBe(0);
  });

  it("caps very large files", () => {
    expect(pendingBodyHeight(file({ added_lines: 50000 }), "unified")).toBe(MAX_BODY_PX);
  });
});

describe("pendingFileHeight", () => {
  it("is the header alone when collapsed", () => {
    const f = file({ added_lines: 20 });
    expect(pendingFileHeight(f, "unified", true)).toBe(FILE_HEADER_PX);
    expect(pendingFileHeight(f, "unified", false)).toBe(
      FILE_HEADER_PX + pendingBodyHeight(f, "unified"),
    );
  });
});
