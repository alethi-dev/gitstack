import {
  batch,
  createMemo,
  createSignal,
  createUniqueId,
  For,
  Index,
  onCleanup,
  onMount,
  Show,
  type JSX,
} from "solid-js";
import {
  buildModel,
  clampEnd,
  contributions,
  dateAt,
  dayDetail,
  dayTags,
  fmtLong,
  headline,
  headlineTail,
  inPattern,
  maxEndWeek,
  minEndWeek,
  patternCounts,
  rangeText,
  streakSummary,
  bestDay,
  windowAt,
  windowTotal,
  yearStats,
  bestDayText,
  DAY_NAMES,
  WINDOW_WEEKS,
  MONTHS,
  PATTERN_KINDS,
  noun,
  thousands,
  type ContributionChartProps,
  type Mode,
  type Model,
  type PatternKind,
} from "./model";
import { hintSeen, markHintSeen, rememberCollapsed } from "./prefs";
import {
  CELL,
  GRID_H,
  GRID_W,
  LABEL_MAX_X,
  LANE_BOT,
  LANE_TOP,
  PIN_H,
  STEP,
  TOP,
  cellPaths,
  deckBox,
  deckCards,
  layoutLabels,
  type CellPath,
  type Deck,
  type CellShape,
  type Label,
  type LabelKind,
} from "./layout";

// ContributionChart: a year of daily contributions as a 53x7 grid, with a
// draggable window over the whole history, labels for the notable days in
// view, the owner's current streak in the header bar (with a glow that
// grows with it), and the recurring patterns beside the chart. The data
// model lives in model.ts and the label layout in layout.ts; this file
// only renders and wires interaction. Styles: ui/styles/contrib.css.
//
// Two modes count different things: Activity (pushes, lands, approvals)
// and Commits. The headline's noun switches them; everything the grid,
// strip, stats and patterns draw comes from the mode's own model, built
// the first time the mode shows.
//
// Performance: the cells for the whole history render once, colored by
// class; moving the window only translates their group. Dimming is one
// attribute on the grid matched by CSS, and the spotlight draws copies of
// the spotlit cells on top (without the dimmable cc-c class), so hovering
// and pinning touch a handful of nodes. Dragging updates at most once per
// animation frame.

// Left gutter for the Mon/Wed/Fri labels.
const GUTTER = 38;
// The timeline strip, and the rule above it, run from the first week
// column's left edge to the last one's right edge.
const STRIP_W = GRID_W - (STEP - CELL);
const STRIP_H = 54;
// Bars sit on this line; the year labels go under it.
const BAR_BASE = 36;
const BAR_MAX = 32;
// The row the strip sits in: the gap above, rule, padding, and the strip.
const STRIP_ROW_H = 10 + 1 + 10 + STRIP_H;
const STAGE_W = GUTTER + GRID_W;
const STAGE_H = GRID_H + STRIP_ROW_H;
// Below this fit, the chart keeps its size and scrolls sideways instead.
const MIN_SCALE = 0.75;
// At this card width and wider the patterns sit beside the chart, and the
// stage fits a fixed FIT_H height (its scale capped to match), so the card
// is one height on every page that shows it.
const WIDE = 1060;
const FIT_H = 250;
const TIP_W = 250;
// The open/close morph: the longest of its staggered transitions (see
// contrib.css), after which the full grid takes over from the mini one.
const MORPH_MS = 430;

const ICON: Record<LabelKind, string> = {
  best: "M12 3l2.6 5.6 6.1.7-4.5 4.2 1.2 6L12 16.6 6.6 19.5l1.2-6L3.3 9.3l6.1-.7z",
  streak: "M3 9h4v6H3z M10 9h4v6h-4z M17 9h4v6h-4z",
  back: "M9 14l-5-5 5-5 M4 9h10a6 6 0 0 1 0 12h-3",
  join: "M12 3v18 M5 10l7-7 7 7",
};

const PATTERN_ICON: Record<PatternKind, string> = {
  gold: ICON.best,
  streak: ICON.streak,
  fullweek: "M4 5h16v15H4z M4 9h16 M7.5 14h9",
  weekend:
    "M12 8.5a3.5 3.5 0 1 0 0.01 0z M12 2.5v2 M12 19.5v2 M2.5 12h2 M19.5 12h2 M5.3 5.3l1.4 1.4 M17.3 17.3l1.4 1.4 M5.3 18.7l1.4-1.4 M17.3 6.7l1.4-1.4",
  deep: "M12 3l9 4.5-9 4.5-9-4.5z M3 12l9 4.5 9-4.5 M3 16.5l9 4.5 9-4.5",
  comeback: ICON.back,
};

// The swap icon beside the headline's noun.
const SWAP_ICON = "M7 4v16 M3 8l4-4 4 4 M17 20V4 M13 16l4 4 4-4";
// The mode switch's cell re-tint: the old colors wipe away left to right.
const WAVE_MS = 420;
// The one-time hint under the noun: when it shows after mount, and for how
// long.
const HINT_DELAY = 900;
const HINT_MS = 8000;

// Each pattern's name and rule. The rule reads after "Name: " in the chart
// header while the pattern is previewed or pinned.
function patternCopy(self: boolean, mode: Mode): Record<PatternKind, [string, string]> {
  return {
    gold: [
      "Gold days",
      `busier than 95% of ${self ? "your" : "their"} active days in the year before, ${mode === "commits" ? "6+ commits" : "10+ contributions"}`,
    ],
    streak: ["Streaks", "5+ weekdays in a row"],
    fullweek: ["Full weeks", "active Monday through Friday"],
    weekend: ["Weekends", "active on Saturday or Sunday"],
    deep: ["Deep stacks", "a stack of 6+ reviews"],
    comeback: ["Comebacks", "back after 2+ weeks off"],
  };
}

function Icon(props: { d: string; size: number; class?: string }) {
  return (
    <svg
      class={props.class}
      aria-hidden="true"
      width={props.size}
      height={props.size}
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      stroke-linecap="round"
      stroke-linejoin="round"
    >
      <path d={props.d} />
    </svg>
  );
}

