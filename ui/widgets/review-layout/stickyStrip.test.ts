import { afterEach, describe, expect, it, vi } from "vitest";
import { installStickyStrip } from "./stickyStrip";

type Cb = (entries: Array<Partial<IntersectionObserverEntry>>) => void;

describe("installStickyStrip", () => {
  afterEach(() => {
    document.body.innerHTML = "";
    vi.unstubAllGlobals();
  });

  it("marks the pane while the header's end is above the pane's top", () => {
    let cb: Cb = () => {};
    const observed: Element[] = [];
    vi.stubGlobal(
      "IntersectionObserver",
      class {
        constructor(fn: Cb) {
          cb = fn;
        }
        observe(el: Element) {
          observed.push(el);
        }
        disconnect() {}
      },
    );
    document.body.innerHTML = `<section class="c__rv-main"><header id="rv-header"></header><div data-rv-header-end></div></section>`;
    const pane = document.querySelector(".c__rv-main")!;
    const off = installStickyStrip();
    expect(observed).toEqual([document.querySelector("[data-rv-header-end]")]);
    const top = { top: 0 } as DOMRectReadOnly;
    cb([
      {
        isIntersecting: false,
        boundingClientRect: { top: -40 } as DOMRectReadOnly,
        rootBounds: top,
      },
    ]);
    expect(pane).toHaveClass("is-header-away");
    cb([
      { isIntersecting: true, boundingClientRect: { top: 20 } as DOMRectReadOnly, rootBounds: top },
    ]);
    expect(pane).not.toHaveClass("is-header-away");
    // Below the pane's bottom (a short header on a tall page) is not away.
    cb([
      {
        isIntersecting: false,
        boundingClientRect: { top: 900 } as DOMRectReadOnly,
        rootBounds: top,
      },
    ]);
    expect(pane).not.toHaveClass("is-header-away");
    off();
  });

  it("does nothing on a page without the marker", () => {
    document.body.innerHTML = `<section class="c__rv-main"></section>`;
    expect(() => installStickyStrip()()).not.toThrow();
  });
});
