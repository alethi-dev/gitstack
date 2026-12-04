// The contribution chart's data model: everything derived from the props
// once per mount (levels, gold days, weekday streaks, pattern membership,
// weekly sums), plus the per-window queries the chart runs as the year
// window moves. Pure functions, no DOM; the components only read this.
//
// Dates: the props are the owner's local calendar dates. Every day is an
// index from props.start (a Sunday), so the day of week is index % 7 and
// calendar dates come from UTC arithmetic on an epoch-day count. The
// viewer's time zone never enters into it.

// One day: [pushes, lands, approvals, stacks, deepStacks, commits]. A
// server from before commits sends five.
export type DayTuple = [number, number, number, number, number, number?];

// What the chart counts: Activity (pushes + lands + approvals) or Commits
// (the owner's commits on default branches). The two are never added.
export type Mode = "activity" | "commits";

// The island's props (the server's views contract).
export interface ContributionChartProps {
  handle: string;
  self: boolean;
  start: string;
  today: string;
  joined: string;
  days: DayTuple[];
  // The mode the chart opens on, the owner's setting; absent is Activity.
  mode?: Mode;
  timeZone: string;
  timeZoneURL: string;
}

// A run of weekdays with contributions, as day indexes [s, e] and its
// weekday count n.
export interface Run {
  s: number;
  e: number;
  n: number;
}

export type PatternKind = "gold" | "streak" | "fullweek" | "weekend" | "deep" | "comeback";

export const PATTERN_KINDS: PatternKind[] = [
  "gold",
  "streak",
  "fullweek",
  "weekend",
  "deep",
  "comeback",
];

// The weeks a window shows (GitHub's 53 columns).
export const WINDOW_WEEKS = 53;
// Gold days. A day is gold when it reaches max(p95, p75 + 1, GOLD_FLOOR)
// of the active days in the 365 days up to it. A history needs a warm-up
// before that means anything: it ends on the first day E with at least
// GOLD_MIN_ACTIVE active days in that window and GOLD_MIN_SPAN calendar
// days since the first active day. Until E nothing is gold; at E the whole
// warm-up is judged at once, each day against all of it (so a ramp-up does
// not gild every day that beats the thin days before it, and the best
// early days still count). GOLD_FLOOR keeps small days from ever turning
// gold.
export const GOLD_MIN_ACTIVE = 60;
export const GOLD_MIN_SPAN = 90;
export const GOLD_FLOOR: Record<Mode, number> = { activity: 10, commits: 6 };
export const GOLD_WINDOW_DAYS = 365;
// A streak pattern is this many weekdays in a row.
export const STREAK_MIN = 5;
// A comeback is the first contribution after this many days without one.
export const COMEBACK_GAP = 14;

export interface Model {
  mode: Mode;
  // Epoch day (days since 1970-01-01) of index 0.
  start: number;
  // Index of the owner's today; the last day.
  today: number;
  // Index of the join date; may be < 0 (joined before start).
  join: number;
  // First day that counts: max(0, join) for Activity; 0 for Commits,
  // whose imported history can predate joining.
  from: number;
  // The first week of the mode's history, where the timeline starts:
  // Activity's year before today or its join week, Commits' start.
  firstWeek: number;
  days: DayTuple[];
  vals: Int32Array;
  // Quartile thresholds of the nonzero days since joining.
  thresholds: [number, number, number];
  levels: Uint8Array;
  gold: Uint8Array;
  runs: Run[];
  // runs index of the run covering each day, or -1.
  runAt: Int32Array;
  // Days with no contribution immediately before each day, since joining.
  gap: Int32Array;
  // The quiet days before each comeback: the break a comeback ends.
  breakDay: Uint8Array;
  // Whole weeks (by week index) with all five weekdays active.
  fullWeek: Uint8Array;
  weeks: number;
  weekSums: Int32Array;
  // prefix[i] = sum of vals[0..i-1], for window totals.
  prefix: Float64Array;
  longest: number;
  current: Run | null;
}

