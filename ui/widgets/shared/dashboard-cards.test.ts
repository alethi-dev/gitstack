import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
// The page script under test is plain served JS (ui/static/dashboard-cards.js),
// not a module: load its source and run it once against jsdom.
import src from "../../static/dashboard-cards.js?raw";

type Rect = { left: number; right: number; top: number; bottom: number };
type Cards = {
  place: (
    a: Rect,
    w: number,
    h: number,
    vw: number,
    vh: number,
    gx: number,
    gy: number,
  ) => { left: number; top: number };
};

const cards = (): Cards =>
  (window as unknown as { gitstackDashboardCards: Cards }).gitstackDashboardCards;
const at = (x: number, y: number): Rect => ({ left: x, right: x, top: y, bottom: y });

const CARD_W = 340;
const CARD_H = 200;

// A Reviews row as dashboard_reviews.templ renders it, reduced to what the
// script reads: the row, its title link, an action, and its card slot.
function renderRows() {
  document.body.innerHTML = `
    <div data-dashboard-review="alice/pay:a" id="row-a">
      <a href="/alice/pay" data-dashboard-review-repo>pay</a>
      <a href="/r/1" data-dashboard-review-title id="title-a"><span id="chip-a">R1</span> title</a>
      <a href="/r/1" data-dashboard-review-action id="act-a">Open stack</a>
      <div data-testid="dashboard-stack-card" id="slot-a"><a href="/r/1" id="card-link-a">R1</a></div>
    </div>
    <div data-dashboard-review="alice/pay:b" id="row-b">
      <a href="/r/2" data-dashboard-review-title id="title-b">other</a>
      <div data-testid="dashboard-stack-card" id="slot-b"></div>
    </div>
    <div id="outside"></div>`;
  for (const id of ["slot-a", "slot-b"]) {
    const el = document.getElementById(id)!;
    el.getBoundingClientRect = () => ({ width: CARD_W, height: CARD_H }) as DOMRect;
  }
}

const $ = (id: string) => document.getElementById(id)!;

function pointer(
  type: string,
  target: Element,
  x: number,
  y: number,
  related: Element | null = null,
  pointerType = "mouse",
) {
  const e = new MouseEvent(type, { bubbles: true, clientX: x, clientY: y, relatedTarget: related });
  Object.defineProperty(e, "pointerType", { value: pointerType });
  target.dispatchEvent(e);
}

