import { describe, expect, it } from "vitest";
import {
  filesWithOpenThreads,
  groupThreads,
  lineKey,
  lineSpanTitle,
  placeThreads,
  reuseThreads,
  spanMarks,
  threadLine,
  threadSpans,
} from "./comments";
import type { Comment } from "../shared/api-types";

function comment(over: Partial<Comment>): Comment {
  return {
    comment_id: "c",
    review_id: "R1",
    author: { ulid: "u", handle: "alice", name: "Alice", avatar_url: "" },
    body: "b",
    body_html: "<p>b</p>",
    anchor: { kind: "line", commit_sha: "sha", file: "f.go", start_line: 3, end_line: 3 },
    thread: { resolved: false },
    created_at: "2026-05-22T00:00:00Z",
    edited: false,
    ...over,
  };
}

describe("groupThreads", () => {
  it("nests replies under their root, sorted by created_at", () => {
    const root = comment({
      comment_id: "c1",
      display: { status: "active", file: "f.go", start_line: 3, end_line: 3 },
    });
    const r2 = comment({ comment_id: "c3", parent_id: "c1", created_at: "2026-05-22T02:00:00Z" });
    const r1 = comment({ comment_id: "c2", parent_id: "c1", created_at: "2026-05-22T01:00:00Z" });
    const threads = groupThreads([root, r2, r1]);
    expect(threads).toHaveLength(1);
    expect(threads[0].comments.map((c) => c.comment_id)).toEqual(["c1", "c2", "c3"]);
    expect(threads[0].inline).toBe(true);
    expect(threads[0].file).toBe("f.go");
    expect(threads[0].startLine).toBe(3);
  });

  it("marks a thread non-inline when display is missing", () => {
    const t = groupThreads([comment({ comment_id: "c1", display: undefined })]);
    expect(t[0].inline).toBe(false);
  });

  it("marks a thread non-inline when display status is not active", () => {
    const t = groupThreads([
      comment({ comment_id: "c1", display: { status: "outdated", file: "f.go", start_line: 3 } }),
    ]);
    expect(t[0].inline).toBe(false);
  });

  it("nests a mirrored GitHub reply (gh-rc parent_id) under its root", () => {
    const root = comment({
      comment_id: "gh-rc-1",
      display: { status: "active", file: "f.go", start_line: 3, end_line: 3 },
    });
    const reply = comment({
      comment_id: "gh-rc-2",
      parent_id: "gh-rc-1",
      created_at: "2026-05-22T03:00:00Z",
    });
    const threads = groupThreads([root, reply]);
    expect(threads).toHaveLength(1);
    expect(threads[0].rootId).toBe("gh-rc-1");
    expect(threads[0].comments.map((c) => c.comment_id)).toEqual(["gh-rc-1", "gh-rc-2"]);
  });
});

describe("placeThreads", () => {
  it("buckets inline threads by file:line and routes the rest to outdated", () => {
    const inlineThread = comment({
      comment_id: "c1",
      display: { status: "active", file: "a.go", start_line: 10, end_line: 10 },
    });
    const outdatedThread = comment({
      comment_id: "c2",
      display: { status: "outdated", file: "a.go", start_line: 10 },
    });
    const noDisplay = comment({ comment_id: "c3", display: undefined });
    const placed = placeThreads(groupThreads([inlineThread, outdatedThread, noDisplay]));

    expect(placed.inline.get(lineKey("a.go", 10))!.map((t) => t.rootId)).toEqual(["c1"]);
    expect(placed.outdated.map((t) => t.rootId).sort()).toEqual(["c2", "c3"]);
  });

  it("routes review-wide roots to the review bucket", () => {
    const reviewRoot = comment({
      comment_id: "c4",
      anchor: { kind: "review" },
      display: undefined,
    });
    const changeRoot = comment({
      comment_id: "c5",
      anchor: { kind: "change" },
      display: undefined,
    });
    const placed = placeThreads(groupThreads([reviewRoot, changeRoot]));
    expect(placed.review.map((t) => t.rootId)).toEqual(["c4", "c5"]);
    expect(placed.outdated).toHaveLength(0);
  });
});