// --- dates ---

const MS_DAY = 86_400_000;
export const MONTHS = [
  "Jan",
  "Feb",
  "Mar",
  "Apr",
  "May",
  "Jun",
  "Jul",
  "Aug",
  "Sep",
  "Oct",
  "Nov",
  "Dec",
];

// epochDay parses YYYY-MM-DD into days since 1970-01-01.
export function epochDay(s: string): number {
  const [y, m, d] = s.split("-").map(Number);
  return Math.round(Date.UTC(y, (m || 1) - 1, d || 1) / MS_DAY);
}

export interface CivilDate {
  y: number;
  m: number; // 0-based
  d: number;
}

export function civil(epoch: number): CivilDate {
  const t = new Date(epoch * MS_DAY);
  return { y: t.getUTCFullYear(), m: t.getUTCMonth(), d: t.getUTCDate() };
}

export function dateAt(model: Pick<Model, "start">, i: number): CivilDate {
  return civil(model.start + i);
}

// "Mar 4, 2025"
export function fmtLong(c: CivilDate): string {
  return `${MONTHS[c.m]} ${c.d}, ${c.y}`;
}

// "Mar 4"
export function fmtShort(c: CivilDate): string {
  return `${MONTHS[c.m]} ${c.d}`;
}

// "Mar 2025"
export function fmtMonthYear(c: CivilDate): string {
  return `${MONTHS[c.m]} ${c.y}`;
}

export const isWeekend = (i: number) => i % 7 === 0 || i % 7 === 6;

// thousands groups a whole number's digits with commas ("12,345"), as
// en-US formatting would, without loading Intl on the mount path.
export function thousands(n: number): string {
  const s = String(Math.abs(Math.trunc(n)));
  let out = "";
  for (let k = s.length; k > 0; k -= 3) out = s.slice(Math.max(0, k - 3), k) + (out && `,${out}`);
  return n < 0 ? `-${out}` : out;
}

// noun is what the mode counts, for n of them.
export function noun(mode: Mode, n: number): string {
  if (mode === "commits") return n === 1 ? "commit" : "commits";
  return n === 1 ? "contribution" : "contributions";
}

export function contributions(n: number, mode: Mode = "activity"): string {
  return `${thousands(n)} ${noun(mode, n)}`;
}

// --- quantiles and levels ---

// quantile reads the p-quantile of an ascending array the way the design
// does: the element at floor(p * len), clamped.
export function quantile(sorted: ArrayLike<number>, p: number): number {
  if (sorted.length === 0) return 0;
  return sorted[Math.min(sorted.length - 1, Math.floor(p * sorted.length))];
}

// levelThresholds returns the 25/50/75% quantiles of the nonzero values in
// vals[from..to].
export function levelThresholds(
  vals: ArrayLike<number>,
  from: number,
  to: number,
): [number, number, number] {
  const nz: number[] = [];
  for (let i = Math.max(0, from); i <= to; i++) if (vals[i] > 0) nz.push(vals[i]);
  nz.sort((a, b) => a - b);
  return [quantile(nz, 0.25), quantile(nz, 0.5), quantile(nz, 0.75)];
}

export function levelOf(v: number, t: [number, number, number]): number {
  if (v <= 0) return 0;
  if (v <= t[0]) return 1;
  if (v <= t[1]) return 2;
  if (v <= t[2]) return 3;
  return 4;
}

// --- gold ---

function lowerBound(a: number[], v: number): number {
  let lo = 0;
  let hi = a.length;
  while (lo < hi) {
    const mid = (lo + hi) >> 1;
    if (a[mid] < v) lo = mid + 1;
    else hi = mid;
  }
  return lo;
}

