import { afterEach, describe, expect, it } from "vitest";
import { historyProps, propsFrom, isoAt, withCommits, FIXTURE_START } from "./fixtures";
import {
  buildModel,
  civil,
  currentRun,
  dateAt,
  dayDetail,
  dayTags,
  epochDay,
  fmtLong,
  goldDays,
  headline,
  inPattern,
  levelOf,
  levelThresholds,
  patternCounts,
  quantile,
  streakStage,
  thousands,
  contributions,
  yearStats,
  bestDayText,
  DAY_NAMES,
  streakSummary,
  weekdayRuns,
  windowAt,
  windowTotal,
  bestDay,
  GOLD_FLOOR,
  GOLD_MIN_ACTIVE,
  GOLD_MIN_SPAN,
  type DayTuple,
} from "./model";

// seeded is a small deterministic random source.
function seeded(seed: number) {
  let s = seed >>> 0;
  return () => {
    s = (Math.imul(s, 1664525) + 1013904223) >>> 0;
    return s / 4294967296;
  };
}

const goldCount = (g: ArrayLike<number>, a = 0, b = g.length - 1) => {
  let n = 0;
  for (let i = a; i <= b; i++) n += g[i];
  return n;
};

// The gold rule, brute force: find the warm-up's end E by recounting,
// judge first..E as one set, then re-sort the trailing year for each later
// day.
function goldReference(vals: number[], from: number, to: number, floor: number): number[] {
  const out = new Array(to + 1).fill(0);
  const th = (nz: number[]) => {
    nz.sort((a, b) => a - b);
    return Math.max(quantile(nz, 0.95), quantile(nz, 0.75) + 1, floor);
  };
  let first = -1;
  let end = -1;
  for (let i = from; i <= to; i++) {
    if (first < 0 && vals[i] > 0) first = i;
    const nz: number[] = [];
    for (let j = Math.max(from, i - 364); j <= i; j++) if (vals[j] > 0) nz.push(vals[j]);
    if (end < 0) {
      if (first >= 0 && nz.length >= GOLD_MIN_ACTIVE && i - first >= GOLD_MIN_SPAN) {
        end = i;
        const warm: number[] = [];
        for (let j = first; j <= i; j++) if (vals[j] > 0) warm.push(vals[j]);
        const t = th(warm);
        for (let j = first; j <= i; j++) if (vals[j] >= t) out[j] = 1;
      }
      continue;
    }
    if (vals[i] >= th(nz)) out[i] = 1;
  }
  return out;
}

// Sunday 2024-12-29 is index 0, so index 1 is a Monday.
const MON = 1;

// Node re-reads TZ when it is assigned, so a test can move the process zone.
const env = (globalThis as unknown as { process: { env: Record<string, string | undefined> } })
  .process.env;

describe("dates", () => {
  const tz = env.TZ;
  afterEach(() => {
    env.TZ = tz;
  });

  it("does date math on day indexes, independent of the viewer's zone", () => {
    for (const zone of ["Pacific/Kiritimati", "America/Los_Angeles", "UTC"]) {
      env.TZ = zone;
      const m = buildModel(propsFrom([1, 1, 1]));
      expect(fmtLong(dateAt(m, 0))).toBe("Dec 29, 2024");
      expect(fmtLong(dateAt(m, 3))).toBe("Jan 1, 2025");
      // Across the US DST change (2025-03-09).
      expect(fmtLong(civil(epochDay("2025-03-09") + 1))).toBe("Mar 10, 2025");
    }
  });

  it("round-trips ISO dates", () => {
    expect(isoAt(FIXTURE_START, 400)).toBe("2026-02-02");
    expect(epochDay("2026-02-02") - epochDay(FIXTURE_START)).toBe(400);
  });
});

describe("levels", () => {
  it("uses quartiles of the nonzero days since joining", () => {
    const vals = [0, 1, 2, 3, 4, 5, 6, 7, 8, 0, 0];
    const t = levelThresholds(vals, 0, vals.length - 1);
    expect(t).toEqual([3, 5, 7]);
    expect([0, 1, 3, 4, 5, 6, 7, 8].map((v) => levelOf(v, t))).toEqual([0, 1, 1, 2, 2, 3, 3, 4]);
  });

  it("ignores days before joining", () => {
    const m = buildModel(propsFrom([50, 50, 1, 2, 3, 4], { joinIndex: 2 }));
    expect(m.vals[0]).toBe(0);
    expect(m.thresholds).toEqual([2, 3, 4]);
    expect(m.levels[5]).toBe(3);
  });
});

