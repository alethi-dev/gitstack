import { describe, expect, it } from "vitest";
import {
  CONTEXT_STEP,
  computeGaps,
  contextURL,
  expandRequests,
  matchHunks,
  mergeContextLines,
  type ContextLineWire,
} from "./gaps";
import type { DiffHunk, FileDiff } from "./types";

function hunk(oldStart: number, oldLines: number, newStart: number, newLines: number): DiffHunk {
  // Only the header fields drive gap math; give the hunk one marker line so
  // merge tests can assert ordering.
  return {
    old_start: oldStart,
    old_lines: oldLines,
    new_start: newStart,
    new_lines: newLines,
    lines: [
      {
        kind: "context",
        content: `marker@${newStart}`,
        old_num: oldStart,
        new_num: newLines === 0 ? null : newStart,
      },
    ],
  };
}

// 30-line file, two hunks: h0 covers new 4-7 (old 4-6), h1 covers new 20-22
// (old 19-21). Gaps: top 1-3, middle 8-19, bottom 23-30.
function twoHunks(): FileDiff {
  return {
    path: "a.go",
    old_path: null,
    status: "modified",
    binary: false,
    too_large: false,
    tip_sha: "t".repeat(40),
    base_sha: "b",
    base_tree_sha: "bt",
    new_blob_lines: 30,
    hunks: [hunk(4, 3, 4, 4), hunk(19, 3, 20, 3)],
  };
}

function ctxLines(n: number): ContextLineWire[] {
  return Array.from({ length: n }, (_, i) => ({ content: `ctx${i}` }));
}

describe("computeGaps", () => {
  it("finds top, middle, and bottom gaps with the old/new delta", () => {
    const gaps = computeGaps(twoHunks());
    expect(gaps).toEqual([
      { start: 1, end: 3, delta: 0, hunkAbove: null, hunkBelow: 0 },
      { start: 8, end: 19, delta: -1, hunkAbove: 0, hunkBelow: 1 },
      { start: 23, end: 30, delta: -1, hunkAbove: 1, hunkBelow: null },
    ]);
  });

  it("suppresses every gap when new_blob_lines is unknown", () => {
    // For a non-deleted file with hunks, new_blob_lines is 0/absent exactly
    // when the server could not read the tip blob under the expansion cap —
    // every /diff-context request would fail, so no expander may render.
    expect(computeGaps({ ...twoHunks(), new_blob_lines: undefined })).toEqual([]);
    expect(computeGaps({ ...twoHunks(), new_blob_lines: 0 })).toEqual([]);
  });

  it("omits zero-width gaps between adjacent hunks", () => {
    const fd = { ...twoHunks(), hunks: [hunk(4, 3, 4, 4), hunk(7, 3, 8, 3)] };
    const gaps = computeGaps(fd);
    // top gap and bottom gap only — hunks touch at new line 8.
    expect(gaps.map((g) => [g.start, g.end])).toEqual([
      [1, 3],
      [11, 30],
    ]);
  });

  it("handles a deletion-only hunk (new_lines=0) with git's before-the-line start", () => {
    // @@ -10,3 +9,0 @@ then @@ -20,2 +17,2 @@ — deleted old 10-12, so new 10
    // maps to old 13 in the gap between (delta 3).
    const fd = {
      ...twoHunks(),
      new_blob_lines: 18,
      hunks: [hunk(10, 3, 9, 0), hunk(20, 2, 17, 2)],
    };
    const gaps = computeGaps(fd);
    expect(gaps[1]).toEqual({ start: 10, end: 16, delta: 3, hunkAbove: 0, hunkBelow: 1 });
  });

  it("returns nothing for deleted, binary, too-large, or hunkless diffs", () => {
    expect(computeGaps({ ...twoHunks(), status: "deleted" })).toEqual([]);
    expect(computeGaps({ ...twoHunks(), binary: true })).toEqual([]);
    expect(computeGaps({ ...twoHunks(), too_large: true })).toEqual([]);
    expect(computeGaps({ ...twoHunks(), hunks: null })).toEqual([]);
  });
});