describe("filesWithOpenThreads", () => {
  it("lists files with an unresolved inline thread", () => {
    const open = comment({
      comment_id: "c1",
      display: { status: "active", file: "a.md", start_line: 2, end_line: 2 },
    });
    const resolved = comment({
      comment_id: "c2",
      thread: { resolved: true },
      display: { status: "active", file: "b.md", start_line: 2, end_line: 2 },
    });
    const outdated = comment({
      comment_id: "c3",
      display: { status: "outdated", file: "c.md", start_line: 2 },
    });
    const review = comment({ comment_id: "c4", anchor: { kind: "review" }, display: undefined });
    const placed = placeThreads(groupThreads([open, resolved, outdated, review]));
    expect([...filesWithOpenThreads(placed)]).toEqual(["a.md"]);
  });
});

describe("reuseThreads", () => {
  const active = { status: "active" as const, file: "f.go", start_line: 3, end_line: 3 };
  const snapshot = () => [
    comment({ comment_id: "a", display: active }),
    comment({ comment_id: "a2", parent_id: "a", created_at: "2026-05-22T01:00:00Z" }),
    comment({ comment_id: "b", display: { ...active, start_line: 9, end_line: 9 } }),
  ];

  it("returns the previous list when a refetch changed nothing", () => {
    const prev = groupThreads(snapshot());
    // A revalidation hands back fresh, byte-identical objects.
    expect(reuseThreads(prev, groupThreads(snapshot()))).toBe(prev);
  });

  it("keeps untouched threads and swaps in only the changed one", () => {
    const prev = groupThreads(snapshot());
    const edited = snapshot();
    edited[2] = { ...edited[2], body_html: "<p>edited</p>" };
    const next = reuseThreads(prev, groupThreads(edited));
    expect(next).not.toBe(prev);
    expect(next[0]).toBe(prev[0]);
    expect(next[1]).not.toBe(prev[1]);
    expect(next[1].comments[0].body_html).toBe("<p>edited</p>");
  });

  it("treats a new reply or a resolve as a change to that thread", () => {
    const prev = groupThreads(snapshot());
    const replied = [
      ...snapshot(),
      comment({ comment_id: "b2", parent_id: "b", created_at: "2026-05-22T02:00:00Z" }),
    ];
    const afterReply = reuseThreads(prev, groupThreads(replied));
    expect(afterReply[0]).toBe(prev[0]);
    expect(afterReply[1].comments).toHaveLength(2);

    const resolved = snapshot();
    resolved[0] = { ...resolved[0], thread: { resolved: true } };
    const afterResolve = reuseThreads(prev, groupThreads(resolved));
    expect(afterResolve[0]).not.toBe(prev[0]);
    expect(afterResolve[1]).toBe(prev[1]);
  });

  it("adds new threads and drops deleted ones", () => {
    const prev = groupThreads(snapshot());
    const next = reuseThreads(
      prev,
      groupThreads([...snapshot().slice(0, 2), comment({ comment_id: "c", display: active })]),
    );
    expect(next.map((t) => t.rootId)).toEqual(["a", "c"]);
    expect(next[0]).toBe(prev[0]);
  });
});

