import { describe, expect, it } from "vitest";
import { buildSegs, toDoc, toMap, type Geometry } from "./index";

describe("minimap mapping", () => {
  // A 1000px article at scale 0.2 with one landmark from 400 to 500.
  const s = 0.2;
  const { segs, mapH } = buildSegs([[400, 500]], 1000, s);
  const g: Geometry = { s, artTop: 0, artH: 1000, segs, mapH, visH: mapH, scroll: 0 };

  it("squeezes prose and keeps landmarks at the true scale", () => {
    expect(segs.map((x) => [x.d0, x.d1])).toEqual([
      [0, 400],
      [400, 500],
      [500, 1000],
    ]);
    // 400 + 500 px of prose at s * 0.45, 100 px of landmark at s.
    expect(mapH).toBeCloseTo(900 * s * 0.45 + 100 * s);
    expect(toMap(g, 450) - toMap(g, 400)).toBeCloseTo(50 * s);
  });

  it("maps map y back to article y", () => {
    for (const d of [0, 120, 400, 450, 731, 1000]) {
      expect(toDoc(g, toMap(g, d))).toBeCloseTo(d);
    }
  });

  it("merges overlapping landmarks and clips them to the article", () => {
    const merged = buildSegs(
      [
        [-20, 50],
        [40, 80],
        [950, 1200],
      ],
      1000,
      1,
    ).segs;
    expect(merged.filter((x) => x.k === 1).map((x) => [x.d0, x.d1])).toEqual([
      [0, 80],
      [950, 1000],
    ]);
  });
});
