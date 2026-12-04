// Autoplay: a tour that plays by itself on the real product, for the
// homepage's live demo (ui/views/site_home.templ frames the demo repo; its
// script, ui/static/home.js, drives the frame). A visible cursor glides to
// each step's target and acts on it (types into the search, clicks a name,
// presses a button), then the tour moves on, across pages, and loops.
//
// The tour runs on the shared demo repo for every visitor, so no action
// may change data: "press" only shows the press, and the demo's own review
// actions are disabled placeholders.
//
// In a frame it plays only while the page around it says so. It announces
// itself on each page load ("ready") and waits; the page answers "play",
// "pause" or "stop" (the visitor took over the demo), and is told each
// step's chapter so it can show progress. It never takes focus from that
// page: while it plays, focus() inside the frame does nothing, so the
// search it opens cannot pull the keyboard into the frame.

import { centerInScroller, inFrame, waitForTarget } from "./dom";
import type { Tour, TourStep } from "./types";

// TOUR_MESSAGE tags the messages between the frame and the page around it.
export const TOUR_MESSAGE = "gs-tour";

// The frame posts {type, event: "ready"} when the tour mounts, and
// {type, event: "step", chapter, chapterMs, chapterAt} as each step
// starts. The page posts {type, cmd: "play" | "pause" | "stop"}.
export type TourCommand = "play" | "pause" | "stop";

const CURSOR_MS = 700; // the cursor's glide to a target
const TYPE_MS = 110; // per typed character
const PRESS_MS = 450; // a press, before the next thing happens
const WAIT_MS = 600; // a step's default pause
const SETTLE_MS = 450; // after scrolling a target into view
const HOLD_MS = 3200; // the last frame, before the loop starts over
const FIND_MS = 8000; // how long a target may take to appear

const CURSOR_KEY = "gs-tour-cursor";

// stepMs estimates how long a step plays, for the chapter progress bar.
export function stepMs(step: TourStep): number {
  let ms = (step.wait ?? WAIT_MS) + CURSOR_MS;
  const a = step.action;
  if (a?.kind === "type") ms += a.text.length * TYPE_MS;
  else if (a && a.kind !== "point") ms += PRESS_MS;
  return ms;
}

// chapterTiming is a step's chapter, that chapter's estimated length, and
// how far into it the step starts (ms).
export function chapterTiming(
  steps: TourStep[],
  i: number,
): { chapter: number; chapterMs: number; chapterAt: number } {
  const chapter = steps[i]?.chapter ?? 0;
  let chapterMs = 0;
  let chapterAt = 0;
  steps.forEach((s, j) => {
    if ((s.chapter ?? 0) !== chapter) return;
    if (j < i) chapterAt += stepMs(s);
    chapterMs += stepMs(s);
  });
  return { chapter, chapterMs, chapterAt };
}

// stepURL is where step i of tour id plays: its route, carrying the tour
// and the step so the page there picks the tour up.
// A #fragment is dropped: the browser would scroll to it, and in a frame
// that scroll reaches the page around the frame too.
export function stepURL(id: string, i: number, route: string, base: string): string {
  const url = new URL(route, base);
  url.searchParams.set("tour", id);
  url.searchParams.set("step", String(i));
  return url.pathname + url.search;
}

// samePage reports whether route is the page at loc (path only: a #line
// or the tour's own query does not make another page).
export function samePage(route: string, loc: Location): boolean {
  return new URL(route, loc.href).pathname === loc.pathname;
}

// findTarget waits for step's target, narrowed to the first match whose
// text contains step.text.
async function findTarget(step: TourStep): Promise<Element> {
  if (!step.text) return waitForTarget(document, step.target, FIND_MS);
  const want = step.text;
  const match = () =>
    Array.from(document.querySelectorAll(step.target)).find((el) =>
      (el.textContent ?? "").includes(want),
    );
  const deadline = Date.now() + FIND_MS;
  for (;;) {
    const el = match();
    if (el) return el;
    if (Date.now() > deadline)
      throw new Error("autoplay: no target " + step.target + " with " + want);
    await new Promise((r) => setTimeout(r, 100));
  }
}

// wordRect is the box of the first occurrence of word in el's text.
function wordRect(el: Element, word: string): DOMRect | null {
  const walker = document.createTreeWalker(el, NodeFilter.SHOW_TEXT);
  for (let n = walker.nextNode(); n; n = walker.nextNode()) {
    const at = (n.nodeValue ?? "").indexOf(word);
    if (at < 0) continue;
    const range = document.createRange();
    range.setStart(n, at);
    range.setEnd(n, at + word.length);
    return range.getBoundingClientRect();
  }
  return null;
}