// cellClass colors one day: future days are outlined, days before joining
// are dim, gold days are gold, the rest take their level.
function cellClass(m: Model, i: number): string {
  if (i > m.today) return "cc-fut";
  if (i < m.from) return "cc-pre";
  return m.gold[i] ? "cc-gold" : `cc-l${m.levels[i]}`;
}

// litClass colors a lit copy of day i for a label: its own color, or the
// break style for the quiet days a comeback label covers.
function litClass(m: Model, i: number, kind: LabelKind): string {
  if (kind === "back" && m.breakDay[i]) return "cc-break";
  return cellClass(m, i);
}

// A day's cell in grid coordinates (a future day's outline is inset half a
// pixel, since a stroke straddles its edge).
function cellAt(m: Model, i: number, x: number, cls = cellClass(m, i)): CellShape {
  const y = (((i % 7) + 7) % 7) * STEP;
  return cls === "cc-fut" ? { cls, x: x + 0.5, y: y + 0.5, s: CELL - 1 } : { cls, x, y, s: CELL };
}

interface Spot {
  s: number;
  e: number;
  kind: LabelKind;
}

// width is the island's width at mount (index.ts reads it off the server
// skeleton), so the first render is sized without a layout read.
export type ChartProps = ContributionChartProps & { collapsed?: boolean; width?: number };

// View is everything one mode draws that does not move with the window,
// built once per mode.
interface View {
  m: Model;
  minEnd: number;
  // A year or less of history fits one window: the strip still shows, and
  // the window covers all of it.
  canDrag: boolean;
  // The first week the grid and the strip cover: the mode's history,
  // padded on the left to a whole window.
  weekFrom: number;
  basePaths: CellPath[];
  futurePaths: CellPath[];
  monthMarks: { w: number; label: string; jan: boolean }[];
  // The strip's week pitch, its first week's x, a bar's width, and the
  // tallest week.
  pw: number;
  stripX0: number;
  barW: number;
  wmax: number;
  allBars: string;
  years: { x: number; t: string }[];
  miniCols: CellPath[][];
  liveTotal: number;
  stats: ReturnType<typeof yearStats>;
  copy: Record<PatternKind, [string, string]>;
}