// goldThreshold is the bar a day must reach against the sorted active
// days `sorted`.
function goldThreshold(sorted: ArrayLike<number>, floor: number): number {
  return Math.max(quantile(sorted, 0.95), quantile(sorted, 0.75) + 1, floor);
}

// goldDays marks the gold days of vals[from..to] (see GOLD_MIN_ACTIVE).
// Before the warm-up ends nothing is gold; on its last day E every day
// from the first active one through E is judged against all of their
// active days at once; after E each day is judged against the active days
// in the 365 days up to it. Gold is never taken back, and later days never
// change an earlier day's (a warm-up day's is decided at E). One pass with
// a sorted sliding window, O(N * W) moves at worst with W <= 365, plus one
// sort of the warm-up.
export function goldDays(
  vals: ArrayLike<number>,
  from: number,
  to: number,
  floor = GOLD_FLOOR.activity,
): Uint8Array {
  const out = new Uint8Array(Math.max(0, to + 1));
  const win: number[] = [];
  const start = Math.max(0, from);
  let first = -1;
  let warm = true;
  for (let i = start; i <= to; i++) {
    if (vals[i] > 0) {
      win.splice(lowerBound(win, vals[i]), 0, vals[i]);
      if (first < 0) first = i;
    }
    const drop = i - GOLD_WINDOW_DAYS;
    if (drop >= start && vals[drop] > 0) win.splice(lowerBound(win, vals[drop]), 1);
    if (warm) {
      if (first < 0 || win.length < GOLD_MIN_ACTIVE || i - first < GOLD_MIN_SPAN) continue;
      // E: judge the whole warm-up as one set.
      warm = false;
      const all: number[] = [];
      for (let j = first; j <= i; j++) if (vals[j] > 0) all.push(vals[j]);
      all.sort((a, b) => a - b);
      const th = goldThreshold(all, floor);
      for (let j = first; j <= i; j++) if (vals[j] >= th) out[j] = 1;
      continue;
    }
    if (vals[i] >= goldThreshold(win, floor)) out[i] = 1;
  }
  return out;
}

// --- streaks ---

// weekdayRuns finds runs of weekdays with contributions. Saturdays and
// Sundays neither count nor break a run; today with nothing yet does not
// break the run in progress.
export function weekdayRuns(vals: ArrayLike<number>, today: number): Run[] {
  const runs: Run[] = [];
  let run: Run | null = null;
  for (let i = 0; i <= today; i++) {
    if (isWeekend(i)) continue;
    if (vals[i] > 0) {
      if (!run) run = { s: i, e: i, n: 1 };
      else {
        run.e = i;
        run.n++;
      }
    } else if (run && i < today) {
      runs.push(run);
      run = null;
    }
  }
  if (run) runs.push(run);
  return runs;
}

// currentRun is the last run when it reaches today or the most recent
// weekday before today.
export function currentRun(runs: Run[], today: number): Run | null {
  const last = runs[runs.length - 1];
  if (!last) return null;
  let prev = today - 1;
  while (prev >= 0 && isWeekend(prev)) prev--;
  return last.e >= prev ? last : null;
}

// weekdaysIn counts the weekdays in [a, b].
export function weekdaysIn(a: number, b: number): number {
  let n = 0;
  for (let k = a; k <= b; k++) if (!isWeekend(k)) n++;
  return n;
}

// --- model ---

const NO_DAY: DayTuple = [0, 0, 0, 0, 0, 0];

