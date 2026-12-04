// Collapsed-gap model for the diff viewer. A "gap" is a run of unchanged
// lines hidden between hunks (or above the first / below the last hunk).
// computeGaps derives them from a FileDiff; mergeContextLines folds server
// -revealed lines back into the hunk structure so they render (and are
// commentable) exactly like ordinary context lines. Pure functions — the
// fetch/state wiring lives in view.tsx.

import type { DiffHunk, DiffLine, FileDiff } from "./types";

/** Lines revealed per directional click. */
export const CONTEXT_STEP = 10;

/** Server-side cap per request (uiserver.MaxContextRequestLines). */
export const MAX_CONTEXT_REQUEST_LINES = 2000;

export interface DiffGap {
  /** First hidden new-side line (1-based, inclusive). */
  start: number;
  /** Last hidden new-side line (inclusive). */
  end: number;
  /** old_num = new_num + delta for every line inside the gap. */
  delta: number;
  /** Index into fd.hunks of the hunk just above, or null (top-of-file gap). */
  hunkAbove: number | null;
  /** Index into fd.hunks of the hunk just below, or null (end-of-file gap). */
  hunkBelow: number | null;
}

// Wire shape of GET /api/v1/repos/{ns}/{name}/diff-context — mirrors
// ui/server/diff_context.go (ContextLines / ContextLine).
export interface ContextLineWire {
  content: string;
  html?: string;
}

export interface ContextLinesResponse {
  path: string;
  sha: string;
  start: number;
  end: number;
  total_lines: number;
  block: boolean;
  lines: ContextLineWire[];
}

export type ExpandKind = "up" | "down" | "all" | "block";

export interface ContextRequest {
  start: number;
  end: number;
  /** Block mode: hunk-boundary line whose enclosing semantic block clamps
   *  the reveal (mode=block&anchor=N on the wire). */
  anchor?: number;
}

// New/old-side occupancy of a hunk. Unified diff marks an empty range with
// count 0 and start pointing at the line BEFORE the position (e.g.
// `+9,0` = nothing on the new side, sitting after new line 9), so a
// zero-count side occupies the empty range [start+1, start].
function hunkNewStart(h: DiffHunk): number {
  return h.new_lines === 0 ? h.new_start + 1 : h.new_start;
}
function hunkNewEnd(h: DiffHunk): number {
  return h.new_lines === 0 ? h.new_start : h.new_start + h.new_lines - 1;
}
function hunkOldStart(h: DiffHunk): number {
  return h.old_lines === 0 ? h.old_start + 1 : h.old_start;
}
function hunkOldEnd(h: DiffHunk): number {
  return h.old_lines === 0 ? h.old_start : h.old_start + h.old_lines - 1;
}

// computeGaps lists the hidden runs of unchanged lines for a file diff, in
// order: above the first hunk, between consecutive hunks, and below the last
// hunk. Deleted files have no new blob to expand. A missing/zero
// new_blob_lines means the server could not read the tip blob under the
// context-expansion cap (ui/server contextBlobMaxBytes) — every expansion
// request for the file would fail, so no gap (not just the bottom one) gets
// an expander.
export function computeGaps(fd: FileDiff): DiffGap[] {
  if (fd.binary || fd.too_large || !fd.hunks || fd.hunks.length === 0) return [];
  if (fd.status === "deleted") return [];
  if (!fd.new_blob_lines) return [];
  const hunks = fd.hunks;
  const gaps: DiffGap[] = [];

  const first = hunks[0];
  if (hunkNewStart(first) > 1) {
    gaps.push({
      start: 1,
      end: hunkNewStart(first) - 1,
      delta: hunkOldStart(first) - hunkNewStart(first),
      hunkAbove: null,
      hunkBelow: 0,
    });
  }
  for (let i = 1; i < hunks.length; i++) {
    const prev = hunks[i - 1];
    const next = hunks[i];
    const start = hunkNewEnd(prev) + 1;
    const end = hunkNewStart(next) - 1;
    if (start <= end) {
      gaps.push({
        start,
        end,
        delta: hunkOldStart(next) - hunkNewStart(next),
        hunkAbove: i - 1,
        hunkBelow: i,
      });
    }
  }
  const last = hunks[hunks.length - 1];
  const total = fd.new_blob_lines ?? 0;
  if (total > hunkNewEnd(last)) {
    gaps.push({
      start: hunkNewEnd(last) + 1,
      end: total,
      delta: hunkOldEnd(last) - hunkNewEnd(last),
      hunkAbove: hunks.length - 1,
      hunkBelow: null,
    });
  }
  return gaps;
}

