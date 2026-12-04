// Drag-to-select a line range for a new inline comment. Pressing a line's
// compose trigger and dragging up or down picks a contiguous span of
// new-side lines; releasing opens the composer on that span. A press that
// never leaves its line is left to the trigger's click, so a plain click
// still opens the single-line composer exactly as before.
//
// How the span maps onto the anchor model (internal/server/review/ops
// anchor.go): a comment anchors to new-side lines start..end of one file at
// the patchset tip, as a "line" anchor (start == end) or a "range" anchor
// (end > start). So:
//   - The span is clamped to the file the drag started in. Past the file's
//     first or last commentable row it pins to that row.
//   - Rows with no new-side number (a deleted line, a hunk header, a gap
//     expander, a comment thread) are not targets: the pointer passing over
//     them keeps the last line it was on. Deleted lines between two selected
//     lines still paint as selected (renderer inSpan), since they sit inside
//     the span on screen.
//   - A span that crosses a collapsed gap or a hunk boundary keeps the
//     hidden lines: the anchor is a contiguous run of new-file lines, so
//     lines 10..40 include 20..30 whether or not they are rendered.
//   - Virtualization is per file (virtualize.ts only defers a file's fetch),
//     and once a file renders every row stays mounted, so a drag never runs
//     past unmounted rows of its own file.
import { NEW_NUM_ATTR } from "./renderer";

export interface LineSpan {
  file: string;
  start: number;
  end: number;
}

// orderedSpan is the span between two lines of a file, whichever way the
// drag went.
export function orderedSpan(file: string, a: number, b: number): LineSpan {
  return a <= b ? { file, start: a, end: b } : { file, start: b, end: a };
}

function rowLine(row: Element): number | null {
  const n = Number(row.getAttribute(NEW_NUM_ATTR));
  return Number.isInteger(n) && n > 0 ? n : null;
}

// hitLine finds the commentable new-side line at viewport point (x, y)
// inside fileEl. Returns null when the point is on something else inside the
// file (a deleted line, a header, a thread), so the caller keeps its current
// line. Above the file's first commentable row it returns that row's line,
// below the last row the last one: the clamp that keeps a fast or
// overshooting drag inside the file.
export function hitLine(fileEl: Element, x: number, y: number): number | null {
  const doc = fileEl.ownerDocument;
  const hit = typeof doc.elementFromPoint === "function" ? doc.elementFromPoint(x, y) : null;
  const row = hit?.closest(`tr[${NEW_NUM_ATTR}]`);
  if (row && row.closest(".diff-file") === fileEl) return rowLine(row);
  const rows = fileEl.querySelectorAll(`tr[${NEW_NUM_ATTR}]`);
  if (rows.length === 0) return null;
  const first = rows[0]!;
  const last = rows[rows.length - 1]!;
  if (y < first.getBoundingClientRect().top) return rowLine(first);
  if (y > last.getBoundingClientRect().bottom) return rowLine(last);
  return null;
}

// scrollParent is the nearest ancestor that scrolls vertically, or the
// document's scroller. The review page scrolls inside <main>, not the window.
function scrollParent(el: Element): Element {
  const doc = el.ownerDocument;
  for (let p = el.parentElement; p; p = p.parentElement) {
    const oy = getComputedStyle(p).overflowY;
    if ((oy === "auto" || oy === "scroll") && p.scrollHeight > p.clientHeight) return p;
  }
  return doc.scrollingElement ?? doc.documentElement;
}

// Edge band (px) near the scroller's top or bottom that auto-scrolls during
// a drag, and the fastest step per frame at the very edge.
const EDGE = 40;
const MAX_STEP = 18;

export interface RangeDrag {
  // start begins a drag from a compose trigger's pointerdown. Ignored for
  // anything but a plain primary press (a shift-press is a shift-click).
  start: (file: string, line: number, e: PointerEvent) => void;
  // cancel abandons a drag in progress (Escape, a lost pointer).
  cancel: () => void;
  active: () => boolean;
  // takeClick reports whether the click that follows a finished drag should
  // be swallowed (the drag already opened the composer), clearing the flag.
  takeClick: () => boolean;
}