describe("expandRequests", () => {
  const gap = { start: 8, end: 19, delta: -1, hunkAbove: 0, hunkBelow: 1 };

  it("down grows from the hunk above", () => {
    expect(expandRequests(gap, "down")).toEqual([{ start: 8, end: 8 + CONTEXT_STEP - 1 }]);
  });

  it("up grows toward the hunk below", () => {
    expect(expandRequests(gap, "up")).toEqual([{ start: 19 - CONTEXT_STEP + 1, end: 19 }]);
  });

  it("all covers the gap and clamps to a small gap", () => {
    expect(expandRequests(gap, "all")).toEqual([{ start: 8, end: 19 }]);
    const small = { ...gap, end: 9 };
    expect(expandRequests(small, "up")).toEqual([{ start: 8, end: 9 }]);
    expect(expandRequests(small, "down")).toEqual([{ start: 8, end: 9 }]);
  });
});

describe("contextURL", () => {
  it("builds the diff-context URL", () => {
    expect(contextURL("ns/repo", "dir/a.go", "abc", { start: 3, end: 9 })).toBe(
      "/api/v1/repos/ns/repo/diff-context?path=dir%2Fa.go&sha=abc&start=3&end=9",
    );
  });
});

describe("mergeContextLines", () => {
  it("extends the hunk above downward", () => {
    const fd = mergeContextLines(twoHunks(), 8, 10, ctxLines(3));
    const h0 = fd.hunks![0];
    expect(fd.hunks).toHaveLength(2);
    expect(h0.new_lines).toBe(7);
    expect(h0.old_lines).toBe(6);
    expect(h0.new_start).toBe(4);
    const added = h0.lines.slice(-3);
    expect(added.map((l) => l.new_num)).toEqual([8, 9, 10]);
    expect(added.map((l) => l.old_num)).toEqual([7, 8, 9]); // delta -1
    expect(added.every((l) => l.kind === "context")).toBe(true);
    // remaining gap shrinks
    expect(computeGaps(fd)[1]).toMatchObject({ start: 11, end: 19 });
  });

  it("extends the hunk below upward", () => {
    const fd = mergeContextLines(twoHunks(), 17, 19, ctxLines(3));
    const h1 = fd.hunks![1];
    expect(h1.new_start).toBe(17);
    expect(h1.old_start).toBe(16);
    expect(h1.new_lines).toBe(6);
    expect(h1.old_lines).toBe(6);
    expect(h1.lines[0].new_num).toBe(17);
    expect(h1.lines[0].old_num).toBe(16);
  });

  it("merges the two hunks when the whole gap is revealed", () => {
    const fd = mergeContextLines(twoHunks(), 8, 19, ctxLines(12));
    expect(fd.hunks).toHaveLength(1);
    const h = fd.hunks![0];
    expect(h).toMatchObject({ old_start: 4, old_lines: 18, new_start: 4, new_lines: 19 });
    // order: h0's lines, the context run, h1's lines
    expect(h.lines[0].content).toBe("marker@4");
    expect(h.lines[1].content).toBe("ctx0");
    expect(h.lines[h.lines.length - 1].content).toBe("marker@20");
  });

  it("reveals the top gap by extending the first hunk upward", () => {
    const fd = mergeContextLines(twoHunks(), 1, 3, ctxLines(3));
    const h0 = fd.hunks![0];
    expect(h0.new_start).toBe(1);
    expect(h0.old_start).toBe(1); // top-gap delta 0
    expect(computeGaps(fd)[0]).toMatchObject({ start: 8, end: 19 });
  });

  it("inserts a floating all-context hunk for a mid-gap range", () => {
    const fd = mergeContextLines(twoHunks(), 11, 13, ctxLines(3));
    expect(fd.hunks).toHaveLength(3);
    const mid = fd.hunks![1];
    expect(mid).toMatchObject({ new_start: 11, new_lines: 3, old_start: 10, old_lines: 3 });
    expect(computeGaps(fd).map((g) => [g.start, g.end])).toEqual([
      [1, 3],
      [8, 10],
      [14, 19],
      [23, 30],
    ]);
  });

  it("ignores stale ranges outside any gap and length mismatches", () => {
    const orig = twoHunks();
    expect(mergeContextLines(orig, 4, 6, ctxLines(3))).toBe(orig); // inside a hunk
    expect(mergeContextLines(orig, 8, 10, ctxLines(2))).toBe(orig); // bad length
    expect(mergeContextLines(orig, 8, 10, [])).toBe(orig);
  });

  it("clamps a range computed against a stale, wider gap to the current gap", () => {
    // First reveal shrinks the gap to 15-19; a second response still spanning
    // 8-19 (computed before the first landed) must merge only the still-hidden
    // 15-19 slice instead of being dropped.
    let fd = mergeContextLines(twoHunks(), 8, 14, ctxLines(7));
    expect(computeGaps(fd)[1]).toMatchObject({ start: 15, end: 19 });
    fd = mergeContextLines(fd, 8, 19, ctxLines(12));
    expect(fd.hunks).toHaveLength(1); // whole gap now revealed → hunks merged
    const nums = fd.hunks![0].lines.map((l) => l.new_num);
    expect(nums).toEqual([4, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20]);
    // the clamped slice keeps content aligned to its line numbers
    const l15 = fd.hunks![0].lines.find((l) => l.new_num === 15)!;
    expect(l15.content).toBe("ctx7"); // lines[15-8] of the stale response
  });

  it("does not mutate the input diff", () => {
    const orig = twoHunks();
    const before = JSON.parse(JSON.stringify(orig));
    mergeContextLines(orig, 8, 10, ctxLines(3));
    expect(orig).toEqual(before);
  });
});

