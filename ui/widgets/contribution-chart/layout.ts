// Chart geometry and the label (pin) layout under the grid. Pure: given a
// model and a window, it decides which labels show, where, and how labels
// that would collide are grouped.
//
//   1 label in a cluster  -> one pin under the grid
//   2 labels              -> the first under, the second above the grid
//   3+ labels             -> a collapsed deck that fans out into lanes

import { COMEBACK_GAP, STREAK_MIN, bestDay, isComeback, type Model, type Window } from "./model";

// Grid geometry, in CSS px at scale 1.
export const STEP = 16;
export const CELL = 13;
// Top of the first cell row; the month labels and the top lane sit above.
export const TOP = 42;
export const GRID_W = STEP * 53;
// Rightmost x a label may reach.
export const LABEL_MAX_X = GRID_W - 3;
export const GRID_H = 192;
export const LANE_TOP = 0;
export const LANE_BOT = 167;
export const LANE_STEP = 24;
export const PIN_H = 20;
// Width of the "+N" tab on a collapsed deck.
export const MORE_W = 26;
// Labels closer than this cluster together.
export const CLUSTER_GAP = 6;

export type LabelKind = "best" | "streak" | "back" | "join";

// Priority when a deck shows one label on top: lower wins.
export const RANK: Record<LabelKind, number> = { best: 0, streak: 1, back: 2, join: 3 };

export interface Label {
  kind: LabelKind;
  text: string;
  // Days the label covers (spotlighted on hover). A comeback covers the
  // break before it too.
  s: number;
  e: number;
  // Anchor x (the caret), left x and estimated width.
  ax: number;
  x: number;
  w: number;
}

// labelWidth estimates a pin's width: 11px Plex Sans text plus padding,
// the icon and its gap.
export function labelWidth(text: string): number {
  return Math.round(text.length * 6.1 + 32);
}

function makeLabel(kind: LabelKind, col: number, s: number, e: number, text: string): Label {
  const ax = col * STEP + CELL / 2;
  const w = labelWidth(text);
  return { kind, text, s, e, ax, w, x: Math.max(0, Math.min(LABEL_MAX_X - w, ax - 12)) };
}

// labelsInView lists the window's labels, sorted left to right: the longest
// streak in view, the best day, each comeback, and the join date.
export function labelsInView(m: Model, w: Window): Label[] {
  const col = (i: number) => Math.floor(i / 7) - w.ws;
  const out: Label[] = [];
  let top: (typeof m.runs)[number] | null = null;
  for (const r of m.runs) {
    if (r.n < STREAK_MIN || r.e < w.lo || r.s > w.hi) continue;
    if (!top || r.n >= top.n) top = r;
  }
  if (top) {
    out.push(makeLabel("streak", col(Math.max(top.s, w.lo)), top.s, top.e, `${top.n}-day streak`));
  }
  const best = bestDay(m, w);
  if (best >= 0) out.push(makeLabel("best", col(best), best, best, `Best day, ${m.vals[best]}`));
  for (let i = Math.max(w.lo, m.from + COMEBACK_GAP); i <= w.hi; i++) {
    if (isComeback(m, i)) {
      out.push(makeLabel("back", col(i), i - m.gap[i], i, `Back after ${m.gap[i]} days`));
    }
  }
  if (m.join >= w.lo && m.join <= w.hi) {
    out.push(makeLabel("join", col(m.join), m.join, m.join, "Joined"));
  }
  return out.sort((a, b) => a.ax - b.ax || RANK[a.kind] - RANK[b.kind]);
}

// clusterLabels groups labels that would overlap on one line.
export function clusterLabels(labels: Label[]): Label[][] {
  const clusters: { items: Label[]; end: number }[] = [];
  for (const p of labels) {
    const cl = clusters[clusters.length - 1];
    if (cl && p.x < cl.end + CLUSTER_GAP) {
      cl.items.push(p);
      cl.end = Math.max(cl.end, p.x + p.w);
    } else clusters.push({ items: [p], end: p.x + p.w });
  }
  return clusters.map((c) => c.items);
}

// A placed pin: a single label under or above the grid.
export interface Pin {
  label: Label;
  top: boolean;
}

// A deck: three or more labels stacked behind the highest-priority one.
export interface Deck {
  id: number;
  items: Label[];
  lead: Label;
  // Left edge of the fanned-out lanes.
  ox: number;
  // Left edge of the collapsed stack, kept inside the grid.
  left: number;
}

// A streak span: a thin bar under (or above) the columns a streak covers.
export interface Span {
  label: Label;
  x: number;
  w: number;
  top: boolean;
}

