import {
  For,
  Match,
  Show,
  Switch,
  createEffect,
  createMemo,
  createSignal,
  on,
  onCleanup,
  type JSX,
} from "solid-js";
import type { DiffFileSummary, DiffHunk, DiffLine, FileDiff } from "./types";
import { CONTEXT_STEP, computeGaps, matchHunks, type DiffGap, type ExpandKind } from "./gaps";
import { HighlightedCode } from "./syntax";
import type { SpanMark } from "./comments";

// The four review layouts. "unified" is the classic inline diff; "split" is the
// two-column side-by-side. "new"/"old" are single-column projections of the
// unified view showing only one side of the change:
//   - "new": context + additions, numbered by the new file (del lines dropped).
//   - "old": context + deletions, numbered by the old file (add lines dropped).
// new/old reuse the unified renderer via a line filter — del lines carry a null
// new_num and add lines a null old_num, so the existing gutter handling already
// blanks the irrelevant side once the other side's lines are filtered out.
export type DiffView = "unified" | "split" | "new" | "old";

// inlineMode maps a DiffView to the inline renderer's mode. split never reaches
// the inline renderer (FileDiffBody branches to SplitHunk first), so it falls
// through to "unified".
export type InlineMode = "unified" | "new" | "old";
export function inlineMode(view: DiffView): InlineMode {
  return view === "new" || view === "old" ? view : "unified";
}

// LineOverlay renders extra content (e.g. an inline comment thread) directly
// beneath the new-side line numbered `newNum`. Returning null/undefined skips
// it. Kept generic so the renderer stays decoupled from comment types.
export type LineOverlay = (newNum: number) => JSX.Element | null | undefined;

// LineMarker is the minimal, no-extra-row affordance for lines that carry an
// inline comment thread (focus mode): a small badge on the line itself that
// toggles the (otherwise hidden) overlay row on click. Returning null skips it.
// Kept generic like LineOverlay so the renderer stays comment-type agnostic.
export type LineMarker = (
  newNum: number,
) => { count: number; expanded: boolean; onToggle: () => void } | null;

// LineSpans marks new-side line spans for highlighting: `selected` is the
// span being picked for a new comment (while dragging, and while its composer
// is open), `thread` the spans of posted range comments. Each returns how a
// new-side line sits in its spans, or undefined when it is in none. Kept
// generic like LineOverlay: the renderer only paints what it is told.
export interface LineSpans {
  selected?: (newNum: number) => SpanMark | undefined;
  thread?: (newNum: number) => SpanMark | undefined;
}

// inSpan reports whether a row belongs to a span. A row with a new-side
// number belongs when that line does; a row without one (a deleted line)
// belongs when the new-side line just above it continues the span, so a
// deletion interleaved in a selected block is painted with it rather than
// leaving a hole.
export function inSpan(
  mark: ((newNum: number) => SpanMark | undefined) | undefined,
  newNum: number | null | undefined,
  prevNew: () => number | undefined,
): boolean {
  if (!mark) return false;
  if (newNum != null) return mark(newNum) !== undefined;
  const p = prevNew();
  return p != null && p > 0 && mark(p) === "inner";
}

// prevNewNums maps each line of a hunk that has no new-side number to the
// new-side line just above it (new_start - 1 when the hunk opens with a
// deletion), for inSpan.
export function prevNewNums(h: DiffHunk): Map<DiffLine, number> {
  const out = new Map<DiffLine, number>();
  let cur = h.new_start - 1;
  for (const l of h.lines) {
    if (l.new_num != null) cur = l.new_num;
    else out.set(l, cur);
  }
  return out;
}

// NEW_NUM_ATTR carries a row's new-side line number in the DOM, so a range
// drag can read the line under the pointer (rangeSelect.ts). The row JSX
// below spells it out literally (a spread would cost every row a runtime
// props merge); keep the two in step.
export const NEW_NUM_ATTR = "data-new-num";

// ComposeHandler opens the composer on a new-side line. The click event rides
// along so the viewer can read its modifiers (shift-click extends a span).
export type ComposeHandler = (file: string, newNum: number, e?: MouseEvent) => void;

// SelectStartHandler starts a range drag from a line's compose trigger.
export type SelectStartHandler = (file: string, newNum: number, e: PointerEvent) => void;

export interface SplitRow {
  left: DiffLine | null; // old side (context or del)
  right: DiffLine | null; // new side (context or add)
}

// pairSplitRows aligns hunk lines for the side-by-side view: a context line
// sits on both sides; a run of del/add lines is zipped by index, padding the
// shorter side with null so deletions and additions line up row-for-row.
export function pairSplitRows(lines: DiffLine[]): SplitRow[] {
  const rows: SplitRow[] = [];
  let dels: DiffLine[] = [];
  let adds: DiffLine[] = [];
  const flush = () => {
    const n = Math.max(dels.length, adds.length);
    for (let i = 0; i < n; i++) rows.push({ left: dels[i] ?? null, right: adds[i] ?? null });
    dels = [];
    adds = [];
  };
  for (const l of lines) {
    if (l.kind === "context") {
      flush();
      rows.push({ left: l, right: l });
    } else if (l.kind === "del") {
      dels.push(l);
    } else {
      adds.push(l);
    }
  }
  flush();
  return rows;
}

function lineNum(n: number | null | undefined): string {
  return n == null ? "" : String(n);
}

