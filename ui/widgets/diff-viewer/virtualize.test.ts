import { describe, expect, it, vi } from "vitest";
import { LOOKAHEAD_MARGIN, createVirtualizer, scrollRoot } from "./virtualize";

// stubIO captures the callback + options and exposes a fire() to simulate
// intersection changes without a real layout engine.
function stubIO() {
  let cb: IntersectionObserverCallback = () => {};
  let options: IntersectionObserverInit | undefined;
  let created = 0;
  const observed = new Set<Element>();
  class IO {
    constructor(c: IntersectionObserverCallback, o?: IntersectionObserverInit) {
      cb = c;
      options = o;
      created++;
    }
    observe(el: Element) {
      observed.add(el);
    }
    unobserve(el: Element) {
      observed.delete(el);
    }
    disconnect() {
      observed.clear();
    }
    takeRecords() {
      return [];
    }
    root = null;
    rootMargin = "";
    thresholds = [];
  }
  const fire = (el: Element, isIntersecting: boolean) => {
    cb([{ target: el, isIntersecting } as IntersectionObserverEntry], {} as IntersectionObserver);
  };
  return {
    IO: IO as unknown as typeof IntersectionObserver,
    fire,
    getOptions: () => options,
    created: () => created,
    observed,
  };
}

describe("createVirtualizer", () => {
  it("looks about two screens ahead by default", () => {
    const { IO, getOptions } = stubIO();
    const v = createVirtualizer({ IO, onVisible: () => {} });
    v.observe(document.createElement("div"));
    expect(getOptions()?.rootMargin).toBe(LOOKAHEAD_MARGIN);
    expect(LOOKAHEAD_MARGIN).toBe("200% 0px");
  });

  it("observes against the root it resolves at the first observe", () => {
    const { IO, getOptions, created } = stubIO();
    const pane = document.createElement("section");
    const root = vi.fn(() => pane);
    const v = createVirtualizer({ IO, onVisible: () => {}, root });
    expect(created()).toBe(0);
    v.observe(document.createElement("div"));
    v.observe(document.createElement("div"));
    expect(created()).toBe(1);
    expect(root).toHaveBeenCalledTimes(1);
    expect(getOptions()?.root).toBe(pane);
    v.disconnect();
  });

  it("moves to a new root after a resize, keeping what it watches", () => {
    const { IO, getOptions, created, observed } = stubIO();
    const first = document.createElement("section");
    const second = document.createElement("main");
    let current: Element = first;
    const v = createVirtualizer({ IO, onVisible: () => {}, root: () => current });
    const a = document.createElement("div");
    const b = document.createElement("div");
    v.observe(a);
    v.observe(b);
    v.unobserve(b);

    // A resize that leaves the root alone keeps the observer.
    window.dispatchEvent(new Event("resize"));
    expect(created()).toBe(1);

    current = second;
    window.dispatchEvent(new Event("resize"));
    expect(created()).toBe(2);
    expect(getOptions()?.root).toBe(second);
    expect([...observed]).toEqual([a]);

    v.disconnect();
    current = first;
    window.dispatchEvent(new Event("resize"));
    expect(created()).toBe(2);
  });

  it("calls onVisible only when an element enters", () => {
    const { IO, fire } = stubIO();
    const onVisible = vi.fn();
    const v = createVirtualizer({ IO, onVisible });
    const el = document.createElement("div");
    v.observe(el);
    fire(el, false);
    expect(onVisible).not.toHaveBeenCalled();
    fire(el, true);
    expect(onVisible).toHaveBeenCalledWith(el);
  });
});

describe("scrollRoot", () => {
  it("finds the nearest ancestor that scrolls vertically", () => {
    const outer = document.createElement("div");
    outer.style.overflowY = "auto";
    const pane = document.createElement("section");
    pane.style.overflowY = "scroll";
    const clip = document.createElement("div");
    clip.style.overflowY = "hidden";
    const el = document.createElement("div");
    outer.appendChild(pane);
    pane.appendChild(clip);
    clip.appendChild(el);
    document.body.appendChild(outer);
    try {
      expect(scrollRoot(el)).toBe(pane);
      expect(scrollRoot(clip)).toBe(pane);
      expect(scrollRoot(pane)).toBe(outer);
      expect(scrollRoot(outer)).toBeNull();
    } finally {
      outer.remove();
    }
  });
});