describe("range threads", () => {
  const range = (id: string, start: number, end: number, resolved = false) =>
    comment({
      comment_id: id,
      anchor: { kind: "range", commit_sha: "sha", file: "a.go", start_line: start, end_line: end },
      display: { status: "active", file: "a.go", start_line: start, end_line: end },
      thread: { resolved },
    });

  it("carries the span's last line and renders under it", () => {
    const [t] = groupThreads([range("r1", 4, 7)]);
    expect(t.startLine).toBe(4);
    expect(t.endLine).toBe(7);
    expect(threadLine(t)).toBe(7);
    const placed = placeThreads([t]);
    expect(placed.inline.get(lineKey("a.go", 7))!.map((x) => x.rootId)).toEqual(["r1"]);
    expect(placed.inline.has(lineKey("a.go", 4))).toBe(false);
  });

  it("collapses a missing or inverted end to the start line", () => {
    const [t] = groupThreads([
      comment({ comment_id: "c1", display: { status: "active", file: "a.go", start_line: 4 } }),
    ]);
    expect(t.endLine).toBe(4);
    const [u] = groupThreads([
      comment({
        comment_id: "c2",
        display: { status: "active", file: "a.go", start_line: 4, end_line: 2 },
      }),
    ]);
    expect(u.endLine).toBe(4);
  });

  it("treats a moved span end as a changed thread", () => {
    const prev = groupThreads([range("r1", 4, 7)]);
    const next = reuseThreads(prev, groupThreads([range("r1", 4, 8)]));
    expect(next[0]).not.toBe(prev[0]);
  });

  it("lists only the open multi-line spans", () => {
    const threads = groupThreads([
      range("r1", 4, 7),
      range("r2", 10, 12, true), // resolved: quiet
      comment({
        comment_id: "c1",
        display: { status: "active", file: "a.go", start_line: 3, end_line: 3 },
      }),
      comment({ comment_id: "c2", display: { status: "outdated", file: "a.go", start_line: 1 } }),
    ]);
    expect(threadSpans(threads)).toEqual([{ file: "a.go", start: 4, end: 7 }]);
  });

  it("marks inner lines and the end, with inner winning on overlap", () => {
    const marks = spanMarks([
      { file: "a.go", start: 2, end: 4 },
      { file: "a.go", start: 4, end: 5 },
    ]);
    expect([...marks.entries()]).toEqual([
      [lineKey("a.go", 2), "inner"],
      [lineKey("a.go", 3), "inner"],
      [lineKey("a.go", 4), "inner"],
      [lineKey("a.go", 5), "end"],
    ]);
    expect(spanMarks([{ file: "a.go", start: 6, end: 6 }]).get(lineKey("a.go", 6))).toBe("end");
  });
});

describe("old-side threads", () => {
  const oldRoot = (over: Partial<Comment> = {}): Comment =>
    ({
      comment_id: "o1",
      review_id: "R1",
      author: { ulid: "u", handle: "a", name: "A", avatar_url: "" },
      body: "x",
      anchor: {
        kind: "line",
        commit_sha: "b",
        file: "a.go",
        start_line: 3,
        end_line: 3,
        side: "old",
      },
      display: { status: "active", file: "a.go", start_line: 3, end_line: 3, side: "old" },
      thread: { resolved: false },
      created_at: "2026-05-22T00:00:00Z",
      edited: false,
      ...over,
    }) as Comment;

  it("places on the old side only when the diff is drawn against their base", () => {
    const [t] = groupThreads([oldRoot()], { oldSide: true });
    expect(t.side).toBe("old");
    expect(t.inline).toBe(true);
    const placed = placeThreads([t]);
    expect(placed.inline.get(lineKey("a.go", 3, "old"))).toEqual([t]);
    expect(placed.inline.get(lineKey("a.go", 3))).toBeUndefined();

    const [off] = groupThreads([oldRoot()]);
    expect(off.inline).toBe(false);
    expect(placeThreads([off]).outdated).toEqual([off]);
  });

  it("keys the two sides of a line apart and marks no span for the old side", () => {
    expect(lineKey("a.go", 3, "old")).not.toBe(lineKey("a.go", 3));
    expect(lineKey("a.go", 3, "new")).toBe(lineKey("a.go", 3));
    const range = oldRoot({
      display: { status: "active", file: "a.go", start_line: 3, end_line: 5, side: "old" },
    });
    expect(threadSpans(groupThreads([range], { oldSide: true }))).toEqual([]);
  });

  it("words old-side spans", () => {
    expect(lineSpanTitle(4, 4, true)).toBe("Old line 4");
    expect(lineSpanTitle(4, 6, true)).toBe("Old lines 4-6");
    expect(lineSpanTitle(4, 6, false)).toBe("Lines 4-6");
  });
});