// hunkHeaderText projects the @@ header onto the layout being rendered. The
// new/old projections drop one side's lines, so quoting both sides' counts
// there advertises a change the body then refuses to show — an addition-only
// hunk in "old" would head six unchanged lines with a "+12" it never renders.
function hunkHeaderText(h: DiffHunk, view?: DiffView): string {
  if (view === "new") return `@@ +${h.new_start},${h.new_lines} @@`;
  if (view === "old") return `@@ -${h.old_start},${h.old_lines} @@`;
  return `@@ -${h.old_start},${h.old_lines} +${h.new_start},${h.new_lines} @@`;
}

// hiddenLineNote names what the current projection filtered out of a hunk, so
// a body that renders as pure context reads as "filtered", not "unchanged".
// Empty for unified/split, which hide nothing.
export function hiddenLineNote(h: DiffHunk, view: DiffView): string {
  const dropped = view === "new" ? "del" : view === "old" ? "add" : null;
  if (dropped === null) return "";
  const n = h.lines.filter((l) => l.kind === dropped).length;
  if (n === 0) return "";
  const what = dropped === "del" ? "removed" : "added";
  return `${n} ${what} line${n === 1 ? "" : "s"} hidden in this layout`;
}

// NewLineGutter is the new-side line-number cell, shared by the unified and
// split renderers so the two layouts can't drift. It carries the comment
// affordances: the compose trigger (hover-revealed in app.css) and the
// focus-mode comment marker. `blank` renders the cell without a number for
// the "old" projection, which has no new-side lines to number.
//
// A row with no new-side line (a removed line) has an empty cell here, so in
// the single-column layouts the old side's affordances live in it too: given
// `oldNum` and `onComposeOld`, the trigger comments on the old line, and
// `oldMarker` badges old-side threads. A new-side affordance wins on a row
// that has both numbers.
function NewLineGutter(props: {
  newNum: number | null | undefined;
  oldNum?: number | null;
  blank?: boolean;
  file?: string;
  marker?: LineMarker;
  oldMarker?: LineMarker;
  onCompose?: ComposeHandler;
  onComposeOld?: ComposeHandler;
  onSelectStart?: SelectStartHandler;
}) {
  const composeNew = () => !!props.onCompose && props.file != null && props.newNum != null;
  const composeOld = () =>
    !composeNew() && !!props.onComposeOld && props.file != null && props.oldNum != null;
  return (
    <td class="diff-ln diff-ln-new">
      <span class="diff-ln-wrap">
        <span class="diff-ln-text">{props.blank ? "" : lineNum(props.newNum)}</span>
        <Show when={composeNew()}>
          <button
            class="diff-compose-trigger"
            data-testid={`compose-open-${props.file}-${props.newNum}`}
            title={
              props.onSelectStart
                ? "Comment on this line, or drag to select lines"
                : "Comment on this line"
            }
            onPointerDown={(e) => props.onSelectStart?.(props.file!, props.newNum!, e)}
            onClick={(e) => props.onCompose!(props.file!, props.newNum!, e)}
          >
            +
          </button>
        </Show>
        <Show when={composeOld()}>
          <OldComposeTrigger
            file={props.file!}
            oldNum={props.oldNum!}
            onCompose={props.onComposeOld!}
          />
        </Show>
        <GutterMarker
          file={props.file}
          newNum={props.newNum}
          oldNum={props.oldNum}
          marker={props.marker}
          oldMarker={props.oldMarker}
        />
      </span>
    </td>
  );
}

// OldLineGutter is the split layout's old-side line-number cell. With
// old-side affordances it carries them for the left column, as NewLineGutter
// does for the right; without, it is the plain number cell it always was.
function OldLineGutter(props: {
  line: DiffLine | null;
  file?: string;
  oldMarker?: LineMarker;
  onComposeOld?: ComposeHandler;
}) {
  const oldNum = () => props.line?.old_num;
  // Only a removed line opens an old-side comment: a context line is the same
  // line on both sides, and the right column comments on it.
  const compose = () =>
    !!props.onComposeOld && props.file != null && oldNum() != null && props.line?.kind === "del";
  return (
    <Show
      when={props.onComposeOld || props.oldMarker}
      fallback={<td class="diff-ln diff-ln-old">{lineNum(oldNum())}</td>}
    >
      <td class="diff-ln diff-ln-old diff-ln-old-split">
        <span class="diff-ln-wrap">
          <span class="diff-ln-text">{lineNum(oldNum())}</span>
          <Show when={compose()}>
            <OldComposeTrigger
              file={props.file!}
              oldNum={oldNum()!}
              onCompose={props.onComposeOld!}
            />
          </Show>
          <GutterMarker
            file={props.file}
            newNum={null}
            oldNum={oldNum()}
            oldMarker={props.oldMarker}
          />
        </span>
      </td>
    </Show>
  );
}

// OldComposeTrigger opens the composer on an old-side line. Old-side
// comments are single lines, so it has no drag.
function OldComposeTrigger(props: { file: string; oldNum: number; onCompose: ComposeHandler }) {
  return (
    <button
      class="diff-compose-trigger"
      data-testid={`compose-open-old-${props.file}-${props.oldNum}`}
      title="Comment on this line"
      onClick={(e) => props.onCompose(props.file, props.oldNum, e)}
    >
      +
    </button>
  );
}

