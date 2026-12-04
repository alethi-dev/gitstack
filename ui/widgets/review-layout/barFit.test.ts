import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { installBarFit, overflows } from "./barFit";

// jsdom has no layout, so each element's scroll and client widths are set by
// hand: `widths` maps a selector to [scrollWidth, clientWidth]. The bar's
// data-fit is read inside the measurement, so a test can make the content
// fit only once the tight wording is on, the way the real bar behaves.
type Widths = (tight: boolean) => Partial<Record<string, [number, number]>>;

let resizeCb: ResizeObserverCallback | null = null;
let frames: FrameRequestCallback[] = [];

function barDOM(): HTMLElement {
  document.body.innerHTML = `
    <main class="c__rv">
      <footer class="c__rv-bar">
        <div class="rv-bar-row">
          <div class="rv-compare"><div class="rv-seg">
            <button class="rv-seg-btn patch">Patch 1 of 1</button>
            <button class="rv-seg-btn base"><span class="rv-seg-val">R1</span></button>
          </div></div>
          <div class="rv-bar-actions"><span class="land-status">blocked</span></div>
        </div>
      </footer>
    </main>`;
  return document.querySelector<HTMLElement>(".c__rv-bar")!;
}

function measure(bar: HTMLElement, widths: Widths) {
  const lookup = (el: Element): [number, number] => {
    const table = widths(bar.dataset.fit === "tight");
    for (const [sel, wh] of Object.entries(table)) if (wh && el.matches(sel)) return wh;
    return [100, 100];
  };
  Object.defineProperty(HTMLElement.prototype, "scrollWidth", {
    configurable: true,
    get(this: HTMLElement) {
      return lookup(this)[0];
    },
  });
  Object.defineProperty(HTMLElement.prototype, "clientWidth", {
    configurable: true,
    get(this: HTMLElement) {
      return lookup(this)[1];
    },
  });
}

beforeEach(() => {
  resizeCb = null;
  frames = [];
  vi.stubGlobal(
    "ResizeObserver",
    class {
      constructor(cb: ResizeObserverCallback) {
        resizeCb = cb;
      }
      observe() {}
      disconnect() {}
    },
  );
  vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => frames.push(cb));
  vi.stubGlobal("cancelAnimationFrame", (id: number) => {
    frames[id - 1] = () => {};
  });
});

afterEach(() => {
  vi.unstubAllGlobals();
  // Drop the prototype overrides so jsdom's own getters come back.
  delete (HTMLElement.prototype as { scrollWidth?: number }).scrollWidth;
  delete (HTMLElement.prototype as { clientWidth?: number }).clientWidth;
  document.body.innerHTML = "";
});

function runFrames() {
  const queued = frames;
  frames = [];
  for (const f of queued) f(0);
}

describe("overflows", () => {
  it("is false when everything fits, within a pixel of rounding", () => {
    const bar = barDOM();
    measure(bar, () => ({ ".rv-seg-btn": [107, 106] }));
    expect(overflows(bar.querySelector<HTMLElement>(".rv-bar-row")!)).toBe(false);
  });

  it("is true when the compare control's label is cut", () => {
    const bar = barDOM();
    measure(bar, () => ({ ".rv-seg-btn.patch": [106, 79] }));
    expect(overflows(bar.querySelector<HTMLElement>(".rv-bar-row")!)).toBe(true);
  });

  it("is true when the base value ellipsizes inside its button", () => {
    const bar = barDOM();
    measure(bar, () => ({ ".rv-seg-val": [40, 22] }));
    expect(overflows(bar.querySelector<HTMLElement>(".rv-bar-row")!)).toBe(true);
  });

  it("is true when the actions run past their box", () => {
    const bar = barDOM();
    measure(bar, () => ({ ".rv-bar-actions": [293, 218] }));
    expect(overflows(bar.querySelector<HTMLElement>(".rv-bar-row")!)).toBe(true);
  });

  it("ignores the land button's blocked reason, which may ellipsize", () => {
    const bar = barDOM();
    measure(bar, () => ({ ".land-status": [300, 80] }));
    expect(overflows(bar.querySelector<HTMLElement>(".rv-bar-row")!)).toBe(false);
  });
});

describe("installBarFit", () => {
  it("goes tight when the wording overflows and the tight wording fits", () => {
    const bar = barDOM();
    measure(bar, (tight) => (tight ? {} : { ".rv-seg-btn.patch": [106, 79] }));
    installBarFit(document);
    expect(bar.dataset.fit).toBe("tight");
  });

  it("stays roomy when everything fits", () => {
    const bar = barDOM();
    measure(bar, () => ({}));
    installBarFit(document);
    expect(bar.dataset.fit).toBeUndefined();
  });

  it("returns to the roomy wording once the bar widens", () => {
    const bar = barDOM();
    let wide = false;
    measure(bar, (tight) => (tight || wide ? {} : { ".rv-bar-actions": [300, 200] }));
    installBarFit(document);
    expect(bar.dataset.fit).toBe("tight");

    wide = true;
    resizeCb!([], {} as ResizeObserver);
    expect(bar.dataset.fit).toBe("tight"); // re-measures on the next frame
    runFrames();
    expect(bar.dataset.fit).toBeUndefined();
  });

  it("re-measures when the bar's content changes, once per frame", async () => {
    const bar = barDOM();
    let crowded = false;
    measure(bar, (tight) => (crowded && !tight ? { ".rv-seg-btn.patch": [106, 60] } : {}));
    installBarFit(document);
    expect(bar.dataset.fit).toBeUndefined();

    crowded = true;
    const actions = bar.querySelector(".rv-bar-actions")!;
    actions.append(document.createElement("span"));
    actions.append(document.createElement("span"));
    await Promise.resolve(); // MutationObserver callbacks are microtasks
    expect(frames).toHaveLength(1);
    runFrames();
    expect(bar.dataset.fit).toBe("tight");
  });

  it("is a no-op without the bar", () => {
    document.body.innerHTML = `<main class="c__rv"></main>`;
    expect(() => installBarFit(document)()).not.toThrow();
  });
});