describe("gold", () => {
  it("matches the brute-force definition over a long history", () => {
    const p = historyProps(1800, 40, 7);
    const m = buildModel(p);
    expect(Array.from(m.gold)).toEqual(
      goldReference(Array.from(m.vals), m.from, m.today, GOLD_FLOOR.activity),
    );
    expect(m.gold.reduce((a, b) => a + b, 0)).toBeGreaterThan(5);
    const c = buildModel(withCommits(p), "commits");
    expect(Array.from(c.gold)).toEqual(
      goldReference(Array.from(c.vals), 0, c.today, GOLD_FLOOR.commits),
    );
  });

  it("waits for 60 active days and 90 days, then judges the warm-up at once", () => {
    // Every day active at 10, with a 30 on day 40.
    const vals = (n: number) => Array.from({ length: n }, (_, i): number => (i === 40 ? 30 : 10));
    // 90 days: the warm-up never ends, so nothing is gold.
    expect(goldCount(goldDays(vals(90), 0, 89))).toBe(0);
    // Day 90 ends it (91 active days, 90 days in): day 40 turns gold then.
    const g = goldDays(vals(120), 0, 119);
    expect(g[40]).toBe(1);
    expect(goldCount(g)).toBe(1);
    // 100 days in but only 59 active days: still warming up.
    const sparse = Array.from({ length: 120 }, (_, i): number => (i < 58 ? 10 : 0));
    sparse[20] = 30;
    sparse[100] = 10;
    expect(goldCount(goldDays(sparse, 0, 119))).toBe(0);
    // A 60th active day ends it, and the 30 turns gold.
    sparse[101] = 10;
    expect(Array.from(goldDays(sparse, 0, 119)).indexOf(1)).toBe(20);
  });

  it("needs a day of at least the floor", () => {
    // A quiet steady history: every day 1 or 2, a 5 now and then. A 5 beats
    // everything, but is under the floor of 10 (6 in Commits).
    const vals = Array.from({ length: 400 }, (_, i) => (i % 30 === 29 ? 5 : 1 + (i % 2)));
    expect(goldCount(goldDays(vals, 0, 399))).toBe(0);
    expect(goldCount(goldDays(vals, 0, 399, 5))).toBeGreaterThan(0);
    vals[300] = 9;
    expect(goldDays(vals, 0, 399, GOLD_FLOOR.commits)[300]).toBe(1);
    expect(goldDays(vals, 0, 399, GOLD_FLOOR.activity)[300]).toBe(0);
  });

  it("gives a ramp-up about 5% of its warm-up, its best days, and no burst", () => {
    // A new user ramps from 1 to about 14 a weekday over 60 days, then
    // holds there.
    const r = seeded(7);
    const vals = Array.from({ length: 500 }, (_, i) => {
      if (i % 7 === 0 || i % 7 === 6) return 0;
      const base = i < 60 ? 1 + (13 * i) / 60 : 14;
      return Math.round(base * (0.5 + r()));
    });
    const g = goldDays(vals, 0, vals.length - 1);
    // The warm-up ends on the 60th active weekday after day 90.
    let end = -1;
    for (let i = 0, n = 0; i < vals.length && end < 0; i++) {
      if (vals[i] > 0) n++;
      if (n >= GOLD_MIN_ACTIVE && i >= GOLD_MIN_SPAN) end = i;
    }
    let active = 0;
    for (let i = 0; i <= end; i++) if (vals[i] > 0) active++;
    const warm = goldCount(g, 0, end);
    expect(warm / active).toBeGreaterThan(0.02);
    expect(warm / active).toBeLessThan(0.09);
    // The warm-up's best day is gold.
    let best = 0;
    for (let i = 0; i <= end; i++) if (vals[i] > vals[best]) best = i;
    expect(g[best]).toBe(1);
    // No burst after it: the next two months look like a later two.
    expect(goldCount(g, end + 1, end + 60)).toBeLessThanOrEqual(
      Math.ceil(goldCount(g, 300, 359) * 1.5) + 1,
    );
  });

  it("keeps about 5% of a steady history gold", () => {
    const r = seeded(11);
    const vals = Array.from({ length: 900 }, (_, i) =>
      i % 7 === 0 || i % 7 === 6 ? 0 : 10 + Math.round(40 * r() * r()),
    );
    const g = goldDays(vals, 0, vals.length - 1);
    let active = 0;
    for (const v of vals) if (v > 0) active++;
    const share = goldCount(g) / active;
    expect(share).toBeGreaterThan(0.03);
    expect(share).toBeLessThan(0.08);
  });

  it("requires beating the 75th percentile, not just matching p95", () => {
    // All equal: p95 == p75, so the bar is p75 + 1 and nothing is gold.
    const vals = Array.from({ length: 200 }, () => 30);
    expect(goldDays(vals, 0, 199).every((g) => g === 0)).toBe(true);
  });

  it("never changes a day's gold when later days arrive", () => {
    const full = buildModel(historyProps(700, 10, 3));
    const early = buildModel({
      ...historyProps(700, 10, 3),
      days: historyProps(700, 10, 3).days.slice(0, 500),
      today: isoAt(FIXTURE_START, 499),
    });
    expect(Array.from(early.gold)).toEqual(Array.from(full.gold.slice(0, 500)));
  });
});