// GutterMarker is the focus-mode badge for a line's threads: the new-side
// line's, else the old-side line's.
function GutterMarker(props: {
  file?: string;
  newNum: number | null | undefined;
  oldNum?: number | null;
  marker?: LineMarker;
  oldMarker?: LineMarker;
}) {
  const mk = () => {
    const fromNew = props.marker && props.newNum != null ? props.marker(props.newNum) : null;
    if (fromNew) return { m: fromNew, id: `${props.file}-${props.newNum}` };
    const fromOld = props.oldMarker && props.oldNum != null ? props.oldMarker(props.oldNum) : null;
    return fromOld ? { m: fromOld, id: `old-${props.file}-${props.oldNum}` } : null;
  };
  return (
    <Show when={mk()}>
      {(x) => (
        <button
          type="button"
          class="diff-comment-marker"
          classList={{ "is-expanded": x().m.expanded }}
          data-testid={`comment-marker-${x().id}`}
          aria-expanded={x().m.expanded}
          aria-label={`${x().m.count} comment${x().m.count === 1 ? "" : "s"}`}
          title={x().m.expanded ? "Hide comments" : "Show comments"}
          onClick={() => x().m.onToggle()}
        >
          <span aria-hidden="true">💬</span>
          <span class="diff-comment-marker-count">{x().m.count}</span>
        </button>
      )}
    </Show>
  );
}

// OverlayRow is the full-width row under a line that holds its threads or
// composer. `content` is read once, through Show's accessor, and never a
// second time to fill the row: the overlay builds a fresh tree on every
// call, so testing it with `when` and then calling it again inside would
// construct the thread twice per line per notification and insert only the
// second copy (a phantom that still mounts, still runs its effects, and is
// then discarded).
function OverlayRow(props: { content: () => JSX.Element | null | undefined; cols: number }) {
  return (
    <Show when={props.content()}>
      {(content) => (
        <tr class="diff-overlay-row">
          <td class="diff-overlay-cell" colspan={props.cols}>
            <div class="diff-overlay-inner">{content()}</div>
          </td>
        </tr>
      )}
    </Show>
  );
}

// UnifiedHunk renders one hunk as single-column rows. data-kind is the only
// styling hook — a downstream CSS theme colors add/del/context; the renderer
// never inlines colors (chroma deferred, spec §DiffViewer). When `onCompose`
// is supplied, each new-side line gets a compose trigger (Slice 6); the
// renderer stays decoupled from comment types via the callback.
//
// `mode` filters the rows for the new-only / old-only projections: "new" drops
// del lines, "old" drops add lines. "old" has no new-side lines, so the parent
// passes no overlay/onCompose for it (comments anchor to the new side).
function UnifiedHunk(props: {
  hunk: DiffHunk;
  overlay?: LineOverlay;
  marker?: LineMarker;
  spans?: LineSpans;
  file?: string;
  onCompose?: ComposeHandler;
  onSelectStart?: SelectStartHandler;
  mode?: InlineMode;
  // Old-side (removed line) affordances and threads, keyed by old_num. A
  // removed line's trigger and marker sit in the row's empty new-side cell.
  oldOverlay?: LineOverlay;
  oldMarker?: LineMarker;
  onComposeOld?: ComposeHandler;
}) {
  const prevNew = createMemo(() => prevNewNums(props.hunk));
  const lines = () => {
    const m = props.mode ?? "unified";
    if (m === "new") return props.hunk.lines.filter((l) => l.kind !== "del");
    if (m === "old") return props.hunk.lines.filter((l) => l.kind !== "add");
    return props.hunk.lines;
  };
  return (
    <For each={lines()}>
      {(l) => {
        const ov = () => (props.overlay && l.new_num != null ? props.overlay(l.new_num) : null);
        const ovOld = () =>
          props.oldOverlay && l.old_num != null ? props.oldOverlay(l.old_num) : null;
        return (
          <>
            <tr
              class="diff-row"
              data-kind={l.kind}
              data-new-num={l.new_num ?? undefined}
              classList={{
                "is-line-selected": inSpan(props.spans?.selected, l.new_num, () =>
                  prevNew().get(l),
                ),
                "in-thread-span": inSpan(props.spans?.thread, l.new_num, () => prevNew().get(l)),
              }}
            >
              {/* Single-side projections blank the opposite gutter so a context
                  line shows only the projected file's numbers ("new" → new
                  numbers only, "old" → old numbers only), not both. */}
              <td class="diff-ln diff-ln-old">{props.mode === "new" ? "" : lineNum(l.old_num)}</td>
              <NewLineGutter
                newNum={l.new_num}
                oldNum={l.old_num}
                blank={props.mode === "old"}
                file={props.file}
                marker={props.marker}
                oldMarker={props.oldMarker}
                onCompose={props.onCompose}
                onComposeOld={l.kind === "del" ? props.onComposeOld : undefined}
                onSelectStart={props.onSelectStart}
              />
              <td class="diff-content" data-kind={l.kind}>
                <HighlightedCode path={props.file ?? ""} content={l.content} html={l.html} />
              </td>
            </tr>
            {/* The inner wrapper (OverlayRow) pins comment threads to the
                visible pane width (position: sticky + container-query width
                in app.css) so prose wraps there and never widens the code
                table, while long code lines still scroll the table. A context
                line can carry both sides' threads: new side first. */}
            <OverlayRow content={ov} cols={3} />
            <OverlayRow content={ovOld} cols={3} />
          </>
        );
      }}
    </For>
  );
}