// buildModel derives everything one mode draws. Activity counts pushes,
// lands and approvals from joining on; Commits counts commits from the
// first day, since an imported repo's history can predate joining.
export function buildModel(p: ContributionChartProps, mode: Mode = "activity"): Model {
  const start = epochDay(p.start);
  const today = Math.max(0, epochDay(p.today) - start);
  const join = epochDay(p.joined) - start;
  const commits = mode === "commits";
  const from = commits ? 0 : Math.max(0, join);
  const n = today + 1;
  const days: DayTuple[] = [];
  const vals = new Int32Array(n);
  for (let i = 0; i < n; i++) {
    const d = p.days[i] ?? NO_DAY;
    days.push(d);
    vals[i] = commits ? (d[5] ?? 0) : i < from ? 0 : d[0] + d[1] + d[2];
  }

  const thresholds = levelThresholds(vals, from, today);
  const levels = new Uint8Array(n);
  for (let i = 0; i < n; i++) levels[i] = levelOf(vals[i], thresholds);

  const runs = weekdayRuns(vals, today);
  const runAt = new Int32Array(n).fill(-1);
  runs.forEach((r, k) => {
    for (let i = r.s; i <= r.e; i++) if (!isWeekend(i)) runAt[i] = k;
  });

  const gap = new Int32Array(n);
  for (let i = from + 1; i < n; i++) gap[i] = vals[i - 1] === 0 ? gap[i - 1] + 1 : 0;

  const breakDay = new Uint8Array(n);
  for (let i = from + COMEBACK_GAP; i < n; i++) {
    if (vals[i] > 0 && gap[i] >= COMEBACK_GAP) breakDay.fill(1, i - gap[i], i);
  }

  const weeks = Math.floor(today / 7) + 1;
  const fullWeek = new Uint8Array(weeks);
  const weekSums = new Int32Array(weeks);
  for (let w = 0; w < weeks; w++) {
    let all = w * 7 + 5 <= today;
    for (let k = 1; k <= 5 && all; k++) if (vals[w * 7 + k] <= 0) all = false;
    fullWeek[w] = all ? 1 : 0;
    for (let k = 0; k < 7; k++) {
      const i = w * 7 + k;
      if (i <= today) weekSums[w] += vals[i];
    }
  }

  const prefix = new Float64Array(n + 1);
  for (let i = 0; i < n; i++) prefix[i + 1] = prefix[i] + vals[i];

  return {
    mode,
    start,
    today,
    join,
    from,
    firstWeek: commits ? 0 : Math.floor(Math.max(0, Math.min(join, today - 364)) / 7),
    days,
    vals,
    thresholds,
    levels,
    gold: goldDays(vals, from, today, GOLD_FLOOR[mode]),
    runs,
    runAt,
    gap,
    breakDay,
    fullWeek,
    weeks,
    weekSums,
    prefix,
    longest: runs.reduce((a, r) => Math.max(a, r.n), 0),
    current: currentRun(runs, today),
  };
}

// --- patterns ---

export function isActive(m: Model, i: number): boolean {
  return i >= m.from && i <= m.today && m.vals[i] > 0;
}

export function isComeback(m: Model, i: number): boolean {
  return isActive(m, i) && i >= m.from + COMEBACK_GAP && m.gap[i] >= COMEBACK_GAP;
}

export function inPattern(m: Model, kind: PatternKind, i: number): boolean {
  if (i < 0 || i > m.today) return false;
  const dow = i % 7;
  switch (kind) {
    case "gold":
      return m.gold[i] === 1;
    case "streak": {
      const k = m.runAt[i];
      return k >= 0 && m.runs[k].n >= STREAK_MIN;
    }
    case "fullweek":
      return m.fullWeek[Math.floor(i / 7)] === 1 && dow >= 1 && dow <= 5;
    case "weekend":
      return isActive(m, i) && (dow === 0 || dow === 6);
    case "deep":
      return m.mode === "activity" && i >= m.from && m.days[i][4] > 0;
    case "comeback":
      return isComeback(m, i);
  }
}

// --- windows ---

export interface Window {
  endWeek: number;
  // First week shown; negative when the history is shorter than a year.
  ws: number;
  // Day range [lo, hi] the window covers, hi clamped to today.
  lo: number;
  hi: number;
  live: boolean;
}

export function maxEndWeek(m: Model): number {
  return m.weeks - 1;
}