export function ContributionChart(props: { data: ChartProps }) {
  const data = props.data;
  const self = data.self;
  const models: Partial<Record<Mode, Model>> = {};
  const modelFor = (k: Mode) => (models[k] ??= buildModel(data, k));
  const viewsBy: Partial<Record<Mode, View>> = {};
  const viewFor = (k: Mode) => (viewsBy[k] ??= makeView(modelFor(k), self));
  const [mode, setMode] = createSignal<Mode>(data.mode === "commits" ? "commits" : "activity");
  const v = createMemo(() => viewFor(mode()));
  const m = () => v().m;
  // Both modes share their days, so the live window ends at the same week.
  const maxEnd = maxEndWeek(modelFor(mode()));

  const [endWeek, setEndWeek] = createSignal(maxEnd);
  const [hover, setHover] = createSignal<number | null>(null);
  const [spot, setSpot] = createSignal<Spot | null>(null, {
    equals: (a, b) => a?.s === b?.s && a?.e === b?.e && a?.kind === b?.kind,
  });
  const [openDeck, setOpenDeck] = createSignal<number | null>(null);
  const [focus, setFocus] = createSignal<PatternKind | null>(null);
  const [pinned, setPinned] = createSignal<PatternKind | null>(null);
  const [dragging, setDragging] = createSignal(false);

  const win = createMemo(() => windowAt(m(), endWeek()));
  const ws = () => win().ws;
  const labels = createMemo(() => layoutLabels(m(), win()));
  const best = createMemo(() => bestDay(m(), win()));
  const counts = createMemo(() => patternCounts(m(), win()));
  const dim = () => (spot() ? "spot" : (focus() ?? pinned() ?? undefined));

  // setEnd moves the window, dropping the hover, spotlight and open deck,
  // which all belong to the old window.
  const setEnd = (w: number) => {
    const ne = clampEnd(m(), w);
    if (ne !== endWeek()) {
      batch(() => {
        setEndWeek(ne);
        setHover(null);
        setOpenDeck(null);
        setSpot(null);
      });
    }
    return ne;
  };

  // --- fit: scale the stage down to its card, or scroll it on phones ---
  let fitEl!: HTMLDivElement;
  let cardEl!: HTMLElement;
  // fitFor is the stage's fit for a card width and the fit box's width:
  // its scale, whether it scrolls instead, and whether the patterns sit
  // beside the chart.
  const fitFor = (card: number, avail: number) => {
    const isWide = card >= WIDE;
    const s = avail / STAGE_W;
    const scroll = s < MIN_SCALE;
    return { isWide, scroll, scale: scroll ? 1 : Math.min(1, s, isWide ? FIT_H / STAGE_H : 1) };
  };
  // The first render sizes itself from the mount width: the fit box is the
  // card less its border, the patterns column beside a wide chart and the
  // chart's side padding (14px under 600px).
  const w0 = data.width ?? 0;
  const f0 = fitFor(w0, w0 - 2 - (w0 >= WIDE ? 307 : 0) - (w0 < 600 ? 28 : 40));
  const [scale, setScale] = createSignal(w0 > 0 ? f0.scale : 1);
  const [scrolls, setScrolls] = createSignal(w0 > 0 && f0.scroll);
  const [wide, setWide] = createSignal(w0 > 0 && f0.isWide);
  // Show today, at the right end, first: once the scroll class is on.
  const scrollToToday = () =>
    requestAnimationFrame(() => {
      fitEl.scrollLeft = fitEl.scrollWidth;
      place();
    });
  onMount(() => {
    const measure = () => {
      const avail = fitEl.clientWidth;
      if (!avail) return;
      const f = fitFor(cardEl.offsetWidth, avail);
      batch(() => {
        setWide(f.isWide);
        setScale(f.scale);
        if (f.scroll && !scrolls()) {
          setScrolls(true);
          scrollToToday();
        } else if (!f.scroll) setScrolls(false);
      });
      if (!morph()) place();
    };
    if (scrolls()) scrollToToday();
    // The observer reports the first size after the browser's own layout,
    // so mounting forces none; without one, measure now.
    if (typeof ResizeObserver === "function") {
      const ro = new ResizeObserver(measure);
      ro.observe(fitEl);
      ro.observe(cardEl);
      onCleanup(() => ro.disconnect());
    } else measure();
  });

  // --- grid ---
  // The mode's cells are drawn once (makeView); lit days are drawn again on
  // top, the same way, so lighting a pattern touches a few nodes and fades
  // one group.
  const litPaths = createMemo(() => {
    const mm = m();
    const s = spot();
    const k = focus() ?? pinned();
    const out: CellShape[] = [];
    const add = (i: number, cls: string) => out.push(cellAt(mm, i, Math.floor(i / 7) * STEP, cls));
    if (s) {
      for (let i = Math.max(s.s, mm.from); i <= Math.min(s.e, mm.today); i++) {
        add(i, litClass(mm, i, s.kind));
      }
    } else if (k) {
      // The Comebacks pattern shows each break along with the return.
      const w = win();
      for (let i = Math.max(w.lo, mm.from); i <= w.hi; i++) {
        if (inPattern(mm, k, i)) add(i, cellClass(mm, i));
        else if (k === "comeback" && mm.breakDay[i]) add(i, "cc-break");
      }
    }
    return cellPaths(out);
  });

  const months = createMemo(() =>
    v()
      .monthMarks // 10px mono runs 6px a character; drop a label that would overhang.
      .filter((mo) => mo.w >= ws() && (mo.w - ws()) * STEP + mo.label.length * 6 <= GRID_W)
      .map((mo) => ({ x: (mo.w - ws()) * STEP, label: mo.label, jan: mo.jan })),
  );

  let cellsEl!: SVGSVGElement;
  const onGridMove = (e: MouseEvent) => {
    const r = cellsEl.getBoundingClientRect();
    const sc = r.width / GRID_W || 1;
    const x = (e.clientX - r.left) / sc;
    const y = (e.clientY - r.top) / sc;
    const col = Math.floor(x / STEP);
    const row = Math.floor(y / STEP);
    if (col < 0 || col >= WINDOW_WEEKS || row < 0 || row > 6) {
      setHover(null);
      return;
    }
    // Between cells: keep the last one.
    if (x - col * STEP > CELL || y - row * STEP > CELL) return;
    const i = (ws() + col) * 7 + row;
    setHover(i >= m().from && i <= m().today ? i : null);
  };

  const spotOn = (l: Label) => setSpot({ s: l.s, e: l.e, kind: l.kind });
  const spotOff = () => setSpot(null);
  const spanLit = (l: Label) => {
    const s = spot();
    return !s || (s.s === l.s && s.e === l.e);
  };

  const tip = createMemo(() => {
    const h = hover();
    if (h === null || spot()) return null;
    const mm = m();
    const n = mm.vals[h];
    const col = Math.floor(h / 7) - ws();
    return {
      title: n === 0 ? `No ${noun(mm.mode, 2)}` : contributions(n, mm.mode),
      gold: mm.gold[h] === 1,
      date: fmtLong(dateAt(mm, h)),
      detail: dayDetail(mm.days[h], n, mm.mode),
      tags: dayTags(mm, h, best(), self),
      x: Math.max(0, Math.min(LABEL_MAX_X - TIP_W, col * STEP + CELL / 2 - TIP_W / 2)),
      y: TOP + (h % 7) * STEP - 8,
    };
  });

  // --- timeline strip ---
  const inBars = createMemo(() => bars(v(), ws(), endWeek()));
  const pw = () => v().pw;
  const stripX0 = () => v().stripX0;

  let drag: { x0: number; end0: number; sc: number } | null = null;
  let pendingEnd = 0;
  let frame = 0;
  let stripEl!: HTMLDivElement;
  let brushEl!: HTMLDivElement;
  const weekAt = (e: PointerEvent) => {
    const r = stripEl.getBoundingClientRect();
    const sc = r.width / STRIP_W || 1;
    return { w: Math.floor(((e.clientX - r.left) / sc - stripX0()) / pw()), sc };
  };
  const onStripDown = (e: PointerEvent) => {
    if (e.button > 0 || !v().canDrag) return;
    const at = weekAt(e);
    let end0 = endWeek();
    // Outside the window: jump it there, centered, then drag from there.
    if (at.w < ws() || at.w > endWeek()) end0 = setEnd(at.w + Math.floor(WINDOW_WEEKS / 2));
    drag = { x0: e.clientX, end0, sc: at.sc };
    stripEl.setPointerCapture?.(e.pointerId);
    setDragging(true);
  };
  const onStripMove = (e: PointerEvent) => {
    if (!drag) return;
    pendingEnd = drag.end0 + Math.round((e.clientX - drag.x0) / drag.sc / pw());
    if (frame) return;
    frame = requestAnimationFrame(() => {
      frame = 0;
      setEnd(pendingEnd);
    });
  };
  const onStripUp = () => {
    if (!drag) return;
    drag = null;
    setDragging(false);
  };
  onCleanup(() => frame && cancelAnimationFrame(frame));
  const onBrushKey = (e: KeyboardEvent) => {
    const step = (
      { ArrowLeft: -1, ArrowRight: 1, PageUp: -4, PageDown: 4 } as Record<string, number>
    )[e.key];
    let to: number | null = null;
    if (step) to = endWeek() + step;
    else if (e.key === "Home") to = v().minEnd;
    else if (e.key === "End") to = maxEnd;
    if (to === null) return;
    e.preventDefault();
    setEnd(to);
  };

  const copy = () => v().copy;
  const uid = createUniqueId();
  const ruleId = `cc-rule-${uid}`;
  const bodyId = `cc-body-${uid}`;
  const shown = () => focus() ?? pinned();
  // The streak, its glow and the header's streak follow Activity in both
  // modes.
  const streak = streakSummary(modelFor("activity"), self);

  // --- collapse ---
  // Collapsed, the island is its header bar: the year's total and the
  // current streak. The choice persists in a cookie the server reads; the server
  // starts a viewer who never chose collapsed (props.collapsed).
  const [collapsed, setCollapsed] = createSignal(data.collapsed === true);
  // While the body animates it clips; open, it lets tooltips and the deck
  // overflow.
  const [clipping, setClipping] = createSignal(data.collapsed === true);

  // Collapsed, the live year shows as a mini copy of the grid: the same
  // cells, column by column, scaled into a slot in the header bar. Opening
  // or closing moves each column (one transform each, staggered) between
  // its mini place and its place in the full grid, which waits hidden
  // until the columns land; the rest of the chart fades around them.
  const liveWs = maxEnd - (WINDOW_WEEKS - 1);
  const stats = () => v().stats;
  // Month names under the mini grid, placed as a share of its width.
  const miniMonths: { at: string; label: string; jan: boolean }[] = [];
  for (let c = 0; c < WINDOW_WEEKS - 1; c++) {
    for (let d = 0; d < 7; d++) {
      const cd = dateAt(m(), (liveWs + c) * 7 + d);
      if (cd.d === 1) {
        miniMonths.push({
          at: `${((100 * c * STEP) / STRIP_W).toFixed(3)}%`,
          label: MONTHS[cd.m],
          jan: cd.m === 0,
        });
      }
    }
  }
  let slotEl!: HTMLDivElement;
  // Where the grid's top-left sits in the card and its scale, collapsed
  // (mini) and open (full, with the fit's visible x range for phones,
  // where the stage scrolls).
  const [mini, setMini] = createSignal<{ x: number; y: number; k: number } | null>(null);
  const [full, setFull] = createSignal<{
    x: number;
    y: number;
    k: number;
    lo: number;
    hi: number;
  } | null>(null);
  const [morph, setMorph] = createSignal<"open" | "close" | null>(null);
  const place = () => {
    const card = cardEl.getBoundingClientRect();
    const ox = card.left + cardEl.clientLeft;
    const oy = card.top + cardEl.clientTop;
    const sl = slotEl.getBoundingClientRect();
    if (sl.width) setMini({ x: sl.left - ox, y: sl.top - oy, k: sl.width / STRIP_W });
    const g = cellsEl.getBoundingClientRect();
    const f = fitEl.getBoundingClientRect();
    if (g.width) {
      setFull({
        x: g.left - ox,
        y: g.top - oy,
        k: g.width / GRID_W,
        lo: f.left - ox,
        hi: f.right - ox,
      });
    }
  };
  const colStyle = (c: number): JSX.CSSProperties => {
    const p = collapsed() ? mini() : full();
    if (!p) return {};
    const x = p.x + c * STEP * p.k;
    const f = full();
    // Open on a phone, columns scrolled out of view fade instead.
    const off = !collapsed() && f !== null && (x < f.lo - 1 || x + CELL * p.k > f.hi + 1);
    const dir = morph();
    return {
      "--c": c,
      transform: `translate(${x.toFixed(2)}px, ${p.y.toFixed(2)}px) scale(${p.k.toFixed(4)})`,
      opacity: off ? 0 : 1,
      "transition-delay":
        dir === "open" ? `${c * 1.5}ms` : dir === "close" ? `${40 + (52 - c) * 1.2}ms` : undefined,
    };
  };

  let clipTimer = 0;
  let morphTimer = 0;
  const toggle = () => {
    const next = !collapsed();
    setHint(null);
    batch(() => {
      if (next) {
        // Collapsed always shows the live year, unlit.
        setEnd(maxEnd);
        setHover(null);
        setSpot(null);
        setOpenDeck(null);
        setFocus(null);
        setPinned(null);
      }
      setClipping(true);
    });
    place();
    const animate = !window.matchMedia?.("(prefers-reduced-motion: reduce)").matches;
    // One style change: the morph class brings the columns' transitions,
    // and transitions follow the after-change style, so every column
    // starts from where it is. (Forcing a style flush in between cost a
    // frame on close.)
    batch(() => {
      if (animate) setMorph(next ? "close" : "open");
      setCollapsed(next);
    });
    rememberCollapsed(next);
    clearTimeout(clipTimer);
    clearTimeout(morphTimer);
    const ms = animate ? MORPH_MS : 0;
    morphTimer = window.setTimeout(() => setMorph(null), ms);
    if (!next) clipTimer = window.setTimeout(() => setClipping(false), ms);
  };
  onCleanup(() => {
    clearTimeout(clipTimer);
    clearTimeout(morphTimer);
  });

  // A click on the header bar toggles too, unless it lands on one of the
  // bar's buttons (they act for themselves), ends a drag, or selects text.
  let headDown: { x: number; y: number } | null = null;
  const onHeadClick = (e: MouseEvent) => {
    const down = headDown;
    headDown = null;
    if ((e.target as Element).closest("button")) return;
    if (e.detail > 1) return;
    if (down && Math.hypot(e.clientX - down.x, e.clientY - down.y) > 4) return;
    const sel = window.getSelection?.();
    if (sel && !sel.isCollapsed && (e.currentTarget as Node).contains(sel.anchorNode)) return;
    toggle();
  };

  // --- mode ---
  // The noun flips the mode for this page view. The cells re-tint in
  // place: the old mode's paths, laid over the new ones, wipe away left to
  // right (one masked layer); collapsed, the mini columns fade in turn.
  const [wave, setWave] = createSignal<{ paths: CellPath[]; n: number } | null>(null);
  const [miniWave, setMiniWave] = createSignal(0);
  let waveTimer = 0;
  const flipMode = (e: MouseEvent) => {
    e.stopPropagation();
    const next: Mode = mode() === "activity" ? "commits" : "activity";
    const old = v();
    const nv = viewFor(next);
    const animate = !window.matchMedia?.("(prefers-reduced-motion: reduce)").matches;
    batch(() => {
      if (animate && !collapsed()) setWave({ paths: old.basePaths, n: (wave()?.n ?? 0) + 1 });
      setMode(next);
      setEndWeek(clampEnd(nv.m, endWeek()));
      setHover(null);
      setSpot(null);
      setOpenDeck(null);
      if (next === "commits" && pinned() === "deep") setPinned(null);
      if (focus() === "deep") setFocus(null);
      setHint(null);
    });
    if (animate && collapsed()) setMiniWave(miniWave() === 1 ? 2 : 1);
    // Whoever found the switch needs no hint for it.
    if (self) markHintSeen();
    clearTimeout(hintTimer);
    clearTimeout(waveTimer);
    waveTimer = window.setTimeout(() => setWave(null), WAVE_MS + 80);
  };
  const other = () => noun(mode() === "activity" ? "commits" : "activity", 2);
  let titleNounEl!: HTMLButtonElement;
  let shutNounEl!: HTMLButtonElement;
  const Noun = (p: { shut: boolean; ref: (el: HTMLButtonElement) => void }) => (
    <button
      ref={p.ref}
      type="button"
      class="cc-noun"
      tabindex={collapsed() === p.shut ? 0 : -1}
      title={mode() === "activity" ? "Show commits only" : "Show all activity"}
      onClick={flipMode}
    >
      {noun(mode(), p.shut ? v().liveTotal : windowTotal(m(), win()))}
      <Icon class="cc-noun-icon" d={SWAP_ICON} size={12} />
    </button>
  );

  // The one-time hint: the first time the owner sees the switch, a small
  // note under the noun says what it does.
  const [hint, setHint] = createSignal<{ x: number; y: number } | null>(null);
  let hintTimer = 0;
  onMount(() => {
    if (!self || hintSeen()) return;
    hintTimer = window.setTimeout(() => {
      const el = collapsed() ? shutNounEl : titleNounEl;
      const r = el.getBoundingClientRect();
      const c = cardEl.getBoundingClientRect();
      if (!r.width) return;
      markHintSeen();
      setHint({
        x: r.left - c.left - cardEl.clientLeft,
        y: r.bottom - c.top - cardEl.clientTop + 6,
      });
      hintTimer = window.setTimeout(() => setHint(null), HINT_MS);
    }, HINT_DELAY);
  });
  onCleanup(() => {
    clearTimeout(hintTimer);
    clearTimeout(waveTimer);
  });

  const onDeckOut = (e: FocusEvent) => {
    const next = e.relatedTarget as Node | null;
    if (next && (e.currentTarget as HTMLElement).contains(next)) return;
    batch(() => {
      setOpenDeck(null);
      setSpot(null);
    });
  };

  return (
    <div class="cc-wrap">
      {/* One card: the header bar spans the chart and the patterns beside
          it. data-stage lights the glow for the owner's current streak. */}
      <section
        ref={cardEl}
        class="cc-card"
        classList={{ "cc-collapsed": collapsed(), "cc-morph": morph() !== null }}
        data-stage={streak.stage || undefined}
        aria-label="Contributions"
      >
        {/* The whole bar toggles for a pointer; the chevron is the control
            for the keyboard and assistive tech. */}
        <div
          class="cc-head"
          onPointerDown={(e) => (headDown = { x: e.clientX, y: e.clientY })}
          onClick={onHeadClick}
        >
          <h2 class="cc-title">
            {thousands(windowTotal(m(), win()))}{" "}
            <Noun shut={false} ref={(el) => (titleNounEl = el)} /> {headlineTail(m(), win())}
          </h2>
          {/* The rule takes the flexible middle; the Today button keeps
              its slot whether it shows or not, so nothing in the bar
              moves while the window does. */}
          <span class="cc-rule" aria-hidden="true">
            <Show when={!collapsed() && shown()}>
              {(k) => (
                <>
                  {copy()[k()][0]}: {copy()[k()][1]}
                </>
              )}
            </Show>
          </span>
          <button
            type="button"
            class="cc-today"
            classList={{ "cc-today-on": !win().live }}
            aria-label="Back to today"
            title="Back to today"
            aria-hidden={win().live}
            disabled={win().live}
            onClick={(e) => {
              // It disables itself; keep keyboard focus on the window.
              const focused = document.activeElement === e.currentTarget;
              setEnd(maxEnd);
              if (focused) brushEl.focus();
            }}
          >
            <Icon class="cc-today-icon" d={ICON.back} size={13} />
            <span class="cc-today-text">Back to today</span>
          </button>
          <span class="cc-head-streak" title={streak.vs || undefined}>
            <Show when={streak.since}>
              <span class="cc-since">{streak.since}</span>
              <span class="cc-head-sep" aria-hidden="true" />
            </Show>
            <span class="cc-head-streak-cur">
              <span class="cc-head-streak-word">Current streak </span>
              <span class="cc-streak-n">{streak.days}d</span>
            </span>
          </span>
          <button
            type="button"
            class="cc-toggle"
            aria-expanded={!collapsed()}
            aria-controls={bodyId}
            aria-label={collapsed() ? "Show contribution chart" : "Hide contribution chart"}
            title={collapsed() ? "Show chart" : "Hide chart"}
            onClick={toggle}
          >
            <Icon d="M6 9l6 6 6-6" size={14} />
          </button>
        </div>

        {/* The collapsed bar, laid over the card: the year's total and
            the current streak, the mini grid's slot with its months, and
            the year's stats. */}
        <div class="cc-shut">
          <div class="cc-shut-meta">
            <div class="cc-shut-title">
              <span class="cc-shut-total">
                <span aria-hidden="true">{thousands(v().liveTotal)} </span>
                <Noun shut={true} ref={(el) => (shutNounEl = el)} />
              </span>{" "}
              <span class="cc-shut-sub" aria-hidden="true">
                in the last year
              </span>
            </div>
            <div class="cc-shut-streak" aria-hidden="true">
              Current streak <span class="cc-streak-n">{streak.days}d</span>
              <Show when={streak.since}>
                <span class="cc-shut-since">
                  , {streak.since[0].toLowerCase()}
                  {streak.since.slice(1)}
                </span>
              </Show>
            </div>
          </div>
          <div class="cc-shut-grid" aria-hidden="true">
            <div ref={slotEl} class="cc-mini-slot" />
            <div class="cc-shut-months">
              {miniMonths.map((mo) => (
                <span classList={{ "cc-jan": mo.jan }} style={{ left: mo.at }}>
                  {mo.label}
                </span>
              ))}
            </div>
          </div>
          <dl class="cc-shut-stats">
            <div class="cc-stat">
              <dt>Best day</dt>
              <dd>
                <span class="cc-stat-full">{bestDayText(m(), stats())}</span>
                <span class="cc-stat-short">{stats().bestCount}</span>
              </dd>
            </div>
            <div class="cc-stat cc-stat-more">
              <dt>Longest streak</dt>
              <dd>{stats().longest}d</dd>
            </div>
            <div class="cc-stat cc-stat-more">
              <dt>Busiest day</dt>
              <dd>{stats().busiest >= 0 ? DAY_NAMES[stats().busiest] : "None"}</dd>
            </div>
            <div class="cc-stat cc-stat-gold">
              <dt>Gold days</dt>
              <dd>{stats().gold}</dd>
            </div>
          </dl>
        </div>
        <div class="cc-mini" aria-hidden="true" data-wave={miniWave() || undefined}>
          <Index each={v().miniCols}>
            {(paths, c) => (
              <svg class="cc-mcol" width={CELL} height={6 * STEP + CELL} style={colStyle(c)}>
                <Index each={paths()}>{(p) => <path class={p().cls} d={p().d} />}</Index>
              </svg>
            )}
          </Index>
        </div>
        <Show when={hint()}>
          {(h) => (
            <div class="cc-hint" role="status" style={{ left: `${h().x}px`, top: `${h().y}px` }}>
              Switch to {other()} here
            </div>
          )}
        </Show>

        <div
          id={bodyId}
          class="cc-body"
          onPointerDown={(e) => (headDown = { x: e.clientX, y: e.clientY })}
          onClick={(e) => collapsed() && onHeadClick(e)}
        >
          <div class="cc-body-in" classList={{ "cc-clip": clipping() || collapsed() }}>
            <div class="cc-main">
              <div
                ref={fitEl}
                class="cc-fit"
                classList={{ "cc-scroll": scrolls() }}
                style={{
                  height: scrolls()
                    ? undefined
                    : `${wide() ? FIT_H : Math.round(STAGE_H * scale())}px`,
                }}
              >
                <div
                  class="cc-stage"
                  style={{
                    width: `${STAGE_W}px`,
                    height: `${STAGE_H}px`,
                    transform: scale() === 1 ? undefined : `scale(${scale()})`,
                  }}
                >
                  <div class="cc-row">
                    <div class="cc-days" aria-hidden="true">
                      <span style={{ top: `${TOP + STEP - 1}px` }}>Mon</span>
                      <span style={{ top: `${TOP + 3 * STEP - 1}px` }}>Wed</span>
                      <span style={{ top: `${TOP + 5 * STEP - 1}px` }}>Fri</span>
                    </div>
                    <div class="cc-grid" onMouseLeave={() => setHover(null)}>
                      <Index each={months()}>
                        {(mo) => (
                          <span
                            class="cc-month"
                            classList={{ "cc-jan": mo().jan }}
                            style={{ left: `${mo().x}px` }}
                          >
                            {mo().label}
                          </span>
                        )}
                      </Index>
                      <svg
                        ref={cellsEl}
                        class="cc-cells"
                        width={GRID_W}
                        height={7 * STEP}
                        style={{ top: `${TOP}px` }}
                        data-dim={dim()}
                        role="img"
                        aria-label={headline(m(), win())}
                        onMouseMove={onGridMove}
                      >
                        <g transform={`translate(${-ws() * STEP} 0)`}>
                          <g class="cc-base">
                            <For each={v().basePaths}>{(p) => <path class={p.cls} d={p.d} />}</For>
                          </g>
                          <For each={v().futurePaths}>{(p) => <path class={p.cls} d={p.d} />}</For>
                          <g class="cc-lit">
                            <For each={litPaths()}>{(p) => <path class={p.cls} d={p.d} />}</For>
                          </g>
                        </g>
                      </svg>
                      <Show when={wave()} keyed>
                        {(w) => (
                          <svg
                            class="cc-cells cc-wave"
                            width={GRID_W}
                            height={7 * STEP}
                            style={{ top: `${TOP}px` }}
                            aria-hidden="true"
                          >
                            <g transform={`translate(${-ws() * STEP} 0)`}>
                              {w.paths.map((p) => (
                                <path class={p.cls} d={p.d} />
                              ))}
                            </g>
                          </svg>
                        )}
                      </Show>

                      <For each={labels().spans}>
                        {(sp) => (
                          <div
                            class="cc-span"
                            classList={{ "cc-faded": !spanLit(sp.label) }}
                            style={{
                              left: `${sp.x}px`,
                              top: `${sp.top ? TOP - 5 : TOP + 7 * STEP + 1}px`,
                              width: `${sp.w}px`,
                            }}
                          />
                        )}
                      </For>

                      <For each={labels().pins}>
                        {(pin) => (
                          <button
                            type="button"
                            class="cc-pin"
                            data-kind={pin.label.kind}
                            style={{
                              left: `${pin.label.x}px`,
                              top: `${pin.top ? LANE_TOP : LANE_BOT}px`,
                            }}
                            onMouseEnter={() => spotOn(pin.label)}
                            onMouseLeave={spotOff}
                            onFocus={() => spotOn(pin.label)}
                            onBlur={spotOff}
                          >
                            <span
                              class="cc-caret"
                              classList={{ "cc-caret-down": pin.top }}
                              style={{ left: `${pin.label.ax - pin.label.x - 4}px` }}
                            />
                            <Icon d={ICON[pin.label.kind]} size={11} />
                            {pin.label.text}
                          </button>
                        )}
                      </For>

                      <For each={labels().decks}>
                        {(d) => (
                          <LabelDeck
                            deck={d}
                            open={openDeck() === d.id}
                            onOpen={() => setOpenDeck(d.id)}
                            onClose={() =>
                              batch(() => {
                                setOpenDeck(null);
                                setSpot(null);
                              })
                            }
                            onToggle={() => setOpenDeck(openDeck() === d.id ? null : d.id)}
                            onFocusOut={onDeckOut}
                            onSpot={spotOn}
                            onSpotOff={spotOff}
                          />
                        )}
                      </For>

                      <Show when={tip()}>
                        {(t) => (
                          <div
                            class="cc-tip"
                            role="tooltip"
                            style={{ left: `${t().x}px`, top: `${t().y}px` }}
                          >
                            <div class="cc-tip-head">
                              <span class="cc-tip-title" classList={{ "cc-tip-gold": t().gold }}>
                                {t().title}
                              </span>
                              <span class="cc-tip-date">{t().date}</span>
                            </div>
                            <span class="cc-tip-detail">{t().detail}</span>
                            <Show when={t().tags.length > 0}>
                              <div class="cc-tags">
                                <For each={t().tags}>
                                  {(tag) => (
                                    <span class="cc-tag" data-tone={tag.tone}>
                                      {tag.text}
                                    </span>
                                  )}
                                </For>
                              </div>
                            </Show>
                          </div>
                        )}
                      </Show>
                    </div>
                  </div>

                  <div
                    class="cc-strip-row"
                    style={{ "margin-left": `${GUTTER}px`, width: `${STRIP_W}px` }}
                  >
                    <div
                      ref={stripEl}
                      class="cc-strip"
                      classList={{ "cc-dragging": dragging(), "cc-fixed": !v().canDrag }}
                      style={{ width: `${STRIP_W}px`, height: `${STRIP_H}px` }}
                      onPointerDown={onStripDown}
                      onPointerMove={onStripMove}
                      onPointerUp={onStripUp}
                      onPointerCancel={onStripUp}
                    >
                      <svg width={STRIP_W} height={STRIP_H} aria-hidden="true">
                        <For each={v().years}>
                          {(y) => (
                            <>
                              <line
                                class="cc-year-rule"
                                x1={y.x + 0.5}
                                x2={y.x + 0.5}
                                y1="0"
                                y2="38"
                              />
                              <text class="cc-year" x={y.x + 4} y="50">
                                {y.t}
                              </text>
                            </>
                          )}
                        </For>
                        <path class="cc-bars" d={v().allBars} />
                        <path class="cc-bars cc-bars-in" d={inBars()} />
                      </svg>
                      <div
                        ref={brushEl}
                        class="cc-brush"
                        role="slider"
                        tabindex="0"
                        aria-label="Visible year"
                        aria-valuemin={v().minEnd}
                        aria-valuemax={maxEnd}
                        aria-valuenow={endWeek()}
                        aria-valuetext={rangeText(m(), win())}
                        onKeyDown={onBrushKey}
                        // Flush with the window's first and last bars, so
                        // at either end it meets the grid's edges.
                        style={{
                          left: `${stripX0() + ws() * pw()}px`,
                          width: `${(WINDOW_WEEKS - 1) * pw() + v().barW}px`,
                        }}
                      >
                        <span class="cc-grip cc-grip-l" />
                        <span class="cc-grip cc-grip-r" />
                      </div>
                    </div>
                  </div>
                </div>
              </div>

              <div class="cc-legend" aria-hidden="true">
                <span class="cc-legend-word">Less</span>
                <span class="cc-swatch cc-l0" />
                <span class="cc-swatch cc-l1" />
                <span class="cc-swatch cc-l2" />
                <span class="cc-swatch cc-l3" />
                <span class="cc-swatch cc-l4" />
                <span class="cc-legend-word">More</span>
                <span class="cc-swatch cc-gold cc-legend-gold" />
                <span class="cc-legend-word">Gold day</span>
              </div>
            </div>

            <div class="cc-patterns" role="group" aria-label="Patterns">
              <h3 class="cc-patterns-head">
                Patterns <span class="cc-scope">{win().live ? "last year" : "in view"}</span>
              </h3>
              <For each={PATTERN_KINDS}>
                {(k) => (
                  <button
                    type="button"
                    class="cc-pattern"
                    data-kind={k}
                    classList={{
                      "cc-on": shown() === k,
                      // Deep stacks mean nothing for commits: the row folds.
                      "cc-fold": k === "deep" && mode() === "commits",
                    }}
                    tabindex={k === "deep" && mode() === "commits" ? -1 : undefined}
                    aria-hidden={k === "deep" && mode() === "commits" ? true : undefined}
                    aria-pressed={pinned() === k}
                    aria-describedby={`${ruleId}-${k}`}
                    onMouseEnter={() => setFocus(k)}
                    onMouseLeave={() => setFocus(null)}
                    onFocus={() => setFocus(k)}
                    onBlur={() => setFocus(null)}
                    onClick={() => setPinned(pinned() === k ? null : k)}
                  >
                    <Icon class="cc-pattern-icon" d={PATTERN_ICON[k]} size={14} />
                    <span class="cc-pattern-label">{copy()[k][0]}</span>
                    <span class="cc-pattern-n">{counts()[k]}</span>
                    <span id={`${ruleId}-${k}`} class="sr-only">
                      {copy()[k][1]}
                    </span>
                  </button>
                )}
              </For>
            </div>
          </div>
        </div>
      </section>
    </div>
  );
}