// expandRequests maps a click on a gap expander to the line range(s) to
// fetch. "down" grows from the hunk above, "up" grows toward the hunk below,
// "all" reveals the whole gap (server-capped; the response's effective range
// leaves any huge remainder collapsed for another click). "block" asks the
// server to clamp the gap to the semantic block enclosing each adjacent hunk
// boundary — one request per adjacent hunk, so an inner gap can reveal a
// tail-of-block above and a head-of-block below in a single click. When the
// enclosing block is exhausted the server steps to the next block in the gap
// instead of answering empty, so repeated clicks walk the gap block by block.
export function expandRequests(gap: DiffGap, kind: ExpandKind): ContextRequest[] {
  switch (kind) {
    case "down":
      return [{ start: gap.start, end: Math.min(gap.end, gap.start + CONTEXT_STEP - 1) }];
    case "up":
      return [{ start: Math.max(gap.start, gap.end - CONTEXT_STEP + 1), end: gap.end }];
    case "all":
      return [
        { start: gap.start, end: Math.min(gap.end, gap.start + MAX_CONTEXT_REQUEST_LINES - 1) },
      ];
    case "block": {
      const reqs: ContextRequest[] = [];
      // gap.start === 1 with a hunk above means that hunk is a top-of-file
      // pure deletion (`+0,0`): there is no new-side boundary line above the
      // gap to anchor on (anchor 0 would be rejected by the server).
      if (gap.hunkAbove !== null && gap.start > 1) {
        reqs.push({
          start: gap.start,
          end: Math.min(gap.end, gap.start + MAX_CONTEXT_REQUEST_LINES - 1),
          anchor: gap.start - 1,
        });
      }
      if (gap.hunkBelow !== null) {
        reqs.push({
          start: Math.max(gap.start, gap.end - MAX_CONTEXT_REQUEST_LINES + 1),
          end: gap.end,
          anchor: gap.end + 1,
        });
      }
      return reqs;
    }
  }
}

export function contextURL(repo: string, path: string, sha: string, req: ContextRequest): string {
  const params = new URLSearchParams({
    path,
    sha,
    start: String(req.start),
    end: String(req.end),
  });
  if (req.anchor != null) {
    params.set("mode", "block");
    params.set("anchor", String(req.anchor));
  }
  return `/api/v1/repos/${repo}/diff-context?${params.toString()}`;
}

