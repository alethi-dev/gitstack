import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { highlight, startTour, stopTour } from "./index";
import { registerTour } from "./registry";

// jsdom has no ResizeObserver or scrollIntoView; frames are queued by hand so
// a test can tell "scheduled" from "measured".
let frames: FrameRequestCallback[] = [];
const disconnect = vi.fn();

beforeEach(() => {
  frames = [];
  disconnect.mockClear();
  vi.stubGlobal(
    "ResizeObserver",
    class {
      observe() {}
      disconnect = disconnect;
    },
  );
  vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => frames.push(cb));
  vi.stubGlobal("cancelAnimationFrame", (id: number) => {
    frames[id - 1] = () => {};
  });
  Element.prototype.scrollIntoView = vi.fn();
});

afterEach(() => {
  stopTour();
  delete window.gsEvents;
  document.body.replaceChildren();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

const flushFrames = () => {
  const run = frames;
  frames = [];
  run.forEach((cb) => cb(0));
};

// Highlight a fresh target and wait past the tour's scroll-settle delay, so
// its remeasure listeners are attached.
async function highlightTarget(): Promise<HTMLElement> {
  const target = document.createElement("div");
  target.id = "tour-target";
  document.body.append(target);
  highlight("#tour-target", { body: "hello" });
  await new Promise((r) => setTimeout(r, 150));
  flushFrames();
  return target;
}

describe("ui-tour", () => {
  it("disposes the tour when a boosted swap removes its host", async () => {
    await highlightTarget();
    expect(document.querySelector("[data-ui-tour-host]")).not.toBeNull();
    const removed = vi.spyOn(window, "removeEventListener");

    // What hx-boost does: replace <body>'s children, tour host included.
    document.body.replaceChildren();
    document.dispatchEvent(new Event("htmx:afterSwap"));

    expect(removed).toHaveBeenCalledWith("keydown", expect.any(Function));
    expect(removed).toHaveBeenCalledWith("scroll", expect.any(Function), { capture: true });
    expect(disconnect).toHaveBeenCalled();
  });

  it("keeps the tour through a swap that leaves its host in place", async () => {
    await highlightTarget();
    document.dispatchEvent(new Event("htmx:afterSwap"));
    expect(disconnect).not.toHaveBeenCalled();
    expect(document.querySelector("[data-ui-tour-host]")).not.toBeNull();
  });

  it("records which step a named tour was closed on, and whether it was the last", async () => {
    const target = document.createElement("div");
    target.id = "tour-target";
    document.body.append(target);
    registerTour({
      id: "test-tour",
      steps: [
        { target: "#tour-target", body: "one" },
        { target: "#tour-target", body: "two" },
      ],
    });
    startTour("test-tour");
    await new Promise((r) => setTimeout(r, 150));
    window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape" }));
    expect(window.gsEvents).toEqual([
      ["tour_closed", { tour: "test-tour", step: 0, steps: 2, finished: false }],
    ]);
  });

  it("records nothing for a highlight that isn't a tour", async () => {
    await highlightTarget();
    window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape" }));
    expect(window.gsEvents).toBeUndefined();
  });

  it("measures the target at most once per frame while scrolling", async () => {
    const target = await highlightTarget();
    const measure = vi.spyOn(target, "getBoundingClientRect");

    for (let i = 0; i < 5; i++) window.dispatchEvent(new Event("scroll"));
    expect(measure).not.toHaveBeenCalled();

    flushFrames();
    expect(measure).toHaveBeenCalledTimes(1);
  });
});
