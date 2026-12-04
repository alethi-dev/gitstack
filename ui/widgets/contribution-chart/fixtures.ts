// Test fixtures for the contribution chart: props built from plain value
// arrays, and a seeded two-year history like the design mock's.
import type { ContributionChartProps, DayTuple } from "./model";

const MS_DAY = 86_400_000;

// A Sunday.
export const FIXTURE_START = "2024-12-29";

export function isoAt(start: string, i: number): string {
  const [y, m, d] = start.split("-").map(Number);
  return new Date(Date.UTC(y, m - 1, d) + i * MS_DAY).toISOString().slice(0, 10);
}

// propsFrom turns per-day totals into props: each total is all pushes,
// unless a full tuple is given.
export function propsFrom(
  days: Array<number | DayTuple>,
  opts: Partial<ContributionChartProps> & { joinIndex?: number } = {},
): ContributionChartProps {
  const start = opts.start ?? FIXTURE_START;
  const tuples = days.map((d): DayTuple => (typeof d === "number" ? [d, 0, 0, 0, 0] : d));
  return {
    handle: "ada",
    self: true,
    start,
    today: isoAt(start, tuples.length - 1),
    joined: isoAt(start, opts.joinIndex ?? 0),
    days: tuples,
    timeZone: "America/New_York",
    timeZoneURL: "",
    ...opts,
  };
}

// historyProps is a seeded, mock-like history: `n` days, joined at
// `join`, with weekly energy swings, quiet weekends, occasional big days
// and a two-week-plus break.
export function historyProps(n = 653, join = 65, seed = 20250304): ContributionChartProps {
  let s = seed >>> 0;
  const r = () => {
    s = (Math.imul(s, 1664525) + 1013904223) >>> 0;
    return s / 4294967296;
  };
  const days: DayTuple[] = [];
  let energy = 0.35;
  for (let i = 0; i < n; i++) {
    const dow = i % 7;
    if (dow === 0) {
      energy = Math.max(0.12, Math.min(1, energy + (r() - 0.45) * 0.5));
      if (r() < 0.06) energy = 0.03;
    }
    let lands = 0;
    let lgtms = 0;
    let pushes = 0;
    let deep = 0;
    if (i >= join) {
      const weekend = dow === 0 || dow === 6;
      if (r() < (weekend ? 0.2 : 0.3 + 0.65 * energy)) {
        lands = Math.floor(r() * 5 * energy + (r() < 0.12 ? r() * 10 : 0));
        lgtms = Math.floor(r() * 4 * energy + (r() < 0.35 ? 1 : 0));
        pushes = lands + 1 + Math.floor(r() * 6 * energy);
      }
      if (lands >= 6 && r() < 0.5) deep = 1;
    }
    days.push([pushes, lands, lgtms, lands ? 1 : 0, deep]);
  }
  // A break: three quiet weeks, then a comeback.
  for (let i = n - 120; i < n - 99; i++) if (i >= join) days[i] = [0, 0, 0, 0, 0];
  days[n - 1] = [2, 1, 1, 1, 0];
  return {
    handle: "grindlemire",
    self: true,
    start: FIXTURE_START,
    today: isoAt(FIXTURE_START, n - 1),
    joined: isoAt(FIXTURE_START, join),
    days,
    timeZone: "America/New_York",
    timeZoneURL: "",
  };
}

// withCommits gives each day of p some commits (seeded): about as many as
// its pushes on an active day, now and then a few on a quiet one.
export function withCommits(p: ContributionChartProps, seed = 5): ContributionChartProps {
  let s = seed >>> 0;
  const r = () => {
    s = (Math.imul(s, 1664525) + 1013904223) >>> 0;
    return s / 4294967296;
  };
  return {
    ...p,
    days: p.days.map((d): DayTuple => {
      const c = d[0] > 0 ? Math.round(d[0] * (0.4 + 1.6 * r())) : r() < 0.05 ? 2 : 0;
      return [d[0], d[1], d[2], d[3], d[4], c];
    }),
  };
}
