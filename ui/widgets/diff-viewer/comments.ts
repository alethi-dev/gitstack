import type { AnchorSide, Comment } from "../shared/api-types";

// CommentThread is a root comment plus its replies, with the resolved inline
// anchor (from the root's display projection, not the raw anchor).
export interface CommentThread {
  rootId: string;
  comments: Comment[]; // root first, then replies oldest→newest
  file: string | null;
  // side is the diff side startLine/endLine count on: "old" for a thread on
  // a removed line (old-side line numbers), else "new".
  side: AnchorSide;
  startLine: number | null;
  // Last line of the anchored span: equal to startLine for a single-line
  // thread, greater for a range ("range" anchor, display.end_line). Null when
  // the thread is not inline.
  endLine: number | null;
  inline: boolean; // placeable on a rendered line (display.status === active)
}

// lineKey names one rendered line: a new-side line by default, or an
// old-side (removed) line, whose key carries a NUL no path can contain so
// the two sides of one file never share a key.
export function lineKey(file: string, startLine: number, side: AnchorSide = "new"): string {
  return side === "old" ? `${file}\0old:${startLine}` : `${file}:${startLine}`;
}

// threadLine is the new-side line an inline thread renders under: the last
// line of its span, so a range thread reads after the code it covers (and
// where the composer that created it sat). For a single-line thread that is
// its only line.
export function threadLine(t: CommentThread): number | null {
  return t.endLine ?? t.startLine;
}

// lineSpanTitle words a line span for a thread or composer card: "Line 4",
// "Lines 4-6", and "Old line 4" for a line of the diff's base.
export function lineSpanTitle(start: number, end: number, old: boolean): string {
  const label = end > start ? `Lines ${start}-${end}` : `Line ${start}`;
  return old ? `Old ${label.toLowerCase()}` : label;
}

// groupThreads collapses the flat comment list into threads. Thread root =
// a comment with no parent_id; replies carry parent_id === root.comment_id
// (single-level threads, matching the aggregate's threadID rule). A thread is
// `inline` only when the root's display projection is active with a concrete
// file + line — that is the audit-mandated placement key, NOT the raw anchor.
// An old-side thread is inline only when `oldSide` says the diff on screen is
// drawn against the base its display counts lines of; otherwise it waits in
// the outdated bucket.
export function groupThreads(
  comments: Comment[],
  opts: { oldSide?: boolean } = {},
): CommentThread[] {
  const repliesByRoot = new Map<string, Comment[]>();
  for (const c of comments) {
    if (c.parent_id) {
      const arr = repliesByRoot.get(c.parent_id) ?? [];
      arr.push(c);
      repliesByRoot.set(c.parent_id, arr);
    }
  }
  return comments
    .filter((c) => !c.parent_id)
    .map((root) => {
      const replies = (repliesByRoot.get(root.comment_id) ?? []).slice().sort(byCreatedAt);
      const d = root.display;
      const side: AnchorSide = d?.side === "old" ? "old" : "new";
      const inline = !!(
        d &&
        d.status === "active" &&
        d.file &&
        d.start_line &&
        d.start_line > 0 &&
        (side === "new" || opts.oldSide)
      );
      const start = inline ? d!.start_line! : null;
      return {
        rootId: root.comment_id,
        comments: [root, ...replies],
        file: inline ? d!.file! : null,
        side,
        startLine: start,
        // A missing or inverted end (a line anchor omits nothing, but be
        // lenient) collapses the span to its start line.
        endLine: start === null ? null : Math.max(start, d!.end_line ?? start),
        inline,
      };
    });
}

// reuseThreads carries each unchanged thread over from the previous grouping,
// so an aggregate refresh keeps object identity for every thread it did not
// touch. The viewer renders threads with reference-keyed <For>s, so identity
// is what lets an unrelated event (someone else's LGTM, a comment elsewhere)
// leave a thread's DOM alone instead of rebuilding it. Returns `prev` itself
// when nothing changed at all, so downstream memos don't rerun either.
export function reuseThreads(prev: CommentThread[], next: CommentThread[]): CommentThread[] {
  if (prev.length === 0) return next;
  const byRoot = new Map(prev.map((t) => [t.rootId, t]));
  let changed = prev.length !== next.length;
  const out = next.map((t, i) => {
    const old = byRoot.get(t.rootId);
    if (old && sameThread(old, t)) {
      if (prev[i] !== old) changed = true;
      return old;
    }
    changed = true;
    return t;
  });
  return changed ? out : prev;
}