// SplitHunk renders one hunk as side-by-side rows. New-side affordances live
// in the right gutter and old-side ones (a removed line) in the left. The overlay
// spans all four columns rather than the new side alone: the split code columns
// are a fixed 50/50, and half a pane is too narrow for thread prose, replies,
// and the composer's action row.
function SplitHunk(props: {
  hunk: DiffHunk;
  file?: string;
  overlay?: LineOverlay;
  marker?: LineMarker;
  spans?: LineSpans;
  onCompose?: ComposeHandler;
  onSelectStart?: SelectStartHandler;
  // Old-side affordances live in the left gutter (OldLineGutter).
  oldOverlay?: LineOverlay;
  oldMarker?: LineMarker;
  onComposeOld?: ComposeHandler;
}) {
  // Pairing builds new row objects on every call, so keep the previous row for
  // any pair of the same two lines: a hunk that grew by a gap expansion then
  // re-renders only its new rows (see matchHunks).
  const rows = createMemo<SplitRow[]>((prev) => {
    const byLine = new Map<DiffLine, SplitRow>();
    for (const r of prev) byLine.set((r.right ?? r.left)!, r);
    return pairSplitRows(props.hunk.lines).map((r) => {
      const old = byLine.get((r.right ?? r.left)!);
      return old && old.left === r.left && old.right === r.right ? old : r;
    });
  }, []);
  // A pure-deletion row (no right side) sits inside a span when the new-side
  // line above it continues the span, as in the unified layout.
  const prevNew = createMemo(() => {
    const out = new Map<SplitRow, number>();
    let cur = props.hunk.new_start - 1;
    for (const r of rows()) {
      if (r.right?.new_num != null) cur = r.right.new_num;
      else out.set(r, cur);
    }
    return out;
  });
  return (
    <For each={rows()}>
      {(r) => {
        const newNum = () => r.right?.new_num;
        const ov = () => {
          const n = newNum();
          return props.overlay && n != null ? props.overlay(n) : null;
        };
        const ovOld = () => {
          const n = r.left?.old_num;
          return props.oldOverlay && n != null ? props.oldOverlay(n) : null;
        };
        return (
          <>
            <tr
              class="diff-row-split"
              data-new-num={newNum() ?? undefined}
              classList={{
                "is-line-selected": inSpan(props.spans?.selected, newNum(), () => prevNew().get(r)),
                "in-thread-span": inSpan(props.spans?.thread, newNum(), () => prevNew().get(r)),
              }}
            >
              <OldLineGutter
                line={r.left}
                file={props.file}
                oldMarker={props.oldMarker}
                onComposeOld={props.onComposeOld}
              />
              <td class="diff-side diff-side-old" data-kind={r.left ? r.left.kind : "empty"}>
                <HighlightedCode
                  path={props.file ?? ""}
                  content={r.left?.content ?? ""}
                  html={r.left?.html}
                />
              </td>
              <NewLineGutter
                newNum={newNum()}
                file={props.file}
                marker={props.marker}
                onCompose={props.onCompose}
                onSelectStart={props.onSelectStart}
              />
              <td class="diff-side diff-side-new" data-kind={r.right ? r.right.kind : "empty"}>
                <HighlightedCode
                  path={props.file ?? ""}
                  content={r.right?.content ?? ""}
                  html={r.right?.html}
                />
              </td>
            </tr>
            {/* Unlike unified, the split table never scrolls horizontally
                (table-layout: fixed + wrapping code columns), so app.css drops
                the sticky pinning here: the cell is already exactly the pane's
                width. */}
            <OverlayRow content={ov} cols={4} />
            <OverlayRow content={ovOld} cols={4} />
          </>
        );
      }}
    </For>
  );
}

// GapExpanderRow is the click-to-reveal affordance rendered in a collapsed
// gap (hidden unchanged lines). Directional steps and block expansion only
// make sense when the gap is bigger than one step (and, for steps, the
// direction has a hunk to grow from); a small gap collapses to the single
// "show all" control. Above a hunk it doubles as that hunk's @@ header
// (children), so the reveal controls sit in the gutter of the row the eye
// already stops at instead of stacking a second band on top of it.
function GapExpanderRow(props: {
  gap: DiffGap;
  cols: number;
  busy?: boolean;
  onExpand: (gap: DiffGap, kind: ExpandKind) => void;
  children?: JSX.Element;
}) {
  const size = () => props.gap.end - props.gap.start + 1;
  const stepped = () => size() > CONTEXT_STEP;
  const lines = () => `${size()} hidden line${size() === 1 ? "" : "s"}`;
  return (
    <tr
      class="diff-gap-row"
      classList={{ "diff-hunk-header": props.children !== undefined }}
      data-testid={`diff-gap-${props.gap.start}`}
    >
      <td colspan={props.cols}>
        <div class="diff-gap-inner">
          <div class="diff-gap-controls">
            <Show when={stepped() && props.gap.hunkBelow !== null}>
              <button
                type="button"
                data-testid={`gap-expand-up-${props.gap.start}`}
                aria-label={`Show ${CONTEXT_STEP} more lines above`}
                title={`Show ${CONTEXT_STEP} more lines above`}
                disabled={props.busy}
                onClick={() => props.onExpand(props.gap, "up")}
              >
                <GapGlyph d="M8 12.5V4M4.5 7.5 8 4l3.5 3.5M3.5 1.75h9" />
              </button>
            </Show>
            <Show when={stepped() && props.gap.hunkAbove !== null}>
              <button
                type="button"
                data-testid={`gap-expand-down-${props.gap.start}`}
                aria-label={`Show ${CONTEXT_STEP} more lines below`}
                title={`Show ${CONTEXT_STEP} more lines below`}
                disabled={props.busy}
                onClick={() => props.onExpand(props.gap, "down")}
              >
                <GapGlyph d="M8 3.5V12M4.5 8.5 8 12l3.5-3.5M3.5 14.25h9" />
              </button>
            </Show>
            <Show when={stepped()}>
              <button
                type="button"
                data-testid={`gap-expand-block-${props.gap.start}`}
                aria-label="Expand to the enclosing block"
                title="Expand to the enclosing block"
                disabled={props.busy}
                onClick={() => props.onExpand(props.gap, "block")}
              >
                <GapGlyph d="M5.5 2H5a1.5 1.5 0 0 0-1.5 1.5v3A1.5 1.5 0 0 1 2 8a1.5 1.5 0 0 1 1.5 1.5v3A1.5 1.5 0 0 0 5 14h.5M10.5 14h.5a1.5 1.5 0 0 0 1.5-1.5v-3A1.5 1.5 0 0 1 14 8a1.5 1.5 0 0 1-1.5-1.5v-3A1.5 1.5 0 0 0 11 2h-.5" />
              </button>
            </Show>
            <button
              type="button"
              data-testid={`gap-expand-all-${props.gap.start}`}
              aria-label={`Show all ${lines()}`}
              title={`Show all ${lines()}`}
              disabled={props.busy}
              onClick={() => props.onExpand(props.gap, "all")}
            >
              <GapGlyph d="M8 6V1.75M5.75 4 8 1.75 10.25 4M8 10v4.25M5.75 12 8 14.25 10.25 12M2.5 8h2M7 8h2M11.5 8h2" />
            </button>
          </div>
          <span class="diff-gap-header">{props.children}</span>
          <span class="diff-gap-count">{lines()}</span>
        </div>
      </td>
    </tr>
  );
}

