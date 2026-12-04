import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen } from "@solidjs/testing-library";
import "@testing-library/jest-dom/vitest";

import { ContributionChart } from "./ContributionChart";
import { historyProps, propsFrom, withCommits } from "./fixtures";
import {
  buildModel,
  windowAt,
  windowTotal,
  contributions,
  yearStats,
  bestDayText,
  DAY_NAMES,
} from "./model";
import { CELL, STEP } from "./layout";
import contribCss from "../../styles/contrib.css?raw";
import { mount } from "./index";
import { syncTimeZone } from "./timezone";
import { collapsedCookie } from "./prefs";

// contrib.css's opacity rules, resolved the way a browser would (highest
// specificity, then the later rule), since jsdom does not run the cascade.
// The chart's dimming is all opacity, so this is what the viewer sees lit.
const opacityRules = Array.from(
  contribCss.replace(/\/\*[\s\S]*?\*\//g, "").matchAll(/([^{}]+)\{([^{}]*)\}/g),
).flatMap((rule, order) => {
  const value = /(?:^|;)\s*opacity:\s*([\d.]+)/.exec(rule[2]);
  if (!value) return [];
  return rule[1].split(",").map((sel) => ({ sel: sel.trim(), value: Number(value[1]), order }));
});
function specificity(sel: string): number {
  const s = sel.replace(/:not\(([^)]*)\)/g, " $1");
  const ids = (s.match(/#[\w-]+/g) ?? []).length;
  const classes = (s.match(/\.[\w-]+|\[[^\]]+\]|:(?!:)[\w-]+/g) ?? []).length;
  const types = (s.replace(/\[[^\]]+\]/g, "").match(/(?:^|[\s>+~])[a-z][\w-]*/gi) ?? []).length;
  return ids * 1e6 + classes * 1e3 + types;
}
function opacity(el: Element): number {
  let best: { spec: number; order: number; value: number } | null = null;
  for (const r of opacityRules) {
    if (!el.matches(r.sel)) continue;
    const spec = specificity(r.sel);
    if (!best || spec > best.spec || (spec === best.spec && r.order >= best.order)) {
      best = { spec, order: r.order, value: r.value };
    }
  }
  return best ? best.value : 1;
}
// dimmed: the element, or a group it sits in, is faded.
const dimmed = (el: Element | null): boolean =>
  !!el && el instanceof Element && (opacity(el) < 1 || dimmed(el.parentElement));
// cells counts the cells drawn by the paths matching sel: one subpath each.
const cells = (sel: string) =>
  Array.from(document.querySelectorAll(sel)).reduce(
    (n, p) => n + (p.getAttribute("d")?.match(/M/g)?.length ?? 0),
    0,
  );

// jsdom has no PointerEvent; without one, pointer events carry no clientX.
if (typeof window.PointerEvent === "undefined") {
  class PointerEventShim extends MouseEvent {
    pointerId: number;
    pointerType: string;
    constructor(type: string, init: PointerEventInit = {}) {
      super(type, init);
      this.pointerId = init.pointerId ?? 0;
      this.pointerType = init.pointerType ?? "mouse";
    }
  }
  window.PointerEvent = PointerEventShim as unknown as typeof PointerEvent;
}

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

const title = () => document.querySelector(".cc-title")!.textContent;
const cellsSvg = () => document.querySelector<SVGSVGElement>(".cc-cells")!;
const brush = () => screen.getByRole("slider", { name: "Visible year" });