export function minEndWeek(m: Model): number {
  return Math.min(m.firstWeek + WINDOW_WEEKS - 1, maxEndWeek(m));
}

export function clampEnd(m: Model, w: number): number {
  return Math.max(minEndWeek(m), Math.min(maxEndWeek(m), Math.round(w)));
}

export function windowAt(m: Model, endWeek: number): Window {
  const end = clampEnd(m, endWeek);
  const ws = end - (WINDOW_WEEKS - 1);
  return {
    endWeek: end,
    ws,
    lo: ws * 7,
    hi: Math.min(end * 7 + 6, m.today),
    live: end === maxEndWeek(m),
  };
}

export function windowTotal(m: Model, w: Window): number {
  const a = Math.max(w.lo, m.from);
  if (a > w.hi) return 0;
  return m.prefix[w.hi + 1] - m.prefix[a];
}

// bestDay is the first day with the most contributions in the window, or -1
// when the window has none.
export function bestDay(m: Model, w: Window): number {
  let best = -1;
  for (let i = Math.max(w.lo, m.from); i <= w.hi; i++) {
    if (best < 0 || m.vals[i] > m.vals[best]) best = i;
  }
  return best >= 0 && m.vals[best] > 0 ? best : -1;
}

export function headline(m: Model, w: Window): string {
  return `${contributions(windowTotal(m, w), m.mode)} ${headlineTail(m, w)}`;
}

// headlineTail is the headline after its count and noun.
export function headlineTail(m: Model, w: Window): string {
  return w.live ? "in the last year" : `from ${rangeText(m, w)}`;
}

export function rangeText(m: Model, w: Window): string {
  return `${fmtMonthYear(dateAt(m, Math.max(w.lo, 0)))} to ${fmtMonthYear(dateAt(m, w.hi))}`;
}

// patternCounts counts each pattern in the window: days for most, runs for
// streaks, weeks for full weeks.
export function patternCounts(m: Model, w: Window): Record<PatternKind, number> {
  const lo = Math.max(w.lo, m.from);
  const counts: Record<PatternKind, number> = {
    gold: 0,
    streak: 0,
    fullweek: 0,
    weekend: 0,
    deep: 0,
    comeback: 0,
  };
  for (let i = lo; i <= w.hi; i++) {
    if (m.gold[i]) counts.gold++;
    if (inPattern(m, "weekend", i)) counts.weekend++;
    if (inPattern(m, "deep", i)) counts.deep++;
    if (isComeback(m, i)) counts.comeback++;
  }
  counts.streak = m.runs.filter((r) => r.n >= STREAK_MIN && r.e >= lo && r.s <= w.hi).length;
  for (let wk = 0; wk < m.weeks; wk++) {
    const mon = wk * 7 + 1;
    if (m.fullWeek[wk] && mon >= lo && mon <= w.hi) counts.fullweek++;
  }
  return counts;
}

// --- tooltip ---

export type TagTone = "gold" | "plain" | "blue";

export interface Tag {
  text: string;
  tone: TagTone;
}

export function dayDetail(d: DayTuple, v: number, mode: Mode = "activity"): string {
  if (v === 0) return "A quiet day.";
  if (mode === "commits") return `${v} ${v === 1 ? "commit" : "commits"} on default branches`;
  return `${d[0]} ${d[0] === 1 ? "push" : "pushes"}, ${d[1]} landed, ${d[2]} approved`;
}