export interface LabelLayout {
  pins: Pin[];
  decks: Deck[];
  spans: Span[];
}

function spanOf(label: Label, w: Window, top: boolean): Span | null {
  if (label.kind !== "streak") return null;
  const col = (i: number) => Math.floor(i / 7) - w.ws;
  const c1 = Math.max(0, col(Math.max(label.s, w.lo)));
  const c2 = Math.min(52, col(Math.min(label.e, w.hi)));
  if (c2 <= c1) return null;
  return { label, x: c1 * STEP, w: c2 * STEP + CELL - c1 * STEP, top };
}

export function layoutLabels(m: Model, w: Window): LabelLayout {
  const pins: Pin[] = [];
  const decks: Deck[] = [];
  const spans: Span[] = [];
  const place = (label: Label, top: boolean) => {
    pins.push({ label, top });
    const sp = spanOf(label, w, top);
    if (sp) spans.push(sp);
  };
  for (const items of clusterLabels(labelsInView(m, w))) {
    if (items.length === 1) place(items[0], false);
    else if (items.length === 2) {
      place(items[0], false);
      place(items[1], true);
    } else {
      const lead = items.reduce((a, b) => (RANK[b.kind] < RANK[a.kind] ? b : a));
      for (const it of items) {
        const sp = spanOf(it, w, false);
        if (sp) spans.push(sp);
      }
      const stackW = lead.w + MORE_W + 3 * (items.length - 1);
      decks.push({
        id: decks.length,
        items,
        lead,
        ox: Math.min(...items.map((p) => p.x)),
        left: Math.max(0, Math.min(lead.x, LABEL_MAX_X - stackW)),
      });
    }
  }
  return { pins, decks, spans };
}

// Deck card geometry, collapsed or fanned out.
export interface CardBox {
  tx: number;
  ty: number;
  w: number;
  z: number;
  // Caret x inside the card, and whether the card's face shows.
  cx: number;
  face: boolean;
  lead: boolean;
}

export function deckCards(d: Deck, open: boolean): CardBox[] {
  let behind = 0;
  const deckW = d.lead.w + MORE_W;
  return d.items.map((p, lane) => {
    const lead = p === d.lead;
    const depth = lead ? 0 : ++behind;
    return {
      tx: open ? p.x - d.ox : depth * 3,
      ty: 6 + (open ? lane * LANE_STEP : depth * 3),
      w: open ? p.w : deckW,
      z: open ? 10 - lane : 10 - depth,
      cx: (open ? p.ax - p.x : d.lead.ax - d.left) - 4,
      face: open || lead,
      lead,
    };
  });
}

export interface DeckBox {
  x: number;
  y: number;
  w: number;
  h: number;
}

export function deckBox(d: Deck, open: boolean): DeckBox {
  const n = d.items.length;
  if (open) {
    const right = Math.max(...d.items.map((p) => p.x + p.w));
    return { x: d.ox - 6, y: LANE_BOT - 6, w: right - d.ox + 12, h: 6 + n * LANE_STEP + 4 };
  }
  return {
    x: d.left - 6,
    y: LANE_BOT - 6,
    w: d.lead.w + MORE_W + 3 * (n - 1) + 12,
    h: 6 + PIN_H + 3 * (n - 1) + 6,
  };
}

// --- cells as paths ---
// The grids draw their cells as one path per color class rather than an
// element per day, so a year (or five) of days is a handful of nodes.

// cellPath is one rounded cell (radius 2) of side s at (x, y), as a
// subpath.
export function cellPath(x: number, y: number, s: number): string {
  const e = s - 4;
  return `M${x + 2} ${y}h${e}a2 2 0 0 1 2 2v${e}a2 2 0 0 1-2 2h${-e}a2 2 0 0 1-2-2v${-e}a2 2 0 0 1 2-2z`;
}

export interface CellShape {
  cls: string;
  x: number;
  y: number;
  s: number;
}

// cellPaths groups cells by class: one path (d) per class, in the order
// each class first appears.
// CellPath is every cell of one color class as one path.
export interface CellPath {
  cls: string;
  d: string;
}

export function cellPaths(cells: Iterable<CellShape>): CellPath[] {
  const by = new Map<string, string[]>();
  for (const c of cells) {
    let parts = by.get(c.cls);
    if (!parts) by.set(c.cls, (parts = []));
    parts.push(cellPath(c.x, c.y, c.s));
  }
  return Array.from(by, ([cls, parts]) => ({ cls, d: parts.join("") }));
}