// GapGlyph is a 16px stroke icon for the gap controls.
function GapGlyph(props: { d: string }) {
  return (
    <svg
      width="14"
      height="14"
      viewBox="0 0 16 16"
      fill="none"
      stroke="currentColor"
      stroke-width="1.5"
      stroke-linecap="round"
      stroke-linejoin="round"
      aria-hidden="true"
    >
      <path d={props.d} />
    </svg>
  );
}

// HunkHeaderLabel is a hunk's @@ header text plus, in the new/old
// projections, the note naming what the layout filtered out.
function HunkHeaderLabel(props: { hunk: DiffHunk; view: DiffView }) {
  return (
    <>
      {hunkHeaderText(props.hunk, props.view)}
      <Show when={hiddenLineNote(props.hunk, props.view)}>
        {(note) => (
          <span class="diff-hunk-hidden" data-testid="hunk-hidden-note">
            · {note()}
          </span>
        )}
      </Show>
    </>
  );
}

// FileDiffBody renders one file's header + hunks in unified or split view.
// Binary / too-large files render a stub instead of rows. When onExpandGap is
// supplied, each collapsed gap (between hunks and at the file's head/tail)
// gets a GapExpanderRow; the parent fetches the hidden lines and swaps in the
// merged diff.
// blobImageURL builds the raw blob URL an image preview loads: the same
// endpoint the blob page uses (/blob/{rev}/{path}?raw=1) pointed at a commit
// SHA, with each path segment escaped the way escapePath does server-side.
// SVG needs inline_image=1 or the endpoint serves it as text/plain (its
// sanitizer still decides; an unsafe SVG simply fails to load).
export function blobImageURL(repo: string, sha: string, path: string): string {
  const segs = path.split("/").map(encodeURIComponent).join("/");
  const inline = /\.svg$/i.test(path) ? "&inline_image=1" : "";
  return `/api/v1/repos/${repo}/blob/${encodeURIComponent(sha)}/${segs}?raw=1${inline}`;
}

// isImagePath reports whether a path's extension is one the image preview can
// load. It mirrors isRasterImagePath + isInlineSVGPath in
// ui/server/handlers_codebrowse.go and must stay in lockstep with them: the
// server flags FileDiff.image by the same set, and FileDiffBody falls back to
// the binary stub when neither side's path matches here.
export function isImagePath(path: string): boolean {
  return /\.(png|jpe?g|gif|webp|svg)$/i.test(path);
}

// ImagePreview shows an image file's old/new sides: added renders only the
// new side, deleted only the old, everything else both side by side with
// labels. The view projection applies on top: "old" shows only the old side,
// "new" only the new side, unified/split both. Each side also needs its own
// path to be an image, so a rename away from .png shows just the old side.
// The old side of a rename loads old_path at base_sha. When no side applies
// (an added file under "old", say) the panel renders nothing.
function ImagePreview(props: { repo: string; diff: FileDiff; view: DiffView }) {
  const oldPath = () => props.diff.old_path ?? props.diff.path;
  const showOld = () =>
    props.diff.status !== "added" && props.view !== "new" && isImagePath(oldPath());
  const showNew = () =>
    props.diff.status !== "deleted" && props.view !== "old" && isImagePath(props.diff.path);
  const labeled = () => showOld() && showNew();
  return (
    <Show when={showOld() || showNew()}>
      <div class="diff-image-panel" data-testid="diff-image-panel">
        <Show when={showOld()}>
          <ImageSide
            side="old"
            src={blobImageURL(props.repo, props.diff.base_sha, oldPath())}
            alt={`${oldPath()} (old)`}
            labeled={labeled()}
          />
        </Show>
        <Show when={showNew()}>
          <ImageSide
            side="new"
            src={blobImageURL(props.repo, props.diff.tip_sha, props.diff.path)}
            alt={`${props.diff.path} (new)`}
            labeled={labeled()}
          />
        </Show>
      </div>
    </Show>
  );
}

// ImageSide is one framed <img>. A load failure (a rename target that no
// longer exists at base, or an SVG the server refused to inline) swaps the
// image for a short note so the panel keeps its shape.
function ImageSide(props: { side: "old" | "new"; src: string; alt: string; labeled: boolean }) {
  const [failed, setFailed] = createSignal(false);
  return (
    <figure class="diff-image-side" data-side={props.side} data-testid={`diff-image-${props.side}`}>
      <Show when={props.labeled}>
        <figcaption class="diff-image-label">{props.side}</figcaption>
      </Show>
      <div class="diff-image-frame">
        <Show
          when={!failed()}
          fallback={<span class="diff-image-missing">image not available</span>}
        >
          <img src={props.src} alt={props.alt} loading="lazy" onError={() => setFailed(true)} />
        </Show>
      </div>
    </figure>
  );
}