// createRangeDrag runs one drag at a time. onChange receives the live span
// on every line change (null when the drag ends without a commit), onCommit
// the final span plus the line the drag started on.
export function createRangeDrag(opts: {
  onChange: (span: LineSpan | null) => void;
  onCommit: (span: LineSpan, anchor: number) => void;
}): RangeDrag {
  let st: {
    file: string;
    anchor: number;
    cur: number;
    moved: boolean;
    fileEl: Element;
    x: number;
    y: number;
    scroller: Element;
    raf: number;
    pointerId: number;
  } | null = null;
  let swallowClick = false;

  const update = () => {
    if (!st) return;
    const n = hitLine(st.fileEl, st.x, st.y);
    if (n === null || n === st.cur) return;
    st.cur = n;
    if (n !== st.anchor) st.moved = true;
    opts.onChange(orderedSpan(st.file, st.anchor, st.cur));
  };

  // One frame of edge auto-scroll: a held pointer near the scroller's edge
  // keeps scrolling (and re-hit-testing) without needing further moves.
  const frame = () => {
    if (!st) return;
    const s = st.scroller;
    const doc = s.ownerDocument;
    const isDoc = s === doc.scrollingElement || s === doc.documentElement;
    const top = isDoc ? 0 : s.getBoundingClientRect().top;
    const bottom = isDoc ? (doc.defaultView?.innerHeight ?? 0) : s.getBoundingClientRect().bottom;
    let dy = 0;
    if (st.y < top + EDGE) dy = -Math.ceil(((top + EDGE - st.y) / EDGE) * MAX_STEP);
    else if (st.y > bottom - EDGE) dy = Math.ceil(((st.y - (bottom - EDGE)) / EDGE) * MAX_STEP);
    if (dy !== 0) {
      dy = Math.sign(dy) * Math.min(Math.abs(dy), MAX_STEP * 2);
      s.scrollTop += dy;
      update();
    }
    st.raf = requestAnimationFrame(frame);
  };

  const onMove = (e: PointerEvent) => {
    if (!st || e.pointerId !== st.pointerId) return;
    st.y = e.clientY;
    update();
  };

  const finish = (commit: boolean) => {
    if (!st) return;
    const s = st;
    st = null;
    if (typeof cancelAnimationFrame === "function") cancelAnimationFrame(s.raf);
    window.removeEventListener("pointermove", onMove);
    window.removeEventListener("pointerup", onUp);
    window.removeEventListener("pointercancel", onCancel);
    document.removeEventListener("keydown", onKey, true);
    document.documentElement.classList.remove("diff-range-dragging");
    if (commit && s.moved) {
      swallowNextClick();
      opts.onCommit(orderedSpan(s.file, s.anchor, s.cur), s.anchor);
    } else {
      opts.onChange(null);
    }
  };
  // The click that ends a press lands on the trigger it started on (pointer
  // capture) and would open a single-line composer. After a committed drag,
  // or a drag Escape abandoned, that click is swallowed; the timeout drops
  // the flag if no click follows.
  const swallowNextClick = () => {
    swallowClick = true;
    setTimeout(() => (swallowClick = false), 0);
  };
  // An Escape lands while the button is still held: swallow the click of
  // the release still to come, whenever it comes.
  const swallowOnRelease = (pointerId: number) => {
    const onRelease = (e: PointerEvent) => {
      if (e.pointerId !== pointerId) return;
      window.removeEventListener("pointerup", onRelease);
      window.removeEventListener("pointercancel", onRelease);
      if (e.type === "pointerup") swallowNextClick();
    };
    window.addEventListener("pointerup", onRelease);
    window.addEventListener("pointercancel", onRelease);
  };
  const onUp = (e: PointerEvent) => {
    if (st && e.pointerId === st.pointerId) finish(true);
  };
  const onCancel = (e: PointerEvent) => {
    if (st && e.pointerId === st.pointerId) finish(false);
  };
  const onKey = (e: KeyboardEvent) => {
    if (e.key !== "Escape" || !st) return;
    // Capture phase, so the page's own Escape (leaving focus mode) does not
    // also fire for the press that only meant to drop the selection.
    e.preventDefault();
    e.stopPropagation();
    swallowOnRelease(st.pointerId);
    finish(false);
  };

  const start = (file: string, line: number, e: PointerEvent) => {
    if (e.button !== 0 || e.shiftKey || e.ctrlKey || e.metaKey || e.altKey) return;
    const trigger = e.currentTarget as Element | null;
    const fileEl = trigger?.closest(".diff-file");
    if (!trigger || !fileEl) return;
    finish(false);
    // No text selection or focus move while dragging; the click still fires.
    e.preventDefault();
    const rect = trigger.getBoundingClientRect();
    const vw = window.innerWidth || rect.right + 1;
    st = {
      file,
      anchor: line,
      cur: line,
      moved: false,
      fileEl,
      // Probe the rows at the gutter's x, so drifting sideways off the
      // gutter (onto code, or past the pane) still tracks the row.
      x: Math.min(Math.max(rect.left + rect.width / 2, 0), vw - 1),
      y: e.clientY,
      scroller: scrollParent(fileEl),
      raf: 0,
      pointerId: e.pointerId,
    };
    try {
      (trigger as HTMLElement).setPointerCapture?.(e.pointerId);
    } catch {
      /* synthetic events have no active pointer to capture */
    }
    window.addEventListener("pointermove", onMove);
    window.addEventListener("pointerup", onUp);
    window.addEventListener("pointercancel", onCancel);
    document.addEventListener("keydown", onKey, true);
    document.documentElement.classList.add("diff-range-dragging");
    opts.onChange({ file, start: line, end: line });
    if (typeof requestAnimationFrame === "function") st.raf = requestAnimationFrame(frame);
  };

  const takeClick = () => {
    const v = swallowClick;
    swallowClick = false;
    return v;
  };

  return { start, cancel: () => finish(false), active: () => st !== null, takeClick };
}
