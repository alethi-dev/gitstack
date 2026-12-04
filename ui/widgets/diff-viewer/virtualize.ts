export interface VirtualizerOptions {
  /** Called when an observed element enters the (margin-expanded) viewport. */
  onVisible(el: Element): void;
  /** Pre-load margin so bodies are ready before they scroll in. Spec: 500px. */
  rootMargin?: string;
  /** Injectable for tests. */
  IO?: typeof IntersectionObserver;
}

export interface Virtualizer {
  observe(el: Element): void;
  unobserve(el: Element): void;
  disconnect(): void;
}

// createVirtualizer wraps an IntersectionObserver into a visible callback. The
// viewer uses it to decide when a file's body is fetched; once rendered, a
// body stays mounted, so find-in-page still sees its text.
export function createVirtualizer(opts: VirtualizerOptions): Virtualizer {
  const Ctor =
    opts.IO ??
    (globalThis as { IntersectionObserver: typeof IntersectionObserver }).IntersectionObserver;
  const io = new Ctor(
    (entries) => {
      for (const e of entries) {
        if (e.isIntersecting) opts.onVisible(e.target);
      }
    },
    { rootMargin: opts.rootMargin ?? "500px" },
  );
  return {
    observe: (el) => io.observe(el),
    unobserve: (el) => io.unobserve(el),
    disconnect: () => io.disconnect(),
  };
}