// markdownPreviewURL builds the URL that renders a markdown blob the way the
// blob page's Preview tab does (/blob/{rev}/{path}?render=markdown), pointed
// at a commit SHA so relative links and images resolve at that commit.
export function markdownPreviewURL(repo: string, sha: string, path: string): string {
  const segs = path.split("/").map(encodeURIComponent).join("/");
  return `/api/v1/repos/${repo}/blob/${encodeURIComponent(sha)}/${segs}?render=markdown`;
}

// isMarkdownPath mirrors isMarkdownPath in ui/server/handlers_codebrowse.go:
// the files the blob page offers a Preview for, and the only ones the
// ?render=markdown endpoint accepts.
export function isMarkdownPath(path: string): boolean {
  return /\.(md|markdown)$/i.test(path);
}

// MarkdownPreviewLoader renders one markdown blob (path at sha) to sanitized
// HTML on the server.
export type MarkdownPreviewLoader = (sha: string, path: string) => Promise<string>;

// MarkdownPreview shows a markdown file rendered, in the blob page's article
// treatment. It reloads whenever the file version changes; a failed render
// shows a short note instead.
function MarkdownPreview(props: { sha: string; path: string; load: MarkdownPreviewLoader }) {
  const [state, setState] = createSignal<{ html?: string; failed?: boolean }>({});
  createEffect(
    on(
      () => [props.sha, props.path] as const,
      ([sha, path]) => {
        let live = true;
        onCleanup(() => (live = false));
        setState({});
        props.load(sha, path).then(
          (html) => live && setState({ html }),
          () => live && setState({ failed: true }),
        );
      },
    ),
  );
  return (
    <div class="diff-md-preview" data-testid="diff-md-preview">
      <Switch fallback={<p class="diff-md-note">Rendering...</p>}>
        <Match when={state().failed}>
          <p class="diff-md-note" role="alert">
            Preview not available
          </p>
        </Match>
        <Match when={state().html !== undefined}>
          {/* hx-boost="false" and hx-disable: rendered markdown can link
              anywhere, including raw blob URLs that must not load as a
              boosted page swap (see userContentAttrs in ui/views). */}
          <article
            class="c__rp-md mx-auto w-[min(100%,110ch)] px-[34px] pt-7 pb-12 font-sans text-sm leading-[1.65] text-console-ink-80 max-console:px-4 max-console:pt-5"
            hx-boost="false"
            hx-disable=""
            innerHTML={state().html}
          />
        </Match>
      </Switch>
    </div>
  );
}

// PreviewToggle is a Markdown or SVG file's Diff / Preview switch in its
// header, drawn like the blob page's Preview / Source switch.
function PreviewToggle(props: {
  preview: boolean;
  label: string;
  onChange: (preview: boolean) => void;
}) {
  const tab = (preview: boolean, label: string) => (
    <button
      type="button"
      class="c__blob-tab"
      classList={{ "c__blob-tab--active": props.preview === preview }}
      data-testid={preview ? "diff-md-preview-tab" : "diff-md-diff-tab"}
      aria-pressed={props.preview === preview}
      onClick={() => props.onChange(preview)}
    >
      {label}
    </button>
  );
  return (
    <div
      class="diff-md-toggle inline-flex items-center gap-0.5 rounded-lg border border-console-line bg-console-bg-1 p-0.5"
      role="group"
      aria-label={props.label}
    >
      {tab(false, "Diff")}
      {tab(true, "Preview")}
    </div>
  );
}