// makeView builds what one mode draws that does not move with the window:
// the whole history's cells as one path per color class (the past under a
// group that dims as one when a pattern or label is lit, future outlines
// beside it, which never dim), the month marks, the timeline strip's
// geometry and bars, the collapsed bar's mini columns, and its stats.
function makeView(m: Model, self: boolean): View {
  const maxEnd = maxEndWeek(m);
  const minEnd = minEndWeek(m);
  const weekFrom = Math.min(m.firstWeek, minEnd - (WINDOW_WEEKS - 1));
  const past: CellShape[] = [];
  const future: CellShape[] = [];
  const monthMarks: View["monthMarks"] = [];
  for (let w = weekFrom; w < m.weeks; w++) {
    for (let d = 0; d < 7; d++) {
      const i = w * 7 + d;
      (i > m.today ? future : past).push(cellAt(m, i, w * STEP));
      // Month labels for every week that holds the 1st; January adds the
      // year.
      const c = dateAt(m, i);
      if (c.d === 1)
        monthMarks.push({ w, label: c.m === 0 ? `Jan ${c.y}` : MONTHS[c.m], jan: c.m === 0 });
    }
  }
  // The strip: every week from the first window's start to today, on the
  // grid's rhythm scaled to fit. A bar is CELL/STEP of its pitch, so the
  // first bar starts at the grid's left edge, the last ends at its right
  // edge, and a year of history lines up column for column.
  const pw = STRIP_W / (m.weeks - weekFrom - (STEP - CELL) / STEP);
  const stripX0 = -weekFrom * pw;
  let wmax = 1;
  for (let w = Math.max(0, m.firstWeek); w < m.weeks; w++) wmax = Math.max(wmax, m.weekSums[w]);
  const years: View["years"] = [];
  const first = dateAt(m, weekFrom * 7).y;
  for (let y = first + 1; y <= dateAt(m, m.today).y; y++) {
    const i = Math.round(Date.UTC(y, 0, 1) / 86_400_000) - m.start;
    years.push({ x: stripX0 + Math.floor(i / 7) * pw, t: String(y) });
  }
  const liveWs = maxEnd - (WINDOW_WEEKS - 1);
  const view: View = {
    m,
    minEnd,
    canDrag: maxEnd > minEnd,
    weekFrom,
    basePaths: cellPaths(past),
    futurePaths: cellPaths(future),
    monthMarks,
    pw,
    stripX0,
    barW: (pw * CELL) / STEP,
    wmax,
    allBars: "",
    years,
    // Each mini column: its seven days as one path per class.
    miniCols: Array.from({ length: WINDOW_WEEKS }, (_, c) =>
      cellPaths(Array.from({ length: 7 }, (_, d) => cellAt(m, (liveWs + c) * 7 + d, 0))),
    ),
    liveTotal: windowTotal(m, windowAt(m, maxEnd)),
    stats: yearStats(m),
    copy: patternCopy(self, m.mode),
  };
  view.allBars = bars(view, m.firstWeek, m.weeks - 1);
  return view;
}