function visible(r: DOMRect): boolean {
  return (
    r.top >= 0 && r.bottom <= window.innerHeight && r.left >= 0 && r.right <= window.innerWidth
  );
}

function center(r: DOMRect): { x: number; y: number } {
  return { x: r.left + Math.min(r.width / 2, 60), y: r.top + r.height / 2 };
}

export interface Autoplay {
  play(): void;
  pause(): void;
  stop(): void;
}

// createAutoplay mounts the autoplay player for tour at step startAt on
// this page, in host (a fixed overlay the tour owns).
export function createAutoplay(tour: Tour, startAt: number, host: HTMLElement): Autoplay {
  const steps = tour.steps;
  const framed = inFrame();
  let gen = 0; // bumped on every pause or stop; a run from before gives up
  let playing = false;
  let index = Math.max(0, Math.min(steps.length - 1, startAt));
  let stopped = false;

  // The cursor: an arrow that glides between targets, starting where the
  // last page left it.
  const cursor = document.createElement("div");
  cursor.setAttribute("aria-hidden", "true");
  Object.assign(cursor.style, {
    position: "fixed",
    left: "0",
    top: "0",
    zIndex: "99992",
    pointerEvents: "none",
    transition: `transform ${CURSOR_MS}ms cubic-bezier(0.45, 0, 0.2, 1)`,
    filter: "drop-shadow(0 2px 4px rgba(0,0,0,0.5))",
  });
  cursor.innerHTML =
    '<svg width="22" height="22" viewBox="0 0 24 24" style="display:block;margin:-2px 0 0 -3px"><path d="M4 2.5 L4 19 L8.6 14.8 L11.6 21.4 L14.4 20.2 L11.4 13.7 L17.6 13.4 Z" fill="#fff" stroke="#0e1116" stroke-width="1.3" stroke-linejoin="round"/></svg>';
  host.appendChild(cursor);
  let pos = { x: window.innerWidth * 0.62, y: window.innerHeight * 0.7 };
  try {
    const saved = JSON.parse(sessionStorage.getItem(CURSOR_KEY) ?? "null");
    if (saved && typeof saved.x === "number" && typeof saved.y === "number") pos = saved;
  } catch {
    // no storage: start from the default spot
  }
  const place = (p: { x: number; y: number }, glide: boolean) => {
    cursor.style.transitionDuration = glide ? `${CURSOR_MS}ms` : "0ms";
    cursor.style.transform = `translate(${p.x}px, ${p.y}px)`;
    pos = p;
    try {
      sessionStorage.setItem(CURSOR_KEY, JSON.stringify(p));
    } catch {
      // the next page starts from the default spot
    }
  };
  place(pos, false);

  // While the tour plays in a frame, focus() and select() do nothing
  // (see the top): the search it opens focuses and selects its field.
  const realFocus = HTMLElement.prototype.focus;
  const realSelect = HTMLInputElement.prototype.select;
  const holdFocus = (on: boolean) => {
    if (!framed) return;
    HTMLElement.prototype.focus = on ? function () {} : realFocus;
    HTMLInputElement.prototype.select = on ? function () {} : realSelect;
  };

  const post = (msg: Record<string, unknown>) => {
    if (framed) window.parent.postMessage({ type: TOUR_MESSAGE, ...msg }, window.location.origin);
  };

  // sleep resolves true after ms, or false once the run was paused.
  const sleep = (ms: number, g: number) =>
    new Promise<boolean>((resolve) => setTimeout(() => resolve(g === gen), ms));

  const go = (url: string) => {
    if (framed) window.location.replace(url);
    else window.location.assign(url);
  };

  const press = (el: Element | null) => {
    const ring = document.createElement("span");
    Object.assign(ring.style, {
      position: "absolute",
      left: "-14px",
      top: "-14px",
      width: "28px",
      height: "28px",
      borderRadius: "50%",
      border: "2px solid rgba(90,160,255,0.9)",
    });
    cursor.appendChild(ring);
    ring
      .animate(
        [
          { transform: "scale(0.3)", opacity: 1 },
          { transform: "scale(1.4)", opacity: 0 },
        ],
        { duration: 520, easing: "ease-out", fill: "forwards" },
      )
      .finished.then(
        () => ring.remove(),
        () => ring.remove(),
      );
    if (el instanceof HTMLElement) {
      el.animate(
        [
          { transform: "scale(1)", boxShadow: "0 0 0 0 rgba(90,160,255,0.7)" },
          { transform: "scale(0.95)", boxShadow: "0 0 0 3px rgba(90,160,255,0.55)", offset: 0.3 },
          { transform: "scale(1)", boxShadow: "0 0 0 10px rgba(90,160,255,0)" },
        ],
        { duration: 700, easing: "ease-out" },
      );
    }
  };

  async function run(i: number, g: number): Promise<void> {
    if (g !== gen) return;
    index = i;
    const step = steps[i];
    if (step.route && !samePage(step.route, window.location)) {
      go(stepURL(tour.id, i, step.route, window.location.href));
      return;
    }
    post({ event: "step", ...chapterTiming(steps, i) });
    if (!(await sleep(step.wait ?? WAIT_MS, g))) return;
    let el: Element;
    try {
      el = await findTarget(step);
    } catch (err) {
      console.warn("[ui-tour] autoplay:", err);
      if (g === gen) void run((i + 1) % steps.length, g);
      return;
    }
    if (g !== gen) return;
    const action = step.action ?? { kind: "point" };
    let box =
      (action.kind === "click" && action.word && wordRect(el, action.word)) ||
      el.getBoundingClientRect();
    if (!visible(box)) {
      centerInScroller(el, "smooth");
      if (!(await sleep(SETTLE_MS, g))) return;
      box =
        (action.kind === "click" && action.word && wordRect(el, action.word)) ||
        el.getBoundingClientRect();
    }
    const at = center(box);
    place(at, true);
    if (!(await sleep(CURSOR_MS, g))) return;

    switch (action.kind) {
      case "type": {
        const field = el as HTMLInputElement;
        for (let k = 1; k <= action.text.length; k++) {
          field.value = action.text.slice(0, k);
          field.dispatchEvent(new Event("input", { bubbles: true }));
          if (!(await sleep(TYPE_MS, g))) return;
        }
        break;
      }
      case "click": {
        press(el);
        const hit = document.elementFromPoint(at.x, at.y) ?? el;
        hit.dispatchEvent(
          new MouseEvent("click", {
            bubbles: true,
            cancelable: true,
            view: window,
            button: 0,
            clientX: at.x,
            clientY: at.y,
          }),
        );
        if (!(await sleep(PRESS_MS, g))) return;
        break;
      }
      case "follow": {
        press(el);
        if (!(await sleep(PRESS_MS, g))) return;
        const href = (el.closest("a[href]") as HTMLAnchorElement | null)?.href;
        if (href && i + 1 < steps.length) {
          go(stepURL(tour.id, i + 1, href, window.location.href));
          return;
        }
        break;
      }
      case "press":
        press(el);
        if (!(await sleep(PRESS_MS, g))) return;
        break;
      case "point":
        break;
    }

    if (i + 1 < steps.length) {
      void run(i + 1, g);
      return;
    }
    // The end: hold the last frame, then start over from the first page.
    if (!(await sleep(HOLD_MS, g))) return;
    const first = steps[0];
    go(stepURL(tour.id, 0, first.route ?? window.location.pathname, window.location.href));
  }

  // onMessage takes the page's play, pause and stop (framed only).
  const onMessage = (evt: MessageEvent) => {
    if (evt.source !== window.parent || evt.origin !== window.location.origin) return;
    const data = evt.data as { type?: string; cmd?: TourCommand } | null;
    if (!data || data.type !== TOUR_MESSAGE) return;
    if (data.cmd === "play") api.play();
    else if (data.cmd === "pause") api.pause();
    else if (data.cmd === "stop") api.stop();
  };

  const api: Autoplay = {
    play() {
      if (playing || stopped) return;
      playing = true;
      holdFocus(true);
      void run(index, ++gen);
    },
    pause() {
      playing = false;
      gen++;
      holdFocus(false);
    },
    stop() {
      api.pause();
      stopped = true;
      cursor.remove();
      window.removeEventListener("message", onMessage);
    },
  };

  if (framed) {
    window.addEventListener("message", onMessage);
    post({ event: "ready", ...chapterTiming(steps, index) });
  } else {
    api.play();
  }
  return api;
}