export function FileDiffBody(props: {
  diff: FileDiff;
  view: DiffView;
  repo?: string; // "ns/name"; enables the image preview for image: true files
  summary?: DiffFileSummary;
  collapsed?: boolean;
  overlay?: LineOverlay;
  marker?: LineMarker;
  spans?: LineSpans;
  oldOverlay?: LineOverlay;
  oldMarker?: LineMarker;
  onComposeOld?: ComposeHandler;
  onToggleCollapsed?: () => void;
  onCompose?: ComposeHandler;
  onSelectStart?: SelectStartHandler;
  onExpandGap?: (gap: DiffGap, kind: ExpandKind) => void;
  expandBusy?: boolean;
  // loadPreview enables the Diff / Preview switch on markdown files, and
  // onPreviewChange on SVG files; preview and onPreviewChange carry its
  // state, which the caller owns so it outlives a refetched diff.
  loadPreview?: MarkdownPreviewLoader;
  preview?: boolean;
  onPreviewChange?: (preview: boolean) => void;
  // head goes under the header of an open file (its findings outside the
  // diff).
  head?: JSX.Element | null;
}) {
  const cols = () => (props.view === "split" ? 4 : 3);
  // A markdown file previews its new version; a deleted one, the version it
  // had before.
  const previewSource = () =>
    props.diff.status === "deleted"
      ? { sha: props.diff.base_sha, path: props.diff.old_path ?? props.diff.path }
      : { sha: props.diff.tip_sha, path: props.diff.path };
  // "old" projects the deletion side only, so it carries no new-side overlay,
  // marker, or compose affordance; "new" likewise drops the old side's.
  const isOld = () => props.view === "old";
  const isNew = () => props.view === "new";
  const renderable = () => !props.diff.binary && !props.diff.too_large && props.diff.hunks;
  // Image files get a preview panel; for a raster image it replaces the
  // binary stub, for an SVG it sits above the text hunks (or takes the
  // switch's Preview side, see svgSwitch). The extension check
  // guards against the server's image set outgrowing isImagePath: a file the
  // client cannot preview keeps the binary stub instead of a blank body.
  const imagePanel = () =>
    Boolean(
      props.diff.image &&
      props.repo &&
      (isImagePath(props.diff.path) || isImagePath(props.diff.old_path ?? props.diff.path)),
    );
  const markdownSwitch = () =>
    Boolean(
      props.loadPreview &&
      !props.diff.binary &&
      previewSource().sha &&
      isMarkdownPath(previewSource().path),
    );
  // An SVG is text, so it has both a rendered image and a markup diff: the
  // switch shows one or the other. Without a caller holding the switch's
  // state, it shows both.
  const svgSwitch = () => imagePanel() && !props.diff.binary && Boolean(props.onPreviewChange);
  const previewable = () => markdownSwitch() || svgSwitch();
  const previewing = () => previewable() && props.preview === true;
  // Gaps recompute whenever the parent swaps in a merged diff, so expanders
  // shrink/disappear as their lines are revealed.
  const gaps = createMemo(() => (props.onExpandGap ? computeGaps(props.diff) : []));
  // Each rendered hunk is keyed by a stable token rather than the hunk object:
  // a gap expansion hands back new hunk objects for the hunks it grew or
  // merged, and a reference-keyed <For> would rebuild every row of them
  // (thousands, beside a large hunk) to add a few revealed lines. matchHunks
  // carries each token over to the hunk that kept its rows.
  const hunkRows = createMemo<{ keys: object[]; byKey: Map<object, DiffHunk> }>(
    (prev) => {
      const next = props.diff.hunks ?? [];
      const reuse = matchHunks(
        prev.keys.map((k) => prev.byKey.get(k)!),
        next,
      );
      const keys = next.map((_, i) => {
        const j = reuse[i];
        return j != null ? prev.keys[j] : {};
      });
      return { keys, byKey: new Map(keys.map((k, i) => [k, next[i]])) };
    },
    { keys: [], byKey: new Map() },
  );
  const gapBeforeHunk = (i: number) => gaps().find((g) => g.hunkBelow === i);
  const bottomGap = () => gaps().find((g) => g.hunkBelow === null);
  const header = () => (
    <button
      type="button"
      class="diff-file-header"
      data-testid="diff-file-header"
      aria-expanded={props.collapsed ? "false" : "true"}
      onClick={() => props.onToggleCollapsed?.()}
    >
      <span class="diff-file-caret" aria-hidden="true">
        {props.collapsed ? "+" : "-"}
      </span>
      <DiffPath
        path={props.diff.path}
        oldPath={props.diff.status === "renamed" ? props.diff.old_path : undefined}
      />
      <span class="diff-status">{props.diff.status}</span>
      <FileHeaderSummary summary={props.summary} />
    </button>
  );
  return (
    <div
      class="diff-file"
      data-path={props.diff.path}
      data-status={props.diff.status}
      data-collapsed={props.collapsed ? "true" : "false"}
    >
      <Show when={previewable() && !props.collapsed} fallback={header()}>
        <div class="diff-file-headrow">
          {header()}
          <PreviewToggle
            preview={previewing()}
            label={svgSwitch() ? "SVG view" : "Markdown view"}
            onChange={(on) => props.onPreviewChange?.(on)}
          />
        </div>
      </Show>
      {/* The body scrolls sideways on its own, so the card is no scroll
          container and the header above can stick to the review pane. */}
      <Show when={!props.collapsed && props.head}>{(h) => h()}</Show>
      <div class="diff-file-body">
        <Show when={!props.collapsed && previewing() && markdownSwitch()}>
          <MarkdownPreview
            sha={previewSource().sha}
            path={previewSource().path}
            load={props.loadPreview!}
          />
        </Show>
        <Show when={!props.collapsed && previewing() && svgSwitch()}>
          <ImagePreview repo={props.repo!} diff={props.diff} view={props.view} />
        </Show>
        <Show when={!props.collapsed && !previewing()}>
          <Show when={imagePanel() && !svgSwitch()}>
            <ImagePreview repo={props.repo!} diff={props.diff} view={props.view} />
          </Show>
          <Show when={props.diff.binary && !imagePanel()}>
            <div class="diff-binary" data-testid="diff-binary">
              Binary file not shown
            </div>
          </Show>
          <Show when={props.diff.too_large}>
            <div class="diff-too-large" data-testid="diff-too-large">
              Diff too large to display
            </div>
          </Show>
          <Show when={renderable()}>
            <table class={`diff-table diff-${props.view}`}>
              {/* Split view uses table-layout: fixed so the two code columns
                stay an even 50/50 regardless of content; the colgroup pins
                the gutter widths, since fixed layout would otherwise size
                columns from the first row (a colspan hunk header). */}
              <Show when={props.view === "split"}>
                <colgroup>
                  <col class="diff-col-ln-old" />
                  <col />
                  <col class="diff-col-ln-new" />
                  <col />
                </colgroup>
              </Show>
              <tbody>
                <For each={hunkRows().keys}>
                  {(key, i) => {
                    const h = () => hunkRows().byKey.get(key)!;
                    return (
                      <>
                        <Show
                          when={gapBeforeHunk(i())}
                          fallback={
                            <tr class="diff-hunk-header">
                              <td colspan={cols()}>
                                <HunkHeaderLabel hunk={h()} view={props.view} />
                              </td>
                            </tr>
                          }
                        >
                          {(g) => (
                            <GapExpanderRow
                              gap={g()}
                              cols={cols()}
                              busy={props.expandBusy}
                              onExpand={props.onExpandGap!}
                            >
                              <HunkHeaderLabel hunk={h()} view={props.view} />
                            </GapExpanderRow>
                          )}
                        </Show>
                        <Show
                          when={props.view === "split"}
                          fallback={
                            <UnifiedHunk
                              hunk={h()}
                              mode={inlineMode(props.view)}
                              overlay={isOld() ? undefined : props.overlay}
                              marker={isOld() ? undefined : props.marker}
                              spans={isOld() ? undefined : props.spans}
                              file={props.diff.path}
                              onCompose={isOld() ? undefined : props.onCompose}
                              onSelectStart={isOld() ? undefined : props.onSelectStart}
                              oldOverlay={isNew() ? undefined : props.oldOverlay}
                              oldMarker={isNew() ? undefined : props.oldMarker}
                              onComposeOld={isNew() ? undefined : props.onComposeOld}
                            />
                          }
                        >
                          <SplitHunk
                            hunk={h()}
                            file={props.diff.path}
                            overlay={props.overlay}
                            marker={props.marker}
                            spans={props.spans}
                            onCompose={props.onCompose}
                            onSelectStart={props.onSelectStart}
                            oldOverlay={props.oldOverlay}
                            oldMarker={props.oldMarker}
                            onComposeOld={props.onComposeOld}
                          />
                        </Show>
                      </>
                    );
                  }}
                </For>
                <Show when={bottomGap()}>
                  {(g) => (
                    <GapExpanderRow
                      gap={g()}
                      cols={cols()}
                      busy={props.expandBusy}
                      onExpand={props.onExpandGap!}
                    />
                  )}
                </Show>
              </tbody>
            </table>
          </Show>
        </Show>
      </div>
    </div>
  );
}