describe("ContributionChart", () => {
  it("renders the last year, the timeline and the side cards", () => {
    const p = historyProps();
    const m = buildModel(p);
    render(() => <ContributionChart data={p} />);
    expect(title()).toBe(`${contributions(windowTotal(m, windowAt(m, 1e9)))} in the last year`);
    expect(screen.queryByRole("button", { name: "Back to today" })).toBeNull();
    // Every week of the history renders once: Activity's starts at the
    // join week.
    expect(cells(".cc-cells path")).toBe((m.weeks - m.firstWeek) * 7);
    // As a path per color class, not an element per day.
    expect(cellsSvg().querySelectorAll("path").length).toBeLessThanOrEqual(8);
    expect(brush()).toHaveAttribute("aria-valuenow", String(m.weeks - 1));
    expect(document.querySelector(".cc-head-streak")).toHaveTextContent("Current streak");
    expect(screen.getByText("last year")).toBeInTheDocument();
    expect(screen.getAllByRole("button", { pressed: false })).toHaveLength(6);
  });

  it("moves the window from the keyboard and comes back to today", () => {
    const p = historyProps();
    render(() => <ContributionChart data={p} />);
    const g = cellsSvg().querySelector("g")!;
    const live = g.getAttribute("transform");
    // The earliest window starts at the join week (9).
    fireEvent.keyDown(brush(), { key: "Home" });
    expect(title()).toMatch(/ from Mar 2025 to Mar 2026$/);
    expect(brush()).toHaveAttribute("aria-valuenow", "61");
    expect(g.getAttribute("transform")).toBe(`translate(${-9 * STEP} 0)`);
    expect(screen.getByText("in view")).toBeInTheDocument();
    fireEvent.keyDown(brush(), { key: "ArrowRight" });
    expect(brush()).toHaveAttribute("aria-valuenow", "62");
    expect(g.getAttribute("transform")).toBe(`translate(${-10 * STEP} 0)`);
    fireEvent.keyDown(brush(), { key: "PageDown" });
    expect(brush()).toHaveAttribute("aria-valuenow", "66");
    fireEvent.click(screen.getByRole("button", { name: "Back to today" }));
    expect(title()).toMatch(/in the last year$/);
    expect(g.getAttribute("transform")).toBe(live);
  });

  it("drags the window, one update per frame", () => {
    const frames: FrameRequestCallback[] = [];
    vi.spyOn(window, "requestAnimationFrame").mockImplementation((cb) => {
      frames.push(cb);
      return frames.length;
    });
    const p = historyProps();
    render(() => <ContributionChart data={p} />);
    const strip = document.querySelector<HTMLElement>(".cc-strip")!;
    const before = Number(brush().getAttribute("aria-valuenow"));
    // The strip is 846px for the 85 weeks since joining. Grab inside the
    // window.
    const m = buildModel(p);
    const pw = 846 / (m.weeks - m.firstWeek - (STEP - CELL) / STEP);
    const x0 = 846 - 20;
    fireEvent.pointerDown(strip, { clientX: x0, button: 0, pointerId: 1 });
    fireEvent.pointerMove(strip, { clientX: x0 - pw * 5, pointerId: 1 });
    fireEvent.pointerMove(strip, { clientX: x0 - pw * 10, pointerId: 1 });
    expect(frames).toHaveLength(1);
    expect(brush()).toHaveAttribute("aria-valuenow", String(before));
    frames[0](0);
    expect(brush()).toHaveAttribute("aria-valuenow", String(before - 10));
    fireEvent.pointerUp(strip, { pointerId: 1 });
    expect(strip).not.toHaveClass("cc-dragging");
  });

  it("shows a tooltip for the hovered day", () => {
    // Index 1 is Monday Dec 30, 2024.
    const p = propsFrom([0, [3, 1, 2, 1, 0], 0]);
    render(() => <ContributionChart data={p} />);
    // A short history pads the window: today's week is the last column.
    fireEvent.mouseMove(cellsSvg(), { clientX: 52 * STEP + 2, clientY: STEP + 2 });
    const tip = screen.getByRole("tooltip");
    expect(tip).toHaveTextContent("6 contributions");
    expect(tip).toHaveTextContent("Dec 30, 2024");
    expect(tip).toHaveTextContent("3 pushes, 1 landed, 2 approved");
    expect(tip).toHaveTextContent("Best day in view");
    fireEvent.mouseLeave(document.querySelector(".cc-grid")!);
    expect(screen.queryByRole("tooltip")).toBeNull();
  });

  it("keeps the timeline for a brand-new account, with the window over all of it", () => {
    const p = propsFrom([0, 0, 2, 1], { joinIndex: 2 });
    render(() => <ContributionChart data={p} />);
    expect(title()).toBe("3 contributions in the last year");
    expect(screen.getByText("Joined")).toBeInTheDocument();
    expect(document.querySelector(".cc-streak-n")).toHaveTextContent("2d");
    // The strip spans the grid, first week column to last, and the window
    // covers it: nothing to drag.
    const strip = document.querySelector<HTMLElement>(".cc-strip")!;
    expect(strip.style.width).toBe(`${53 * STEP - (STEP - CELL)}px`);
    expect(strip).toHaveClass("cc-fixed");
    expect(brush().style.left).toBe("0px");
    expect(parseFloat(brush().style.width)).toBeCloseTo(53 * STEP - (STEP - CELL));
    fireEvent.keyDown(brush(), { key: "ArrowLeft" });
    fireEvent.pointerDown(strip, { clientX: 10, button: 0, pointerId: 1 });
    expect(title()).toBe("3 contributions in the last year");
    expect(strip).not.toHaveClass("cc-dragging");
  });

  it("previews a pattern on hover and pins it on click", () => {
    const p = historyProps();
    render(() => <ContributionChart data={p} />);
    const weekends = screen.getByRole("button", { name: /Weekends/ });
    expect(weekends).toHaveAccessibleDescription("active on Saturday or Sunday");
    const rule = () => document.querySelector(".cc-rule")!.textContent || null;
    expect(rule()).toBeNull();
    fireEvent.mouseEnter(weekends);
    expect(cellsSvg()).toHaveAttribute("data-dim", "weekend");
    expect(rule()).toBe("Weekends: active on Saturday or Sunday");
    fireEvent.mouseLeave(weekends);
    expect(cellsSvg()).not.toHaveAttribute("data-dim");
    expect(rule()).toBeNull();
    fireEvent.click(weekends);
    expect(weekends).toHaveAttribute("aria-pressed", "true");
    expect(cellsSvg()).toHaveAttribute("data-dim", "weekend");
    // A pinned pattern keeps its rule up; previewing another swaps it in.
    const gold = screen.getByRole("button", { name: /Gold days/ });
    fireEvent.mouseEnter(gold);
    expect(rule()).toBe(
      "Gold days: busier than 95% of your active days in the year before, 10+ contributions",
    );
    fireEvent.mouseLeave(gold);
    expect(rule()).toBe("Weekends: active on Saturday or Sunday");
    fireEvent.click(weekends);
    expect(weekends).toHaveAttribute("aria-pressed", "false");
  });

  it("stacks colliding labels into a deck that fans out and spotlights", () => {
    // Joined on a Monday with a 9 that day, then a 5-weekday streak: the
    // join, best day and streak labels all collide.
    const p = propsFrom([0, 9, 1, 1, 1, 1, 0, 0, 1], { joinIndex: 1 });
    render(() => <ContributionChart data={p} />);
    const deck = document.querySelector<HTMLElement>(".cc-deck")!;
    expect(deck).not.toHaveClass("cc-open");
    const cards = deck.querySelectorAll<HTMLButtonElement>("button");
    expect(cards).toHaveLength(3);
    expect(deck).toHaveTextContent("+2");
    // Keyboard focus fans it out; a label spotlights its days.
    fireEvent.focus(cards[0]);
    expect(deck).toHaveClass("cc-open");
    expect(cards[0]).toHaveAttribute("aria-expanded", "true");
    expect(cellsSvg()).toHaveAttribute("data-dim", "spot");
    expect(cells(".cc-lit path")).toBeGreaterThan(0);
    fireEvent.keyDown(cards[0], { key: "Escape" });
    expect(deck).not.toHaveClass("cc-open");
    expect(cellsSvg()).not.toHaveAttribute("data-dim");
    // A click toggles it.
    fireEvent.click(cards[1]);
    expect(deck).toHaveClass("cc-open");
    fireEvent.click(cards[1]);
    expect(deck).not.toHaveClass("cc-open");
  });

  it("puts two colliding labels on either side of the grid", () => {
    const p = propsFrom([0, 9, 0], { joinIndex: 1 });
    render(() => <ContributionChart data={p} />);
    const pins = document.querySelectorAll<HTMLElement>(".cc-pin");
    expect(Array.from(pins, (b) => b.textContent)).toEqual(["Best day, 9", "Joined"]);
    expect(pins[0].style.top).toBe("167px");
    expect(pins[1].style.top).toBe("0px");
    fireEvent.mouseEnter(pins[0]);
    expect(cellsSvg()).toHaveAttribute("data-dim", "spot");
  });

  it("spotlights exactly a label's days, which no dimming rule reaches", () => {
    expect(opacityRules.some((r) => r.value < 1)).toBe(true);
    // A 5-weekday streak (indexes 1-5), and a best day weeks later.
    const p = propsFrom([0, 1, 1, 1, 1, 1, ...Array(10).fill(0), 9, 0]);
    render(() => <ContributionChart data={p} />);
    const streak = screen.getByRole("button", { name: /5-day streak/ });
    fireEvent.mouseEnter(streak);
    expect(cells(".cc-lit path")).toBe(5);
    const lit = Array.from(cellsSvg().querySelectorAll(".cc-lit path"));
    expect(lit.filter(dimmed)).toEqual([]);
    // Everything else fades, as one group.
    const base = cellsSvg().querySelector(".cc-base")!;
    expect(cells(".cc-base path")).toBeGreaterThan(300);
    expect(dimmed(base)).toBe(true);
    expect(Array.from(cellsSvg().querySelectorAll(".cc-fut")).some(dimmed)).toBe(false);
    fireEvent.mouseLeave(streak);
    expect(cells(".cc-lit path")).toBe(0);
    expect(dimmed(base)).toBe(false);
  });

  it("shows a comeback's break along with the return", () => {
    // Active Monday, then 16 quiet days, back on index 18.
    const p = propsFrom([0, 3, ...Array(16).fill(0), 2, 0]);
    render(() => <ContributionChart data={p} />);
    const back = screen.getByRole("button", { name: /Back after 16 days/ });
    fireEvent.mouseEnter(back);
    expect(cells(".cc-lit path")).toBe(17);
    expect(cells(".cc-lit .cc-break")).toBe(16);
    expect(Array.from(cellsSvg().querySelectorAll(".cc-lit path")).filter(dimmed)).toEqual([]);
    fireEvent.mouseLeave(back);
    // The Comebacks pattern keeps the break and the return lit.
    fireEvent.click(screen.getByRole("button", { name: /^Comebacks/ }));
    expect(cellsSvg()).toHaveAttribute("data-dim", "comeback");
    expect(cells(".cc-lit path")).toBe(17);
    expect(cells(".cc-lit .cc-break")).toBe(16);
    expect(Array.from(cellsSvg().querySelectorAll(".cc-lit path")).filter(dimmed)).toEqual([]);
    expect(dimmed(cellsSvg().querySelector(".cc-base")!)).toBe(true);
  });

  it("collapses to one row and remembers it in a cookie", () => {
    const cookies: string[] = [];
    vi.spyOn(document, "cookie", "set").mockImplementation((v) => void cookies.push(v));
    const p = historyProps();
    render(() => <ContributionChart data={p} />);
    const toggle = screen.getByRole("button", { name: "Hide contribution chart" });
    expect(toggle).toHaveAttribute("aria-expanded", "true");
    fireEvent.keyDown(brush(), { key: "Home" });
    fireEvent.click(toggle);
    expect(toggle).toHaveAttribute("aria-expanded", "false");
    expect(toggle).toHaveAccessibleName("Show contribution chart");
    expect(document.querySelector(".cc-card")).toHaveClass("cc-collapsed");
    // Collapsed, it is the year's total and the current streak.
    expect(title()).toMatch(/in the last year$/);
    expect(document.querySelector(".cc-head-streak")).toHaveTextContent("Current streak 1d");
    expect(cookies).toEqual([collapsedCookie(true, false)]);
    fireEvent.click(toggle);
    expect(document.querySelector(".cc-card")).not.toHaveClass("cc-collapsed");
    expect(cookies[1]).toBe(collapsedCookie(false, false));
  });

  it("toggles from a click anywhere on the header bar, but not from its buttons", () => {
    const cookies: string[] = [];
    vi.spyOn(document, "cookie", "set").mockImplementation((v) => void cookies.push(v));
    render(() => <ContributionChart data={{ ...historyProps(), collapsed: true }} />);
    const head = document.querySelector<HTMLElement>(".cc-head")!;
    const toggle = screen.getByRole("button", { name: "Show contribution chart" });
    fireEvent.click(document.querySelector(".cc-title")!);
    expect(toggle).toHaveAttribute("aria-expanded", "true");
    expect(cookies).toEqual([collapsedCookie(false, false)]);
    // Back to today acts for itself.
    fireEvent.keyDown(brush(), { key: "Home" });
    fireEvent.click(screen.getByRole("button", { name: "Back to today" }));
    expect(toggle).toHaveAttribute("aria-expanded", "true");
    expect(title()).toMatch(/in the last year$/);
    // A drag across the bar (selecting the headline) is not a click.
    fireEvent.pointerDown(head, { clientX: 10, clientY: 5 });
    fireEvent.click(head, { clientX: 80, clientY: 5 });
    expect(toggle).toHaveAttribute("aria-expanded", "true");
    // The chevron toggles once, not again through the bar.
    fireEvent.click(toggle);
    expect(toggle).toHaveAttribute("aria-expanded", "false");
    fireEvent.click(head);
    expect(toggle).toHaveAttribute("aria-expanded", "true");
  });

  it("keeps Back to today in its slot, shown only away from today", () => {
    render(() => <ContributionChart data={historyProps()} />);
    const today = document.querySelector(".cc-today")!;
    expect(today).not.toHaveClass("cc-today-on");
    expect(today).toBeDisabled();
    fireEvent.keyDown(brush(), { key: "Home" });
    // The same element: it fades in rather than mounting.
    expect(document.querySelector(".cc-today")).toBe(today);
    expect(today).toHaveClass("cc-today-on");
    expect(today).toBeEnabled();
    // Pressed from the keyboard, it hands focus to the window it moved.
    (today as HTMLElement).focus();
    fireEvent.click(today);
    expect(today).not.toHaveClass("cc-today-on");
    expect(brush()).toHaveFocus();
  });

  it("lays the strip's bars on the grid's rhythm, flush with its edges", () => {
    // Under a year of history: one bar per column, exactly under it.
    const p = propsFrom(Array.from({ length: 200 }, () => 3));
    render(() => <ContributionChart data={p} />);
    const xs = [
      ...document
        .querySelector(".cc-bars")!
        .getAttribute("d")!
        .matchAll(/M([\d.]+) [\d.]+h([\d.]+)/g),
    ].map((mm) => [Number(mm[1]), Number(mm[2])]);
    const m = buildModel(p);
    const last = xs[xs.length - 1];
    expect(last[0] + last[1]).toBeCloseTo(52 * STEP + CELL, 1);
    expect(last[1]).toBeCloseTo(CELL, 1);
    expect(xs[0][0]).toBeCloseTo((53 - m.weeks) * STEP, 1);
    // The live window's brush ends at the grid's right edge.
    const b = brush().style;
    expect(parseFloat(b.left) + parseFloat(b.width)).toBeCloseTo(52 * STEP + CELL, 1);
  });

  it("glows with the owner's current streak, for any viewer", () => {
    // weeks of Mon..Fri, ending on a Saturday: a run of 5 * weeks weekdays.
    const run = (weeks: number) =>
      propsFrom(Array.from({ length: 7 * weeks }, (_, i) => (i % 7 === 0 || i % 7 === 6 ? 0 : 2)));
    const stage = () => document.querySelector(".cc-card")!.getAttribute("data-stage");
    for (const [weeks, want] of [
      [1, "1"],
      [2, "2"],
      [4, "3"],
      [8, "4"],
    ] as const) {
      render(() => <ContributionChart data={{ ...run(weeks), self: false }} />);
      expect(stage()).toBe(want);
      expect(document.querySelector(".cc-streak-n")).toHaveTextContent(`${5 * weeks}d`);
      cleanup();
    }
    // Under five weekdays, or no streak at all: no glow.
    render(() => <ContributionChart data={propsFrom([0, 1, 1, 1, 1])} />);
    expect(stage()).toBeNull();
  });

  it("puts the current streak and its start in the header bar", () => {
    render(() => <ContributionChart data={propsFrom([0, 1, 1, 1, 1, 1, 0, 0, 1, 1])} />);
    const head = document.querySelector(".cc-head")!;
    expect(head.querySelector(".cc-since")).toHaveTextContent("Since Dec 30");
    expect(head.querySelector(".cc-head-streak-cur")).toHaveTextContent("Current streak 7d");
    // Collapsed, the header bar is all there is, and it keeps the streak.
    fireEvent.click(screen.getByRole("button", { name: "Hide contribution chart" }));
    expect(head.querySelector(".cc-head-streak-cur")).toHaveTextContent("Current streak 7d");
  });

  it("collapses to a bar with the live year's mini grid, months and stats", () => {
    const p = historyProps();
    const m = buildModel(p);
    render(() => <ContributionChart data={{ ...p, collapsed: true }} />);
    // The live year, a column a week, from the same cell classes.
    const cols = document.querySelectorAll(".cc-mini .cc-mcol");
    expect(cols).toHaveLength(53);
    expect(cells(".cc-mini path")).toBe(53 * 7);
    expect(cols[52].querySelector(".cc-fut")).not.toBeNull();
    expect(document.querySelectorAll(".cc-shut-months span").length).toBeGreaterThanOrEqual(11);
    const s = yearStats(m);
    const stats = document.querySelector(".cc-shut-stats")!;
    expect(stats).toHaveTextContent(`Best day${bestDayText(m, s)}${s.bestCount}`);
    expect(stats).toHaveTextContent(`Longest streak${s.longest}d`);
    expect(stats).toHaveTextContent(`Busiest day${DAY_NAMES[s.busiest]}`);
    expect(stats).toHaveTextContent(`Gold days${s.gold}`);
    expect(bestDayText(m, s)).toMatch(/^\d+ on [A-Z][a-z]{2} \d{1,2}$/);
  });

  it("morphs for a moment on toggle, and not at all with reduced motion", () => {
    vi.useFakeTimers();
    try {
      render(() => <ContributionChart data={historyProps()} />);
      const card = document.querySelector(".cc-card")!;
      fireEvent.click(screen.getByRole("button", { name: "Hide contribution chart" }));
      expect(card).toHaveClass("cc-collapsed", "cc-morph");
      vi.advanceTimersByTime(500);
      expect(card).not.toHaveClass("cc-morph");
      // jsdom has no matchMedia, and vitest 4 will not spy on a missing method.
      vi.stubGlobal("matchMedia", () => ({ matches: true }) as MediaQueryList);
      fireEvent.click(screen.getByRole("button", { name: "Show contribution chart" }));
      expect(card).not.toHaveClass("cc-collapsed");
      expect(card).not.toHaveClass("cc-morph");
    } finally {
      vi.useRealTimers();
    }
  });

  it("starts collapsed when the server says so", () => {
    render(() => <ContributionChart data={{ ...historyProps(), collapsed: true }} />);
    expect(document.querySelector(".cc-card")).toHaveClass("cc-collapsed");
    expect(screen.getByRole("button", { name: "Show contribution chart" })).toHaveAttribute(
      "aria-expanded",
      "false",
    );
  });
});

