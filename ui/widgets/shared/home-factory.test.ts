import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
// The page script under test is plain served JS (ui/static/home-factory.js),
// not a module: load its source and run it once against jsdom.
import src from "../../static/home-factory.js?raw";

// The parts of the pricing section (hfPricing in site_home_factory.templ)
// the stepper reads and writes, for the caps the server enforces.
function pricing(least: number, freeUpTo: number, people: number): void {
  const plate = (plan: number, seats: number) =>
    `<div data-hf-plate="${plan}">${Array.from({ length: seats }, (_, i) => `<g data-hf-person="${i + 1}"></g>`).join("")}</div>`;
  document.body.innerHTML = `<section data-hf-plan="1" data-hf-people="${people}" data-least="${least}"
      data-free-up-to="${freeUpTo}" data-pro-max="10" data-monthly="12" data-annual="10">
    <button data-hf-step="-1"></button><p data-hf-people-label></p><button data-hf-step="1"></button>
    <p data-hf-pro-cost></p>${plate(0, 3)}${plate(1, 10)}${plate(2, 11)}
  </section>`;
}

const step = (by: 1 | -1): void =>
  document.querySelector<HTMLButtonElement>(`[data-hf-step="${by}"]`)!.click();
const text = (sel: string): string => document.querySelector(sel)!.textContent!;
const plan = (): string => document.querySelector("section")!.getAttribute("data-hf-plan")!;
const seated = (): number[] =>
  [0, 1, 2].map((i) => document.querySelectorAll(`[data-hf-plate="${i}"] .is-in`).length);

describe("home-factory.js pricing stepper", () => {
  beforeAll(() => {
    new Function(src)();
  });
  beforeEach(() => pricing(1, 3, 5));

  it("prices the people it shows and seats them on the plan they need", () => {
    step(1);
    expect(text("[data-hf-people-label]")).toBe("6 people on private repos");
    expect(text("[data-hf-pro-cost]")).toBe(
      "Per person a month. 6 people cost $72, or $60 billed annually.",
    );
    expect([plan(), seated()]).toEqual(["1", [0, 6, 0]]);
  });

  it("moves to Free under its cap and stops at one person", () => {
    step(-1);
    step(-1);
    expect([plan(), seated()]).toEqual(["0", [3, 0, 0]]);
    expect(text("[data-hf-pro-cost]")).toBe(
      "Per person a month, or $10 billed annually. Up to 10 people.",
    );
    for (let i = 0; i < 5; i++) step(-1);
    expect(text("[data-hf-people-label]")).toBe("1 person on private repos");
  });

  it("moves to Enterprise past Pro's cap and stops there", () => {
    for (let i = 0; i < 9; i++) step(1);
    expect(text("[data-hf-people-label]")).toBe("Over 10 people on private repos");
    expect([plan(), seated()]).toEqual(["2", [0, 0, 11]]);
  });

  it("puts one person on Pro while private repos on Free are a trial", () => {
    pricing(0, 0, 2);
    step(-1);
    expect([text("[data-hf-people-label]"), plan()]).toEqual(["1 person on private repos", "1"]);
    step(-1);
    expect([text("[data-hf-people-label]"), plan()]).toEqual(["Public repos only", "0"]);
    expect(seated()).toEqual([0, 0, 0]);
  });
});

// The build scene is three stacks, each a scene of its own that takes a
// turn (data-hf-turn, in seconds).
describe("home-factory.js scenes that take turns", () => {
  const seen = new Map<Element, () => void>();
  const states = (): string[] =>
    [...document.querySelectorAll("[data-hf-scene]")].map((s) => s.getAttribute("data-hf-scene")!);

  beforeEach(() => {
    vi.useFakeTimers();
    vi.stubGlobal("matchMedia", () => ({ matches: false }));
    vi.stubGlobal(
      "IntersectionObserver",
      class {
        constructor(private readonly fn: (entries: unknown[]) => void) {}
        observe(el: Element): void {
          seen.set(el, () => this.fn([{ isIntersecting: true }]));
        }
        disconnect(): void {}
      },
    );
    vi.spyOn(Element.prototype, "getBoundingClientRect").mockReturnValue({ top: 5000 } as DOMRect);
    document.body.innerHTML = `<div data-home-factory>${'<div data-hf-scene data-hf-turn="1"></div>'.repeat(3)}</div>`;
    document.dispatchEvent(new Event("htmx:afterSettle"));
  });
  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });
  const show = (i: number): void => seen.get(document.querySelectorAll("[data-hf-scene]")[i]!)!();

  it("plays them one after another when they all come into view at once", () => {
    expect(states()).toEqual(["armed", "armed", "armed"]);
    [0, 1, 2].forEach(show);
    vi.advanceTimersByTime(0);
    expect(states()).toEqual(["play", "armed", "armed"]);
    vi.advanceTimersByTime(999);
    expect(states()).toEqual(["play", "armed", "armed"]);
    vi.advanceTimersByTime(1);
    expect(states()).toEqual(["play", "play", "armed"]);
    vi.advanceTimersByTime(1000);
    expect(states()).toEqual(["play", "play", "play"]);
  });

  it("starts at the first when a later one is seen first", () => {
    show(2);
    vi.advanceTimersByTime(0);
    expect(states()).toEqual(["play", "armed", "armed"]);
    vi.advanceTimersByTime(2000);
    expect(states()).toEqual(["play", "play", "play"]);
  });
});
