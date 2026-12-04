// The review page's sticky strip (views.reviewSticky) repeats the header's
// state at the top of the main pane once the header has scrolled away. The
// pane is the scroller; a marker right after the header
// ([data-rv-header-end], outside the header so its refresh never replaces
// it) says where the header ends. While the marker is above the pane's top
// the pane carries is-header-away, which shows the strip (review-panels.css).
// The class sits on the pane, which no refresh swaps, so a strip swapped in
// out of band shows at once.

export function installStickyStrip(root: Document = document): () => void {
  const pane = root.querySelector<HTMLElement>(".c__rv-main");
  const end = root.querySelector<HTMLElement>("[data-rv-header-end]");
  if (!pane || !end || typeof IntersectionObserver === "undefined") return () => {};
  const io = new IntersectionObserver(
    (entries) => {
      for (const e of entries) {
        const top = e.rootBounds?.top ?? 0;
        pane.classList.toggle(
          "is-header-away",
          !e.isIntersecting && e.boundingClientRect.top < top,
        );
      }
    },
    { root: pane, threshold: 0 },
  );
  io.observe(end);
  return () => {
    io.disconnect();
    pane.classList.remove("is-header-away");
  };
}