describe("mount", () => {
  it("replaces the server skeleton", () => {
    const el = document.createElement("div");
    el.innerHTML = '<div class="skeleton">loading</div>';
    document.body.append(el);
    const dispose = mount(el, historyProps(200, 10));
    expect(el.querySelector(".skeleton")).toBeNull();
    expect(el.querySelector(".cc-title")).not.toBeNull();
    dispose();
    el.remove();
  });
});

describe("collapsedCookie", () => {
  it("keeps the choice both ways for a year", () => {
    expect(collapsedCookie(true, true)).toBe(
      "gs_contrib_collapsed=1; Max-Age=31536000; Path=/; SameSite=Lax; Secure",
    );
    expect(collapsedCookie(true, false)).toBe(
      "gs_contrib_collapsed=1; Max-Age=31536000; Path=/; SameSite=Lax",
    );
    // Expanded is a choice too: the chart starts collapsed without one.
    expect(collapsedCookie(false, true)).toBe(
      "gs_contrib_collapsed=0; Max-Age=31536000; Path=/; SameSite=Lax; Secure",
    );
  });
});

describe("syncTimeZone", () => {
  const base = { self: true, timeZone: "America/New_York", timeZoneURL: "/settings/tz" };

  it("posts the browser zone once it differs from the stored one", () => {
    const meta = document.createElement("meta");
    meta.name = "csrf-token";
    meta.content = "tok";
    document.head.append(meta);
    const post = vi.fn().mockResolvedValue(new Response(null, { status: 204 }));
    expect(syncTimeZone(base, "Europe/Berlin", post)).toBe(true);
    expect(post).toHaveBeenCalledTimes(1);
    const [url, init] = post.mock.calls[0];
    expect(url).toBe("/settings/tz");
    expect(init.method).toBe("POST");
    expect(init.headers["X-CSRF-Token"]).toBe("tok");
    expect(JSON.parse(init.body)).toEqual({ timeZone: "Europe/Berlin" });
    meta.remove();
  });

  it("stays quiet for other viewers, a matching zone, or no endpoint", () => {
    const post = vi.fn();
    expect(syncTimeZone({ ...base, self: false }, "Europe/Berlin", post)).toBe(false);
    expect(syncTimeZone(base, "America/New_York", post)).toBe(false);
    expect(syncTimeZone({ ...base, timeZoneURL: "" }, "Europe/Berlin", post)).toBe(false);
    expect(post).not.toHaveBeenCalled();
  });

  it("skips Intl on a later visit at the offset it last matched", () => {
    localStorage.removeItem("gs_tz_checked");
    // vitest 4 constructs a spied class with the spy as new.target, which
    // leaves a native Intl.DateTimeFormat without its prototype methods, so
    // the spy constructs the real one itself.
    const RealDateTimeFormat = Intl.DateTimeFormat;
    const spy = vi.spyOn(Intl, "DateTimeFormat").mockImplementation(function (locales, options) {
      return new RealDateTimeFormat(locales, options);
    });
    const post = vi.fn().mockResolvedValue(new Response(null, { status: 204 }));
    const zone = new Intl.DateTimeFormat("en-US").resolvedOptions().timeZone;
    spy.mockClear();
    const stored = { ...base, timeZone: zone };
    expect(syncTimeZone(stored, undefined, post)).toBe(false);
    expect(spy).toHaveBeenCalledTimes(1);
    expect(syncTimeZone(stored, undefined, post)).toBe(false);
    expect(spy).toHaveBeenCalledTimes(1);
    // A different stored zone (set from another browser) checks again.
    expect(syncTimeZone({ ...base, timeZone: "Asia/Tokyo" }, undefined, post)).toBe(
      zone !== "Asia/Tokyo",
    );
    expect(spy).toHaveBeenCalledTimes(2);
    localStorage.removeItem("gs_tz_checked");
  });

  it("never touches Intl for other viewers or without an endpoint", () => {
    const spy = vi.spyOn(Intl, "DateTimeFormat");
    expect(syncTimeZone({ self: false, timeZone: "", timeZoneURL: "/tz" })).toBe(false);
    expect(syncTimeZone({ self: true, timeZone: "", timeZoneURL: "" })).toBe(false);
    expect(spy).not.toHaveBeenCalled();
  });

  it("ignores a failed request", async () => {
    const post = vi.fn().mockRejectedValue(new Error("offline"));
    expect(syncTimeZone(base, "Europe/Berlin", post)).toBe(true);
    await Promise.resolve();
  });
});

