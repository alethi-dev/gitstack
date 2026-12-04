import { describe, expect, it, vi } from "vitest";
import { createVirtualizer } from "./virtualize";

// stubIO captures the callback + options and exposes a fire() to simulate
// intersection changes without a real layout engine.
function stubIO() {
  let cb: IntersectionObserverCallback = () => {};
  let options: IntersectionObserverInit | undefined;
  const observed = new Set<Element>();
  class IO {
    constructor(c: IntersectionObserverCallback, o?: IntersectionObserverInit) {
      cb = c;
      options = o;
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
    observed,
  };
}

describe("createVirtualizer", () => {
  it("uses a 500px rootMargin by default", () => {
    const { IO, getOptions } = stubIO();
    createVirtualizer({ IO, onVisible: () => {} });
    expect(getOptions()?.rootMargin).toBe("500px");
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