// LineCounts is a file header's "+a ~m -r", with zero parts left out like the
// review page's size line (a new file reads "+40"). Renders nothing when no
// line changed.
// NAME_TAIL is how much of a long file name stays in view when it
// truncates: about an extension and the word before it. The server-side
// file list splits names the same way (NameParts in ui/components).
const NAME_TAIL = 12;

// nameParts splits a long name into the head that may truncate and the
// tail that stays in view; a short name is all head. It counts code
// points, so a split never lands inside a character.
export function nameParts(name: string): { head: string; tail: string } {
  const chars = Array.from(name);
  if (chars.length <= 2 * NAME_TAIL) return { head: name, tail: "" };
  return {
    head: chars.slice(0, -NAME_TAIL).join(""),
    tail: chars.slice(-NAME_TAIL).join(""),
  };
}

// DiffPath is a file header's path: its folders, clipped from the left so
// the nearest stay in view, then its name, which truncates last and in the
// middle so its extension stays visible. A rename shows old → new, each
// side split the same way. The full path is the tooltip; the text reads
// as the plain path.
export function DiffPath(props: { path: string; oldPath?: string | null }) {
  const title = () => (props.oldPath ? `${props.oldPath} → ${props.path}` : props.path);
  return (
    <span class="diff-path" title={title()}>
      <Show when={props.oldPath}>
        <PathParts path={props.oldPath!} old />
        <span class="diff-path-arrow"> → </span>
      </Show>
      <PathParts path={props.path} />
    </span>
  );
}

function PathParts(props: { path: string; old?: boolean }) {
  const cut = () => props.path.lastIndexOf("/") + 1;
  const name = () => nameParts(props.path.slice(cut()));
  return (
    <span class="diff-path-part" classList={{ "diff-path-old": !!props.old }}>
      <Show when={cut() > 0}>
        <span class="diff-path-dir">
          <span dir="ltr">{props.path.slice(0, cut())}</span>
        </span>
      </Show>
      <span class="diff-path-name">
        <span class="diff-path-head">{name().head}</span>
        <Show when={name().tail}>
          <span class="diff-path-tail">{name().tail}</span>
        </Show>
      </span>
    </span>
  );
}

export function LineCounts(props: { added?: number; modified?: number; removed?: number }) {
  const added = () => props.added ?? 0;
  const modified = () => props.modified ?? 0;
  const removed = () => props.removed ?? 0;
  return (
    <Show when={added() + modified() + removed() > 0}>
      <span class="diff-line-summary" aria-label="Changed lines">
        <Show when={added() > 0}>
          <span class="diff-line-add">+{added()}</span>
        </Show>
        <Show when={modified() > 0}>
          <span class="diff-line-mod">~{modified()}</span>
        </Show>
        <Show when={removed() > 0}>
          <span class="diff-line-del">-{removed()}</span>
        </Show>
      </span>
    </Show>
  );
}

function FileHeaderSummary(props: { summary?: DiffFileSummary }) {
  const summary = () => props.summary;
  const changed = () =>
    (summary()?.added_lines ?? 0) +
    (summary()?.modified_lines ?? 0) +
    (summary()?.removed_lines ?? 0);
  return (
    <>
      <Show when={summary()}>
        <LineCounts
          added={summary()?.added_lines}
          modified={summary()?.modified_lines}
          removed={summary()?.removed_lines}
        />
      </Show>
      <Show when={summary()?.auto_collapse_reason}>
        <span class="diff-auto-reason">{summary()?.auto_collapse_reason}</span>
      </Show>
      <Show when={changed() === 0 && summary()?.binary}>
        <span class="diff-auto-reason">binary</span>
      </Show>
    </>
  );
}