describe("Activity | Commits", () => {
  const nouns = () => document.querySelectorAll<HTMLButtonElement>(".cc-noun");
  const titleNoun = () => nouns()[0];
  const shutNoun = () => nouns()[1];
  const deep = () => screen.getByText("Deep stacks").closest("button")!;

  it("flips the headline's noun, the cells, the stats and the patterns", () => {
    const p = withCommits(historyProps());
    const a = buildModel(p);
    const c = buildModel(p, "commits");
    render(() => <ContributionChart data={p} />);
    const before = Array.from(cellsSvg().querySelectorAll(".cc-base path")).map((e) =>
      e.getAttribute("d"),
    );
    const stage = document.querySelector(".cc-card")!.getAttribute("data-stage");
    expect(titleNoun()).toHaveTextContent("contributions");
    expect(titleNoun()).toHaveAttribute("title", "Show commits only");
    fireEvent.click(titleNoun());
    expect(title()).toBe(
      `${contributions(windowTotal(c, windowAt(c, 1e9)), "commits")} in the last year`,
    );
    expect(titleNoun()).toHaveAttribute("title", "Show all activity");
    // The cells re-tint: commits' paths, with the old ones laid over them
    // to wipe away.
    const after = Array.from(cellsSvg().querySelectorAll(".cc-base path")).map((e) =>
      e.getAttribute("d"),
    );
    expect(after).not.toEqual(before);
    expect(document.querySelectorAll(".cc-wave path").length).toBe(before.length);
    // The collapsed bar's stats follow the mode.
    const s = yearStats(c);
    expect(document.querySelector(".cc-stat-gold dd")).toHaveTextContent(String(s.gold));
    expect(document.querySelector(".cc-stat-full")).toHaveTextContent(bestDayText(c, s));
    // Deep stacks folds away; the glow still follows Activity.
    expect(deep()).toHaveClass("cc-fold");
    expect(document.querySelector(".cc-card")!.getAttribute("data-stage")).toBe(stage);
    // The noun never folds the chart.
    expect(screen.getByRole("button", { name: "Hide contribution chart" })).toHaveAttribute(
      "aria-expanded",
      "true",
    );
    fireEvent.click(titleNoun());
    expect(title()).toBe(`${contributions(windowTotal(a, windowAt(a, 1e9)))} in the last year`);
    expect(deep()).not.toHaveClass("cc-fold");
  });

  it("opens on the owner's mode, and draws commits from before joining", () => {
    // Joined on day 3 of 5; one commit before that, from an import.
    const p = propsFrom(
      [
        [0, 0, 0, 0, 0, 0],
        [0, 0, 0, 0, 0, 4],
        [0, 0, 0, 0, 0, 0],
        [2, 1, 1, 1, 0, 0],
        [1, 0, 0, 0, 0, 3],
      ],
      { joinIndex: 3, mode: "commits" },
    );
    render(() => <ContributionChart data={p} />);
    expect(title()).toBe("7 commits in the last year");
    // Monday Dec 30 2024 is before joining, yet it holds commits.
    fireEvent.mouseMove(cellsSvg(), { clientX: 52 * STEP + 2, clientY: STEP + 2 });
    const tip = screen.getByRole("tooltip");
    expect(tip).toHaveTextContent("4 commits");
    expect(tip).toHaveTextContent("4 commits on default branches");
  });

  it("switches while collapsed from the collapsed bar's noun, not the header's", () => {
    const p = withCommits(historyProps());
    render(() => <ContributionChart data={{ ...p, collapsed: true }} />);
    expect(titleNoun()).toHaveAttribute("tabindex", "-1");
    expect(shutNoun()).toHaveAttribute("tabindex", "0");
    fireEvent.click(shutNoun());
    expect(shutNoun()).toHaveTextContent("commits");
    expect(document.querySelector(".cc-mini")).toHaveAttribute("data-wave", "1");
    // Collapsed draws no full-grid wave.
    expect(document.querySelector(".cc-wave")).toBeNull();
    expect(screen.getByRole("button", { name: "Show contribution chart" })).toHaveAttribute(
      "aria-expanded",
      "false",
    );
  });

  it("shows the owner a one-time hint, and never a visitor", () => {
    vi.useFakeTimers();
    try {
      localStorage.removeItem("gs_contrib_switch_hint");
      const rect = { left: 40, right: 140, top: 10, bottom: 30, width: 100, height: 20 };
      vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockReturnValue(rect as DOMRect);
      const visitor = render(() => <ContributionChart data={{ ...historyProps(), self: false }} />);
      vi.advanceTimersByTime(1000);
      expect(document.querySelector(".cc-hint")).toBeNull();
      visitor.unmount();
      const owner = render(() => <ContributionChart data={historyProps()} />);
      vi.advanceTimersByTime(1000);
      expect(screen.getByRole("status")).toHaveTextContent("Switch to commits here");
      vi.advanceTimersByTime(8000);
      expect(document.querySelector(".cc-hint")).toBeNull();
      owner.unmount();
      render(() => <ContributionChart data={historyProps()} />);
      vi.advanceTimersByTime(1000);
      expect(document.querySelector(".cc-hint")).toBeNull();
      cleanup();
      // An owner who flips the mode before the hint shows never gets it.
      localStorage.removeItem("gs_contrib_switch_hint");
      render(() => <ContributionChart data={historyProps()} />);
      fireEvent.click(titleNoun());
      vi.advanceTimersByTime(1000);
      expect(document.querySelector(".cc-hint")).toBeNull();
      expect(localStorage.getItem("gs_contrib_switch_hint")).toBe("1");
    } finally {
      vi.useRealTimers();
      localStorage.removeItem("gs_contrib_switch_hint");
    }
  });
});