function sameThread(a: CommentThread, b: CommentThread): boolean {
  if (
    a.file !== b.file ||
    a.side !== b.side ||
    a.startLine !== b.startLine ||
    a.endLine !== b.endLine ||
    a.inline !== b.inline ||
    a.comments.length !== b.comments.length
  ) {
    return false;
  }
  // Comments are plain JSON from the aggregate, so a serialized compare
  // catches any field change (an edit, a resolve, a new display projection).
  return a.comments.every((c, i) => JSON.stringify(c) === JSON.stringify(b.comments[i]));
}

function byCreatedAt(a: Comment, b: Comment): number {
  return a.created_at < b.created_at ? -1 : a.created_at > b.created_at ? 1 : 0;
}

export interface PlacedThreads {
  inline: Map<string, CommentThread[]>; // keyed by lineKey(file, threadLine(t), t.side)
  review: CommentThread[]; // review-wide threads
  outdated: CommentThread[]; // resolved / orphaned / outdated — no inline anchor
}

// placeThreads splits grouped threads into the inline map (rendered against a
// line row) and the outdated bucket (rendered in a sidebar list). Threads
// with display == null / non-active never get a DOM overlay.
export function placeThreads(threads: CommentThread[]): PlacedThreads {
  const inline = new Map<string, CommentThread[]>();
  const review: CommentThread[] = [];
  const outdated: CommentThread[] = [];
  for (const t of threads) {
    const line = threadLine(t);
    if (t.inline && t.file && line != null) {
      const k = lineKey(t.file, line, t.side);
      const arr = inline.get(k) ?? [];
      arr.push(t);
      inline.set(k, arr);
    } else if (t.comments[0]?.anchor.kind === "review" || t.comments[0]?.anchor.kind === "change") {
      review.push(t);
    } else {
      outdated.push(t);
    }
  }
  return { inline, review, outdated };
}

// filesWithOpenThreads lists the files that carry an unresolved inline
// thread, the ones a reader needs to see as a diff to find their comments.
export function filesWithOpenThreads(placed: PlacedThreads): Set<string> {
  const files = new Set<string>();
  for (const arr of placed.inline.values()) {
    for (const t of arr) {
      if (t.file && !(t.comments[0]?.thread?.resolved ?? false)) files.add(t.file);
    }
  }
  return files;
}

// SpanMark says how a new-side line sits inside a highlighted span. "inner"
// lines are followed by another line of the same span, so a row between them
// that has no new-side number (a deleted line) is inside the span too; "end"
// is a span's last line.
export type SpanMark = "inner" | "end";

// spanMarks maps every line of the given spans to its SpanMark, keyed by
// lineKey. Overlapping spans merge: "inner" wins, since some span continues
// past that line.
export function spanMarks(
  spans: Iterable<{ file: string; start: number; end: number }>,
): Map<string, SpanMark> {
  const out = new Map<string, SpanMark>();
  for (const s of spans) {
    for (let n = s.start; n <= s.end; n++) {
      const k = lineKey(s.file, n);
      if (n < s.end) out.set(k, "inner");
      else if (!out.has(k)) out.set(k, "end");
    }
  }
  return out;
}

// threadSpans lists the multi-line spans of the open inline threads: the
// lines the diff marks as covered by a range comment. Single-line threads
// need no mark (the thread sits right under its line) and resolved threads
// stay quiet, folded like their cards. Spans mark new-side lines, so an
// old-side range sits under its last line unmarked.
export function threadSpans(
  threads: CommentThread[],
): { file: string; start: number; end: number }[] {
  const out: { file: string; start: number; end: number }[] = [];
  for (const t of threads) {
    if (!t.inline || !t.file || t.startLine == null || t.endLine == null) continue;
    if (t.side === "old") continue;
    if (t.endLine <= t.startLine) continue;
    if (t.comments[0]?.thread?.resolved) continue;
    out.push({ file: t.file, start: t.startLine, end: t.endLine });
  }
  return out;
}