describe("dashboard-cards.js", () => {
  beforeAll(() => {
    Object.defineProperty(document.documentElement, "clientWidth", {
      configurable: true,
      value: 1280,
    });
    Object.defineProperty(document.documentElement, "clientHeight", {
      configurable: true,
      value: 800,
    });
    new Function(src)();
  });

  beforeEach(() => {
    vi.useFakeTimers();
    renderRows();
  });

  afterEach(() => {
    // Close whatever is open so state does not leak between tests.
    document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape" }));
    pointer("pointerout", $("outside"), 0, 0, document.body);
    vi.runAllTimers();
    vi.useRealTimers();
    document.body.innerHTML = "";
  });

  describe("place", () => {
    it("opens below and to the right of the pointer", () => {
      expect(cards().place(at(400, 300), CARD_W, CARD_H, 1280, 800, 12, 12)).toEqual({
        left: 412,
        top: 312,
      });
    });
    it("flips to the left near the right edge", () => {
      expect(cards().place(at(1100, 300), CARD_W, CARD_H, 1280, 800, 12, 12)).toEqual({
        left: 1100 - 12 - CARD_W,
        top: 312,
      });
    });
    it("flips above near the bottom edge", () => {
      expect(cards().place(at(400, 700), CARD_W, CARD_H, 1280, 800, 12, 12)).toEqual({
        left: 412,
        top: 700 - 12 - CARD_H,
      });
    });
    it("flips both ways in the bottom right corner", () => {
      expect(cards().place(at(1200, 760), CARD_W, CARD_H, 1280, 800, 12, 12)).toEqual({
        left: 1200 - 12 - CARD_W,
        top: 760 - 12 - CARD_H,
      });
    });
    it("stays inside a viewport too small for either side", () => {
      expect(cards().place(at(200, 100), CARD_W, CARD_H, 390, 260, 12, 12)).toEqual({
        left: 8,
        top: 8,
      });
    });
  });

  it("opens at the pointer after the delay and stays put", () => {
    const slot = $("slot-a");
    pointer("pointerover", $("chip-a"), 300, 200);
    pointer("pointermove", $("chip-a"), 310, 204);
    vi.advanceTimersByTime(299);
    expect(slot.hasAttribute("data-open")).toBe(false);
    vi.advanceTimersByTime(1);
    expect(slot.hasAttribute("data-open")).toBe(true);
    expect(slot.style.left).toBe("322px");
    expect(slot.style.top).toBe("216px");
    // Moving after it opened does not drag it along.
    pointer("pointermove", $("title-a"), 500, 210);
    expect(slot.style.left).toBe("322px");
  });

  it("does not open when the pointer leaves before the delay", () => {
    pointer("pointerover", $("title-a"), 300, 200);
    pointer("pointerout", $("title-a"), 300, 200, $("outside"));
    vi.advanceTimersByTime(500);
    expect($("slot-a").hasAttribute("data-open")).toBe(false);
  });

  it("stays open from the row into the card, and closes once the pointer leaves both", () => {
    const slot = $("slot-a");
    pointer("pointerover", $("title-a"), 300, 200);
    vi.advanceTimersByTime(300);
    pointer("pointerout", $("title-a"), 312, 212, $("card-link-a"));
    pointer("pointerover", $("card-link-a"), 330, 230);
    vi.advanceTimersByTime(1000);
    expect(slot.hasAttribute("data-open")).toBe(true);
    // Out to the page for a moment and back: the grace keeps it.
    pointer("pointerout", $("card-link-a"), 600, 230, $("outside"));
    vi.advanceTimersByTime(100);
    pointer("pointerover", $("card-link-a"), 590, 230);
    vi.advanceTimersByTime(1000);
    expect(slot.hasAttribute("data-open")).toBe(true);
    pointer("pointerout", $("card-link-a"), 700, 230, $("outside"));
    vi.advanceTimersByTime(150);
    expect(slot.hasAttribute("data-open")).toBe(false);
  });

  it("ignores touch pointers", () => {
    pointer("pointerover", $("title-a"), 300, 200, null, "touch");
    vi.advanceTimersByTime(1000);
    expect($("slot-a").hasAttribute("data-open")).toBe(false);
  });

  it("never opens a slot the layout hides", () => {
    $("slot-a").style.display = "none";
    pointer("pointerover", $("title-a"), 300, 200);
    vi.advanceTimersByTime(1000);
    expect($("slot-a").hasAttribute("data-open")).toBe(false);
  });

  it("opens under a keyboard-focused title and closes when focus leaves the row", () => {
    const title = $("title-a");
    title.getBoundingClientRect = () =>
      ({ left: 200, right: 520, top: 100, bottom: 120, width: 320, height: 20 }) as DOMRect;
    title.matches = ((sel: string) =>
      sel === ":focus-visible" ||
      Element.prototype.matches.call(title, sel)) as typeof title.matches;
    title.focus();
    const slot = $("slot-a");
    expect(slot.hasAttribute("data-open")).toBe(true);
    expect(slot.style.left).toBe("216px");
    expect(slot.style.top).toBe("126px");
    // Tab on through the row and into the card: still open.
    $("act-a").focus();
    $("card-link-a").focus();
    expect(slot.hasAttribute("data-open")).toBe(true);
    $("title-b").focus();
    expect(slot.hasAttribute("data-open")).toBe(false);
  });

  it("does not open for a mouse focus", () => {
    const title = $("title-a");
    title.matches = ((sel: string) =>
      sel !== ":focus-visible" &&
      Element.prototype.matches.call(title, sel)) as typeof title.matches;
    title.focus();
    expect($("slot-a").hasAttribute("data-open")).toBe(false);
  });

  it("closes on Escape until the pointer leaves the row", () => {
    const slot = $("slot-a");
    pointer("pointerover", $("title-a"), 300, 200);
    vi.advanceTimersByTime(300);
    document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape" }));
    expect(slot.hasAttribute("data-open")).toBe(false);
    pointer("pointerover", $("chip-a"), 305, 200);
    vi.advanceTimersByTime(1000);
    expect(slot.hasAttribute("data-open")).toBe(false);
    pointer("pointerout", $("chip-a"), 305, 200, $("outside"));
    pointer("pointerover", $("title-a"), 300, 200);
    vi.advanceTimersByTime(300);
    expect(slot.hasAttribute("data-open")).toBe(true);
  });

  it("closes on scroll", () => {
    pointer("pointerover", $("title-a"), 300, 200);
    vi.advanceTimersByTime(300);
    window.dispatchEvent(new Event("scroll"));
    expect($("slot-a").hasAttribute("data-open")).toBe(false);
  });
});
