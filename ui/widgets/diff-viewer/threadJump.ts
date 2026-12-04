// Placing a comment thread after a jump (the review bar's p/n and the rail's
// comment shortcuts): scroll it to one consistent spot near the top of the
// diff pane, mark it with a temporary focus ring, and move keyboard focus to
// its header so screen readers follow.

// JUMP_MARGIN is the gap left between the top of the scrolling pane and the
// thread's top edge.
export const JUMP_MARGIN = 16;

// How long the jump ring stays on the thread (the CSS fade runs inside it).
const FLASH_MS = 1800;

function prefersReducedMotion(): boolean {
  return (
    typeof window !== "undefined" &&
    typeof window.matchMedia === "function" &&
    window.matchMedia("(prefers-reduced-motion: reduce)").matches
  );
}

// scrollerFor finds the pane that scrolls the diff: the review page's center
// column (.c__rv-main) when it scrolls on its own. On narrow viewports the
// page itself scrolls, and outside the review page there is no pane; both
// return null and fall back to scrollIntoView.
export function scrollerFor(el: Element): HTMLElement | null {
  const pane = el.closest<HTMLElement>(".c__rv-main");
  if (!pane || typeof getComputedStyle !== "function") return null;
  const overflow = getComputedStyle(pane).overflowY;
  return overflow === "auto" || overflow === "scroll" ? pane : null;
}

// stuckHeaderHeight is the height of the file header that sticks to the
// pane's top over el (the first child of el's .diff-file), or 0 when el is
// not inside a file's body.
export function stuckHeaderHeight(el: Element): number {
  const body = el.closest(".diff-file-body");
  const head = body?.parentElement?.firstElementChild;
  return head && head !== body ? head.getBoundingClientRect().height : 0;
}

// targetScrollTop is the pane scrollTop that puts el's top edge JUMP_MARGIN
// below the pane's top edge, or below its file's sticky header.
export function targetScrollTop(pane: HTMLElement, el: Element): number {
  const delta = el.getBoundingClientRect().top - pane.getBoundingClientRect().top;
  const margin = JUMP_MARGIN + stuckHeaderHeight(el);
  return Math.max(0, Math.round(pane.scrollTop + delta - margin));
}

export interface PlaceOptions {
  // growRoom adds at least `px` of empty space after the diff so the last
  // threads can reach the target spot too. It must only ever grow the space:
  // shrinking it could pull content under a reader's scroll position.
  growRoom?: (px: number) => void;
}

// placeThread scrolls el to the jump spot and re-checks it a few times after
// the scroll settles, since lazily loaded files above it can still change
// height. Returns a disposer that cancels pending corrections.
export function placeThread(el: HTMLElement, opts: PlaceOptions = {}): () => void {
  const behavior: ScrollBehavior = prefersReducedMotion() ? "auto" : "smooth";
  const pane = scrollerFor(el);
  if (!pane) {
    el.scrollIntoView({ block: "start", behavior });
    return () => {};
  }
  let cancelled = false;
  const timers: ReturnType<typeof setTimeout>[] = [];
  const later = (ms: number, fn: () => void) => {
    timers.push(
      setTimeout(() => {
        if (!cancelled) fn();
      }, ms),
    );
  };
  const roomFor = (top: number) => {
    const max = pane.scrollHeight - pane.clientHeight;
    if (top > max) opts.growRoom?.(top - max + 1);
  };
  const correct = (remaining: number) => {
    if (!el.isConnected) return;
    const top = targetScrollTop(pane, el);
    if (Math.abs(top - pane.scrollTop) > 1) {
      roomFor(top);
      pane.scrollTo({ top, behavior: "auto" });
    }
    if (remaining > 0) later(250, () => correct(remaining - 1));
  };
  const top = targetScrollTop(pane, el);
  roomFor(top);
  // One frame for the added room to lay out before scrolling into it.
  requestAnimationFrame(() => {
    if (cancelled) return;
    pane.scrollTo({ top: targetScrollTop(pane, el), behavior });
    let settled = false;
    const settle = () => {
      if (settled) return;
      settled = true;
      pane.removeEventListener("scrollend", settle);
      correct(3);
    };
    pane.addEventListener("scrollend", settle);
    later(behavior === "smooth" ? 900 : 50, settle);
  });
  return () => {
    cancelled = true;
    for (const t of timers) clearTimeout(t);
  };
}

let flashed: { el: HTMLElement; timer: ReturnType<typeof setTimeout> } | null = null;

// flashThread gives el the temporary jump ring (.is-jump-target) and focuses
// its header without scrolling. Only one thread carries the ring at a time.
export function flashThread(el: HTMLElement): void {
  if (flashed) {
    clearTimeout(flashed.timer);
    flashed.el.classList.remove("is-jump-target");
  }
  // Restart the fade when the same thread is jumped to twice in a row.
  void el.offsetWidth;
  el.classList.add("is-jump-target");
  const timer = setTimeout(() => {
    el.classList.remove("is-jump-target");
    if (flashed?.el === el) flashed = null;
  }, FLASH_MS);
  flashed = { el, timer };
  const head = el.querySelector<HTMLElement>(".comment-thread-head") ?? el;
  if (!head.hasAttribute("tabindex") && head === el) head.setAttribute("tabindex", "-1");
  head.focus({ preventScroll: true });
}