describe("modes", () => {
  it("counts commits alone in Commits mode, from before joining", () => {
    // Joined on day 3; commits on day 1 (imported history) and day 4.
    const p = propsFrom(
      [
        [0, 0, 0, 0, 0, 0],
        [0, 0, 0, 0, 0, 4],
        [0, 0, 0, 0, 0, 0],
        [2, 1, 1, 1, 1, 0],
        [1, 0, 0, 0, 0, 3],
      ],
      { joinIndex: 3 },
    );
    const a = buildModel(p);
    const c = buildModel(p, "commits");
    expect(Array.from(a.vals)).toEqual([0, 0, 0, 4, 1]);
    expect(Array.from(c.vals)).toEqual([0, 4, 0, 0, 3]);
    expect([a.from, c.from]).toEqual([3, 0]);
    const w = windowAt(c, 1e9);
    expect(headline(c, w)).toBe("7 commits in the last year");
    expect(dayDetail(c.days[1], 4, "commits")).toBe("4 commits on default branches");
    // Deep stacks are Activity's alone.
    expect(inPattern(a, "deep", 3)).toBe(true);
    expect(inPattern(c, "deep", 3)).toBe(false);
    expect(patternCounts(c, w).deep).toBe(0);
  });

  it("reads a five-entry day from an older server as no commits", () => {
    const c = buildModel(propsFrom([[1, 0, 0, 0, 0]]), "commits");
    expect(c.vals[0]).toBe(0);
  });

  it("starts Activity's timeline at joining and Commits' at the start", () => {
    const p = withCommits(historyProps(653, 65));
    expect(buildModel(p).firstWeek).toBe(9);
    expect(buildModel(p, "commits").firstWeek).toBe(0);
  });
});

describe("streaks", () => {
  // Weeks of [Sun, Mon, Tue, Wed, Thu, Fri, Sat].
  const weeks = (...ws: number[][]) => ws.flat();

  it("skips weekends without breaking a run", () => {
    const vals = weeks([0, 1, 1, 1, 1, 1, 0], [0, 1, 1, 0, 1, 0, 0]);
    expect(weekdayRuns(vals, vals.length - 1)).toEqual([
      { s: 1, e: 9, n: 7 },
      { s: 11, e: 11, n: 1 },
    ]);
  });

  it("counts weekend work toward nothing", () => {
    const vals = weeks([5, 0, 0, 0, 0, 0, 5]);
    expect(weekdayRuns(vals, 6)).toEqual([]);
  });

  it("keeps the run going when today has nothing yet", () => {
    const vals = weeks([0, 1, 1, 0]);
    const runs = weekdayRuns(vals, 3);
    expect(runs).toEqual([{ s: 1, e: 2, n: 2 }]);
    expect(currentRun(runs, 3)).toEqual(runs[0]);
  });

  it("carries the current streak over the weekend", () => {
    // Mon..Fri, then today is the next Monday with nothing yet.
    const vals = weeks([0, 1, 1, 1, 1, 1, 0], [0, 0]);
    const runs = weekdayRuns(vals, 8);
    expect(currentRun(runs, 8)).toEqual({ s: 1, e: 5, n: 5 });
    // A missed Monday ends it.
    const missed = weeks([0, 1, 1, 1, 1, 1, 0], [0, 0, 0]);
    expect(currentRun(weekdayRuns(missed, 9), 9)).toBeNull();
  });
});

