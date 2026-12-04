import { describe, it, expect } from "vitest";
import { centerInScroller, waitForTarget } from "./dom";
import { makeDriver } from "./driver";

describe("waitForTarget", () => {
  it("resolves immediately when element already present", async () => {
    const root = document.createElement("div");
    const el = document.createElement("span");
    el.setAttribute("data-foo", "");
    root.appendChild(el);
    await expect(waitForTarget(root, "[data-foo]", 100)).resolves.toBe(el);
  });

  it("resolves when the element appears late", async () => {
    const root = document.createElement("div");
    const p = waitForTarget(root, "[data-late]", 1000);
    setTimeout(() => {
      const e = document.createElement("span");
      e.setAttribute("data-late", "");
      root.appendChild(e);
    }, 10);
    await expect(p).resolves.toBeTruthy();
  });

  it("rejects after timeout when element never appears", async () => {
    const root = document.createElement("div");
    await expect(waitForTarget(root, "[data-never]", 20)).rejects.toThrow("waitForTarget timeout");
  });
});

describe("makeDriver", () => {
  it("starts at index 0", () => {
    const d = makeDriver(3);
    expect(d.index()).toBe(0);
  });

  it("clamps next at count - 1", () => {
    const d = makeDriver(3);
    d.next();
    d.next();
    d.next();
    d.next();
    expect(d.index()).toBe(2);
  });

  it("clamps back at 0", () => {
    const d = makeDriver(3);
    d.back();
    d.back();
    expect(d.index()).toBe(0);
  });

  it("advances and retreats correctly", () => {
    const d = makeDriver(4);
    d.next();
    d.next();
    expect(d.index()).toBe(2);
    d.back();
    expect(d.index()).toBe(1);
  });

  it("starts at a non-zero initialIndex", () => {
    const d = makeDriver(5, 3);
    expect(d.index()).toBe(3);
  });

  it("clamps initialIndex below 0 to 0", () => {
    const d = makeDriver(5, -2);
    expect(d.index()).toBe(0);
  });

  it("clamps initialIndex above count-1 to count-1", () => {
    const d = makeDriver(5, 99);
    expect(d.index()).toBe(4);
  });

  it("can back from a non-zero initialIndex", () => {
    const d = makeDriver(5, 3);
    d.back();
    expect(d.index()).toBe(2);
  });

  it("can next from a non-zero initialIndex", () => {
    const d = makeDriver(5, 2);
    d.next();
    expect(d.index()).toBe(3);
  });
});

describe("centerInScroller", () => {
  it("scrolls the nearest scrolling ancestor, never the window", () => {
    const box = document.createElement("div");
    box.style.overflowY = "auto";
    const el = document.createElement("span");
    box.appendChild(el);
    document.body.appendChild(box);
    Object.defineProperty(box, "scrollHeight", { value: 1000 });
    Object.defineProperty(box, "clientHeight", { value: 200 });
    box.getBoundingClientRect = () => ({ top: 0, height: 200 }) as DOMRect;
    el.getBoundingClientRect = () => ({ top: 500, height: 20 }) as DOMRect;
    let scrolled: ScrollToOptions | undefined;
    box.scrollBy = ((opts: ScrollToOptions) => {
      scrolled = opts;
    }) as typeof box.scrollBy;
    const winScroll = window.scrollBy;
    let windowScrolled = false;
    window.scrollBy = (() => {
      windowScrolled = true;
    }) as typeof window.scrollBy;
    try {
      centerInScroller(el, "auto");
    } finally {
      window.scrollBy = winScroll;
      box.remove();
    }
    expect(scrolled).toEqual({ top: 410, behavior: "auto" });
    expect(windowScrolled).toBe(false);
  });
});
