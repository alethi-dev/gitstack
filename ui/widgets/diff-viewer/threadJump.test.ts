import { afterEach, describe, expect, it, vi } from "vitest";
import { JUMP_MARGIN, flashThread, placeThread, targetScrollTop } from "./threadJump";

afterEach(() => {
  document.body.innerHTML = "";
  vi.useRealTimers();
});

function rect(top: number): DOMRect {
  return { top, bottom: top, left: 0, right: 0, width: 0, height: 0, x: 0, y: top, toJSON() {} };
}

describe("targetScrollTop", () => {
  it("puts the thread's top edge JUMP_MARGIN below the pane's top", () => {
    const pane = document.createElement("div");
    const el = document.createElement("div");
    pane.getBoundingClientRect = () => rect(38);
    el.getBoundingClientRect = () => rect(638);
    Object.defineProperty(pane, "scrollTop", { value: 200, writable: true });
    expect(targetScrollTop(pane, el)).toBe(200 + 600 - JUMP_MARGIN);
  });

  it("leaves room for the file header stuck over a thread in a file", () => {
    const pane = document.createElement("div");
    pane.innerHTML = `
      <div class="diff-file">
        <button class="diff-file-header"></button>
        <div class="diff-file-body"><div id="t"></div></div>
      </div>`;
    const head = pane.querySelector<HTMLElement>(".diff-file-header")!;
    const el = pane.querySelector<HTMLElement>("#t")!;
    head.getBoundingClientRect = () => ({ ...rect(38), height: 38 });
    pane.getBoundingClientRect = () => rect(38);
    el.getBoundingClientRect = () => rect(638);
    Object.defineProperty(pane, "scrollTop", { value: 200, writable: true });
    expect(targetScrollTop(pane, el)).toBe(200 + 600 - JUMP_MARGIN - 38);
  });
});

describe("placeThread", () => {
  it("falls back to scrollIntoView outside a scrolling review pane", () => {
    const el = document.createElement("div");
    document.body.append(el);
    el.scrollIntoView = vi.fn();
    placeThread(el);
    expect(el.scrollIntoView).toHaveBeenCalledWith({ block: "start", behavior: "smooth" });
  });
});

describe("flashThread", () => {
  it("rings the thread, focuses its header without scrolling, and moves the ring on", () => {
    vi.useFakeTimers();
    document.body.innerHTML = `
      <div id="a" class="comment-thread"><button class="comment-thread-head">a</button></div>
      <div id="b" class="comment-thread"><button class="comment-thread-head">b</button></div>`;
    const a = document.getElementById("a")!;
    const b = document.getElementById("b")!;
    const focus = vi.spyOn(a.querySelector("button")!, "focus");
    flashThread(a);
    expect(a).toHaveProperty("className", "comment-thread is-jump-target");
    expect(focus).toHaveBeenCalledWith({ preventScroll: true });
    expect(document.activeElement).toBe(a.querySelector("button"));
    flashThread(b);
    expect(a.classList.contains("is-jump-target")).toBe(false);
    expect(b.classList.contains("is-jump-target")).toBe(true);
    vi.advanceTimersByTime(2000);
    expect(b.classList.contains("is-jump-target")).toBe(false);
  });
});