describe("patterns", () => {
  it("finds full weeks, weekends, deep stacks and comebacks", () => {
    const days: Array<number | DayTuple> = [
      2,
      1,
      1,
      1,
      1,
      [1, 0, 0, 0, 1],
      3, // a full week with a deep stack and a Saturday
      ...Array.from({ length: 15 }, () => 0),
      4, // index 22: back after 15 days
    ];
    const m = buildModel(propsFrom(days));
    expect(inPattern(m, "fullweek", MON)).toBe(true);
    expect(inPattern(m, "fullweek", 0)).toBe(false);
    expect(inPattern(m, "weekend", 6)).toBe(true);
    expect(inPattern(m, "weekend", 0)).toBe(true);
    expect(inPattern(m, "deep", 5)).toBe(true);
    expect(inPattern(m, "comeback", 22)).toBe(true);
    expect(m.gap[22]).toBe(15);
    // The break before the comeback, and nothing else.
    expect(Array.from(m.breakDay.slice(6, 23))).toEqual([0, ...Array(15).fill(1), 0]);
    expect(inPattern(m, "streak", 3)).toBe(true);
    const w = windowAt(m, 99);
    expect(patternCounts(m, w)).toEqual({
      gold: 0,
      streak: 1,
      fullweek: 1,
      weekend: 2,
      deep: 1,
      comeback: 1,
    });
    expect(dayTags(m, 22, 22).map((t) => t.text)).toEqual([
      "Best day in view",
      "Back after 15 days",
    ]);
    expect(dayTags(m, 3, 22).map((t) => t.text)).toEqual(["Weekday 3 of 5 in a row", "Full week"]);
  });

  it("does not count the quiet stretch right after joining as a comeback gap from pre-join", () => {
    const m = buildModel(propsFrom([0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1], { joinIndex: 5 }));
    expect(m.gap[10]).toBe(5);
    expect(inPattern(m, "comeback", 10)).toBe(false);
  });
});

describe("windows", () => {
  it("clamps to a 53-week window that ends at today's week", () => {
    const m = buildModel(historyProps(653, 65));
    expect(m.weeks).toBe(94);
    const live = windowAt(m, 1e9);
    expect(live).toMatchObject({ endWeek: 93, ws: 41, live: true, hi: 652 });
    // Activity's history starts at the join week (day 65, week 9).
    expect(m.firstWeek).toBe(9);
    const first = windowAt(m, -5);
    expect(first).toMatchObject({ endWeek: 61, ws: 9, lo: 63, hi: 61 * 7 + 6, live: false });
    expect(headline(m, first)).toMatch(/^[\d,]+ contributions from Mar 2025 to Mar 2026$/);
    expect(headline(m, live)).toMatch(/in the last year$/);
  });

  it("pads a short history on the left", () => {
    const m = buildModel(propsFrom([0, 1, 2], { joinIndex: 1 }));
    const w = windowAt(m, 0);
    expect(w).toMatchObject({ endWeek: 0, ws: -52, live: true, hi: 2 });
    expect(windowTotal(m, w)).toBe(3);
    expect(bestDay(m, w)).toBe(2);
    expect(headline(m, w)).toBe("3 contributions in the last year");
  });
});

