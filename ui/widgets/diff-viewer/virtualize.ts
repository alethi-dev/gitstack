// About two screens of lookahead above and below what is in view, as a share
// of the scrolling element's height, so a file is fetched well before it
// scrolls in.
export const LOOKAHEAD_MARGIN = "200% 0px";

export interface VirtualizerOptions {
  /** Called when an observed element enters the (margin-expanded) viewport. */
  onVisible(el: Element): void;
  /** Pre-load margin around the root. Default LOOKAHEAD_MARGIN. */
  rootMargin?: string;
  /** The element the files scroll inside (null: the viewport). A margin
   *  only widens the root, and every scrolling ancestor below the root
   *  still clips at its edges, so with the viewport as root and the diff
   *  inside a scrolling pane the margin would never take effect. Resolved
   *  at the first observe and again after a window resize, since a layout
   *  breakpoint can move the scrolling to another element. */
  root?: () => Element | null;
  /** Injectable for tests. */
  IO?: typeof IntersectionObserver;
}

export interface Virtualizer {
  observe(el: Element): void;
  unobserve(el: Element): void;
  disconnect(): void;
}

// scrollRoot is the nearest ancestor of el that scrolls vertically, or null
// when the page itself scrolls.
export function scrollRoot(el: Element | null | undefined): Element | null {
  for (let p = el?.parentElement; p; p = p.parentElement) {
    if (p === document.body || p === document.documentElement) return null;
    const y = getComputedStyle(p).overflowY;
    if (y === "auto" || y === "scroll" || y === "overlay") return p;
  }
  return null;
}

// createVirtualizer wraps an IntersectionObserver into a visible callback. The
// viewer uses it to decide when a file's body is fetched; once rendered, a
// body stays mounted, so find-in-page still sees its text.
export function createVirtualizer(opts: VirtualizerOptions): Virtualizer {
  const Ctor =
    opts.IO ??
    (globalThis as { IntersectionObserver: typeof IntersectionObserver }).IntersectionObserver;
  const watched = new Set<Element>();
  let io: IntersectionObserver | null = null;
  let root: Element | null = null;

  const connect = () => {
    root = opts.root?.() ?? null;
    io = new Ctor(
      (entries) => {
        for (const e of entries) {
          if (e.isIntersecting) opts.onVisible(e.target);
        }
      },
      { root, rootMargin: opts.rootMargin ?? LOOKAHEAD_MARGIN },
    );
    for (const el of watched) io.observe(el);
  };
  const onResize = () => {
    if (!io || (opts.root?.() ?? null) === root) return;
    io.disconnect();
    connect();
  };
  const listening = !!opts.root && typeof window !== "undefined";
  if (listening) window.addEventListener("resize", onResize);

  return {
    observe: (el) => {
      watched.add(el);
      if (io) io.observe(el);
      else connect();
    },
    unobserve: (el) => {
      watched.delete(el);
      io?.unobserve(el);
    },
    disconnect: () => {
      watched.clear();
      io?.disconnect();
      io = null;
      if (listening) window.removeEventListener("resize", onResize);
    },
  };
}