// bars draws weeks a..b of the strip as one path: a layer of every week in
// gray, or of the window's in blue.
function bars(v: View, a: number, b: number): string {
  const m = v.m;
  let d = "";
  for (let w = Math.max(m.firstWeek, a); w <= Math.min(b, m.weeks - 1); w++) {
    const n = m.weekSums[w];
    if (!n) continue;
    const h = Math.max(2, Math.round((BAR_MAX * n) / v.wmax));
    d += `M${(v.stripX0 + w * v.pw).toFixed(2)} ${BAR_BASE - h}h${v.barW.toFixed(2)}v${h}h${(-v.barW).toFixed(2)}z`;
  }
  return d;
}

// LabelDeck: three or more labels that would collide, stacked behind the
// highest-priority one with a "+N" tab. Hover (mouse), focus or a click
// fans it out into one lane per label.
function LabelDeck(props: {
  deck: Deck;
  open: boolean;
  onOpen: () => void;
  onClose: () => void;
  onToggle: () => void;
  onFocusOut: (e: FocusEvent) => void;
  onSpot: (l: Label) => void;
  onSpotOff: () => void;
}): JSX.Element {
  const d = props.deck;
  // A tap focuses the card before its click; only keyboard focus opens the
  // deck, so the click's toggle is not undone.
  let pressing = false;
  const box = () => deckBox(d, props.open);
  const cards = () => deckCards(d, props.open);
  return (
    <div
      class="cc-deck"
      classList={{ "cc-open": props.open }}
      style={{
        left: `${box().x}px`,
        top: `${box().y}px`,
        width: `${box().w}px`,
        height: `${box().h}px`,
      }}
      onPointerDown={() => (pressing = true)}
      onPointerEnter={(e) => e.pointerType === "mouse" && props.onOpen()}
      onPointerLeave={(e) => e.pointerType === "mouse" && props.onClose()}
      onFocusOut={props.onFocusOut}
      onKeyDown={(e) => {
        if (e.key === "Escape" && props.open) {
          e.preventDefault();
          props.onClose();
        }
      }}
    >
      <Index each={d.items}>
        {(p, k) => {
          const c = () => cards()[k];
          return (
            <button
              type="button"
              class="cc-pin cc-deck-card"
              classList={{ "cc-behind": !c().face }}
              data-kind={p().kind}
              aria-expanded={props.open}
              style={{
                transform: `translate(${c().tx}px, ${c().ty}px)`,
                width: `${c().w}px`,
                "z-index": c().z,
                height: `${PIN_H}px`,
              }}
              onClick={() => {
                pressing = false;
                props.onToggle();
              }}
              onMouseEnter={() => props.onSpot(p())}
              onMouseLeave={props.onSpotOff}
              onFocus={() => {
                if (!pressing) props.onOpen();
                props.onSpot(p());
              }}
            >
              <span class="cc-caret" style={{ left: `${c().cx}px` }} />
              <span class="cc-face">
                <Icon d={ICON[p().kind]} size={11} />
                {p().text}
              </span>
              <span class="cc-more" classList={{ "cc-more-on": c().lead && !props.open }}>
                +{d.items.length - 1}
              </span>
            </button>
          );
        }}
      </Index>
    </div>
  );
}