// mergeContextLines folds revealed lines [start,end] into a new FileDiff
// (input untouched — Solid re-renders off the fresh object):
//  - a range touching the hunk above extends it downward;
//  - a range touching the hunk below extends it upward;
//  - a range covering a whole inner gap merges the two hunks into one;
//  - a floating range (possible via semantic-block expansion) becomes a new
//    hunk of pure context.
// A range computed against a stale, wider gap — e.g. the second of two
// block-mode responses after the first already revealed part of the range —
// is clamped to its overlap with the current gap; only the still-hidden slice
// merges. Ranges with no overlap at all (stale double-clicks) are ignored.
export function mergeContextLines(
  fd: FileDiff,
  start: number,
  end: number,
  lines: ContextLineWire[],
): FileDiff {
  if (!fd.hunks || lines.length === 0) return fd;
  if (end - start + 1 !== lines.length) return fd;
  const gap = computeGaps(fd).find((g) => g.start <= end && start <= g.end);
  if (!gap) return fd;
  // Clamp to the still-hidden overlap and slice the matching lines.
  const s = Math.max(start, gap.start);
  const e = Math.min(end, gap.end);
  const slice = lines.slice(s - start, e - start + 1);

  const ctx: DiffLine[] = slice.map((l, i) => ({
    kind: "context",
    content: l.content,
    old_num: s + i + gap.delta,
    new_num: s + i,
    ...(l.html != null ? { html: l.html } : {}),
  }));
  const k = ctx.length;

  const hunks = fd.hunks.slice();
  const touchesAbove = gap.hunkAbove !== null && s === gap.start;
  const touchesBelow = gap.hunkBelow !== null && e === gap.end;

  if (touchesAbove && touchesBelow && gap.hunkAbove !== null && gap.hunkBelow !== null) {
    // The whole inner gap is revealed: the two hunks become one.
    const a = hunks[gap.hunkAbove];
    const b = hunks[gap.hunkBelow];
    const merged: DiffHunk = {
      old_start: a.old_lines === 0 ? s + gap.delta : a.old_start,
      old_lines: a.old_lines + k + b.old_lines,
      new_start: a.new_lines === 0 ? s : a.new_start,
      new_lines: a.new_lines + k + b.new_lines,
      lines: [...a.lines, ...ctx, ...b.lines],
    };
    hunks.splice(gap.hunkAbove, 2, merged);
  } else if (touchesAbove && gap.hunkAbove !== null) {
    const a = hunks[gap.hunkAbove];
    hunks[gap.hunkAbove] = {
      old_start: a.old_lines === 0 ? s + gap.delta : a.old_start,
      old_lines: a.old_lines + k,
      new_start: a.new_lines === 0 ? s : a.new_start,
      new_lines: a.new_lines + k,
      lines: [...a.lines, ...ctx],
    };
  } else if (touchesBelow && gap.hunkBelow !== null) {
    const b = hunks[gap.hunkBelow];
    hunks[gap.hunkBelow] = {
      old_start: s + gap.delta,
      old_lines: b.old_lines + k,
      new_start: s,
      new_lines: b.new_lines + k,
      lines: [...ctx, ...b.lines],
    };
  } else {
    // Floating context inside the gap: a standalone all-context hunk,
    // inserted in order (before the hunk below when present, else at the end).
    const at = gap.hunkBelow !== null ? gap.hunkBelow : hunks.length;
    hunks.splice(at, 0, {
      old_start: s + gap.delta,
      old_lines: k,
      new_start: s,
      new_lines: k,
      lines: ctx,
    });
  }
  return { ...fd, hunks };
}

// matchHunks pairs each hunk of a re-merged diff with the previous hunk whose
// rows it can keep, by line identity: mergeContextLines builds new hunk
// objects but reuses the existing line objects, so a hunk that grew still
// holds the first line of every hunk it absorbed. When two hunks merged, the
// larger one's rows are the ones worth keeping. Returns, per next hunk, the
// index of the previous hunk to reuse, or null for a new one.
export function matchHunks(prev: DiffHunk[], next: DiffHunk[]): (number | null)[] {
  const byFirstLine = new Map<DiffLine, number>();
  prev.forEach((h, i) => {
    if (h.lines.length > 0) byFirstLine.set(h.lines[0], i);
  });
  const used = new Set<number>();
  return next.map((h) => {
    let best: number | null = null;
    for (const l of h.lines) {
      const j = byFirstLine.get(l);
      if (j === undefined || used.has(j)) continue;
      if (best === null || prev[j].lines.length > prev[best].lines.length) best = j;
    }
    if (best !== null) used.add(best);
    return best;
  });
}