describe("block expansion", () => {
  it("issues one anchored request per adjacent hunk", () => {
    const middle = { start: 8, end: 19, delta: -1, hunkAbove: 0, hunkBelow: 1 };
    expect(expandRequests(middle, "block")).toEqual([
      { start: 8, end: 19, anchor: 7 },
      { start: 8, end: 19, anchor: 20 },
    ]);
    const top = { start: 1, end: 3, delta: 0, hunkAbove: null, hunkBelow: 0 };
    expect(expandRequests(top, "block")).toEqual([{ start: 1, end: 3, anchor: 4 }]);
    const bottom = { start: 23, end: 30, delta: -1, hunkAbove: 1, hunkBelow: null };
    expect(expandRequests(bottom, "block")).toEqual([{ start: 23, end: 30, anchor: 22 }]);
  });

  it("skips the above anchor when the hunk above is a top-of-file pure deletion", () => {
    // `@@ -1,N +0,0 @@` first hunk: the gap starts at new line 1 with a hunk
    // above but no new-side boundary line — anchor 0 would be a server 400.
    const gap = { start: 1, end: 12, delta: 5, hunkAbove: 0, hunkBelow: 1 };
    expect(expandRequests(gap, "block")).toEqual([{ start: 1, end: 12, anchor: 13 }]);
  });

  it("adds mode=block&anchor to the URL", () => {
    expect(contextURL("ns/repo", "a.go", "abc", { start: 8, end: 19, anchor: 7 })).toBe(
      "/api/v1/repos/ns/repo/diff-context?path=a.go&sha=abc&start=8&end=19&mode=block&anchor=7",
    );
  });

  it("merges two disjoint block segments as directional extensions", () => {
    // Block above covers 8-10, block below covers 17-19; the middle stays
    // collapsed with its own expander.
    let fd = mergeContextLines(twoHunks(), 8, 10, ctxLines(3));
    fd = mergeContextLines(fd, 17, 19, ctxLines(3));
    expect(fd.hunks).toHaveLength(2);
    expect(computeGaps(fd)[1]).toMatchObject({ start: 11, end: 16 });
  });
});

describe("matchHunks", () => {
  it("keeps each hunk's slot when a reveal extends it", () => {
    const before = twoHunks();
    const up = mergeContextLines(before, 17, 19, ctxLines(3));
    expect(matchHunks(before.hunks!, up.hunks!)).toEqual([0, 1]);
    const down = mergeContextLines(before, 8, 10, ctxLines(3));
    expect(matchHunks(before.hunks!, down.hunks!)).toEqual([0, 1]);
  });

  it("keeps the larger hunk's slot when two hunks merge", () => {
    const before = twoHunks();
    // Grow h1 so it is the bigger side of the merge.
    before.hunks![1].lines.push(
      { kind: "context", content: "x", old_num: 20, new_num: 21 },
      { kind: "context", content: "y", old_num: 21, new_num: 22 },
    );
    const merged = mergeContextLines(before, 8, 19, ctxLines(12));
    expect(merged.hunks).toHaveLength(1);
    expect(matchHunks(before.hunks!, merged.hunks!)).toEqual([1]);
  });

  it("gives a floating block of context a new slot", () => {
    const before = twoHunks();
    const floating = mergeContextLines(before, 11, 13, ctxLines(3));
    expect(matchHunks(before.hunks!, floating.hunks!)).toEqual([0, null, 1]);
  });

  it("matches nothing across unrelated diffs", () => {
    expect(matchHunks(twoHunks().hunks!, twoHunks().hunks!)).toEqual([null, null]);
  });
});