describe("copy", () => {
  it("describes a day", () => {
    expect(dayDetail([1, 2, 3, 0, 0], 6)).toBe("1 push, 2 landed, 3 approved");
    expect(dayDetail([4, 0, 0, 0, 0], 4)).toBe("4 pushes, 0 landed, 0 approved");
    expect(dayDetail([0, 0, 0, 0, 0], 0)).toBe("A quiet day.");
  });

  it("explains a gold day in its tooltip tag", () => {
    const m = buildModel(historyProps());
    const g = m.gold.indexOf(1);
    expect(g).toBeGreaterThan(0);
    expect(dayTags(m, g, -1)[0].text).toBe("Gold day: top 5% of your past year");
    expect(dayTags(m, g, -1, false)[0].text).toBe("Gold day: top 5% of their past year");
  });

  it("summarizes the current streak", () => {
    // Two weeks: a 5-day run, then Mon..Wed with today (Wed) active.
    const vals = [0, 1, 1, 1, 1, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 1, 1];
    const m = buildModel(propsFrom(vals));
    expect(streakSummary(m, true)).toEqual({
      days: 3,
      since: "Since Jan 13",
      vs: "3 more days to beat your best of 5",
      stage: 0,
    });
    expect(streakSummary(m, false).vs).toBe("3 more days to beat their best of 5");
  });

  it("handles a streak that started today and an empty history", () => {
    const m = buildModel(propsFrom([0, 1]));
    expect(streakSummary(m, true)).toEqual({
      days: 1,
      since: "Started today",
      vs: "This is your longest streak.",
      stage: 0,
    });
    const empty = buildModel(propsFrom([0, 0]));
    expect(streakSummary(empty, true)).toEqual({
      days: 0,
      since: "",
      vs: "",
      stage: 0,
    });
  });

  it("groups thousands without Intl", () => {
    for (const n of [0, 7, 999, 1000, 12345, 999999, 1000000, 1234567890, -4321]) {
      expect(thousands(n)).toBe(n.toLocaleString("en-US"));
    }
    expect(contributions(1)).toBe("1 contribution");
    expect(contributions(12345)).toBe("12,345 contributions");
  });

  it("sums up the live year for the collapsed bar", () => {
    // Sun..Sat weeks from Sun Dec 29 2024: a quiet week, then Mon..Fri
    // with a 9 on Wednesday, a busy Saturday, then Mon..Tue.
    const vals = [0, 0, 0, 0, 0, 0, 0, 0, 1, 2, 9, 2, 1, 5, 0, 1, 3];
    const m = buildModel(propsFrom(vals));
    const s = yearStats(m);
    // Wednesday Jan 8: Tuesday's 2 + 3 lose to Wednesday's 9.
    expect(s).toEqual({ best: 10, bestCount: 9, longest: 7, busiest: 3, gold: s.gold });
    expect(bestDayText(m, s)).toBe("9 on Jan 8");
    expect(DAY_NAMES[s.busiest]).toBe("Wednesday");
    expect(s.gold).toBe(patternCounts(m, windowAt(m, 1e9)).gold);
  });

  it("counts only the live year, and handles an empty one", () => {
    // Over a year back: a 30 and a 12-weekday run, then a quiet year with
    // a 3-weekday run at the end.
    const old = Array.from({ length: 21 }, (_, i) =>
      i % 7 === 0 || i % 7 === 6 ? 0 : i === 3 ? 30 : 1,
    );
    const quiet = Array.from({ length: 371 }, () => 0);
    const vals = [...old, ...quiet, 0, 1, 1, 1];
    const m = buildModel(propsFrom(vals));
    const s = yearStats(m);
    expect(s.bestCount).toBe(1);
    expect(s.longest).toBe(3);
    expect(s.busiest).toBe(1);
    const empty = buildModel(propsFrom([0, 0, 0]));
    const e = yearStats(empty);
    expect(e).toEqual({ best: -1, bestCount: 0, longest: 0, busiest: -1, gold: 0 });
    expect(bestDayText(empty, e)).toBe("None");
  });

  it("stages the streak glow at 5, 10, 20 and 40 weekdays", () => {
    const at = (n: number) => streakStage(n);
    expect([0, 1, 4].map(at)).toEqual([0, 0, 0]);
    expect([5, 9].map(at)).toEqual([1, 1]);
    expect([10, 19].map(at)).toEqual([2, 2]);
    expect([20, 39].map(at)).toEqual([3, 3]);
    expect([40, 41, 400].map(at)).toEqual([4, 4, 4]);
  });

  it("stages the owner's current streak, which weekends neither count nor break", () => {
    // Sun..Sat weeks. Mon..Fri active, an idle weekend, then Mon..Thu: 9
    // weekdays in a row, still stage 1. Friday makes 10: stage 2.
    const week = [0, 1, 1, 1, 1, 1, 0];
    const nine = buildModel(propsFrom([...week, 0, 1, 1, 1, 1]));
    expect(streakSummary(nine, false)).toMatchObject({ days: 9, stage: 1 });
    const ten = buildModel(propsFrom([...week, 0, 1, 1, 1, 1, 1]));
    expect(streakSummary(ten, false)).toMatchObject({ days: 10, stage: 2 });
    // Weekend days add nothing.
    const busyWeekend = buildModel(propsFrom([...week.slice(0, 6), 4, 4, 1, 1, 1]));
    expect(streakSummary(busyWeekend, true)).toMatchObject({ days: 8, stage: 1 });
    // A missed weekday ends it.
    const broken = buildModel(propsFrom([0, 1, 1, 1, 1, 0, 0, 0, 1, 1]));
    expect(streakSummary(broken, true)).toMatchObject({ days: 2, stage: 0 });
  });
});
