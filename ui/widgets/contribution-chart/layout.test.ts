import { describe, expect, it } from "vitest";
import { propsFrom } from "./fixtures";
import { buildModel, windowAt } from "./model";
import {
  CELL,
  STEP,
  cellPath,
  cellPaths,
  clusterLabels,
  deckBox,
  deckCards,
  labelWidth,
  labelsInView,
  layoutLabels,
  type Label,
} from "./layout";

const label = (x: number, w: number, kind: Label["kind"] = "back"): Label => ({
  kind,
  text: "x",
  s: 0,
  e: 0,
  ax: x + 12,
  x,
  w,
});

describe("labelsInView", () => {
  it("labels the longest streak, the best day, comebacks and the join date", () => {
    // Joined Monday of week 1; a 6-weekday streak; a 3-week break; a big day.
    const days: number[] = Array(7).fill(0);
    days.push(0, 1, 1, 1, 1, 1, 0, 0, 2); // weeks 1-2: 6 weekdays in a row
    while (days.length < 40) days.push(0);
    days.push(9); // index 40, after 24 quiet days
    const m = buildModel(propsFrom(days, { joinIndex: 8 }));
    const ls = labelsInView(m, windowAt(m, 99));
    expect(ls.map((l) => [l.kind, l.text])).toEqual([
      ["streak", "6-day streak"],
      ["join", "Joined"],
      ["best", "Best day, 9"],
      ["back", "Back after 24 days"],
    ]);
    // The comeback covers its 24-day break and the return.
    expect([ls[3].s, ls[3].e]).toEqual([16, 40]);
    const streak = ls[0];
    expect(streak.ax).toBe((1 - windowAt(m, 99).ws) * STEP + CELL / 2);
  });

  it("keeps labels inside the grid", () => {
    const m = buildModel(propsFrom([0, 0, 0, 5]));
    const [best] = labelsInView(m, windowAt(m, 0));
    expect(best.x + best.w).toBeLessThanOrEqual(845);
  });
});

describe("clusterLabels", () => {
  it("groups labels that would overlap", () => {
    const a = label(0, 80);
    const b = label(84, 40); // within 6px of a's end
    const c = label(300, 40);
    expect(clusterLabels([a, b, c])).toEqual([[a, b], [c]]);
  });
});

describe("layoutLabels", () => {
  it("puts two colliding labels under and above, and three into a deck", () => {
    // Join, best day and a streak all in the first weeks.
    const days = [0, 9, 1, 1, 1, 1, 0, 0, 1, 1];
    const m = buildModel(propsFrom(days, { joinIndex: 1 }));
    const lay = layoutLabels(m, windowAt(m, 0));
    expect(lay.pins).toEqual([]);
    expect(lay.decks).toHaveLength(1);
    const d = lay.decks[0];
    expect(d.items.map((l) => l.kind).sort()).toEqual(["best", "join", "streak"]);
    expect(d.lead.kind).toBe("best");
    // The streak spans weeks 0-1, so it gets a span bar.
    expect(lay.spans).toHaveLength(1);
    expect(lay.spans[0].w).toBe(STEP + CELL);

    const two = buildModel(propsFrom([0, 9, 0], { joinIndex: 1 }));
    const lay2 = layoutLabels(two, windowAt(two, 0));
    expect(lay2.pins.map((p) => [p.label.kind, p.top])).toEqual([
      ["best", false],
      ["join", true],
    ]);
  });
});

describe("deck geometry", () => {
  const items = [label(10, 60, "join"), label(30, 90, "best"), label(50, 70, "streak")];
  const deck = { id: 0, items, lead: items[1], ox: 10, left: 30 };

  it("stacks behind the lead when collapsed", () => {
    const cards = deckCards(deck, false);
    expect(cards.map((c) => [c.tx, c.ty, c.face])).toEqual([
      [3, 9, false],
      [0, 6, true],
      [6, 12, false],
    ]);
    expect(cards.every((c) => c.w === 90 + 26)).toBe(true);
    expect(deckBox(deck, false)).toEqual({ x: 24, y: 161, w: 90 + 26 + 6 + 12, h: 38 });
  });

  it("keeps a collapsed deck inside the grid", () => {
    // Joined, best day and a streak in today's week, at the right edge.
    const m = buildModel(propsFrom([0, 9, 1, 1, 1, 1, 0, 0, 1, 2, 1], { joinIndex: 1 }));
    const [d] = layoutLabels(m, windowAt(m, 1)).decks;
    const box = deckBox(d, false);
    expect(box.x + box.w - 6).toBeLessThanOrEqual(845);
    expect(d.left).toBeLessThan(d.lead.x);
    const lead = deckCards(d, false).find((c) => c.lead)!;
    expect(lead.cx).toBe(d.lead.ax - d.left - 4);
  });

  it("fans out into lanes when open", () => {
    const cards = deckCards(deck, true);
    expect(cards.map((c) => [c.tx, c.ty, c.w])).toEqual([
      [0, 6, 60],
      [20, 30, 90],
      [40, 54, 70],
    ]);
    expect(deckBox(deck, true)).toEqual({ x: 4, y: 161, w: 120 - 10 + 12, h: 82 });
  });

  it("estimates label widths", () => {
    expect(labelWidth("Joined")).toBe(69);
  });
});

describe("cell paths", () => {
  it("draws a rounded cell as one closed subpath", () => {
    expect(cellPath(16, 32, CELL)).toBe(
      "M18 32h9a2 2 0 0 1 2 2v9a2 2 0 0 1-2 2h-9a2 2 0 0 1-2-2v-9a2 2 0 0 1 2-2z",
    );
  });

  it("groups cells into one path per class, first appearance first", () => {
    const paths = cellPaths([
      { cls: "cc-l1", x: 0, y: 0, s: CELL },
      { cls: "cc-gold", x: 0, y: STEP, s: CELL },
      { cls: "cc-l1", x: STEP, y: 0, s: CELL },
    ]);
    expect(paths.map((p) => p.cls)).toEqual(["cc-l1", "cc-gold"]);
    expect(paths[0].d.match(/M/g)).toHaveLength(2);
    expect(paths[0].d).toBe(cellPath(0, 0, CELL) + cellPath(STEP, 0, CELL));
  });
});
