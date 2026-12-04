import { describe, it, expect, afterEach, vi } from "vitest";
import { chapterTiming, createAutoplay, samePage, stepMs, stepURL } from "./autoplay";
import { chapterStartStep } from "./index";
import { getTour } from "./registry";
import type { Tour, TourStep } from "./types";

afterEach(() => {
  vi.useRealTimers();
  document.body.replaceChildren();
});

describe("autoplay helpers", () => {
  it("builds a step's URL without its fragment", () => {
    expect(stepURL("home", 3, "/demo/acme-pay/blob/x/a.go#L16", "https://h/")).toBe(
      "/demo/acme-pay/blob/x/a.go?tour=home&step=3",
    );
  });

  it("treats the tour's query and a #line as the same page", () => {
    const loc = new URL(
      "https://h/demo/acme-pay/reviews/R2/1?tour=home&step=6",
    ) as unknown as Location;
    expect(samePage("/demo/acme-pay/reviews/R2/1", loc)).toBe(true);
    expect(samePage("/demo/acme-pay/reviews/R2/1#x", loc)).toBe(true);
    expect(samePage("/demo/acme-pay", loc)).toBe(false);
  });

  it("times a chapter from its steps", () => {
    const steps: TourStep[] = [
      { target: "a", chapter: 0, wait: 100 },
      { target: "b", chapter: 1, wait: 100, action: { kind: "type", text: "abc" } },
      { target: "c", chapter: 1, wait: 100, action: { kind: "press" } },
    ];
    const t = chapterTiming(steps, 2);
    expect(t.chapter).toBe(1);
    expect(t.chapterAt).toBe(stepMs(steps[1]));
    expect(t.chapterMs).toBe(stepMs(steps[1]) + stepMs(steps[2]));
  });

  it("starts a chapter at its first step", () => {
    const tour = getTour("home");
    expect(tour?.autoplay).toBe(true);
    expect(chapterStartStep(tour!, 0)).toBe(0);
    const i = chapterStartStep(tour!, 3);
    expect(tour!.steps[i].chapter).toBe(3);
    expect(tour!.steps[i - 1].chapter).toBe(2);
  });

  it("keeps the home tour's actions read-only", () => {
    // LGTM and Land are pressed, never clicked; nothing submits.
    for (const s of getTour("home")!.steps) {
      if (/lgtm|land|abandon/.test(s.target)) expect(s.action?.kind).toBe("press");
    }
  });
});

describe("createAutoplay", () => {
  function tourOn(steps: TourStep[]): Tour {
    return { id: "t", autoplay: true, chapters: ["one"], steps };
  }

  it("types into a field with real input events, and presses without clicking", async () => {
    vi.useFakeTimers();
    const input = document.createElement("input");
    input.id = "q";
    const btn = document.createElement("button");
    btn.id = "lgtm";
    const clicked = vi.fn();
    btn.addEventListener("click", clicked);
    const typed: string[] = [];
    input.addEventListener("input", () => typed.push(input.value));
    const host = document.createElement("div");
    document.body.append(input, btn, host);
    // jsdom has no layout or Web Animations; give the press what it needs.
    Element.prototype.animate ??= (() => ({
      finished: Promise.resolve(),
    })) as unknown as Element["animate"];

    const player = createAutoplay(
      tourOn([
        { target: "#q", chapter: 0, wait: 10, action: { kind: "type", text: "abc" } },
        { target: "#lgtm", chapter: 0, wait: 10, action: { kind: "press" } },
      ]),
      0,
      host,
    );
    await vi.advanceTimersByTimeAsync(3000);
    player.stop();
    expect(typed).toEqual(["a", "ab", "abc"]);
    expect(clicked).not.toHaveBeenCalled();
  });

  it("does nothing more once paused", async () => {
    vi.useFakeTimers();
    const input = document.createElement("input");
    input.id = "q";
    const host = document.createElement("div");
    document.body.append(input, host);
    const player = createAutoplay(
      tourOn([{ target: "#q", chapter: 0, wait: 500, action: { kind: "type", text: "abc" } }]),
      0,
      host,
    );
    player.pause();
    await vi.advanceTimersByTimeAsync(3000);
    expect(input.value).toBe("");
    player.stop();
  });

  it("drops its message listener when stopped", () => {
    const top = vi.spyOn(window, "top", "get").mockReturnValue({} as Window);
    const add = vi.spyOn(window, "addEventListener");
    const remove = vi.spyOn(window, "removeEventListener");
    try {
      const host = document.createElement("div");
      document.body.append(host);
      const player = createAutoplay(tourOn([{ target: "#none", chapter: 0 }]), 0, host);
      const listener = add.mock.calls.find((c) => c[0] === "message")?.[1];
      expect(listener).toBeDefined();
      player.stop();
      expect(remove).toHaveBeenCalledWith("message", listener);
    } finally {
      top.mockRestore();
      add.mockRestore();
      remove.mockRestore();
    }
  });
});