// dayTags lists what is notable about day i; `best` is the best day in
// view, `self` whether the viewer owns the chart (for "your"/"their").
export function dayTags(m: Model, i: number, best: number, self = true): Tag[] {
  const tags: Tag[] = [];
  if (i === best) tags.push({ text: "Best day in view", tone: "gold" });
  else if (m.gold[i]) {
    tags.push({ text: `Gold day: top 5% of ${self ? "your" : "their"} past year`, tone: "gold" });
  }
  const k = m.runAt[i];
  if (k >= 0 && m.runs[k].n >= 2) {
    const r = m.runs[k];
    tags.push({ text: `Weekday ${weekdaysIn(r.s, i)} of ${r.n} in a row`, tone: "plain" });
  }
  if (inPattern(m, "fullweek", i)) tags.push({ text: "Full week", tone: "blue" });
  if (inPattern(m, "weekend", i)) tags.push({ text: "Weekend", tone: "blue" });
  if (inPattern(m, "deep", i)) tags.push({ text: "Deep stack", tone: "blue" });
  if (isComeback(m, i)) tags.push({ text: `Back after ${m.gap[i]} days`, tone: "blue" });
  return tags;
}

// --- the collapsed bar's year stats ---

export const DAY_NAMES = [
  "Sunday",
  "Monday",
  "Tuesday",
  "Wednesday",
  "Thursday",
  "Friday",
  "Saturday",
] as const;

export interface YearStats {
  // The live year's best day (-1 when it has no contributions) and its
  // count.
  best: number;
  bestCount: number;
  // The longest weekday streak that reaches into the year, in weekdays.
  longest: number;
  // The day of the week with the most contributions (0 is Sunday), or -1.
  busiest: number;
  gold: number;
}

// yearStats summarizes the live year (the window ending today) for the
// collapsed bar, from the figures the chart already has.
export function yearStats(m: Model): YearStats {
  const w = windowAt(m, maxEndWeek(m));
  const best = bestDay(m, w);
  let longest = 0;
  for (const r of m.runs) if (r.e >= w.lo && r.s <= w.hi) longest = Math.max(longest, r.n);
  const byDay = [0, 0, 0, 0, 0, 0, 0];
  for (let i = Math.max(w.lo, m.from); i <= w.hi; i++) byDay[i % 7] += m.vals[i];
  const top = Math.max(...byDay);
  return {
    best,
    bestCount: best >= 0 ? m.vals[best] : 0,
    longest,
    busiest: top > 0 ? byDay.indexOf(top) : -1,
    gold: patternCounts(m, w).gold,
  };
}

// bestDayText is the best day for the bar: "24 on Feb 7", or "None".
export function bestDayText(m: Model, s: YearStats): string {
  return s.best >= 0 ? `${s.bestCount} on ${fmtShort(dateAt(m, s.best))}` : "None";
}

// --- current streak ---

// The weekday lengths at which a current streak reaches each glow stage:
// 5 is stage 1, 10 stage 2, 20 stage 3, and 40 or more the gold top stage.
export const STREAK_STAGES = [STREAK_MIN, 10, 20, 40] as const;

export type StreakStage = 0 | 1 | 2 | 3 | 4;

// streakStage is the glow stage for a current streak of n weekdays: 0 (no
// glow) below STREAK_MIN.
export function streakStage(n: number): StreakStage {
  let stage = 0;
  for (const at of STREAK_STAGES) if (n >= at) stage++;
  return stage as StreakStage;
}

export interface StreakSummary {
  days: number;
  // When the streak started, for the header ("" without a streak).
  since: string;
  // How it compares with the longest streak.
  vs: string;
  stage: StreakStage;
}

export function streakSummary(m: Model, self: boolean): StreakSummary {
  const cur = m.current;
  const n = cur ? cur.n : 0;
  const longest = m.longest;
  let since = "";
  if (cur) since = cur.s === m.today ? "Started today" : `Since ${fmtShort(dateAt(m, cur.s))}`;
  let vs = "";
  if (longest > 0) {
    if (n >= longest) vs = `This is ${self ? "your" : "their"} longest streak.`;
    else {
      const more = longest - n + 1;
      vs = `${more} more ${more === 1 ? "day" : "days"} to beat ${self ? "your" : "their"} best of ${longest}`;
    }
  }
  return { days: n, since, vs, stage: streakStage(n) };
}
